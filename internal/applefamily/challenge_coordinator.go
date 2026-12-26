package applefamily

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/store"
)

var ErrLocalCodeUnavailable = errors.New("LOCAL_DEVICE_CODE_UNAVAILABLE")

func validChallengeCode(code string) bool {
	return len(code) == 6 && strings.Trim(code, "0123456789") == ""
}

type challengeRepository interface {
	SaveAuthChallenge(context.Context, store.AuthChallenge) error
	GetAuthChallenge(context.Context, string) (store.AuthChallenge, error)
	ListAuthChallenges(context.Context, string, int64, string, int) ([]store.AuthChallenge, error)
	ResolveAuthChallenge(context.Context, string, int64, string) error
}

type localSignInWindow struct {
	seq             uint64
	createdAt       time.Time
	expiresAt       time.Time
	ended           bool
	claimedAPSTxn   string
	expectedADSID   string
	expectedContext string
}

type challengeCoordinator struct {
	mu                    sync.Mutex
	ctx                   context.Context
	cancel                context.CancelFunc
	key                   [32]byte
	used                  map[[32]byte]time.Time
	permits               map[int64]*codePermit
	closed                bool
	webSubmit             func(context.Context, int64, int64, string, string, string, string, int) (any, error)
	webCode               func(context.Context, int64, int64, string, string, string, int) (any, error)
	handlers              map[string]challengeHandler
	signInWindows         map[int64]map[string]*localSignInWindow
	nextWindowSeq         uint64
	compensatedLocalAuths map[string]string
}

type challengeHandler struct {
	expires  time.Time
	validate func(context.Context) error
}

type codePermit struct {
	token chan struct{}
	users int
}

type codePermitContextKey struct{}
type codePermitContext struct {
	coordinator *challengeCoordinator
	accountID   int64
	active      *atomic.Bool
}

func newChallengeCoordinator() *challengeCoordinator {
	c := &challengeCoordinator{
		used:                  make(map[[32]byte]time.Time),
		permits:               make(map[int64]*codePermit),
		handlers:              make(map[string]challengeHandler),
		signInWindows:         make(map[int64]map[string]*localSignInWindow),
		compensatedLocalAuths: make(map[string]string),
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	if _, err := rand.Read(c.key[:]); err != nil {
		panic("initialize challenge coordinator")
	}
	return c
}

func (s *Service) WithCodePermit(ctx context.Context, accountID int64, operation func(context.Context) error) error {
	return s.withChallengePermit(ctx, accountID, false, operation)
}

func (s *Service) withChallengePermit(ctx context.Context, accountID int64, idleOnly bool, operation func(context.Context) error) error {
	c := s.coordinator
	if held, ok := ctx.Value(codePermitContextKey{}).(codePermitContext); !idleOnly && ok && held.coordinator == c && held.accountID == accountID && held.active != nil && held.active.Load() {
		return operation(ctx)
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrChallengeExpired
	}
	p := c.permits[accountID]
	if idleOnly && p != nil {
		c.mu.Unlock()
		return nil
	}
	if p == nil {
		p = &codePermit{token: make(chan struct{}, 1)}
		c.permits[accountID] = p
	}
	p.users++
	c.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.ctx, cancel)
	defer func() { stop(); cancel() }()
	defer func() {
		c.mu.Lock()
		p.users--
		if p.users == 0 {
			delete(c.permits, accountID)
		}
		c.mu.Unlock()
	}()
	select {
	case p.token <- struct{}{}:
		defer func() { <-p.token }()
	case <-ctx.Done():
		return ctx.Err()
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return ErrChallengeExpired
	}
	var active atomic.Bool
	active.Store(true)
	defer active.Store(false)
	return operation(context.WithValue(ctx, codePermitContextKey{}, codePermitContext{coordinator: c, accountID: accountID, active: &active}))
}

func (s *Service) closeCodeCoordinator() {
	c := s.coordinator
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.cancel()
	clear(c.key[:])
	clear(c.used)
	clear(c.handlers)
	clear(c.signInWindows)
	clear(c.compensatedLocalAuths)
}

func pruneSignInWindowsLocked(windows map[string]*localSignInWindow, now time.Time) {
	for id, win := range windows {
		if win == nil {
			delete(windows, id)
			continue
		}
		// A slow Authenticate may outlive the approval window. Keep its claim
		// until the caller ends the window and the challenge lifetime starts.
		if !win.ended && win.claimedAPSTxn != "" {
			continue
		}
		if !now.Before(win.expiresAt) {
			delete(windows, id)
		}
	}
}

// BeginLocalSignInWindow marks an in-flight local device sign-in initiation so
// an arriving APS cmd=100 prompt is recognized as self-initiated and eligible
// for automatic local approval while the sign-in request is still executing.
// Each challenge ID may claim one transaction while its window is open.
func (s *Service) BeginLocalSignInWindow(accountID int64, challengeID ...string) func() {
	var windowID string
	if len(challengeID) > 0 {
		windowID = strings.TrimSpace(challengeID[0])
	}
	return s.BeginLocalSignInWindowWithContext(accountID, windowID, "", "")
}

// BeginLocalSignInWindowWithContext registers a local sign-in window optionally
// bound to an expected ADSID and/or transaction context for deterministic matching.
func (s *Service) BeginLocalSignInWindowWithContext(accountID int64, windowID, expectedADSID, expectedContext string) func() {
	if s == nil || s.coordinator == nil || accountID < 1 {
		return func() {}
	}
	windowID = strings.TrimSpace(windowID)
	if windowID == "" {
		var raw [12]byte
		_, _ = rand.Read(raw[:])
		windowID = fmt.Sprintf("local-signin-%x", raw[:])
	}
	now := s.now()
	expires := now.Add(90 * time.Second)
	window := &localSignInWindow{
		createdAt:       now,
		expiresAt:       expires,
		expectedADSID:   strings.TrimSpace(expectedADSID),
		expectedContext: strings.TrimSpace(expectedContext),
	}
	c := s.coordinator
	c.mu.Lock()
	if !c.closed {
		if c.signInWindows == nil {
			c.signInWindows = make(map[int64]map[string]*localSignInWindow)
		}
		windows := c.signInWindows[accountID]
		if windows == nil {
			windows = make(map[string]*localSignInWindow)
			c.signInWindows[accountID] = windows
		}
		pruneSignInWindowsLocked(windows, now)
		if existing := windows[windowID]; existing != nil && existing.claimedAPSTxn != "" {
			c.mu.Unlock()
			return func() {}
		}
		c.nextWindowSeq++
		window.seq = c.nextWindowSeq
		// Replacing an unused window makes its previous end callback harmless.
		windows[windowID] = window
	}
	c.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			endNow := s.now()
			c.mu.Lock()
			if windows := c.signInWindows[accountID]; windows != nil {
				if win := windows[windowID]; win == window {
					win.ended = true
					if win.claimedAPSTxn == "" {
						delete(windows, windowID)
					} else {
						// Keep the spent transaction so redelivery cannot claim another window.
						win.expiresAt = endNow.Add(challengeTTL)
					}
				}
				pruneSignInWindowsLocked(windows, endNow)
				if len(windows) == 0 {
					delete(c.signInWindows, accountID)
				}
			}
			c.mu.Unlock()
		})
	}
}

func (s *Service) claimLocalSignInApprovalForNotice(accountID int64, notice applenative.APSNotice) (challengeID string, duplicate bool) {
	if s == nil || s.coordinator == nil || accountID < 1 {
		return "", false
	}
	upstreamTxn := strings.TrimSpace(notice.Transaction)
	if upstreamTxn == "" {
		return "", false
	}
	noticeADSID := strings.TrimSpace(notice.ADSID)
	noticePrev := strings.TrimSpace(notice.Previous)
	c := s.coordinator
	c.mu.Lock()
	defer c.mu.Unlock()
	now := s.now()
	windows := c.signInWindows[accountID]
	pruneSignInWindowsLocked(windows, now)
	if len(windows) == 0 {
		delete(c.signInWindows, accountID)
		return "", false
	}
	for _, win := range windows {
		if win.claimedAPSTxn == upstreamTxn {
			return "", true
		}
	}
	type windowCandidate struct {
		id         string
		win        *localSignInWindow
		exactMatch bool
	}
	activeCount := 0
	var compatible []windowCandidate
	var exactMatches []windowCandidate
	for id, win := range windows {
		if win.ended || win.claimedAPSTxn != "" || !now.Before(win.expiresAt) {
			continue
		}
		activeCount++
		if win.expectedADSID != "" {
			if noticeADSID == "" || !strings.EqualFold(win.expectedADSID, noticeADSID) {
				continue
			}
		}
		exact := false
		if win.expectedContext != "" {
			if win.expectedContext != upstreamTxn && (noticePrev == "" || win.expectedContext != noticePrev) {
				continue
			}
			exact = true
		}
		cand := windowCandidate{id: id, win: win, exactMatch: exact}
		compatible = append(compatible, cand)
		if exact {
			exactMatches = append(exactMatches, cand)
		}
	}
	// 按最新创建序确定性收敛；并发多窗口无法通过事务上下文唯一归属时拒绝盲目自动批准，退回人工确认。
	if len(exactMatches) == 1 {
		exactMatches[0].win.claimedAPSTxn = upstreamTxn
		return exactMatches[0].id, false
	}
	if len(exactMatches) > 1 {
		return "", false
	}
	if activeCount != 1 || len(compatible) != 1 {
		return "", false
	}
	chosen := compatible[0]
	chosen.win.claimedAPSTxn = upstreamTxn
	return chosen.id, false
}

func (s *Service) claimLocalAuthCompensation(localChallengeID, apsHandle string) bool {
	if s == nil || s.coordinator == nil || localChallengeID == "" || apsHandle == "" {
		return true
	}
	c := s.coordinator
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.compensatedLocalAuths == nil {
		c.compensatedLocalAuths = make(map[string]string)
	}
	if existing, ok := c.compensatedLocalAuths[localChallengeID]; ok {
		return existing == apsHandle
	}
	if len(c.compensatedLocalAuths) >= 2048 {
		clear(c.compensatedLocalAuths)
	}
	c.compensatedLocalAuths[localChallengeID] = apsHandle
	return true
}

func (s *Service) releaseLocalAuthCompensation(localChallengeID, apsHandle string) {
	if s == nil || s.coordinator == nil || localChallengeID == "" || apsHandle == "" {
		return
	}
	c := s.coordinator
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.compensatedLocalAuths[localChallengeID] == apsHandle {
		delete(c.compensatedLocalAuths, localChallengeID)
	}
}

func (s *Service) activeLocalSignInWindowIDs(accountID int64) []string {
	if s == nil || s.coordinator == nil || accountID < 1 {
		return nil
	}
	now := s.now()
	c := s.coordinator
	c.mu.Lock()
	defer c.mu.Unlock()
	windows := c.signInWindows[accountID]
	if len(windows) == 0 {
		return nil
	}
	pruneSignInWindowsLocked(windows, now)
	if len(windows) == 0 {
		delete(c.signInWindows, accountID)
		return nil
	}
	ids := make([]string, 0, len(windows))
	for id, win := range windows {
		if !win.ended && now.Before(win.expiresAt) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *Service) SetWebChallengeSubmitter(submit func(context.Context, int64, int64, string, string, string, string, int) (any, error)) {
	s.coordinator.mu.Lock()
	defer s.coordinator.mu.Unlock()
	s.coordinator.webSubmit = submit
}

func (s *Service) SetWebChallengeCodeRequester(request func(context.Context, int64, int64, string, string, string, int) (any, error)) {
	s.coordinator.mu.Lock()
	s.coordinator.webCode = request
	s.coordinator.mu.Unlock()
}

func (s *Service) BindChallengeHandler(id string, expires time.Time, validate func(context.Context) error) {
	s.coordinator.mu.Lock()
	defer s.coordinator.mu.Unlock()
	if !s.coordinator.closed {
		for key, handler := range s.coordinator.handlers {
			if !s.now().Before(handler.expires) {
				delete(s.coordinator.handlers, key)
			}
		}
		s.coordinator.handlers[id] = challengeHandler{expires: expires, validate: validate}
	}
}

func (s *Service) ResolveSystemChallenge(ctx context.Context, accountID int64, id, status string) error {
	repo, ok := s.repo.(challengeRepository)
	if !ok {
		return ErrChallengeExpired
	}
	row, err := repo.GetAuthChallenge(ctx, id)
	if err != nil {
		return err
	}
	if row.AccountID != accountID {
		return ErrChallengeExpired
	}
	if row.Status != "pending" {
		if row.Status == "consumed" && status == "consumed" {
			return s.closeLocalAuthApprovals(ctx, row)
		}
		return nil
	}
	if status != "consumed" && status != "failed" && status != "expired" {
		return ErrChallengeExpired
	}
	err = repo.ResolveAuthChallenge(ctx, id, row.InitiatorAdminID, status)
	if err == nil {
		s.coordinator.mu.Lock()
		delete(s.coordinator.handlers, id)
		s.coordinator.mu.Unlock()
		if status == "consumed" && isSystemInitiatedLocalAuth(row) {
			// Use the stored completion time, excluding commit and notification latency.
			resolved, readErr := repo.GetAuthChallenge(ctx, id)
			if readErr != nil {
				return readErr
			}
			err = s.closeLocalAuthApprovals(ctx, resolved)
		}
	}
	return err
}

func (s *Service) consumePublishedChallenge(ctx context.Context, accountID int64, id string) error {
	if repo, ok := s.repo.(challengeRepository); ok {
		_, err := repo.GetAuthChallenge(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return s.ResolveSystemChallenge(ctx, accountID, id, "consumed")
	}
	return nil
}

func (s *Service) validatePublishedChallenge(ctx context.Context, id string, adminID int64) error {
	if repo, ok := s.repo.(challengeRepository); ok {
		if _, err := repo.GetAuthChallenge(ctx, id); errors.Is(err, store.ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		_, _, err := s.registeredChallenge(ctx, id, adminID)
		return err
	}
	return nil
}

type challengeSummary struct {
	Verification      *NativeAuthResult `json:"verification,omitempty"`
	SelfInitiated     bool              `json:"self_initiated,omitempty"`
	LocalChallengeIDs []string          `json:"local_challenge_ids,omitempty"`
	SystemInitiated   bool              `json:"system_initiated"`
	LoginID           string            `json:"login_id,omitempty"`
	ProxyRevision     int64             `json:"proxy_revision"`
	AccountRevision   int64             `json:"account_revision"`
	Method            string            `json:"method,omitempty"`
	Handle            string            `json:"handle,omitempty"`
	DeviceName        string            `json:"device_name,omitempty"`
}

// RegisterSystemChallenge persists only public routing metadata, never secrets.
func (s *Service) RegisterSystemChallenge(ctx context.Context, id string, accountID, adminID int64, purpose, channel string, expires time.Time, deviceNames ...string) (store.AuthChallenge, error) {
	repo, ok := s.repo.(challengeRepository)
	if !ok {
		return store.AuthChallenge{}, ErrAccountUnavailable
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return store.AuthChallenge{}, err
	}
	if old, err := repo.GetAuthChallenge(ctx, id); err == nil {
		if old.AccountID != accountID || old.InitiatorAdminID != adminID || old.Purpose != purpose {
			return store.AuthChallenge{}, ErrChallengeExpired
		}
		return old, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return store.AuthChallenge{}, err
	}
	if channel == "" {
		channel = "unselected"
	}
	details := challengeSummary{SystemInitiated: true, LoginID: accountAppleLoginID(account), ProxyRevision: proxyRevision(account), AccountRevision: account.MailboxConfigVersion, Method: channel}
	if len(deviceNames) > 0 {
		details.DeviceName = deviceNames[0]
	}
	summary, _ := json.Marshal(details)
	row := store.AuthChallenge{ChallengeID: id, AccountID: accountID, Purpose: purpose, Channel: channel, Status: "pending", SessionRevision: s.now().UnixNano(), InitiatorAdminID: adminID, SummaryJSON: string(summary), ExpiresAt: expires, CreatedAt: s.now()}
	if r, ok := s.repo.(interface {
		GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	}); ok {
		generation, e := r.GetActiveDeviceGeneration(ctx, accountID)
		if e == nil {
			row.DeviceGeneration = generation.GenerationNo
		} else if !errors.Is(e, store.ErrNotFound) {
			return row, e
		}
	}
	if purpose == "device_onboard" {
		if r, ok := s.repo.(interface {
			GetLatestDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
		}); ok {
			generation, e := r.GetLatestDeviceGeneration(ctx, accountID)
			if e != nil {
				return row, e
			}
			row.DeviceGeneration = generation.GenerationNo
		}
	}
	if r, ok := s.repo.(interface {
		GetAccountLease(context.Context, int64) (store.AccountRuntimeLease, error)
	}); ok {
		lease, e := r.GetAccountLease(ctx, accountID)
		if e == nil {
			if lease.Draining || !lease.ClosedAckAt.IsZero() || !lease.LeaseUntil.After(s.now()) {
				return row, ErrChallengeExpired
			}
			row.OwnerEpoch = lease.OwnerEpoch
		} else if !errors.Is(e, store.ErrNotFound) {
			return row, e
		}
	}
	if err := repo.SaveAuthChallenge(ctx, row); err != nil {
		return row, err
	}
	return row, nil
}

func (s *Service) registeredChallenge(ctx context.Context, id string, adminID int64) (store.AuthChallenge, challengeSummary, error) {
	repo, ok := s.repo.(challengeRepository)
	if !ok {
		return store.AuthChallenge{}, challengeSummary{}, ErrChallengeExpired
	}
	row, err := repo.GetAuthChallenge(ctx, id)
	if err != nil {
		return row, challengeSummary{}, err
	}
	var summary challengeSummary
	if row.Status != "pending" || adminID > 0 && row.InitiatorAdminID != adminID {
		return row, summary, ErrChallengeExpired
	}
	if json.Unmarshal([]byte(row.SummaryJSON), &summary) != nil || !s.now().Before(row.ExpiresAt) {
		return row, summary, s.staleChallenge(ctx, row)
	}
	batch, _ := ctx.Value(challengeAccountsKey{}).(map[int64]store.ChallengeAccount)
	data, found := batch[row.AccountID]
	account := data.Account
	if !found {
		account, err = s.repo.GetAccount(ctx, row.AccountID)
		if err != nil {
			return row, summary, err
		}
	}
	isApproval := row.Purpose == "aps_approval" || row.Purpose == "circle_pairing"
	if summary.LoginID != accountAppleLoginID(account) || summary.ProxyRevision != proxyRevision(account) ||
		(!isApproval && summary.AccountRevision != account.MailboxConfigVersion) {
		return row, summary, s.staleChallenge(ctx, row)
	}
	if repo, ok := s.repo.(interface {
		GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
		GetLatestDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	}); ok {
		var generation store.DeviceGeneration
		var err error
		if row.Purpose == "aps_approval" || row.Purpose == "circle_pairing" {
			generation.GenerationNo, err = s.approvalGeneration(ctx, row.AccountID)
			if generation.GenerationNo > 0 {
				generation.Status = "active"
			}
		} else if row.Purpose == "device_onboard" {
			generation, err = repo.GetLatestDeviceGeneration(ctx, row.AccountID)
		} else {
			generation, err = repo.GetActiveDeviceGeneration(ctx, row.AccountID)
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return row, summary, err
		}
		if row.DeviceGeneration != generation.GenerationNo || (generation.GenerationNo > 0 && generation.Status != "active" && generation.Status != "candidate") {
			return row, summary, s.staleChallenge(ctx, row)
		}
	}
	if row.OwnerEpoch > 0 {
		if r, ok := s.repo.(interface {
			GetAccountLease(context.Context, int64) (store.AccountRuntimeLease, error)
		}); ok {
			lease, e := r.GetAccountLease(ctx, row.AccountID)
			if e == nil && (lease.OwnerEpoch != row.OwnerEpoch || lease.Draining || !lease.LeaseUntil.After(s.now()) || !lease.ClosedAckAt.IsZero()) {
				return row, summary, s.staleChallenge(ctx, row)
			}
			if errors.Is(e, store.ErrNotFound) {
				return row, summary, s.staleChallenge(ctx, row)
			}
			if e != nil {
				return row, summary, e
			}
		}
	}
	return row, summary, nil
}

// RecordSubmittedCode keeps only a short-lived keyed digest, including manual codes.
func (s *Service) RecordSubmittedCode(ctx context.Context, accountID int64, code string) error {
	_, err := s.ReserveSubmittedCode(ctx, accountID, code)
	return err
}

// ReserveSubmittedCode atomically checks and records a verification code within
// the replay window, returning used=true when the same code was already submitted.
func (s *Service) ReserveSubmittedCode(ctx context.Context, accountID int64, code string) (bool, error) {
	if !validChallengeCode(code) {
		return false, applenative.ErrVerificationCode
	}
	generation := 0
	if repo, ok := s.repo.(interface {
		GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
		GetLatestDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	}); ok {
		row, err := repo.GetActiveDeviceGeneration(ctx, accountID)
		if errors.Is(err, store.ErrNotFound) {
			row, err = repo.GetLatestDeviceGeneration(ctx, accountID)
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
		generation = row.GenerationNo
	}
	return s.reserveCode(accountID, generation, code)
}

func (s *Service) reserveCode(accountID int64, generation int, code string) (bool, error) {
	c := s.coordinator
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false, ErrChallengeExpired
	}
	now := s.now()
	for digest, until := range c.used {
		if !now.Before(until) {
			delete(c.used, digest)
		}
	}
	mac := hmac.New(sha256.New, c.key[:])
	fmt.Fprintf(mac, "%d|%d|%s", accountID, generation, code)
	var digest [32]byte
	copy(digest[:], mac.Sum(nil))
	window := s.cfg.CodeReplayWindow
	if window <= 0 {
		window = 90 * time.Second
	}
	_, used := c.used[digest]
	if !used {
		c.used[digest] = now.Add(window)
	}
	return used, nil
}

// WaitLocalCode reserves a fresh code before returning it to the submitting flow.
func (s *Service) WaitLocalCode(ctx context.Context, accountID int64, id string, sessionRevision, ownerEpoch int64) (string, error) {
	for {
		row, summary, err := s.registeredChallenge(ctx, id, 0)
		if err != nil {
			return "", err
		}
		if row.AccountID != accountID || !summary.SystemInitiated || row.SessionRevision != sessionRevision || row.OwnerEpoch != ownerEpoch || row.SessionRevision <= 0 || row.OwnerEpoch <= 0 || row.Purpose == "aps_approval" || row.Purpose == "circle_pairing" {
			return "", ErrLocalCodeUnavailable
		}
		if row.Channel == "sms" {
			return "", ErrLocalCodeUnavailable
		}
		if err := s.validateLiveChallenge(ctx, row); err != nil {
			return "", err
		}
		result, err := s.GenerateTrustedDeviceCode(ctx, accountID)
		code := result.Code
		if err == nil && validChallengeCode(code) {
			s.recordInternalDeviceAudit(ctx, accountID, 0, "apple_device_code", "success", "source=local_code_coordinator")
		}
		if err != nil {
			return "", err
		}
		if !validChallengeCode(code) {
			return "", applenative.ErrVerificationCode
		}
		if _, _, err = s.registeredChallenge(ctx, id, 0); err != nil {
			return "", err
		}
		if err = s.validateLiveChallenge(ctx, row); err != nil {
			return "", err
		}
		used, err := s.reserveCode(accountID, row.DeviceGeneration, code)
		if err != nil {
			return "", err
		}
		if !used {
			return code, nil
		}
		code = ""
		interval := s.cfg.LocalCodePollInterval
		if interval <= 0 {
			interval = 2 * time.Second
		}
		delay := min(interval, row.ExpiresAt.Sub(s.now()))
		if delay <= 0 {
			return "", ErrChallengeExpired
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *Service) validateLiveChallenge(ctx context.Context, row store.AuthChallenge) error {
	err := s.checkLiveChallenge(ctx, row)
	if errors.Is(err, ErrChallengeExpired) || errors.Is(err, store.ErrNativeAccountChanged) {
		return s.staleChallenge(ctx, row)
	}
	return err
}

func (s *Service) checkLiveChallenge(ctx context.Context, row store.AuthChallenge) error {
	switch row.Purpose {
	case "native_login", "device_onboard":
		return s.withAccountLock(ctx, row.AccountID, func() error {
			ch, err := s.checkedChallenge(ctx, row.AccountID, row.InitiatorAdminID, row.ChallengeID)
			if err != nil {
				return err
			}
			defer s.releaseNativeChallenge(ch)
			if ch.authCompleted != nil {
				return ErrLocalCodeUnavailable
			}
			return ch.validateMethod(applenative.MethodTrustedDevice, 0)
		})
	case "store_login":
		return s.withAccountLock(ctx, row.AccountID, func() error {
			ch, err := s.borrowStoreChallenge(row.AccountID, row.InitiatorAdminID, row.ChallengeID)
			if err != nil {
				return err
			}
			defer s.releaseStoreChallenge(ch)
			if !s.now().Before(ch.expires) {
				return ErrChallengeExpired
			}
			return s.checkStoreCredentials(ctx, ch)
		})
	case "family_member_add":
		return s.validateMemberAddChallenge(ctx, row.AccountID, row.InitiatorAdminID, row.ChallengeID)
	case "account_web", "icloud_web":
		s.coordinator.mu.Lock()
		handler := s.coordinator.handlers[row.ChallengeID]
		s.coordinator.mu.Unlock()
		if handler.validate == nil || !s.now().Before(handler.expires) {
			return ErrChallengeExpired
		}
		return handler.validate(ctx)
	default:
		return ErrLocalCodeUnavailable
	}
}

type ChallengeView struct {
	ChallengeID      string         `json:"challenge_id"`
	AccountID        int64          `json:"account_id"`
	AccountName      string         `json:"account_name"`
	AppleLoginID     string         `json:"apple_login_id"`
	Purpose          string         `json:"purpose"`
	Channel          string         `json:"channel"`
	Status           string         `json:"status"`
	SessionRevision  int64          `json:"session_revision"`
	DeviceGeneration int            `json:"device_generation"`
	OwnerEpoch       int64          `json:"owner_epoch"`
	InitiatorAdminID int64          `json:"initiator_admin_id"`
	ResolverAdminID  int64          `json:"resolver_admin_id,omitempty"`
	Summary          map[string]any `json:"summary"`
	ResolvedAt       *time.Time     `json:"resolved_at"`
	CanUseLocalCode  bool           `json:"can_use_local_code"`
	ExpiresAt        time.Time      `json:"expires_at"`
	CreatedAt        time.Time      `json:"created_at"`
}

func (s *Service) ListChallengesScoped(ctx context.Context, status string, accountID int64, purpose string, limit int, ids []int64, exclude bool) ([]ChallengeView, error) {
	repo, ok := s.repo.(challengeRepository)
	if !ok {
		return nil, ErrAccountUnavailable
	}
	scoped, hasScope := s.repo.(interface {
		ListAuthChallengesScoped(context.Context, string, int64, string, int, []int64, bool) ([]store.AuthChallenge, error)
	})
	if !hasScope && (len(ids) != 0 || !exclude) {
		return nil, ErrAccountUnavailable
	}
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 1000)
	seen := make(map[string]bool)
	result := make([]ChallengeView, 0)
	for {
		var rows []store.AuthChallenge
		var err error
		if hasScope {
			rows, err = scoped.ListAuthChallengesScoped(ctx, status, accountID, purpose, limit, ids, exclude)
		} else {
			rows, err = repo.ListAuthChallenges(ctx, status, accountID, purpose, limit)
		}
		if err != nil {
			return nil, err
		}
		// Retiring pending rows shifts later rows forward. Re-read the same
		// window and only reconcile challenges we haven't visited yet.
		full := len(rows) == limit
		fresh := rows[:0]
		for _, row := range rows {
			if !seen[row.ChallengeID] {
				seen[row.ChallengeID] = true
				fresh = append(fresh, row)
			}
		}
		if len(fresh) == 0 {
			return result, nil
		}
		views, err := s.challengeViews(ctx, repo, status, fresh)
		if err != nil {
			return nil, err
		}
		result = append(result, views...)
		if len(result) >= limit {
			return result[:limit], nil
		}
		if status != "pending" || !full {
			return result, nil
		}
	}
}

type challengeAccountsKey struct{}

func (s *Service) challengeAccounts(ctx context.Context, rows []store.AuthChallenge) (map[int64]store.ChallengeAccount, error) {
	accounts := make(map[int64]store.ChallengeAccount)
	var ids []int64
	for _, row := range rows {
		if _, seen := accounts[row.AccountID]; !seen {
			ids = append(ids, row.AccountID)
			accounts[row.AccountID] = store.ChallengeAccount{}
		}
	}
	if repo, ok := s.repo.(interface {
		ChallengeAccounts(context.Context, []int64) (map[int64]store.ChallengeAccount, error)
	}); ok {
		return repo.ChallengeAccounts(ctx, ids)
	}
	for _, id := range ids {
		account, err := s.repo.GetAccount(ctx, id)
		if err != nil {
			return nil, err
		}
		data := store.ChallengeAccount{Account: account}
		if s.sidecar != nil {
			data.APS, _ = s.repo.GetAppleAPSDevice(ctx, id)
		}
		accounts[id] = data
	}
	return accounts, nil
}

func addVerificationFields(fields map[string]any, v *NativeAuthResult) {
	fields["method"] = v.Method
	fields["selected_phone_id"] = v.SelectedPhoneID
	fields["trusted_phones"] = v.TrustedPhones
	fields["request_after"] = v.RequestAfter
	fields["auto_verified"] = v.AutoVerified
	fields["verification_owner"] = v.VerificationOwner
	fields["local_code_eligible"] = v.LocalCodeEligible
	fields["trusted_device_count"] = v.TrustedDeviceCount
	fields["no_trusted_devices"] = v.NoTrustedDevices
	fields["trusted_device_names"] = v.TrustedDeviceNames
	fields["device_credentials_synced"] = v.DeviceCredentialsSynced
	if v.Status != "" {
		fields["status"] = v.Status
	}
	if v.Session != nil {
		fields["session"] = v.Session
	}
	if v.ChallengeID != "" {
		fields["challenge_id"] = v.ChallengeID
	}
	if v.ExpiresAt != nil {
		fields["expires_at"] = v.ExpiresAt
	}
	if v.PhoneDiscoveryDegraded {
		fields["phone_discovery_degraded"] = true
	}
	if v.DeviceSyncWarning != "" {
		fields["device_sync_warning"] = v.DeviceSyncWarning
	}
}

func (s *Service) challengeViews(ctx context.Context, repo challengeRepository, status string, rows []store.AuthChallenge) ([]ChallengeView, error) {
	accounts, err := s.challengeAccounts(ctx, rows)
	if err != nil {
		return nil, err
	}
	ctx = context.WithValue(ctx, challengeAccountsKey{}, accounts)
	result := make([]ChallengeView, 0, len(rows))
	for _, row := range rows {
		stale, e := s.reconcileApproval(ctx, row)
		live := false
		if e == nil && row.Status == "pending" && !isAPSApproval(row) {
			stale, live, e = s.reconcileSystemChallenge(ctx, row)
		}
		if e != nil {
			return nil, e
		} else if stale {
			var err error
			row, err = repo.GetAuthChallenge(ctx, row.ChallengeID)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if status != "" && row.Status != status {
				continue
			}
		}
		data, ok := accounts[row.AccountID]
		if !ok {
			return nil, store.ErrNotFound
		}
		account := data.Account
		view := ChallengeView{ChallengeID: row.ChallengeID, AccountID: row.AccountID, AccountName: account.Name, AppleLoginID: accountAppleLoginID(account), Purpose: row.Purpose, Channel: row.Channel, Status: row.Status, SessionRevision: row.SessionRevision, DeviceGeneration: row.DeviceGeneration, OwnerEpoch: row.OwnerEpoch, InitiatorAdminID: row.InitiatorAdminID, ResolverAdminID: row.ResolverAdminID, ExpiresAt: row.ExpiresAt, CreatedAt: row.CreatedAt}
		var summary challengeSummary
		_ = json.Unmarshal([]byte(row.SummaryJSON), &summary)
		view.Summary = map[string]any{"system_initiated": summary.SystemInitiated}
		if summary.Verification != nil {
			addVerificationFields(view.Summary, summary.Verification)
		}
		if summary.Method != "" {
			view.Summary["method"] = summary.Method
		}
		if summary.DeviceName != "" {
			view.Summary["device_name"] = summary.DeviceName
		}
		if !row.ResolvedAt.IsZero() {
			resolved := row.ResolvedAt
			view.ResolvedAt = &resolved
		}
		if !s.now().Before(row.ExpiresAt) && view.Status == "pending" {
			view.Status = "expired"
		}
		if live && view.Status == "pending" && row.OwnerEpoch > 0 && summary.SystemInitiated && row.Channel != "sms" && s.sidecar != nil {
			view.CanUseLocalCode = data.APS.DeviceRegistered && data.APS.CertNotAfter.After(s.now())
		}
		result = append(result, view)
	}
	return result, nil
}

type ChallengeSubmit struct {
	Code               string `json:"code"`
	UseLocalDeviceCode bool   `json:"use_local_device_code"`
	Method             string `json:"method"`
	PhoneID            int    `json:"phone_id"`
}

func (s *Service) SubmitChallenge(ctx context.Context, id string, adminID int64, input ChallengeSubmit) (any, error) {
	if repo, ok := s.repo.(challengeRepository); ok {
		row, err := repo.GetAuthChallenge(ctx, id)
		if err != nil {
			return nil, err
		}
		if row.Purpose == "family_member_add" {
			organizerID := s.memberAddOrganizer(row.AccountID, adminID, id)
			if organizerID == 0 {
				return nil, ErrChallengeExpired
			}
			var result any
			err := s.withFamilyOperationContext(ctx, organizerID, row.AccountID, func(ctx context.Context) error {
				var err error
				result, err = s.submitChallengeWithCodePermit(ctx, id, adminID, input)
				return err
			})
			return result, err
		}
	}
	return s.submitChallengeWithCodePermit(ctx, id, adminID, input)
}

func (s *Service) submitChallengeWithCodePermit(ctx context.Context, id string, adminID int64, input ChallengeSubmit) (any, error) {
	accountID, err := challengeAccountID(s, ctx, id)
	if err != nil {
		return nil, err
	}
	var result any
	err = s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		row, summary, err := s.registeredChallenge(ctx, id, adminID)
		if err != nil {
			return err
		}
		if row.Purpose == "aps_approval" || row.Purpose == "circle_pairing" {
			return ErrLocalCodeUnavailable
		}
		resumeOnboard := false
		if input.UseLocalDeviceCode {
			if input.Method == "sms" {
				return ErrLocalCodeUnavailable
			}
			input.Method = applenative.MethodTrustedDevice
			if row.Purpose == "device_onboard" {
				if err := s.withAccountLock(ctx, row.AccountID, func() error {
					ch, err := s.checkedChallenge(ctx, row.AccountID, row.InitiatorAdminID, id)
					if err != nil {
						return err
					}
					defer s.releaseNativeChallenge(ch)
					if ch.authCompleted == nil {
						return nil
					}
					session, err := s.repo.GetNativeSession(ctx, row.AccountID)
					if err != nil || session.Status != "authenticated" || session.SessionCiphertext != ch.authCiphertext {
						return ErrChallengeExpired
					}
					resumeOnboard = true
					return nil
				}); err != nil {
					return err
				}
			}
			if !resumeOnboard {
				input.Code, err = func() (string, error) {
					if summary.SystemInitiated && row.Channel != "sms" && row.SessionRevision > 0 && row.OwnerEpoch > 0 {
						if err := s.validateLiveChallenge(ctx, row); err != nil {
							return "", err
						}
						endWindow := s.BeginLocalSignInWindow(row.AccountID, id)
						defer endWindow()
					}
					return s.WaitLocalCode(ctx, row.AccountID, id, row.SessionRevision, row.OwnerEpoch)
				}()
				if err != nil {
					return err
				}
			}
		}
		defer func() { input.Code = "" }()
		if !resumeOnboard && !validChallengeCode(input.Code) {
			return applenative.ErrVerificationCode
		}
		switch row.Purpose {
		case "native_login", "device_onboard":
			var method *string
			var phone *int
			if input.Method != "" {
				method = &input.Method
				phone = &input.PhoneID
			}
			authRes, verifyErr := s.verifyNativeCode(ctx, row.AccountID, row.InitiatorAdminID, id, input.Code, method, phone)
			if verifyErr == nil && authRes.Status == "verification_required" && authRes.ChallengeID != "" {
				if row.Purpose == "device_onboard" {
					onboard := DeviceOnboardResult{
						Status:       "verification_required",
						ChallengeID:  authRes.ChallengeID,
						Verification: &authRes,
					}
					if acc, accErr := s.repo.GetAccount(ctx, row.AccountID); accErr == nil {
						onboard.Account = acc
					}
					result = onboard
				} else {
					result = authRes
				}
				return nil
			}
			result, err = authRes, verifyErr
			if err == nil && row.Purpose == "device_onboard" {
				result, err = s.finishDeviceOnboardWithWarning(ctx, row.AccountID, row.InitiatorAdminID, summary.DeviceName, authRes.MailboxBootstrapWarning, row.DeviceGeneration)
			}
		case "store_login":
			var method *string
			var phone *int
			if input.Method != "" {
				method, phone = &input.Method, &input.PhoneID
			}
			result, err = s.verifyStoreSessionWithMethod(ctx, row.AccountID, row.InitiatorAdminID, id, []byte(input.Code), method, phone, input.UseLocalDeviceCode)
		case "family_member_add":
			organizerID := s.memberAddOrganizer(row.AccountID, row.InitiatorAdminID, id)
			if organizerID == 0 {
				return ErrChallengeExpired
			}
			var method *string
			var phone *int
			if input.Method != "" {
				method, phone = &input.Method, &input.PhoneID
			}
			memberRes, verifyErr := s.verifyFamilyMemberAddSelected(ctx, organizerID, row.InitiatorAdminID, id, input.Code, method, phone)
			result, err = memberRes, verifyErr
			if err == nil && memberRes.Status == "two_factor_required" && memberRes.ChallengeID != "" {
				return nil
			}
		case "account_web", "icloud_web":
			s.coordinator.mu.Lock()
			submit := s.coordinator.webSubmit
			s.coordinator.mu.Unlock()
			if submit == nil {
				return ErrChallengeExpired
			}
			result, err = submit(ctx, row.InitiatorAdminID, row.AccountID, row.Purpose, id, input.Code, input.Method, input.PhoneID)
		default:
			return ErrChallengeExpired
		}
		if err != nil {
			return err
		}
		if err := s.ResolveSystemChallenge(ctx, row.AccountID, id, "consumed"); err != nil {
			return err
		}
		if row.Purpose == "device_onboard" {
			return s.withAccountLock(ctx, row.AccountID, func() error { s.removeChallenge(row.AccountID); return nil })
		}
		return nil
	})
	return result, err
}

func challengeAccountID(s *Service, ctx context.Context, id string) (int64, error) {
	repo, ok := s.repo.(challengeRepository)
	if !ok {
		return 0, ErrChallengeExpired
	}
	row, err := repo.GetAuthChallenge(ctx, id)
	if err != nil {
		return 0, err
	}
	if row.AccountID <= 0 {
		return 0, ErrChallengeExpired
	}
	return row.AccountID, nil
}

func (s *Service) DecideChallenge(ctx context.Context, id string, adminID int64, approve bool) (any, error) {
	row, summary, err := s.registeredChallenge(ctx, id, 0)
	if err != nil {
		if errors.Is(err, ErrChallengeExpired) && isAPSApproval(row) && row.Status == "pending" {
			if e := s.expireApprovalContext(ctx, row.AccountID, id, "binding_expired"); e != nil {
				return nil, e
			}
		}
		return nil, err
	}
	worker, _ := s.apsApproval(row.AccountID, adminID, summary.Handle)
	if worker == nil || worker.ownerEpoch != row.OwnerEpoch || worker.generation != row.DeviceGeneration {
		if _, e := s.reconcileApproval(ctx, row); e != nil {
			return nil, e
		}
		return nil, ErrAPSEventUnavailable
	}
	if err := s.approvalWorkerFence(ctx, worker); err != nil {
		if errors.Is(err, ErrAPSEventUnavailable) {
			if e := s.expireApprovalContext(ctx, row.AccountID, id, "worker_unavailable"); e != nil {
				return nil, e
			}
		}
		return nil, err
	}
	s.apsMu.Lock()
	for i := range worker.events {
		if worker.events[i].public.Transaction == summary.Handle {
			if worker.events[i].deciding {
				s.apsMu.Unlock()
				return nil, ErrAPSEventUnavailable
			}
			worker.events[i].deciding = true
		}
	}
	s.apsMu.Unlock()
	defer func() {
		s.apsMu.Lock()
		for i := range worker.events {
			if worker.events[i].public.Transaction == summary.Handle {
				worker.events[i].deciding = false
			}
		}
		s.apsMu.Unlock()
		if err != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
			defer cancel()
			_, _ = s.reconcileApproval(cleanupCtx, row)
		}
	}()
	var result any
	status := "denied"
	action := "deny"
	if approve {
		action = "approve"
	}
	if row.Purpose == "aps_approval" {
		err = s.respondAPSWithChallenge(ctx, row.AccountID, adminID, summary.Handle, action, true, &summary)
		if err != nil && apsCommitted(err) && !errors.Is(err, store.ErrNativeAccountChanged) && !errors.Is(err, ErrAPSEventUnavailable) {
			s.apsMu.Lock()
			if s.apsWorkers[row.AccountID] == worker && worker.ctx.Err() == nil {
				for i := range worker.events {
					if worker.events[i].public.Transaction == summary.Handle {
						worker.events[i].public.RespondedAction = action
						break
					}
				}
			}
			s.apsMu.Unlock()
			err = nil
		}
	} else if row.Purpose == "circle_pairing" {
		if approve {
			result, err = s.approveCirclePairing(ctx, row.AccountID, adminID, summary.Handle, true)
		} else {
			err = s.denyCircleChallenge(ctx, row.AccountID, summary.Handle)
		}
	} else {
		return nil, ErrAPSAction
	}
	if err != nil {
		if errors.Is(err, ErrAPSEventUnavailable) || errors.Is(err, ErrChallengeExpired) {
			if e := s.expireApprovalContext(ctx, row.AccountID, id, "decision_unavailable"); e != nil {
				return nil, e
			}
		}
		return nil, err
	}
	if approve {
		status = "approved"
	}
	repo, ok := s.repo.(challengeRepository)
	if !ok {
		return nil, ErrChallengeExpired
	}
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer stop()
	err = repo.ResolveAuthChallenge(finish, id, adminID, status)
	if err == nil && approve && row.Purpose == "aps_approval" && result == nil {
		resp := map[string]any{
			"status":            status,
			"resolver_admin_id": strconv.FormatInt(adminID, 10),
		}
		if codeRes, codeErr := s.GenerateTrustedDeviceCode(finish, row.AccountID); codeErr == nil && validChallengeCode(codeRes.Code) {
			resp["verification_code"] = codeRes.Code
			resp["expires_in"] = codeRes.ExpiresIn
			s.recordInternalDeviceAudit(finish, row.AccountID, adminID, "apple_device_code", "success", "source=aps_approval_decide")
		}
		result = resp
	}
	if result == nil {
		result = map[string]string{"status": status, "resolver_admin_id": strconv.FormatInt(adminID, 10)}
	}
	return result, err
}

func (s *Service) denyCircleChallenge(ctx context.Context, accountID int64, handle string) error {
	return s.withAccountLock(ctx, accountID, func() error {
		w, notice := s.apsApprovalWithMode(accountID, 0, handle, true)
		if w == nil || notice.Command != 700 || notice.CircleStep != 1 {
			return ErrAPSEventUnavailable
		}
		if err := s.approvalWorkerFence(ctx, w); err != nil {
			return err
		}
		s.apsMu.Lock()
		defer s.apsMu.Unlock()
		if s.apsWorkers[accountID] == w && w.ctx.Err() == nil {
			for i := range w.events {
				if w.events[i].public.Transaction == handle && w.events[i].notice.Command == 700 &&
					w.events[i].notice.CircleStep == 1 && apsPendingApproval(w.events[i], s.now()) {
					w.events[i].consumed = true
					w.events[i].public.RespondedAction = "deny"
					return nil
				}
			}
		}
		return ErrAPSEventUnavailable
	})
}

func (s *Service) recordApprovalChallenge(worker *apsWorker, event APSEvent) {
	repo, ok := s.repo.(challengeRepository)
	if !ok {
		return
	}
	purpose := "aps_approval"
	apsEvent := apsEvent{public: event, notice: applenative.APSNotice{Command: event.Command, CircleStep: event.CircleStep}}
	expires := event.ReceivedAt.Add(apsEventTTL(apsEvent))
	if event.Command == 700 && event.CircleStep == 1 {
		purpose = "circle_pairing"
	}
	ctx, cancel := context.WithTimeout(worker.ctx, 4*time.Second)
	defer cancel()
	account := worker.account
	if latest, err := s.repo.GetAccount(ctx, worker.account.ID); err == nil &&
		accountAppleLoginID(worker.account) == accountAppleLoginID(latest) &&
		proxyRevision(worker.account) == proxyRevision(latest) {
		account = latest
	}
	// Only the binding made at receipt can identify a local sign-in.
	summary, _ := json.Marshal(challengeSummary{LoginID: accountAppleLoginID(account), ProxyRevision: proxyRevision(account), AccountRevision: account.MailboxConfigVersion, Handle: event.Transaction, SelfInitiated: event.SelfInitiated, LocalChallengeIDs: filterPersistedLocalChallengeIDs(event.localChallengeIDs)})
	// External events are deliberately never marked system_initiated.
	row := store.AuthChallenge{ChallengeID: event.Transaction, AccountID: account.ID, Purpose: purpose, Channel: "aps", Status: "pending", InitiatorAdminID: worker.adminID, SummaryJSON: string(summary), ExpiresAt: expires, CreatedAt: event.ReceivedAt, OwnerEpoch: worker.ownerEpoch, DeviceGeneration: worker.generation}
	for attempt := 1; attempt <= 3; attempt++ {
		if ctx.Err() != nil || !s.now().Before(expires) || s.approvalWorkerFence(ctx, worker) != nil {
			return
		}
		if attempt > 1 {
			s.apsMu.Lock()
			live := false
			if s.apsWorkers[worker.account.ID] == worker {
				for _, current := range worker.events {
					if current.public.Transaction == event.Transaction && !current.consumed {
						live = true
						break
					}
				}
			}
			s.apsMu.Unlock()
			if !live {
				return
			}
		}
		attemptCtx, attemptCancel := context.WithTimeout(ctx, time.Second)
		err := repo.SaveAuthChallenge(attemptCtx, row)
		if err != nil {
			// A timed-out commit or duplicate delivery may already have saved this row.
			existing, readErr := repo.GetAuthChallenge(attemptCtx, row.ChallengeID)
			if readErr == nil && existing.AccountID == row.AccountID && existing.Purpose == row.Purpose && existing.OwnerEpoch == row.OwnerEpoch && existing.DeviceGeneration == row.DeviceGeneration && existing.SummaryJSON == row.SummaryJSON {
				err = nil
			}
		}
		attemptCancel()
		if err == nil {
			if _, e := s.reconcileApproval(ctx, row); e != nil {
				slog.Warn("APS_APPROVAL", "account_id", row.AccountID, "result", "error", "reason", "publication_reconcile_failed")
			}
			return
		}
		slog.Error("APS_APPROVAL_PERSIST_FAILED", "account_id", worker.account.ID, "attempt", attempt)
		if attempt < 3 {
			timer := time.NewTimer(time.Duration(attempt) * 100 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}
