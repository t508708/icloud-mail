package applefamily

import (
	"context"
	"crypto/rand"
	"errors"
	"maps"
	"net/http"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

var (
	ErrICloudMailInvalidFormat   = applenative.ErrICloudMailInvalidFormat
	ErrICloudMailUnavailable     = applenative.ErrICloudMailUnavailable
	ErrICloudMailAlreadyCreated  = errors.New("ICLOUD_MAIL_ALREADY_CREATED")
	ErrICloudMailCreationPending = errors.New("ICLOUD_MAIL_UNCONFIRMED")
	ErrICloudMailBridgeRequired  = errors.New("ICLOUD_MAIL_SETUP_BRIDGE_REQUIRED")
	ErrICloudTermsStillPending   = errors.New("ICLOUD_TERMS_STILL_PENDING")
	ErrHMEForwardingUnavailable  = errors.New("HME_FORWARDING_UNAVAILABLE")
)

const (
	nativeSetupConfirmedAtKey = "nativeSetupConfirmedAt"
	nativeMailConfirmedAtKey  = "nativeMailConfirmedAt"
)

func stampNativeSetupConfirmedAt(urls map[string]string, ts time.Time) {
	if urls == nil || ts.IsZero() {
		return
	}
	urls[nativeSetupConfirmedAtKey] = ts.UTC().Format(time.RFC3339Nano)
}

func stampNativeMailConfirmedAt(urls map[string]string, ts time.Time) {
	if urls == nil || ts.IsZero() {
		return
	}
	urls[nativeMailConfirmedAtKey] = ts.UTC().Format(time.RFC3339Nano)
}

func nativeURLsHaveExplicitMailState(urls map[string]string) bool {
	if len(urls) == 0 {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(urls["mailAvailable"]), "false") {
		return true
	}
	for _, key := range []string{"nativeICloudAlias", "mailPrimaryEmail"} {
		if isAppleICloudMailboxAddress(urls[key]) {
			return true
		}
	}
	return false
}

func nativeSetupConfirmedTime(conn *familyConnection) time.Time {
	if conn == nil {
		return time.Time{}
	}
	if raw := strings.TrimSpace(conn.secrets.ServiceDataURLs[nativeSetupConfirmedAtKey]); raw != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil && !parsed.IsZero() {
			return parsed.UTC()
		}
	}
	if !conn.secrets.UpdatedAt.IsZero() {
		return conn.secrets.UpdatedAt.UTC()
	}
	if conn.session.LastValidatedAt != nil && !conn.session.LastValidatedAt.IsZero() {
		return conn.session.LastValidatedAt.UTC()
	}
	if !conn.session.UpdatedAt.IsZero() {
		return conn.session.UpdatedAt.UTC()
	}
	if !conn.secrets.AuthenticatedAt.IsZero() {
		return conn.secrets.AuthenticatedAt.UTC()
	}
	return time.Time{}
}

func nativeMailConfirmedTime(conn *familyConnection) time.Time {
	if conn == nil {
		return time.Time{}
	}
	if raw := strings.TrimSpace(conn.secrets.ServiceDataURLs[nativeMailConfirmedAtKey]); raw != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil && !parsed.IsZero() {
			return parsed.UTC()
		}
	}
	if !nativeURLsHaveExplicitMailState(conn.secrets.ServiceDataURLs) {
		return time.Time{}
	}
	return nativeSetupConfirmedTime(conn)
}

func bridgeTermsTime(res hmesync.ICloudMailBridgeResult) time.Time {
	return res.EffectiveTermsUpdatedAt()
}

func bridgeMailTime(res hmesync.ICloudMailBridgeResult) time.Time {
	return res.EffectiveMailUpdatedAt()
}

func nativeCachedTermsFlag(urls map[string]string) (termsNeeded bool, known bool) {
	raw := strings.TrimSpace(urls["nativeTermsUpdateNeeded"])
	if raw == "" {
		raw = strings.TrimSpace(urls["nativeTermsNeeded"])
	}
	switch {
	case strings.EqualFold(raw, "true"):
		return true, true
	case strings.EqualFold(raw, "false"):
		return false, true
	default:
		return false, false
	}
}

func nativeCachedAccountActivated(urls map[string]string) (activated bool, known bool) {
	raw := strings.TrimSpace(urls["nativeAccountActivated"])
	switch {
	case strings.EqualFold(raw, "true"):
		return true, true
	case strings.EqualFold(raw, "false"):
		return false, true
	default:
		return false, false
	}
}

func isSetupRateLimitedError(err error) bool {
	return errors.Is(err, applenative.ErrRateLimited) ||
		errors.Is(err, hmesync.ErrRateLimited) ||
		errors.Is(err, hmesync.ErrHMEConnectionRetryWait) ||
		errors.Is(err, apple.ErrRateLimited) ||
		apple.IsRateLimited(err)
}

func isFatalSetupAccountIdentityError(err error) bool {
	if err == nil {
		return false
	}
	switch hmesync.Code(err) {
	case hmesync.CodeAccountChanged, hmesync.CodeAccountMismatch, hmesync.CodeAccountDisabled:
		return true
	}
	return errors.Is(err, store.ErrNativeAccountChanged) ||
		hmesync.HasAccountNotFoundOutsideLoginRequired(err) ||
		errors.Is(err, store.ErrAccountDisabled) ||
		errors.Is(err, store.ErrICloudMailboxRequired) ||
		errors.Is(err, ErrAccountUnavailable) ||
		errors.Is(err, hmesync.ErrAccountChanged) ||
		errors.Is(err, hmesync.ErrAccountMismatch) ||
		errors.Is(err, hmesync.ErrAccountDisabled)
}

func isFatalSetupAccountOrContextError(err error) bool {
	if isFatalSetupAccountIdentityError(err) {
		return true
	}
	return errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

// ICloudMailSetupBridge is an optional extension implemented by *hmesync.Service
// so Setup/MCCGateway steps that require X-APPLE-WEBAUTH-SETUP cookies can
// transparently bridge using saved credentials and local virtual-device 2FA.
type ICloudMailSetupBridge interface {
	BridgeInspectICloudMailSetup(ctx context.Context, accountID int64, refresh bool) (hmesync.ICloudMailBridgeResult, bool, error)
	BridgeAcceptICloudTermsAndSuggestions(ctx context.Context, ownerAdminID, accountID int64, password string, useSavedCredentials, useLocalDeviceCode bool, preferredRegion, locale string) (hmesync.ICloudMailBridgeResult, error)
	BridgeVerifyICloudActivation(ctx context.Context, ownerAdminID, accountID int64, challengeID, action, code, method string, phoneID int64, locale string) (hmesync.ICloudMailBridgeResult, error)
	BridgeCheckICloudEmailAvailability(ctx context.Context, accountID int64, email string) (apple.EmailAvailabilityResult, error)
	BridgeActivateICloudEmail(ctx context.Context, accountID int64, email, patternID string) (string, string, time.Time, error)
}

func (s *Service) icloudMailBridge() ICloudMailSetupBridge {
	if bridge, ok := s.forwarding.(ICloudMailSetupBridge); ok {
		return bridge
	}
	return nil
}

type foregroundAuthGate interface {
	BeginForegroundAuth() func()
}

func (s *Service) beginForegroundAuth() func() {
	if s != nil {
		if gate, ok := s.forwarding.(foregroundAuthGate); ok && gate != nil {
			return gate.BeginForegroundAuth()
		}
	}
	return func() {}
}

type accountRepairSetupBridge interface {
	BridgeAcceptTermsPre2FA(ctx context.Context, accountID int64, password, preferredRegion, locale string) (bool, error)
	BridgeStartAccountRepair(ctx context.Context, ownerAdminID, accountID int64, password string, useSavedCredentials, useLocalDeviceCode bool, preferredRegion, locale string) (hmesync.ICloudMailBridgeResult, error)
	BridgeVerifyAccountRepair(ctx context.Context, ownerAdminID, accountID int64, challengeID, action, code, method string, phoneID int64, locale string) (hmesync.ICloudMailBridgeResult, error)
}

func (s *Service) accountRepairBridge() accountRepairSetupBridge {
	if bridge, ok := s.forwarding.(accountRepairSetupBridge); ok {
		return bridge
	}
	return nil
}

type ICloudMailSuggestionDTO struct {
	PatternID string `json:"pattern_id"`
	Email     string `json:"email"`
}

type HMEForwardingTargetDTO struct {
	Email    string `json:"email"`
	Kind     string `json:"kind"`
	Selected bool   `json:"selected"`
}

type AccountHMEForwardingState struct {
	HMEForwardStatus          string                   `json:"hme_forward_status,omitempty"`
	HMEForwardTarget          string                   `json:"hme_forward_target,omitempty"`
	AccountID                 int64                    `json:"account_id"`
	AccountEmail              string                   `json:"account_email"`
	AppleLoginID              string                   `json:"apple_login_id,omitempty"`
	ICloudEmail               string                   `json:"icloud_email,omitempty"`
	FamilySharedStorageActive bool                     `json:"family_shared_storage_active"`
	HMEAvailable              bool                     `json:"hme_available"`
	Complete                  bool                     `json:"complete"`
	SelectedForwardTo         string                   `json:"selected_forward_to,omitempty"`
	Targets                   []HMEForwardingTargetDTO `json:"targets"`
}

type ICloudMailAvailabilityState struct {
	Email       string `json:"email"`
	LocalPart   string `json:"local_part"`
	ValidFormat bool   `json:"valid_format"`
	Available   bool   `json:"available"`
	Reason      string `json:"reason,omitempty"`
}

type ICloudMailSetupState struct {
	MailCreationState         string                         `json:"mail_creation_state,omitempty"`
	CandidateEmail            string                         `json:"candidate_email,omitempty"`
	HMEForwardStatus          string                         `json:"hme_forward_status,omitempty"`
	HMEForwardTarget          string                         `json:"hme_forward_target,omitempty"`
	AccountID                 int64                          `json:"account_id"`
	AccountEmail              string                         `json:"account_email"`
	AppleLoginID              string                         `json:"apple_login_id"`
	Region                    string                         `json:"region"`
	Status                    string                         `json:"status"`
	ICloudActivated           bool                           `json:"icloud_activated"`
	TermsAccepted             bool                           `json:"terms_accepted"`
	TermsUpdateNeeded         bool                           `json:"terms_update_needed"`
	HasICloudMailbox          bool                           `json:"has_icloud_mailbox"`
	ICloudEmail               string                         `json:"icloud_email,omitempty"`
	CreatedEmail              string                         `json:"created_email,omitempty"`
	Transport                 string                         `json:"transport"`
	LocalCodeEligible         bool                           `json:"local_code_eligible"`
	SavedCredentialsReady     bool                           `json:"saved_credentials_ready"`
	AutoVerified              bool                           `json:"auto_verified,omitempty"`
	Suggestions               []ICloudMailSuggestionDTO      `json:"suggestions"`
	FamilySharedStorageActive bool                           `json:"family_shared_storage_active"`
	HMEAvailable              bool                           `json:"hme_available"`
	HMETargetsComplete        bool                           `json:"hme_targets_complete"`
	HMESelectedForwardTo      string                         `json:"hme_selected_forward_to,omitempty"`
	HMETargets                []HMEForwardingTargetDTO       `json:"hme_targets"`
	HMEForwardSyncPending     bool                           `json:"hme_forward_sync_pending,omitempty"`
	HMEForwardSyncWarning     string                         `json:"hme_forward_sync_warning,omitempty"`
	ChallengeID               string                         `json:"challenge_id,omitempty"`
	Verification              *hmesync.WebVerificationInfo   `json:"verification,omitempty"`
	Method                    string                         `json:"method,omitempty"`
	PhoneID                   int                            `json:"phone_id,omitempty"`
	Phones                    []hmesync.WebVerificationPhone `json:"phones,omitempty"`
	CodeSent                  bool                           `json:"code_sent,omitempty"`
	TrustedDeviceCount        int                            `json:"trusted_device_count,omitempty"`
	TrustedDeviceNames        []string                       `json:"trusted_device_names,omitempty"`
	NoTrustedDevices          bool                           `json:"no_trusted_devices,omitempty"`
}

type ICloudMailActivateInput struct {
	Password            []byte
	UseSavedCredentials bool
	UseLocalDeviceCode  bool
	Locale              string
}

type ICloudMailVerifyInput struct {
	ChallengeID string
	Action      string
	Code        string
	Method      string
	PhoneID     int64
	Locale      string
}

type ICloudMailCreateInput struct {
	Email             string
	PatternID         string
	SetAsHMEForwardTo bool
}

func isAppleICloudMailboxAddress(raw string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasSuffix(trimmed, "@icloud.com") ||
		strings.HasSuffix(trimmed, "@me.com") ||
		strings.HasSuffix(trimmed, "@mac.com")
}

// attachFreshSetupHeaders wires a dynamic per-hop Anisette OTP header provider onto
// setupClient whenever a real provider and persisted device identity are available,
// falling back smoothly to static fallbackHeaders in unit tests without sidecar/providers.
func (s *Service) attachFreshSetupHeaders(
	ctx context.Context,
	accountID int64,
	transport http.RoundTripper,
	fallbackHeaders map[string]string,
	setupClient *applenative.ICloudMailSetupClient,
) {
	_ = fallbackHeaders
	if s == nil || setupClient == nil || accountID <= 0 || s.repo == nil || s.cipher == nil {
		return
	}
	if s.headers == nil && s.sidecar == nil {
		return
	}
	account, accErr := s.repo.GetAccount(ctx, accountID)
	if accErr != nil {
		return
	}
	device, devErr := s.repo.GetNativeDevice(ctx, accountID)
	if devErr != nil || device.DeviceCiphertext == "" {
		return
	}
	identity, idErr := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(account))
	if idErr != nil {
		return
	}
	useSidecar := device.Provider == "sidecar_adi"
	if useSidecar {
		if s.sidecar == nil || identity.IdentifierB64 == "" || identity.SerialNumber == "" {
			return
		}
		pt, ptErr := s.apsPushToken(ctx, accountID, identity.APSTokenB64)
		if ptErr != nil || len(pt) != 32 {
			clear(pt)
			return
		}
		clear(pt)
	} else if s.headers == nil || len(s.cfg.AnisetteServers) == 0 {
		return
	}
	nativeRegion, _ := ctx.Value(nativeRegionContextKey{}).(string)
	nativeRegion = strings.TrimSpace(nativeRegion)
	if nativeRegion == "" {
		nativeRegion = strings.TrimSpace(s.resolveAccountNativeRegion(ctx, accountID))
	}
	preserveRemotePersona := device.Provider != "sidecar_adi" && (device.Provider == "remote_v3" || identity.AdiPBB64 != "")
	setupClient.SetHeaderSource(func(callCtx context.Context) (map[string]string, error) {
		if nativeRegion != "" {
			if existing, _ := callCtx.Value(nativeRegionContextKey{}).(string); strings.TrimSpace(existing) == "" {
				callCtx = context.WithValue(callCtx, nativeRegionContextKey{}, nativeRegion)
			}
		}
		pt, ptErr := s.apsPushToken(callCtx, accountID, identity.APSTokenB64)
		if ptErr != nil {
			return nil, ptErr
		}
		defer clear(pt)
		fresh, hErr := s.resolveAnisetteHeaders(callCtx, accountID, identity, pt, transport)
		if hErr != nil {
			return nil, hErr
		}
		return s.accountDeviceHeadersMode(callCtx, accountID, identity, maps.Clone(fresh), preserveRemotePersona), nil
	})
}

func normalizeSetupRegion(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "cn") {
		return "cn"
	}
	return "global"
}

func convertNativeSuggestions(items []applenative.NativeEmailSuggestion) []ICloudMailSuggestionDTO {
	out := make([]ICloudMailSuggestionDTO, 0, len(items))
	for _, item := range items {
		if email := strings.TrimSpace(item.Email); email != "" {
			out = append(out, ICloudMailSuggestionDTO{
				PatternID: strings.TrimSpace(item.PatternID),
				Email:     email,
			})
		}
	}
	return out
}

func convertAppleSuggestions(items []apple.EmailSuggestion) []ICloudMailSuggestionDTO {
	out := make([]ICloudMailSuggestionDTO, 0, len(items))
	for _, item := range items {
		if email := strings.TrimSpace(item.Email); email != "" {
			out = append(out, ICloudMailSuggestionDTO{
				PatternID: strings.TrimSpace(item.PatternID),
				Email:     email,
			})
		}
	}
	return out
}

func applyBridgeVerificationMeta(state *ICloudMailSetupState, v *hmesync.WebVerificationInfo) {
	state.Verification = v
	if v == nil {
		return
	}
	state.Method = v.Method
	state.PhoneID = int(v.SelectedPhoneID)
	if state.PhoneID == 0 {
		state.PhoneID = int(v.PhoneID)
	}
	if len(v.TrustedPhones) > 0 {
		state.Phones = v.TrustedPhones
	} else {
		state.Phones = v.Phones
	}
	state.CodeSent = v.Sent
	state.TrustedDeviceCount = v.TrustedDeviceCount
	state.TrustedDeviceNames = v.TrustedDeviceNames
	state.NoTrustedDevices = v.NoTrustedDevices
	if v.LocalCodeEligible {
		state.LocalCodeEligible = true
	}
}

func (s *Service) checkICloudMailAccount(ctx context.Context, accountID int64) (domain.Account, error) {
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return domain.Account{}, err
	}
	if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return domain.Account{}, ErrAccountUnavailable
	}
	return account, nil
}

func (s *Service) isFamilySharedStorageActive(ctx context.Context, account domain.Account) bool {
	snap, err := s.repo.GetFamilySnapshot(ctx, account.ID)
	if err != nil {
		return false
	}
	if snap.Organizer && snap.StorageParticipating && snap.StorageEnabled && snap.StorageSharedService {
		return true
	}
	return snap.Member && snap.StorageParticipating && snap.StorageEnabled
}

func (s *Service) hasActiveICloudPlusCapability(ctx context.Context, account domain.Account) bool {
	if s.isFamilySharedStorageActive(ctx, account) {
		return true
	}
	plus, err := s.savedCapabilityPlus(ctx, account)
	if err != nil {
		return false
	}
	return plus.Subscription.Present || plus.Storage.PaidBytes > 0
}

func resolveCachedICloudMailbox(
	account domain.Account,
	urls map[string]string,
	nativeConfirmedAt time.Time,
	webRes hmesync.ICloudMailBridgeResult,
	hasWeb bool,
) (email string, hasMailbox bool, fromAccountFallback bool) {
	nativeExplicitNoMail := false
	var nativeEmail string
	if len(urls) > 0 {
		if strings.EqualFold(strings.TrimSpace(urls["mailAvailable"]), "false") {
			nativeExplicitNoMail = true
		} else {
			for _, key := range []string{"nativeICloudAlias", "mailPrimaryEmail"} {
				if candidate := strings.ToLower(strings.TrimSpace(urls[key])); isAppleICloudMailboxAddress(candidate) {
					nativeEmail = candidate
					break
				}
			}
		}
	}
	nativeKnown := nativeExplicitNoMail || nativeEmail != ""

	webExplicitNoMail := false
	var webEmail string
	if hasWeb {
		if !webRes.MailExplicitlyDisabled && webRes.HasICloudMail && isAppleICloudMailboxAddress(webRes.ICloudEmail) {
			webEmail = strings.ToLower(strings.TrimSpace(webRes.ICloudEmail))
		} else if webRes.MailExplicitlyDisabled || (!webRes.HasICloudMail && (webRes.Status == "needs_email_creation" || (webRes.TermsAccepted && !webRes.TermsUpdateNeeded))) {
			webExplicitNoMail = true
		}
	}
	webKnown := webExplicitNoMail || webEmail != ""
	webMailTS := bridgeMailTime(webRes)
	webNewer := hasWeb && !webMailTS.IsZero() && (nativeConfirmedAt.IsZero() || webMailTS.After(nativeConfirmedAt))

	if webNewer {
		if webEmail != "" {
			return webEmail, true, false
		}
		if webExplicitNoMail {
			return "", false, false
		}
		if nativeEmail != "" {
			return nativeEmail, true, false
		}
		if nativeExplicitNoMail {
			return "", false, false
		}
	} else {
		if nativeEmail != "" {
			return nativeEmail, true, false
		}
		if nativeExplicitNoMail {
			return "", false, false
		}
		if webEmail != "" {
			return webEmail, true, false
		}
		if webExplicitNoMail {
			return "", false, false
		}
	}

	if !nativeKnown && !webKnown {
		for _, raw := range []string{account.Email, account.AppleLoginID} {
			if isAppleICloudMailboxAddress(raw) {
				return strings.ToLower(strings.TrimSpace(raw)), true, true
			}
		}
	}
	return "", false, false
}

func (s *Service) cachedICloudEmailForAccount(ctx context.Context, account domain.Account) string {
	email, _ := s.cachedICloudMailbox(ctx, account)
	return email
}

func (s *Service) cachedICloudMailbox(ctx context.Context, account domain.Account) (string, bool) {
	var (
		nativeURLs            map[string]string
		nativeMailConfirmedAt time.Time
		webRes                hmesync.ICloudMailBridgeResult
		hasWeb                bool
	)
	if conn, err := s.nativeCapabilitySession(ctx, account.ID); err == nil {
		nativeMailConfirmedAt = nativeMailConfirmedTime(conn)
		nativeURLs = maps.Clone(conn.secrets.ServiceDataURLs)
		clearNativeCapabilitySession(conn)
	}
	if bridge := s.icloudMailBridge(); bridge != nil {
		if res, ok, err := bridge.BridgeInspectICloudMailSetup(ctx, account.ID, false); err == nil && ok {
			webRes = res
			hasWeb = true
		}
	}
	email, _, fallback := resolveCachedICloudMailbox(account, nativeURLs, nativeMailConfirmedAt, webRes, hasWeb)
	return email, fallback
}

func hasAppleDomainCandidate(candidates []string) bool {
	for _, address := range candidates {
		if isAppleICloudMailboxAddress(address) {
			return true
		}
	}
	return false
}

func (s *Service) resolveAccountICloudEmailForHME(ctx context.Context, account domain.Account, candidates []string) (string, error) {
	// A forwarding address proves reachability, not mailbox ownership.
	cached := func() (string, error) {
		email, fallback := s.cachedICloudMailbox(ctx, account)
		if err := s.checkFamilyAccount(ctx, account); err != nil {
			return "", err
		}
		if fallback {
			return "", nil
		}
		return domain.NormalizeEmail(email), nil
	}
	if email, err := cached(); err != nil || email != "" {
		return email, err
	}
	if repo, ok := s.repo.(mailSetupProgressRepository); ok {
		if progress, err := repo.GetMailSetupProgress(ctx, account); err == nil {
			email := domain.NormalizeEmail(progress.CandidateEmail)
			if isAppleICloudMailboxAddress(email) && (progress.State == "ready" || progress.State == "active") {
				return email, nil
			}
		}
	}
	if !hasAppleDomainCandidate(candidates) {
		return "", nil
	}
	if row, err := s.repo.GetNativeSession(ctx, account.ID); err == nil && row.Status == "authenticated" {
		probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		s.refreshNativeMailConfigForAccountBestEffort(probeCtx, account)
		cancel()
		if email, err := cached(); err != nil || email != "" {
			return email, err
		}
	}
	bridge := s.icloudMailBridge()
	if bridge == nil {
		return "", nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	res, ok, err := bridge.BridgeInspectICloudMailSetup(probeCtx, account.ID, true)
	if err != nil || !ok {
		return "", err
	}
	if err := s.checkFamilyAccount(ctx, account); err != nil {
		return "", err
	}
	if res.HasICloudMail && !res.MailExplicitlyDisabled && isAppleICloudMailboxAddress(res.ICloudEmail) {
		s.syncNativeSessionFromBridge(probeCtx, account.ID, res)
	}
	return cached()
}

func allowedSelfForwardTargets(account domain.Account, verifiedICloudEmail string) map[string]bool {
	allowed := make(map[string]bool, 3)
	for _, raw := range []string{account.Email, accountAppleLoginID(account)} {
		if norm := domain.NormalizeEmail(raw); norm != "" && strings.Contains(norm, "@") {
			allowed[norm] = true
		}
	}
	if normICloud := domain.NormalizeEmail(verifiedICloudEmail); isAppleICloudMailboxAddress(normICloud) {
		allowed[normICloud] = true
	}
	return allowed
}

type directForwardRouteSyncer interface {
	SyncDirectForwardTarget(ctx context.Context, accountID int64, targetEmail string, drainUntil time.Time) error
}

type accountDirectForwardRouteSyncer interface {
	SyncDirectForwardTargetForAccount(ctx context.Context, expected domain.Account, targetEmail string, drainUntil time.Time) error
}

func (s *Service) syncDirectForwardRouteState(ctx context.Context, expectedAccount domain.Account, targetEmail string) error {
	drainUntil := s.now().UTC().Add(30 * time.Minute)
	if accountSyncer, ok := s.repo.(accountDirectForwardRouteSyncer); ok {
		return s.withAccountLock(ctx, expectedAccount.ID, func() error {
			return accountSyncer.SyncDirectForwardTargetForAccount(ctx, expectedAccount, targetEmail, drainUntil)
		})
	}
	syncer, ok := s.repo.(directForwardRouteSyncer)
	if !ok {
		return nil
	}
	return s.withAccountLock(ctx, expectedAccount.ID, func() error {
		current, err := s.repo.GetAccount(ctx, expectedAccount.ID)
		if err != nil {
			return err
		}
		if !sameNativeAccount(expectedAccount, current) {
			return store.ErrNativeAccountChanged
		}
		return syncer.SyncDirectForwardTarget(ctx, expectedAccount.ID, targetEmail, drainUntil)
	})
}

func buildHMEForwardingTargets(account domain.Account, icloudEmail, selectedForwardTo string, rawTargets []string) []HMEForwardingTargetDTO {
	origEmail := strings.ToLower(strings.TrimSpace(account.Email))
	origLogin := strings.ToLower(strings.TrimSpace(accountAppleLoginID(account)))
	normICloud := strings.ToLower(strings.TrimSpace(icloudEmail))
	normSelected := strings.ToLower(strings.TrimSpace(selectedForwardTo))

	seen := make(map[string]bool, len(rawTargets)+2)
	ordered := make([]string, 0, len(rawTargets)+2)
	addCandidate := func(raw string) {
		norm := strings.ToLower(strings.TrimSpace(raw))
		if norm != "" && strings.Contains(norm, "@") && !seen[norm] {
			seen[norm] = true
			ordered = append(ordered, norm)
		}
	}
	for _, item := range rawTargets {
		addCandidate(item)
	}
	if len(ordered) == 0 {
		// Provide local reference candidates when remote list has not been fetched yet.
		addCandidate(origEmail)
		addCandidate(normICloud)
	}
	if normSelected != "" && !seen[normSelected] {
		addCandidate(normSelected)
	}

	targets := make([]HMEForwardingTargetDTO, 0, len(ordered))
	for _, addr := range ordered {
		kind := "other_email"
		switch {
		case (addr == origEmail || addr == origLogin) && (normICloud == "" || addr != normICloud || origEmail == normICloud):
			kind = "original_email"
		case (normICloud != "" && addr == normICloud) || ((addr == origEmail || addr == origLogin) && isAppleICloudMailboxAddress(addr)):
			kind = "icloud_email"
		}
		targets = append(targets, HMEForwardingTargetDTO{
			Email:    addr,
			Kind:     kind,
			Selected: normSelected != "" && strings.EqualFold(addr, normSelected),
		})
	}
	return targets
}

func (s *Service) clearNativeHMEUnavailableFlag(ctx context.Context, accountID int64) {
	s.clearNativeHMEUnavailableFlagWithGuard(ctx, accountID, false)
}

func (s *Service) clearNativeHMEUnavailableFlagIfActivated(ctx context.Context, accountID int64) {
	s.clearNativeHMEUnavailableFlagWithGuard(ctx, accountID, true)
}

func (s *Service) clearNativeHMEUnavailableFlagWithGuard(ctx context.Context, accountID int64, requireNotUnactivated bool) {
	allowInvalidate := !requireNotUnactivated
	_ = s.withAccountLock(ctx, accountID, func() error {
		conn, err := s.nativeCapabilitySession(ctx, accountID)
		if err != nil {
			return nil
		}
		defer clearNativeCapabilitySession(conn)
		urls := conn.secrets.ServiceDataURLs
		if requireNotUnactivated {
			termsNeeded, termsKnown := nativeCachedTermsFlag(urls)
			activated, activatedKnown := nativeCachedAccountActivated(urls)
			if (activatedKnown && !activated) || (termsKnown && termsNeeded) {
				return nil
			}
		}
		if urls["nativeHMEUnavailable"] == "" &&
			urls["nativeHMEUnavailableAt"] == "" &&
			urls["nativeHMEUnavailableScope"] == "" {
			allowInvalidate = true
			return nil
		}
		if urls[nativeMailConfirmedAtKey] == "" {
			if priorMailTS := nativeMailConfirmedTime(conn); !priorMailTS.IsZero() {
				stampNativeMailConfirmedAt(urls, priorMailTS)
			}
		}
		delete(urls, "nativeHMEUnavailable")
		delete(urls, "nativeHMEUnavailableAt")
		delete(urls, "nativeHMEUnavailableScope")
		if err := s.persistNativeConnection(ctx, conn); err != nil {
			return err
		}
		allowInvalidate = true
		return nil
	})
	if allowInvalidate {
		if invalidator, ok := s.forwarding.(interface{ InvalidateNativeHMEAvailability(int64) }); ok {
			invalidator.InvalidateNativeHMEAvailability(accountID)
		}
	}
}

// ClearNativeHMEUnavailable clears persisted and in-memory native HME
// unavailability markers for an account.
func (s *Service) ClearNativeHMEUnavailable(ctx context.Context, accountID int64) {
	s.clearNativeHMEUnavailableFlag(ctx, accountID)
}

func purgeDisabledNativeMailAttributes(urls map[string]string) bool {
	if urls == nil {
		return false
	}
	changed := false
	if urls["mailAvailable"] != "false" {
		urls["mailAvailable"] = "false"
		changed = true
	}
	for _, key := range []string{
		"nativeICloudAlias",
		"mailPrimaryEmail",
		"mailUsername",
		"mailHostname",
		"mailPort",
		"mailAuthToken",
		"mailMMEAuthToken",
	} {
		if _, exists := urls[key]; exists {
			delete(urls, key)
			changed = true
		}
	}
	return changed
}

type bridgeNativeSyncSnapshot struct {
	urls             map[string]string
	setupConfirmedAt time.Time
	mailConfirmedAt  time.Time
	hasNative        bool
	mailUpdated      bool
}

func nativeURLsActivatedAndTermsAccepted(urls map[string]string) bool {
	termsNeeded, termsKnown := nativeCachedTermsFlag(urls)
	activated, activatedKnown := nativeCachedAccountActivated(urls)
	if activatedKnown && !activated {
		return false
	}
	if termsKnown && termsNeeded {
		return false
	}
	return termsKnown || activatedKnown
}

func (s *Service) syncNativeSessionFromBridge(ctx context.Context, accountID int64, res hmesync.ICloudMailBridgeResult) bridgeNativeSyncSnapshot {
	hasTerms := false
	termsTarget := ""
	if !res.TermsUpdateNeeded && res.TermsAccepted {
		hasTerms = true
		termsTarget = "false"
	} else if res.TermsUpdateNeeded {
		hasTerms = true
		termsTarget = "true"
	}

	hasExplicitMail := false
	explicitEmail := ""
	hasExplicitNoMail := false
	if !res.MailExplicitlyDisabled && res.HasICloudMail && isAppleICloudMailboxAddress(res.ICloudEmail) {
		hasExplicitMail = true
		explicitEmail = strings.ToLower(strings.TrimSpace(res.ICloudEmail))
	} else if res.MailExplicitlyDisabled || (!res.HasICloudMail && (res.Status == "needs_email_creation" || (res.TermsAccepted && !res.TermsUpdateNeeded))) {
		hasExplicitNoMail = true
	}

	nowFallback := s.now().UTC()
	webTermsTS := bridgeTermsTime(res)
	if webTermsTS.IsZero() {
		webTermsTS = nowFallback
	}
	webMailTS := bridgeMailTime(res)
	if webMailTS.IsZero() {
		webMailTS = nowFallback
	}

	var snap bridgeNativeSyncSnapshot
	_ = s.withAccountLock(ctx, accountID, func() error {
		conn, err := s.nativeCapabilitySession(ctx, accountID)
		if err != nil {
			return nil
		}
		defer clearNativeCapabilitySession(conn)
		if conn.secrets.ServiceDataURLs == nil {
			conn.secrets.ServiceDataURLs = make(map[string]string)
		}
		urls := conn.secrets.ServiceDataURLs
		_, priorTermsKnown := nativeCachedTermsFlag(urls)
		_, priorActivatedKnown := nativeCachedAccountActivated(urls)
		priorTermsOrActivatedKnown := priorTermsKnown || priorActivatedKnown
		priorSetupTS := time.Time{}
		if priorTermsOrActivatedKnown || strings.TrimSpace(urls[nativeSetupConfirmedAtKey]) != "" {
			priorSetupTS = nativeSetupConfirmedTime(conn)
		}
		priorMailKnown := nativeURLsHaveExplicitMailState(urls)
		priorMailTS := nativeMailConfirmedTime(conn)

		allowTerms := hasTerms && (!priorTermsOrActivatedKnown || priorSetupTS.IsZero() || !webTermsTS.Before(priorSetupTS))
		allowMail := (hasExplicitMail || hasExplicitNoMail) && (!priorMailKnown || priorMailTS.IsZero() || !webMailTS.Before(priorMailTS))

		changed := false
		if allowTerms {
			if !allowMail && priorMailKnown && urls[nativeMailConfirmedAtKey] == "" && !priorMailTS.IsZero() {
				stampNativeMailConfirmedAt(urls, priorMailTS)
				changed = true
			}
			activatedTarget := "true"
			if termsTarget != "false" {
				activatedTarget = "false"
			}
			if urls["nativeTermsUpdateNeeded"] != termsTarget || urls["nativeAccountActivated"] != activatedTarget || urls[nativeSetupConfirmedAtKey] == "" || webTermsTS.After(priorSetupTS) {
				urls["nativeTermsUpdateNeeded"] = termsTarget
				urls["nativeAccountActivated"] = activatedTarget
				delete(urls, "nativeTermsNeeded")
				stampNativeSetupConfirmedAt(urls, webTermsTS)
				changed = true
			}
		}

		if allowMail {
			if !allowTerms && (priorTermsOrActivatedKnown || strings.TrimSpace(urls[nativeSetupConfirmedAtKey]) != "") && urls[nativeSetupConfirmedAtKey] == "" && !priorSetupTS.IsZero() {
				stampNativeSetupConfirmedAt(urls, priorSetupTS)
				changed = true
			}
			if hasExplicitMail {
				if urls["nativeICloudAlias"] != explicitEmail {
					urls["nativeICloudAlias"] = explicitEmail
					changed = true
				}
				if urls["mailPrimaryEmail"] != explicitEmail {
					urls["mailPrimaryEmail"] = explicitEmail
					changed = true
				}
				if urls["mailAvailable"] != "true" {
					urls["mailAvailable"] = "true"
					changed = true
				}
				for _, staleKey := range []string{
					domain.NativeIMAPDeniedDigestKey,
					"nativeIMAPATokenUnavailable",
				} {
					if _, exists := urls[staleKey]; exists {
						delete(urls, staleKey)
						changed = true
					}
				}
				if nativeURLsActivatedAndTermsAccepted(urls) {
					for _, hmeKey := range []string{
						"nativeHMEUnavailable",
						"nativeHMEUnavailableAt",
						"nativeHMEUnavailableScope",
					} {
						if _, exists := urls[hmeKey]; exists {
							delete(urls, hmeKey)
							changed = true
						}
					}
				}
				stampNativeMailConfirmedAt(urls, webMailTS)
				changed = true
				snap.mailUpdated = true
			} else if hasExplicitNoMail {
				if purgeDisabledNativeMailAttributes(urls) {
					changed = true
				}
				stampNativeMailConfirmedAt(urls, webMailTS)
				changed = true
				snap.mailUpdated = true
			}
		}

		if changed {
			if err := s.persistNativeConnection(ctx, conn); err != nil {
				return err
			}
		}
		snap.hasNative = true
		snap.urls = maps.Clone(conn.secrets.ServiceDataURLs)
		snap.setupConfirmedAt = nativeSetupConfirmedTime(conn)
		snap.mailConfirmedAt = nativeMailConfirmedTime(conn)
		return nil
	})
	return snap
}

func (s *Service) updateNativeSessionMailAttributesForAccount(
	ctx context.Context,
	expectedAccount domain.Account,
	icloudEmail string,
	clearTermsNeeded bool,
	confirmedAt time.Time,
) error {
	nowTS := confirmedAt.UTC()
	if nowTS.IsZero() {
		nowTS = s.now().UTC()
	}
	return s.withAccountLock(ctx, expectedAccount.ID, func() error {
		latestAccount, acctErr := s.checkICloudMailAccount(ctx, expectedAccount.ID)
		if acctErr != nil {
			return acctErr
		}
		if !sameNativeAccount(expectedAccount, latestAccount) {
			return store.ErrNativeAccountChanged
		}
		conn, err := s.nativeCapabilitySession(ctx, expectedAccount.ID)
		if err != nil {
			if isFatalSetupAccountOrContextError(err) {
				return err
			}
			return nil
		}
		defer clearNativeCapabilitySession(conn)
		if !sameNativeAccount(expectedAccount, conn.account) {
			return store.ErrNativeAccountChanged
		}
		if conn.secrets.ServiceDataURLs == nil {
			conn.secrets.ServiceDataURLs = make(map[string]string)
		}
		urls := conn.secrets.ServiceDataURLs
		_, priorTermsKnown := nativeCachedTermsFlag(urls)
		_, priorActivatedKnown := nativeCachedAccountActivated(urls)
		priorTermsOrActivatedKnown := priorTermsKnown || priorActivatedKnown
		priorSetupTS := time.Time{}
		if priorTermsOrActivatedKnown || strings.TrimSpace(urls[nativeSetupConfirmedAtKey]) != "" {
			priorSetupTS = nativeSetupConfirmedTime(conn)
		}
		priorMailKnown := nativeURLsHaveExplicitMailState(urls)
		priorMailTS := nativeMailConfirmedTime(conn)
		norm := strings.ToLower(strings.TrimSpace(icloudEmail))
		hasValidMail := isAppleICloudMailboxAddress(norm)
		allowTerms := clearTermsNeeded && (!priorTermsOrActivatedKnown || priorSetupTS.IsZero() || !nowTS.Before(priorSetupTS))
		allowMail := hasValidMail && (!priorMailKnown || priorMailTS.IsZero() || !nowTS.Before(priorMailTS))

		changed := false
		if allowTerms {
			if !allowMail && priorMailKnown && urls[nativeMailConfirmedAtKey] == "" && !priorMailTS.IsZero() {
				stampNativeMailConfirmedAt(urls, priorMailTS)
				changed = true
			}
			if urls["nativeTermsUpdateNeeded"] != "false" || urls["nativeAccountActivated"] != "true" || urls[nativeSetupConfirmedAtKey] == "" || nowTS.After(priorSetupTS) {
				urls["nativeTermsUpdateNeeded"] = "false"
				urls["nativeAccountActivated"] = "true"
				delete(urls, "nativeTermsNeeded")
				stampNativeSetupConfirmedAt(urls, nowTS)
				changed = true
			}
		}
		if allowMail {
			if !allowTerms && (priorTermsOrActivatedKnown || strings.TrimSpace(urls[nativeSetupConfirmedAtKey]) != "") && urls[nativeSetupConfirmedAtKey] == "" && !priorSetupTS.IsZero() {
				stampNativeSetupConfirmedAt(urls, priorSetupTS)
				changed = true
			}
			if urls["nativeICloudAlias"] != norm {
				urls["nativeICloudAlias"] = norm
				changed = true
			}
			if urls["mailPrimaryEmail"] != norm {
				urls["mailPrimaryEmail"] = norm
				changed = true
			}
			if urls["mailAvailable"] != "true" {
				urls["mailAvailable"] = "true"
				changed = true
			}
			for _, staleKey := range []string{
				domain.NativeIMAPDeniedDigestKey,
				"nativeIMAPATokenUnavailable",
			} {
				if _, exists := urls[staleKey]; exists {
					delete(urls, staleKey)
					changed = true
				}
			}
			if nativeURLsActivatedAndTermsAccepted(urls) {
				for _, hmeKey := range []string{
					"nativeHMEUnavailable",
					"nativeHMEUnavailableAt",
					"nativeHMEUnavailableScope",
				} {
					if _, exists := urls[hmeKey]; exists {
						delete(urls, hmeKey)
						changed = true
					}
				}
			}
			stampNativeMailConfirmedAt(urls, nowTS)
			changed = true
		}
		if !changed {
			return nil
		}
		return s.persistNativeConnection(ctx, conn)
	})
}

func isStatefulNativeMailSetupKey(key string) bool {
	switch key {
	case "nativeTermsUpdateNeeded",
		"nativeTermsNeeded",
		"nativeAccountActivated",
		"mailAvailable",
		"nativeICloudAlias",
		"mailPrimaryEmail",
		"mailUsername",
		"mailHostname",
		"mailPort",
		"mailAuthToken",
		"mailMMEAuthToken",
		nativeSetupConfirmedAtKey,
		nativeMailConfirmedAtKey:
		return true
	default:
		return false
	}
}

func (s *Service) persistCreateReadbackNativeSetup(
	ctx context.Context,
	accountID int64,
	conn *familyConnection,
	urls map[string]string,
	readbackTS time.Time,
	termsPending bool,
	explicitMailConfirmed bool,
) error {
	confirmedTS := readbackTS.UTC()
	if confirmedTS.IsZero() {
		confirmedTS = s.now().UTC()
	}
	const maxAttempts = 3
	for attempt := range maxAttempts {
		persistErr := s.withAccountLock(ctx, accountID, func() error {
			latestAccount, acctErr := s.repo.GetAccount(ctx, accountID)
			if acctErr != nil {
				return acctErr
			}
			if !sameNativeAccount(conn.account, latestAccount) {
				return store.ErrNativeAccountChanged
			}

			if attempt == 0 && s.checkNativeConnectionSource(ctx, conn) == nil {
				fastURLs := maps.Clone(urls)
				if fastURLs == nil {
					fastURLs = make(map[string]string)
				}
				stampNativeSetupConfirmedAt(fastURLs, confirmedTS)
				if explicitMailConfirmed {
					if strings.EqualFold(strings.TrimSpace(fastURLs["mailAvailable"]), "false") {
						purgeDisabledNativeMailAttributes(fastURLs)
					}
					stampNativeMailConfirmedAt(fastURLs, confirmedTS)
				} else if fastURLs[nativeMailConfirmedAtKey] == "" {
					if priorMailTS := nativeMailConfirmedTime(conn); !priorMailTS.IsZero() && nativeURLsHaveExplicitMailState(fastURLs) {
						stampNativeMailConfirmedAt(fastURLs, priorMailTS)
					}
				}
				conn.secrets.ServiceDataURLs = fastURLs
				if err := s.persistNativeConnection(ctx, conn); err == nil || !errors.Is(err, store.ErrNativeAccountChanged) {
					return err
				}
			}

			latestConn, latestErr := s.nativeCapabilitySession(ctx, accountID)
			if latestErr != nil {
				return latestErr
			}
			defer clearNativeCapabilitySession(latestConn)
			if !sameNativeAccount(conn.account, latestConn.account) {
				return store.ErrNativeAccountChanged
			}

			merged := maps.Clone(latestConn.secrets.ServiceDataURLs)
			if merged == nil {
				merged = make(map[string]string)
			}
			for k, v := range urls {
				if isStatefulNativeMailSetupKey(k) || strings.TrimSpace(v) == "" {
					continue
				}
				if strings.TrimSpace(merged[k]) == "" || k == "nativeMCCGatewayURL" || k == "accountSettingsURL" || k == "nativeSetupOrigin" || k == "setupOrigin" {
					merged[k] = v
				}
			}

			_, latestTermsKnown := nativeCachedTermsFlag(merged)
			_, latestActivatedKnown := nativeCachedAccountActivated(merged)
			latestTermsOrActivatedKnown := latestTermsKnown || latestActivatedKnown
			latestSetupTS := time.Time{}
			if latestTermsOrActivatedKnown || strings.TrimSpace(merged[nativeSetupConfirmedAtKey]) != "" {
				latestSetupTS = nativeSetupConfirmedTime(latestConn)
			}
			latestMailKnown := nativeURLsHaveExplicitMailState(merged)
			latestMailTS := nativeMailConfirmedTime(latestConn)

			allowTerms := !latestTermsOrActivatedKnown || latestSetupTS.IsZero() || !confirmedTS.Before(latestSetupTS)
			allowMail := explicitMailConfirmed && (!latestMailKnown || latestMailTS.IsZero() || !confirmedTS.Before(latestMailTS))

			if allowTerms {
				if !allowMail && latestMailKnown && merged[nativeMailConfirmedAtKey] == "" && !latestMailTS.IsZero() {
					stampNativeMailConfirmedAt(merged, latestMailTS)
				}
				termsVal := "false"
				activatedVal := "true"
				if termsPending {
					termsVal = "true"
					activatedVal = "false"
				} else if explicitActivated, known := nativeCachedAccountActivated(urls); known {
					if explicitActivated {
						activatedVal = "true"
					} else {
						activatedVal = "false"
					}
				}
				merged["nativeTermsUpdateNeeded"] = termsVal
				merged["nativeAccountActivated"] = activatedVal
				delete(merged, "nativeTermsNeeded")
				stampNativeSetupConfirmedAt(merged, confirmedTS)
			}
			if allowMail {
				if !allowTerms && (latestTermsOrActivatedKnown || strings.TrimSpace(merged[nativeSetupConfirmedAtKey]) != "") && merged[nativeSetupConfirmedAtKey] == "" && !latestSetupTS.IsZero() {
					stampNativeSetupConfirmedAt(merged, latestSetupTS)
				}
				if strings.EqualFold(strings.TrimSpace(urls["mailAvailable"]), "false") {
					purgeDisabledNativeMailAttributes(merged)
					stampNativeMailConfirmedAt(merged, confirmedTS)
				} else if confirmedEmail := strings.ToLower(strings.TrimSpace(urls["nativeICloudAlias"])); isAppleICloudMailboxAddress(confirmedEmail) {
					merged["nativeICloudAlias"] = confirmedEmail
					merged["mailPrimaryEmail"] = confirmedEmail
					merged["mailAvailable"] = "true"
					for _, staleKey := range []string{
						domain.NativeIMAPDeniedDigestKey,
						"nativeIMAPATokenUnavailable",
					} {
						delete(merged, staleKey)
					}
					if nativeURLsActivatedAndTermsAccepted(merged) {
						for _, hmeKey := range []string{
							"nativeHMEUnavailable",
							"nativeHMEUnavailableAt",
							"nativeHMEUnavailableScope",
						} {
							delete(merged, hmeKey)
						}
					}
					stampNativeMailConfirmedAt(merged, confirmedTS)
				}
			}

			if !maps.Equal(merged, latestConn.secrets.ServiceDataURLs) {
				latestConn.secrets.ServiceDataURLs = merged
				return s.persistNativeConnection(ctx, latestConn)
			}
			return nil
		})
		if persistErr == nil {
			return nil
		}
		if !errors.Is(persistErr, store.ErrNativeAccountChanged) {
			return persistErr
		}
		latestAccount, acctErr := s.repo.GetAccount(ctx, accountID)
		if acctErr != nil {
			return acctErr
		}
		if !sameNativeAccount(conn.account, latestAccount) {
			return store.ErrNativeAccountChanged
		}
	}
	return store.ErrNativeAccountChanged
}

func (s *Service) refreshNativeMailConfigBestEffort(ctx context.Context, accountID int64) {
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return
	}
	s.refreshNativeMailConfigForAccountBestEffort(ctx, account)
}

func (s *Service) refreshNativeMailConfigForAccountBestEffort(ctx context.Context, expectedAccount domain.Account) {
	accountID := expectedAccount.ID
	_ = s.WithNativeSessionRecovery(ctx, accountID, func() error {
		conn, err := s.openFamily(ctx, accountID)
		if err != nil {
			return err
		}
		defer conn.close()
		if !sameNativeAccount(expectedAccount, conn.account) {
			return nil
		}
		mailClient := applenative.NewMailClient(s.familyHTTPTransport(conn.transport), s.cfg.NativeTimeout, conn.secrets, conn.creds.AnisetteHeaders)
		mailClient.FallbackEmail = conn.account.Email
		if alias := strings.TrimSpace(conn.secrets.ServiceDataURLs["nativeICloudAlias"]); alias != "" {
			mailClient.FallbackEmail = alias
		}
		defer mailClient.Close()
		if _, err := mailClient.RefreshConfig(ctx); err != nil {
			if errors.Is(err, applenative.ErrNativeSessionExpired) && !isNativeRecoveryStopLossError(err) {
				return err
			}
			return nil
		}
		urls := mailClient.ServiceDataURLs()
		_ = s.withAccountLock(ctx, accountID, func() error {
			latestAccount, acctErr := s.repo.GetAccount(ctx, accountID)
			if acctErr != nil || !sameNativeAccount(expectedAccount, latestAccount) {
				return nil
			}
			if err := s.checkNativeConnectionSource(ctx, conn); err != nil {
				return nil
			}
			merged := maps.Clone(urls)
			if merged == nil {
				merged = map[string]string{}
			}
			for _, k := range []string{
				"nativeICloudAlias",
				"mailPrimaryEmail",
				"mailAvailable",
				"nativeTermsUpdateNeeded",
				"nativeAccountActivated",
				nativeSetupConfirmedAtKey,
				nativeMailConfirmedAtKey,
			} {
				if strings.TrimSpace(merged[k]) == "" && strings.TrimSpace(conn.secrets.ServiceDataURLs[k]) != "" {
					merged[k] = conn.secrets.ServiceDataURLs[k]
				}
			}
			if !maps.Equal(merged, conn.secrets.ServiceDataURLs) {
				conn.secrets.ServiceDataURLs = merged
				return s.persistNativeConnection(ctx, conn)
			}
			return nil
		})
		return nil
	})
}

func (s *Service) baseICloudMailSetupState(ctx context.Context, account domain.Account) ICloudMailSetupState {
	region := normalizeSetupRegion(s.resolveAccountNativeRegion(ctx, account.ID))
	sharedActive := s.isFamilySharedStorageActive(ctx, account)
	return ICloudMailSetupState{
		AccountID:                 account.ID,
		AccountEmail:              account.Email,
		AppleLoginID:              accountAppleLoginID(account),
		Region:                    region,
		Status:                    "needs_activation",
		Transport:                 "native",
		LocalCodeEligible:         s.localCodeEligible(ctx, account.ID),
		SavedCredentialsReady:     s.hasSavedAccountPassword(ctx, account),
		Suggestions:               []ICloudMailSuggestionDTO{},
		FamilySharedStorageActive: sharedActive,
		HMETargets:                []HMEForwardingTargetDTO{},
	}
}

func (s *Service) populateHMEForwardingState(ctx context.Context, account domain.Account, icloudEmail string, refresh bool) (AccountHMEForwardingState, error) {
	sharedActive := s.isFamilySharedStorageActive(ctx, account)
	plusReady := sharedActive || s.hasActiveICloudPlusCapability(ctx, account)
	out := AccountHMEForwardingState{
		AccountID:                 account.ID,
		AccountEmail:              account.Email,
		AppleLoginID:              accountAppleLoginID(account),
		ICloudEmail:               icloudEmail,
		FamilySharedStorageActive: sharedActive,
		HMEAvailable:              false,
		Targets:                   []HMEForwardingTargetDTO{},
	}

	var (
		selected   string
		candidates []string
		known      bool
		loadErr    error
	)
	if repo, ok := s.repo.(forwardingRepository); ok {
		if snap, err := repo.GetHMEForwardingSnapshot(ctx, account.ID, store.HMEForwardingIdentityDigest(account)); err == nil && snap.Known {
			selected, candidates = snap.SelectedForwardTo, snap.ForwardToEmails
			known, out.Complete = true, snap.Complete
		}
	}
	if refresh && s.forwarding == nil {
		loadErr = ErrHMEForwardingUnavailable
	} else if (refresh || (!known && plusReady)) && s.forwarding != nil {
		if sharedActive {
			s.clearNativeHMEUnavailableFlagIfActivated(ctx, account.ID)
		}
		if fwd, list, err := s.forwarding.LoadForwardingTargets(ctx, account.ID); err == nil {
			selected = fwd
			candidates = list
			known, out.Complete = true, true
		} else {
			loadErr = err
		}
	}

	if known && (len(candidates) > 0 || selected != "") {
		out.HMEAvailable = true
	} else if plusReady {
		out.HMEAvailable = true
	}
	if icloudEmail == "" {
		var probeErr error
		icloudEmail, probeErr = s.resolveAccountICloudEmailForHME(ctx, account, candidates)
		if isFatalSetupAccountIdentityError(probeErr) {
			return AccountHMEForwardingState{}, probeErr
		}
		out.ICloudEmail = icloudEmail
	}
	out.SelectedForwardTo = selected
	out.Targets = buildHMEForwardingTargets(account, icloudEmail, selected, candidates)
	return out, loadErr
}

func (s *Service) attachHMEToSetupState(ctx context.Context, account domain.Account, state *ICloudMailSetupState, refreshHME bool) {
	// A mailbox operation can succeed independently of the optional HME refresh.
	hme, _ := s.populateHMEForwardingState(ctx, account, state.ICloudEmail, refreshHME)
	state.applyHMEForwarding(hme)
}

func (state *ICloudMailSetupState) applyHMEForwarding(hme AccountHMEForwardingState) {
	state.FamilySharedStorageActive = hme.FamilySharedStorageActive
	state.HMEAvailable = hme.HMEAvailable
	state.HMETargetsComplete = hme.Complete
	state.HMESelectedForwardTo = hme.SelectedForwardTo
	state.HMETargets = hme.Targets
}

type mailSetupProgressRepository interface {
	GetMailSetupProgress(context.Context, domain.Account) (store.MailSetupProgress, error)
	BeginMailSetup(context.Context, domain.Account, string, string, ...bool) (bool, error)
	FinishMailSetup(context.Context, domain.Account, string, string) (bool, error)
	SetMailForwardIntent(context.Context, domain.Account, string, string) error
	FinishMailForwardIntent(context.Context, domain.Account, string, string) (bool, error)
}

const firstAliasWarning = "转发目标已保存，创建首个隐藏邮箱后将自动尝试切换"

func creationPending(p store.MailSetupProgress) bool {
	return p.State == "submitted" || p.State == "unconfirmed"
}

func (s *Service) mailProgress(ctx context.Context, account domain.Account) (mailSetupProgressRepository, store.MailSetupProgress, error) {
	repo, ok := s.repo.(mailSetupProgressRepository)
	if !ok {
		return nil, store.MailSetupProgress{}, errors.New("mail setup persistence unavailable")
	}
	p, err := repo.GetMailSetupProgress(ctx, account)
	return repo, p, err
}

func (st *ICloudMailSetupState) applyProgress(p store.MailSetupProgress) {
	st.MailCreationState = p.State
	if p.State == "" || p.State == "missing" {
		st.MailCreationState = "missing"
		if st.HasICloudMailbox {
			st.MailCreationState = "ready"
		}
	} else {
		st.CandidateEmail = p.CandidateEmail
	}
	st.HMEForwardTarget, st.HMEForwardStatus = p.TargetEmail, p.ForwardStatus
	st.HMEForwardSyncPending = p.ForwardStatus == "pending" || p.ForwardStatus == "pending_first_alias"
	switch {
	case !st.HMEForwardSyncPending:
		st.HMEForwardSyncWarning = ""
	case p.ForwardStatus == "pending_first_alias":
		st.HMEForwardSyncWarning = firstAliasWarning
	case st.HMEForwardSyncWarning == "":
		st.HMEForwardSyncWarning = "转发目标已保存，尚未确认切换，请刷新转发状态后重试"
	}
}

func (s *Service) GetICloudMailSetup(ctx context.Context, accountID int64, refresh bool) (ICloudMailSetupState, error) {
	account, err := s.checkICloudMailAccount(ctx, accountID)
	if err != nil {
		return ICloudMailSetupState{}, err
	}
	repo, progress, err := s.mailProgress(ctx, account)
	if err != nil {
		return ICloudMailSetupState{}, err
	}
	state := s.baseICloudMailSetupState(ctx, account)

	// Fast cached inspection when refresh is false.
	if !refresh {
		nativeInspected := false
		nativeTermsKnown := false
		var (
			nativeURLs            map[string]string
			nativeConfirmedAt     time.Time
			nativeMailConfirmedAt time.Time
			webRes                hmesync.ICloudMailBridgeResult
			hasWeb                bool
			webTermsApplied       bool
		)
		if conn, capErr := s.nativeCapabilitySession(ctx, accountID); capErr == nil {
			nativeInspected = true
			nativeConfirmedAt = nativeSetupConfirmedTime(conn)
			nativeMailConfirmedAt = nativeMailConfirmedTime(conn)
			nativeURLs = maps.Clone(conn.secrets.ServiceDataURLs)
			termsNeeded, termsKnown := nativeCachedTermsFlag(nativeURLs)
			activated, activatedKnown := nativeCachedAccountActivated(nativeURLs)
			nativeTermsKnown = termsKnown || activatedKnown
			clearNativeCapabilitySession(conn)

			state.ICloudActivated = !termsNeeded
			state.TermsUpdateNeeded = termsNeeded
			state.TermsAccepted = !termsNeeded
			if activatedKnown && !activated {
				state.ICloudActivated = false
				state.TermsAccepted = false
				state.TermsUpdateNeeded = true
			}
		}

		if bridge := s.icloudMailBridge(); bridge != nil {
			res, ok, bErr := bridge.BridgeInspectICloudMailSetup(ctx, accountID, false)
			if isFatalSetupAccountOrContextError(bErr) {
				return ICloudMailSetupState{}, bErr
			}
			if bErr == nil && ok {
				webRes = res
				hasWeb = true
				webTermsTS := bridgeTermsTime(res)
				webNewerThanNative := !webTermsTS.IsZero() && (nativeConfirmedAt.IsZero() || webTermsTS.After(nativeConfirmedAt))
				if res.Region != "" {
					state.Region = normalizeSetupRegion(res.Region)
				}
				if !nativeTermsKnown || webNewerThanNative {
					if res.TermsUpdateNeeded {
						state.TermsUpdateNeeded = true
						state.TermsAccepted = false
						state.ICloudActivated = false
						webTermsApplied = true
					} else if res.TermsAccepted {
						state.TermsUpdateNeeded = false
						state.TermsAccepted = true
						state.ICloudActivated = true
						webTermsApplied = true
					}
				}
				if len(res.Suggestions) > 0 {
					state.Suggestions = convertAppleSuggestions(res.Suggestions)
				}
			}
		}

		resolvedEmail, hasMailbox, fromFallback := resolveCachedICloudMailbox(account, nativeURLs, nativeMailConfirmedAt, webRes, hasWeb)
		state.HasICloudMailbox = hasMailbox
		state.ICloudEmail = resolvedEmail
		if fromFallback && !nativeInspected && !webTermsApplied {
			state.ICloudActivated = true
			state.TermsAccepted = true
		}
		state.Status = deriveICloudMailSetupStatus(state)
		s.attachHMEToSetupState(ctx, account, &state, false)
		state.applyProgress(progress)
		return state, nil
	}

	// Live refresh: Apple Native Device Protocol first. Seamlessly bridge when
	// native auth is not yet established or explicitly requires WebAuth Setup.
	var (
		liveMailbox        string
		inspectConfirmedAt time.Time
		needBridge         bool
		nativeStepErr      error
		inspectErr         error
	)
	var (
		conn                      *familyConnection
		setupClient               *applenative.ICloudMailSetupClient
		nativeStatus              applenative.NativeICloudSetupStatus
		urls                      map[string]string
		nativeMailAuthoritative   bool
		persistedSetupConfirmedAt time.Time
		persistedMailConfirmedAt  time.Time
		persistedURLs             map[string]string
		concurrentRotated         bool
		reloadErr                 error
		lockErr                   error
		inspectStartedAt          time.Time
	)
	baseRegion := state.Region
	openErr := s.WithNativeSessionRecovery(ctx, accountID, func() error {
		// Reset per-attempt mutable state before each try.
		if setupClient != nil {
			setupClient.Close()
			setupClient = nil
		}
		if conn != nil {
			conn.close()
			conn = nil
		}
		state.Transport = ""
		state.Region = baseRegion
		state.ICloudActivated = false
		state.TermsUpdateNeeded = false
		state.TermsAccepted = false
		state.HasICloudMailbox = false
		state.ICloudEmail = ""
		state.Suggestions = nil
		liveMailbox = ""
		inspectConfirmedAt = time.Time{}
		needBridge = false
		nativeStepErr = nil
		inspectErr = nil
		nativeStatus = applenative.NativeICloudSetupStatus{}

		c, err := s.openFamily(ctx, accountID)
		if err != nil {
			if errors.Is(err, ErrAuthRequired) {
				needBridge = true
				inspectErr = applenative.ErrNativeSetupBridgeRequired
				return nil
			}
			return err
		}
		inspectStartedAt = s.now().UTC()
		sc := applenative.NewICloudMailSetupClient(s.familyHTTPTransport(c.transport), s.cfg.NativeTimeout, c.secrets, c.creds.AnisetteHeaders)
		s.attachFreshSetupHeaders(ctx, accountID, c.transport, c.creds.AnisetteHeaders, sc)
		ns, iErr := sc.Inspect(ctx)
		if iErr == nil {
			inspectConfirmedAt = s.now().UTC()
			state.Transport = "native"
			if ns.Region != "" {
				state.Region = normalizeSetupRegion(ns.Region)
			}
			state.ICloudActivated = ns.AccountActivated
			state.TermsUpdateNeeded = ns.TermsUpdateNeeded
			state.TermsAccepted = ns.AccountActivated && !ns.TermsUpdateNeeded
			state.HasICloudMailbox = ns.HasICloudMailbox
			state.ICloudEmail = ns.ICloudEmail
			if state.TermsAccepted && state.HasICloudMailbox {
				liveMailbox = state.ICloudEmail
			}
			if !creationPending(progress) && state.ICloudActivated && !state.TermsUpdateNeeded && !state.HasICloudMailbox {
				sugs, sugErr := sc.EmailSuggestions(ctx)
				if sugErr == nil {
					state.Suggestions = convertNativeSuggestions(sugs)
				} else if errors.Is(sugErr, applenative.ErrNativeSessionExpired) && !isNativeRecoveryStopLossError(sugErr) {
					sc.Close()
					c.close()
					return sugErr
				} else if errors.Is(sugErr, applenative.ErrNativeSetupBridgeRequired) {
					needBridge = true
				} else {
					nativeStepErr = sugErr
				}
			}
		} else if errors.Is(iErr, applenative.ErrNativeSessionExpired) && !isNativeRecoveryStopLossError(iErr) {
			sc.Close()
			c.close()
			return iErr
		} else if errors.Is(iErr, applenative.ErrNativeSetupBridgeRequired) {
			needBridge = true
		} else {
			nativeStepErr = iErr
		}
		conn = c
		setupClient = sc
		nativeStatus = ns
		inspectErr = iErr
		return nil
	})
	if openErr != nil {
		if setupClient != nil {
			setupClient.Close()
		}
		if conn != nil {
			conn.close()
		}
		if errors.Is(openErr, ErrAuthRequired) {
			conn = nil
			setupClient = nil
			needBridge = true
			inspectErr = applenative.ErrNativeSetupBridgeRequired
		} else {
			return ICloudMailSetupState{}, openErr
		}
	}
	if conn != nil {
		urls = setupClient.ServiceDataURLs()
		nativeMailAuthoritative = inspectErr == nil && (nativeStatus.HasICloudMailbox || nativeStatus.MailExplicitlyDisabled || (!nativeStatus.TermsUpdateNeeded && nativeStatus.AccountActivated))
		lockErr = s.withAccountLock(ctx, accountID, func() error {
			loadLatestUnderLock := func() {
				concurrentRotated = true
				latestAccount, acctErr := s.repo.GetAccount(ctx, accountID)
				if acctErr != nil {
					reloadErr = acctErr
					return
				}
				if !sameNativeAccount(conn.account, latestAccount) {
					reloadErr = store.ErrNativeAccountChanged
					return
				}
				latestConn, latestErr := s.nativeCapabilitySession(ctx, accountID)
				if latestErr != nil {
					reloadErr = latestErr
					return
				}
				defer clearNativeCapabilitySession(latestConn)
				if !sameNativeAccount(conn.account, latestConn.account) {
					reloadErr = store.ErrNativeAccountChanged
					return
				}
				persistedURLs = maps.Clone(latestConn.secrets.ServiceDataURLs)
				persistedSetupConfirmedAt = nativeSetupConfirmedTime(latestConn)
				persistedMailConfirmedAt = nativeMailConfirmedTime(latestConn)
			}
			if err := s.checkNativeConnectionSource(ctx, conn); err != nil {
				loadLatestUnderLock()
				return nil
			}
			priorMailTS := nativeMailConfirmedTime(conn)
			if inspectErr == nil {
				confirmedTS := inspectConfirmedAt
				if confirmedTS.IsZero() {
					confirmedTS = s.now().UTC()
				}
				stampNativeSetupConfirmedAt(urls, confirmedTS)
				if nativeMailAuthoritative {
					if nativeStatus.MailExplicitlyDisabled {
						purgeDisabledNativeMailAttributes(urls)
					}
					stampNativeMailConfirmedAt(urls, confirmedTS)
				} else if urls[nativeMailConfirmedAtKey] == "" && !priorMailTS.IsZero() && nativeURLsHaveExplicitMailState(urls) {
					stampNativeMailConfirmedAt(urls, priorMailTS)
				}
			}
			if !maps.Equal(urls, conn.secrets.ServiceDataURLs) {
				conn.secrets.ServiceDataURLs = maps.Clone(urls)
				if err := s.persistNativeConnection(ctx, conn); err != nil {
					if errors.Is(err, store.ErrNativeAccountChanged) {
						loadLatestUnderLock()
						return nil
					}
					return err
				}
			}
			persistedURLs = maps.Clone(conn.secrets.ServiceDataURLs)
			persistedSetupConfirmedAt = nativeSetupConfirmedTime(conn)
			persistedMailConfirmedAt = nativeMailConfirmedTime(conn)
			return nil
		})
		setupClient.Close()
		conn.close()
	}

	if reloadErr != nil {
		return ICloudMailSetupState{}, reloadErr
	}
	if lockErr != nil {
		return ICloudMailSetupState{}, lockErr
	}
	if nativeStepErr != nil {
		return ICloudMailSetupState{}, nativeStepErr
	}

	if inspectErr == nil {
		var (
			cachedWebRes hmesync.ICloudMailBridgeResult
			hasCachedWeb bool
		)
		if bridge := s.icloudMailBridge(); bridge != nil {
			res, ok, bErr := bridge.BridgeInspectICloudMailSetup(ctx, accountID, false)
			if isFatalSetupAccountOrContextError(bErr) {
				return ICloudMailSetupState{}, bErr
			}
			if bErr == nil && ok {
				cachedWebRes = res
				hasCachedWeb = true
			}
		}
		if concurrentRotated {
			termsNeeded, termsKnown := nativeCachedTermsFlag(persistedURLs)
			activated, activatedKnown := nativeCachedAccountActivated(persistedURLs)
			if (termsKnown || activatedKnown) && !persistedSetupConfirmedAt.IsZero() && !persistedSetupConfirmedAt.Before(inspectStartedAt) {
				if termsKnown {
					state.TermsUpdateNeeded = termsNeeded
					state.TermsAccepted = !termsNeeded
					state.ICloudActivated = !termsNeeded
				}
				if activatedKnown && !activated {
					state.TermsUpdateNeeded = true
					state.TermsAccepted = false
					state.ICloudActivated = false
				}
				if state.TermsUpdateNeeded {
					state.Suggestions = []ICloudMailSuggestionDTO{}
				}
			}
		} else if persistedURLs == nil {
			persistedURLs = urls
		}
		cachedWebTermsTS := bridgeTermsTime(cachedWebRes)
		if hasCachedWeb && !cachedWebTermsTS.IsZero() && !persistedSetupConfirmedAt.IsZero() && cachedWebTermsTS.After(persistedSetupConfirmedAt) {
			if cachedWebRes.TermsUpdateNeeded {
				state.TermsUpdateNeeded = true
				state.TermsAccepted = false
				state.ICloudActivated = false
				state.Suggestions = []ICloudMailSuggestionDTO{}
			} else if cachedWebRes.TermsAccepted {
				state.TermsUpdateNeeded = false
				state.TermsAccepted = true
				state.ICloudActivated = true
			}
		}
		cachedWebMailTS := bridgeMailTime(cachedWebRes)
		webMailNewer := hasCachedWeb && !cachedWebMailTS.IsZero() && (persistedMailConfirmedAt.IsZero() || cachedWebMailTS.After(persistedMailConfirmedAt))
		shouldMergeMail := !nativeMailAuthoritative ||
			webMailNewer ||
			(concurrentRotated && nativeURLsHaveExplicitMailState(persistedURLs) && !persistedMailConfirmedAt.IsZero() && !persistedMailConfirmedAt.Before(inspectStartedAt)) ||
			(concurrentRotated && hasCachedWeb && !cachedWebMailTS.IsZero() && !cachedWebMailTS.Before(inspectStartedAt))
		if shouldMergeMail {
			resolvedEmail, hasMailbox, _ := resolveCachedICloudMailbox(account, persistedURLs, persistedMailConfirmedAt, cachedWebRes, hasCachedWeb)
			state.HasICloudMailbox = hasMailbox
			state.ICloudEmail = resolvedEmail
			if state.HasICloudMailbox {
				state.Suggestions = []ICloudMailSuggestionDTO{}
			}
		}
	}

	if needBridge {
		bridge := s.icloudMailBridge()
		if bridge == nil {
			if inspectErr != nil {
				return ICloudMailSetupState{}, ErrICloudMailBridgeRequired
			}
		} else if res, ok, bErr := bridge.BridgeInspectICloudMailSetup(ctx, accountID, true); bErr != nil {
			if inspectErr != nil || isSetupRateLimitedError(bErr) || isFatalSetupAccountOrContextError(bErr) {
				return ICloudMailSetupState{}, bErr
			}
		} else if ok {
			nowFallback := s.now().UTC()
			if res.TermsUpdatedAt.IsZero() && res.UpdatedAt.IsZero() {
				res.TermsUpdatedAt = nowFallback
			}
			if res.MailUpdatedAt.IsZero() && res.UpdatedAt.IsZero() {
				res.MailUpdatedAt = nowFallback
			}
			if res.UpdatedAt.IsZero() {
				res.UpdatedAt = nowFallback
			}
			if inspectErr != nil {
				state.Transport = "native_setup_bridge"
			}
			if res.Region != "" {
				state.Region = normalizeSetupRegion(res.Region)
			}
			termsAcceptedFresh := !res.TermsUpdateNeeded && res.TermsAccepted
			if termsAcceptedFresh {
				state.TermsUpdateNeeded = false
				state.TermsAccepted = true
				state.ICloudActivated = true
			} else if res.TermsUpdateNeeded {
				state.TermsUpdateNeeded = true
				state.TermsAccepted = false
				state.ICloudActivated = false
			}
			if !res.MailExplicitlyDisabled && res.HasICloudMail && isAppleICloudMailboxAddress(res.ICloudEmail) {
				if termsAcceptedFresh {
					liveMailbox = res.ICloudEmail
				}
				state.HasICloudMailbox = true
				state.ICloudEmail = strings.ToLower(strings.TrimSpace(res.ICloudEmail))
			} else if res.MailExplicitlyDisabled || (!res.HasICloudMail && (res.Status == "needs_email_creation" || termsAcceptedFresh)) {
				state.HasICloudMailbox = false
				state.ICloudEmail = ""
			}
			snap := s.syncNativeSessionFromBridge(ctx, accountID, res)
			if snap.hasNative {
				termsNeeded, termsKnown := nativeCachedTermsFlag(snap.urls)
				activated, activatedKnown := nativeCachedAccountActivated(snap.urls)
				if (termsKnown || activatedKnown) && !snap.setupConfirmedAt.IsZero() && bridgeTermsTime(res).Before(snap.setupConfirmedAt) {
					if termsKnown {
						state.TermsUpdateNeeded = termsNeeded
						state.TermsAccepted = !termsNeeded
						state.ICloudActivated = !termsNeeded
					}
					if activatedKnown && !activated {
						state.TermsUpdateNeeded = true
						state.TermsAccepted = false
						state.ICloudActivated = false
					}
				}
				resolvedEmail, hasMailbox, _ := resolveCachedICloudMailbox(account, snap.urls, snap.mailConfirmedAt, res, true)
				state.HasICloudMailbox = hasMailbox
				state.ICloudEmail = resolvedEmail
			}
			if !state.HasICloudMailbox && len(state.Suggestions) == 0 && len(res.Suggestions) > 0 {
				state.Suggestions = convertAppleSuggestions(res.Suggestions)
			}
		} else if openErr != nil {
			return ICloudMailSetupState{}, openErr
		}
	}

	if latestAccount, latestAcctErr := s.checkICloudMailAccount(ctx, accountID); latestAcctErr != nil {
		return ICloudMailSetupState{}, latestAcctErr
	} else if !sameNativeAccount(account, latestAccount) {
		return ICloudMailSetupState{}, store.ErrNativeAccountChanged
	}

	state.Status = deriveICloudMailSetupStatus(state)
	s.attachHMEToSetupState(ctx, account, &state, true)
	if creationPending(progress) && state.HasICloudMailbox && state.TermsAccepted && !state.TermsUpdateNeeded &&
		strings.EqualFold(liveMailbox, progress.CandidateEmail) && strings.EqualFold(state.ICloudEmail, progress.CandidateEmail) {
		if _, err := repo.FinishMailSetup(ctx, account, progress.OperationID, "ready"); err != nil {
			return ICloudMailSetupState{}, err
		}
	}
	progress, err = repo.GetMailSetupProgress(ctx, account)
	if err != nil {
		return ICloudMailSetupState{}, err
	}
	state.applyProgress(progress)
	return state, nil
}

func deriveICloudMailSetupStatus(state ICloudMailSetupState) string {
	switch {
	case state.ChallengeID != "":
		return "two_factor_required"
	case state.TermsUpdateNeeded:
		return "needs_terms"
	case state.HasICloudMailbox && state.ICloudEmail != "":
		return "ready"
	case state.TermsAccepted || state.ICloudActivated:
		return "needs_email_creation"
	default:
		return "needs_activation"
	}
}

func (s *Service) persistConfirmedNativeSetup(
	ctx context.Context,
	accountID int64,
	conn *familyConnection,
	urls map[string]string,
	prevConfirmedMailbox string,
	initialURLs map[string]string,
	currentStatus applenative.NativeICloudSetupStatus,
	currentSuggestions []applenative.NativeEmailSuggestion,
	requireSuggestions bool,
	confirmedAt time.Time,
) (applenative.NativeICloudSetupStatus, []applenative.NativeEmailSuggestion, error) {
	clonedURLs := maps.Clone(urls)
	if clonedURLs == nil {
		clonedURLs = make(map[string]string)
	}
	mailExplicitlyDisabled := currentStatus.MailExplicitlyDisabled
	if mailExplicitlyDisabled {
		prevConfirmedMailbox = ""
		purgeDisabledNativeMailAttributes(clonedURLs)
	}
	nowTS := confirmedAt.UTC()
	if nowTS.IsZero() {
		nowTS = s.now().UTC()
	}
	stampNativeSetupConfirmedAt(clonedURLs, nowTS)
	if currentStatus.HasICloudMailbox || mailExplicitlyDisabled || (!currentStatus.TermsUpdateNeeded && currentStatus.AccountActivated) {
		stampNativeMailConfirmedAt(clonedURLs, nowTS)
	}

	persistErr := s.withAccountLock(ctx, accountID, func() error {
		if err := s.checkNativeConnectionSource(ctx, conn); err != nil {
			return err
		}
		conn.secrets.ServiceDataURLs = maps.Clone(clonedURLs)
		return s.persistNativeConnection(ctx, conn)
	})
	if persistErr == nil {
		return currentStatus, currentSuggestions, nil
	}
	if !errors.Is(persistErr, store.ErrNativeAccountChanged) {
		return applenative.NativeICloudSetupStatus{}, nil, persistErr
	}

	// Native session version changed concurrently during the network round-trip.
	// Re-open the latest session, verify the confirmed setup state against it, and persist.
	const maxReconcileAttempts = 2
	for range maxReconcileAttempts {
		freshConn, freshErr := s.openFamily(ctx, accountID)
		if freshErr != nil {
			return applenative.NativeICloudSetupStatus{}, nil, freshErr
		}
		if !sameNativeAccount(conn.account, freshConn.account) {
			freshConn.close()
			return applenative.NativeICloudSetupStatus{}, nil, store.ErrNativeAccountChanged
		}
		freshClient := applenative.NewICloudMailSetupClient(s.familyHTTPTransport(freshConn.transport), s.cfg.NativeTimeout, freshConn.secrets, freshConn.creds.AnisetteHeaders)
		s.attachFreshSetupHeaders(ctx, accountID, freshConn.transport, freshConn.creds.AnisetteHeaders, freshClient)
		freshStatus, inspectErr := freshClient.Inspect(ctx)
		if inspectErr != nil {
			freshClient.Close()
			freshConn.close()
			return applenative.NativeICloudSetupStatus{}, nil, inspectErr
		}
		retryTS := s.now().UTC()
		if !freshStatus.AccountActivated || freshStatus.TermsUpdateNeeded {
			freshClient.Close()
			freshConn.close()
			return applenative.NativeICloudSetupStatus{}, nil, ErrICloudTermsStillPending
		}
		if freshStatus.HasICloudMailbox && freshStatus.ICloudEmail != "" {
			mailExplicitlyDisabled = false
			prevConfirmedMailbox = freshStatus.ICloudEmail
		} else if freshStatus.MailExplicitlyDisabled {
			mailExplicitlyDisabled = true
			prevConfirmedMailbox = ""
		}
		if mailExplicitlyDisabled && !freshStatus.HasICloudMailbox {
			freshStatus.MailExplicitlyDisabled = true
			freshClient.MarkMailExplicitlyDisabled()
		} else if !freshStatus.HasICloudMailbox && prevConfirmedMailbox != "" {
			freshStatus.HasICloudMailbox = true
			freshStatus.ICloudEmail = prevConfirmedMailbox
			freshClient.RestoreConfirmedMailbox(prevConfirmedMailbox, initialURLs)
		}
		nextSuggestions := currentSuggestions
		var sugBridgeErr error
		if !freshStatus.HasICloudMailbox && requireSuggestions && len(nextSuggestions) == 0 {
			sugs, sugErr := freshClient.EmailSuggestions(ctx)
			if sugErr == nil {
				nextSuggestions = sugs
			} else if errors.Is(sugErr, applenative.ErrNativeSetupBridgeRequired) {
				sugBridgeErr = sugErr
			} else {
				freshClient.Close()
				freshConn.close()
				return applenative.NativeICloudSetupStatus{}, nil, sugErr
			}
		}
		freshURLs := freshClient.ServiceDataURLs()
		stampNativeSetupConfirmedAt(freshURLs, retryTS)
		stampNativeMailConfirmedAt(freshURLs, retryTS)
		freshStatus.ServiceDataURLs = maps.Clone(freshURLs)
		freshClient.Close()

		retryErr := s.withAccountLock(ctx, accountID, func() error {
			if err := s.checkNativeConnectionSource(ctx, freshConn); err != nil {
				return err
			}
			freshConn.secrets.ServiceDataURLs = maps.Clone(freshURLs)
			return s.persistNativeConnection(ctx, freshConn)
		})
		freshConn.close()
		if retryErr == nil {
			if sugBridgeErr != nil {
				return freshStatus, nil, sugBridgeErr
			}
			return freshStatus, nextSuggestions, nil
		}
		if !errors.Is(retryErr, store.ErrNativeAccountChanged) {
			return applenative.NativeICloudSetupStatus{}, nil, retryErr
		}
	}
	return applenative.NativeICloudSetupStatus{}, nil, store.ErrNativeAccountChanged
}

func (s *Service) finalizeNativeActivatedSetupState(
	ctx context.Context,
	account domain.Account,
	state ICloudMailSetupState,
	reconciledStatus applenative.NativeICloudSetupStatus,
	reconciledSugs []applenative.NativeEmailSuggestion,
) (ICloudMailSetupState, error) {
	latestAccount, acctErr := s.checkICloudMailAccount(ctx, account.ID)
	if acctErr != nil {
		return ICloudMailSetupState{}, acctErr
	}
	if !sameNativeAccount(account, latestAccount) {
		return ICloudMailSetupState{}, store.ErrNativeAccountChanged
	}

	persistedURLs := maps.Clone(reconciledStatus.ServiceDataURLs)
	var (
		persistedSetupConfirmedAt time.Time
		persistedMailConfirmedAt  time.Time
		hasPersistedNative        bool
	)
	if capConn, capErr := s.nativeCapabilitySession(ctx, account.ID); capErr == nil {
		if !sameNativeAccount(account, capConn.account) {
			clearNativeCapabilitySession(capConn)
			return ICloudMailSetupState{}, store.ErrNativeAccountChanged
		}
		persistedURLs = maps.Clone(capConn.secrets.ServiceDataURLs)
		persistedSetupConfirmedAt = nativeSetupConfirmedTime(capConn)
		persistedMailConfirmedAt = nativeMailConfirmedTime(capConn)
		hasPersistedNative = true
		clearNativeCapabilitySession(capConn)
	} else if isFatalSetupAccountOrContextError(capErr) || errors.Is(capErr, applenative.ErrNativeSessionExpired) {
		return ICloudMailSetupState{}, capErr
	}
	if !hasPersistedNative && !nativeURLsHaveExplicitMailState(persistedURLs) {
		if persistedURLs == nil {
			persistedURLs = make(map[string]string)
		}
		if reconciledStatus.HasICloudMailbox && isAppleICloudMailboxAddress(reconciledStatus.ICloudEmail) {
			norm := strings.ToLower(strings.TrimSpace(reconciledStatus.ICloudEmail))
			persistedURLs["nativeICloudAlias"] = norm
			persistedURLs["mailPrimaryEmail"] = norm
			persistedURLs["mailAvailable"] = "true"
		} else if !reconciledStatus.TermsUpdateNeeded && reconciledStatus.AccountActivated {
			persistedURLs["mailAvailable"] = "false"
		}
	}

	var (
		cachedWebRes hmesync.ICloudMailBridgeResult
		hasCachedWeb bool
	)
	if bridge := s.icloudMailBridge(); bridge != nil {
		res, ok, bErr := bridge.BridgeInspectICloudMailSetup(ctx, account.ID, false)
		if isFatalSetupAccountOrContextError(bErr) {
			return ICloudMailSetupState{}, bErr
		}
		if bErr == nil && ok {
			cachedWebRes = res
			hasCachedWeb = true
		}
	}

	if reg := strings.TrimSpace(persistedURLs["nativeRegion"]); reg != "" {
		state.Region = normalizeSetupRegion(reg)
	} else if reconciledStatus.Region != "" {
		state.Region = normalizeSetupRegion(reconciledStatus.Region)
	}
	state.Transport = "native"

	nativeTermsNeeded, nativeTermsKnown := nativeCachedTermsFlag(persistedURLs)
	nativeActivated, nativeActivatedKnown := nativeCachedAccountActivated(persistedURLs)
	nativeStateKnown := nativeTermsKnown || nativeActivatedKnown
	if hasPersistedNative && nativeStateKnown {
		effectiveTermsNeeded := nativeTermsNeeded
		if nativeActivatedKnown && !nativeActivated {
			effectiveTermsNeeded = true
		}
		state.TermsUpdateNeeded = effectiveTermsNeeded
		state.TermsAccepted = !effectiveTermsNeeded
		state.ICloudActivated = !effectiveTermsNeeded
	} else {
		effectiveActivated := reconciledStatus.AccountActivated && !reconciledStatus.TermsUpdateNeeded
		state.TermsUpdateNeeded = !effectiveActivated
		state.TermsAccepted = effectiveActivated
		state.ICloudActivated = effectiveActivated
	}

	cachedWebTermsTS := bridgeTermsTime(cachedWebRes)
	webTermsNewer := hasCachedWeb && !cachedWebTermsTS.IsZero() && (persistedSetupConfirmedAt.IsZero() || cachedWebTermsTS.After(persistedSetupConfirmedAt))
	if hasCachedWeb && (!nativeStateKnown || webTermsNewer) {
		if cachedWebRes.TermsUpdateNeeded {
			state.TermsUpdateNeeded = true
			state.TermsAccepted = false
			state.ICloudActivated = false
		} else if cachedWebRes.TermsAccepted {
			state.TermsUpdateNeeded = false
			state.TermsAccepted = true
			state.ICloudActivated = true
		}
		if cachedWebRes.Region != "" && webTermsNewer {
			state.Region = normalizeSetupRegion(cachedWebRes.Region)
		}
	}
	if state.TermsUpdateNeeded || !state.TermsAccepted || !state.ICloudActivated {
		return ICloudMailSetupState{}, ErrICloudTermsStillPending
	}

	resolvedEmail, hasMailbox, _ := resolveCachedICloudMailbox(account, persistedURLs, persistedMailConfirmedAt, cachedWebRes, hasCachedWeb)
	state.HasICloudMailbox = hasMailbox
	state.ICloudEmail = resolvedEmail
	if state.HasICloudMailbox {
		state.Suggestions = []ICloudMailSuggestionDTO{}
	} else {
		state.Suggestions = convertNativeSuggestions(reconciledSugs)
		if len(state.Suggestions) == 0 && hasCachedWeb && len(cachedWebRes.Suggestions) > 0 {
			state.Suggestions = convertAppleSuggestions(cachedWebRes.Suggestions)
		}
	}

	s.clearNativeHMEUnavailableFlagIfActivated(ctx, account.ID)
	if state.HasICloudMailbox && state.ICloudEmail != "" {
		s.refreshNativeMailConfigBestEffort(ctx, account.ID)
	}
	state.Status = deriveICloudMailSetupStatus(state)
	s.attachHMEToSetupState(ctx, account, &state, false)
	return state, nil
}

// ActivateICloudMailSetup enables iCloud, accepts pending iCloud terms and
// regional privacy notices (Apple / GCBD), and fetches recommended @icloud.com
// addresses. It attempts Apple's native device protocol first and seamlessly
// bridges via saved credentials + local virtual-device 2FA when Setup requires WebAuth.
func (s *Service) ActivateICloudMailSetup(ctx context.Context, accountID, adminID int64, input ICloudMailActivateInput) (ICloudMailSetupState, error) {
	defer clear(input.Password)
	account, err := s.checkICloudMailAccount(ctx, accountID)
	if err != nil {
		return ICloudMailSetupState{}, err
	}
	state := s.baseICloudMailSetupState(ctx, account)

	// 1. Native-first execution via authenticated native device session.
	var (
		nativeStatus         applenative.NativeICloudSetupStatus
		confirmedNativeTS    time.Time
		nativeStepErr        error
		initialURLs          map[string]string
		prevConfirmedMailbox string
		nativeTermsSubmitted bool
		nativeTermsConfirmed bool
	)
	var (
		conn        *familyConnection
		setupClient *applenative.ICloudMailSetupClient
		inspectErr  error
	)
	openErr := s.WithNativeSessionRecovery(ctx, accountID, func() error {
		if setupClient != nil {
			setupClient.Close()
			setupClient = nil
		}
		if conn != nil {
			conn.close()
			conn = nil
		}
		c, err := s.openFamily(ctx, accountID)
		if err != nil {
			if errors.Is(err, ErrAuthRequired) {
				nativeStepErr = applenative.ErrNativeSetupBridgeRequired
				return nil
			}
			return err
		}
		sc := applenative.NewICloudMailSetupClient(s.familyHTTPTransport(c.transport), s.cfg.NativeTimeout, c.secrets, c.creds.AnisetteHeaders)
		s.attachFreshSetupHeaders(ctx, accountID, c.transport, c.creds.AnisetteHeaders, sc)
		ns, iErr := sc.Inspect(ctx)
		if errors.Is(iErr, applenative.ErrNativeSessionExpired) && !isNativeRecoveryStopLossError(iErr) {
			sc.Close()
			c.close()
			return iErr
		}
		conn = c
		setupClient = sc
		nativeStatus = ns
		inspectErr = iErr
		return nil
	})
	if openErr != nil {
		if setupClient != nil {
			setupClient.Close()
		}
		if conn != nil {
			conn.close()
		}
		if errors.Is(openErr, ErrAuthRequired) {
			conn = nil
			setupClient = nil
			nativeStepErr = applenative.ErrNativeSetupBridgeRequired
		} else {
			return ICloudMailSetupState{}, openErr
		}
	}
	if conn != nil {
		if inspectErr == nil {
			confirmedNativeTS = s.now().UTC()
			initialURLs = setupClient.ServiceDataURLs()
			if nativeStatus.HasICloudMailbox && nativeStatus.ICloudEmail != "" {
				prevConfirmedMailbox = nativeStatus.ICloudEmail
			}
			if nativeStatus.Region != "" {
				state.Region = normalizeSetupRegion(nativeStatus.Region)
			}
			if nativeStatus.TermsUpdateNeeded || !nativeStatus.AccountActivated {
				preDSID, preMME, preCK := conn.secrets.DSID, conn.secrets.MMEAuthToken, conn.secrets.CloudKitToken
				preURLs := maps.Clone(conn.secrets.ServiceDataURLs)
				dualAccepted, dualErr := s.tryNativeDualTermsForConnection(ctx, conn, state.Region, input.Locale, false)
				// Rebuild setupClient only when dual-terms activation rotated persisted native tokens/URLs,
				// and carry forward the mailbox state confirmed by the initial Inspect.
				if conn.secrets.DSID != preDSID || conn.secrets.MMEAuthToken != preMME || conn.secrets.CloudKitToken != preCK || !maps.Equal(preURLs, conn.secrets.ServiceDataURLs) {
					setupClient.Close()
					setupClient = applenative.NewICloudMailSetupClient(s.familyHTTPTransport(conn.transport), s.cfg.NativeTimeout, conn.secrets, conn.creds.AnisetteHeaders)
					s.attachFreshSetupHeaders(ctx, accountID, conn.transport, conn.creds.AnisetteHeaders, setupClient)
					if nativeStatus.MailExplicitlyDisabled {
						setupClient.MarkMailExplicitlyDisabled()
					} else if prevConfirmedMailbox != "" {
						setupClient.RestoreConfirmedMailbox(prevConfirmedMailbox, initialURLs)
					}
				}
				if stopDelegateActivation(dualErr) || isFatalSetupAccountIdentityError(dualErr) {
					nativeStepErr = dualErr
				} else if !dualAccepted {
					nativeStepErr = setupClient.AcceptTerms(ctx, input.Locale)
				}
				if nativeStepErr == nil {
					nativeTermsSubmitted = true
					var refreshedStatus applenative.NativeICloudSetupStatus
					var reErr error
					if confirmed, ok := setupClient.ConfirmedTermsStatus(); ok {
						refreshedStatus = confirmed
					} else {
						refreshedStatus, reErr = inspectTermsAcceptedWithPoll(ctx, setupClient.Inspect, 3, 600*time.Millisecond)
					}
					if reErr != nil {
						nativeStepErr = reErr
					} else if !refreshedStatus.AccountActivated || refreshedStatus.TermsUpdateNeeded {
						nativeStepErr = ErrICloudTermsStillPending
					} else {
						confirmedNativeTS = s.now().UTC()
						nativeTermsConfirmed = true
						if refreshedStatus.MailExplicitlyDisabled {
							prevConfirmedMailbox = ""
							setupClient.MarkMailExplicitlyDisabled()
							refreshedStatus.ServiceDataURLs = setupClient.ServiceDataURLs()
						}
						if !refreshedStatus.HasICloudMailbox && !refreshedStatus.MailExplicitlyDisabled && prevConfirmedMailbox != "" {
							refreshedStatus.HasICloudMailbox = true
							refreshedStatus.ICloudEmail = prevConfirmedMailbox
							setupClient.RestoreConfirmedMailbox(prevConfirmedMailbox, initialURLs)
							refreshedStatus.ServiceDataURLs = setupClient.ServiceDataURLs()
						}
						nativeStatus = refreshedStatus
					}
				}
			} else {
				nativeTermsConfirmed = true
			}
			if nativeStepErr == nil && nativeTermsConfirmed {
				if nativeStatus.HasICloudMailbox && nativeStatus.ICloudEmail != "" {
					urls := setupClient.ServiceDataURLs()
					setupClient.Close()
					reconciledStatus, reconciledSugs, persistErr := s.persistConfirmedNativeSetup(
						ctx, accountID, conn, urls, prevConfirmedMailbox, initialURLs, nativeStatus, nil, true, confirmedNativeTS,
					)
					conn.close()
					if persistErr != nil {
						if errors.Is(persistErr, applenative.ErrNativeSetupBridgeRequired) {
							nativeStatus = reconciledStatus
							nativeStepErr = persistErr
						} else {
							return ICloudMailSetupState{}, persistErr
						}
					} else {
						return s.finalizeNativeActivatedSetupState(ctx, account, state, reconciledStatus, reconciledSugs)
					}
				} else {
					suggestions, sugErr := setupClient.EmailSuggestions(ctx)
					if sugErr == nil {
						urls := setupClient.ServiceDataURLs()
						setupClient.Close()
						reconciledStatus, reconciledSugs, persistErr := s.persistConfirmedNativeSetup(
							ctx, accountID, conn, urls, prevConfirmedMailbox, initialURLs, nativeStatus, suggestions, true, confirmedNativeTS,
						)
						conn.close()
						if persistErr != nil {
							return ICloudMailSetupState{}, persistErr
						}
						return s.finalizeNativeActivatedSetupState(ctx, account, state, reconciledStatus, reconciledSugs)
					}
					nativeStepErr = sugErr
				}
			}
		} else {
			nativeStepErr = inspectErr
		}
		urls := setupClient.ServiceDataURLs()
		setupClient.Close()
		if nativeTermsConfirmed {
			reconciledStatus, _, persistErr := s.persistConfirmedNativeSetup(
				ctx, accountID, conn, urls, prevConfirmedMailbox, initialURLs, nativeStatus, nil, false, confirmedNativeTS,
			)
			conn.close()
			if persistErr != nil {
				return ICloudMailSetupState{}, persistErr
			}
			nativeStatus = reconciledStatus
		} else {
			if strings.EqualFold(strings.TrimSpace(urls["nativeTermsUpdateNeeded"]), "false") {
				origFlag := ""
				if initialURLs != nil {
					origFlag = initialURLs["nativeTermsUpdateNeeded"]
				} else if conn != nil && conn.secrets.ServiceDataURLs != nil {
					origFlag = conn.secrets.ServiceDataURLs["nativeTermsUpdateNeeded"]
				}
				if !strings.EqualFold(strings.TrimSpace(origFlag), "false") {
					if origFlag == "" {
						delete(urls, "nativeTermsUpdateNeeded")
					} else {
						urls["nativeTermsUpdateNeeded"] = origFlag
					}
				}
			}
			if strings.EqualFold(strings.TrimSpace(urls["nativeAccountActivated"]), "true") {
				origActivated := ""
				if initialURLs != nil {
					origActivated = initialURLs["nativeAccountActivated"]
				} else if conn != nil && conn.secrets.ServiceDataURLs != nil {
					origActivated = conn.secrets.ServiceDataURLs["nativeAccountActivated"]
				}
				if !strings.EqualFold(strings.TrimSpace(origActivated), "true") {
					if origActivated == "" {
						delete(urls, "nativeAccountActivated")
					} else {
						urls["nativeAccountActivated"] = origActivated
					}
				}
			}
			_ = s.withAccountLock(ctx, accountID, func() error {
				if err := s.checkNativeConnectionSource(ctx, conn); err != nil {
					return nil
				}
				if urls[nativeMailConfirmedAtKey] == "" && nativeURLsHaveExplicitMailState(urls) {
					if priorMailTS := nativeMailConfirmedTime(conn); !priorMailTS.IsZero() {
						stampNativeMailConfirmedAt(urls, priorMailTS)
					}
				}
				if !maps.Equal(urls, conn.secrets.ServiceDataURLs) {
					conn.secrets.ServiceDataURLs = maps.Clone(urls)
					return s.persistNativeConnection(ctx, conn)
				}
				return nil
			})
			conn.close()
		}
	}

	if !errors.Is(nativeStepErr, applenative.ErrNativeSetupBridgeRequired) {
		return ICloudMailSetupState{}, nativeStepErr
	}

	// 2. Seamless internal Setup/MCCGateway bridge only when native explicitly requires WebAuth Setup cookies.
	bridge := s.icloudMailBridge()
	if nativeTermsSubmitted || nativeTermsConfirmed {
		// Once native terms were accepted (or already confirmed accepted), try read-only
		// web session inspection/suggestions first so an active web session never repeats
		// sign-in or terms submission.
		if bridge == nil {
			if nativeTermsConfirmed {
				return s.finalizeNativeActivatedSetupState(ctx, account, state, nativeStatus, nil)
			}
			return ICloudMailSetupState{}, applenative.ErrUpstreamService
		}
		res, ok, bErr := bridge.BridgeInspectICloudMailSetup(ctx, accountID, true)
		if bErr != nil {
			return ICloudMailSetupState{}, bErr
		}
		if ok {
			if res.TermsUpdateNeeded || !res.TermsAccepted {
				return ICloudMailSetupState{}, ErrICloudTermsStillPending
			}
			if res.HasICloudMail || len(res.Suggestions) > 0 {
				return s.stateFromBridgeResult(ctx, account, state, res), nil
			}
		}
		// If no authenticated web session is available yet (or the cached web session
		// lacked mail cookies/suggestions), fall through to BridgeAcceptICloudTermsAndSuggestions
		// when credentials/saved login are available so MCCGateway can supply official
		// suggestions (runWebTermsFlow skips terms acceptance when Apple already reports
		// termsUpdateNeeded=false).
		hasBridgeCreds := strings.TrimSpace(string(input.Password)) != "" || input.UseSavedCredentials
		if !hasBridgeCreds {
			if nativeTermsConfirmed {
				return s.finalizeNativeActivatedSetupState(ctx, account, state, nativeStatus, nil)
			}
			return ICloudMailSetupState{}, applenative.ErrUpstreamService
		}
	}
	if bridge == nil {
		return ICloudMailSetupState{}, ErrICloudMailBridgeRequired
	}
	if (input.UseLocalDeviceCode || state.LocalCodeEligible) && s.runtimeManaged() {
		_ = s.PrepareRuntimeAccount(ctx, accountID)
	}
	res, err := bridge.BridgeAcceptICloudTermsAndSuggestions(
		ctx,
		adminID,
		accountID,
		string(input.Password),
		input.UseSavedCredentials,
		input.UseLocalDeviceCode,
		state.Region,
		input.Locale,
	)
	if err != nil {
		if errors.Is(err, hmesync.ErrSavedCredentialsRequired) {
			if nativeTermsSubmitted && nativeTermsConfirmed {
				return s.finalizeNativeActivatedSetupState(ctx, account, state, nativeStatus, nil)
			}
			return ICloudMailSetupState{}, ErrSavedPasswordUnavailable
		}
		return ICloudMailSetupState{}, err
	}
	if res.Status != "two_factor_required" && (!res.TermsAccepted || res.TermsUpdateNeeded) {
		return ICloudMailSetupState{}, ErrICloudTermsStillPending
	}
	return s.stateFromBridgeResult(ctx, account, state, res), nil
}

// VerifyICloudMailActivation submits a 6-digit 2FA verification code (or
// requests code delivery when action == "request_code") and completes pending
// iCloud terms acceptance + @icloud.com email suggestions.
func (s *Service) VerifyICloudMailActivation(ctx context.Context, accountID, adminID int64, input ICloudMailVerifyInput) (ICloudMailSetupState, error) {
	defer func() { input.Code = "" }()
	account, err := s.checkICloudMailAccount(ctx, accountID)
	if err != nil {
		return ICloudMailSetupState{}, err
	}
	bridge := s.icloudMailBridge()
	if bridge == nil {
		return ICloudMailSetupState{}, ErrICloudMailBridgeRequired
	}
	base := s.baseICloudMailSetupState(ctx, account)
	res, err := bridge.BridgeVerifyICloudActivation(
		ctx,
		adminID,
		accountID,
		strings.TrimSpace(input.ChallengeID),
		strings.TrimSpace(input.Action),
		strings.TrimSpace(input.Code),
		strings.TrimSpace(input.Method),
		input.PhoneID,
		strings.TrimSpace(input.Locale),
	)
	if err != nil {
		return ICloudMailSetupState{}, err
	}
	if res.Status != "two_factor_required" && (!res.TermsAccepted || res.TermsUpdateNeeded) {
		return ICloudMailSetupState{}, ErrICloudTermsStillPending
	}
	return s.stateFromBridgeResult(ctx, account, base, res), nil
}

func (s *Service) stateFromBridgeResult(ctx context.Context, account domain.Account, state ICloudMailSetupState, res hmesync.ICloudMailBridgeResult) ICloudMailSetupState {
	state.Transport = "native_setup_bridge"
	state.AutoVerified = res.AutoVerified
	if res.Region != "" {
		state.Region = normalizeSetupRegion(res.Region)
	}
	if res.Status == "two_factor_required" {
		state.Status = "two_factor_required"
		state.ChallengeID = res.ChallengeID
		applyBridgeVerificationMeta(&state, res.Verification)
		return state
	}
	nowFallback := s.now().UTC()
	if res.TermsUpdatedAt.IsZero() && res.UpdatedAt.IsZero() {
		res.TermsUpdatedAt = nowFallback
	}
	if res.MailUpdatedAt.IsZero() && res.UpdatedAt.IsZero() {
		res.MailUpdatedAt = nowFallback
	}
	if res.UpdatedAt.IsZero() {
		res.UpdatedAt = nowFallback
	}
	state.TermsAccepted = res.TermsAccepted
	state.TermsUpdateNeeded = res.TermsUpdateNeeded
	state.ICloudActivated = res.TermsAccepted && !res.TermsUpdateNeeded
	state.HasICloudMailbox = !res.MailExplicitlyDisabled && res.HasICloudMail && isAppleICloudMailboxAddress(res.ICloudEmail)
	if state.HasICloudMailbox {
		state.ICloudEmail = strings.ToLower(strings.TrimSpace(res.ICloudEmail))
	} else {
		state.ICloudEmail = ""
	}
	state.Suggestions = convertAppleSuggestions(res.Suggestions)
	snap := s.syncNativeSessionFromBridge(ctx, account.ID, res)
	if snap.hasNative {
		termsNeeded, termsKnown := nativeCachedTermsFlag(snap.urls)
		activated, activatedKnown := nativeCachedAccountActivated(snap.urls)
		if (termsKnown || activatedKnown) && !snap.setupConfirmedAt.IsZero() && bridgeTermsTime(res).Before(snap.setupConfirmedAt) {
			if termsKnown {
				state.TermsUpdateNeeded = termsNeeded
				state.TermsAccepted = !termsNeeded
				state.ICloudActivated = !termsNeeded
			}
			if activatedKnown && !activated {
				state.TermsUpdateNeeded = true
				state.TermsAccepted = false
				state.ICloudActivated = false
			}
		}
		resolvedEmail, hasMailbox, _ := resolveCachedICloudMailbox(account, snap.urls, snap.mailConfirmedAt, res, true)
		state.HasICloudMailbox = hasMailbox
		state.ICloudEmail = resolvedEmail
		if state.HasICloudMailbox {
			state.Suggestions = []ICloudMailSuggestionDTO{}
		}
	}
	if state.TermsAccepted && state.ICloudActivated {
		if state.HasICloudMailbox && (!snap.hasNative || snap.mailUpdated) {
			s.refreshNativeMailConfigBestEffort(ctx, account.ID)
		}
		s.clearNativeHMEUnavailableFlagIfActivated(ctx, account.ID)
	}
	state.Status = deriveICloudMailSetupStatus(state)
	s.attachHMEToSetupState(ctx, account, &state, false)
	return state
}

func inspectTermsAcceptedWithPoll(
	ctx context.Context,
	inspect func(context.Context) (applenative.NativeICloudSetupStatus, error),
	maxAttempts int,
	interval time.Duration,
) (applenative.NativeICloudSetupStatus, error) {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	var (
		status applenative.NativeICloudSetupStatus
		err    error
	)
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 && interval > 0 {
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				if err != nil {
					return status, err
				}
				return status, ctx.Err()
			case <-timer.C:
			}
		}
		status, err = inspect(ctx)
		if err != nil {
			if errors.Is(err, applenative.ErrNativeSessionExpired) ||
				errors.Is(err, applenative.ErrRateLimited) ||
				ctx.Err() != nil {
				return status, err
			}
			continue
		}
		if status.AccountActivated && !status.TermsUpdateNeeded {
			return status, nil
		}
	}
	return status, err
}

// CheckICloudMailAvailability validates a desired @icloud.com prefix/address
// and checks live availability against Apple's native/MCCGateway endpoint.
func (s *Service) CheckICloudMailAvailability(ctx context.Context, accountID int64, rawEmail string) (ICloudMailAvailabilityState, error) {
	if _, err := s.checkICloudMailAccount(ctx, accountID); err != nil {
		return ICloudMailAvailabilityState{}, err
	}
	normalized, localPart, reason, ok := applenative.ValidateDesiredICloudEmail(rawEmail)
	if !ok {
		trimmed := strings.ToLower(strings.TrimSpace(rawEmail))
		return ICloudMailAvailabilityState{
			Email:       trimmed,
			LocalPart:   localPart,
			ValidFormat: false,
			Available:   false,
			Reason:      reason,
		}, nil
	}

	// Native-first availability check. Seamlessly bridge when native auth is not yet established or requires WebAuth.
	checkErr := applenative.ErrNativeSetupBridgeRequired
	var avail bool
	openErr := s.WithNativeSessionRecovery(ctx, accountID, func() error {
		conn, err := s.openFamily(ctx, accountID)
		if err != nil {
			if errors.Is(err, ErrAuthRequired) {
				checkErr = applenative.ErrNativeSetupBridgeRequired
				return nil
			}
			return err
		}
		defer conn.close()
		if s.icloudMailBridge() != nil &&
			strings.TrimSpace(conn.secrets.ServiceDataURLs["nativeSetupConfirmedAt"]) != "" &&
			strings.TrimSpace(conn.secrets.ServiceDataURLs["nativeMCCGatewayURL"]) == "" {
			checkErr = applenative.ErrNativeSetupBridgeRequired
			return nil
		}
		setupClient := applenative.NewICloudMailSetupClient(s.familyHTTPTransport(conn.transport), s.cfg.NativeTimeout, conn.secrets, conn.creds.AnisetteHeaders)
		s.attachFreshSetupHeaders(ctx, accountID, conn.transport, conn.creds.AnisetteHeaders, setupClient)
		defer setupClient.Close()
		var cErr error
		avail, cErr = setupClient.CheckEmailAvailability(ctx, normalized)
		if errors.Is(cErr, applenative.ErrNativeSessionExpired) && !isNativeRecoveryStopLossError(cErr) {
			return cErr
		}
		checkErr = cErr
		return nil
	})
	if openErr != nil {
		if !errors.Is(openErr, ErrAuthRequired) {
			return ICloudMailAvailabilityState{}, openErr
		}
		checkErr = applenative.ErrNativeSetupBridgeRequired
	}
	if checkErr == nil {
		msg := ""
		if !avail {
			msg = "该 @icloud.com 邮箱已被占用，请更换其他前缀或选择推荐地址"
		}
		return ICloudMailAvailabilityState{
			Email:       normalized,
			LocalPart:   localPart,
			ValidFormat: true,
			Available:   avail,
			Reason:      msg,
		}, nil
	}
	if !errors.Is(checkErr, applenative.ErrNativeSetupBridgeRequired) {
		return ICloudMailAvailabilityState{}, checkErr
	}

	bridge := s.icloudMailBridge()
	if bridge == nil {
		return ICloudMailAvailabilityState{}, ErrICloudMailBridgeRequired
	}
	res, err := bridge.BridgeCheckICloudEmailAvailability(ctx, accountID, normalized)
	if err != nil {
		return ICloudMailAvailabilityState{}, err
	}
	msg := ""
	if !res.Available {
		msg = "该 @icloud.com 邮箱已被占用，请更换其他前缀或选择推荐地址"
	}
	return ICloudMailAvailabilityState{
		Email:       normalized,
		LocalPart:   localPart,
		ValidFormat: true,
		Available:   res.Available,
		Reason:      msg,
	}, nil
}

func needsNativeMailTransport(account domain.Account) bool {
	if account.ReceiverID != nil || domain.UsesForwardedICloudIMAP(account) {
		return false
	}
	return account.ReceiveMode == domain.ReceiveModeNone ||
		(account.ReceiveMode == domain.ReceiveModeIMAP && strings.TrimSpace(account.PasswordCiphertext) == "")
}

func (s *Service) verifyAuthoritativeCreatedMailState(
	ctx context.Context,
	expectedAccount domain.Account,
	expectedEmail string,
) (ICloudMailSetupState, error) {
	curState, getErr := s.GetICloudMailSetup(ctx, expectedAccount.ID, false)
	if getErr != nil {
		return ICloudMailSetupState{}, getErr
	}
	latestAccount, latestAcctErr := s.checkICloudMailAccount(ctx, expectedAccount.ID)
	if latestAcctErr != nil {
		return ICloudMailSetupState{}, latestAcctErr
	}
	if !sameNativeAccount(expectedAccount, latestAccount) {
		return ICloudMailSetupState{}, store.ErrNativeAccountChanged
	}
	if curState.TermsUpdateNeeded || !curState.TermsAccepted {
		return ICloudMailSetupState{}, ErrICloudTermsStillPending
	}
	if curState.HasICloudMailbox && curState.ICloudEmail != "" && !strings.EqualFold(curState.ICloudEmail, expectedEmail) {
		return ICloudMailSetupState{}, ErrICloudMailAlreadyCreated
	}
	if !curState.HasICloudMailbox || !strings.EqualFold(curState.ICloudEmail, expectedEmail) {
		return ICloudMailSetupState{}, applenative.ErrICloudMailUnconfirmed
	}
	return curState, nil
}

// CreateICloudMailAddress claims and activates the chosen @icloud.com mailbox
// (either from Apple's suggestions or a custom available handle), refreshes
// native IMAP credentials without mutating Account.Email (preserving AAD), and
// optionally switches Hide My Email forwarding to the new @icloud.com address.
func (s *Service) CreateICloudMailAddress(ctx context.Context, accountID int64, input ICloudMailCreateInput) (result ICloudMailSetupState, resultErr error) {
	account, err := s.checkICloudMailAccount(ctx, accountID)
	if err != nil {
		return ICloudMailSetupState{}, err
	}
	normalized, _, _, ok := applenative.ValidateDesiredICloudEmail(input.Email)
	if !ok {
		return ICloudMailSetupState{}, ErrICloudMailInvalidFormat
	}
	repo, progress, err := s.mailProgress(ctx, account)
	if err != nil {
		return ICloudMailSetupState{}, err
	}
	existing := s.cachedICloudEmailForAccount(ctx, account)
	if creationPending(progress) || (progress.State == "ready" && existing == "") {
		live, err := s.GetICloudMailSetup(ctx, accountID, true)
		if err != nil {
			return ICloudMailSetupState{}, err
		}
		if live.TermsUpdateNeeded {
			return ICloudMailSetupState{}, ErrICloudTermsStillPending
		}
		if live.HasICloudMailbox && live.ICloudEmail != "" && !strings.EqualFold(live.ICloudEmail, normalized) {
			return ICloudMailSetupState{}, ErrICloudMailAlreadyCreated
		}
		if creationPending(progress) && !progress.UpdatedAt.IsZero() && s.now().Sub(progress.UpdatedAt) >= 30*time.Minute &&
			!live.HasICloudMailbox && strings.TrimSpace(live.ICloudEmail) == "" {
			changed, finErr := repo.FinishMailSetup(ctx, account, progress.OperationID, "missing")
			if finErr != nil {
				return ICloudMailSetupState{}, finErr
			}
			if !changed {
				return ICloudMailSetupState{}, ErrICloudMailCreationPending
			}
			existing = ""
		} else if live.MailCreationState != "ready" || !live.HasICloudMailbox || !strings.EqualFold(live.ICloudEmail, normalized) {
			return ICloudMailSetupState{}, ErrICloudMailCreationPending
		} else {
			existing = live.ICloudEmail
		}
	}
	defer func() {
		if resultErr == nil {
			p, err := repo.GetMailSetupProgress(ctx, account)
			if err != nil {
				resultErr = err
				return
			}
			result.applyProgress(p)
		}
	}()
	if existing != "" {
		if strings.EqualFold(existing, normalized) {
			state, getErr := s.GetICloudMailSetup(ctx, accountID, false)
			if getErr != nil {
				return ICloudMailSetupState{}, getErr
			}
			if state.TermsUpdateNeeded || !state.TermsAccepted || !state.HasICloudMailbox || !strings.EqualFold(state.ICloudEmail, normalized) {
				refreshed, refErr := s.GetICloudMailSetup(ctx, accountID, true)
				if refErr != nil {
					return ICloudMailSetupState{}, refErr
				}
				state = refreshed
				if state.TermsUpdateNeeded || !state.TermsAccepted {
					return ICloudMailSetupState{}, ErrICloudTermsStillPending
				}
				if state.HasICloudMailbox && state.ICloudEmail != "" && !strings.EqualFold(state.ICloudEmail, normalized) {
					return ICloudMailSetupState{}, ErrICloudMailAlreadyCreated
				}
			}
			if state.HasICloudMailbox && strings.EqualFold(state.ICloudEmail, normalized) {
				var (
					syncPending bool
					syncWarning string
					hme         AccountHMEForwardingState
					hasLiveHME  bool
				)
				if input.SetAsHMEForwardTo {
					var switchErr error
					forwardID := rand.Text()
					if err := repo.SetMailForwardIntent(ctx, account, normalized, forwardID); err != nil {
						return ICloudMailSetupState{}, err
					}
					syncPending, syncWarning, switchErr = s.tryAutoSwitchHMEForwardingOnCreate(ctx, account, normalized, forwardID)
					if switchErr != nil {
						return ICloudMailSetupState{}, switchErr
					}
					hme, _ = s.populateHMEForwardingState(ctx, account, normalized, true)
					hasLiveHME = true
				}
				verifiedState, authErr := s.verifyAuthoritativeCreatedMailState(ctx, account, normalized)
				if authErr != nil {
					return ICloudMailSetupState{}, authErr
				}
				if hasLiveHME {
					verifiedState.applyHMEForwarding(hme)
				}
				verifiedState.CreatedEmail = verifiedState.ICloudEmail
				verifiedState.HMEForwardSyncPending = syncPending
				verifiedState.HMEForwardSyncWarning = syncWarning
				verifiedState.Status = deriveICloudMailSetupStatus(verifiedState)
				return verifiedState, nil
			}
		} else {
			return ICloudMailSetupState{}, ErrICloudMailAlreadyCreated
		}
	}

	var (
		claimedEmail     string
		claimConfirmedAt time.Time
		transport        string
	)
	if ensureErr := s.EnsureNativeSession(ctx, accountID); ensureErr != nil && !errors.Is(ensureErr, ErrAuthRequired) {
		return ICloudMailSetupState{}, ensureErr
	}
	conn, openErr := s.openFamily(ctx, accountID)
	if openErr != nil && !errors.Is(openErr, ErrAuthRequired) {
		return ICloudMailSetupState{}, openErr
	}
	if conn != nil && !sameNativeAccount(account, conn.account) {
		conn.close()
		return ICloudMailSetupState{}, store.ErrNativeAccountChanged
	}
	operationID := rand.Text()
	started, err := repo.BeginMailSetup(ctx, account, normalized, operationID, input.SetAsHMEForwardTo)
	if err != nil || !started {
		if conn != nil {
			conn.close()
		}
		if err == nil {
			err = ErrICloudMailCreationPending
		}
		return ICloudMailSetupState{}, err
	}
	// Release the slot only before dispatch or on a definite rejection.
	// Even cancellation can follow an accepted write.
	finish := func(next string) error {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		changed, err := repo.FinishMailSetup(saveCtx, account, operationID, next)
		if err != nil || changed || next != "ready" {
			return err
		}
		current, err := repo.GetMailSetupProgress(saveCtx, account)
		if err != nil {
			return err
		}
		if current.OperationID != operationID || current.State != "ready" {
			return ErrICloudMailCreationPending
		}
		return nil
	}
	next := "unconfirmed"
	defer func() {
		if next != "" {
			if err := finish(next); err != nil {
				resultErr = errors.Join(resultErr, err)
			}
		}
	}()
	actErr := applenative.ErrNativeSetupBridgeRequired
	if conn != nil {
		if s.icloudMailBridge() != nil &&
			strings.TrimSpace(conn.secrets.ServiceDataURLs["nativeSetupConfirmedAt"]) != "" &&
			strings.TrimSpace(conn.secrets.ServiceDataURLs["nativeMCCGatewayURL"]) == "" {
			next = "missing"
			conn.close()
		} else {
			setupClient := applenative.NewICloudMailSetupClient(s.familyHTTPTransport(conn.transport), s.cfg.NativeTimeout, conn.secrets, conn.creds.AnisetteHeaders)
			s.attachFreshSetupHeaders(ctx, accountID, conn.transport, conn.creds.AnisetteHeaders, setupClient)
			var activated string
			activated, actErr = setupClient.ActivateEmail(ctx, normalized, strings.TrimSpace(input.PatternID))
			if setupClient.ActivationFailedBeforeWrite() && errors.Is(actErr, applenative.ErrNativeSessionExpired) && !isNativeRecoveryStopLossError(actErr) {
				setupClient.Close()
				if recErr := s.refreshNativeDelegateSession(ctx, conn); recErr == nil && sameNativeAccount(account, conn.account) {
					setupClient = applenative.NewICloudMailSetupClient(s.familyHTTPTransport(conn.transport), s.cfg.NativeTimeout, conn.secrets, conn.creds.AnisetteHeaders)
					s.attachFreshSetupHeaders(ctx, accountID, conn.transport, conn.creds.AnisetteHeaders, setupClient)
					activated, actErr = setupClient.ActivateEmail(ctx, normalized, strings.TrimSpace(input.PatternID))
				} else if recErr != nil {
					next = "missing"
					conn.close()
					return ICloudMailSetupState{}, &applenative.NativeSessionRecoveryError{Cause: recErr}
				} else {
					next = "missing"
					conn.close()
					return ICloudMailSetupState{}, store.ErrNativeAccountChanged
				}
			}
			if setupClient.ActivationFailedBeforeWrite() || errors.Is(actErr, ErrICloudMailInvalidFormat) || errors.Is(actErr, ErrICloudMailUnavailable) {
				next = "missing"
			}
			if actErr == nil || errors.Is(actErr, applenative.ErrICloudTermsStillPending) {
				readbackTS := s.now().UTC()
				claimConfirmedAt = readbackTS
				persistErr := s.persistCreateReadbackNativeSetup(
					ctx,
					accountID,
					conn,
					setupClient.ServiceDataURLs(),
					readbackTS,
					errors.Is(actErr, applenative.ErrICloudTermsStillPending),
					actErr == nil || setupClient.PostActivateMailConfirmed(),
				)
				if persistErr != nil {
					setupClient.Close()
					conn.close()
					return ICloudMailSetupState{}, persistErr
				}
			}
			if actErr == nil {
				claimedEmail = strings.ToLower(strings.TrimSpace(activated))
				transport = "native"
			}
			setupClient.Close()
			conn.close()
		}
	}
	if errors.Is(actErr, applenative.ErrICloudTermsStillPending) {
		return ICloudMailSetupState{}, ErrICloudTermsStillPending
	}
	unconfirmedOnly := errors.Is(actErr, applenative.ErrICloudMailUnconfirmed)
	if actErr != nil && !errors.Is(actErr, applenative.ErrNativeSetupBridgeRequired) && !unconfirmedOnly {
		return ICloudMailSetupState{}, actErr
	}

	if claimedEmail == "" {
		bridge := s.icloudMailBridge()
		if bridge == nil {
			if unconfirmedOnly {
				return ICloudMailSetupState{}, actErr
			}
			next = "missing"
			return ICloudMailSetupState{}, ErrICloudMailBridgeRequired
		}
		if errors.Is(actErr, applenative.ErrICloudMailUnconfirmed) {
			current, ok, err := bridge.BridgeInspectICloudMailSetup(ctx, accountID, true)
			if err != nil {
				if isFatalSetupAccountOrContextError(err) {
					if unconfirmedOnly {
						return ICloudMailSetupState{}, errors.Join(actErr, err)
					}
					return ICloudMailSetupState{}, err
				}
				if unconfirmedOnly {
					if isSetupRateLimitedError(err) {
						return ICloudMailSetupState{}, errors.Join(actErr, err)
					}
					return ICloudMailSetupState{}, actErr
				}
				return ICloudMailSetupState{}, err
			}
			if !ok {
				if unconfirmedOnly {
					return ICloudMailSetupState{}, actErr
				}
				return ICloudMailSetupState{}, ErrICloudMailBridgeRequired
			}
			if current.TermsUpdateNeeded {
				s.syncNativeSessionFromBridge(ctx, accountID, current)
				return ICloudMailSetupState{}, ErrICloudTermsStillPending
			}
			if current.HasICloudMail {
				if !strings.EqualFold(current.ICloudEmail, normalized) {
					return ICloudMailSetupState{}, ErrICloudMailAlreadyCreated
				}
				claimedEmail = normalized
				claimConfirmedAt = bridgeMailTime(current)
			} else if unconfirmedOnly {
				return ICloudMailSetupState{}, actErr
			}
		}
		if claimedEmail == "" {
			// The bridge may dispatch a write even if native setup stopped at Inspect.
			next = "unconfirmed"
			activated, _, bridgeConfirmedAt, bErr := bridge.BridgeActivateICloudEmail(ctx, accountID, normalized, strings.TrimSpace(input.PatternID))
			if bErr != nil {
				if errors.Is(bErr, ErrICloudMailInvalidFormat) || errors.Is(bErr, ErrICloudMailUnavailable) || errors.Is(bErr, applenative.ErrICloudMailFailedBeforeWrite) {
					next = "missing"
				}
				return ICloudMailSetupState{}, bErr
			}
			claimedEmail = strings.ToLower(strings.TrimSpace(activated))
			claimConfirmedAt = bridgeConfirmedAt
			if claimConfirmedAt.IsZero() {
				claimConfirmedAt = s.now().UTC()
			}
		}
		transport = "native_setup_bridge"
	}
	if claimedEmail != normalized {
		return ICloudMailSetupState{}, ErrICloudMailUnavailable
	}

	// Update native session cache (without changing Account.Email so AAD remains intact)
	// and verify authoritative cached state before performing post-create side effects.
	if err := s.updateNativeSessionMailAttributesForAccount(ctx, account, claimedEmail, true, claimConfirmedAt); err != nil {
		return ICloudMailSetupState{}, err
	}
	if _, authErr := s.verifyAuthoritativeCreatedMailState(ctx, account, claimedEmail); authErr != nil {
		return ICloudMailSetupState{}, authErr
	}
	if err := finish("ready"); err != nil {
		return ICloudMailSetupState{}, err
	}
	next = ""

	s.refreshNativeMailConfigForAccountBestEffort(ctx, account)
	if accountSetter, ok := s.repo.(interface {
		SetAccountMailTransportForAccount(context.Context, domain.Account, string, bool) error
	}); ok {
		if transportErr := s.withAccountLock(ctx, accountID, func() error {
			return accountSetter.SetAccountMailTransportForAccount(ctx, account, domain.ReceiveModeNative, true)
		}); isFatalSetupAccountOrContextError(transportErr) {
			return ICloudMailSetupState{}, transportErr
		}
	} else if setter, ok := s.repo.(interface {
		SetAccountMailTransport(context.Context, int64, string) error
	}); ok {
		if transportErr := s.withAccountLock(ctx, accountID, func() error {
			current, err := s.repo.GetAccount(ctx, accountID)
			if err != nil {
				return err
			}
			if !sameNativeAccount(account, current) {
				return store.ErrNativeAccountChanged
			}
			if !needsNativeMailTransport(current) {
				return nil
			}
			return setter.SetAccountMailTransport(ctx, accountID, domain.ReceiveModeNative)
		}); isFatalSetupAccountOrContextError(transportErr) {
			return ICloudMailSetupState{}, transportErr
		}
	}

	// Optionally switch HME forwarding outside the account lock to prevent re-entrant deadlock.
	var (
		syncPending bool
		syncWarning string
	)
	if input.SetAsHMEForwardTo {
		var switchErr error
		syncPending, syncWarning, switchErr = s.tryAutoSwitchHMEForwardingOnCreate(ctx, account, claimedEmail, operationID)
		if switchErr != nil {
			return ICloudMailSetupState{}, switchErr
		}
	}
	hme, _ := s.populateHMEForwardingState(ctx, account, claimedEmail, true)

	state, authErr := s.verifyAuthoritativeCreatedMailState(ctx, account, claimedEmail)
	if authErr != nil {
		return ICloudMailSetupState{}, authErr
	}
	state.applyHMEForwarding(hme)
	state.Transport = transport
	state.CreatedEmail = state.ICloudEmail
	state.HMEForwardSyncPending = syncPending
	state.HMEForwardSyncWarning = syncWarning
	state.Status = deriveICloudMailSetupStatus(state)
	return state, nil
}

func (s *Service) ensureAccountHMEEntitlement(ctx context.Context, account domain.Account, current string, candidates []string) bool {
	if current != "" || len(candidates) > 0 || s.hasActiveICloudPlusCapability(ctx, account) {
		return true
	}
	_, _ = s.RefreshFamilyStatus(ctx, account.ID)
	return s.hasActiveICloudPlusCapability(ctx, account)
}

func (s *Service) forwardWithIntent(ctx context.Context, account domain.Account, target, id string) error {
	check := func(ctx context.Context) error {
		_, current, err := s.mailProgress(ctx, account)
		if err != nil {
			return err
		}
		if current.ForwardID != id || current.TargetEmail != target || current.ForwardStatus == "confirmed" {
			return store.ErrNativeAccountChanged
		}
		return nil
	}
	if err := check(ctx); err != nil {
		return err
	}
	err := s.forwarding.UpdateAccountForwardTo(hmesync.WithMailForwardGuard(ctx, check), account.ID, target)
	if errors.Is(err, hmesync.ErrHMEFirstAliasRequired) {
		if saveErr := s.finishForwardIntent(ctx, account, id, "pending_first_alias"); saveErr != nil {
			return saveErr
		}
	}
	return err
}

func (s *Service) finishForwardIntent(ctx context.Context, account domain.Account, id, status string) error {
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	repo, current, err := s.mailProgress(saveCtx, account)
	if err != nil {
		return err
	}
	if current.ForwardID != id {
		return store.ErrNativeAccountChanged
	}
	if current.ForwardStatus == status {
		return nil
	}
	changed, err := repo.FinishMailForwardIntent(saveCtx, account, id, status)
	if err == nil && !changed {
		return store.ErrNativeAccountChanged
	}
	return err
}

func (s *Service) tryAutoSwitchHMEForwardingOnCreate(ctx context.Context, account domain.Account, claimedEmail, forwardID string) (pending bool, warning string, fatalErr error) {
	latest, chkErr := s.checkICloudMailAccount(ctx, account.ID)
	if chkErr != nil {
		if isFatalSetupAccountOrContextError(chkErr) {
			return true, "", chkErr
		}
		return true, "", nil
	}
	if !sameNativeAccount(account, latest) {
		return true, "", store.ErrNativeAccountChanged
	}
	if s.forwarding == nil {
		return true, "邮箱已成功创建，但隐藏邮箱转发服务当前未就绪，请稍后刷新并点击「应用切换」重试", nil
	}
	s.clearNativeHMEUnavailableFlag(ctx, account.ID)
	appleSwitched := false
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				break
			case <-time.After(time.Duration(attempt) * 350 * time.Millisecond):
			}
		}
		cur, curErr := s.checkICloudMailAccount(ctx, account.ID)
		if curErr != nil {
			if isFatalSetupAccountOrContextError(curErr) {
				return true, "", curErr
			}
			return true, "", nil
		}
		if !sameNativeAccount(account, cur) {
			return true, "", store.ErrNativeAccountChanged
		}
		current, targets, loadErr := s.forwarding.LoadForwardingTargets(ctx, account.ID)
		if isFatalSetupAccountIdentityError(loadErr) {
			return true, "", loadErr
		}
		if loadErr == nil && !s.ensureAccountHMEEntitlement(ctx, account, current, targets) {
			return true, "邮箱已成功创建，但当前账号尚未检测到生效的 iCloud+ 或家庭共享存储权益，暂未切换隐藏邮箱转发目标", nil
		}
		if loadErr == nil && includesForwardTarget(targets, claimedEmail) {
			upErr := s.forwardWithIntent(ctx, account, claimedEmail, forwardID)
			if errors.Is(upErr, hmesync.ErrHMEFirstAliasRequired) {
				return true, firstAliasWarning, nil
			}
			if isFatalSetupAccountIdentityError(upErr) {
				return true, "", upErr
			}
			if upErr == nil {
				appleSwitched = true
				break
			}
		}
	}
	if !appleSwitched {
		return true, "邮箱已成功创建，但 Apple 隐藏邮箱转发目标暂未完成自动切换，请点击「应用切换」重试", nil
	}
	for attempt := range 3 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 50 * time.Millisecond)
		}
		syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		syncErr := s.syncDirectForwardRouteState(syncCtx, account, claimedEmail)
		cancel()
		if syncErr == nil {
			return false, "", s.finishForwardIntent(ctx, account, forwardID, "confirmed")
		}
		if isFatalSetupAccountIdentityError(syncErr) {
			return true, "", syncErr
		}
	}
	return true, "邮箱已创建且 Apple 转发已切换，但本地转发路由状态同步未完成，请点击「应用切换」重试同步", nil
}

// GetAccountHMEForwarding returns the current Hide My Email forwarding address
// and candidate targets (original registration email vs newly created @icloud.com
// mailbox) via Apple's native premiummailsettings protocol first.
func (s *Service) GetAccountHMEForwarding(ctx context.Context, accountID int64, refresh bool) (AccountHMEForwardingState, error) {
	account, err := s.checkICloudMailAccount(ctx, accountID)
	if err != nil {
		return AccountHMEForwardingState{}, err
	}
	out, err := s.populateHMEForwardingState(ctx, account, "", refresh)
	if err != nil && (refresh || isFatalSetupAccountIdentityError(err)) {
		return out, err
	}
	_, progress, err := s.mailProgress(ctx, account)
	if err != nil {
		return AccountHMEForwardingState{}, err
	}
	out.HMEForwardStatus, out.HMEForwardTarget = progress.ForwardStatus, progress.TargetEmail
	return out, nil
}

// UpdateAccountHMEForwarding switches the account's Hide My Email forwarding
// target between the account's own original email and its verified @icloud.com
// mailbox using Apple's native HME updateForwardTo protocol first (with readback
// confirmation), enforcing active iCloud+/Family Shared Storage entitlement and
// reconciling any previously active local forward_routes row.
func (s *Service) UpdateAccountHMEForwarding(ctx context.Context, accountID int64, targetEmail string) (AccountHMEForwardingState, error) {
	return s.updateAccountHMEForwarding(ctx, accountID, targetEmail, "")
}

// ReconcileFirstAliasForwarding runs after the alias operation releases its lock.
func (s *Service) ReconcileFirstAliasForwarding(ctx context.Context, account domain.Account) error {
	_, p, err := s.mailProgress(ctx, account)
	if err != nil || p.ForwardStatus != "pending_first_alias" || p.ForwardID == "" {
		return err
	}
	_, err = s.updateAccountHMEForwarding(ctx, account.ID, p.TargetEmail, p.ForwardID)
	return err
}

func (s *Service) updateAccountHMEForwarding(ctx context.Context, accountID int64, targetEmail, forwardID string) (AccountHMEForwardingState, error) {
	account, err := s.checkICloudMailAccount(ctx, accountID)
	if err != nil {
		return AccountHMEForwardingState{}, err
	}
	normalizedTarget, err := normalizeForwardEmail(targetEmail)
	if err != nil {
		return AccountHMEForwardingState{}, err
	}
	if s.forwarding == nil {
		return AccountHMEForwardingState{}, ErrHMEForwardingUnavailable
	}
	// Load once outside the account lock; a live directory can precede the Plus snapshot.
	s.clearNativeHMEUnavailableFlag(ctx, account.ID)
	current, candidates, err := s.forwarding.LoadForwardingTargets(ctx, accountID)
	if err != nil {
		return AccountHMEForwardingState{}, err
	}
	if !s.ensureAccountHMEEntitlement(ctx, account, current, candidates) {
		return AccountHMEForwardingState{}, ErrHMEForwardingUnavailable
	}
	if !includesForwardTarget(candidates, normalizedTarget) {
		return AccountHMEForwardingState{}, ErrForwardTarget
	}
	icloudEmail, probeErr := s.resolveAccountICloudEmailForHME(ctx, account, candidates)
	if probeErr != nil && (isFatalSetupAccountIdentityError(probeErr) || !allowedSelfForwardTargets(account, "")[normalizedTarget]) {
		return AccountHMEForwardingState{}, probeErr
	}
	if !allowedSelfForwardTargets(account, icloudEmail)[normalizedTarget] {
		return AccountHMEForwardingState{}, ErrForwardTarget
	}
	if forwardID == "" {
		repo, _, err := s.mailProgress(ctx, account)
		if err != nil {
			return AccountHMEForwardingState{}, err
		}
		forwardID = rand.Text()
		if err := repo.SetMailForwardIntent(ctx, account, normalizedTarget, forwardID); err != nil {
			return AccountHMEForwardingState{}, err
		}
	}
	if err := s.forwardWithIntent(ctx, account, normalizedTarget, forwardID); err != nil {
		return AccountHMEForwardingState{}, err
	}
	if err := s.syncDirectForwardRouteState(ctx, account, normalizedTarget); err != nil {
		return AccountHMEForwardingState{}, err
	}
	if err := s.finishForwardIntent(ctx, account, forwardID, "confirmed"); err != nil {
		return AccountHMEForwardingState{}, err
	}
	return AccountHMEForwardingState{
		AccountID: account.ID, AccountEmail: account.Email, AppleLoginID: accountAppleLoginID(account),
		ICloudEmail: icloudEmail, FamilySharedStorageActive: s.isFamilySharedStorageActive(ctx, account),
		HMEForwardStatus: "confirmed", HMEForwardTarget: normalizedTarget, HMEAvailable: true, Complete: true,
		SelectedForwardTo: normalizedTarget, Targets: buildHMEForwardingTargets(account, icloudEmail, normalizedTarget, candidates),
	}, nil
}
