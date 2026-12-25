package apple

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	appPasswordEndpoint       = accountManage + "/account/manage/security/secondary-password"
	appPasswordReauthEndpoint = accountManage + "/account/manage/security/verify/password"
	maxAppPasswordLabelRunes  = 64
)

var (
	// ErrAppPasswordLabelInvalid reports a missing, malformed, or overlong app password label.
	ErrAppPasswordLabelInvalid = errors.New("invalid app password label")
	// ErrAppPasswordCreationUncertain reports an ambiguous creation outcome
	// (transport timeout, 5xx, or empty/truncated response). Callers must never
	// automatically replay creation without first reconciling via ListAppPasswords.
	ErrAppPasswordCreationUncertain = errors.New("app_password_creation_uncertain")
	// ErrAppPasswordReauthRequired reports that Apple requires an on-demand
	// password re-verification token before generating an app-specific password.
	ErrAppPasswordReauthRequired = errors.New("app_password_reauth_required")
)

// AppPasswordItem holds non-secret metadata for an existing Apple app-specific password.
type AppPasswordItem struct {
	ID        string    `json:"id"`
	Label     string    `json:"label"`
	CreatedAt time.Time `json:"created_at,omitempty"`
}

// CreatedAppPassword contains the newly generated app-specific password and its metadata.
// Callers must never log Password in plaintext.
type CreatedAppPassword struct {
	ID        string    `json:"id"`
	Label     string    `json:"label"`
	Password  string    `json:"-"`
	CreatedAt time.Time `json:"created_at,omitempty"`
}

// ValidateAppPasswordLabel trims whitespace and validates that label is 1..64 runes
// without control characters.
func ValidateAppPasswordLabel(raw string) (string, error) {
	label := strings.TrimSpace(raw)
	if label == "" || !utf8.ValidString(label) {
		return "", ErrAppPasswordLabelInvalid
	}
	count := utf8.RuneCountInString(label)
	if count < 1 || count > maxAppPasswordLabelRunes {
		return "", ErrAppPasswordLabelInvalid
	}
	for _, r := range label {
		if unicode.IsControl(r) {
			return "", ErrAppPasswordLabelInvalid
		}
	}
	return label, nil
}

func appPasswordHeaders(s AccountSession, onDemandToken string) http.Header {
	h := accountHeaders(s, false)
	h.Set("Accept", "application/json")
	if s.SessionID != "" {
		h.Set("X-Apple-ID-Session-Id", s.SessionID)
	}
	if token := strings.TrimSpace(onDemandToken); token != "" {
		h.Set("X-Apple-On-Demand-2FA-Token", token)
	}
	return h
}

func validAccountSessionForAppPassword(s AccountSession) bool {
	return strings.TrimSpace(s.SCNT) != "" && !s.RefreshRejected
}

// ListAppPasswords fetches existing app-specific password metadata from Apple Account
// management using the authenticated portal session and account-bound proxy context.
func (c *Client) ListAppPasswords(ctx context.Context, s AccountSession) ([]AppPasswordItem, AccountSession, error) {
	if c == nil {
		return nil, s, ErrInvalidConfig
	}
	if !validAccountSessionForAppPassword(s) {
		return nil, s, operationError("list app passwords", ErrInvalidSession, 0, nil)
	}
	h := appPasswordHeaders(s, "")
	h.Del("Content-Type")
	r, err := c.accountCall(ctx, &s, http.MethodGet, appPasswordEndpoint, nil, h, false)
	if err != nil {
		var upstream *Error
		if errors.As(err, &upstream) {
			upstream.Op = "list app passwords"
		}
		return nil, s, err
	}
	if r.status != http.StatusOK || r.header.Get("Content-Range") != "" {
		return nil, s, r.operationError("list app passwords", ErrInvalidResponse, errors.New("partial or non-200 app password list response"))
	}
	items, err := parseAppPasswordList(r.body)
	if err != nil {
		return nil, s, r.operationError("list app passwords", ErrInvalidResponse, err)
	}
	return items, s, nil
}

// CreateAppPassword issues one app-specific password under the authenticated
// Apple Account portal session. It performs at most one password re-verification
// step if Apple responds with HTTP 451 and an on-demand 2FA token has not yet
// been obtained. Any transport error, timeout, 5xx, or empty/truncated body on
// the creation POST returns ErrAppPasswordCreationUncertain with zero automatic
// replay so the caller can reconcile via ListAppPasswords before retrying.
func (c *Client) CreateAppPassword(ctx context.Context, s AccountSession, label, accountPassword string) (CreatedAppPassword, AccountSession, error) {
	defer func() {
		accountPassword = ""
	}()
	if c == nil {
		return CreatedAppPassword{}, s, ErrInvalidConfig
	}
	cleanLabel, err := ValidateAppPasswordLabel(label)
	if err != nil {
		return CreatedAppPassword{}, s, err
	}
	if !validAccountSessionForAppPassword(s) {
		return CreatedAppPassword{}, s, operationError("create app password", ErrInvalidSession, 0, nil)
	}

	onDemandToken := ""
	reauthed := false

	for {
		r, callErr := c.accountCall(
			ctx,
			&s,
			http.MethodPost,
			appPasswordEndpoint,
			map[string]string{"description": cleanLabel},
			appPasswordHeaders(s, onDemandToken),
			false,
		)
		if callErr != nil {
			if !reauthed && onDemandToken == "" && appPasswordNeedsReauth(r) {
				if accountPassword == "" {
					return CreatedAppPassword{}, s, &Error{
						Op:         "create app password",
						Kind:       ErrAppPasswordReauthRequired,
						StatusCode: r.status,
						Retryable:  false,
					}
				}
				reauthed = true
				token, reauthErr := c.verifyAppPasswordReauthOnce(ctx, &s, accountPassword)
				accountPassword = ""
				if reauthErr != nil {
					return CreatedAppPassword{}, s, reauthErr
				}
				onDemandToken = token
				continue
			}
			if isAppPasswordCreationUncertainError(r, callErr) {
				return CreatedAppPassword{}, s, &Error{
					Op:         "create app password",
					Kind:       ErrAppPasswordCreationUncertain,
					StatusCode: r.status,
					Retryable:  false,
					Err:        callErr,
				}
			}
			if appPasswordNeedsReauth(r) {
				return CreatedAppPassword{}, s, &Error{
					Op:         "create app password",
					Kind:       ErrAppPasswordReauthRequired,
					StatusCode: r.status,
					Retryable:  false,
				}
			}
			var upstream *Error
			if errors.As(callErr, &upstream) {
				upstream.Op = "create app password"
				upstream.Retryable = false
			}
			return CreatedAppPassword{}, s, callErr
		}

		created, parseErr := parseCreatedAppPassword(r.body, cleanLabel)
		if parseErr != nil {
			return CreatedAppPassword{}, s, &Error{
				Op:         "create app password",
				Kind:       ErrAppPasswordCreationUncertain,
				StatusCode: r.status,
				Retryable:  false,
				Err:        parseErr,
			}
		}
		return created, s, nil
	}
}

func appPasswordNeedsReauth(r responseData) bool {
	if r.status == http.StatusUnavailableForLegalReasons {
		return true
	}
	if r.status != http.StatusUnauthorized && r.status != http.StatusForbidden && r.status != http.StatusPreconditionFailed {
		return false
	}
	if len(bytes.TrimSpace(r.body)) == 0 {
		return false
	}
	var body struct {
		ReauthRequired   bool   `json:"reauthRequired"`
		OnDemand2FA      bool   `json:"onDemand2FA"`
		RequiredAction   string `json:"requiredAction"`
		ErrorCode        string `json:"errorCode"`
		OnDemand2FAToken string `json:"onDemand2FAToken"`
	}
	if json.Unmarshal(r.body, &body) != nil {
		return false
	}
	if body.ReauthRequired || body.OnDemand2FA {
		return true
	}
	action := strings.ToLower(strings.TrimSpace(body.RequiredAction))
	return action == "reauth" || action == "password_reauth" || action == "ondemand2fa"
}

func isAppPasswordCreationUncertainError(r responseData, err error) bool {
	if err == nil {
		return false
	}
	if r.status == 0 || r.status == http.StatusRequestTimeout || r.status >= http.StatusInternalServerError ||
		(r.status >= 200 && r.status < 300) {
		return true
	}
	if errors.Is(err, ErrInvalidResponse) || errors.Is(err, ErrResponseTooLarge) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	return false
}

func (c *Client) verifyAppPasswordReauthOnce(ctx context.Context, s *AccountSession, accountPassword string) (string, error) {
	defer func() {
		accountPassword = ""
	}()
	payload := map[string]string{"password": accountPassword}
	accountPassword = ""
	r, err := c.accountCall(ctx, s, http.MethodPost, appPasswordReauthEndpoint, payload, appPasswordHeaders(*s, ""), false)
	payload["password"] = ""
	if err != nil {
		if r.status == http.StatusUnauthorized || r.status == http.StatusForbidden || r.status == http.StatusBadRequest {
			return "", &Error{
				Op:         "verify app password reauth",
				Kind:       ErrAuthentication,
				StatusCode: r.status,
				Retryable:  false,
			}
		}
		var upstream *Error
		if errors.As(err, &upstream) {
			upstream.Op = "verify app password reauth"
			upstream.Retryable = false
		}
		return "", err
	}
	token := extractOnDemand2FAToken(r)
	if token == "" {
		return "", &Error{
			Op:         "verify app password reauth",
			Kind:       ErrAppPasswordReauthRequired,
			StatusCode: r.status,
			Retryable:  false,
		}
	}
	return token, nil
}

func extractOnDemand2FAToken(r responseData) string {
	for _, key := range []string{"X-Apple-On-Demand-2FA-Token", "onDemand2FAToken", "X-Apple-Reauth-Token"} {
		if v := strings.TrimSpace(r.header.Get(key)); v != "" {
			return v
		}
	}
	if len(bytes.TrimSpace(r.body)) == 0 {
		return ""
	}
	var payload struct {
		OnDemand2FAToken string `json:"onDemand2FAToken"`
		Token            string `json:"token"`
		AuthToken        string `json:"authToken"`
	}
	if json.Unmarshal(r.body, &payload) != nil {
		return ""
	}
	for _, candidate := range []string{payload.OnDemand2FAToken, payload.Token, payload.AuthToken} {
		if v := strings.TrimSpace(candidate); v != "" {
			return v
		}
	}
	return ""
}

type rawAppPasswordEntry struct {
	ID                json.RawMessage `json:"id"`
	TokenID           json.RawMessage `json:"tokenId"`
	PasswordID        json.RawMessage `json:"passwordId"`
	Description       string          `json:"description"`
	Label             string          `json:"label"`
	Name              string          `json:"name"`
	Password          string          `json:"password"`
	SecondaryPassword string          `json:"secondaryPassword"`
	Value             string          `json:"value"`
	CreationDate      json.RawMessage `json:"creationDate"`
	CreatedDate       json.RawMessage `json:"createdDate"`
	CreatedAt         json.RawMessage `json:"createdAt"`
	CreateDate        json.RawMessage `json:"createDate"`
}

func (e rawAppPasswordEntry) normalizedID() string {
	for _, raw := range []json.RawMessage{e.ID, e.TokenID, e.PasswordID} {
		if id := decodeJSONStringOrInt(raw); id != "" {
			return id
		}
	}
	return ""
}

func (e rawAppPasswordEntry) normalizedLabel() string {
	for _, candidate := range []string{e.Description, e.Label, e.Name} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (e rawAppPasswordEntry) normalizedPassword() string {
	for _, candidate := range []string{e.Password, e.SecondaryPassword, e.Value} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (e rawAppPasswordEntry) normalizedCreatedAt() time.Time {
	for _, raw := range []json.RawMessage{e.CreationDate, e.CreatedDate, e.CreatedAt, e.CreateDate} {
		if ts, ok := decodeAppPasswordTimestamp(raw); ok {
			return ts
		}
	}
	return time.Time{}
}

func parseAppPasswordList(body []byte) ([]AppPasswordItem, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, errors.New("empty app password list response")
	}
	// Reconciliation treats missing entries as revoked. Only an explicit,
	// complete array can establish that a password is absent.
	var declaredCounts []int
	if trimmed[0] != '[' {
		fields, err := decodeJSONObject(trimmed, "app password list")
		if err != nil {
			return nil, err
		}
		if containsPaginationMarker(trimmed) || fields["error"] != nil || fields["errors"] != nil || string(fields["success"]) == "false" {
			return nil, errors.New("incomplete app password list")
		}
		for _, ck := range []string{"total", "totalCount", "count", "size", "length", "numItems"} {
			if rawCount, exists := fields[ck]; exists {
				text := decodeJSONStringOrInt(rawCount)
				n, convErr := strconv.Atoi(text)
				if text == "" || convErr != nil || n < 0 {
					return nil, errors.New("invalid app password list count")
				}
				declaredCounts = append(declaredCounts, n)
			}
		}
		trimmed = nil
		for _, key := range []string{"passwords", "secondaryPasswords", "appSpecificPasswords", "items"} {
			if raw, ok := fields[key]; ok {
				if trimmed != nil {
					return nil, errors.New("ambiguous app password list")
				}
				trimmed = bytes.TrimSpace(raw)
			}
		}
	}
	var rawEntries []rawAppPasswordEntry
	if len(trimmed) == 0 || trimmed[0] != '[' || json.Unmarshal(trimmed, &rawEntries) != nil {
		return nil, errors.New("invalid app password list array")
	}
	for _, wantCount := range declaredCounts {
		if len(rawEntries) != wantCount {
			return nil, errors.New("incomplete app password list")
		}
	}
	items := make([]AppPasswordItem, 0, len(rawEntries))
	for _, entry := range rawEntries {
		id := entry.normalizedID()
		label := entry.normalizedLabel()
		if label == "" {
			return nil, errors.New("missing app password list label")
		}
		items = append(items, AppPasswordItem{
			ID:        id,
			Label:     label,
			CreatedAt: entry.normalizedCreatedAt(),
		})
	}
	return items, nil
}

func parseCreatedAppPassword(body []byte, fallbackLabel string) (CreatedAppPassword, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return CreatedAppPassword{}, errors.New("empty app password creation response")
	}
	var direct rawAppPasswordEntry
	if err := json.Unmarshal(trimmed, &direct); err != nil {
		return CreatedAppPassword{}, err
	}
	entry := direct
	if entry.normalizedPassword() == "" {
		var wrapped struct {
			SecondaryPassword *rawAppPasswordEntry `json:"secondaryPassword"`
			AppPassword       *rawAppPasswordEntry `json:"appPassword"`
			Data              *rawAppPasswordEntry `json:"data"`
		}
		if json.Unmarshal(trimmed, &wrapped) == nil {
			switch {
			case wrapped.SecondaryPassword != nil && wrapped.SecondaryPassword.normalizedPassword() != "":
				entry = *wrapped.SecondaryPassword
			case wrapped.AppPassword != nil && wrapped.AppPassword.normalizedPassword() != "":
				entry = *wrapped.AppPassword
			case wrapped.Data != nil && wrapped.Data.normalizedPassword() != "":
				entry = *wrapped.Data
			}
		}
	}
	password := entry.normalizedPassword()
	if password == "" {
		return CreatedAppPassword{}, errors.New("missing generated app password in response")
	}
	label := entry.normalizedLabel()
	if label == "" {
		label = fallbackLabel
	}
	return CreatedAppPassword{
		ID:        entry.normalizedID(),
		Label:     label,
		Password:  password,
		CreatedAt: entry.normalizedCreatedAt(),
	}, nil
}

func decodeJSONStringOrInt(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	var n json.Number
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if dec.Decode(&n) == nil {
		return strings.TrimSpace(n.String())
	}
	return ""
}

func decodeAppPasswordTimestamp(raw json.RawMessage) (time.Time, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return time.Time{}, false
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) != nil {
			return time.Time{}, false
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return time.Time{}, false
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000-0700", "2006-01-02 15:04:05"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC(), true
			}
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return unixTimestampToUTC(n), true
		}
		return time.Time{}, false
	}
	var n int64
	if json.Unmarshal(trimmed, &n) == nil && n > 0 {
		return unixTimestampToUTC(n), true
	}
	return time.Time{}, false
}

func unixTimestampToUTC(v int64) time.Time {
	switch {
	case v >= 1_000_000_000_000_000:
		return time.Unix(0, v).UTC()
	case v >= 1_000_000_000_000:
		return time.UnixMilli(v).UTC()
	default:
		return time.Unix(v, 0).UTC()
	}
}
