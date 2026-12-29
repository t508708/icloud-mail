package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type budgetReadyTestHarness struct {
	*canaryFakeDB
	hasIntent      map[int64]bool
	pendingChannel map[int64]string // "" => none, "*" => unknown provenance (NULL), otherwise channel name
}

func newBudgetReadyTestHarness(now time.Time) *budgetReadyTestHarness {
	return &budgetReadyTestHarness{
		canaryFakeDB:   newCanaryFakeDB(now),
		hasIntent:      make(map[int64]bool),
		pendingChannel: make(map[int64]string),
	}
}

func (h *budgetReadyTestHarness) newStore() *Store {
	conn := &stubConn{
		queryFn: h.handleQuery,
		execFn:  h.canaryFakeDB.handleExec,
	}
	s := newStubStore(conn, h.now)
	s.now = func() time.Time {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.now
	}
	return s
}

func (h *budgetReadyTestHarness) handleQuery(query string, args []driver.NamedValue) (driver.Rows, error) {
	h.mu.Lock()
	switch {
	case strings.Contains(query, "FROM hme_creation_intents WHERE account_id ="):
		id := argInt64(args, 0)
		exists := h.hasIntent[id]
		h.mu.Unlock()
		if exists {
			return &stubRows{cols: []string{"one"}, data: [][]driver.Value{{int64(1)}}}, nil
		}
		return &stubRows{cols: []string{"one"}}, nil

	case strings.Contains(query, "JOIN pending_alias_api_keys p ON p.alias_id = al.id"):
		id := argInt64(args, 0)
		first := argString(args, 2)
		second := argString(args, 3)
		ch := h.pendingChannel[id]
		h.mu.Unlock()
		if ch != "" && (ch == "*" || ch == first || ch == second) {
			return &stubRows{cols: []string{"one"}, data: [][]driver.Value{{int64(1)}}}, nil
		}
		return &stubRows{cols: []string{"one"}}, nil
	}
	h.mu.Unlock()
	return h.canaryFakeDB.handleQuery(query, args)
}

func TestNextAppleCreationBudgetReadyAt_ChannelMinGapAndWindows(t *testing.T) {
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	h := newBudgetReadyTestHarness(now)
	h.setAccount(77, true, now.Add(-100*time.Hour))
	s := h.newStore()
	mature := domain.DefaultMatureCreationCadencePolicy()
	s.SetDefaultMatureCreationPolicy(&mature)

	ctx := context.Background()
	dual := domain.CreationChannelAvailability{AppleAccount: true, ICloudWeb: true}

	// Simulate account #77: last attempt was 94s ago on apple_account.
	// Global MinInterval (90s) is satisfied, but ChannelMinGap (100s) needs 6s more.
	lastAt := now.Add(-94 * time.Second)
	if err := s.ObserveAppleCreationAttempt(ctx, 77, lastAt); err != nil {
		t.Fatalf("observe global attempt: %v", err)
	}
	if err := s.ObserveAppleChannelCreationAttempt(ctx, 77, appleAccountCreationChannel, lastAt); err != nil {
		t.Fatalf("observe channel attempt: %v", err)
	}

	readyAt, err := s.NextAppleCreationBudgetReadyAt(ctx, 77, dual, appleAccountCreationChannel, false, now)
	if err != nil {
		t.Fatalf("NextAppleCreationBudgetReadyAt: %v", err)
	}
	want := lastAt.Add(mature.ChannelMinGap)
	if !readyAt.Equal(want) {
		t.Fatalf("readyAt = %v, want %v (channel min gap 100s)", readyAt, want)
	}

	// A web slot at the exact same instant has no web attempt, so it is immediately ready.
	webReady, err := s.NextAppleCreationBudgetReadyAt(ctx, 77, dual, icloudWebCreationChannel, false, now)
	if err != nil {
		t.Fatalf("NextAppleCreationBudgetReadyAt web: %v", err)
	}
	if !webReady.IsZero() {
		t.Fatalf("expected web slot immediately ready, got %v", webReady)
	}

	// Fill 14 apple_account attempts in the last 29 minutes on a fresh mature
	// account to isolate the half-hour rolling window from prior ChannelMinGap attempts.
	h.setAccount(78, true, now.Add(-100*time.Hour))
	oldestHalfHour := now.Add(-29 * time.Minute)
	for i := 0; i < mature.AccountHalfHour; i++ {
		ts := oldestHalfHour.Add(time.Duration(i) * 110 * time.Second)
		if err := s.ObserveAppleChannelCreationAttempt(ctx, 78, appleAccountCreationChannel, ts); err != nil {
			t.Fatalf("observe half-hour attempt %d: %v", i, err)
		}
	}
	readyAt, err = s.NextAppleCreationBudgetReadyAt(ctx, 78, dual, appleAccountCreationChannel, false, now)
	if err != nil {
		t.Fatalf("NextAppleCreationBudgetReadyAt half-hour: %v", err)
	}
	wantHalf := oldestHalfHour.Add(appleCreationHalfHourWindow)
	if !readyAt.Equal(wantHalf) {
		t.Fatalf("half-hour readyAt = %v, want %v", readyAt, wantHalf)
	}
}

func TestNextAppleCreationBudgetReadyAt_WebRollingWindowAndCooldownFallback(t *testing.T) {
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	h := newBudgetReadyTestHarness(now)
	h.setAccount(96, true, now.Add(-100*time.Hour))
	s := h.newStore()

	ctx := context.Background()
	dual := domain.CreationChannelAvailability{AppleAccount: true, ICloudWeb: true}

	// Default 23/h policy: 4 web attempts in last 59m50s -> web rolling window needs 10s.
	oldestWeb := now.Add(-59*time.Minute - 50*time.Second)
	for i := 0; i < domain.ICloudWebCreationHourlyLimit; i++ {
		ts := oldestWeb.Add(time.Duration(i) * 14 * time.Minute)
		if err := s.ObserveAppleChannelCreationAttempt(ctx, 96, icloudWebCreationChannel, ts); err != nil {
			t.Fatalf("observe web attempt %d: %v", i, err)
		}
	}

	// Without explicit web cooldown, wait briefly for web rolling window to keep 19+4 balance.
	readyAt, err := s.NextAppleCreationBudgetReadyAt(ctx, 96, dual, icloudWebCreationChannel, false, now)
	if err != nil {
		t.Fatalf("NextAppleCreationBudgetReadyAt web rolling: %v", err)
	}
	wantWeb := oldestWeb.Add(time.Hour)
	if !readyAt.Equal(wantWeb) {
		t.Fatalf("web rolling readyAt = %v, want %v", readyAt, wantWeb)
	}

	// In web-only mode, hourly limit is 5 (not 4), so 4 attempts still allow immediate creation.
	webOnlyAvail := domain.CreationChannelAvailability{ICloudWeb: true}
	webOnlyReady, err := s.NextAppleCreationBudgetReadyAt(ctx, 96, webOnlyAvail, icloudWebCreationChannel, true, now)
	if err != nil {
		t.Fatalf("NextAppleCreationBudgetReadyAt web-only: %v", err)
	}
	if !webOnlyReady.IsZero() {
		t.Fatalf("web-only with 4/5 attempts should be ready now, got %v", webOnlyReady)
	}

	// When icloud_web enters an explicit 1h upstream cooldown, dual-channel web slot
	// should allow immediate fallback to apple_account when apple_account is ready.
	if err := s.PauseAppleChannelCreation(ctx, 96, icloudWebCreationChannel, now.Add(time.Hour)); err != nil {
		t.Fatalf("PauseAppleChannelCreation: %v", err)
	}
	fallbackReady, err := s.NextAppleCreationBudgetReadyAt(ctx, 96, dual, icloudWebCreationChannel, false, now)
	if err != nil {
		t.Fatalf("NextAppleCreationBudgetReadyAt web cooldown fallback: %v", err)
	}
	if !fallbackReady.IsZero() {
		t.Fatalf("expected immediate fallback to apple_account during web cooldown, got %v", fallbackReady)
	}

	// If apple_account has an unconfirmed pending candidate while icloud_web is
	// cooling down, account_channel.go:896 would skip apple_account too; precheck
	// must NOT prematurely release the web slot into a doomed fallback.
	h.pendingChannel[96] = appleAccountCreationChannel
	blockedFallbackReady, err := s.NextAppleCreationBudgetReadyAt(ctx, 96, dual, icloudWebCreationChannel, false, now)
	if err != nil {
		t.Fatalf("NextAppleCreationBudgetReadyAt web cooldown with pending acc: %v", err)
	}
	wantCooldown := now.Add(time.Hour)
	if !blockedFallbackReady.Equal(wantCooldown) {
		t.Fatalf("expected web cooldown %v when fallback apple_account has pending, got %v", wantCooldown, blockedFallbackReady)
	}
	h.pendingChannel[96] = ""

	// If apple_account also needs 20s (e.g. hourly window), wait 20s instead of 1h web cooldown.
	oldestAcc := now.Add(-59*time.Minute - 40*time.Second)
	for i := 0; i < domain.AppleAccountCreationHourlyLimit; i++ {
		ts := oldestAcc.Add(time.Duration(i) * 3 * time.Minute)
		if err := s.ObserveAppleChannelCreationAttempt(ctx, 96, appleAccountCreationChannel, ts); err != nil {
			t.Fatalf("observe acc attempt %d: %v", i, err)
		}
	}
	fallbackReady, err = s.NextAppleCreationBudgetReadyAt(ctx, 96, dual, icloudWebCreationChannel, false, now)
	if err != nil {
		t.Fatalf("NextAppleCreationBudgetReadyAt web cooldown with acc wait: %v", err)
	}
	wantAcc := oldestAcc.Add(time.Hour)
	if !fallbackReady.Equal(wantAcc) {
		t.Fatalf("fallback readyAt = %v, want %v (earlier than 1h web cooldown)", fallbackReady, wantAcc)
	}
}

func TestNextAppleCreationBudgetReadyAt_ExemptionsAndNativeScope(t *testing.T) {
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	h := newBudgetReadyTestHarness(now)
	h.setAccount(81, true, now.Add(-100*time.Hour))
	s := h.newStore()
	ctx := context.Background()
	dual := domain.CreationChannelAvailability{AppleAccount: true, ICloudWeb: true}

	// Global cooldown blocks normal creation.
	if err := s.PauseAppleCreation(ctx, 81, now.Add(30*time.Minute)); err != nil {
		t.Fatalf("PauseAppleCreation: %v", err)
	}
	readyAt, err := s.NextAppleCreationBudgetReadyAt(ctx, 81, dual, appleAccountCreationChannel, false, now)
	if err != nil || !readyAt.After(now) {
		t.Fatalf("expected global cooldown wait, got readyAt=%v err=%v", readyAt, err)
	}

	// In-flight creation intent always bypasses budget precheck so reconciliation proceeds.
	h.hasIntent[81] = true
	readyAt, err = s.NextAppleCreationBudgetReadyAt(ctx, 81, dual, appleAccountCreationChannel, false, now)
	if err != nil || !readyAt.IsZero() {
		t.Fatalf("expected zero wait with active intent, got readyAt=%v err=%v", readyAt, err)
	}
	h.hasIntent[81] = false

	// Channel-scoped pending alias bypasses only matching channel (not unrelated channel).
	h.pendingChannel[81] = appleAccountCreationChannel
	readyAt, err = s.NextAppleCreationBudgetReadyAt(ctx, 81, dual, appleAccountCreationChannel, false, now)
	if err != nil || !readyAt.IsZero() {
		t.Fatalf("expected zero wait for matching pending channel, got readyAt=%v err=%v", readyAt, err)
	}
	readyAt, err = s.NextAppleCreationBudgetReadyAt(ctx, 81, dual, icloudWebCreationChannel, false, now)
	if err != nil || !readyAt.After(now) {
		t.Fatalf("expected non-matching channel to still respect budget, got readyAt=%v err=%v", readyAt, err)
	}

	// Native pending candidate bypasses legacy channels too so
	// reconcileNativeCandidateLegacy (create_alias_stages.go:255) is never delayed.
	h.pendingChannel[81] = domain.ReceiveModeNative
	readyAt, err = s.NextAppleCreationBudgetReadyAt(ctx, 81, dual, appleAccountCreationChannel, false, now)
	if err != nil || !readyAt.IsZero() {
		t.Fatalf("expected legacy channel to bypass budget for native pending candidate, got readyAt=%v err=%v", readyAt, err)
	}
	readyAt, err = s.NextAppleCreationBudgetReadyAt(ctx, 81, dual, icloudWebCreationChannel, false, now)
	if err != nil || !readyAt.IsZero() {
		t.Fatalf("expected web channel to bypass budget for native pending candidate, got readyAt=%v err=%v", readyAt, err)
	}

	// Native channel must NOT bypass global budget for unrelated legacy pending candidates,
	// while still bypassing for native pending candidates.
	nativeAvail := domain.CreationChannelAvailability{AppleNative: true, AppleAccount: true, ICloudWeb: true}
	h.pendingChannel[81] = appleAccountCreationChannel
	readyAt, err = s.NextAppleCreationBudgetReadyAt(ctx, 81, nativeAvail, appleAccountCreationChannel, false, now)
	if err != nil || !readyAt.After(now) {
		t.Fatalf("native channel must not bypass global budget for apple_account pending, got readyAt=%v err=%v", readyAt, err)
	}
	h.pendingChannel[81] = domain.ReceiveModeNative
	readyAt, err = s.NextAppleCreationBudgetReadyAt(ctx, 81, nativeAvail, appleAccountCreationChannel, false, now)
	if err != nil || !readyAt.IsZero() {
		t.Fatalf("native channel must bypass global budget for native pending, got readyAt=%v err=%v", readyAt, err)
	}

	// Unknown-provenance pending alias bypasses both channels.
	h.pendingChannel[81] = "*"
	readyAt, err = s.NextAppleCreationBudgetReadyAt(ctx, 81, dual, icloudWebCreationChannel, false, now)
	if err != nil || !readyAt.IsZero() {
		t.Fatalf("expected zero wait for unknown-provenance pending, got readyAt=%v err=%v", readyAt, err)
	}
	h.pendingChannel[81] = ""

	// Native channel checks global budget only, ignoring apple_account channel cooldowns.
	delete(h.cooldowns, 81)
	if err := s.PauseAppleChannelCreation(ctx, 81, appleAccountCreationChannel, now.Add(time.Hour)); err != nil {
		t.Fatalf("PauseAppleChannelCreation: %v", err)
	}
	readyAt, err = s.NextAppleCreationBudgetReadyAt(ctx, 81, nativeAvail, appleAccountCreationChannel, false, now)
	if err != nil || !readyAt.IsZero() {
		t.Fatalf("native channel should ignore legacy channel cooldown, got readyAt=%v err=%v", readyAt, err)
	}
	// When apple_account is cooling down, CreationChannelAvailability sets
	// AppleAccount=false, routing scheduler to webOnly=true (5/h) unobstructed.
	webFallbackAvail := domain.CreationChannelAvailability{AppleAccount: false, ICloudWeb: true}
	readyAt, err = s.NextAppleCreationBudgetReadyAt(ctx, 81, webFallbackAvail, icloudWebCreationChannel, true, now)
	if err != nil || !readyAt.IsZero() {
		t.Fatalf("webOnly fallback during apple_account cooldown should be ready, got readyAt=%v err=%v", readyAt, err)
	}
}
