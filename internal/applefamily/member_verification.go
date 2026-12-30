package applefamily

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"icloud-api/internal/applenative"
)

func (ch *memberAddChallenge) result() MemberAddResult {
	ch.verification.method, ch.verification.phoneID = ch.method, ch.phoneID
	ch.verification.expiresAt = ch.expiresAt
	metadata := ch.verification.result()
	metadata.Status, metadata.ChallengeID, metadata.ExpiresAt = "", "", nil
	return MemberAddResult{NativeAuthResult: metadata, Status: "two_factor_required", ChallengeID: ch.id,
		TargetAccountID: ch.target.ID, TargetEmail: ch.target.Email, ExpiresAt: timePointer(ch.expiresAt), Method: ch.method, PhoneID: ch.phoneID}
}

// discoverMemberAddPhones refreshes trusted phone options and promotes the
// GSA state to a web verification session (so subsequent trusted-device code
// verification uses /auth/verify/trusteddevice/securitycode instead of
// /grandslam/GsService2/validate, avoiding -27589 rejections after an offline
// code fallback).
func (s *Service) discoverMemberAddPhones(ctx context.Context, ch *memberAddChallenge) error {
	if ch == nil || ch.client == nil || ch.state == nil || ch.webRepairChallengeID != "" || ch.webRepairTermsPending {
		return nil
	}
	discoverer, ok := ch.client.(interface {
		DiscoverPhones(context.Context, *applenative.GSALogin) (applenative.PhoneDiscovery, error)
	})
	if !ok {
		return nil
	}
	discCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if ch.lifetime != nil {
		stop := context.AfterFunc(ch.lifetime, cancel)
		defer stop()
	}
	discovery, err := discoverer.DiscoverPhones(discCtx, ch.state)
	degraded := err != nil && normalizeDegradedPhoneDiscovery(err, ch.state.Continuation, &discovery)
	if err != nil && !degraded {
		logGSAAuthFailure(discCtx, "family_member_phone_discovery_fallback", ch.target.ID, err)
		ch.verification.phoneDiscoveryDegraded = true
		return err
	}
	if degraded {
		logGSAAuthFailure(discCtx, "family_member_phone_discovery_fallback", ch.target.ID, err)
		ch.verification.phoneDiscoveryDegraded = true
	} else {
		ch.verification.phoneDiscoveryDegraded = false
	}
	if len(discovery.Phones) > 0 {
		ch.verification.phones = slices.Clone(discovery.Phones)
		if recordErr := s.RecordTrustedPhonesFromDiscovery(discCtx, ch.target, "native", discovery.Phones); recordErr != nil {
			slog.DebugContext(discCtx, "trusted_phone_snapshot_failed", "account_id", ch.target.ID, "source", "native")
		}
	} else if err == nil {
		ch.verification.phones = nil
	}
	if err == nil || discovery.TrustedDeviceCount > 0 {
		ch.verification.trustedDeviceCount = discovery.TrustedDeviceCount
	}
	if err == nil || discovery.NoTrustedDevices {
		ch.verification.noTrustedDevices = discovery.NoTrustedDevices
	}
	if err == nil || len(discovery.TrustedDeviceNames) > 0 {
		ch.verification.trustedDeviceNames = slices.Clone(discovery.TrustedDeviceNames)
	}
	ch.verification.localCodeEligible = ch.verification.localCodeEligible && !ch.verification.noTrustedDevices && ch.state.Continuation == "trustedDeviceSecondaryAuth"
	if discovery.AutoSent {
		ch.method, ch.phoneID, ch.codeSent = applenative.MethodSMS, discovery.DefaultID, true
		ch.verification.requestAfter = s.now().Add(codeCooldown)
	} else if ch.verification.noTrustedDevices {
		ch.method = applenative.MethodSMS
		if len(ch.verification.phones) == 1 {
			ch.phoneID = ch.verification.phones[0].ID
		}
	}
	return nil
}

func isTerminalPhoneDiscoveryError(err error) bool {
	return errors.Is(err, applenative.ErrAccountLocked) ||
		errors.Is(err, applenative.ErrSignInRestricted) ||
		errors.Is(err, applenative.ErrRiskBlocked) ||
		errors.Is(err, applenative.ErrRateLimited) ||
		errors.Is(err, applenative.ErrCodeCooldown) ||
		errors.Is(err, applenative.ErrNativeSessionExpired)
}

func (s *Service) refreshMemberAddFallbackVerification(ctx context.Context, organizerID, adminID int64, id string) (MemberAddResult, bool, error) {
	ch, err := s.borrowMemberAdd(organizerID, adminID, id)
	if err != nil {
		return MemberAddResult{}, false, nil
	}
	defer s.releaseMemberAdd(ch)
	if ch.lifetime != nil && ch.lifetime.Err() != nil || !s.now().Before(ch.expiresAt) {
		return MemberAddResult{}, false, nil
	}
	if ch.state != nil && (!ch.state.HasWebVerificationSession() || len(ch.verification.phones) == 0 || ch.verification.phoneDiscoveryDegraded) {
		if discErr := s.discoverMemberAddPhones(ctx, ch); discErr != nil && isTerminalPhoneDiscoveryError(discErr) {
			return MemberAddResult{}, false, discErr
		}
	}
	res := ch.result()
	if _, ok := s.repo.(challengeRepository); ok {
		_ = s.UpdateChallengeVerification(ctx, id, adminID, res.NativeAuthResult)
	}
	return res, true, nil
}

func (s *Service) RequestFamilyMemberAddCode(ctx context.Context, organizerID, adminID int64, id, method string, phoneID int) (MemberAddResult, error) {
	var result MemberAddResult
	targetID := s.memberAddTarget(organizerID, adminID, id)
	if targetID == 0 {
		return result, ErrChallengeExpired
	}
	err := s.withFamilyOperationContext(ctx, organizerID, targetID, func(ctx context.Context) error {
		return s.WithCodePermit(ctx, targetID, func(ctx context.Context) error {
			return s.withFamilyOperation(ctx, organizerID, targetID, func() error {
				ch, err := s.borrowMemberAdd(organizerID, adminID, id)
				if err != nil {
					return err
				}
				defer s.releaseMemberAdd(ch)
				if ch.lifetime.Err() != nil || !s.now().Before(ch.expiresAt) {
					return ErrChallengeExpired
				}
				if err := s.validatePublishedChallenge(ctx, id, adminID); err != nil {
					return err
				}
				if err := s.checkMemberAddAccounts(ctx, ch); err != nil {
					return err
				}
				if ch.webRepairChallengeID == "" && !ch.webRepairTermsPending {
					ch.verification.continuation = ch.state.Continuation
					if method == applenative.MethodSMS && (len(ch.verification.phones) == 0 || ch.verification.phoneDiscoveryDegraded) {
						wasDegraded := ch.verification.phoneDiscoveryDegraded
						prevCodeSent := ch.codeSent
						if err := s.discoverMemberAddPhones(ctx, ch); err != nil {
							return err
						}
						if err := s.checkMemberAddAccounts(ctx, ch); err != nil {
							return err
						}
						if wasDegraded && !ch.verification.phoneDiscoveryDegraded && !phoneListContainsID(ch.verification.phones, phoneID) && len(ch.verification.phones) == 1 {
							phoneID = ch.verification.phones[0].ID
						}
						if !prevCodeSent && ch.codeSent && ch.method == applenative.MethodSMS {
							result = ch.result()
							if err := s.UpdateChallengeVerification(ctx, id, adminID, result.NativeAuthResult); err != nil {
								return err
							}
							if phoneID == 0 || phoneID == ch.phoneID || (wasDegraded && ch.phoneID > 0) {
								return nil
							}
							return &applenative.RetryError{Kind: applenative.ErrCodeCooldown, After: codeCooldown}
						}
					}
					phoneID = ch.verification.resolvePhoneID(method, phoneID)
				}
				if err := ch.verification.validateMethod(method, phoneID); err != nil {
					return err
				}
				if ch.webRepairTermsPending {
					ch.method, ch.phoneID = method, phoneID
					result = ch.result()
					return s.UpdateChallengeVerification(ctx, id, adminID, result.NativeAuthResult)
				}
				if ch.webRepairChallengeID != "" {
					if s.now().Before(ch.verification.requestAfter) {
						return &applenative.RetryError{Kind: applenative.ErrCodeCooldown, After: ch.verification.requestAfter.Sub(s.now())}
					}
					repairBridge := s.accountRepairBridge()
					if repairBridge == nil {
						return ErrICloudMailBridgeRequired
					}
					op, cancel := context.WithTimeout(ctx, time.Minute)
					defer cancel()
					stop := context.AfterFunc(ch.lifetime, cancel)
					defer stop()
					res, bridgeErr := repairBridge.BridgeVerifyAccountRepair(op, adminID, targetID, ch.webRepairChallengeID, "request_code", "", nativeMethodToWeb(method), int64(phoneID), "")
					if bridgeErr != nil {
						if ch.lifetime.Err() != nil {
							return ErrChallengeExpired
						}
						mapped := mapWebRepairBridgeError(bridgeErr)
						logGSAAuthFailure(op, "family_member_web_repair_code_request", targetID, mapped)
						return mapped
					}
					if err := s.checkMemberAddAccounts(op, ch); err != nil {
						return err
					}
					ch.verification.requestAfter = s.now().Add(codeCooldown)
					s.applyWebVerificationToChallenge(&ch.verification, res.Verification, false)
					ch.method, ch.phoneID, ch.codeSent = method, phoneID, true
					result = ch.result()
					return s.UpdateChallengeVerification(ctx, id, adminID, result.NativeAuthResult)
				}
				if method == applenative.MethodTrustedDevice && ch.verification.localCodeEligible {
					ch.method, ch.phoneID = method, 0
					result = ch.result()
					return s.UpdateChallengeVerification(ctx, id, adminID, result.NativeAuthResult)
				}
				if s.now().Before(ch.verification.requestAfter) {
					return &applenative.RetryError{Kind: applenative.ErrCodeCooldown, After: ch.verification.requestAfter.Sub(s.now())}
				}
				op, cancel := context.WithTimeout(ctx, time.Minute)
				defer cancel()
				stop := context.AfterFunc(ch.lifetime, cancel)
				defer stop()
				prevRequestAfter := ch.verification.requestAfter
				ch.verification.requestAfter = s.now().Add(codeCooldown)
				var (
					smsDiscovery applenative.PhoneDiscovery
					sendErr      error
				)
				if method == applenative.MethodSMS {
					smsDiscovery, sendErr = sendSMSCodeWithOptionalDiscovery(op, ch.client, ch.client.SendCode, ch.state, phoneID)
				} else {
					sendErr = ch.client.SendCode(op, ch.state, method, phoneID)
				}
				if sendErr != nil {
					logGSAAuthFailure(op, "family_member_code_request", targetID, sendErr)
					if deterministicCodeRequestFailure(sendErr) {
						ch.verification.requestAfter = prevRequestAfter
					}
					var retry *applenative.RetryError
					if errors.As(sendErr, &retry) {
						ch.verification.requestAfter = s.now().Add(max(codeCooldown, retry.After))
					}
					return sendErr
				}
				if err := s.checkMemberAddAccounts(op, ch); err != nil {
					return err
				}
				if method == applenative.MethodSMS && len(smsDiscovery.Phones) > 0 {
					ch.verification.phones = slices.Clone(smsDiscovery.Phones)
					ch.verification.phoneDiscoveryDegraded = false
					phoneID = reconcileSMSDiscoveryPhoneID(phoneID, smsDiscovery)
					if recordErr := s.RecordTrustedPhonesFromDiscovery(op, ch.target, "native", smsDiscovery.Phones); recordErr != nil {
						slog.DebugContext(op, "trusted_phone_snapshot_failed", "account_id", targetID, "source", "native")
					}
				}
				ch.method, ch.phoneID, ch.codeSent = method, phoneID, true
				result = ch.result()
				return s.UpdateChallengeVerification(ctx, id, adminID, result.NativeAuthResult)
			})
		})
	})
	return result, err
}
