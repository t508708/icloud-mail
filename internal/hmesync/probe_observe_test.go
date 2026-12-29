package hmesync

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type probeObserveRepo struct {
	Repository

	mu                      sync.Mutex
	account                 domain.Account
	claims                  int
	channelClaims           int
	pauses                  int
	channelPauses           int
	pacingThrottles         int
	observedAttempts        []time.Time
	observedChannelAttempts []struct {
		channel string
		at      time.Time
	}
	observedChannelCooldowns []struct {
		channel string
		until   time.Time
	}
	nextAliasID int64
	aliases     map[int64]domain.Alias
}

func (r *probeObserveRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.account.ID == id {
		return r.account, nil
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *probeObserveRepo) ClaimAppleCreationAttempt(context.Context, int64, time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.claims++
	return nil
}

func (r *probeObserveRepo) PauseAppleCreation(context.Context, int64, time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pauses++
	return nil
}

func (r *probeObserveRepo) ClaimAppleChannelCreationAttempt(context.Context, int64, string, time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.channelClaims++
	return nil
}

func (r *probeObserveRepo) PauseAppleChannelCreation(context.Context, int64, string, time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.channelPauses++
	return nil
}

func (r *probeObserveRepo) RecordAccountPacingThrottle(context.Context, int64, time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pacingThrottles++
	return nil
}

func (r *probeObserveRepo) ObserveAppleCreationAttempt(_ context.Context, _ int64, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observedAttempts = append(r.observedAttempts, at)
	return nil
}

func (r *probeObserveRepo) ObserveAppleChannelCreationAttempt(_ context.Context, _ int64, channel string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observedChannelAttempts = append(r.observedChannelAttempts, struct {
		channel string
		at      time.Time
	}{channel: channel, at: at})
	return nil
}

func (r *probeObserveRepo) RecordObservedAppleChannelCooldown(_ context.Context, _ int64, channel string, until time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observedChannelCooldowns = append(r.observedChannelCooldowns, struct {
		channel string
		until   time.Time
	}{channel: channel, until: until})
	return nil
}

func (r *probeObserveRepo) GetPendingAutoAliasConfirmationForChannel(context.Context, int64, string) (domain.PendingAliasAPIKey, error) {
	return domain.PendingAliasAPIKey{}, store.ErrNotFound
}

func (r *probeObserveRepo) CountAliasCreationOccupancy(context.Context, int64) (int, error) {
	return 0, nil
}

func (r *probeObserveRepo) CreateNativeAliasCandidate(_ context.Context, _ domain.Account, alias domain.Alias, _ string) (domain.Alias, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextAliasID++
	alias.ID = r.nextAliasID
	alias.LastSyncError = domain.AppleAliasConfirmationPending
	if r.aliases == nil {
		r.aliases = make(map[int64]domain.Alias)
	}
	r.aliases[alias.ID] = alias
	return alias, nil
}

func (r *probeObserveRepo) ConfirmNativeAliasCandidate(_ context.Context, _ domain.Account, id int64) (domain.Alias, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	alias := r.aliases[id]
	alias.Enabled = true
	alias.LastSyncError = ""
	r.aliases[id] = alias
	return alias, nil
}

func (r *probeObserveRepo) SaveAliasCreationCandidateDetail(context.Context, int64, int64, string, string) error {
	return nil
}

type probeObserveClient struct {
	AppleClient
	accountClient
	accountFn func(context.Context, apple.AccountSession, string, string) (apple.Alias, apple.AccountSession, error)
	webFn     func(context.Context, apple.Session, string, string) (apple.Alias, apple.Session, error)
}

func (c *probeObserveClient) CreateAccountAlias(ctx context.Context, sess apple.AccountSession, label, note string) (apple.Alias, apple.AccountSession, error) {
	if c.accountFn != nil {
		return c.accountFn(ctx, sess, label, note)
	}
	return apple.Alias{HME: "acct-probe@icloud.com", Label: label, IsActive: true}, sess, nil
}

func (c *probeObserveClient) CreateAlias(ctx context.Context, sess apple.Session, label, note string) (apple.Alias, apple.Session, error) {
	if c.webFn != nil {
		return c.webFn(ctx, sess, label, note)
	}
	return apple.Alias{HME: "web-probe@icloud.com", Label: label, IsActive: true}, sess, nil
}

func (c *probeObserveClient) ListAliases(context.Context, apple.Session) (apple.ListResult, apple.Session, error) {
	return apple.ListResult{}, apple.Session{}, nil
}

func (c *probeObserveClient) UpdateForwardTo(context.Context, apple.Session, string) (apple.Session, error) {
	return apple.Session{}, nil
}

type probeAmbiguousRateLimitError struct {
	cause error
}

func (e probeAmbiguousRateLimitError) Error() string                  { return e.cause.Error() }
func (e probeAmbiguousRateLimitError) Unwrap() error                  { return e.cause }
func (e probeAmbiguousRateLimitError) RemoteSideEffectPossible() bool { return true }

type probeObserveNativeBackend struct {
	NativeHMEBackend
	generated bool
}

func (b *probeObserveNativeBackend) NativeHMEAvailable(context.Context, int64) (bool, error) {
	return true, nil
}

func (b *probeObserveNativeBackend) NativeHMEList(context.Context, int64) (apple.ListResult, error) {
	aliases := []apple.Alias{}
	if b.generated {
		aliases = append(aliases, apple.Alias{
			HME:            "native-probe@icloud.com",
			AnonymousID:    "anon-1",
			ForwardToEmail: "user@icloud.com",
			IsActive:       true,
		})
	}
	return apple.ListResult{
		SelectedForwardTo: "user@icloud.com",
		ForwardToEmails:   []string{"user@icloud.com"},
		Aliases:           aliases,
	}, nil
}

func (b *probeObserveNativeBackend) NativeHMEGenerate(context.Context, int64) (apple.Alias, error) {
	b.generated = true
	return apple.Alias{HME: "native-probe@icloud.com", AnonymousID: "anon-1", IsActive: true}, nil
}

func (b *probeObserveNativeBackend) NativeHMEReserve(context.Context, int64, string, string, string) (apple.Alias, error) {
	return apple.Alias{HME: "native-probe@icloud.com", AnonymousID: "anon-1", IsActive: true}, nil
}

func TestProbeObserveRecordsAttemptsWithoutClaimingBudget(t *testing.T) {
	now := time.Date(2026, 12, 29, 6, 0, 0, 0, time.UTC)
	repo := &probeObserveRepo{}
	client := &probeObserveClient{}
	svc := &Service{
		repo:   repo,
		client: client,
		now:    func() time.Time { return now },
	}
	sess := apple.Session{
		AppleID: "user@icloud.com",
		Account: &apple.AccountSession{
			AppleID:   "user@icloud.com",
			APIKey:    "key",
			UpdatedAt: now,
		},
	}

	// 1. Account channel probe observes attempt + channel attempt without claiming budget.
	alias, _, err := svc.createRemoteAliasWithModeContext(context.Background(), context.Background(), 41, sess, client, "apple_account", true)
	if err != nil {
		t.Fatalf("apple_account probe failed: %v", err)
	}
	if alias.HME != "acct-probe@icloud.com" {
		t.Fatalf("unexpected alias %q", alias.HME)
	}
	// 2. Web channel probe observes attempt + channel attempt without claiming budget.
	alias, _, err = svc.createRemoteAliasWithModeContext(context.Background(), context.Background(), 41, sess, client, "icloud_web", true)
	if err != nil {
		t.Fatalf("icloud_web probe failed: %v", err)
	}
	if alias.HME != "web-probe@icloud.com" {
		t.Fatalf("unexpected alias %q", alias.HME)
	}

	if repo.claims != 0 || repo.channelClaims != 0 {
		t.Fatalf("probe must never call Claim*, got claims=%d channelClaims=%d", repo.claims, repo.channelClaims)
	}
	if len(repo.observedAttempts) != 2 {
		t.Fatalf("expected 2 ObserveAppleCreationAttempt calls, got %d", len(repo.observedAttempts))
	}
	if len(repo.observedChannelAttempts) != 2 ||
		repo.observedChannelAttempts[0].channel != "apple_account" ||
		repo.observedChannelAttempts[1].channel != "icloud_web" {
		t.Fatalf("unexpected observed channel attempts: %+v", repo.observedChannelAttempts)
	}
	if repo.pauses != 0 || repo.channelPauses != 0 || repo.pacingThrottles != 0 || len(repo.observedChannelCooldowns) != 0 {
		t.Fatalf("successful probe must not record pauses/cooldowns/pacing")
	}

	// 3. Unauthenticated account session returns early BEFORE remote request -> must NOT observe.
	noAcctSess := apple.Session{AppleID: "user@icloud.com"}
	_, _, err = svc.createRemoteAliasWithModeContext(context.Background(), context.Background(), 41, noAcctSess, client, "apple_account", true)
	if err == nil {
		t.Fatal("expected error for missing account session")
	}
	if len(repo.observedAttempts) != 2 || len(repo.observedChannelAttempts) != 2 {
		t.Fatalf("early unauthenticated return must not observe attempt, got attempts=%d channel=%d", len(repo.observedAttempts), len(repo.observedChannelAttempts))
	}
}

func TestProbeObserveRateLimit429And412RecordsObservedCooldownOnly(t *testing.T) {
	now := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	rateLimitCases := []struct {
		name    string
		channel string
		err     error
	}{
		{
			name:    "429 TooManyRequests on apple_account",
			channel: "apple_account",
			err: &apple.Error{
				Op:         "account POST /account/manage/email/private/add",
				Kind:       apple.ErrRateLimited,
				StatusCode: http.StatusTooManyRequests,
				RetryAfter: 15 * time.Minute,
			},
		},
		{
			name:    "412 rate limited on icloud_web",
			channel: "icloud_web",
			err: &apple.Error{
				Op:         "reserve Hide My Email alias",
				Kind:       apple.ErrRateLimited,
				StatusCode: http.StatusPreconditionFailed,
			},
		},
	}

	for _, tc := range rateLimitCases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &probeObserveRepo{}
			client := &probeObserveClient{
				accountFn: func(context.Context, apple.AccountSession, string, string) (apple.Alias, apple.AccountSession, error) {
					return apple.Alias{}, apple.AccountSession{}, tc.err
				},
				webFn: func(context.Context, apple.Session, string, string) (apple.Alias, apple.Session, error) {
					return apple.Alias{}, apple.Session{}, tc.err
				},
			}
			svc := &Service{
				repo:   repo,
				client: client,
				now:    func() time.Time { return now },
			}
			sess := apple.Session{
				AppleID: "user@icloud.com",
				Account: &apple.AccountSession{
					AppleID:   "user@icloud.com",
					APIKey:    "key",
					UpdatedAt: now,
				},
			}

			_, _, gotErr := svc.createRemoteAliasWithModeContext(context.Background(), context.Background(), 55, sess, client, tc.channel, true)
			if gotErr != tc.err {
				t.Fatalf("probe must return upstream error verbatim: got %v, want %v", gotErr, tc.err)
			}
			var scoped interface{ CreationChannelScoped() bool }
			if errors.As(gotErr, &scoped) && scoped.CreationChannelScoped() {
				t.Fatalf("probe error must not be wrapped in creationChannelWaitError: %v", gotErr)
			}
			if repo.claims != 0 || repo.channelClaims != 0 {
				t.Fatalf("probe must not call Claim*: claims=%d channelClaims=%d", repo.claims, repo.channelClaims)
			}
			if repo.pauses != 0 || repo.channelPauses != 0 {
				t.Fatalf("probe must not call PauseApple*: pauses=%d channelPauses=%d", repo.pauses, repo.channelPauses)
			}
			if repo.pacingThrottles != 0 {
				t.Fatalf("probe must not pollute pacing: %d", repo.pacingThrottles)
			}
			if len(repo.observedAttempts) != 1 || len(repo.observedChannelAttempts) != 1 {
				t.Fatalf("expected 1 observed attempt & 1 observed channel attempt, got %d / %d", len(repo.observedAttempts), len(repo.observedChannelAttempts))
			}
			if len(repo.observedChannelCooldowns) != 1 || repo.observedChannelCooldowns[0].channel != tc.channel {
				t.Fatalf("expected 1 observed cooldown on %s, got %+v", tc.channel, repo.observedChannelCooldowns)
			}
			wantUntil := now.Add(domain.AppleCreationRateLimitCooldown)
			if !repo.observedChannelCooldowns[0].until.Equal(wantUntil) {
				t.Fatalf("observed cooldown until = %v, want %v", repo.observedChannelCooldowns[0].until, wantUntil)
			}
			// In-memory cooldown is shared so subsequent background slots respect it.
			svc.operationMu.Lock()
			memUntil := svc.creationChannelCooldownLocked(55, tc.channel)
			svc.operationMu.Unlock()
			if !memUntil.Equal(wantUntil) {
				t.Fatalf("in-memory cooldown = %v, want %v", memUntil, wantUntil)
			}
		})
	}

	// Ambiguous side-effect error or 503 must NOT record cooldown or pacing.
	t.Run("ambiguous rate limit and 503 do not record cooldown or pacing", func(t *testing.T) {
		repo := &probeObserveRepo{}
		ambigErr := probeAmbiguousRateLimitError{
			cause: &apple.Error{Op: "create", Kind: apple.ErrRateLimited, StatusCode: http.StatusTooManyRequests},
		}
		err503 := &apple.Error{Op: "create", Kind: apple.ErrService, StatusCode: http.StatusServiceUnavailable}
		calls := 0
		client := &probeObserveClient{
			webFn: func(context.Context, apple.Session, string, string) (apple.Alias, apple.Session, error) {
				calls++
				if calls == 1 {
					return apple.Alias{}, apple.Session{}, ambigErr
				}
				return apple.Alias{}, apple.Session{}, err503
			},
		}
		svc := &Service{repo: repo, client: client, now: func() time.Time { return now }}
		sess := apple.Session{AppleID: "user@icloud.com"}

		if _, _, got := svc.createRemoteAliasWithModeContext(context.Background(), context.Background(), 56, sess, client, "icloud_web", true); got != ambigErr {
			t.Fatalf("unexpected ambiguous error: %v", got)
		}
		if _, _, got := svc.createRemoteAliasWithModeContext(context.Background(), context.Background(), 56, sess, client, "icloud_web", true); got != err503 {
			t.Fatalf("unexpected 503 error: %v", got)
		}
		if len(repo.observedChannelCooldowns) != 0 || repo.channelPauses != 0 || repo.pacingThrottles != 0 {
			t.Fatalf("ambiguous/503 must not record cooldown/pause/pacing: cooldowns=%d pauses=%d pacing=%d",
				len(repo.observedChannelCooldowns), repo.channelPauses, repo.pacingThrottles)
		}
	})
}

type probeObserveCipher struct {
	stubSessionCipher
}

func (probeObserveCipher) EncryptPendingAliasAPIKey(raw string) (string, error) {
	return "enc:" + raw, nil
}

func TestProbeObserveNativeHMEObservesOnceWithoutClaim(t *testing.T) {
	now := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	repo := &probeObserveRepo{
		account: domain.Account{
			ID:          61,
			Email:       "user@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeNative,
		},
	}
	svc, err := New(repo, probeObserveCipher{}, &probeObserveClient{}, stubLocker{})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	svc.now = func() time.Time { return now }
	svc.SetNativeHMEBackend(&probeObserveNativeBackend{})

	alias, err := svc.createNativeAlias(context.Background(), 61, "auto", true)
	if err != nil {
		t.Fatalf("createNativeAlias(probe=true) failed: %v", err)
	}
	if alias.Address != "native-probe@icloud.com" || !alias.Enabled {
		t.Fatalf("unexpected confirmed alias: %+v", alias)
	}
	if repo.claims != 0 || repo.channelClaims != 0 {
		t.Fatalf("native probe must not call Claim*: claims=%d channelClaims=%d", repo.claims, repo.channelClaims)
	}
	if len(repo.observedAttempts) != 1 {
		t.Fatalf("expected exactly 1 ObserveAppleCreationAttempt for native probe, got %d", len(repo.observedAttempts))
	}
}
