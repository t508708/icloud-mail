package applefamily

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"strings"
	"sync/atomic"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

var (
	ErrForwardTarget            = errors.New("FORWARD_TARGET_NOT_READY")
	ErrForwardPasswordRequired  = errors.New("FORWARD_PASSWORD_REQUIRED")
	ErrForwardUnconfirmed       = errors.New("FORWARD_SWITCH_UNCONFIRMED")
	ErrForwardReceiverForbidden = errors.New("forward receiver forbidden")
)

// ForwardingBackend shares the existing encrypted Web sessions and proxy path.
type ForwardingBackend interface {
	GetAccountSession(context.Context, int64) (hmesync.SessionInfo, error)
	StartAccountAuth(context.Context, int64, int64, string, string, apple.Region) (hmesync.AuthResult, error)
	LoadForwardingTargets(context.Context, int64) (string, []string, error)
	UpdateAccountForwardTo(context.Context, int64, string) error
	BeginReachableEmail(context.Context, int64, string, string) (apple.ReachableEmailPending, error)
	VerifyReachableEmail(context.Context, int64, apple.ReachableEmailPending, string) error
}

type forwardingRepository interface {
	GetMailReceiver(context.Context, int64) (store.MailReceiver, error)
	CreateForwardRoute(context.Context, store.ForwardRoute) (store.ForwardRoute, error)
	FailReachableBegin(context.Context, int64, int64, string) (store.ForwardRoute, error)
	GetForwardRoute(context.Context, int64, int64) (store.ForwardRoute, error)
	ListForwardRoutes(context.Context, int64) ([]store.ForwardRoute, error)
	UpdateForwardRoute(context.Context, store.ForwardRoute) (store.ForwardRoute, error)
	ActivateForwardRoute(context.Context, int64, int64, string, *int64, time.Time) (store.ForwardRoute, error)
	GetHMEForwardingSnapshot(context.Context, int64, string) (store.HMEForwardingSnapshot, error)
	SaveHMEForwardingSnapshot(context.Context, store.HMEForwardingSnapshot) error
}

type forwardingFlow struct {
	account     domain.Account
	adminID     int64
	route       store.ForwardRoute
	challengeID string
	passwordBox string
	pending     apple.ReachableEmailPending
	expires     time.Time
	attempts    int
	verifying   atomic.Bool
	timer       *time.Timer
}

func (f *forwardingFlow) binding() string {
	return fmt.Sprintf("forwarding/%d/%d/%d/%s", f.account.ID, f.adminID, f.route.ID, f.challengeID)
}

func (f *forwardingFlow) dispose() {
	if f.timer != nil {
		f.timer.Stop()
	}
	f.passwordBox = ""
	f.pending = apple.ReachableEmailPending{}
	f.challengeID = ""
}

// SetForwardingBackend is called before HTTP serving starts.
func (s *Service) SetForwardingBackend(backend ForwardingBackend) { s.forwarding = backend }

type ForwardingStatus struct {
	AccountEmail             string               `json:"account_email"`
	ICloudEmail              string               `json:"icloud_email,omitempty"`
	Receiver                 *store.MailReceiver  `json:"receiver"`
	ReceiveMode              string               `json:"receive_mode"`
	HMEForwardTo             string               `json:"hme_forward_to"`
	HMEAvailableTargets      []string             `json:"hme_available_targets"`
	HMEForwardingKnown       bool                 `json:"hme_targets_known"`
	HMEForwardingComplete    bool                 `json:"hme_targets_complete"`
	HMEForwardingSource      string               `json:"hme_source"`
	HMEForwardingRefreshedAt *time.Time           `json:"hme_refreshed_at,omitempty"`
	Routes                   []store.ForwardRoute `json:"routes"`
}

type ReachableBeginInput struct {
	TargetEmail string
	Password    []byte
	ReceiverID  *int64
}

type ReachableResult struct {
	Status       string                       `json:"status"`
	ChallengeID  string                       `json:"challenge_id,omitempty"`
	Verification *hmesync.WebVerificationInfo `json:"verification,omitempty"`
	Route        store.ForwardRoute           `json:"route"`
}

type ForwardSwitchInput struct {
	RouteID           int64
	TargetEmail       string
	ReceiverID        *int64
	DrainMinutes      int
	AuthorizeReceiver func(ctx context.Context, currentAccountReceiverID *int64, targetReceiverID *int64) error
}

func normalizeForwardEmail(raw string) (string, error) {
	value := domain.NormalizeEmail(raw)
	parsed, err := mail.ParseAddress(value)
	if err != nil || parsed.Address != value || len(value) > 254 || strings.ContainsAny(value, "\r\n") {
		return "", ErrForwardTarget
	}
	return value, nil
}

func includesForwardTarget(targets []string, email string) bool {
	for _, target := range targets {
		if strings.EqualFold(strings.TrimSpace(target), email) {
			return true
		}
	}
	return false
}

func transientReachableError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var upstream *apple.Error
	if errors.As(err, &upstream) {
		return upstream.StatusCode == 408 || upstream.StatusCode >= 500 || upstream.StatusCode == 0 && errors.Is(err, apple.ErrService)
	}
	var transport net.Error
	return errors.As(err, &transport)
}

func (s *Service) clearForwardingFlowLocked(accountID int64) {
	if flow := s.forwardFlows[accountID]; flow != nil {
		delete(s.forwardFlows, accountID)
		flow.dispose()
	}
}

func (s *Service) keepForwardingFlow(flow *forwardingFlow) error {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	if s.closed {
		flow.dispose()
		return ErrChallengeExpired
	}
	if current := s.forwardFlows[flow.account.ID]; current != nil && current.verifying.Load() {
		return hmesync.ErrRateLimited
	}
	if s.forwardFlows[flow.account.ID] == nil && !s.challengeCapacityLocked() {
		flow.dispose()
		return ErrNativeAuthBusy
	}
	if s.forwardFlows == nil {
		s.forwardFlows = make(map[int64]*forwardingFlow)
	}
	s.clearForwardingFlowLocked(flow.account.ID)
	s.forwardFlows[flow.account.ID] = flow
	accountID := flow.account.ID
	flow.timer = time.AfterFunc(max(time.Until(flow.expires), time.Millisecond), func() {
		_ = s.withAccountLock(s.coordinator.ctx, accountID, func() error {
			s.challengeMu.Lock()
			defer s.challengeMu.Unlock()
			if s.forwardFlows[accountID] == flow {
				s.clearForwardingFlowLocked(accountID)
			}
			return nil
		})
	})
	return nil
}

func (s *Service) forwardingAccount(ctx context.Context, accountID int64) (domain.Account, forwardingRepository, error) {
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return account, nil, err
	}
	if !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return account, nil, ErrAccountUnavailable
	}
	repo, ok := s.repo.(forwardingRepository)
	if !ok || s.forwarding == nil {
		return account, nil, ErrAuthRequired
	}
	return account, repo, nil
}

func (s *Service) GetForwardingStatus(ctx context.Context, accountID int64) (result ForwardingStatus, err error) {
	var account domain.Account
	err = s.withAccountLock(ctx, accountID, func() error {
		var err error
		account, err = s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		if !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
			return ErrAccountUnavailable
		}
		repo, ok := s.repo.(forwardingRepository)
		if !ok {
			return ErrAuthRequired
		}
		result.ReceiveMode = domain.NormalizeReceiveMode(account.ReceiveMode)
		result.Routes, err = repo.ListForwardRoutes(ctx, accountID)
		if err != nil {
			return err
		}
		if result.Routes == nil {
			result.Routes = []store.ForwardRoute{}
		}
		if account.ReceiverID != nil {
			receiver, err := repo.GetMailReceiver(ctx, *account.ReceiverID)
			if err != nil {
				return err
			}
			receiver.PasswordCiphertext = ""
			result.Receiver = &receiver
		}
		result.HMEAvailableTargets = []string{}
		snapshot, err := repo.GetHMEForwardingSnapshot(ctx, accountID, store.HMEForwardingIdentityDigest(account))
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err == nil {
			result.HMEForwardTo = snapshot.SelectedForwardTo
			result.HMEAvailableTargets = snapshot.ForwardToEmails
			result.HMEForwardingKnown = snapshot.Known
			result.HMEForwardingComplete = snapshot.Complete
			result.HMEForwardingSource = snapshot.Source
			result.HMEForwardingRefreshedAt = timePointer(snapshot.RefreshedAt)
		}
		return nil
	})
	if err == nil {
		result.AccountEmail = domain.NormalizeEmail(account.Email)
		email, probeErr := s.resolveAccountICloudEmailForHME(ctx, account, result.HMEAvailableTargets)
		if isFatalSetupAccountIdentityError(probeErr) {
			return ForwardingStatus{}, probeErr
		}
		result.ICloudEmail = email
	}
	return
}

func (s *Service) checkedForwardReceiver(ctx context.Context, repo forwardingRepository, accountID int64, receiverID *int64) error {
	if receiverID == nil {
		return nil
	}
	if *receiverID < 1 {
		return ErrForwardTarget
	}
	receiver, err := repo.GetMailReceiver(ctx, *receiverID)
	if err != nil {
		return err
	}
	if !receiver.Enabled {
		return ErrForwardTarget
	}
	// Ownership is checked again by the binding transaction.
	if receiver.OwnerAccountID != nil && *receiver.OwnerAccountID != accountID {
		return store.ErrReceiverInUse
	}
	return nil
}

// Call with the account lock held. A timer or lease handoff may have
// discarded this flow while Apple was processing the request.
func (s *Service) reachableRoute(ctx context.Context, repo forwardingRepository, flow *forwardingFlow) (store.ForwardRoute, error) {
	if err := s.checkFamilyAccount(ctx, flow.account); err != nil {
		return store.ForwardRoute{}, err
	}
	expected := flow.route
	route, err := repo.GetForwardRoute(ctx, flow.account.ID, expected.ID)
	if err != nil {
		return store.ForwardRoute{}, err
	}
	sameReceiver := route.ReceiverID == nil && expected.ReceiverID == nil ||
		route.ReceiverID != nil && expected.ReceiverID != nil && *route.ReceiverID == *expected.ReceiverID
	if route.State != store.ForwardRouteVerifying || route.TargetEmail != expected.TargetEmail || !sameReceiver {
		return store.ForwardRoute{}, ErrForwardTarget
	}
	if err := s.checkedForwardReceiver(ctx, repo, flow.account.ID, route.ReceiverID); err != nil {
		return store.ForwardRoute{}, err
	}
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	if s.forwardFlows[flow.account.ID] != flow || !s.now().Before(flow.expires) {
		return store.ForwardRoute{}, ErrChallengeExpired
	}
	return route, nil
}

func (s *Service) discardReachableFlow(flow *forwardingFlow) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	if s.forwardFlows[flow.account.ID] == flow {
		s.clearForwardingFlowLocked(flow.account.ID)
	}
}

func (s *Service) failReachableBegin(ctx context.Context, repo forwardingRepository, flow *forwardingFlow) (store.ForwardRoute, error) {
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	saved, err := repo.FailReachableBegin(persistCtx, flow.account.ID, flow.route.ID, flow.route.TargetEmail)
	clearErr := s.withAccountLock(persistCtx, flow.account.ID, func() error {
		s.discardReachableFlow(flow)
		return nil
	})
	return saved, errors.Join(err, clearErr)
}

// The code permit serializes submissions, but the backend acquires the account lock itself.
func (s *Service) sendReachableCode(ctx context.Context, repo forwardingRepository, flow *forwardingFlow, password []byte) (ReachableResult, error) {
	id, target := flow.account.ID, flow.route.TargetEmail
	pending, err := s.forwarding.BeginReachableEmail(ctx, id, target, string(password))
	if err != nil {
		return ReachableResult{}, err
	}
	if !strings.EqualFold(pending.Address, target) {
		return ReachableResult{}, ErrForwardTarget
	}
	var result ReachableResult
	err = s.withAccountLock(ctx, id, func() error {
		route, err := s.reachableRoute(ctx, repo, flow)
		if err != nil {
			return err
		}
		if flow.challengeID != "" || flow.pending.Address != "" {
			return ErrChallengeExpired
		}
		flow.pending = pending
		result = ReachableResult{Status: "verification_code_sent", Route: route}
		return nil
	})
	return result, err
}

func (s *Service) loadSavedAutoLoginPassword(ctx context.Context, accountID, adminID int64) ([]byte, error) {
	password, _, err := s.loadInteractiveSavedPassword(ctx, accountID, adminID)
	if errors.Is(err, ErrSavedPasswordUnavailable) || (err == nil && len(password) == 0) {
		return nil, ErrForwardPasswordRequired
	}
	return password, err
}

func (s *Service) BeginReachableEmail(ctx context.Context, accountID, adminID int64, input ReachableBeginInput) (result ReachableResult, err error) {
	defer func() { clear(input.Password) }()
	if adminID < 1 || len(input.Password) > 1024 {
		return result, ErrForwardTarget
	}
	target, err := normalizeForwardEmail(input.TargetEmail)
	if err != nil {
		return result, err
	}
	localReady, _ := s.LocalDeviceReady(ctx, accountID)
	if localReady && s.runtimeManaged() {
		_ = s.PrepareRuntimeAccount(ctx, accountID)
	}
	err = s.WithCodePermit(ctx, accountID, func(ctx context.Context) (beginErr error) {
		var account domain.Account
		var repo forwardingRepository
		var flow *forwardingFlow
		if err := s.withAccountLock(ctx, accountID, func() error {
			var err error
			account, repo, err = s.forwardingAccount(ctx, accountID)
			if err != nil {
				return err
			}
			if err := s.checkedForwardReceiver(ctx, repo, accountID, input.ReceiverID); err != nil {
				return err
			}
			if len(input.Password) == 0 {
				input.Password, err = s.loadSavedAutoLoginPassword(ctx, accountID, adminID)
				if err != nil {
					return err
				}
				if len(input.Password) > 1024 {
					return ErrForwardTarget
				}
			}
			flow = &forwardingFlow{account: account, adminID: adminID, expires: s.now().Add(challengeTTL)}
			if err := s.keepForwardingFlow(flow); err != nil {
				return err
			}
			flow.route, err = repo.CreateForwardRoute(ctx, store.ForwardRoute{AccountID: accountID, TargetEmail: target, ReceiverID: input.ReceiverID, State: "verifying"})
			if err != nil {
				s.discardReachableFlow(flow)
				return err
			}
			result.Route = flow.route
			return nil
		}); err != nil {
			return err
		}
		defer func() {
			if beginErr == nil {
				return
			}
			if saved, saveErr := s.failReachableBegin(ctx, repo, flow); saveErr != nil {
				beginErr = errors.Join(beginErr, saveErr)
			} else {
				result.Route = saved
			}
		}()
		// Authentication may call the local-device coordinator, which takes the account lock.
		var auth hmesync.AuthResult
		info, sessionErr := s.forwarding.GetAccountSession(ctx, accountID)
		if sessionErr != nil && !errors.Is(sessionErr, store.ErrNotFound) && !errors.Is(sessionErr, hmesync.ErrSessionExpired) && !errors.Is(sessionErr, hmesync.ErrLoginRequired) {
			return sessionErr
		}
		if sessionErr != nil || info.Status != hmesync.StatusAuthenticated {
			region := apple.Region(info.Region)
			if region != apple.RegionGlobal && region != apple.RegionChina {
				region = apple.RegionGlobal
			}
			var authErr error
			if withOpts, ok := s.forwarding.(interface {
				StartAccountAuthWithOptions(context.Context, int64, int64, string, string, apple.Region, bool) (hmesync.AuthResult, error)
			}); ok && localReady {
				auth, authErr = withOpts.StartAccountAuthWithOptions(ctx, adminID, accountID, account.LoginID(), string(input.Password), region, true)
			} else {
				auth, authErr = s.forwarding.StartAccountAuth(ctx, adminID, accountID, account.LoginID(), string(input.Password), region)
			}
			if authErr != nil {
				return authErr
			}
			if auth.Status != hmesync.StatusAuthenticated && auth.Status != hmesync.StatusVerificationRequired {
				return ErrAuthRequired
			}
		}
		if err := s.withAccountLock(ctx, accountID, func() error {
			if _, err := s.reachableRoute(ctx, repo, flow); err != nil {
				return err
			}
			if auth.Status != hmesync.StatusVerificationRequired {
				return nil
			}
			if auth.ChallengeID == "" {
				return ErrChallengeExpired
			}
			flow.challengeID = auth.ChallengeID
			if auth.Session.ExpiresAt != nil && auth.Session.ExpiresAt.Before(flow.expires) {
				flow.expires = *auth.Session.ExpiresAt
				if !s.now().Before(flow.expires) {
					return ErrChallengeExpired
				}
				flow.timer.Reset(time.Until(flow.expires))
			}
			box, err := s.cipher.EncryptNativeChallengePassword(flow.binding(), input.Password)
			if err != nil {
				return err
			}
			flow.passwordBox = box
			result.Status, result.ChallengeID, result.Verification = "two_factor_required", flow.challengeID, auth.Verification
			return nil
		}); err != nil {
			return err
		}
		if auth.Status != hmesync.StatusVerificationRequired {
			sent, err := s.sendReachableCode(ctx, repo, flow, input.Password)
			if err != nil {
				return err
			}
			result = sent
		}
		return nil
	})
	return
}

// ResumeReachableAfterAuth continues only the flow owned by this login challenge.
// The encrypted password exists solely until the email verification is sent.
func (s *Service) ResumeReachableAfterAuth(ctx context.Context, accountID, adminID int64, challengeID string, auth any) (result any, err error) {
	result = auth
	err = s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		var flow *forwardingFlow
		var repo forwardingRepository
		var password []byte
		if err := s.withAccountLock(ctx, accountID, func() error {
			s.challengeMu.Lock()
			candidate := s.forwardFlows[accountID]
			s.challengeMu.Unlock()
			if candidate == nil || challengeID == "" || candidate.challengeID != challengeID {
				return nil
			}
			completed, ok := auth.(hmesync.AuthResult)
			if !ok || completed.Status != hmesync.StatusAuthenticated {
				return ErrAuthRequired
			}
			if candidate.adminID != adminID {
				return ErrChallengeExpired
			}
			var err error
			_, repo, err = s.forwardingAccount(ctx, accountID)
			if err != nil {
				return err
			}
			if _, err := s.reachableRoute(ctx, repo, candidate); err != nil {
				return err
			}
			password, err = s.cipher.DecryptNativeChallengePassword(candidate.binding(), candidate.passwordBox)
			candidate.passwordBox, candidate.challengeID = "", ""
			if err != nil {
				s.discardReachableFlow(candidate)
				return ErrChallengeExpired
			}
			flow = candidate
			return nil
		}); err != nil || flow == nil {
			return err
		}
		defer clear(password)
		sent, err := s.sendReachableCode(ctx, repo, flow, password)
		if err != nil {
			_, saveErr := s.failReachableBegin(ctx, repo, flow)
			return errors.Join(err, saveErr)
		}
		result = sent
		return nil
	})
	return
}

func reachableSessionExpired(err error) bool {
	return errors.Is(err, hmesync.ErrSessionExpired) || errors.Is(err, hmesync.ErrLoginRequired) ||
		errors.Is(err, hmesync.ErrAccountChanged) || errors.Is(err, hmesync.ErrAccountMismatch) ||
		errors.Is(err, apple.ErrInvalidSession)
}

func (s *Service) VerifyReachableEmail(ctx context.Context, accountID, adminID, routeID int64, code string) (result store.ForwardRoute, err error) {
	defer func() { code = "" }()
	if !validChallengeCode(code) {
		return result, apple.ErrTwoFactorCode
	}
	// Serialize only this challenge. Session checks and directory readback
	// must not hold the account-wide login permit.
	var repo forwardingRepository
	var flow *forwardingFlow
	var pending apple.ReachableEmailPending
	if err := s.withAccountLock(ctx, accountID, func() error {
		var err error
		_, repo, err = s.forwardingAccount(ctx, accountID)
		if err != nil {
			return err
		}
		s.challengeMu.Lock()
		flow = s.forwardFlows[accountID]
		s.challengeMu.Unlock()
		if flow == nil || flow.route.ID != routeID || flow.adminID != adminID || flow.attempts >= maxInvalidCodes || flow.pending.Address == "" {
			return ErrChallengeExpired
		}
		result, err = s.reachableRoute(ctx, repo, flow)
		if err != nil {
			return err
		}
		if !flow.verifying.CompareAndSwap(false, true) {
			return hmesync.ErrRateLimited
		}
		pending = flow.pending
		return nil
	}); err != nil {
		return result, err
	}
	defer flow.verifying.Store(false)
	info, sessionErr := s.forwarding.GetAccountSession(ctx, accountID)
	if sessionErr != nil && !errors.Is(sessionErr, store.ErrNotFound) && !reachableSessionExpired(sessionErr) {
		return result, sessionErr
	}
	verifyErr := ErrChallengeExpired
	if sessionErr == nil && info.Status == hmesync.StatusAuthenticated {
		verifyErr = s.forwarding.VerifyReachableEmail(ctx, accountID, pending, code)
		if reachableSessionExpired(verifyErr) {
			verifyErr = ErrChallengeExpired
		}
	}
	if verifyErr != nil && transientReachableError(verifyErr) {
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		_, targets, readErr := s.forwarding.LoadForwardingTargets(readCtx, accountID)
		cancel()
		if readErr == nil && includesForwardTarget(targets, result.TargetEmail) {
			verifyErr = nil
		}
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	err = s.withAccountLock(saveCtx, accountID, func() error {
		current, err := s.reachableRoute(saveCtx, repo, flow)
		if err != nil {
			return err
		}
		if flow.pending.Address != pending.Address || flow.pending.SessionBinding != pending.SessionBinding {
			return ErrChallengeExpired
		}
		if errors.Is(verifyErr, ErrChallengeExpired) {
			s.discardReachableFlow(flow)
			current.State, current.LastError = store.ForwardRouteFailed, "REACHABLE_CHALLENGE_EXPIRED"
			result, err = repo.UpdateForwardRoute(saveCtx, current)
			if err != nil {
				return errors.Join(ErrChallengeExpired, err)
			}
			return ErrChallengeExpired
		}
		if verifyErr != nil {
			flow.attempts++
			if flow.attempts >= maxInvalidCodes {
				s.discardReachableFlow(flow)
			}
			return verifyErr
		}
		now := s.now()
		current.State, current.VerifiedAt, current.LastError = "verified", &now, ""
		result, err = repo.UpdateForwardRoute(saveCtx, current)
		if err == nil {
			s.discardReachableFlow(flow)
		}
		return err
	})
	return
}

func (s *Service) SwitchForwardRoute(ctx context.Context, accountID int64, input ForwardSwitchInput) (result store.ForwardRoute, err error) {
	if input.RouteID < 1 || input.DrainMinutes < 0 || input.DrainMinutes > 1440 {
		return result, ErrForwardTarget
	}
	target, err := normalizeForwardEmail(input.TargetEmail)
	if err != nil {
		return result, err
	}
	if backend, ok := s.forwarding.(interface {
		EnsureHMEConnection(context.Context, int64, domain.HMEConnectionIntent) error
	}); ok {
		if err := backend.EnsureHMEConnection(ctx, accountID, domain.HMEIntentManage); err != nil {
			return result, err
		}
	}
	var (
		account domain.Account
		repo    forwardingRepository
	)
	err = s.withAccountLock(ctx, accountID, func() error {
		var lockErr error
		account, repo, lockErr = s.forwardingAccount(ctx, accountID)
		if lockErr != nil {
			return lockErr
		}
		if lockErr = s.checkedForwardReceiver(ctx, repo, accountID, input.ReceiverID); lockErr != nil {
			return lockErr
		}
		result, lockErr = repo.GetForwardRoute(ctx, accountID, input.RouteID)
		if lockErr != nil {
			return lockErr
		}
		if result.TargetEmail != target || result.VerifiedAt == nil || (result.State != "verified" && result.State != "switching" && result.State != "active") {
			return ErrForwardTarget
		}
		if input.ReceiverID == nil {
			input.ReceiverID = result.ReceiverID
		}
		if lockErr = s.checkedForwardReceiver(ctx, repo, accountID, input.ReceiverID); lockErr != nil {
			return lockErr
		}
		if input.AuthorizeReceiver != nil {
			if lockErr = input.AuthorizeReceiver(ctx, account.ReceiverID, input.ReceiverID); lockErr != nil {
				return lockErr
			}
		}
		return nil
	})
	if err != nil {
		return
	}
	// Release the non-reentrant account lock before calling s.forwarding,
	// because NativeHMEList / NativeHMEUpdateForwardTo acquire the same account
	// lock to persist ServiceDataURLs.
	previous, targets, err := s.forwarding.LoadForwardingTargets(ctx, accountID)
	if err != nil {
		return
	}
	if !includesForwardTarget(targets, target) {
		return result, ErrForwardTarget
	}
	alreadyActive := false
	err = s.withAccountLock(ctx, accountID, func() error {
		current, lockErr := s.repo.GetAccount(ctx, accountID)
		if lockErr != nil {
			return lockErr
		}
		if !sameNativeAccount(account, current) {
			return ErrChallengeExpired
		}
		latest, lockErr := repo.GetForwardRoute(ctx, accountID, input.RouteID)
		if lockErr != nil {
			return lockErr
		}
		if latest.TargetEmail != target || latest.VerifiedAt == nil || (latest.State != "verified" && latest.State != "switching" && latest.State != "active") {
			return ErrForwardTarget
		}
		result = latest
		if result.State == "active" && strings.EqualFold(previous, target) {
			alreadyActive = true
			return nil
		}
		if result.State != "switching" {
			result.State, result.PreviousTargetEmail = "switching", previous
			result, lockErr = repo.UpdateForwardRoute(ctx, result)
			if lockErr != nil {
				return lockErr
			}
		}
		return nil
	})
	if err != nil || alreadyActive {
		return
	}
	if !strings.EqualFold(previous, target) {
		if err = s.forwarding.UpdateAccountForwardTo(ctx, accountID, target); err != nil {
			return
		}
	}
	// UpdateAccountForwardTo already updates, reads back, and persists the snapshot;
	// avoid a second LoadForwardingTargets call that could overwrite it with a lagging value.
	err = s.withAccountLock(ctx, accountID, func() error {
		current, lockErr := s.repo.GetAccount(ctx, accountID)
		if lockErr != nil {
			return lockErr
		}
		if !sameNativeAccount(account, current) {
			return ErrChallengeExpired
		}
		minutes := input.DrainMinutes
		if minutes == 0 {
			minutes = 30
		}
		result, lockErr = repo.ActivateForwardRoute(ctx, accountID, input.RouteID, result.PreviousTargetEmail, input.ReceiverID, s.now().Add(time.Duration(minutes)*time.Minute))
		return lockErr
	})
	return
}
