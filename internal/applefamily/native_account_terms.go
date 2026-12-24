package applefamily

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type nativeAccountTermsActivationInput struct {
	AccountID            int64
	AppleID              string
	ADSID                string
	PET                  string
	FamilyToken          string
	DeviceID             string
	APSToken             string
	Region               string
	Locale               string
	Transport            http.RoundTripper
	Headers              map[string]string
	RefreshHeaders       func(context.Context) (map[string]string, error)
	Session              *domain.NativeSessionSecrets
	AllowGenericFallback bool
}

type nativeAccountTermsActivationResult struct {
	Tokens         applenative.DelegateTokens
	HasTokens      bool
	TermsAccepted  bool
	UsedDualTerms  bool
	UsedDelegateV2 bool
}

var fallbackNACIntelSpecs = [...]struct {
	model string
	board string
}{
	{model: "MacBookPro15,1", board: "Mac-937A206F2EE63C01"},
	{model: "MacBookPro15,2", board: "Mac-827FB448E656EC26"},
	{model: "MacBookPro15,4", board: "Mac-53FDB3D8DB8CA971"},
	{model: "MacBookPro16,1", board: "Mac-E1008331FDC96864"},
	{model: "MacBookPro16,2", board: "Mac-5F9802EFE386AA28"},
	{model: "MacBookPro16,3", board: "Mac-E7203C0F68AA0004"},
	{model: "MacBookAir8,1", board: "Mac-827FAC58A8FDFA22"},
	{model: "MacBookAir8,2", board: "Mac-226CB3C6A851A671"},
	{model: "MacBookAir9,1", board: "Mac-0CFF9C7C2B63DF8D"},
	{model: "Macmini8,1", board: "Mac-7BA5B2DFE22DDD8C"},
	{model: "iMac19,1", board: "Mac-AA95B1DDAB278B95"},
	{model: "iMac20,1", board: "Mac-CFF7D910A743CAAF"},
}

func buildAccountNACHardware(identity domain.NativeDeviceSecrets) *applenative.SidecarNACHardware {
	var deviceID string
	if rawID, err := base64.StdEncoding.DecodeString(strings.TrimSpace(identity.IdentifierB64)); err == nil && len(rawID) == 16 {
		deviceID = fmt.Sprintf("%x-%x-%x-%x-%x", rawID[0:4], rawID[4:6], rawID[6:8], rawID[8:10], rawID[10:16])
		clear(rawID)
	}
	serial := strings.ToUpper(strings.TrimSpace(identity.SerialNumber))
	if deviceID == "" && (len(serial) < 10 || len(serial) > 14) {
		return nil
	}
	profile := applenative.ResolveDeviceHardwareProfile(identity)
	var model, board, osBuild string
	if applenative.IsIntelMacModel(profile.ModelIdentifier) {
		model = strings.TrimSpace(profile.ModelIdentifier)
		board = strings.TrimSpace(profile.BoardID)
		if board == "" {
			board = "Mac-937A206F2EE63C01"
		}
		osBuild = strings.TrimSpace(profile.OSBuild)
		if osBuild == "" {
			osBuild = "22F8"
		}
		if len(serial) < 10 || len(serial) > 14 {
			seed := sha256.Sum256([]byte("nac-intel-serial:" + deviceID))
			serial = applenative.DeriveValidIntelMacSerial(model, seed)
		}
	} else {
		seed := sha256.Sum256([]byte("nac-intel-fallback:" + deviceID + ":" + serial))
		picked := fallbackNACIntelSpecs[int(seed[0])%len(fallbackNACIntelSpecs)]
		model = picked.model
		board = picked.board
		osBuild = "22F8"
		serial = applenative.DeriveValidIntelMacSerial(model, seed)
	}
	return &applenative.SidecarNACHardware{
		SerialNumber:    serial,
		DeviceID:        deviceID,
		IdentityVersion: identity.IdentityVersion,
		ProductName:     model,
		BoardID:         board,
		OSBuild:         osBuild,
		MLB:             applenative.DeriveOpenCoreMLB(model, serial),
	}
}

func (s *Service) optionalAccountNACAttestation(ctx context.Context, accountID int64) *applenative.SidecarNACAttestation {
	att, _ := s.optionalAccountNACAttestationWithDiag(ctx, accountID)
	return att
}

func (s *Service) optionalAccountNACAttestationWithDiag(ctx context.Context, accountID int64) (*applenative.SidecarNACAttestation, string) {
	if s == nil || s.repo == nil || accountID <= 0 {
		return nil, "nac_account_unavailable"
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return nil, "nac_account_unavailable"
	}
	requireProxy := account.Proxy != nil && account.Proxy.Enabled
	var client *applenative.DeviceSidecarClient
	var nacHW *applenative.SidecarNACHardware
	if s.cipher != nil {
		if rec, dErr := s.repo.GetNativeDevice(ctx, accountID); dErr == nil && rec.DeviceCiphertext != "" {
			if identity, decErr := s.cipher.DecryptNativeDevice(accountID, rec.DeviceCiphertext, accountAppleLoginID(account)); decErr == nil {
				nacHW = buildAccountNACHardware(identity)
				if nacHW != nil {
					if macBytes, macErr := s.persistentDeviceMAC(ctx, accountID, identity); macErr == nil && len(macBytes) == 6 {
						macHex := hex.EncodeToString(macBytes)
						nacHW.MACAddressHex = macHex
						if identity.IdentityVersion >= 3 {
							nacHW.ROMHex = hex.EncodeToString(applenative.DeriveDeterministicROM(nacHW.DeviceID, nacHW.SerialNumber, macBytes))
						} else {
							nacHW.ROMHex = macHex
						}
					}
				}
				if c, cErr := s.accountSidecar(ctx, account, identity); cErr == nil {
					client = c
				} else {
					slog.WarnContext(ctx, "apple_native_optional_nac_sidecar_unavailable", "account_id", accountID, "error", cErr.Error())
				}
			}
		}
	}
	if client == nil {
		hwProfile := applenative.ResolveDeviceHardwareProfile(domain.NativeDeviceSecrets{})
		if requireProxy {
			proxy, pErr := s.accountProxy(account)
			if pErr != nil || strings.TrimSpace(proxy.Endpoint) == "" {
				errMsg := ""
				if pErr != nil {
					errMsg = pErr.Error()
				}
				slog.WarnContext(ctx, "apple_native_optional_nac_proxy_unavailable",
					"account_id", accountID,
					"has_upstream", proxy.Upstream != "",
					"proxy_err", errMsg)
				return nil, "nac_sidecar_proxy_required"
			}
			c, cErr := s.selectedSidecar(ctx, account)
			if cErr != nil || c == nil {
				return nil, "nac_sidecar_unconfigured"
			}
			client = c.WithDeviceOptions(applenative.SidecarDeviceOptions{
				ProxyURL:         proxy.Endpoint,
				UpstreamProxyURL: proxy.Upstream,
				UserAgent:        hwProfile.AKDUserAgent,
				OSVersion:        hwProfile.OSVersion,
				RequireProxy:     true,
			})
		} else {
			c, cErr := s.selectedSidecar(ctx, account)
			if cErr != nil || c == nil {
				return nil, "nac_sidecar_unconfigured"
			}
			if proxy, pErr := s.accountProxy(account); pErr == nil && strings.TrimSpace(proxy.Endpoint) != "" {
				c = c.WithDeviceOptions(applenative.SidecarDeviceOptions{
					ProxyURL:         proxy.Endpoint,
					UpstreamProxyURL: proxy.Upstream,
					UserAgent:        hwProfile.AKDUserAgent,
					OSVersion:        hwProfile.OSVersion,
					RequireProxy:     true,
				})
			} else {
				c = c.WithDeviceOptions(applenative.SidecarDeviceOptions{
					UserAgent: hwProfile.AKDUserAgent,
					OSVersion: hwProfile.OSVersion,
				})
			}
			client = c
		}
	}
	att, reason, err := client.GenerateNACAttestationWithDiag(ctx, "account-"+strconv.FormatInt(accountID, 10), nacHW)
	if err != nil {
		slog.WarnContext(ctx, "apple_native_optional_nac_failed", "account_id", accountID, "nac_reason", reason)
		return nil, reason
	}
	return att, reason
}

func (s *Service) expectedAccountPlatformUUID(ctx context.Context, accountID int64) string {
	if s == nil || s.repo == nil || s.cipher == nil || accountID <= 0 {
		return ""
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return ""
	}
	rec, err := s.repo.GetNativeDevice(ctx, accountID)
	if err != nil || rec.DeviceCiphertext == "" {
		return ""
	}
	identity, err := s.cipher.DecryptNativeDevice(accountID, rec.DeviceCiphertext, accountAppleLoginID(account))
	if err != nil {
		return ""
	}
	rawID, err := base64.StdEncoding.DecodeString(strings.TrimSpace(identity.IdentifierB64))
	if err != nil || len(rawID) != 16 {
		return ""
	}
	rawUUID := fmt.Sprintf("%x-%x-%x-%x-%x", rawID[0:4], rawID[4:6], rawID[6:8], rawID[8:10], rawID[10:16])
	clear(rawID)
	platformUUID, _ := applenative.DeriveDeviceHardwareUUIDs(rawUUID, identity.IdentityVersion)
	return platformUUID
}

func (s *Service) optionalAccountAPSTokenHex(ctx context.Context, accountID int64) string {
	if s == nil || s.repo == nil || s.cipher == nil || accountID <= 0 {
		return ""
	}
	row, err := s.repo.GetAppleAPSDevice(ctx, accountID)
	if err != nil || !row.Enabled || row.Ciphertext == "" {
		return ""
	}
	creds, err := s.cipher.DecryptAppleAPS(accountID, row.Ciphertext)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(creds.PushTokenHex)
}

func stopDelegateActivation(err error) bool {
	return isSetupRateLimitedError(err) ||
		errors.Is(err, applenative.ErrNativeTermsMismatch) ||
		applenative.IsNACRefreshFailedDelegateError(err) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

var errNACPlatformUUIDMismatch = fmt.Errorf("%w: NAC_PLATFORM_UUID_MISMATCH", applenative.ErrNativeTermsMismatch)

func maskUUIDForLog(u string) string {
	u = strings.TrimSpace(u)
	if u == "" {
		return ""
	}
	if len(u) <= 8 {
		return "****"
	}
	return u[:4] + "****" + u[len(u)-4:]
}

func (s *Service) loginNativeDelegates(ctx context.Context, account domain.Account, state *applenative.GSALogin, transport http.RoundTripper, headers map[string]string, client *applenative.GSAClient) (applenative.DelegateTokens, error) {
	appleID := accountAppleLoginID(account)
	pet := strings.TrimSpace(state.PasswordEquivalentToken())
	adsid := strings.TrimSpace(state.ADSID)
	delegate, err := applenative.LoginDelegates(ctx, transport, s.cfg.NativeTimeout, headers, appleID, adsid, pet)
	if !errors.Is(err, applenative.ErrDelegateRejected) || pet == "" || adsid == "" || stopDelegateActivation(err) {
		return delegate, err
	}
	if ctx.Err() != nil {
		return delegate, ctx.Err()
	}
	activation, actErr := s.acceptNativeTermsAndActivateDelegates(ctx, nativeAccountTermsActivationInput{
		AccountID:      account.ID,
		AppleID:        appleID,
		ADSID:          adsid,
		PET:            pet,
		FamilyToken:    state.Tokens[applenative.TokenFamily],
		DeviceID:       strings.TrimSpace(lookupHeader(headers, "X-Mme-Device-Id")),
		Region:         s.resolveAccountNativeRegion(ctx, account.ID),
		Transport:      transport,
		Headers:        headers,
		RefreshHeaders: client.Headers,
	})
	if activation.HasTokens {
		return activation.Tokens, nil
	}
	if stopDelegateActivation(actErr) || isHardwareQualificationUnsupportedError(actErr) || applenative.IsInvalidMacIdentityDelegateError(actErr) || applenative.IsNACRefreshFailedDelegateError(actErr) {
		if isHardwareQualificationUnsupportedError(actErr) {
			slog.WarnContext(ctx, "apple_native_dual_terms_activation_fallback",
				"account_id", account.ID, "stage", "delegate_rejected",
				"terms_accepted", activation.TermsAccepted, "error_category", post2FAFailureSummary(actErr))
		}
		return delegate, actErr
	}
	if actErr != nil {
		slog.WarnContext(ctx, "apple_native_dual_terms_activation_fallback",
			"account_id", account.ID, "stage", "delegate_rejected",
			"terms_accepted", activation.TermsAccepted, "error_category", post2FAFailureSummary(actErr))
	}
	return delegate, applenative.PreferDelegateError(err, actErr)
}

func isExternalHardwareSource(source string) bool {
	return source == "oabs_export" || source == "shared_pool"
}

func alignHeadersPlatformUUID(headers map[string]string, platformUUID, expectedPlatformUUID, hardwareSource string, accountIDs ...int64) (string, error) {
	var accountID int64
	if len(accountIDs) > 0 {
		accountID = accountIDs[0]
	}
	existing := strings.TrimSpace(lookupHeader(headers, "X-Mme-Device-Id"))
	clean := strings.TrimSpace(platformUUID)
	if clean == "" {
		return existing, nil
	}
	expected := strings.TrimSpace(expectedPlatformUUID)
	if !isExternalHardwareSource(hardwareSource) && ((expected != "" && !strings.EqualFold(clean, expected)) ||
		(expected == "" && existing != "" && !strings.EqualFold(clean, existing))) {
		slog.Warn("apple_native_nac_platform_uuid_mismatch",
			"account_id", accountID,
			"conflict_type", "foreign_platform_uuid",
			"hardware_source", hardwareSource,
			"nac_uuid", maskUUIDForLog(clean),
			"expected_uuid", maskUUIDForLog(expected),
			"existing_uuid", maskUUIDForLog(existing))
		return "", errNACPlatformUUIDMismatch
	}
	if isExternalHardwareSource(hardwareSource) && !strings.EqualFold(clean, existing) {
		slog.Info("apple_native_nac_external_platform_uuid_selected",
			"account_id", accountID,
			"hardware_source", hardwareSource, "nac_uuid", maskUUIDForLog(clean),
			"existing_uuid", maskUUIDForLog(existing))
	}
	if headers != nil {
		var hasLegacyLU bool
		for key := range headers {
			if strings.EqualFold(key, "X-Apple-MD-LU") {
				hasLegacyLU = true
				delete(headers, key)
			} else if strings.EqualFold(key, "X-Mme-Device-Id") || strings.EqualFold(key, "X-Apple-I-MD-LU") {
				delete(headers, key)
			}
		}
		headers["X-Mme-Device-Id"] = clean
		sum := sha256.Sum256([]byte(strings.ToUpper(clean)))
		lu := hex.EncodeToString(sum[:])
		headers["X-Apple-I-MD-LU"] = lu
		if hasLegacyLU {
			headers["X-Apple-MD-LU"] = lu
		}
	}
	return clean, nil
}

func (s *Service) acceptNativeTermsAndActivateDelegates(ctx context.Context, input nativeAccountTermsActivationInput) (nativeAccountTermsActivationResult, error) {
	var out nativeAccountTermsActivationResult
	appleID := strings.TrimSpace(input.AppleID)
	adsid := strings.TrimSpace(input.ADSID)
	pet := strings.TrimSpace(input.PET)
	if appleID == "" || adsid == "" || pet == "" {
		return out, applenative.ErrNativeTermsPrepareFailed
	}

	headers := maps.Clone(input.Headers)
	if headers == nil {
		headers = make(map[string]string, 16)
	}
	apsToken := strings.TrimSpace(input.APSToken)
	if apsToken == "" {
		apsToken = s.optionalAccountAPSTokenHex(ctx, input.AccountID)
	}

	expectedPlatformUUID := s.expectedAccountPlatformUUID(ctx, input.AccountID)
	accountNAC, nacReason := s.optionalAccountNACAttestationWithDiag(ctx, input.AccountID)
	alignedDeviceID := strings.TrimSpace(input.DeviceID)
	var nacPlatformUUID string
	nacAligned := false
	applyNACHeaders := func(target map[string]string, att *applenative.SidecarNACAttestation) error {
		if att == nil || len(att.Validation) == 0 || strings.TrimSpace(att.PlatformUUID) == "" {
			return nil
		}
		clean := strings.TrimSpace(att.PlatformUUID)
		if nacPlatformUUID != "" && !strings.EqualFold(nacPlatformUUID, clean) {
			slog.WarnContext(ctx, "apple_native_nac_platform_uuid_mismatch", "account_id", input.AccountID,
				"conflict_type", "proof_identity_changed", "hardware_source", att.HardwareSource,
				"nac_uuid", maskUUIDForLog(clean), "expected_uuid", maskUUIDForLog(nacPlatformUUID))
			return errNACPlatformUUIDMismatch
		}
		aligned, err := alignHeadersPlatformUUID(target, clean, expectedPlatformUUID, att.HardwareSource, input.AccountID)
		if err != nil {
			return err
		}
		nacPlatformUUID = aligned
		alignedDeviceID = aligned
		nacAligned = true
		return nil
	}
	if accountNAC != nil && len(accountNAC.Validation) > 0 && strings.TrimSpace(accountNAC.PlatformUUID) != "" {
		if err := applyNACHeaders(headers, accountNAC); err != nil {
			return out, err
		}
	} else if alignedDeviceID == "" {
		alignedDeviceID = strings.TrimSpace(lookupHeader(headers, "X-Mme-Device-Id"))
	}

	termsInput := applenative.NativeAccountTermsInput{
		Transport:   input.Transport,
		Timeout:     s.cfg.NativeTimeout,
		Headers:     headers,
		AppleID:     appleID,
		ADSID:       adsid,
		PET:         pet,
		FamilyToken: strings.TrimSpace(input.FamilyToken),
		DeviceID:    alignedDeviceID,
		APSToken:    apsToken,
		Region:      strings.TrimSpace(input.Region),
	}

	var termsErr error
	var preferredOrigin string
	var acceptedTermsHdr string
	var planJar http.CookieJar
	var termsNACConsumed bool
	plan, prepErr := applenative.PrepareNativeAccountTerms(ctx, termsInput)
	if plan != nil {
		if strings.TrimSpace(plan.Origin) != "" {
			preferredOrigin = plan.Origin
		}
		if plan.CookieJar != nil {
			planJar = plan.CookieJar
		}
	}
	if prepErr == nil {
		if plan != nil && strings.TrimSpace(plan.NASQualify) == "" {
			att := accountNAC
			if att == nil {
				att, nacReason = s.optionalAccountNACAttestationWithDiag(ctx, input.AccountID)
			}
			if att != nil {
				if err := applyNACHeaders(headers, att); err != nil {
					return out, err
				}
				accountNAC = att
				termsNACConsumed = true
				termsInput.DeviceID = alignedDeviceID
				termsInput.NACValidation = att.Validation
				termsInput.NACProductName = att.ProductName
				termsInput.NACOSBuild = att.OSBuild
				termsInput.NACSerialNumber = att.SerialNumber
			}
		}
		acceptRes, acceptErr := applenative.AcceptNativeAccountTerms(ctx, plan, termsInput)
		if acceptErr == nil {
			out.TermsAccepted = true
			out.UsedDualTerms = true
			acceptedTermsHdr = strings.TrimSpace(acceptRes.AcceptedTerms)
		} else {
			termsErr = acceptErr
		}
	} else {
		termsErr = prepErr
	}

	if !out.TermsAccepted {
		if stopDelegateActivation(termsErr) {
			return out, termsErr
		}
		if input.AllowGenericFallback && input.Session != nil && strings.TrimSpace(input.Session.DSID) != "" && strings.TrimSpace(input.Session.MMEAuthToken) != "" {
			setupClient := applenative.NewICloudMailSetupClient(input.Transport, s.cfg.NativeTimeout, *input.Session, headers)
			fallbackErr := setupClient.AcceptTerms(ctx, input.Locale)
			setupClient.Close()
			if fallbackErr == nil {
				out.TermsAccepted = true
			} else {
				termsErr = fallbackErr
			}
		}
	}

	if stopDelegateActivation(termsErr) {
		return out, termsErr
	}
	if ctx.Err() != nil {
		return out, ctx.Err()
	}

	activeHeaders := maps.Clone(headers)
	if input.RefreshHeaders != nil {
		if fresh, hErr := input.RefreshHeaders(ctx); stopDelegateActivation(hErr) {
			return out, hErr
		} else if hErr == nil && len(fresh) > 0 {
			activeHeaders = maps.Clone(fresh)
			if err := applyNACHeaders(activeHeaders, accountNAC); err != nil {
				return out, err
			}
		}
	}

	markTermsClean := func(tok *applenative.DelegateTokens) {
		if tok == nil || !out.TermsAccepted {
			return
		}
		if strings.EqualFold(strings.TrimSpace(tok.ServiceDataURLs["nativeTermsUpdateNeeded"]), "true") {
			return
		}
		if tok.ServiceDataURLs == nil {
			tok.ServiceDataURLs = make(map[string]string)
		}
		tok.ServiceDataURLs["nativeTermsUpdateNeeded"] = "false"
		delete(tok.ServiceDataURLs, "nativeTermsNeeded")
	}

	// Fast path for already-activated accounts that only needed terms acceptance:
	// try lightweight iosbuddy LoginDelegates first without spending a second NAC signing pass.
	if out.TermsAccepted {
		if v1Tokens, v1Err := applenative.LoginDelegates(ctx, input.Transport, s.cfg.NativeTimeout, activeHeaders, appleID, adsid, pet); v1Err == nil && v1Tokens.DSID != "" && v1Tokens.MMEAuthToken != "" {
			markTermsClean(&v1Tokens)
			out.Tokens = v1Tokens
			out.HasTokens = true
			return out, nil
		} else if stopDelegateActivation(v1Err) {
			return out, v1Err
		}
	}

	v2NAC := accountNAC
	if v2NAC == nil || termsNACConsumed {
		v2NAC, nacReason = s.optionalAccountNACAttestationWithDiag(ctx, input.AccountID)
	}
	if (termsNACConsumed || nacAligned) && (v2NAC == nil || len(v2NAC.Validation) == 0) {
		slog.WarnContext(ctx, "apple_native_delegate_v2_nac_refresh_failed",
			"account_id", input.AccountID,
			"nac_reason", nacReason)
		refreshErr := applenative.AttachDelegateNACDiagnostics(
			&applenative.DelegateError{Code: applenative.DelegateCodeNACRefreshFailed, Detail: "nac_refresh_failed"},
			false, nacReason, "",
		)
		return out, refreshErr
	}
	var v2NACValidation []byte
	var v2NACModel, v2NACOSBuild, v2NACSerial, v2NACPlatformUUID string
	if v2NAC != nil {
		accountNAC = v2NAC
		v2NACValidation = v2NAC.Validation
		v2NACModel = v2NAC.ProductName
		v2NACOSBuild = v2NAC.OSBuild
		v2NACSerial = v2NAC.SerialNumber
		v2NACPlatformUUID = strings.TrimSpace(v2NAC.PlatformUUID)
		if err := applyNACHeaders(activeHeaders, v2NAC); err != nil {
			return out, err
		}
	}
	refreshNACAttestation := func(callCtx context.Context) (*applenative.SidecarNACAttestation, error) {
		if callCtx.Err() != nil {
			return nil, callCtx.Err()
		}
		att, _ := s.optionalAccountNACAttestationWithDiag(callCtx, input.AccountID)
		if att == nil || len(att.Validation) == 0 {
			return nil, applenative.ErrSidecarFailed
		}
		if err := applyNACHeaders(maps.Clone(activeHeaders), att); err != nil {
			return nil, err
		}
		accountNAC = att
		return att, nil
	}
	refreshNAC := func(callCtx context.Context) ([]byte, error) {
		att, err := refreshNACAttestation(callCtx)
		if err != nil {
			return nil, err
		}
		return att.Validation, nil
	}
	delegateInput := applenative.DelegateV2Input{
		Transport:             input.Transport,
		Timeout:               s.cfg.NativeTimeout,
		Headers:               activeHeaders,
		Email:                 appleID,
		AltDSID:               adsid,
		PET:                   pet,
		DeviceID:              alignedDeviceID,
		PreferredOrigin:       preferredOrigin,
		Region:                strings.TrimSpace(input.Region),
		TermsAccepted:         out.TermsAccepted,
		AcceptedTermsHeader:   acceptedTermsHdr,
		NACValidation:         v2NACValidation,
		NACProductName:        v2NACModel,
		NACOSBuild:            v2NACOSBuild,
		NACSerialNumber:       v2NACSerial,
		NACPlatformUUID:       v2NACPlatformUUID,
		NACReason:             nacReason,
		RefreshNAC:            refreshNAC,
		RefreshNACAttestation: refreshNACAttestation,
		CookieJar:             planJar,
	}
	if v2NAC != nil {
		delegateInput.NACSource = v2NAC.HardwareSource
	}

	completeV2Tokens := func(tok applenative.DelegateTokens) (nativeAccountTermsActivationResult, error) {
		expectCN := strings.EqualFold(strings.TrimSpace(input.Region), "cn")
		if expectCN && !delegateTokensInChina(tok) {
			if input.RefreshHeaders != nil {
				if fresh, hErr := input.RefreshHeaders(ctx); hErr == nil && len(fresh) > 0 {
					activeHeaders = maps.Clone(fresh)
					if err := applyNACHeaders(activeHeaders, accountNAC); err != nil {
						return out, err
					}
				}
			}
			if v1Tokens, v1Err := applenative.LoginDelegates(ctx, input.Transport, s.cfg.NativeTimeout, activeHeaders, appleID, adsid, pet); v1Err == nil && v1Tokens.DSID != "" && v1Tokens.MMEAuthToken != "" {
				markTermsClean(&v1Tokens)
				out.Tokens = v1Tokens
				out.HasTokens = true
				out.UsedDelegateV2 = true
				return out, nil
			}
		}
		markTermsClean(&tok)
		out.Tokens = tok
		out.HasTokens = true
		out.UsedDelegateV2 = true
		return out, nil
	}

	v2Tokens, v2Err := applenative.LoginDelegatesV2(ctx, delegateInput)
	if v2Err == nil && v2Tokens.DSID != "" && v2Tokens.MMEAuthToken != "" {
		return completeV2Tokens(v2Tokens)
	}
	if v2Err != nil {
		termsErrStr := ""
		if termsErr != nil {
			termsErrStr = termsErr.Error()
		}
		slog.WarnContext(ctx, "apple_native_delegate_v2_attempt",
			"account_id", input.AccountID,
			"has_nac", len(v2NACValidation) > 0,
			"nac_model", v2NACModel,
			"terms_accepted", out.TermsAccepted,
			"terms_err", termsErrStr,
			"v2_code", applenative.DelegateDiagnosticCode(v2Err),
			"v2_detail", applenative.DelegateDiagnosticDetail(v2Err))
	}
	if stopDelegateActivation(v2Err) {
		return out, v2Err
	}

	// Fail closed on factory hardware qualification rejection: never fall back
	// to a shared baseline device across accounts.
	v2Code := applenative.DelegateDiagnosticCode(v2Err)
	if v2Code == "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE" || v2Code == "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE" {
		slog.WarnContext(ctx, "apple_native_delegate_v2_hardware_rejected_no_baseline_fallback",
			"account_id", input.AccountID,
			"nac_model", v2NACModel,
			"v2_code", v2Code,
			"v2_detail", applenative.DelegateDiagnosticDetail(v2Err))
		return out, v2Err
	}

	// Only fall back to prefpane if LoginDelegatesV2 failed for reasons other than
	// terminal hardware eligibility and sufficient context deadline remains for another NAC pass.
	var bestErr = v2Err
	if v2Code != "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE" && v2Code != "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE" {
		if deadline, hasDeadline := ctx.Deadline(); !hasDeadline || time.Until(deadline) > 25*time.Second {
			prefNAC, prefReason := s.optionalAccountNACAttestationWithDiag(ctx, input.AccountID)
			nacReason = prefReason
			delegateInput.NACReason = prefReason
			delegateInput.NACSource = ""
			if prefNAC != nil && len(prefNAC.Validation) > 0 {
				accountNAC = prefNAC
				delegateInput.NACSource = prefNAC.HardwareSource
				delegateInput.NACValidation = prefNAC.Validation
				delegateInput.NACProductName = prefNAC.ProductName
				delegateInput.NACOSBuild = prefNAC.OSBuild
				delegateInput.NACSerialNumber = prefNAC.SerialNumber
				delegateInput.NACPlatformUUID = strings.TrimSpace(prefNAC.PlatformUUID)
				if err := applyNACHeaders(delegateInput.Headers, prefNAC); err != nil {
					return out, err
				}
				delegateInput.DeviceID = alignedDeviceID
			} else {
				if len(v2NACValidation) > 0 || nacAligned {
					slog.WarnContext(ctx, "apple_native_delegate_prefpane_nac_refresh_failed",
						"account_id", input.AccountID,
						"nac_reason", prefReason)
					refreshErr := applenative.AttachDelegateNACDiagnostics(
						&applenative.DelegateError{
							Code:   applenative.DelegateCodeNACRefreshFailed,
							Detail: "nac_refresh_failed",
						},
						false, prefReason, "",
					)
					return out, refreshErr
				}
				delegateInput.NACValidation = nil
				delegateInput.NACPlatformUUID = ""
			}
			prefTokens, prefErr := applenative.LoginDelegatesPrefpane(ctx, delegateInput)
			if prefErr == nil && prefTokens.DSID != "" && prefTokens.MMEAuthToken != "" {
				expectCN := strings.EqualFold(strings.TrimSpace(input.Region), "cn")
				if expectCN && !delegateTokensInChina(prefTokens) {
					if input.RefreshHeaders != nil {
						if fresh, hErr := input.RefreshHeaders(ctx); hErr == nil && len(fresh) > 0 {
							activeHeaders = maps.Clone(fresh)
							if err := applyNACHeaders(activeHeaders, accountNAC); err != nil {
								return out, err
							}
						}
					}
					if v1Tokens, v1Err := applenative.LoginDelegates(ctx, input.Transport, s.cfg.NativeTimeout, activeHeaders, appleID, adsid, pet); v1Err == nil && v1Tokens.DSID != "" && v1Tokens.MMEAuthToken != "" {
						markTermsClean(&v1Tokens)
						out.Tokens = v1Tokens
						out.HasTokens = true
						out.UsedDelegateV2 = true
						return out, nil
					}
				}
				markTermsClean(&prefTokens)
				out.Tokens = prefTokens
				out.HasTokens = true
				out.UsedDelegateV2 = true
				return out, nil
			}
			if prefErr != nil {
				slog.WarnContext(ctx, "apple_native_delegate_prefpane_attempt",
					"account_id", input.AccountID,
					"has_nac", len(delegateInput.NACValidation) > 0,
					"terms_accepted", out.TermsAccepted,
					"prefpane_code", applenative.DelegateDiagnosticCode(prefErr),
					"prefpane_detail", applenative.DelegateDiagnosticDetail(prefErr))
			}
			bestErr = applenative.PreferDelegateError(bestErr, prefErr)
			if stopDelegateActivation(prefErr) {
				return out, prefErr
			}
		}
	}

	if !out.TermsAccepted && bestErr == nil {
		return out, termsErr
	}

	if input.RefreshHeaders != nil {
		if fresh, hErr := input.RefreshHeaders(ctx); stopDelegateActivation(hErr) {
			return out, hErr
		} else if hErr == nil && len(fresh) > 0 {
			activeHeaders = maps.Clone(fresh)
			if err := applyNACHeaders(activeHeaders, accountNAC); err != nil {
				return out, err
			}
		}
	}
	v1Tokens, v1Err := applenative.LoginDelegates(ctx, input.Transport, s.cfg.NativeTimeout, activeHeaders, appleID, adsid, pet)
	if nacReason == "" {
		nacReason = "nac_not_requested"
	}
	v1Err = applenative.AttachDelegateNACDiagnostics(v1Err, false, nacReason, "")
	if v1Err == nil && v1Tokens.DSID != "" && v1Tokens.MMEAuthToken != "" {
		markTermsClean(&v1Tokens)
		out.Tokens = v1Tokens
		out.HasTokens = true
		return out, nil
	}
	finalErr := applenative.PreferDelegateError(bestErr, v1Err)
	if finalErr == nil && termsErr != nil {
		return out, termsErr
	}
	return out, finalErr
}

func (s *Service) applyActivatedDelegateTokensToConn(conn *familyConnection, tokens applenative.DelegateTokens) {
	if conn == nil {
		return
	}
	if tokens.DSID != "" {
		conn.secrets.DSID = tokens.DSID
	}
	if tokens.MMEAuthToken != "" {
		conn.secrets.MMEAuthToken = tokens.MMEAuthToken
	}
	if tokens.CloudKitToken != "" {
		conn.secrets.CloudKitToken = tokens.CloudKitToken
	}
	if conn.secrets.ServiceDataURLs == nil {
		conn.secrets.ServiceDataURLs = make(map[string]string)
	}
	for k, v := range tokens.ServiceDataURLs {
		if strings.TrimSpace(v) != "" {
			conn.secrets.ServiceDataURLs[k] = v
		}
	}
	delete(conn.secrets.ServiceDataURLs, "nativeHMEUnavailable")
	delete(conn.secrets.ServiceDataURLs, "nativeHMEUnavailableScope")
}

func (s *Service) tryNativeDualTermsForConnection(ctx context.Context, conn *familyConnection, region, locale string, allowGenericFallback bool) (bool, error) {
	if conn == nil {
		return false, nil
	}
	pet := strings.TrimSpace(conn.secrets.GSTokens[applenative.TokenPET])
	adsid := strings.TrimSpace(conn.secrets.ADSID)
	if pet == "" || adsid == "" {
		return false, nil
	}
	appleID := strings.TrimSpace(conn.secrets.AppleID)
	if appleID == "" {
		appleID = accountAppleLoginID(conn.account)
	}
	transport := s.familyHTTPTransport(conn.transport)
	res, err := s.acceptNativeTermsAndActivateDelegates(ctx, nativeAccountTermsActivationInput{
		AccountID:            conn.account.ID,
		AppleID:              appleID,
		ADSID:                adsid,
		PET:                  pet,
		FamilyToken:          conn.secrets.GSTokens[applenative.TokenFamily],
		DeviceID:             conn.creds.DeviceID,
		Region:               region,
		Locale:               locale,
		Transport:            transport,
		Headers:              conn.creds.AnisetteHeaders,
		Session:              &conn.secrets,
		AllowGenericFallback: allowGenericFallback,
	})
	if res.HasTokens {
		upstreamStillNeedsTerms := strings.EqualFold(strings.TrimSpace(res.Tokens.ServiceDataURLs["nativeTermsUpdateNeeded"]), "true")
		s.applyActivatedDelegateTokensToConn(conn, res.Tokens)
		if res.TermsAccepted && !upstreamStillNeedsTerms {
			conn.secrets.ServiceDataURLs["nativeTermsUpdateNeeded"] = "false"
			delete(conn.secrets.ServiceDataURLs, "nativeTermsNeeded")
		}
		persistErr := s.withAccountLock(ctx, conn.account.ID, func() error {
			if checkErr := s.checkNativeConnectionSource(ctx, conn); checkErr != nil {
				return checkErr
			}
			return s.persistNativeConnection(ctx, conn)
		})
		if persistErr != nil {
			return false, persistErr
		}
		if upstreamStillNeedsTerms {
			return false, nil
		}
		if !res.TermsAccepted {
			client := applenative.NewICloudMailSetupClient(transport, s.cfg.NativeTimeout, conn.secrets, conn.creds.AnisetteHeaders)
			defer client.Close()
			status, inspectErr := client.Inspect(ctx)
			if inspectErr != nil {
				return false, inspectErr
			}
			return status.AccountActivated && !status.TermsUpdateNeeded, nil
		}
	} else if !res.TermsAccepted || stopDelegateActivation(err) {
		return false, err
	}
	return true, nil
}

func (s *Service) repairNativeAccountTermsForSession(ctx context.Context, accountID int64, locale string) (bool, error) {
	conn, err := s.openFamily(ctx, accountID)
	if err != nil {
		return false, err
	}
	defer conn.close()
	region := s.resolveAccountNativeRegion(ctx, accountID)
	return s.tryNativeDualTermsForConnection(ctx, conn, region, locale, true)
}

func isHardwareQualificationUnsupportedError(err error) bool {
	switch applenative.DelegateDiagnosticCode(err) {
	case "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE",
		"DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE":
		return true
	default:
		return false
	}
}

func isUnsupportedDeviceDelegateError(err error) bool {
	switch applenative.DelegateDiagnosticCode(err) {
	case "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE",
		"DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE",
		"DELEGATE_HTTP_409_NOT_ACTIVATED",
		"DELEGATE_ERR_NOT_ACTIVATED":
		return true
	default:
		return false
	}
}

func fallbackICloudMailboxCandidates(loginID string, accountID int64) []string {
	local := strings.ToLower(strings.TrimSpace(loginID))
	if at := strings.IndexByte(local, '@'); at > 0 {
		local = local[:at]
	}
	var b strings.Builder
	for i := 0; i < len(local) && b.Len() < 12; i++ {
		ch := local[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') {
			if b.Len() == 0 && (ch < 'a' || ch > 'z') {
				b.WriteString("ic")
			}
			b.WriteByte(ch)
		}
	}
	prefix := b.String()
	if len(prefix) < 4 {
		prefix += "mail"
	}
	if len(prefix) > 12 {
		prefix = prefix[:12]
	}
	out := make([]string, 0, 5)
	for idx := 0; idx < 5; idx++ {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s#%d#%d", strings.ToLower(strings.TrimSpace(loginID)), accountID, idx)))
		num := (uint32(sum[0])<<16 | uint32(sum[1])<<8 | uint32(sum[2])) % 900000
		out = append(out, fmt.Sprintf("%s%06d@icloud.com", prefix, 100000+num))
	}
	return out
}

func (s *Service) ensureBootstrapAPSDeviceRegisteredAndConnected(
	ctx context.Context,
	adminID int64,
	account domain.Account,
	state *applenative.GSALogin,
	client *applenative.GSAClient,
) bool {
	if s == nil || s.sidecar == nil || s.cipher == nil || s.repo == nil || state == nil || client == nil {
		return false
	}
	apsRow, apsErr := s.repo.GetAppleAPSDevice(ctx, account.ID)
	if apsErr != nil || !apsRow.Enabled || apsRow.Ciphertext == "" || !apsRow.CertNotAfter.After(s.now()) {
		return false
	}
	devRow, devErr := s.repo.GetNativeDevice(ctx, account.ID)
	if devErr != nil || !devRow.Provisioned || devRow.DeviceCiphertext == "" {
		return false
	}
	if !apsRow.DeviceRegistered {
		apsCreds, decErr := s.cipher.DecryptAppleAPS(account.ID, apsRow.Ciphertext)
		if decErr != nil {
			return false
		}
		apsToken, tokErr := apsTokenFromHex(apsCreds.PushTokenHex)
		defer clear(apsToken)
		if tokErr != nil || len(apsToken) != 32 {
			return false
		}
		devSecrets, devDecErr := s.cipher.DecryptNativeDevice(account.ID, devRow.DeviceCiphertext, accountAppleLoginID(account))
		if devDecErr != nil {
			return false
		}
		devName, nameErr := deviceNameForProfile(apsRow.DeviceName, devSecrets)
		if nameErr != nil {
			return false
		}
		hbToken := strings.TrimSpace(state.Tokens[applenative.TokenHeartbeat])
		if hbToken == "" {
			_ = client.FetchRequiredTokens(ctx, state)
			hbToken = strings.TrimSpace(state.Tokens[applenative.TokenHeartbeat])
		}
		if hbToken == "" || strings.TrimSpace(state.ADSID) == "" {
			return false
		}
		if regErr := client.RegisterDevice(ctx, state.ADSID, hbToken, devName, apsToken); regErr != nil {
			slog.WarnContext(ctx, "apple_native_bootstrap_aps_register_failed",
				"account_id", account.ID, "error", regErr.Error())
			return false
		}
		now := s.now()
		if updErr := s.withAccountLock(ctx, account.ID, func() error {
			return s.repo.UpdateAppleAPSRegistration(ctx, account.ID, devName, now, accountAppleLoginID(account), proxyRevision(account))
		}); updErr != nil {
			return false
		}
	}
	s.apsMu.Lock()
	worker := s.apsWorkers[account.ID]
	alive := worker != nil && worker.ctx.Err() == nil
	s.apsMu.Unlock()
	if !alive {
		if err := s.ensureAPSRuntimeOwner(ctx, account.ID); err == nil {
			_, _ = s.connectAPSWithCodePermit(ctx, account.ID, adminID)
		}
	}
	ready, readyErr := s.bootstrapAPSDeviceReady(ctx, account.ID)
	return readyErr == nil && ready
}

// bootstrapFirstICloudMailboxNatively provisions the first mailbox with the
// delegate session that was just established. It deliberately only mutates
// the returned delegate URLs; the caller persists the complete native session
// after the mailbox operation finishes.
func (s *Service) bootstrapFirstICloudMailboxNatively(
	ctx context.Context,
	account domain.Account,
	state *applenative.GSALogin,
	transport http.RoundTripper,
	headers map[string]string,
	delegate *applenative.DelegateTokens,
) (string, error) {
	if state == nil || delegate == nil || strings.TrimSpace(delegate.MMEAuthToken) == "" || strings.TrimSpace(delegate.DSID) == "" {
		return "", applenative.ErrNativeSetupBridgeRequired
	}
	appleID := accountAppleLoginID(account)
	if appleID == "" {
		return "", applenative.ErrNativeSetupBridgeRequired
	}
	pet := strings.TrimSpace(state.PasswordEquivalentToken())
	if pet == "" {
		return "", applenative.ErrNativeSetupBridgeRequired
	}
	secrets := domain.NativeSessionSecrets{
		AppleID:         appleID,
		ADSID:           strings.TrimSpace(state.ADSID),
		DSID:            strings.TrimSpace(delegate.DSID),
		MMEAuthToken:    strings.TrimSpace(delegate.MMEAuthToken),
		CloudKitToken:   strings.TrimSpace(delegate.CloudKitToken),
		GSTokens:        maps.Clone(state.Tokens),
		ServiceDataURLs: maps.Clone(delegate.ServiceDataURLs),
	}
	setupClient := applenative.NewICloudMailSetupClient(transport, s.cfg.NativeTimeout, secrets, headers)
	defer setupClient.Close()

	status, err := setupClient.Inspect(ctx)
	if err != nil {
		return "", err
	}
	if status.HasICloudMailbox && isAppleICloudMailboxAddress(status.ICloudEmail) {
		delegate.ServiceDataURLs = setupClient.ServiceDataURLs()
		return strings.ToLower(strings.TrimSpace(status.ICloudEmail)), nil
	}
	if status.TermsUpdateNeeded || !status.AccountActivated {
		if err := setupClient.AcceptTerms(ctx, ""); err != nil {
			return "", err
		}
		status, err = setupClient.Inspect(ctx)
		if err != nil {
			return "", err
		}
		if status.HasICloudMailbox && isAppleICloudMailboxAddress(status.ICloudEmail) {
			delegate.ServiceDataURLs = setupClient.ServiceDataURLs()
			return strings.ToLower(strings.TrimSpace(status.ICloudEmail)), nil
		}
		if status.TermsUpdateNeeded || !status.AccountActivated {
			return "", applenative.ErrICloudTermsStillPending
		}
	}

	suggestions, err := setupClient.EmailSuggestions(ctx)
	if err != nil {
		return "", err
	}
	candidates := make([]struct{ email, patternID string }, 0, len(suggestions)+4)
	seen := make(map[string]struct{}, len(suggestions)+4)
	addCandidate := func(raw, patternID string) {
		addr := strings.ToLower(strings.TrimSpace(raw))
		if !isAppleICloudMailboxAddress(addr) {
			return
		}
		if _, ok := seen[addr]; ok {
			return
		}
		seen[addr] = struct{}{}
		candidates = append(candidates, struct{ email, patternID string }{addr, strings.TrimSpace(patternID)})
	}
	for _, suggestion := range suggestions {
		addCandidate(suggestion.Email, suggestion.PatternID)
	}
	for _, candidate := range fallbackICloudMailboxCandidates(appleID, account.ID) {
		addCandidate(candidate, "")
	}
	for _, candidate := range candidates {
		available, checkErr := setupClient.CheckEmailAvailability(ctx, candidate.email)
		if checkErr != nil {
			return "", checkErr
		}
		if !available {
			continue
		}
		activated, activateErr := setupClient.ActivateEmail(ctx, candidate.email, candidate.patternID)
		if activateErr != nil {
			return "", activateErr
		}
		if isAppleICloudMailboxAddress(activated) {
			delegate.ServiceDataURLs = setupClient.ServiceDataURLs()
			// The mailbox write can rotate the service URLs used by the delegate
			// exchange. Refresh the v1 delegate snapshot before the caller persists
			// the native session, while retaining the confirmed mailbox fields.
			refreshed, refreshErr := applenative.LoginDelegates(ctx, transport, s.cfg.NativeTimeout, headers, appleID, secrets.ADSID, pet)
			if refreshErr == nil && refreshed.DSID != "" && refreshed.MMEAuthToken != "" {
				mailURLs := delegate.ServiceDataURLs
				*delegate = refreshed
				if delegate.ServiceDataURLs == nil {
					delegate.ServiceDataURLs = make(map[string]string)
				}
				for key, value := range mailURLs {
					if strings.TrimSpace(value) != "" {
						delegate.ServiceDataURLs[key] = value
					}
				}
			}
			return strings.ToLower(strings.TrimSpace(activated)), nil
		}
	}
	return "", applenative.ErrICloudMailUnavailable
}

func (s *Service) bootstrapFirstICloudMailboxForNativeLogin(
	ctx context.Context,
	adminID int64,
	account domain.Account,
	state *applenative.GSALogin,
	transport http.RoundTripper,
	fallbackHeaders map[string]string,
	client *applenative.GSAClient,
	plainPassword []byte,
) (applenative.DelegateTokens, string, error) {
	bridge := s.icloudMailBridge()
	if bridge == nil || state == nil || client == nil {
		return applenative.DelegateTokens{}, "", ErrICloudMailBridgeRequired
	}
	appleID := accountAppleLoginID(account)
	adsid := strings.TrimSpace(state.ADSID)
	pet := strings.TrimSpace(state.PasswordEquivalentToken())
	if appleID == "" || adsid == "" || pet == "" {
		return applenative.DelegateTokens{}, "", applenative.ErrDelegateRejected
	}

	localReady := s.ensureBootstrapAPSDeviceRegisteredAndConnected(ctx, adminID, account, state, client)
	bridgeCtx := ctx
	if localReady {
		bridgeCtx = withBootstrapLocalDeviceReady(ctx, account.ID)
	}
	region := s.resolveAccountNativeRegion(ctx, account.ID)
	passwordStr := strings.TrimSpace(string(plainPassword))

	res, bErr := bridge.BridgeAcceptICloudTermsAndSuggestions(bridgeCtx, adminID, account.ID, "", false, false, region, "")
	if stopDelegateActivation(bErr) {
		return applenative.DelegateTokens{}, "", bErr
	}
	if bErr != nil || res.Status == "two_factor_required" {
		// Give Apple's directory and IDMSA rate-limiter a brief cooldown after GSA
		// SRP + dual-terms acceptance + LoginDelegatesV2 before starting Web SRP.
		timer := time.NewTimer(3 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return applenative.DelegateTokens{}, "", ctx.Err()
		case <-timer.C:
		}
		res, bErr = bridge.BridgeAcceptICloudTermsAndSuggestions(bridgeCtx, adminID, account.ID, passwordStr, true, localReady, region, "")
	}
	if bErr != nil {
		return applenative.DelegateTokens{}, "", bErr
	}
	if res.Status == "two_factor_required" {
		return applenative.DelegateTokens{}, "", ErrLocalCodeUnavailable
	}

	claimedEmail := ""
	confirmedAt := res.EffectiveMailUpdatedAt()
	if res.HasICloudMail && isAppleICloudMailboxAddress(res.ICloudEmail) {
		claimedEmail = strings.ToLower(strings.TrimSpace(res.ICloudEmail))
	} else {
		type mailCandidate struct {
			email     string
			patternID string
		}
		candidates := make([]mailCandidate, 0, 4)
		for _, sug := range res.Suggestions {
			addr := strings.ToLower(strings.TrimSpace(sug.Email))
			if isAppleICloudMailboxAddress(addr) {
				candidates = append(candidates, mailCandidate{
					email:     addr,
					patternID: strings.TrimSpace(sug.PatternID),
				})
				if len(candidates) >= 2 {
					break
				}
			}
		}
		if len(candidates) == 0 {
			generated := fallbackICloudMailboxCandidates(appleID, account.ID)
			for _, cand := range generated {
				avail, availErr := bridge.BridgeCheckICloudEmailAvailability(bridgeCtx, account.ID, cand)
				if availErr == nil && avail.Available {
					addr := strings.ToLower(strings.TrimSpace(avail.Email))
					if !isAppleICloudMailboxAddress(addr) {
						addr = cand
					}
					candidates = append(candidates, mailCandidate{email: addr})
					break
				}
				if stopDelegateActivation(availErr) {
					return applenative.DelegateTokens{}, "", availErr
				}
			}
			if len(candidates) == 0 && len(generated) > 0 {
				candidates = append(candidates, mailCandidate{email: generated[0]})
			}
		}

		var lastActErr error
		for _, cand := range candidates {
			activated, _, actTS, actErr := bridge.BridgeActivateICloudEmail(bridgeCtx, account.ID, cand.email, cand.patternID)
			if actErr == nil && isAppleICloudMailboxAddress(activated) {
				claimedEmail = strings.ToLower(strings.TrimSpace(activated))
				confirmedAt = actTS
				break
			}
			lastActErr = actErr
			if errors.Is(actErr, applenative.ErrICloudMailUnconfirmed) {
				chk, chkErr := bridge.BridgeAcceptICloudTermsAndSuggestions(bridgeCtx, adminID, account.ID, "", false, false, region, "")
				if chkErr == nil && chk.HasICloudMail && isAppleICloudMailboxAddress(chk.ICloudEmail) {
					claimedEmail = strings.ToLower(strings.TrimSpace(chk.ICloudEmail))
					confirmedAt = chk.EffectiveMailUpdatedAt()
					break
				}
				return applenative.DelegateTokens{}, "", actErr
			}
			if stopDelegateActivation(actErr) {
				return applenative.DelegateTokens{}, "", actErr
			}
		}
		if claimedEmail == "" {
			if lastActErr != nil {
				return applenative.DelegateTokens{}, "", lastActErr
			}
			return applenative.DelegateTokens{}, "", ErrICloudMailUnavailable
		}
	}
	if confirmedAt.IsZero() {
		confirmedAt = s.now().UTC()
	}

	var (
		delegate applenative.DelegateTokens
		retryErr error
	)
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(800 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return applenative.DelegateTokens{}, claimedEmail, ctx.Err()
			case <-timer.C:
			}
		}
		reqHeaders := fallbackHeaders
		if freshHeaders, hErr := client.Headers(ctx); hErr == nil && len(freshHeaders) > 0 {
			reqHeaders = freshHeaders
		}
		delegate, retryErr = applenative.LoginDelegates(ctx, transport, s.cfg.NativeTimeout, reqHeaders, appleID, adsid, pet)
		if retryErr == nil {
			break
		}
		if stopDelegateActivation(retryErr) {
			return applenative.DelegateTokens{}, claimedEmail, retryErr
		}
	}
	if retryErr != nil {
		return applenative.DelegateTokens{}, claimedEmail, retryErr
	}

	if claimedEmail != "" {
		if delegate.ServiceDataURLs == nil {
			delegate.ServiceDataURLs = make(map[string]string)
		}
		if strings.TrimSpace(delegate.ServiceDataURLs["nativeICloudAlias"]) == "" {
			delegate.ServiceDataURLs["nativeICloudAlias"] = claimedEmail
		}
		if strings.TrimSpace(delegate.ServiceDataURLs["mailPrimaryEmail"]) == "" {
			delegate.ServiceDataURLs["mailPrimaryEmail"] = claimedEmail
		}
		delegate.ServiceDataURLs["mailAvailable"] = "true"
		delegate.ServiceDataURLs["nativeTermsUpdateNeeded"] = "false"
		delete(delegate.ServiceDataURLs, "nativeTermsNeeded")
		stampNativeMailConfirmedAt(delegate.ServiceDataURLs, confirmedAt)
		stampNativeSetupConfirmedAt(delegate.ServiceDataURLs, confirmedAt)
	}
	return delegate, claimedEmail, nil
}

func (s *Service) promoteAccountNativeMailTransportBestEffort(ctx context.Context, account domain.Account) {
	if s == nil || s.repo == nil {
		return
	}
	if accountSetter, ok := s.repo.(interface {
		SetAccountMailTransportForAccount(context.Context, domain.Account, string, bool) error
	}); ok {
		_ = s.withAccountLock(ctx, account.ID, func() error {
			return accountSetter.SetAccountMailTransportForAccount(ctx, account, domain.ReceiveModeNative, true)
		})
		return
	}
	if setter, ok := s.repo.(interface {
		SetAccountMailTransport(context.Context, int64, string) error
	}); ok {
		_ = s.withAccountLock(ctx, account.ID, func() error {
			current, err := s.repo.GetAccount(ctx, account.ID)
			if err != nil {
				return err
			}
			if !sameNativeAccount(account, current) {
				return store.ErrNativeAccountChanged
			}
			if !needsNativeMailTransport(current) {
				return nil
			}
			return setter.SetAccountMailTransport(ctx, account.ID, domain.ReceiveModeNative)
		})
	}
}

// delegateTokensInChina 判定 delegate 实际命中的 setup 分区是否为贵州 cn。
// 优先使用与国家码解耦的 nativeSetupRegion；旧数据缺失时才回退 nativeCountry。
func delegateTokensInChina(tok applenative.DelegateTokens) bool {
	if region := domain.NormalizeAuthoritativeRegion(tok.ServiceDataURLs["nativeSetupRegion"]); region != "" {
		return region == "cn"
	}
	return strings.EqualFold(tok.ServiceDataURLs["nativeCountry"], "CN")
}
