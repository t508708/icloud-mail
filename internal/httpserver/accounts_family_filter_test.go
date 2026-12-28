package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func TestAdminListAccountsAliasBucketAndFamilyStatusFilters(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	origPage := accountHealthListAccountsPageFunc
	origList := accountHealthListAccountsFunc
	origAllSig := accountHealthListSignalsFunc
	origByIDs := accountHealthListSignalsByIDsFunc
	origStates := accountHealthPageStatesFunc
	origTree := accountHealthResolveTreeMetaFunc
	origTreeStrict := accountHealthResolveTreeMetaStrictFunc
	defer func() {
		accountHealthListAccountsPageFunc = origPage
		accountHealthListAccountsFunc = origList
		accountHealthListSignalsFunc = origAllSig
		accountHealthListSignalsByIDsFunc = origByIDs
		accountHealthPageStatesFunc = origStates
		accountHealthResolveTreeMetaFunc = origTree
		accountHealthResolveTreeMetaStrictFunc = origTreeStrict
	}()

	allAccounts := []domain.Account{
		{ID: 1, Email: "org-open@icloud.com", Name: "OrgOpen", Enabled: true, MailboxType: domain.MailboxTypeICloud, AccountRole: domain.AccountRolePrimary, AliasCount: 120},
		{ID: 2, Email: "org-full@icloud.com", Name: "OrgFull", Enabled: true, MailboxType: domain.MailboxTypeICloud, AccountRole: domain.AccountRolePrimary, AliasCount: 745},
		{ID: 3, Email: "zero-free@icloud.com", Name: "ZeroFree", Enabled: true, MailboxType: domain.MailboxTypeICloud, AccountRole: domain.AccountRoleMember, AliasCount: 0},
		{ID: 4, Email: "full-free@icloud.com", Name: "FullFree", Enabled: true, MailboxType: domain.MailboxTypeICloud, AccountRole: domain.AccountRolePrimary, AliasCount: 740},
		{ID: 5, Email: "member-in@icloud.com", Name: "MemberIn", Enabled: true, MailboxType: domain.MailboxTypeICloud, AccountRole: domain.AccountRoleMember, AliasCount: 15},
		{ID: 6, Email: "custom@example.com", Name: "Custom", Enabled: true, MailboxType: domain.MailboxTypeCustom, EmailSuffix: "example.com", AccountRole: domain.AccountRolePrimary, AliasCount: 0},
	}

	treeMetaMap := map[int64]applefamily.AccountTreeMeta{
		1: {FamilyMembershipStatus: "organizer", FamilyMembersCount: 3, FamilyGroupKey: "g1", MarketCode: "CN", MarketLabel: "中国大陆"},
		2: {FamilyMembershipStatus: "organizer", FamilyMembersCount: 6, FamilyGroupKey: "g2", MarketCode: "CN", MarketLabel: "中国大陆"},
		3: {FamilyMembershipStatus: "not_joined", MarketCode: "CN", MarketLabel: "中国大陆"},
		4: {FamilyMembershipStatus: "not_joined", MarketCode: "CN", MarketLabel: "中国大陆"},
		5: {FamilyMembershipStatus: "member", FamilyGroupKey: "g1", FamilyOrganizerAccountID: 1, FamilyOrganizerEmail: "org-open@icloud.com", MarketCode: "CN", MarketLabel: "中国大陆"},
	}

	var treeResolveCalls atomic.Int64
	accountHealthListAccountsPageFunc = func(_ *Server, _ context.Context, filter store.AccountListFilter) (store.AccountPage, error) {
		start := min(filter.Offset, len(allAccounts))
		end := min(start+filter.Limit, len(allAccounts))
		return store.AccountPage{Items: allAccounts[start:end], Total: len(allAccounts)}, nil
	}
	accountHealthListAccountsFunc = func(_ *Server, _ context.Context) ([]domain.Account, error) {
		return append([]domain.Account(nil), allAccounts...), nil
	}
	accountHealthListSignalsFunc = func(_ *Server, _ context.Context, _ time.Time) (map[int64]store.AccountHealthSignals, error) {
		out := make(map[int64]store.AccountHealthSignals, len(allAccounts))
		for _, a := range allAccounts {
			out[a.ID] = store.AccountHealthSignals{AccountID: a.ID, NativeStatus: "authenticated"}
		}
		return out, nil
	}
	accountHealthListSignalsByIDsFunc = func(_ *Server, _ context.Context, _ time.Time, ids []int64) (map[int64]store.AccountHealthSignals, error) {
		out := make(map[int64]store.AccountHealthSignals, len(ids))
		for _, id := range ids {
			out[id] = store.AccountHealthSignals{AccountID: id, NativeStatus: "authenticated"}
		}
		return out, nil
	}
	accountHealthPageStatesFunc = func(_ *Server, _ context.Context, ids []int64) (map[int64]store.AccountPageState, error) {
		out := make(map[int64]store.AccountPageState, len(ids))
		for _, id := range ids {
			st := store.AccountPageState{NativeAuthenticated: id != 4, NativeStatus: "authenticated"}
			if id == 4 {
				st.NativeStatus = "login_required"
			}
			out[id] = st
		}
		return out, nil
	}
	var strictTreeErr error
	accountHealthResolveTreeMetaFunc = func(_ *Server, _ context.Context, accounts []domain.Account, _ func(int64) bool) map[int64]applefamily.AccountTreeMeta {
		treeResolveCalls.Add(1)
		out := make(map[int64]applefamily.AccountTreeMeta, len(accounts))
		for _, a := range accounts {
			if m, ok := treeMetaMap[a.ID]; ok {
				out[a.ID] = m
			}
		}
		return out
	}
	accountHealthResolveTreeMetaStrictFunc = func(_ *Server, _ context.Context, accounts []domain.Account, _ func(int64) bool) (map[int64]applefamily.AccountTreeMeta, error) {
		treeResolveCalls.Add(1)
		if strictTreeErr != nil {
			return nil, strictTreeErr
		}
		out := make(map[int64]applefamily.AccountTreeMeta, len(accounts))
		for _, a := range accounts {
			if m, ok := treeMetaMap[a.ID]; ok {
				out[a.ID] = m
			}
		}
		return out, nil
	}

	srv := &Server{
		now:    func() time.Time { return now },
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	runReq := func(rawQuery string) (int, []adminAPIAccountDTO, int) {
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
		srv.adminAPIListAccountsByHealth(c, "", "", "", 20, 0)
		if w.Code != http.StatusOK {
			return w.Code, nil, 0
		}
		var env struct {
			Data struct {
				Items      []adminAPIAccountDTO `json:"items"`
				Pagination struct {
					Total int `json:"total"`
				} `json:"pagination"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal response: %v body=%s", err, w.Body.String())
		}
		return w.Code, env.Data.Items, env.Data.Pagination.Total
	}

	// 1. Validation rejects invalid filter values with 400.
	if code, _, _ := runReq("alias_bucket=bogus"); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid alias_bucket, got %d", code)
	}
	if code, _, _ := runReq("family_status=bogus"); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid family_status, got %d", code)
	}

	// 2. Combined unassigned + zero aliases excludes custom mailboxes and resolves tree meta once.
	treeResolveCalls.Store(0)
	code, items, total := runReq("alias_bucket=zero&family_status=not_joined")
	if code != http.StatusOK || total != 1 || len(items) != 1 || items[0].ID != 3 {
		t.Fatalf("expected only account #3, got code=%d total=%d items=%+v", code, total, items)
	}
	if treeResolveCalls.Load() != 1 {
		t.Fatalf("expected single reused tree meta resolution, got %d", treeResolveCalls.Load())
	}
	if !items[0].NativeAuthenticated || items[0].NativeSessionStatus != "authenticated" {
		t.Fatalf("expected native status fields populated, got auth=%v status=%q", items[0].NativeAuthenticated, items[0].NativeSessionStatus)
	}

	// 3. under_740 + not_joined hides >=740 standalone account #4.
	code, items, total = runReq("alias_bucket=under_740&family_status=not_joined")
	if code != http.StatusOK || total != 1 || len(items) != 1 || items[0].ID != 3 {
		t.Fatalf("expected only #3 under <740 & not_joined, got code=%d total=%d items=%+v", code, total, items)
	}

	// 4. full_740 returns >=740 accounts (#2 and #4) and exposes login_required native status on #4.
	code, items, total = runReq("alias_bucket=full_740")
	if code != http.StatusOK || total != 2 || len(items) != 2 || items[0].ID != 2 || items[1].ID != 4 {
		t.Fatalf("expected #2 and #4 for full_740, got code=%d total=%d items=%+v", code, total, items)
	}
	if items[1].NativeAuthenticated || items[1].NativeSessionStatus != "login_required" {
		t.Fatalf("expected #4 native status login_required, got auth=%v status=%q", items[1].NativeAuthenticated, items[1].NativeSessionStatus)
	}

	// 5. organizer_open vs organizer_full vs member.
	if code, items, total = runReq("family_status=organizer_open"); code != http.StatusOK || total != 1 || items[0].ID != 1 {
		t.Fatalf("expected only #1 for organizer_open, got code=%d total=%d items=%+v", code, total, items)
	}
	if code, items, total = runReq("family_status=organizer_full"); code != http.StatusOK || total != 1 || items[0].ID != 2 {
		t.Fatalf("expected only #2 for organizer_full, got code=%d total=%d items=%+v", code, total, items)
	}
	if code, items, total = runReq("family_status=member"); code != http.StatusOK || total != 1 || items[0].ID != 5 {
		t.Fatalf("expected only #5 for member, got code=%d total=%d items=%+v", code, total, items)
	}

	// 6. Strict tree meta failure during family_status filter must return 500 rather than silently misclassifying accounts.
	strictTreeErr = errors.New("simulated family tree store failure")
	if code, _, _ := runReq("family_status=not_joined"); code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when strict tree meta lookup fails, got %d", code)
	}
	strictTreeErr = nil
}
