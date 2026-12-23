package apple

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// Pending is the serializable email challenge. Store it with the owning
// AccountSession; it contains neither the password nor the verification answer.
type Pending struct {
	Address        string          `json:"address"`
	VerificationID json.RawMessage `json:"verification_id"`
	SessionBinding string          `json:"-"`
}

// ReachableEmailPending names the challenge explicitly for service adapters.
type ReachableEmailPending = Pending

// BeginAccountReachableEmail implements the account-specific service interface.
func (c *Client) BeginAccountReachableEmail(ctx context.Context, s AccountSession, target, password string) (Pending, AccountSession, error) {
	return c.BeginReachableEmail(ctx, s, target, password)
}

// VerifyAccountReachableEmail implements the account-specific service interface.
func (c *Client) VerifyAccountReachableEmail(ctx context.Context, s AccountSession, p Pending, code string) (AccountSession, error) {
	return c.VerifyReachableEmail(ctx, s, p, code)
}

// BeginReachableEmail sends a code using an existing management session.
// A password checkpoint is completed at most once, using the same cookies.
func (c *Client) BeginReachableEmail(ctx context.Context, s AccountSession, target, password string) (Pending, AccountSession, error) {
	address, err := reachableAddress(target)
	if err != nil {
		return Pending{}, s, err
	}
	if s.APIKey == "" || s.SCNT == "" || s.RefreshRejected {
		return Pending{}, s, ErrInvalidSession
	}
	const path = "/account/manage/email/alternate/add/verification"
	payload := map[string]string{"address": address}
	r, err := c.accountManagementCall(ctx, &s, http.MethodPost, path, payload)
	var upstream *Error
	if errors.As(err, &upstream) && upstream.StatusCode == 451 && !errors.Is(err, ErrResponseTooLarge) && !errors.Is(err, ErrInvalidResponse) {
		if password == "" {
			return Pending{}, s, operationError("reachable password", ErrAuthentication, 451, nil)
		}
		// accountCall intentionally discards failed management state. Only this
		// explicit password checkpoint imports cookies from the 451 response.
		jar, jarErr := NewPersistentJar(s.Cookies)
		if jarErr != nil {
			return Pending{}, s, reachableError(ctx, jarErr)
		}
		u, _ := url.Parse(accountManage + path)
		response := http.Response{Header: r.header}
		jar.SetCookies(u, response.Cookies())
		s.Cookies = jar.Export()
		if _, err = c.accountManagementCall(ctx, &s, http.MethodPost, "/authenticate/password", map[string]string{"password": password}); err != nil {
			return Pending{}, s, reachableError(ctx, err)
		}
		r, err = c.accountManagementCall(ctx, &s, http.MethodPost, path, payload)
	}
	if err != nil {
		return Pending{}, s, reachableError(ctx, err)
	}
	fields, err := decodeJSONObject(r.body, "reachable challenge")
	if err != nil {
		return Pending{}, s, operationError("reachable challenge", ErrInvalidResponse, r.status, nil)
	}
	returned := address
	if raw, present := fields["address"]; present {
		returned, err = decodeJSONString(raw, "address")
		if err != nil {
			return Pending{}, s, operationError("reachable challenge", ErrInvalidResponse, r.status, nil)
		}
		returned, err = reachableAddress(returned)
	}
	id := bytes.TrimSpace(fields["verificationId"])
	if err != nil || returned != address || !validReachableID(id) {
		return Pending{}, s, operationError("reachable challenge", ErrInvalidResponse, r.status, nil)
	}
	return Pending{Address: address, VerificationID: append(json.RawMessage(nil), id...)}, s, nil
}

// VerifyReachableEmail submits the code, then requires the address to appear in
// the management directory. The caller clears its saved Pending after success.
func (c *Client) VerifyReachableEmail(ctx context.Context, s AccountSession, p Pending, code string) (AccountSession, error) {
	address, err := reachableAddress(p.Address)
	if err != nil || !validReachableID(bytes.TrimSpace(p.VerificationID)) {
		return s, operationError("reachable pending", ErrInvalidConfig, 0, nil)
	}
	code = strings.TrimSpace(code)
	if len(code) < 4 || len(code) > 8 {
		return s, operationError("reachable code", ErrTwoFactorCode, 0, nil)
	}
	for _, ch := range code {
		if ch < '0' || ch > '9' {
			return s, operationError("reachable code", ErrTwoFactorCode, 0, nil)
		}
	}
	if s.APIKey == "" || s.SCNT == "" || s.RefreshRejected {
		return s, ErrInvalidSession
	}
	payload := map[string]any{"address": address, "verificationInfo": map[string]any{"id": p.VerificationID, "answer": code}}
	if _, err = c.accountManagementCall(ctx, &s, http.MethodPut, "/account/manage/email/alternate/verification", payload); err != nil {
		return s, reachableError(ctx, err)
	}
	r, err := c.accountManagementCall(ctx, &s, http.MethodGet, "/account/manage", nil)
	if err != nil {
		return s, reachableError(ctx, err)
	}
	raw := json.RawMessage(r.body)
	for _, key := range []string{"account", "person", "reachableAtOptions"} {
		fields, e := decodeJSONObject(raw, "reachable directory")
		if e != nil {
			return s, operationError("reachable confirmation", ErrInvalidResponse, r.status, nil)
		}
		raw = fields[key]
	}
	fields, err := decodeJSONObject(raw, "reachable options")
	if err != nil {
		return s, operationError("reachable confirmation", ErrInvalidResponse, r.status, nil)
	}
	raw = bytes.TrimSpace(fields["alternateEmailAddresses"])
	var entries []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &entries) != nil {
		return s, operationError("reachable confirmation", ErrInvalidResponse, r.status, nil)
	}
	found := false
	for _, entry := range entries {
		fields, e := decodeJSONObject(entry, "reachable entry")
		if e != nil {
			return s, operationError("reachable confirmation", ErrInvalidResponse, r.status, nil)
		}
		value, e := decodeJSONString(fields["address"], "address")
		if e != nil {
			return s, operationError("reachable confirmation", ErrInvalidResponse, r.status, nil)
		}
		value, e = reachableAddress(value)
		if e != nil {
			return s, operationError("reachable confirmation", ErrInvalidResponse, r.status, nil)
		}
		found = found || value == address
	}
	if !found {
		return s, operationError("reachable confirmation", ErrInvalidResponse, r.status, nil)
	}
	return s, nil
}

func reachableAddress(value string) (string, error) {
	address, err := normalizeHMEAddress(value)
	if err != nil || len(address) > 254 {
		return "", operationError("reachable address", ErrInvalidConfig, 0, nil)
	}
	return address, nil
}

func validReachableID(raw []byte) bool {
	if len(raw) == 0 || len(raw) > 1024 {
		return false
	}
	if raw[0] == '"' {
		var value string
		if json.Unmarshal(raw, &value) != nil || strings.TrimSpace(value) != value || value == "" {
			return false
		}
		for _, ch := range value {
			if ch < 32 || ch == 127 {
				return false
			}
		}
		return true
	}
	// Integer IDs stay in JSON form so values above 2^53 survive a replay.
	if raw[0] < '1' || raw[0] > '9' {
		return false
	}
	for _, ch := range raw {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

// Remove transport causes, which may embed proxy credentials and URL values.
// Preserve typed classifications and cancellation without exposing upstream text.
func reachableError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var upstream *Error
	if errors.As(err, &upstream) {
		copy := *upstream
		copy.Err = nil
		return &copy
	}
	return operationError("reachable request", ErrService, 0, nil)
}
