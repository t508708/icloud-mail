package hmesync

import (
	"context"
	"errors"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/store"
)

const (
	minVerificationResendInterval = 30 * time.Second
	maxVerificationResendCount    = 5
)

func selectVerification(v *apple.WebVerification, method string, phoneID int64) (*apple.WebVerification, error) {
	method = normalizeWebCodeMethod(method)
	if v == nil && method == "device" {
		v = deviceVerification(nil)
	}
	if v == nil || method != "sms" && method != "device" {
		return nil, wrapError(CodeVerificationMethodUnavailable, ErrUpstream, nil)
	}
	if method == "sms" {
		found := false
		for _, p := range v.Phones {
			found = found || p.ID == phoneID
		}
		if !found {
			return nil, wrapError(CodeVerificationMethodUnavailable, ErrUpstream, nil)
		}
	}
	copy := *v
	copy.Method, copy.PhoneID = method, phoneID
	return &copy, nil
}

func (s *Service) RequestAccountAuthCode(ctx context.Context, owner, id int64, challengeID, method string, phoneID int64) (AuthResult, error) {
	defer s.beginForegroundAuth()()
	var result AuthResult
	err := s.withCodePermit(ctx, id, func(ctx context.Context) error {
		var err error
		result, err = s.requestAccountAuthCode(ctx, owner, id, challengeID, method, phoneID)
		return err
	})
	return result, err
}

func (s *Service) requestAccountAuthCode(ctx context.Context, owner, id int64, challengeID, method string, phoneID int64) (AuthResult, error) {
	method = normalizeWebCodeMethod(method)
	release, err := s.acquireOperation(ctx, id)
	if err != nil {
		return AuthResult{}, err
	}
	defer release()
	now := s.now()
	s.challengeMu.Lock()
	flow, exists := s.accountAuthChallenges[id]
	s.challengeMu.Unlock()
	if !exists || flow.owner != owner || flow.id != challengeID || !now.Before(flow.expires) || flow.attempts >= s.maxAttempts {
		return AuthResult{}, wrapError(CodeFlowExpired, ErrFlowExpired, nil)
	}
	if flow.codeRequestCount >= maxVerificationResendCount {
		return AuthResult{}, wrapError(CodeRateLimited, ErrRateLimited, &apple.Error{
			Op: "request Account two-factor code", Kind: apple.ErrService, StatusCode: 429, RetryAfter: minVerificationResendInterval,
		})
	}
	var waitUntil time.Time
	if !flow.lastCodeRequestedAt.IsZero() {
		waitUntil = flow.lastCodeRequestedAt.Add(minVerificationResendInterval)
	}
	if flow.session.Verification != nil && flow.session.Verification.RequestAfter.After(waitUntil) {
		waitUntil = flow.session.Verification.RequestAfter
	}
	if waitUntil.After(now) {
		return AuthResult{}, wrapError(CodeRateLimited, ErrRateLimited, &apple.Error{
			Op: "request Account two-factor code", Kind: apple.ErrService, StatusCode: 429, RetryAfter: waitUntil.Sub(now),
		})
	}
	if method != "device" && method != "sms" {
		return AuthResult{}, wrapError(CodeVerificationMethodUnavailable, ErrUpstream, nil)
	}
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return AuthResult{}, err
	}
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return AuthResult{}, err
	}
	appleCtx, method, err = s.webChallengeVerificationContext(appleCtx, flow.localCode, method, flow.session.Verification)
	if err != nil {
		return AuthResult{}, err
	}
	if method == "device" {
		phoneID = 0
	}
	if !sameIdentity(flow.identity, identityOf(account)) || !sameAccountProxy(account.Proxy, flow.proxy) {
		return AuthResult{}, wrapError(CodeAccountChanged, ErrAccountChanged, nil)
	}
	if !account.Enabled {
		return AuthResult{}, wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
	}
	web, webErr := s.repo.GetAppleWebSession(ctx, id)
	if webErr != nil && !errors.Is(webErr, store.ErrNotFound) {
		return AuthResult{}, webErr
	}
	if webErr == nil && !sameEmail(web.AppleID, flow.session.AppleID) {
		return AuthResult{}, wrapError(CodeAccountChanged, ErrAccountChanged, nil)
	}
	if _, err := selectVerification(flow.session.Verification, method, phoneID); err != nil {
		return AuthResult{}, err
	}
	client, ok := s.client.(interface {
		RequestAccountVerification(context.Context, apple.AccountSession, string, int64) (apple.AccountSession, error)
	})
	if !ok {
		return AuthResult{}, wrapError(CodeUpstreamError, ErrUpstream, nil)
	}
	updated, sendErr := client.RequestAccountVerification(appleCtx, flow.session, method, phoneID)
	requestedAt := s.now()
	// 仅在返回的 session 仍保留有效会话状态时替换，避免失败返回空结构体毁掉原有 challenge。
	if updated.AppleID != "" || updated.SCNT != "" || updated.SessionID != "" || updated.Verification != nil {
		flow.session = updated
	} else {
		updated = flow.session
	}
	flow.lastCodeRequestedAt = requestedAt
	flow.codeRequestCount++
	s.challengeMu.Lock()
	if current, ok := s.accountAuthChallenges[id]; ok && current.id == challengeID && current.owner == owner {
		s.accountAuthChallenges[id] = flow
	}
	s.challengeMu.Unlock()
	result := AuthResult{Status: StatusVerificationRequired, ChallengeID: flow.id, Verification: verificationInfo(updated.Verification), Session: SessionInfo{Status: StatusVerificationRequired, AppleID: updated.AppleID, Region: string(updated.Region), ExpiresAt: &flow.expires}}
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
