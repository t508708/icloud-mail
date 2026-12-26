package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func TestW3A2AccountHealthNativeAuthenticatedIgnoresSecondaryOnDemandChannels(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x33}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	srv := &Server{
		cipher: cipher,
		now:    func() time.Time { return now },
	}
	apsFuture := now.Add(90 * 24 * time.Hour)

	for _, mode := range []string{domain.ReceiveModeNative, domain.ReceiveModeIMAP, domain.ReceiveModeNone} {
		t.Run("native_authenticated_mode_"+mode, func(t *testing.T) {
			acct := domain.Account{
				ID:             101,
				Email:          "native-primary@icloud.com",
				Enabled:        true,
				MailboxType:    domain.MailboxTypeICloud,
				ReceiveMode:    mode,
				LastSyncStatus: domain.SyncStatusOK,
				LastSyncError:  "stale legacy authentication failed",
			}
			// Secondary web/store channels all degraded/expired/corrupted while native is authenticated.
			signals := store.AccountHealthSignals{
				AccountID:                           acct.ID,
				NativeStatus:                        "authenticated",
				WebState:                            "expired",
				AccountState:                        "auth_required",
				WebCiphertext:                       "corrupted-not-valid-ciphertext",
				AccountCiphertext:                   "corrupted-not-valid-ciphertext",
				AutoLoginNeedsAction:                true,
				CapabilityAbnormal:                  true, // e.g., store / icloud_plus / family abnormal
				CoreCapabilityAbnormal:              true, // e.g., account_web abnormal only
				CoreNonAccountWebCapabilityAbnormal: false,
				APSCertNotAfter:                     &apsFuture,
			}
			got := srv.accountHealth(acct, signals, now)
			if got.bucket != "healthy" {
				t.Fatalf("authenticated native account (mode=%s) misclassified as %q; secondary channels must not cause auth_invalid", mode, got.bucket)
			}

			// Real core native/device failure must still classify as auth_invalid.
			coreBroken := signals
			coreBroken.CoreNonAccountWebCapabilityAbnormal = true
			if res := srv.accountHealth(acct, coreBroken, now); res.bucket != "auth_invalid" {
				t.Fatalf("real core native failure (mode=%s) got %q, want auth_invalid", mode, res.bucket)
			}
		})
	}

	// Native authenticated + explicit webmail receive mode: icloud_web expiry MUST still be auth_invalid.
	webmailAcct := domain.Account{
		ID:          102,
		Email:       "native-webmail@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeWebmail,
	}
	webmailSignals := store.AccountHealthSignals{
		AccountID:       webmailAcct.ID,
		NativeStatus:    "authenticated",
		WebState:        "expired",
		AccountState:    "expired",
		APSCertNotAfter: &apsFuture,
	}
	if res := srv.accountHealth(webmailAcct, webmailSignals, now); res.bucket != "auth_invalid" {
		t.Fatalf("webmail mode with expired icloud_web got %q, want auth_invalid", res.bucket)
	}
}

func TestW3A2ListAccountsByHealthFastPathsUseByIDsAndNeverReconcileWrites(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	origPage := accountHealthListAccountsPageFunc
	origList := accountHealthListAccountsFunc
	origAllSig := accountHealthListSignalsFunc
	origByIDs := accountHealthListSignalsByIDsFunc
	origCaps := accountHealthListCapabilitiesFunc
	origStates := accountHealthPageStatesFunc
	defer func() {
		accountHealthListAccountsPageFunc = origPage
		accountHealthListAccountsFunc = origList
		accountHealthListSignalsFunc = origAllSig
		accountHealthListSignalsByIDsFunc = origByIDs
		accountHealthListCapabilitiesFunc = origCaps
		accountHealthPageStatesFunc = origStates
	}()

	var (
		fullSignalsCalls atomic.Int64
		byIDsCalls       atomic.Int64
		lastRequestedIDs []int64
	)

	allAccounts := []domain.Account{
		{ID: 1, Email: "a@icloud.com", Name: "A", Enabled: true, MailboxType: domain.MailboxTypeICloud, AccountRole: domain.AccountRolePrimary, ReceiveMode: domain.ReceiveModeNative},
		{ID: 2, Email: "b@icloud.com", Name: "B", Enabled: true, MailboxType: domain.MailboxTypeICloud, AccountRole: domain.AccountRolePrimary, ReceiveMode: domain.ReceiveModeNative},
		{ID: 3, Email: "c@icloud.com", Name: "C", Enabled: true, MailboxType: domain.MailboxTypeICloud, AccountRole: domain.AccountRoleMember, ReceiveMode: domain.ReceiveModeNative},
	}

	accountHealthListAccountsPageFunc = func(_ *Server, _ context.Context, filter store.AccountListFilter) (store.AccountPage, error) {
		start := min(filter.Offset, len(allAccounts))
		end := min(start+filter.Limit, len(allAccounts))
		return store.AccountPage{
			Items: allAccounts[start:end],
			Total: len(allAccounts),
		}, nil
	}
	accountHealthListAccountsFunc = func(_ *Server, _ context.Context) ([]domain.Account, error) {
		return append([]domain.Account(nil), allAccounts...), nil
	}
	accountHealthListSignalsFunc = func(_ *Server, _ context.Context, _ time.Time) (map[int64]store.AccountHealthSignals, error) {
		fullSignalsCalls.Add(1)
		out := make(map[int64]store.AccountHealthSignals, len(allAccounts))
		for _, a := range allAccounts {
			out[a.ID] = store.AccountHealthSignals{AccountID: a.ID, NativeStatus: "authenticated"}
		}
		return out, nil
	}
	accountHealthListSignalsByIDsFunc = func(_ *Server, _ context.Context, _ time.Time, ids []int64) (map[int64]store.AccountHealthSignals, error) {
		byIDsCalls.Add(1)
		lastRequestedIDs = append([]int64(nil), ids...)
		out := make(map[int64]store.AccountHealthSignals, len(ids))
		for _, id := range ids {
			out[id] = store.AccountHealthSignals{AccountID: id, NativeStatus: "authenticated"}
		}
		return out, nil
	}
	accountHealthListCapabilitiesFunc = func(_ *Server, _ context.Context) (map[int64]map[string]store.CapabilitySession, error) {
		return map[int64]map[string]store.CapabilitySession{
			1: {"store": {AccountID: 1, Capability: "store", Status: "ready"}},
			2: {"store": {AccountID: 2, Capability: "store", Status: "action_required"}},
			3: {"store": {AccountID: 3, Capability: "store", Status: "standby"}},
		}, nil
	}
	accountHealthPageStatesFunc = func(_ *Server, _ context.Context, ids []int64) (map[int64]store.AccountPageState, error) {
		out := make(map[int64]store.AccountPageState, len(ids))
		for _, id := range ids {
			out[id] = store.AccountPageState{NativeAuthenticated: true}
		}
		return out, nil
	}

	srv := &Server{
		now: func() time.Time { return now },
	}

	runReq := func(rawQuery string, role string, limit, offset int) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts?"+rawQuery, nil)
		c.Set(sessionKey, domain.Session{AdminID: 1})
		c.Set(adminGrantSnapshotKey, &adminGrantSnapshot{
			adminID:    1,
			configured: true,
			permissions: map[int64]map[string]bool{
				0: {adminPermissionView: true},
			},
		})
		srv.adminAPIListAccountsByHealth(c, role, "", "", limit, offset)
		return w
	}

	// 1. Fast path 1: default pagination must query signals ONLY for current page IDs.
	w1 := runReq("", "", 2, 0)
	if w1.Code != http.StatusOK {
		t.Fatalf("fast path 1 status=%d body=%s", w1.Code, w1.Body.String())
	}
	if fullSignalsCalls.Load() != 0 || byIDsCalls.Load() != 1 {
		t.Fatalf("fast path 1 calls: full=%d byIDs=%d, want 0/1", fullSignalsCalls.Load(), byIDsCalls.Load())
	}
	if !reflect.DeepEqual(lastRequestedIDs, []int64{1, 2}) {
		t.Fatalf("fast path 1 pageIDs = %v, want [1 2]", lastRequestedIDs)
	}

	// 2. Fast path 2 with capability filter: must use ByIDs for current page AND never trigger reconcileStaleCapabilities writes.
	w2 := runReq("capability=store&capability_state=ready", "", 20, 0)
	if w2.Code != http.StatusOK {
		t.Fatalf("fast path 2 status=%d body=%s", w2.Code, w2.Body.String())
	}
	if fullSignalsCalls.Load() != 0 || byIDsCalls.Load() != 2 {
		t.Fatalf("fast path 2 calls: full=%d byIDs=%d, want 0/2", fullSignalsCalls.Load(), byIDsCalls.Load())
	}
	if !reflect.DeepEqual(lastRequestedIDs, []int64{1}) {
		t.Fatalf("fast path 2 pageIDs = %v, want [1]", lastRequestedIDs)
	}
	if !srv.capReconcileNext.IsZero() {
		t.Fatalf("GET /accounts unexpectedly invoked reconcileStaleCapabilities (capReconcileNext=%v)", srv.capReconcileNext)
	}

	// 3. Health filter with metadata pre-filter (role=primary narrows 3 -> 2): uses ByIDs on candidates, not full scan.
	w3 := runReq("health_bucket=healthy", domain.AccountRolePrimary, 20, 0)
	if w3.Code != http.StatusOK {
		t.Fatalf("filtered health path status=%d body=%s", w3.Code, w3.Body.String())
	}
	if fullSignalsCalls.Load() != 0 || byIDsCalls.Load() != 3 {
		t.Fatalf("filtered health path calls: full=%d byIDs=%d, want 0/3", fullSignalsCalls.Load(), byIDsCalls.Load())
	}
	if !reflect.DeepEqual(lastRequestedIDs, []int64{1, 2}) {
		t.Fatalf("filtered health path candidateIDs = %v, want [1 2]", lastRequestedIDs)
	}

	var payload struct {
		Data struct {
			Items []struct {
				ID           int64  `json:"id"`
				HealthBucket string `json:"health_bucket"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w3.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(payload.Data.Items) != 2 || payload.Data.Items[0].HealthBucket != "healthy" || payload.Data.Items[1].HealthBucket != "healthy" {
		t.Fatalf("unexpected items in response: %+v", payload.Data.Items)
	}
}
