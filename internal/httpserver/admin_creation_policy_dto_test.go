package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type stubCreationPolicyResolver struct {
	policies  map[int64]domain.CreationCadencePolicy
	errByID   map[int64]error
	calledIDs []int64
	lastNow   time.Time
}

func (r *stubCreationPolicyResolver) ResolveEffectiveCreationPolicy(_ context.Context, accountID int64, now time.Time) (domain.CreationCadencePolicy, error) {
	r.calledIDs = append(r.calledIDs, accountID)
	r.lastNow = now
	if err, ok := r.errByID[accountID]; ok {
		return domain.DefaultCreationCadencePolicy(), err
	}
	if p, ok := r.policies[accountID]; ok {
		return p, nil
	}
	return domain.DefaultCreationCadencePolicy(), nil
}

func TestAdminCreationPolicyDTO(t *testing.T) {
	fixedNow := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

	canaryPolicy, err := domain.ParseCreationPolicySpec("27+4@88s", true)
	if err != nil {
		t.Fatalf("ParseCreationPolicySpec: %v", err)
	}
	maturePolicy := domain.DefaultMatureCreationCadencePolicy()
	conservativePolicy := domain.DefaultCreationCadencePolicy()

	t.Run("real store conservative default with zero DB", func(t *testing.T) {
		srv := &Server{
			store: &store.Store{},
			now:   func() time.Time { return fixedNow },
		}
		dto := &adminAPIAutoCreationDTO{Enabled: true, Status: "scheduled"}
		srv.applyEffectiveCreationPolicyToDTO(context.Background(), 42, dto)
		if dto.HourlyLimit != 23 || dto.DailyLimit != 552 ||
			dto.AccountHourlyLimit != 19 || dto.WebHourlyLimit != 4 ||
			dto.MinIntervalSeconds != 120 || dto.PolicyTier != "conservative" {
			t.Fatalf("unexpected default DTO fields: %+v", dto)
		}
	})

	t.Run("mature_optimal canary conservative and error fallback", func(t *testing.T) {
		origResolver := adminCreationPolicyResolver
		t.Cleanup(func() { adminCreationPolicyResolver = origResolver })

		stub := &stubCreationPolicyResolver{
			policies: map[int64]domain.CreationCadencePolicy{
				101: maturePolicy,
				102: canaryPolicy,
				103: conservativePolicy,
			},
			errByID: map[int64]error{
				104: errors.New("db unavailable"),
			},
		}
		adminCreationPolicyResolver = func(*Server) creationPolicyResolver { return stub }

		srv := &Server{now: func() time.Time { return fixedNow }}

		cases := []struct {
			name        string
			accountID   int64
			wantHourly  int
			wantDaily   int
			wantAccount int
			wantWeb     int
			wantMinSec  int
			wantTier    string
		}{
			{
				name:        "mature_optimal",
				accountID:   101,
				wantHourly:  30,
				wantDaily:   720,
				wantAccount: 26,
				wantWeb:     4,
				wantMinSec:  90,
				wantTier:    "mature_optimal",
			},
			{
				name:        "canary",
				accountID:   102,
				wantHourly:  31,
				wantDaily:   744,
				wantAccount: 27,
				wantWeb:     4,
				wantMinSec:  88,
				wantTier:    "canary",
			},
			{
				name:        "conservative",
				accountID:   103,
				wantHourly:  23,
				wantDaily:   552,
				wantAccount: 19,
				wantWeb:     4,
				wantMinSec:  120,
				wantTier:    "conservative",
			},
			{
				name:        "error_fallback_to_conservative",
				accountID:   104,
				wantHourly:  23,
				wantDaily:   552,
				wantAccount: 19,
				wantWeb:     4,
				wantMinSec:  120,
				wantTier:    "conservative",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dto := &adminAPIAutoCreationDTO{Enabled: true, Status: "scheduled"}
				srv.applyEffectiveCreationPolicyToDTO(context.Background(), tc.accountID, dto)
				if dto.HourlyLimit != tc.wantHourly ||
					dto.DailyLimit != tc.wantDaily ||
					dto.AccountHourlyLimit != tc.wantAccount ||
					dto.WebHourlyLimit != tc.wantWeb ||
					dto.MinIntervalSeconds != tc.wantMinSec ||
					dto.PolicyTier != tc.wantTier {
					t.Fatalf("got %+v, want hourly=%d daily=%d account=%d web=%d minSec=%d tier=%q",
						dto, tc.wantHourly, tc.wantDaily, tc.wantAccount, tc.wantWeb, tc.wantMinSec, tc.wantTier)
				}

				raw, err := json.Marshal(dto)
				if err != nil {
					t.Fatalf("json.Marshal: %v", err)
				}
				var decoded map[string]any
				if err := json.Unmarshal(raw, &decoded); err != nil {
					t.Fatalf("json.Unmarshal: %v", err)
				}
				for _, key := range []string{
					"hourly_limit", "daily_limit", "account_hourly_limit",
					"web_hourly_limit", "min_interval_seconds", "policy_tier",
				} {
					if _, exists := decoded[key]; !exists {
						t.Fatalf("expected JSON key %q in %s", key, string(raw))
					}
				}
			})
		}

		if !stub.lastNow.Equal(fixedNow) {
			t.Fatalf("lastNow = %v, want %v", stub.lastNow, fixedNow)
		}
	})

	t.Run("guards and omitempty backward compatibility", func(t *testing.T) {
		srvNilStore := &Server{now: func() time.Time { return fixedNow }}
		dto := &adminAPIAutoCreationDTO{}
		srvNilStore.applyEffectiveCreationPolicyToDTO(context.Background(), 101, dto)
		srvNilStore.applyEffectiveCreationPolicyToDTO(context.Background(), 0, dto)
		srvNilStore.applyEffectiveCreationPolicyToDTO(context.Background(), 101, nil)

		raw, err := json.Marshal(dto)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		for _, key := range []string{
			"hourly_limit", "daily_limit", "account_hourly_limit",
			"web_hourly_limit", "min_interval_seconds", "policy_tier",
		} {
			if _, exists := decoded[key]; exists {
				t.Fatalf("expected omitted JSON key %q when unset, got %s", key, string(raw))
			}
		}
	})
}

type stubBasePacingStore struct {
	listRows []domain.AccountPacing
	byID     map[int64]domain.AccountPacing
	setCalls int
}

func (s *stubBasePacingStore) ListAccountPacing(context.Context, time.Time) ([]domain.AccountPacing, error) {
	out := make([]domain.AccountPacing, len(s.listRows))
	copy(out, s.listRows)
	return out, nil
}

func (s *stubBasePacingStore) GetAccountPacing(_ context.Context, id int64, _ time.Time) (domain.AccountPacing, error) {
	row, ok := s.byID[id]
	if !ok {
		return domain.AccountPacing{}, store.ErrNotFound
	}
	return row, nil
}

func (s *stubBasePacingStore) SetAccountPacing(_ context.Context, id int64, mode string, _ time.Time, _ domain.AuditLog) error {
	s.setCalls++
	row, ok := s.byID[id]
	if !ok {
		return store.ErrNotFound
	}
	row.Mode = mode
	s.byID[id] = row
	return nil
}

type stubEnrichingPacingStore struct {
	*stubBasePacingStore
	enrichedIDs []int64
	enrichNow   time.Time
	enrichFn    func(domain.AccountPacing) domain.AccountPacing
}

func (s *stubEnrichingPacingStore) EnrichAccountPacingForPolicy(_ context.Context, row domain.AccountPacing, now time.Time) domain.AccountPacing {
	s.enrichedIDs = append(s.enrichedIDs, row.AccountID)
	s.enrichNow = now
	if s.enrichFn != nil {
		return s.enrichFn(row)
	}
	return row
}

func newTestAdminGrantSnapshot(adminID int64, allowed map[int64][]string) *adminGrantSnapshot {
	perms := make(map[int64]map[string]bool, len(allowed))
	for accountID, list := range allowed {
		set := make(map[string]bool, len(list))
		for _, perm := range list {
			set[perm] = true
		}
		perms[accountID] = set
	}
	return &adminGrantSnapshot{
		adminID:     adminID,
		configured:  true,
		permissions: perms,
	}
}

func TestAdminPacingEnricherPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixedNow := time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC)

	t.Run("adminSystemPacing enriches only granted rows and updates summary", func(t *testing.T) {
		origProvider := adminPacingStoreProvider
		t.Cleanup(func() { adminPacingStoreProvider = origProvider })

		base := &stubBasePacingStore{
			listRows: []domain.AccountPacing{
				{
					AccountID:                  11,
					AccountEmail:               "mature@icloud.com",
					Mode:                       "auto",
					PacingTier:                 "standard",
					IntervalMultiplier:         1.0,
					RecommendedIntervalSeconds: 157,
				},
				{
					AccountID:                  12,
					AccountEmail:               "denied@icloud.com",
					Mode:                       "auto",
					PacingTier:                 "cautious",
					IntervalMultiplier:         1.5,
					RecommendedIntervalSeconds: 235,
				},
			},
		}
		enricherStore := &stubEnrichingPacingStore{
			stubBasePacingStore: base,
			enrichFn: func(row domain.AccountPacing) domain.AccountPacing {
				row.RecommendedIntervalSeconds = 120
				row.PacingTier = "standard"
				return row
			},
		}
		adminPacingStoreProvider = func(*Server) adminPacingStore { return enricherStore }

		srv := &Server{now: func() time.Time { return fixedNow }}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/admin/api/v1/system/pacing", nil)
		c.Set(sessionKey, domain.Session{AdminID: 7, Username: "ops"})
		c.Set(adminGrantSnapshotKey, newTestAdminGrantSnapshot(7, map[int64][]string{
			11: {adminPermissionView},
		}))

		srv.adminSystemPacing(c)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		if len(enricherStore.enrichedIDs) != 1 || enricherStore.enrichedIDs[0] != 11 {
			t.Fatalf("expected enricher called only for granted account 11, got %v", enricherStore.enrichedIDs)
		}
		if !enricherStore.enrichNow.Equal(fixedNow) {
			t.Fatalf("enrichNow = %v, want %v", enricherStore.enrichNow, fixedNow)
		}

		var resp struct {
			Data struct {
				Summary map[string]int         `json:"summary"`
				Items   []domain.AccountPacing `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if len(resp.Data.Items) != 1 || resp.Data.Items[0].AccountID != 11 || resp.Data.Items[0].RecommendedIntervalSeconds != 120 {
			t.Fatalf("unexpected items: %+v", resp.Data.Items)
		}
		if resp.Data.Summary["total_accounts"] != 1 || resp.Data.Summary["standard"] != 1 || resp.Data.Summary["cautious"] != 0 {
			t.Fatalf("unexpected summary: %+v", resp.Data.Summary)
		}
	})

	t.Run("adminAccountPacing enriches updated row", func(t *testing.T) {
		origProvider := adminPacingStoreProvider
		t.Cleanup(func() { adminPacingStoreProvider = origProvider })

		base := &stubBasePacingStore{
			byID: map[int64]domain.AccountPacing{
				21: {
					AccountID:                  21,
					AccountEmail:               "single@icloud.com",
					Mode:                       "auto",
					PacingTier:                 "cautious",
					ReasonCode:                 "apple_throttle",
					IntervalMultiplier:         1.5,
					RecommendedIntervalSeconds: 235,
				},
			},
		}
		enricherStore := &stubEnrichingPacingStore{
			stubBasePacingStore: base,
			enrichFn: func(row domain.AccountPacing) domain.AccountPacing {
				row.IntervalMultiplier = 1.0
				row.RecommendedIntervalSeconds = 157
				return row
			},
		}
		adminPacingStoreProvider = func(*Server) adminPacingStore { return enricherStore }

		srv := &Server{now: func() time.Time { return fixedNow }}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Params = gin.Params{{Key: "id", Value: "21"}}
		c.Request = httptest.NewRequest(http.MethodPatch, "/admin/api/v1/accounts/21/pacing", bytes.NewBufferString(`{"mode":"auto"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(sessionKey, domain.Session{AdminID: 7, Username: "ops"})
		c.Set(adminGrantSnapshotKey, newTestAdminGrantSnapshot(7, map[int64][]string{
			21: {adminPermissionManageAccount},
		}))

		srv.adminAccountPacing(c)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		if base.setCalls != 1 {
			t.Fatalf("expected 1 SetAccountPacing call, got %d", base.setCalls)
		}
		if len(enricherStore.enrichedIDs) != 1 || enricherStore.enrichedIDs[0] != 21 {
			t.Fatalf("expected enricher called for account 21, got %v", enricherStore.enrichedIDs)
		}

		var resp struct {
			Data domain.AccountPacing `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if resp.Data.IntervalMultiplier != 1.0 || resp.Data.RecommendedIntervalSeconds != 157 {
			t.Fatalf("expected enriched pacing response, got %+v", resp.Data)
		}
	})

	t.Run("passthrough when store does not implement enricher", func(t *testing.T) {
		origProvider := adminPacingStoreProvider
		t.Cleanup(func() { adminPacingStoreProvider = origProvider })

		base := &stubBasePacingStore{
			listRows: []domain.AccountPacing{
				{AccountID: 31, PacingTier: "standard", RecommendedIntervalSeconds: 157},
			},
			byID: map[int64]domain.AccountPacing{
				31: {AccountID: 31, PacingTier: "standard", RecommendedIntervalSeconds: 157},
			},
		}
		adminPacingStoreProvider = func(*Server) adminPacingStore { return base }

		srv := &Server{now: func() time.Time { return fixedNow }}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/admin/api/v1/system/pacing", nil)
		c.Set(sessionKey, domain.Session{AdminID: 7, Username: "ops"})
		c.Set(adminGrantSnapshotKey, newTestAdminGrantSnapshot(7, map[int64][]string{
			31: {adminPermissionView},
		}))

		srv.adminSystemPacing(c)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Items []domain.AccountPacing `json:"items"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if len(resp.Data.Items) != 1 || resp.Data.Items[0].RecommendedIntervalSeconds != 157 {
			t.Fatalf("expected passthrough row, got %+v", resp.Data.Items)
		}
	})

	t.Run("adminSystemPacing prefers batch enricher over per-row enricher", func(t *testing.T) {
		origProvider := adminPacingStoreProvider
		t.Cleanup(func() { adminPacingStoreProvider = origProvider })

		type batchStub struct {
			*stubEnrichingPacingStore
			batchCalls int
			batchIDs   []int64
		}
		base := &stubBasePacingStore{
			listRows: []domain.AccountPacing{
				{AccountID: 41, PacingTier: "standard", RecommendedIntervalSeconds: 157},
				{AccountID: 42, PacingTier: "standard", RecommendedIntervalSeconds: 157},
				{AccountID: 43, PacingTier: "cautious", RecommendedIntervalSeconds: 235},
			},
		}
		single := &stubEnrichingPacingStore{stubBasePacingStore: base}
		bs := &batchStub{stubEnrichingPacingStore: single}
		// Wrap via local helper type implementing EnrichAccountPacingBatch.
		var batchCaller adminPacingStore = &testBatchPacingStore{
			stubEnrichingPacingStore: single,
			batchFn: func(_ context.Context, rows []domain.AccountPacing, _ time.Time) []domain.AccountPacing {
				bs.batchCalls++
				out := make([]domain.AccountPacing, len(rows))
				for i, row := range rows {
					bs.batchIDs = append(bs.batchIDs, row.AccountID)
					row.RecommendedIntervalSeconds = 120
					out[i] = row
				}
				return out
			},
		}
		adminPacingStoreProvider = func(*Server) adminPacingStore { return batchCaller }

		srv := &Server{now: func() time.Time { return fixedNow }}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/admin/api/v1/system/pacing", nil)
		c.Set(sessionKey, domain.Session{AdminID: 7, Username: "ops"})
		c.Set(adminGrantSnapshotKey, newTestAdminGrantSnapshot(7, map[int64][]string{
			41: {adminPermissionView},
			43: {adminPermissionView},
		}))

		srv.adminSystemPacing(c)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		if bs.batchCalls != 1 || len(single.enrichedIDs) != 0 {
			t.Fatalf("expected 1 batch call and 0 per-row calls, got batch=%d perRow=%d", bs.batchCalls, len(single.enrichedIDs))
		}
		if len(bs.batchIDs) != 2 || bs.batchIDs[0] != 41 || bs.batchIDs[1] != 43 {
			t.Fatalf("expected batch enricher called only for visible IDs [41 43], got %v", bs.batchIDs)
		}
	})
}

type testBatchPacingStore struct {
	*stubEnrichingPacingStore
	batchFn func(context.Context, []domain.AccountPacing, time.Time) []domain.AccountPacing
}

func (s *testBatchPacingStore) EnrichAccountPacingBatch(ctx context.Context, rows []domain.AccountPacing, now time.Time) []domain.AccountPacing {
	return s.batchFn(ctx, rows, now)
}
