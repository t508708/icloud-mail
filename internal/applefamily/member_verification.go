package applefamily

import (
	"context"
	"errors"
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
func (s *Service) discoverMemberAddPhones(ctx context.Context, ch *memberAddChallenge) bool {
	if ch == nil || ch.client == nil || ch.state == nil || ch.webRepairChallengeID != "" || ch.webRepairTermsPending {
		return false
	}
	discoverer, ok := ch.client.(interface {
		DiscoverPhones(context.Context, *applenative.GSALogin) (applenative.PhoneDiscovery, error)
	})
	if !ok {
		return false
	}
	discCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if ch.lifetime != nil {
		stop := context.AfterFunc(ch.lifetime, cancel)
		defer stop()
	}
	discovery, err := discoverer.DiscoverPhones(discCtx, ch.state)
	if err != nil {
		logGSAAuthFailure(discCtx, "family_member_phone_discovery_fallback", ch.target.ID, err)
		ch.verification.phoneDiscoveryDegraded = true
		return false
	}
	ch.verification.phones, ch.verification.trustedDeviceCount = discovery.Phones, discovery.TrustedDeviceCount
	ch.verification.noTrustedDevices, ch.verification.trustedDeviceNames = discovery.NoTrustedDevices, discovery.TrustedDeviceNames
	ch.verification.localCodeEligible = ch.verification.localCodeEligible && !discovery.NoTrustedDevices && ch.state.Continuation == "trustedDeviceSecondaryAuth"
	if discovery.AutoSent {
		ch.method, ch.phoneID, ch.codeSent = applenative.MethodSMS, discovery.DefaultID, true
		ch.verification.requestAfter = s.now().Add(codeCooldown)
	} else if discovery.NoTrustedDevices {
		ch.method = applenative.MethodSMS
		if len(discovery.Phones) == 1 {
			ch.phoneID = discovery.Phones[0].ID
		}
	}
	return true
}

func (s *Service) refreshMemberAddFallbackVerification(ctx context.Context, organizerID, adminID int64, id string) (MemberAddResult, bool) {
	ch, err := s.borrowMemberAdd(organizerID, adminID, id)
	if err != nil {
		return MemberAddResult{}, false
	}
	defer s.releaseMemberAdd(ch)
	if ch.lifetime != nil && ch.lifetime.Err() != nil || !s.now().Before(ch.expiresAt) {
		return MemberAddResult{}, false
	}
	if ch.state != nil && (!ch.state.HasWebVerificationSession() || len(ch.verification.phones) == 0) {
		s.discoverMemberAddPhones(ctx, ch)
	}
	res := ch.result()
	if _, ok := s.repo.(challengeRepository); ok {
		_ = s.UpdateChallengeVerification(ctx, id, adminID, res.NativeAuthResult)
	}
	return res, true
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
					if method == applenative.MethodSMS && len(ch.verification.phones) == 0 {
						s.discoverMemberAddPhones(ctx, ch)
						if err := s.checkMemberAddAccounts(ctx, ch); err != nil {
							return err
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
				if err := ch.client.SendCode(op, ch.state, method, phoneID); err != nil {
					logGSAAuthFailure(op, "family_member_code_request", targetID, err)
					if deterministicCodeRequestFailure(err) {
						ch.verification.requestAfter = prevRequestAfter
					}
					var retry *applenative.RetryError
					if errors.As(err, &retry) {
						ch.verification.requestAfter = s.now().Add(max(codeCooldown, retry.After))
					}
					return err
				}
				if err := s.checkMemberAddAccounts(op, ch); err != nil {
					return err
				}
				ch.method, ch.phoneID, ch.codeSent = method, phoneID, true
				result = ch.result()
				return s.UpdateChallengeVerification(ctx, id, adminID, result.NativeAuthResult)
			})
		})
	})
	return result, err
}
