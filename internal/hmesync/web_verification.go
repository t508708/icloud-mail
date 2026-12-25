package hmesync

import (
	"context"
	"errors"
	"fmt"
	"time"

	"icloud-api/internal/apple"
)

func webVerificationInfo(session apple.Session) *WebVerificationInfo {
	return verificationInfo(session.WebVerification)
}

func verificationInfo(v *apple.WebVerification) *WebVerificationInfo {
	if v == nil {
		return nil
	}
	info := &WebVerificationInfo{Method: v.Method, Sent: v.Sent, PhoneID: v.PhoneID, SelectedPhoneID: v.PhoneID,
		DiscoveryStatus: v.DiscoveryStatus, DeliveryStatus: v.DeliveryStatus,
		OptionsSource: v.OptionsSource, PhoneListPresent: v.PhoneListPresent, RawPhoneCount: v.RawPhoneCount,
		InvalidPhoneCount: v.InvalidPhoneCount, SMSHidden: v.SMSHidden, AutomaticSMS: v.AutomaticSMS,
		TrustedDeviceCount: v.TrustedDeviceCount, NoTrustedDevices: v.NoTrustedDevices,
		TrustedDeviceNames: append([]string{}, v.TrustedDeviceNames...),
		VerificationOwner:  v.VerificationOwner,
		LocalCodeEligible:  v.LocalCodeEligible,
		Phones:             make([]WebVerificationPhone, 0, len(v.Phones)),
		TrustedPhones:      make([]WebVerificationPhone, 0, len(v.Phones))}
	if v.DeliveryFailed {
		info.DeliveryWarning = "Apple 未确认本次验证码发送，登录流程已保留。如果已经收到验证码，可继续填写；请勿连续重新登录或反复发送。"
	}
	if !v.RequestAfter.IsZero() {
		after := v.RequestAfter
		info.RequestAfter = &after
	}
	for i, p := range v.Phones {
		label := fmt.Sprintf("受信任手机号 %d", i+1)
		if len(p.LastTwoDigits) == 2 && p.LastTwoDigits[0] >= '0' && p.LastTwoDigits[0] <= '9' && p.LastTwoDigits[1] >= '0' && p.LastTwoDigits[1] <= '9' {
			label += "（尾号 " + p.LastTwoDigits + "）"
		}
		number := p.Number
		if number == "" {
			number = "••••••"
			if p.LastTwoDigits != "" {
				number += p.LastTwoDigits
			}
		}
		phone := WebVerificationPhone{ID: p.ID, Label: label, Number: number, LastTwoDigits: p.LastTwoDigits}
		info.Phones = append(info.Phones, phone)
		info.TrustedPhones = append(info.TrustedPhones, phone)
	}
	return info
}

// RequestAuthCode uses the same owner and account identity checks as VerifyAuth.
// It updates the existing challenge even on delivery failure to preserve cooldown.
func (s *Service) RequestAuthCode(ctx context.Context, owner, accountID int64, challengeID, method string, phoneID int64) (AuthResult, error) {
	defer s.beginForegroundAuth()()
	var result AuthResult
	err := s.withCodePermit(ctx, accountID, func(ctx context.Context) error {
		var err error
		result, err = s.requestAuthCode(ctx, owner, accountID, challengeID, method, phoneID)
		return err
	})
	return result, err
}

func (s *Service) requestAuthCode(ctx context.Context, owner, accountID int64, challengeID, method string, phoneID int64) (AuthResult, error) {
	method = normalizeWebCodeMethod(method)
	release, err := s.acquireOperation(ctx, accountID)
	if err != nil {
		return AuthResult{}, err
	}
	defer release()
	flow, ok := s.readChallenge(challengeID, owner, accountID)
	if !ok {
		return AuthResult{}, wrapError(CodeFlowExpired, ErrFlowExpired, nil)
	}
	now := s.now()
	if flow.codeRequestCount >= maxVerificationResendCount {
		return AuthResult{}, wrapError(CodeRateLimited, ErrRateLimited, &apple.Error{
			Op: "request Web two-factor code", Kind: apple.ErrService, StatusCode: 429, RetryAfter: minVerificationResendInterval,
		})
	}
	var waitUntil time.Time
	if !flow.lastCodeRequestedAt.IsZero() {
		waitUntil = flow.lastCodeRequestedAt.Add(minVerificationResendInterval)
	}
	if flow.session.WebVerification != nil && flow.session.WebVerification.RequestAfter.After(waitUntil) {
		waitUntil = flow.session.WebVerification.RequestAfter
	}
	if waitUntil.After(now) {
		return AuthResult{}, wrapError(CodeRateLimited, ErrRateLimited, &apple.Error{
			Op: "request Web two-factor code", Kind: apple.ErrService, StatusCode: 429, RetryAfter: waitUntil.Sub(now),
		})
	}
	if method != "device" && method != "sms" {
		return AuthResult{}, wrapError(CodeVerificationMethodUnavailable, ErrUpstream, nil)
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return AuthResult{}, err
	}
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return AuthResult{}, err
	}
	appleCtx, method, err = s.webChallengeVerificationContext(appleCtx, flow.localCode, method, flow.session.WebVerification)
	if err != nil {
		return AuthResult{}, err
	}
	if method == "device" {
		phoneID = 0
	}
	if !sameIdentity(identityOf(account), flow.identity) || !sameAccountProxy(account.Proxy, flow.proxy) {
		s.deleteChallenge(challengeID)
		return AuthResult{}, wrapError(CodeAccountChanged, ErrAccountChanged, nil)
	}
	if !account.Enabled {
		return AuthResult{}, wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
	}
	if method == "sms" {
		found := false
		if v := flow.session.WebVerification; v != nil {
			for _, p := range v.Phones {
				found = found || p.ID == phoneID
			}
		}
		if !found {
			return AuthResult{}, wrapError(CodeVerificationMethodUnavailable, ErrUpstream, nil)
		}
	}
	client, ok := s.client.(interface {
		RequestWebVerification(context.Context, apple.Session, string, int64) (apple.Session, error)
	})
	if !ok {
		return AuthResult{}, wrapError(CodeUpstreamError, ErrUpstream, nil)
	}
	updated, sendErr := client.RequestWebVerification(appleCtx, flow.session, method, phoneID)
	requestedAt := s.now()
	if hasAppleSessionState(updated) || updated.WebVerification != nil {
		flow.session = updated
	} else {
		updated = flow.session
	}
	flow.lastCodeRequestedAt = requestedAt
	flow.codeRequestCount++
	s.challengeMu.Lock()
	if current, exists := s.challenges[challengeID]; exists && current.ownerAdminID == owner && current.accountID == accountID {
		s.challenges[challengeID] = flow
	}
	s.challengeMu.Unlock()
	info := sessionInfoFromSession(updated, StatusVerificationRequired, nil, &flow.expiresAt)
	result := AuthResult{Status: StatusVerificationRequired, ChallengeID: flow.id, Session: info, Verification: webVerificationInfo(updated)}
	updateErr := s.updateLocalChallengeVerification(ctx, flow.id, owner, result.Verification)
	if sendErr != nil {
		if updateErr != nil {
			return result, errors.Join(mapAppleError(sendErr, false), updateErr)
		}
		return result, mapAppleError(sendErr, false)
	}
	if updateErr != nil {
		return result, updateErr
	}
	return result, nil
}
