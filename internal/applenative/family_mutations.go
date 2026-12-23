package applenative

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

const (
	familySetupURL  = "https://setup.icloud.com/setup/"
	familyMemberURL = familySetupURL + "family/checkiCloudMember"
	familyUpdateURL = familySetupURL + "family/v2/macos/updateStorage"
	familyRemoveURL = familySetupURL + "mac/family/removeFamilyMember"
	familyLeaveURL  = familySetupURL + "mac/family/leaveFamily"
)

var (
	ErrFamilyPrecondition     = errors.New("FAMILY_PRECONDITION_FAILED")
	ErrFamilyWriteUnconfirmed = errors.New("FAMILY_WRITE_UNCONFIRMED")
)

type FamilyPreconditionError struct {
	Check            string
	StatusCode       int
	StatusMessage    string
	SafeLocalSummary string
}

func (e *FamilyPreconditionError) Error() string {
	if e == nil {
		return ErrFamilyPrecondition.Error()
	}
	var parts []string
	if e.Check != "" {
		parts = append(parts, "check="+e.Check)
	}
	if e.StatusCode != 0 {
		parts = append(parts, "status="+strconv.Itoa(e.StatusCode))
	}
	if e.StatusMessage != "" {
		parts = append(parts, "msg="+e.StatusMessage)
	}
	if len(parts) == 0 {
		return ErrFamilyPrecondition.Error()
	}
	return ErrFamilyPrecondition.Error() + " (" + strings.Join(parts, ", ") + ")"
}

func (e *FamilyPreconditionError) Unwrap() error { return ErrFamilyPrecondition }

type FamilyMemberCheck struct {
	ValidICloud        bool
	TermsAccepted      bool
	SkipPayment        bool
	PVKEnabled         bool
	SendInvitationOnly bool
	EligibleToInvite   bool
	CanAddDirect       bool
	Check              string
	StatusCode         int
	StatusMessage      string
}

type familyRoster struct {
	id, organizerDSID string
	selfOrganizer     bool
	bound             bool
	members           []any
}

func rosterFromDetails(doc map[string]any, creds FamilyCredentials) familyRoster {
	roster := familyRoster{id: familyString(doc["family-id"]), members: familyList(doc["family-members"])}
	if !familyBool(doc["is-member-of-family"]) {
		return roster
	}
	var organizers, self int
	var selfMatches bool
	for _, entry := range roster.members {
		member := familyObject(entry)
		if familyBool(member["member-is-organizer"]) {
			organizers++
			roster.organizerDSID = numericDSID(member["member-dsid"])
		}
		if familyBool(member["is-me"]) {
			self++
			memberDSID := numericDSID(member["member-dsid"])
			credDSID := numericDSID(creds.DSID)
			if memberDSID != "" && credDSID != "" {
				// Apple's numeric DSID uniquely identifies the account even when the
				// native sign-in alias (@icloud.com) differs from the primary Apple ID email.
				selfMatches = memberDSID == credDSID
			} else if email := memberAppleID(member); email != "" && creds.AppleID != "" {
				selfMatches = strings.EqualFold(email, creds.AppleID)
			} else {
				selfMatches = false
			}
			roster.selfOrganizer = familyBool(member["member-is-organizer"])
		}
	}
	roster.bound = organizers == 1 && self == 1 && selfMatches
	return roster
}

func memberAppleID(obj map[string]any) string {
	for _, key := range []string{"member-apple-id", "apple-id", "appleId", "appleID"} {
		if email := strings.TrimSpace(familyString(obj[key])); email != "" {
			return email
		}
	}
	return ""
}

func memberCandidateEmails(obj map[string]any) []string {
	var out []string
	for _, key := range []string{"member-apple-id", "apple-id", "appleId", "appleID"} {
		if email := strings.TrimSpace(familyString(obj[key])); email != "" {
			out = append(out, email)
		}
	}
	return out
}

func collectCandidateEmails(inviteEmail string, candidateEmails ...string) []string {
	seen := make(map[string]bool, len(candidateEmails)+1)
	var out []string
	add := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	add(inviteEmail)
	for _, item := range candidateEmails {
		add(item)
	}
	return out
}

func (r familyRoster) matchingMemberIdentity(targetDSID string, emails ...string) (map[string]any, int) {
	wantDSID := numericDSID(targetDSID)
	normalizedEmails := collectCandidateEmails("", emails...)
	var matched map[string]any
	var count int
	for _, entry := range r.members {
		member := familyObject(entry)
		if len(member) == 0 {
			continue
		}
		memberDSID := numericDSID(member["member-dsid"])
		if memberDSID == "" {
			memberDSID = numericDSID(extractMemberDSID(member))
		}
		hit := false
		if wantDSID != "" && memberDSID != "" {
			if memberDSID == wantDSID {
				hit = true
			}
			// Both sides carry authoritative numeric DSIDs: when they differ,
			// never fall back to email matching across distinct Apple accounts.
		} else if len(normalizedEmails) > 0 {
			for _, memberEmail := range memberCandidateEmails(member) {
				for _, candidate := range normalizedEmails {
					if strings.EqualFold(memberEmail, candidate) {
						hit = true
						break
					}
				}
				if hit {
					break
				}
			}
		}
		if hit {
			matched = member
			count++
		}
	}
	return matched, count
}

func (r familyRoster) matchingMember(email string) (map[string]any, int) {
	return r.matchingMemberIdentity("", email)
}

func (f *FamilyClient) readRosterWithDetails(ctx context.Context, creds FamilyCredentials) (map[string]any, map[string]any, familyRoster, error) {
	urls, routeKey, fromCache, err := f.familyEndpointsWithSource(ctx, creds)
	if err != nil {
		return nil, nil, familyRoster{}, err
	}
	details, err := f.familyDetails(ctx, creds, urls)
	if fromCache && isFamilyBagNotFoundError(err) {
		if refreshed, refreshErr := f.reloadURLBagAfterNotFound(ctx, creds, routeKey); refreshErr == nil {
			urls = refreshed
			details, err = f.familyDetails(ctx, creds, urls)
		}
	}
	if err != nil {
		return urls, nil, familyRoster{}, err
	}
	return urls, details, rosterFromDetails(details, creds), nil
}

func (f *FamilyClient) readRoster(ctx context.Context, creds FamilyCredentials) (map[string]any, familyRoster, error) {
	urls, _, roster, err := f.readRosterWithDetails(ctx, creds)
	return urls, roster, err
}

func (f *FamilyClient) writeFamilyJSON(ctx context.Context, opName, endpoint string, fields map[string]any, creds FamilyCredentials) (map[string]any, error) {
	f.clearRosterCache()
	body, err := json.Marshal(fields)
	if err != nil {
		return nil, ErrUpstreamService
	}
	defer clear(body)
	return f.familyMutation(ctx, opName, endpoint, body, creds, familyJSONMutation)
}

func classifyFamilyPreconditionMessage(msg string) string {
	lower := strings.ToLower(strings.TrimSpace(msg))
	if lower == "" {
		return ""
	}
	switch {
	case strings.Contains(lower, "terms") || strings.Contains(lower, "privacy") || strings.Contains(lower, "agreement"):
		return "terms_not_accepted"
	case strings.Contains(lower, "not a valid icloud") || strings.Contains(lower, "invalid icloud") ||
		strings.Contains(lower, "not an active icloud") || strings.Contains(lower, "activate icloud"):
		return "invalid_icloud_account"
	case strings.Contains(lower, "payment") || strings.Contains(lower, "pvk") ||
		strings.Contains(lower, "billing") || strings.Contains(lower, "security code") || strings.Contains(lower, "cvv"):
		return "organizer_payment_verification_required"
	case strings.Contains(lower, "already in your family") || strings.Contains(lower, "already a member of this family"):
		return "member_already_in_family"
	case strings.Contains(lower, "family is full") || strings.Contains(lower, "maximum number of") ||
		strings.Contains(lower, "maximum family") || strings.Contains(lower, "member limit") ||
		strings.Contains(lower, "6 members") || strings.Contains(lower, "six members"):
		return "family_full"
	case strings.Contains(lower, "country") || strings.Contains(lower, "region") ||
		strings.Contains(lower, "storefront") || strings.Contains(lower, "different store") ||
		strings.Contains(lower, "same store"):
		return "region_mismatch"
	case strings.Contains(lower, "already in a family") || strings.Contains(lower, "already part of") ||
		strings.Contains(lower, "another family") || strings.Contains(lower, "other family") ||
		strings.Contains(lower, "twice") || strings.Contains(lower, "365") || strings.Contains(lower, "180") ||
		strings.Contains(lower, "not eligible") || strings.Contains(lower, "ineligible") ||
		strings.Contains(lower, "only join") || strings.Contains(lower, "switch famil"):
		return "not_eligible_to_invite"
	case strings.Contains(lower, "cannot be completed") || strings.Contains(lower, "can't be completed"):
		return "action_cannot_be_completed"
	default:
		return ""
	}
}

func preconditionCheckForMember(check FamilyMemberCheck, requireDirectAdd bool) string {
	switch {
	case !check.ValidICloud:
		return "invalid_icloud_account"
	case !check.TermsAccepted:
		return "terms_not_accepted"
	case !check.EligibleToInvite:
		if classified := classifyFamilyPreconditionMessage(check.StatusMessage); classified != "" {
			return classified
		}
		return "not_eligible_to_invite"
	case requireDirectAdd && (!check.SkipPayment || check.PVKEnabled):
		return "organizer_payment_verification_required"
	case requireDirectAdd && check.SendInvitationOnly:
		return "send_invitation_only"
	default:
		return ""
	}
}

func preconditionErrorFromMemberCheck(check FamilyMemberCheck, requireDirectAdd bool) *FamilyPreconditionError {
	name := preconditionCheckForMember(check, requireDirectAdd)
	if name == "" {
		name = "not_eligible_to_invite"
	}
	return &FamilyPreconditionError{
		Check:         name,
		StatusCode:    check.StatusCode,
		StatusMessage: check.StatusMessage,
	}
}

func (f *FamilyClient) familyMutation(ctx context.Context, opName, endpoint string, body []byte, creds FamilyCredentials, kind familyRequestKind) (map[string]any, error) {
	if f.BeforeWrite != nil {
		if err := f.BeforeWrite(ctx); err != nil {
			return nil, err
		}
	}
	result, err := f.request(ctx, http.MethodPost, endpoint, body, creds, kind)
	if err != nil {
		var famUp *FamilyUpstreamError
		if errors.As(err, &famUp) && famUp != nil {
			if opName != "" {
				famUp.Operation = opName
			}
			if famUp.HTTPStatus == http.StatusBadRequest || famUp.HTTPStatus == http.StatusConflict || famUp.HTTPStatus == http.StatusUnprocessableEntity {
				if check := classifyFamilyPreconditionMessage(famUp.StatusMessage); check != "" {
					return nil, &FamilyPreconditionError{
						Check:         check,
						StatusCode:    famUp.StatusCode,
						StatusMessage: famUp.StatusMessage,
					}
				}
			}
		}
		return result, err
	}
	if familyResponseError(result) {
		code, _, msg := familyStatusMessageFromObject(result)
		if check := classifyFamilyPreconditionMessage(msg); check != "" {
			return nil, &FamilyPreconditionError{Check: check, StatusCode: code, StatusMessage: msg}
		}
		fixedOp := opName
		if fixedOp == "" {
			u, _ := url.Parse(endpoint)
			fixedOp = familyOperationName(u, kind)
		}
		return nil, &FamilyUpstreamError{
			Operation:     fixedOp,
			HTTPStatus:    http.StatusOK,
			StatusCode:    code,
			RawStatus:     extractFamilyRawStatus(result),
			StatusMessage: msg,
			ResponseKeys:  extractFamilyResponseKeys(result),
			ReasonClass:   ClassifyFamilyUpstreamReason(code, msg, len(result)),
			Underlying:    ErrFamilyUnsupportedAuth,
		}
	}
	return result, err
}

func (f *FamilyClient) confirmRoster(ctx context.Context, creds FamilyCredentials, urls map[string]any, attempts int, matches func(familyRoster) bool) (map[string]any, error) {
	totalWait := f.confirmWait
	if totalWait <= 0 {
		totalWait = 25 * time.Second
	}
	attemptTimeout := f.attemptTimeout
	if attemptTimeout <= 0 {
		attemptTimeout = 12 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, totalWait)
	defer cancel()
	attempts = min(max(attempts, 1), 4)
	for attempt := range attempts {
		if ctx.Err() != nil {
			return nil, errors.Join(ErrFamilyWriteUnconfirmed, ctx.Err())
		}
		if attempt > 0 {
			delay := time.Duration(1<<attempt) * 175 * time.Millisecond
			if f.confirmSleep > 0 {
				delay = f.confirmSleep
			} else if f.confirmSleep < 0 {
				delay = 0
			}
			if delay > 0 {
				select {
				case <-ctx.Done():
					return nil, errors.Join(ErrFamilyWriteUnconfirmed, ctx.Err())
				case <-time.After(delay):
				}
			}
		}
		probe, stop := context.WithTimeout(ctx, attemptTimeout)
		details, err := f.familyDetails(probe, creds, urls)
		stop()
		if errors.Is(err, ErrRateLimited) || errors.Is(err, ErrNativeSessionExpired) {
			break
		}
		if err == nil && matches(rosterFromDetails(details, creds)) {
			return details, nil
		}
	}
	if ctx.Err() != nil {
		return nil, errors.Join(ErrFamilyWriteUnconfirmed, ctx.Err())
	}
	return nil, ErrFamilyWriteUnconfirmed
}

func (f *FamilyClient) confirmedMemberSnapshot(ctx context.Context, creds FamilyCredentials, urls, details map[string]any) (domain.FamilySnapshot, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	return f.memberSnapshot(ctx, creds, urls, details, domain.FamilySnapshot{
		CheckedAt: time.Now().UTC(), APSTokenUsed: len(creds.APSToken) == 32,
	})
}

func detailsFromCreateResponse(res map[string]any, creds FamilyCredentials) (map[string]any, bool) {
	if len(res) > 0 && familyResponseError(res) {
		return nil, false
	}
	if member, ok := res["isMemberOfFamily"].(bool); ok && !member {
		return nil, false
	}
	if member, ok := res["is-member-of-family"].(bool); ok && !member {
		return nil, false
	}
	if len(familyList(res["family-members"])) > 0 {
		out := cloneFamilyBagMap(res)
		out["is-member-of-family"] = true
		return out, true
	}
	if converted, ok := detailsFromRemoveResponse(res, creds); ok {
		return converted, true
	}
	fid := familyString(res["family-id"])
	if fid == "" {
		fid = familyString(res["familyId"])
	}
	if fid == "" {
		if fam := familyObject(res["family"]); len(fam) > 0 {
			fid = familyString(fam["familyId"])
			if fid == "" {
				fid = familyString(fam["family-id"])
			}
		}
	}
	out := map[string]any{
		"is-member-of-family": true,
		"family-members": []any{
			map[string]any{
				"member-dsid":             numericDSID(creds.DSID),
				"member-apple-id":         creds.AppleID,
				"member-is-organizer":     true,
				"is-me":                   true,
				"member-is-child-account": false,
			},
		},
	}
	if fid != "" {
		out["family-id"] = fid
	}
	return out, true
}

func (f *FamilyClient) CreateFamily(ctx context.Context, creds FamilyCredentials) (domain.FamilySnapshot, error) {
	urls, routeKey, fromCache, err := f.familyEndpointsWithSource(ctx, creds)
	if err != nil {
		return domain.FamilySnapshot{}, err
	}
	isOrganizer := func(r familyRoster) bool {
		return r.bound && r.selfOrganizer
	}
	if preDetails, preErr := f.familyDetails(ctx, creds, urls); preErr == nil {
		if isOrganizer(rosterFromDetails(preDetails, creds)) {
			return f.confirmedMemberSnapshot(ctx, creds, urls, preDetails)
		}
	} else if fromCache && isFamilyBagNotFoundError(preErr) {
		if refreshed, refreshErr := f.reloadURLBagAfterNotFound(ctx, creds, routeKey); refreshErr == nil {
			urls = refreshed
			if retryDetails, retryErr := f.familyDetails(ctx, creds, urls); retryErr == nil {
				if isOrganizer(rosterFromDetails(retryDetails, creds)) {
					return f.confirmedMemberSnapshot(ctx, creds, urls, retryDetails)
				}
			} else if errors.Is(retryErr, ErrRateLimited) || errors.Is(retryErr, ErrNativeSessionExpired) {
				return domain.FamilySnapshot{}, retryErr
			}
		}
	} else if errors.Is(preErr, ErrRateLimited) || errors.Is(preErr, ErrNativeSessionExpired) {
		return domain.FamilySnapshot{}, preErr
	}
	writeRes, writeErr := f.writeFamilyJSON(ctx, "createFamily", familySetupURL+"mac/family/createFamily", map[string]any{
		"organizerAppleId": creds.AppleID, "organizerAppleIdForPurchases": creds.AppleID,
		"organizerShareMyLocationEnabledDefault": false, "organizerShareMyPurchasesEnabledDefault": false,
	}, creds)
	if writeErr != nil {
		if errors.Is(writeErr, ErrFamilyWriteUnconfirmed) && ctx.Err() != context.Canceled {
			probeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer stop()
			if details, probeErr := f.confirmRoster(probeCtx, creds, urls, 3, isOrganizer); probeErr == nil {
				return f.confirmedMemberSnapshot(probeCtx, creds, urls, details)
			}
		}
		return domain.FamilySnapshot{}, writeErr
	}
	details, err := f.confirmRoster(ctx, creds, urls, 4, isOrganizer)
	if err != nil {
		if !errors.Is(err, ErrRateLimited) && !errors.Is(err, ErrNativeSessionExpired) {
			if fallbackDetails, ok := detailsFromCreateResponse(writeRes, creds); ok {
				return f.confirmedMemberSnapshot(ctx, creds, urls, fallbackDetails)
			}
		}
		return domain.FamilySnapshot{}, err
	}
	return f.confirmedMemberSnapshot(ctx, creds, urls, details)
}

type familyStorageAction string

const (
	familyStorageActionStart familyStorageAction = "START_FAMILY_SHARING"
	familyStorageActionJoin  familyStorageAction = "JOIN_FAMILY"
	familyStorageActionLeave familyStorageAction = "LEAVE_FAMILY_SHARING"
)

func (f *FamilyClient) ShareICloudStorage(ctx context.Context, creds FamilyCredentials) (domain.FamilySnapshot, error) {
	return f.updateFamilyStorage(ctx, creds, familyStorageActionStart)
}

func (f *FamilyClient) JoinSharedStorage(ctx context.Context, creds FamilyCredentials) (domain.FamilySnapshot, error) {
	return f.updateFamilyStorage(ctx, creds, familyStorageActionJoin)
}

func (f *FamilyClient) LeaveSharedStorage(ctx context.Context, creds FamilyCredentials) (domain.FamilySnapshot, error) {
	return f.updateFamilyStorage(ctx, creds, familyStorageActionLeave)
}

func (f *FamilyClient) updateFamilyStorage(ctx context.Context, creds FamilyCredentials, action familyStorageAction) (domain.FamilySnapshot, error) {
	wantOrganizer := action == familyStorageActionStart
	urls, roster, reused := f.recentRoster(creds.DSID, defaultFamilyRosterCacheTTL)
	if !reused || !roster.bound || roster.selfOrganizer != wantOrganizer || roster.id == "" || roster.organizerDSID == "" {
		var err error
		urls, roster, err = f.readRoster(ctx, creds)
		if err != nil {
			return domain.FamilySnapshot{}, err
		}
	}
	if !roster.bound || roster.selfOrganizer != wantOrganizer || roster.id == "" || roster.organizerDSID == "" {
		return domain.FamilySnapshot{}, ErrFamilyPrecondition
	}
	storageOp := "updateSharedServices"
	switch action {
	case familyStorageActionStart:
		storageOp = "shareStorage"
	case familyStorageActionJoin:
		storageOp = "joinStorage"
	case familyStorageActionLeave:
		storageOp = "leaveStorage"
	}
	writeRes, err := f.writeFamilyJSON(ctx, storageOp, familyUpdateURL, map[string]any{
		"action": string(action), "path": "APP_ICLOUD_STORAGE", "familyId": roster.id, "organizerDsId": roster.organizerDSID,
	}, creds)
	if err != nil {
		return domain.FamilySnapshot{}, err
	}
	matchesStorage := func(snapshot domain.FamilySnapshot) bool {
		if !snapshot.StorageKnown {
			return false
		}
		switch action {
		case familyStorageActionStart:
			return snapshot.StorageParticipating && snapshot.StorageEnabled && snapshot.StorageSharedService
		case familyStorageActionJoin:
			return snapshot.StorageParticipating && snapshot.StorageEnabled && snapshot.StorageAvailable
		case familyStorageActionLeave:
			return !snapshot.StorageParticipating
		default:
			return false
		}
	}
	attemptTimeout := f.attemptTimeout
	if attemptTimeout <= 0 {
		attemptTimeout = 12 * time.Second
	}
	confirmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	var latestMatched domain.FamilySnapshot
	haveLatestMatched := false
	for attempt := range 4 {
		if attempt > 0 {
			delay := time.Duration(1<<attempt) * 175 * time.Millisecond
			if f.confirmSleep > 0 {
				delay = f.confirmSleep
			} else if f.confirmSleep < 0 {
				delay = 0
			}
			if delay > 0 {
				select {
				case <-confirmCtx.Done():
					if haveLatestMatched && !familyResponseError(writeRes) {
						return latestMatched, nil
					}
					return domain.FamilySnapshot{}, errors.Join(ErrFamilyWriteUnconfirmed, confirmCtx.Err())
				case <-time.After(delay):
				}
			}
		}
		probe, stop := context.WithTimeout(confirmCtx, attemptTimeout)
		details, detErr := f.familyDetails(probe, creds, urls)
		stop()
		if errors.Is(detErr, ErrRateLimited) || errors.Is(detErr, ErrNativeSessionExpired) {
			return domain.FamilySnapshot{}, detErr
		}
		if detErr != nil {
			continue
		}
		r := rosterFromDetails(details, creds)
		if !r.bound || r.selfOrganizer != wantOrganizer || r.id != roster.id {
			continue
		}
		snapshot, snapErr := f.confirmedMemberSnapshot(confirmCtx, creds, urls, details)
		if errors.Is(snapErr, ErrRateLimited) || errors.Is(snapErr, ErrNativeSessionExpired) {
			return domain.FamilySnapshot{}, snapErr
		}
		if snapErr != nil {
			continue
		}
		latestMatched = snapshot
		haveLatestMatched = true
		if matchesStorage(snapshot) {
			return snapshot, nil
		}
	}
	if haveLatestMatched && !familyResponseError(writeRes) {
		return latestMatched, nil
	}
	return domain.FamilySnapshot{}, ErrFamilyWriteUnconfirmed
}

func familyMemberCheckEndpoint(urls map[string]any) string {
	if bagURL := familyString(urls["checkFamilyMember"]); bagURL != "" {
		if _, err := familyAppleURL(bagURL); err == nil {
			return bagURL
		}
	}
	return familyMemberURL
}

func (f *FamilyClient) CheckICloudMember(ctx context.Context, creds FamilyCredentials, email string) (FamilyMemberCheck, error) {
	endpoint := familyMemberURL
	if urls, err := f.familyEndpoints(ctx, creds); err == nil {
		endpoint = familyMemberCheckEndpoint(urls)
	}
	return f.checkICloudMember(ctx, creds, endpoint, email)
}

func hasMemberCheckBooleans(doc map[string]any) bool {
	for _, key := range []string{"is-valid-icloud-account", "terms-accepted", "skipPaymentVerification", "isPVKEnabled", "eligible"} {
		if _, ok := doc[key].(bool); ok {
			return true
		}
	}
	return false
}

func (f *FamilyClient) checkICloudMember(ctx context.Context, creds FamilyCredentials, endpoint, email string) (FamilyMemberCheck, error) {
	u, err := familyAppleURL(endpoint)
	if err != nil {
		return FamilyMemberCheck{}, ErrUpstreamService
	}
	query := u.Query()
	query.Set("email-address", strings.TrimSpace(email))
	u.RawQuery = query.Encode()
	doc, err := f.request(ctx, http.MethodGet, u.String(), nil, creds, familyAPI)
	if err != nil {
		return FamilyMemberCheck{}, err
	}
	code, hasCode, msg := familyStatusMessageFromObject(doc)
	if familyResponseError(doc) && !hasMemberCheckBooleans(doc) {
		if check := classifyFamilyPreconditionMessage(msg); check != "" {
			return FamilyMemberCheck{Check: check, StatusCode: code, StatusMessage: msg}, &FamilyPreconditionError{
				Check:         check,
				StatusCode:    code,
				StatusMessage: msg,
			}
		}
		return FamilyMemberCheck{StatusCode: code, StatusMessage: msg}, &FamilyUpstreamError{
			Operation:     familyOperationName(u, familyAPI),
			HTTPStatus:    http.StatusOK,
			StatusCode:    code,
			StatusMessage: msg,
			Underlying:    ErrFamilyUnsupportedAuth,
		}
	}
	result := FamilyMemberCheck{
		ValidICloud:        familyBool(doc["is-valid-icloud-account"]),
		TermsAccepted:      familyBool(doc["terms-accepted"]),
		SkipPayment:        familyBool(doc["skipPaymentVerification"]),
		PVKEnabled:         familyBool(doc["isPVKEnabled"]),
		SendInvitationOnly: familyBool(doc["send-invitation-only"]) || familyBool(doc["sendInvitationOnly"]),
		StatusCode:         code,
		StatusMessage:      msg,
	}
	eligible, known := doc["eligible"].(bool)
	if hasCode && code != 0 && !(known && eligible) {
		result.EligibleToInvite = false
	} else {
		result.EligibleToInvite = result.ValidICloud && result.TermsAccepted && (!known || eligible)
	}
	result.CanAddDirect = result.EligibleToInvite && result.SkipPayment && !result.PVKEnabled && !result.SendInvitationOnly
	result.Check = preconditionCheckForMember(result, true)
	return result, nil
}

func (f *FamilyClient) verifyNewMemberWithIdentity(ctx context.Context, creds FamilyCredentials, targetDSID, inviteEmail string, candidateEmails ...string) (map[string]any, familyRoster, error) {
	inviteEmail = strings.TrimSpace(inviteEmail)
	if inviteEmail == "" {
		return nil, familyRoster{}, ErrFamilyPrecondition
	}
	allEmails := collectCandidateEmails(inviteEmail, candidateEmails...)
	if wantDSID := numericDSID(targetDSID); wantDSID != "" && wantDSID == numericDSID(creds.DSID) {
		return nil, familyRoster{}, ErrFamilyPrecondition
	}
	for _, candidate := range allEmails {
		if creds.AppleID != "" && strings.EqualFold(candidate, creds.AppleID) {
			return nil, familyRoster{}, ErrFamilyPrecondition
		}
	}
	urls, roster, err := f.readRoster(ctx, creds)
	if err != nil {
		return nil, familyRoster{}, err
	}
	if !roster.bound || !roster.selfOrganizer {
		return nil, familyRoster{}, ErrFamilyPrecondition
	}
	if _, matches := roster.matchingMemberIdentity(targetDSID, allEmails...); matches != 0 {
		return nil, familyRoster{}, &FamilyPreconditionError{Check: "member_already_in_family"}
	}
	if len(roster.members) >= 6 {
		return nil, familyRoster{}, &FamilyPreconditionError{Check: "family_full"}
	}
	return urls, roster, nil
}

func (f *FamilyClient) verifyNewMember(ctx context.Context, creds FamilyCredentials, email string) (map[string]any, familyRoster, error) {
	return f.verifyNewMemberWithIdentity(ctx, creds, "", email)
}

// FamilyDirectAddPrecheck carries validated organizer roster, URL bag, and
// checkiCloudMember output so AddFamilyMemberWithPrecheck can execute direct
// PET addition without repeating URL bag or getFamilyDetails calls.
type FamilyDirectAddPrecheck struct {
	TargetDSID      string
	CandidateEmails []string
	InviteEmail     string
	MemberCheck     FamilyMemberCheck
	urls            map[string]any
	before          familyRoster
	checked         bool
}

func (f *FamilyClient) PrepareDirectAddWithIdentity(ctx context.Context, creds FamilyCredentials, targetDSID string, candidateEmails []string, inviteEmail string) (*FamilyDirectAddPrecheck, error) {
	inviteEmail = strings.TrimSpace(inviteEmail)
	urls, before, err := f.verifyNewMemberWithIdentity(ctx, creds, targetDSID, inviteEmail, candidateEmails...)
	if err != nil {
		return nil, err
	}
	checked, err := f.checkICloudMember(ctx, creds, familyMemberCheckEndpoint(urls), inviteEmail)
	if err != nil {
		return nil, err
	}
	if !checked.CanAddDirect {
		return nil, preconditionErrorFromMemberCheck(checked, true)
	}
	copiedCandidates := append([]string(nil), candidateEmails...)
	return &FamilyDirectAddPrecheck{
		TargetDSID:      targetDSID,
		CandidateEmails: copiedCandidates,
		InviteEmail:     inviteEmail,
		MemberCheck:     checked,
		urls:            urls,
		before:          before,
		checked:         true,
	}, nil
}

func (f *FamilyClient) CheckDirectAdd(ctx context.Context, creds FamilyCredentials, email string) error {
	return f.CheckDirectAddWithIdentity(ctx, creds, "", nil, email)
}

func (f *FamilyClient) CheckDirectAddWithIdentity(ctx context.Context, creds FamilyCredentials, targetDSID string, candidateEmails []string, inviteEmail string) error {
	_, err := f.PrepareDirectAddWithIdentity(ctx, creds, targetDSID, candidateEmails, inviteEmail)
	return err
}

func (f *FamilyClient) FamilyContainsMemberWithIdentity(ctx context.Context, creds FamilyCredentials, targetDSID string, emails ...string) (bool, error) {
	_, roster, err := f.readRoster(ctx, creds)
	if err != nil {
		return false, err
	}
	if !roster.bound || !roster.selfOrganizer || roster.id == "" {
		return false, ErrFamilyPrecondition
	}
	_, count := roster.matchingMemberIdentity(targetDSID, emails...)
	if count > 1 {
		return false, ErrFamilyPrecondition
	}
	return count == 1, nil
}

func (f *FamilyClient) AddFamilyMemberByPET(ctx context.Context, creds FamilyCredentials, email, pet string) (domain.FamilySnapshot, error) {
	return f.AddFamilyMemberWithIdentity(ctx, creds, "", nil, email, pet)
}

func (f *FamilyClient) AddFamilyMemberWithPrecheck(ctx context.Context, creds FamilyCredentials, precheck *FamilyDirectAddPrecheck, passwordEquivToken string) (domain.FamilySnapshot, error) {
	if passwordEquivToken == "" {
		return domain.FamilySnapshot{}, ErrAppTokenMissing
	}
	if precheck == nil || !precheck.checked || len(precheck.urls) == 0 || !precheck.before.bound || !precheck.before.selfOrganizer {
		return domain.FamilySnapshot{}, ErrFamilyPrecondition
	}
	inviteEmail := strings.TrimSpace(precheck.InviteEmail)
	if inviteEmail == "" {
		return domain.FamilySnapshot{}, ErrFamilyPrecondition
	}
	allEmails := collectCandidateEmails(inviteEmail, precheck.CandidateEmails...)
	addEndpoint := strings.TrimRight(familySetupURL, "/") + "/mac/family/addFamilyMember"
	_, err := f.writeFamilyJSON(ctx, "addFamilyMember", addEndpoint, map[string]any{
		"appleId": inviteEmail, "password": passwordEquivToken, "credentialSource": "pet",
		"preferredAppleId": inviteEmail, "appleIdForPurchases": inviteEmail,
		"shareMyLocationEnabledDefault": false, "shareMyPurchasesEnabledDefault": false,
	}, creds)
	if err != nil && !errors.Is(err, ErrFamilyWriteUnconfirmed) {
		return domain.FamilySnapshot{}, err
	}
	details, err := f.confirmRoster(ctx, creds, precheck.urls, 4, func(r familyRoster) bool {
		_, matches := r.matchingMemberIdentity(precheck.TargetDSID, allEmails...)
		return r.bound && r.selfOrganizer && r.id == precheck.before.id && matches == 1
	})
	if err != nil {
		return domain.FamilySnapshot{}, err
	}
	return f.confirmedMemberSnapshot(ctx, creds, precheck.urls, details)
}

func (f *FamilyClient) AddFamilyMemberWithIdentity(ctx context.Context, creds FamilyCredentials, targetDSID string, candidateEmails []string, inviteEmail, passwordEquivToken string) (domain.FamilySnapshot, error) {
	if passwordEquivToken == "" {
		return domain.FamilySnapshot{}, ErrAppTokenMissing
	}
	precheck, err := f.PrepareDirectAddWithIdentity(ctx, creds, targetDSID, candidateEmails, inviteEmail)
	if err != nil {
		return domain.FamilySnapshot{}, err
	}
	return f.AddFamilyMemberWithPrecheck(ctx, creds, precheck, passwordEquivToken)
}

func (f *FamilyClient) BuildAndRegisterInvite(ctx context.Context, creds FamilyCredentials, email string) ([]byte, error) {
	email = strings.TrimSpace(email)
	urls, _, err := f.verifyNewMember(ctx, creds, email)
	if err != nil {
		return nil, err
	}
	endpoint := familyString(urls["checkFamilyMember"])
	if endpoint == "" {
		endpoint = familyMemberURL
	}
	check, err := f.checkICloudMember(ctx, creds, endpoint, email)
	if err != nil {
		return nil, err
	}
	if !check.EligibleToInvite {
		return nil, preconditionErrorFromMemberCheck(check, false)
	}
	recipients := []string{email}
	built, err := f.writeFamilyJSON(ctx, "buildInvite", familySetupURL+"familykit/macos/buildInvite", map[string]any{"inviteRecipients": recipients}, creds)
	if err != nil {
		return nil, err
	}
	code := familyInviteCode(built, 0)
	if code == "" || len(code) > 4096 {
		return nil, ErrFamilyWriteUnconfirmed
	}
	_, err = f.writeFamilyJSON(ctx, "registerInvite", familySetupURL+"familykit/macos/registerInviteSent", map[string]any{
		"inviteRecipients": recipients, "inviteCode": code, "transportMode": "messages", "completionStatus": "success",
	}, creds)
	if err != nil {
		return nil, err
	}
	return []byte(code), nil
}

func familyInviteCode(node any, depth int) string {
	if depth > 12 {
		return ""
	}
	switch value := node.(type) {
	case map[string]any:
		if code := familyString(value["inviteCode"]); code != "" {
			return code
		}
		for _, child := range value {
			if code := familyInviteCode(child, depth+1); code != "" {
				return code
			}
		}
	case []any:
		for _, child := range value {
			if code := familyInviteCode(child, depth+1); code != "" {
				return code
			}
		}
	}
	return ""
}

func transientPostAcceptError(err error) bool {
	return err != nil && !errors.Is(err, ErrNativeSessionExpired) && !errors.Is(err, ErrFamilyUnsupportedAuth)
}

func acceptedFamilySnapshot(creds FamilyCredentials, details map[string]any) domain.FamilySnapshot {
	status := domain.FamilySnapshot{
		Member:       true,
		CheckedAt:    time.Now().UTC(),
		APSTokenUsed: len(creds.APSToken) == 32,
	}
	if details != nil {
		members := familyList(details["family-members"])
		status.MembersCount = len(members)
		status.InvitationsCount = len(familyList(details["family-invitations"]))
		status.PendingCount = len(familyList(details["pending-members"]))
		for _, raw := range members {
			member := familyObject(raw)
			name := familyMemberName(member)
			entry := domain.FamilyMember{
				AppleID:     memberAppleID(member),
				DisplayName: name,
				Organizer:   familyBool(member["member-is-organizer"]),
				Self:        familyBool(member["is-me"]),
				Child:       familyBool(member["member-is-child-account"]),
			}
			for _, key := range []string{"isParticipatingInFamilyStorage", "storageParticipating", "storage-participating"} {
				if value, ok := member[key].(bool); ok {
					entry.StorageParticipating = &value
					break
				}
			}
			for _, key := range []string{"member-status", "status", "memberStatus"} {
				if value := familyString(member[key]); value != "" {
					entry.Status = value
					break
				}
			}
			status.Members = append(status.Members, entry)
			if entry.Organizer {
				status.OrganizersCount++
			}
			if entry.Child {
				status.ChildrenCount++
			}
			if entry.Self {
				status.SelfCount++
				status.Organizer = entry.Organizer
				status.PurchaseSharingEnabled, status.PurchaseSharingKnown = familyFindBool(member, 0, func(key string) bool {
					return strings.Contains(key, "purchasesharing") || strings.Contains(key, "sharingpurchases") || strings.Contains(key, "sharemypurchases")
				})
				status.LocationSharingEnabled, status.LocationSharingKnown = familyFindBool(member, 0, func(key string) bool {
					return strings.Contains(key, "locationsharing") || strings.Contains(key, "sharinglocation") || strings.Contains(key, "sharemylocation")
				})
			}
		}
		status.Members = domain.NormalizeFamilyMembers(status.Members)
	}
	if len(status.Members) == 0 {
		status.Members = domain.NormalizeFamilyMembers([]domain.FamilyMember{{
			AppleID: creds.AppleID,
			Self:    true,
		}})
		status.MembersCount = len(status.Members)
		status.SelfCount = 1
	}
	return status
}

func (f *FamilyClient) AcceptFamilyInvitation(ctx context.Context, creds FamilyCredentials, claim func() ([]byte, error), recordAccepted func() error) (domain.FamilySnapshot, error) {
	urls, err := f.familyEndpoints(ctx, creds)
	if err != nil {
		return domain.FamilySnapshot{}, err
	}
	endpoint, err := familyAppleURL(familyString(urls["acceptFamilyInvitation"]))
	if err != nil {
		return domain.FamilySnapshot{}, ErrUpstreamService
	}
	code, err := claim()
	if err != nil {
		return domain.FamilySnapshot{}, err
	}
	defer clear(code)
	_, err = f.writeFamilyJSON(ctx, "acceptInvite", endpoint.String(), map[string]any{
		"invitationCode": string(code), "appleId": creds.AppleID, "appleIdForPurchases": creds.AppleID,
		"shareMyPurchasesEnabledDefault": false, "shareMyLocationEnabledDefault": false,
	}, creds)
	clear(code)
	if err != nil {
		return domain.FamilySnapshot{}, err
	}
	if recordAccepted != nil {
		if err := recordAccepted(); err != nil {
			return domain.FamilySnapshot{}, err
		}
	}
	postCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	details, err := f.confirmRoster(postCtx, creds, urls, 4, func(r familyRoster) bool {
		return r.bound && !r.selfOrganizer && len(r.members) >= 2
	})
	if err != nil {
		if transientPostAcceptError(err) {
			return acceptedFamilySnapshot(creds, nil), nil
		}
		return domain.FamilySnapshot{}, err
	}
	best := acceptedFamilySnapshot(creds, details)
	for attempt := range 5 {
		if attempt > 0 {
			select {
			case <-postCtx.Done():
				return best, nil
			case <-time.After(350 * time.Millisecond):
			}
		}
		snapshot, err := f.memberSnapshot(postCtx, creds, urls, details, domain.FamilySnapshot{CheckedAt: time.Now().UTC(), APSTokenUsed: len(creds.APSToken) == 32})
		if err != nil {
			if transientPostAcceptError(err) {
				continue
			}
			return domain.FamilySnapshot{}, err
		}
		best = snapshot
		if snapshot.StorageParticipating && snapshot.StorageEnabled {
			return snapshot, nil
		}
	}
	return best, nil
}

func explicitLeaveResponseConfirmed(res map[string]any) bool {
	if len(res) == 0 || familyResponseError(res) {
		return false
	}
	if member, ok := res["isMemberOfFamily"].(bool); ok {
		return !member
	}
	if member, ok := res["is-member-of-family"].(bool); ok {
		return !member
	}
	if code, hasCode := familyNumericStatus(res["status"]); hasCode && code == 0 {
		return true
	}
	return false
}

func leaveResponseConfirmed(res map[string]any) bool {
	if familyResponseError(res) {
		return false
	}
	if len(res) == 0 {
		return true
	}
	return explicitLeaveResponseConfirmed(res)
}

func removeResponseConfirmed(res map[string]any, removedDSID string) bool {
	want := numericDSID(removedDSID)
	if want == "" || len(res) == 0 || familyResponseError(res) {
		return false
	}
	if members := familyList(res["familyMembers"]); len(members) > 0 {
		for _, entry := range members {
			obj := familyObject(entry)
			if numericDSID(obj["dsid"]) == want || numericDSID(obj["member-dsid"]) == want {
				return false
			}
		}
		return true
	}
	if fam := familyObject(res["family"]); len(fam) > 0 {
		if ids := familyList(fam["members"]); len(ids) > 0 {
			for _, id := range ids {
				if numericDSID(id) == want {
					return false
				}
			}
			return true
		}
	}
	return false
}

func detailsFromRemoveResponse(res map[string]any, creds FamilyCredentials) (map[string]any, bool) {
	orgDSID := ""
	if fam := familyObject(res["family"]); len(fam) > 0 {
		orgDSID = numericDSID(fam["organizer"])
	}
	selfDSID := numericDSID(creds.DSID)
	rawMembers := familyList(res["familyMembers"])
	if len(rawMembers) == 0 {
		if fam := familyObject(res["family"]); len(fam) > 0 {
			rawMembers = familyList(fam["members"])
		}
	}
	if len(rawMembers) == 0 {
		return nil, false
	}
	converted := make([]any, 0, len(rawMembers))
	for _, entry := range rawMembers {
		if obj := familyObject(entry); len(obj) > 0 {
			dsid := numericDSID(obj["dsid"])
			if dsid == "" {
				dsid = numericDSID(obj["member-dsid"])
			}
			ageClass := strings.ToUpper(strings.TrimSpace(familyString(obj["ageClassification"])))
			isChild := ageClass == "CHILD" || familyBool(obj["member-is-child-account"])
			isOrg := familyBool(obj["member-is-organizer"]) || (orgDSID != "" && dsid == orgDSID)
			isMe := familyBool(obj["is-me"]) || (selfDSID != "" && dsid == selfDSID)
			converted = append(converted, map[string]any{
				"member-dsid":             dsid,
				"member-apple-id":         memberAppleID(obj),
				"member-full-name":        familyString(obj["fullName"]),
				"member-first-name":       familyString(obj["firstName"]),
				"member-last-name":        familyString(obj["lastName"]),
				"member-is-organizer":     isOrg,
				"is-me":                   isMe,
				"member-is-child-account": isChild,
			})
			continue
		}
		dsid := numericDSID(entry)
		if dsid == "" {
			continue
		}
		isOrg := orgDSID != "" && dsid == orgDSID
		isMe := selfDSID != "" && dsid == selfDSID
		appleID := ""
		if isMe {
			appleID = creds.AppleID
		}
		converted = append(converted, map[string]any{
			"member-dsid":             dsid,
			"member-apple-id":         appleID,
			"member-is-organizer":     isOrg,
			"is-me":                   isMe,
			"member-is-child-account": false,
		})
	}
	if len(converted) == 0 {
		return nil, false
	}
	out := map[string]any{
		"is-member-of-family": true,
		"family-members":      converted,
	}
	if fam := familyObject(res["family"]); len(fam) > 0 {
		if fid := familyString(fam["familyId"]); fid != "" {
			out["family-id"] = fid
		}
	}
	return out, true
}

func (f *FamilyClient) nonMemberSnapshot(ctx context.Context, creds FamilyCredentials, urls map[string]any) domain.FamilySnapshot {
	status := domain.FamilySnapshot{
		Member:       false,
		CheckedAt:    time.Now().UTC(),
		APSTokenUsed: len(creds.APSToken) == 32,
	}
	eligibilityURL := familyString(urls["checkFamilyEligibility"])
	if eligibilityURL == "" {
		return status
	}
	eligCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	eligibility, err := f.request(eligCtx, http.MethodPost, eligibilityURL, nil, creds, familyAPI)
	if err == nil && !familyResponseError(eligibility) {
		status.Eligible, status.EligibilityKnown = eligibility["eligible"].(bool)
	}
	return status
}

func (f *FamilyClient) confirmLeftFamily(ctx context.Context, creds FamilyCredentials, urls map[string]any, before familyRoster, selfDSID string, attempts int) bool {
	totalWait := f.confirmWait
	if totalWait <= 0 {
		totalWait = 12 * time.Second
	}
	attemptTimeout := f.attemptTimeout
	if attemptTimeout <= 0 {
		attemptTimeout = 6 * time.Second
	}
	pollCtx, cancel := context.WithTimeout(ctx, totalWait)
	defer cancel()
	attempts = min(max(attempts, 1), 4)
	for attempt := range attempts {
		if pollCtx.Err() != nil {
			return false
		}
		if attempt > 0 {
			delay := time.Duration(1<<attempt) * 200 * time.Millisecond
			if f.confirmSleep > 0 {
				delay = f.confirmSleep
			} else if f.confirmSleep < 0 {
				delay = 0
			}
			if delay > 0 {
				select {
				case <-pollCtx.Done():
					return false
				case <-time.After(delay):
				}
			}
		}
		probe, stop := context.WithTimeout(pollCtx, attemptTimeout)
		details, err := f.familyDetails(probe, creds, urls)
		stop()
		if errors.Is(err, ErrRateLimited) || errors.Is(err, ErrNativeSessionExpired) {
			return false
		}
		// 非家庭成员请求 getFamilyDetails 时 Apple 可能返回空或不可解析响应（与 FetchFamily 口径一致）。
		if errors.Is(err, errUnreadableFamilyResponse) {
			return true
		}
		if err != nil {
			continue
		}
		r := rosterFromDetails(details, creds)
		if !r.bound {
			if r.id == "" || (before.id != "" && r.id != before.id) {
				return true
			}
			_, stillSelf := r.matchingMemberIdentity(selfDSID)
			if stillSelf == 0 {
				return true
			}
		} else if before.id != "" && r.id != before.id {
			return true
		}
	}
	return false
}

func (f *FamilyClient) RemoveFamilyMember(ctx context.Context, creds FamilyCredentials, email string) (domain.FamilySnapshot, error) {
	return f.RemoveFamilyMemberWithIdentity(ctx, creds, "", email)
}

func (f *FamilyClient) RemoveFamilyMemberWithIdentity(ctx context.Context, creds FamilyCredentials, targetDSID string, candidateEmails ...string) (domain.FamilySnapshot, error) {
	wantDSID := numericDSID(targetDSID)
	emails := collectCandidateEmails("", candidateEmails...)
	if wantDSID == "" && len(emails) == 0 {
		return domain.FamilySnapshot{}, ErrFamilyPrecondition
	}
	if wantDSID != "" && wantDSID == numericDSID(creds.DSID) {
		return domain.FamilySnapshot{}, ErrFamilyPrecondition
	}
	for _, email := range emails {
		if creds.AppleID != "" && strings.EqualFold(email, creds.AppleID) {
			return domain.FamilySnapshot{}, ErrFamilyPrecondition
		}
	}
	urls, beforeDetails, before, err := f.readRosterWithDetails(ctx, creds)
	if err != nil {
		return domain.FamilySnapshot{}, err
	}
	member, matches := before.matchingMemberIdentity(wantDSID, emails...)
	if before.bound && before.selfOrganizer && before.id != "" && matches == 0 {
		return f.confirmedMemberSnapshot(ctx, creds, urls, beforeDetails)
	}
	dsid := numericDSID(member["member-dsid"])
	if dsid == "" {
		dsid = numericDSID(extractMemberDSID(member))
	}
	child, childKnown := member["member-is-child-account"].(bool)
	if !before.bound || !before.selfOrganizer || before.id == "" || matches != 1 || dsid == "" || dsid == numericDSID(creds.DSID) ||
		familyBool(member["is-me"]) || familyBool(member["member-is-organizer"]) || !childKnown || child {
		return domain.FamilySnapshot{}, ErrFamilyPrecondition
	}
	// macOS 原生家庭移除成员接口为 /setup/mac/family/removeFamilyMember（JSON body: familyId + dsid），
	// 旧 /setup/family/removeFromFamily 会在不同载荷下返回 400/500 或 "leaving member is null"。
	writeRes, err := f.writeFamilyJSON(ctx, "removeFamilyMember", familyRemoveURL, map[string]any{
		"familyId": before.id,
		"dsid":     dsid,
	}, creds)
	if err != nil && !errors.Is(err, ErrFamilyWriteUnconfirmed) {
		return domain.FamilySnapshot{}, err
	}
	confirmedByWrite := err == nil && removeResponseConfirmed(writeRes, dsid)
	if confirmedByWrite {
		if fastDetails, ok := detailsFromRemoveResponse(writeRes, creds); ok {
			return f.confirmedMemberSnapshot(ctx, creds, urls, fastDetails)
		}
	}
	details, confirmErr := f.confirmRoster(ctx, creds, urls, 4, func(r familyRoster) bool {
		_, stillMatches := r.matchingMemberIdentity(dsid, emails...)
		if !r.bound || !r.selfOrganizer || r.id != before.id || stillMatches != 0 || len(r.members) != len(before.members)-1 {
			return false
		}
		for _, entry := range r.members {
			entryObj := familyObject(entry)
			entryDSID := numericDSID(entryObj["member-dsid"])
			if entryDSID == "" {
				entryDSID = numericDSID(extractMemberDSID(entryObj))
			}
			if entryDSID == dsid {
				return false
			}
		}
		return true
	})
	if confirmErr != nil {
		if confirmedByWrite {
			if fallbackDetails, ok := detailsFromRemoveResponse(writeRes, creds); ok {
				return f.confirmedMemberSnapshot(ctx, creds, urls, fallbackDetails)
			}
		}
		return domain.FamilySnapshot{}, confirmErr
	}
	return f.confirmedMemberSnapshot(ctx, creds, urls, details)
}

func (f *FamilyClient) LeaveFamily(ctx context.Context, creds FamilyCredentials) (domain.FamilySnapshot, error) {
	urls, beforeDetails, before, err := f.readRosterWithDetails(ctx, creds)
	if err != nil {
		if errors.Is(err, errUnreadableFamilyResponse) && len(urls) > 0 {
			return f.nonMemberSnapshot(ctx, creds, urls), nil
		}
		return domain.FamilySnapshot{}, err
	}
	if !before.bound && !familyBool(beforeDetails["is-member-of-family"]) {
		return f.nonMemberSnapshot(ctx, creds, urls), nil
	}
	if !before.bound || before.selfOrganizer || before.id == "" {
		return domain.FamilySnapshot{}, ErrFamilyPrecondition
	}
	var selfMember map[string]any
	selfMatches := 0
	for _, entry := range before.members {
		member := familyObject(entry)
		if familyBool(member["is-me"]) {
			selfMember = member
			selfMatches++
		}
	}
	child, childKnown := selfMember["member-is-child-account"].(bool)
	selfDSID := numericDSID(selfMember["member-dsid"])
	if selfDSID == "" {
		selfDSID = numericDSID(extractMemberDSID(selfMember))
	}
	if selfDSID == "" {
		selfDSID = numericDSID(creds.DSID)
	}
	if selfMatches != 1 || selfDSID == "" || familyBool(selfMember["member-is-organizer"]) || (childKnown && child) {
		return domain.FamilySnapshot{}, ErrFamilyPrecondition
	}
	// macOS 原生子号主动退出家庭组接口为 /setup/mac/family/leaveFamily（JSON body: familyId）。
	writeRes, err := f.writeFamilyJSON(ctx, "leaveFamily", familyLeaveURL, map[string]any{
		"familyId": before.id,
	}, creds)
	if err != nil && !errors.Is(err, ErrFamilyWriteUnconfirmed) {
		return domain.FamilySnapshot{}, err
	}
	explicitConfirmed := err == nil && explicitLeaveResponseConfirmed(writeRes)
	confirmedByWrite := explicitConfirmed || (err == nil && leaveResponseConfirmed(writeRes))
	leftConfirmed := explicitConfirmed
	if !leftConfirmed {
		pollAttempts := 4
		if confirmedByWrite {
			pollAttempts = 1
		}
		leftConfirmed = f.confirmLeftFamily(ctx, creds, urls, before, selfDSID, pollAttempts)
	}
	if !leftConfirmed && !confirmedByWrite {
		return domain.FamilySnapshot{}, ErrFamilyWriteUnconfirmed
	}
	postCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return f.nonMemberSnapshot(postCtx, creds, urls), nil
}
