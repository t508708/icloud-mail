package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type fakePoolClaimStore struct {
	mu          sync.Mutex
	leases      []store.PoolLease
	aliases     map[int64]domain.Alias
	claimErr    error
	aliasErr    error
	notifyCount int
	lastInput   store.PoolClaim
}

func (f *fakePoolClaimStore) ClaimPool(_ context.Context, _ string, input store.PoolClaim) ([]store.PoolLease, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastInput = input
	if f.claimErr != nil {
		return nil, f.claimErr
	}
	return append([]store.PoolLease(nil), f.leases...), nil
}

func (f *fakePoolClaimStore) PoolLeaseAliases(context.Context, []store.PoolLease) (map[int64]domain.Alias, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.aliasErr != nil {
		return nil, f.aliasErr
	}
	out := make(map[int64]domain.Alias, len(f.aliases))
	for k, v := range f.aliases {
		out[k] = v
	}
	return out, nil
}

func (f *fakePoolClaimStore) NotifyPoolMaintenance() {
	f.mu.Lock()
	f.notifyCount++
	f.mu.Unlock()
}

func invokePoolClaim(srv *Server, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/pool/claim", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Set("pool_client", store.PoolClient{ID: "client-test", Project: "proj-test"})
	srv.poolClaim(c)
	return rec
}

func TestPoolClaimTriggersPrewarmAndArmDeduplicatedByAccountID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	expires := now.Add(30 * time.Minute)

	newServer := func(t *testing.T, st *fakePoolClaimStore) *Server {
		t.Helper()
		srv := &Server{
			logger: slog.New(slog.DiscardHandler),
			now:    func() time.Time { return now },
		}
		poolClaimStoreOverrides.Store(srv, st)
		t.Cleanup(func() { poolClaimStoreOverrides.Delete(srv) })
		return srv
	}

	t.Run("single_lease_arms_and_prewarms_account", func(t *testing.T) {
		st := &fakePoolClaimStore{
			leases: []store.PoolLease{
				{ID: "lease-1", AliasID: 11, Address: "a1@icloud.com", State: "leased", ExpiresAt: expires},
			},
			aliases: map[int64]domain.Alias{
				11: {ID: 11, AccountID: 101, Address: "a1@icloud.com", Enabled: true},
			},
		}
		srv := newServer(t, st)

		var mu sync.Mutex
		armCalls := map[int64]int{}
		armTTLs := map[int64]time.Duration{}
		prewarmCalls := map[int64]int{}
		srv.SetAccountArmer(func(accountID int64, ttl time.Duration) {
			mu.Lock()
			armCalls[accountID]++
			armTTLs[accountID] = ttl
			mu.Unlock()
		})
		srv.SetAccountPrewarmer(func(accountID int64) {
			mu.Lock()
			prewarmCalls[accountID]++
			mu.Unlock()
		})

		rec := invokePoolClaim(srv, `{"count":1,"request_id":"req-single-1"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Data struct {
				Leases []json.RawMessage `json:"leases"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if len(payload.Data.Leases) != 1 {
			t.Fatalf("leases len = %d, want 1", len(payload.Data.Leases))
		}
		wantCounts := map[int64]int{101: 1}
		if !reflect.DeepEqual(armCalls, wantCounts) {
			t.Fatalf("armCalls = %v, want %v", armCalls, wantCounts)
		}
		if armTTLs[101] != 90*time.Second {
			t.Fatalf("arm TTL = %v, want 90s", armTTLs[101])
		}
		if !reflect.DeepEqual(prewarmCalls, wantCounts) {
			t.Fatalf("prewarmCalls = %v, want %v", prewarmCalls, wantCounts)
		}
		if st.notifyCount != 1 {
			t.Fatalf("notifyCount = %d, want 1", st.notifyCount)
		}
	})

	t.Run("multi_lease_deduplicates_by_unique_account_id", func(t *testing.T) {
		st := &fakePoolClaimStore{
			leases: []store.PoolLease{
				{ID: "lease-1", AliasID: 11, Address: "a1@icloud.com", State: "leased", ExpiresAt: expires},
				{ID: "lease-2", AliasID: 12, Address: "a2@icloud.com", State: "leased", ExpiresAt: expires},
				{ID: "lease-3", AliasID: 21, Address: "b1@icloud.com", State: "leased", ExpiresAt: expires},
				{ID: "lease-4", AliasID: 31, Address: "orphan@icloud.com", State: "leased", ExpiresAt: expires},
			},
			aliases: map[int64]domain.Alias{
				11: {ID: 11, AccountID: 101, Address: "a1@icloud.com", Enabled: true},
				12: {ID: 12, AccountID: 101, Address: "a2@icloud.com", Enabled: true},
				21: {ID: 21, AccountID: 202, Address: "b1@icloud.com", Enabled: true},
				31: {ID: 31, AccountID: 0, Address: "orphan@icloud.com", Enabled: true},
			},
		}
		srv := newServer(t, st)

		var mu sync.Mutex
		armCalls := map[int64]int{}
		prewarmCalls := map[int64]int{}
		srv.SetAccountArmer(func(accountID int64, _ time.Duration) {
			mu.Lock()
			armCalls[accountID]++
			mu.Unlock()
		})
		srv.SetAccountPrewarmer(func(accountID int64) {
			mu.Lock()
			prewarmCalls[accountID]++
			mu.Unlock()
		})

		rec := invokePoolClaim(srv, `{"count":4,"request_id":"req-multi-1"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		wantCounts := map[int64]int{101: 1, 202: 1}
		if !reflect.DeepEqual(armCalls, wantCounts) {
			t.Fatalf("armCalls = %v, want %v", armCalls, wantCounts)
		}
		if !reflect.DeepEqual(prewarmCalls, wantCounts) {
			t.Fatalf("prewarmCalls = %v, want %v", prewarmCalls, wantCounts)
		}
	})

	t.Run("prewarm_only_without_armer_triggers_deduplicated", func(t *testing.T) {
		st := &fakePoolClaimStore{
			leases: []store.PoolLease{
				{ID: "lease-1", AliasID: 41, Address: "c1@icloud.com", State: "leased", ExpiresAt: expires},
				{ID: "lease-2", AliasID: 42, Address: "c2@icloud.com", State: "leased", ExpiresAt: expires},
				{ID: "lease-3", AliasID: 43, Address: "d1@icloud.com", State: "leased", ExpiresAt: expires},
			},
			aliases: map[int64]domain.Alias{
				41: {ID: 41, AccountID: 301, Address: "c1@icloud.com", Enabled: true},
				42: {ID: 42, AccountID: 301, Address: "c2@icloud.com", Enabled: true},
				43: {ID: 43, AccountID: 302, Address: "d1@icloud.com", Enabled: true},
			},
		}
		srv := newServer(t, st)

		var mu sync.Mutex
		prewarmCalls := map[int64]int{}
		srv.SetAccountPrewarmer(func(accountID int64) {
			mu.Lock()
			prewarmCalls[accountID]++
			mu.Unlock()
		})

		rec := invokePoolClaim(srv, `{"count":3,"request_id":"req-prewarm-only-1"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		wantCounts := map[int64]int{301: 1, 302: 1}
		if !reflect.DeepEqual(prewarmCalls, wantCounts) {
			t.Fatalf("prewarmCalls = %v, want %v", prewarmCalls, wantCounts)
		}
	})

	t.Run("rotated_pool_key_returns_401_and_forwards_token_hash", func(t *testing.T) {
		st := &fakePoolClaimStore{
			claimErr: store.ErrPoolClientUnauthorized,
		}
		srv := newServer(t, st)
		gin.SetMode(gin.TestMode)
		router := gin.New()
		router.POST("/api/v1/pool/claim", func(c *gin.Context) {
			c.Set("pool_client", store.PoolClient{ID: "client-rot", Project: "proj-rot", Enabled: true, TokenHash: "hash-v1"})
			srv.poolClaim(c)
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/pool/claim", strings.NewReader(`{"count":1,"request_id":"req-rot-1"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 on rotated key, got %d body=%s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "INVALID_POOL_KEY") {
			t.Fatalf("expected INVALID_POOL_KEY code, got body=%s", rec.Body.String())
		}
		if st.lastInput.TokenHash != "hash-v1" {
			t.Fatalf("expected ClaimPool to receive TokenHash=hash-v1, got %q", st.lastInput.TokenHash)
		}
	})

	t.Run("shared_pool_claim_isolates_credentials_and_uses_icp_token", func(t *testing.T) {
		cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x42}, 32))
		if err != nil {
			t.Fatalf("NewCipher: %v", err)
		}
		keyHash := bytes.Repeat([]byte{0xAA}, 32)
		st := &fakePoolClaimStore{
			leases: []store.PoolLease{
				{
					ID:        "shl-lease-1",
					AliasID:   88,
					Address:   "shared88@icloud.com",
					ClientID:  "client-shared",
					Project:   "proj-shared",
					State:     "used",
					LeaseMode: store.PoolClientModeShared,
				},
			},
			aliases: map[int64]domain.Alias{
				88: {
					ID:                88,
					AccountID:         12,
					Address:           "shared88@icloud.com",
					Enabled:           true,
					CredentialMode:    domain.AliasCredentialModeV2,
					CredentialVersion: 3,
					APIKeyHash:        keyHash,
				},
			},
		}
		srv := newServer(t, st)
		srv.cipher = cipher

		gin.SetMode(gin.TestMode)
		router := gin.New()
		router.POST("/api/v1/pool/claim", func(c *gin.Context) {
			c.Set("pool_client", store.PoolClient{ID: "client-shared", Project: "proj-shared", Mode: store.PoolClientModeShared, Enabled: true})
			srv.poolClaim(c)
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/pool/claim", strings.NewReader(`{"count":1,"request_id":"req-shared-001"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		if st.lastInput.Mode != store.PoolClientModeShared || st.lastInput.TTLSeconds != 0 {
			t.Fatalf("unexpected shared claim input forwarded: %+v", st.lastInput)
		}
		var body struct {
			Data struct {
				Leases []struct {
					Lease   store.PoolLease `json:"lease"`
					Mailbox map[string]any  `json:"mailbox"`
				} `json:"leases"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if len(body.Data.Leases) != 1 {
			t.Fatalf("leases len = %d, want 1", len(body.Data.Leases))
		}
		mb := body.Data.Leases[0].Mailbox
		otpPath, _ := mb["otp_path"].(string)
		if !strings.Contains(otpPath, "token=icp_") {
			t.Fatalf("expected icp_ project token in otp_path, got %q", otpPath)
		}
		for _, forbidden := range []string{"api_key", "imap_password", "client_id", "refresh_token", "imap_host", "oauth_token_path"} {
			if _, exists := mb[forbidden]; exists {
				t.Fatalf("shared mailbox payload must not expose %q: %#v", forbidden, mb)
			}
		}
	})
}
