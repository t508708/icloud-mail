package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func TestBatchJobWakeCoalesces(t *testing.T) {
	s := &Server{}
	for range 100 {
		s.notifyBatchJobs()
	}
	if len(s.batchWake) != 1 {
		t.Fatal("expected a single pending wake")
	}
	<-s.batchWake
	s.notifyBatchJobs()
	if len(s.batchWake) != 1 {
		t.Fatal("missed next wake")
	}
}

func TestBatchItemTimeoutFitsInsideClaimLease(t *testing.T) {
	for _, tc := range []struct {
		kind string
		want time.Duration
	}{
		{"account_sync", 30 * time.Second},
		{"account_doctor", 2 * time.Minute},
		{"alias_delete", 3 * time.Minute},
		{"alias_create", 5 * time.Minute},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			got := batchItemTimeout(tc.kind)
			if got != tc.want || got >= 15*time.Minute {
				t.Fatalf("timeout=%s want=%s, must finish before lease expiry", got, tc.want)
			}
		})
	}
}

type fakeBatchJobCreateStore struct {
	admins           map[int64]domain.Admin
	grants           map[int64][]store.AccountGrant
	grantsConfigured map[int64]bool
	accounts         map[int64]domain.Account
	aliases          map[int64]domain.Alias
	createdJobs      []store.BatchJob
	createdItems     [][]store.BatchJobItem
	accountLookups   int
}

func (f *fakeBatchJobCreateStore) ListAccountGrants(_ context.Context, adminID int64) ([]store.AccountGrant, error) {
	return append([]store.AccountGrant(nil), f.grants[adminID]...), nil
}

func (f *fakeBatchJobCreateStore) AccountGrantsConfigured(_ context.Context, adminID int64) (bool, error) {
	return f.grantsConfigured[adminID], nil
}

func (f *fakeBatchJobCreateStore) SetAccountGrant(_ context.Context, _ store.AccountGrant) error {
	return nil
}

func (f *fakeBatchJobCreateStore) DeleteAccountGrant(_ context.Context, _ int64, _ int64) error {
	return nil
}

func (f *fakeBatchJobCreateStore) GetAdminByID(_ context.Context, id int64) (domain.Admin, error) {
	adm, ok := f.admins[id]
	if !ok {
		return domain.Admin{}, store.ErrNotFound
	}
	return adm, nil
}

func (f *fakeBatchJobCreateStore) GetBatchJobByIdempotency(_ context.Context, _ int64, _ string) (store.BatchJob, error) {
	return store.BatchJob{}, store.ErrNotFound
}

func (f *fakeBatchJobCreateStore) GetBatchJob(_ context.Context, _ int64) (store.BatchJob, []store.BatchJobItem, error) {
	return store.BatchJob{}, nil, store.ErrNotFound
}

func (f *fakeBatchJobCreateStore) GetAlias(_ context.Context, id int64) (domain.Alias, error) {
	alias, ok := f.aliases[id]
	if !ok {
		return domain.Alias{}, store.ErrNotFound
	}
	return alias, nil
}

func (f *fakeBatchJobCreateStore) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	f.accountLookups++
	acc, ok := f.accounts[id]
	if !ok {
		return domain.Account{}, store.ErrNotFound
	}
	return acc, nil
}

func (f *fakeBatchJobCreateStore) GetMailGroup(_ context.Context, _ int64) (domain.MailGroup, error) {
	return domain.MailGroup{}, store.ErrNotFound
}

func (f *fakeBatchJobCreateStore) CreateBatchJob(_ context.Context, job store.BatchJob, items []store.BatchJobItem) (store.BatchJob, bool, error) {
	job.ID = int64(len(f.createdJobs) + 1)
	f.createdJobs = append(f.createdJobs, job)
	f.createdItems = append(f.createdItems, append([]store.BatchJobItem(nil), items...))
	return job, false, nil
}

func TestBatchJobCreateGlobalGrantWithExplicitAccountDenial(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newFixture := func() (*Server, *fakeBatchJobCreateStore) {
		st := &fakeBatchJobCreateStore{
			admins: map[int64]domain.Admin{
				7: {ID: 7, Username: "scoped-global", Disabled: false},
				8: {ID: 8, Username: "no-perm", Disabled: false},
			},
			grantsConfigured: map[int64]bool{7: true, 8: true},
			grants: map[int64][]store.AccountGrant{
				// Global grant with explicit denial on sensitive account 99.
				7: {
					{AdminID: 7, AccountID: 0, PermissionsJSON: `["view","manage_account","write_hme_family"]`},
					{AdminID: 7, AccountID: 99, PermissionsJSON: `[]`},
				},
				8: {},
			},
			accounts: map[int64]domain.Account{
				10: {ID: 10, Name: "normal-10"},
				20: {ID: 20, Name: "normal-20"},
				99: {ID: 99, Name: "sensitive-99"},
			},
			aliases: map[int64]domain.Alias{
				501: {ID: 501, AccountID: 10, Address: "ok@icloud.com"},
				599: {ID: 599, AccountID: 99, Address: "denied@icloud.com"},
			},
		}
		srv := &Server{
			logger: slog.New(slog.DiscardHandler),
			now:    time.Now,
		}
		return srv, st
	}

	invokeCreate := func(t *testing.T, srv *Server, st *fakeBatchJobCreateStore, adminID int64, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/batch-jobs", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		c.Request = req
		c.Set(sessionKey, domain.Session{AdminID: adminID, Username: st.admins[adminID].Username})
		snap, err := loadAdminGrantSnapshot(context.Background(), st, adminID)
		if err != nil {
			t.Fatal(err)
		}
		c.Set(adminGrantSnapshotKey, snap)
		srv.adminAPICreateBatchJobWithStore(c, st)
		return rec
	}

	t.Run("allows_inherited_accounts_under_global_grant_with_exclusion", func(t *testing.T) {
		srv, st := newFixture()
		rec := invokeCreate(t, srv, st, 7, map[string]any{
			"kind":            "account_sync",
			"idempotency_key": "batch-ok-1",
			"account_ids":     []int64{10, 20},
		})
		if rec.Code != http.StatusCreated {
			t.Fatalf("expected 201 Created for inherited accounts, got %d body=%s", rec.Code, rec.Body.String())
		}
		if len(st.createdJobs) != 1 || len(st.createdItems[0]) != 2 {
			t.Fatalf("expected 1 created job with 2 items, got jobs=%d", len(st.createdJobs))
		}
	})

	t.Run("allows_alias_delete_on_inherited_account", func(t *testing.T) {
		srv, st := newFixture()
		rec := invokeCreate(t, srv, st, 7, map[string]any{
			"kind":            "alias_delete",
			"idempotency_key": "batch-ok-alias-1",
			"alias_ids":       []int64{501},
		})
		if rec.Code != http.StatusCreated {
			t.Fatalf("expected 201 Created for inherited alias, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("denies_explicitly_excluded_account", func(t *testing.T) {
		srv, st := newFixture()
		rec := invokeCreate(t, srv, st, 7, map[string]any{
			"kind":            "account_sync",
			"idempotency_key": "batch-deny-99",
			"account_ids":     []int64{99},
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for excluded account 99, got %d body=%s", rec.Code, rec.Body.String())
		}
		if len(st.createdJobs) != 0 {
			t.Fatalf("must not create job for excluded account")
		}
	})

	t.Run("denies_mixed_inherited_and_excluded_accounts", func(t *testing.T) {
		srv, st := newFixture()
		rec := invokeCreate(t, srv, st, 7, map[string]any{
			"kind":            "account_sync",
			"idempotency_key": "batch-deny-mixed",
			"account_ids":     []int64{10, 99},
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for mixed accounts including 99, got %d body=%s", rec.Code, rec.Body.String())
		}
		if len(st.createdJobs) != 0 {
			t.Fatalf("must not create job for mixed batch containing excluded account")
		}
	})

	t.Run("denies_alias_under_excluded_account", func(t *testing.T) {
		srv, st := newFixture()
		rec := invokeCreate(t, srv, st, 7, map[string]any{
			"kind":            "alias_delete",
			"idempotency_key": "batch-deny-alias-599",
			"alias_ids":       []int64{599},
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for excluded alias 599, got %d body=%s", rec.Code, rec.Body.String())
		}
		if len(st.createdJobs) != 0 {
			t.Fatalf("must not create job for alias under excluded account")
		}
	})

	t.Run("aggregate_precheck_rejects_unprivileged_operator_before_lookups", func(t *testing.T) {
		srv, st := newFixture()
		rec := invokeCreate(t, srv, st, 8, map[string]any{
			"kind":            "account_sync",
			"idempotency_key": "batch-deny-none",
			"account_ids":     []int64{10},
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for unprivileged operator, got %d body=%s", rec.Code, rec.Body.String())
		}
		if st.accountLookups != 0 {
			t.Fatalf("aggregate precheck should short-circuit before account lookups, got %d", st.accountLookups)
		}
	})
}
