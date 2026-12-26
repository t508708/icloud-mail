package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/domain"
	mailfetch "icloud-api/internal/mail"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type fakeBatchAccountStore struct {
	mu               sync.Mutex
	nextID           int64
	accounts         map[int64]domain.Account
	aliasEmails      map[string]int64
	aliasCounts      map[int64]int
	receivers        []store.MailReceiver
	createErrByEmail map[string]error
	deleteErrByID    map[int64]error

	createdEmails      []string
	deletedOrder       []int64
	createManualEgress []bool
	lookupManualEgress []bool
	listManualEgress   []bool
	countManualEgress  []bool
	deleteManualEgress []bool
	callEvents         []string
}

func newFakeBatchAccountStore() *fakeBatchAccountStore {
	return &fakeBatchAccountStore{
		nextID:           100,
		accounts:         make(map[int64]domain.Account),
		aliasEmails:      make(map[string]int64),
		aliasCounts:      make(map[int64]int),
		createErrByEmail: make(map[string]error),
		deleteErrByID:    make(map[int64]error),
	}
}

func (f *fakeBatchAccountStore) seedAccount(acc domain.Account) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if acc.ID <= 0 {
		f.nextID++
		acc.ID = f.nextID
	} else if acc.ID >= f.nextID {
		f.nextID = acc.ID + 1
	}
	acc.Email = domain.NormalizeEmail(acc.Email)
	if acc.MailboxType == "" {
		acc.MailboxType = domain.MailboxTypeICloud
	}
	if acc.AccountRole == "" {
		acc.AccountRole = domain.AccountRolePrimary
	}
	f.accounts[acc.ID] = acc
}

func (f *fakeBatchAccountStore) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	acc, ok := f.accounts[id]
	if !ok {
		return domain.Account{}, store.ErrNotFound
	}
	return acc, nil
}

func (f *fakeBatchAccountStore) GetAccountByEmail(_ context.Context, email string) (domain.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	norm := domain.NormalizeEmail(email)
	for _, acc := range f.accounts {
		if domain.NormalizeEmail(acc.Email) == norm {
			return acc, nil
		}
	}
	return domain.Account{}, store.ErrNotFound
}

func (f *fakeBatchAccountStore) ListAccounts(ctx context.Context) ([]domain.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listManualEgress = append(f.listManualEgress, netproxy.ManualEgress(ctx))
	out := make([]domain.Account, 0, len(f.accounts))
	for _, acc := range f.accounts {
		out = append(out, acc)
	}
	slices.SortFunc(out, func(a, b domain.Account) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		default:
			return 0
		}
	})
	return out, nil
}

func (f *fakeBatchAccountStore) CreateAccount(ctx context.Context, acc domain.Account) (domain.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createManualEgress = append(f.createManualEgress, netproxy.ManualEgress(ctx))
	norm := domain.NormalizeEmail(acc.Email)
	if err, ok := f.createErrByEmail[norm]; ok {
		return domain.Account{}, err
	}
	for _, existing := range f.accounts {
		if domain.NormalizeEmail(existing.Email) == norm {
			return domain.Account{}, errors.New("ERROR: duplicate key value violates unique constraint \"accounts_email_key\"")
		}
	}
	if _, aliasTaken := f.aliasEmails[norm]; aliasTaken {
		return domain.Account{}, store.ErrAliasIdentityConflict
	}
	f.nextID++
	acc.ID = f.nextID
	acc.Email = norm
	if acc.AutoLogin != nil {
		cp := *acc.AutoLogin
		cp.AccountID = acc.ID
		acc.AutoLogin = &cp
	}
	f.accounts[acc.ID] = acc
	f.createdEmails = append(f.createdEmails, acc.Email)
	return acc, nil
}

func (f *fakeBatchAccountStore) DeleteAccount(ctx context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteManualEgress = append(f.deleteManualEgress, netproxy.ManualEgress(ctx))
	f.callEvents = append(f.callEvents, fmt.Sprintf("delete:%d", id))
	if err, ok := f.deleteErrByID[id]; ok {
		return err
	}
	if _, ok := f.accounts[id]; !ok {
		return store.ErrNotFound
	}
	delete(f.accounts, id)
	f.deletedOrder = append(f.deletedOrder, id)
	return nil
}

func (f *fakeBatchAccountStore) ListAliases(ctx context.Context, accountIDs ...int64) ([]domain.Alias, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.countManualEgress = append(f.countManualEgress, netproxy.ManualEgress(ctx))
	out := make([]domain.Alias, 0)
	for _, id := range accountIDs {
		for n := 0; n < f.aliasCounts[id]; n++ {
			out = append(out, domain.Alias{
				ID:        id*1000 + int64(n+1),
				AccountID: id,
				Address:   fmt.Sprintf("alias-%d-%d@icloud.com", id, n+1),
			})
		}
	}
	return out, nil
}

func (f *fakeBatchAccountStore) ListMailReceivers(_ context.Context) ([]store.MailReceiver, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]store.MailReceiver, len(f.receivers))
	copy(out, f.receivers)
	return out, nil
}

// fakeBatchAccountStoreWithFastPaths 同时实现包 A 的高速批量查询接口。
type fakeBatchAccountStoreWithFastPaths struct {
	*fakeBatchAccountStore
	emailLookupCalls int
	aliasCountCalls  int
}

func (f *fakeBatchAccountStoreWithFastPaths) FindExistingAccountAndAliasEmails(ctx context.Context, emails []string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emailLookupCalls++
	f.lookupManualEgress = append(f.lookupManualEgress, netproxy.ManualEgress(ctx))
	out := make(map[string]string)
	for _, raw := range emails {
		norm := domain.NormalizeEmail(raw)
		if norm == "" {
			continue
		}
		matched := false
		for _, acc := range f.accounts {
			if domain.NormalizeEmail(acc.Email) == norm {
				out[norm] = "account"
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		if _, ok := f.aliasEmails[norm]; ok {
			out[norm] = "alias"
		}
	}
	return out, nil
}

func (f *fakeBatchAccountStoreWithFastPaths) CountAliasesByAccountIDs(ctx context.Context, ids []int64) (map[int64]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.aliasCountCalls++
	f.countManualEgress = append(f.countManualEgress, netproxy.ManualEgress(ctx))
	out := make(map[int64]int, len(ids))
	for _, id := range ids {
		if n, ok := f.aliasCounts[id]; ok {
			out[id] = n
		}
	}
	return out, nil
}

type fakeBatchFamilyTarget struct {
	mu                sync.Mutex
	treeMeta          map[int64]applefamily.AccountTreeMeta
	probedIDs         [][]int64
	preparedIDs       []int64
	cleanedIDs        []int64
	eventRecorder     *fakeBatchAccountStore
	resolveAllowCalls int
}

func (f *fakeBatchFamilyTarget) ResolveAccountsTreeMeta(_ context.Context, accounts []domain.Account, allowed func(int64) bool) map[int64]applefamily.AccountTreeMeta {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[int64]applefamily.AccountTreeMeta, len(accounts))
	for _, acc := range accounts {
		meta, ok := f.treeMeta[acc.ID]
		if !ok {
			continue
		}
		if allowed != nil && meta.FamilyOrganizerAccountID > 0 {
			f.resolveAllowCalls++
			if !allowed(meta.FamilyOrganizerAccountID) {
				meta.FamilyOrganizerAccountID = 0
				meta.FamilyOrganizerEmail = ""
			}
		}
		out[acc.ID] = meta
	}
	return out
}

func (f *fakeBatchFamilyTarget) ScheduleProxyEgressProbes(ids []int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := append([]int64(nil), ids...)
	f.probedIDs = append(f.probedIDs, cp)
}

func (f *fakeBatchFamilyTarget) PrepareDeletedAccountCleanup(_ context.Context, acc domain.Account) func(context.Context) {
	f.mu.Lock()
	f.preparedIDs = append(f.preparedIDs, acc.ID)
	if f.eventRecorder != nil {
		f.eventRecorder.mu.Lock()
		f.eventRecorder.callEvents = append(f.eventRecorder.callEvents, fmt.Sprintf("prepare_cleanup:%d", acc.ID))
		f.eventRecorder.mu.Unlock()
	}
	f.mu.Unlock()
	return func(context.Context) {
		f.mu.Lock()
		f.cleanedIDs = append(f.cleanedIDs, acc.ID)
		if f.eventRecorder != nil {
			f.eventRecorder.mu.Lock()
			f.eventRecorder.callEvents = append(f.eventRecorder.callEvents, fmt.Sprintf("run_cleanup:%d", acc.ID))
			f.eventRecorder.mu.Unlock()
		}
		f.mu.Unlock()
	}
}

type fakeBatchHMESync struct {
	HMESyncService
	mu                sync.Mutex
	batchNotifiedIDs  [][]int64
	singleNotifiedIDs []int64
	evictedTransports []int64
	evictedRuntimes   []int64
}

func (f *fakeBatchHMESync) NotifyAutomaticLogins(ids []int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.batchNotifiedIDs = append(f.batchNotifiedIDs, append([]int64(nil), ids...))
}

func (f *fakeBatchHMESync) NotifyAutomaticLogin(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.singleNotifiedIDs = append(f.singleNotifiedIDs, id)
}

func (f *fakeBatchHMESync) EvictAccountTransport(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evictedTransports = append(f.evictedTransports, id)
}

func (f *fakeBatchHMESync) EvictRuntimeAccount(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evictedRuntimes = append(f.evictedRuntimes, id)
	return nil
}

type recordedReceiverEvict struct {
	accountID   int64
	receiverIDs []int64
}

type fakeBatchMailSyncObserver struct {
	mu             sync.Mutex
	evictedSingle  []int64
	evictedWithRec []recordedReceiverEvict
}

func (f *fakeBatchMailSyncObserver) ConnectionMetrics() mailfetch.ConnectionMetrics {
	return mailfetch.ConnectionMetrics{}
}

func (f *fakeBatchMailSyncObserver) EvictAccountConnection(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evictedSingle = append(f.evictedSingle, id)
}

func (f *fakeBatchMailSyncObserver) EvictAccountConnectionWithReceivers(id int64, receiverIDs []int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evictedWithRec = append(f.evictedWithRec, recordedReceiverEvict{
		accountID:   id,
		receiverIDs: append([]int64(nil), receiverIDs...),
	})
}

func newTestBatchCipher(t *testing.T) *secure.Cipher {
	t.Helper()
	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x5A}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	return cipher
}

type fakeBatchGrantRepo struct {
	configured bool
	rows       []store.AccountGrant
}

func (r *fakeBatchGrantRepo) ListAccountGrants(_ context.Context, _ int64) ([]store.AccountGrant, error) {
	return r.rows, nil
}

func (r *fakeBatchGrantRepo) AccountGrantsConfigured(_ context.Context, _ int64) (bool, error) {
	return r.configured, nil
}

func (r *fakeBatchGrantRepo) SetAccountGrant(_ context.Context, _ store.AccountGrant) error {
	return nil
}

func (r *fakeBatchGrantRepo) DeleteAccountGrant(_ context.Context, _, _ int64) error {
	return nil
}

func newBatchAdminSnapshot(adminID int64, configured bool, perms map[int64][]string) *adminGrantSnapshot {
	permMap := make(map[int64]map[string]bool, len(perms))
	rows := make([]store.AccountGrant, 0, len(perms))
	for scopeID, list := range perms {
		m := make(map[string]bool, len(list))
		for _, p := range list {
			m[p] = true
		}
		permMap[scopeID] = m
		raw, _ := json.Marshal(list)
		rows = append(rows, store.AccountGrant{
			AccountID:       scopeID,
			AdminID:         adminID,
			PermissionsJSON: string(raw),
		})
	}
	return &adminGrantSnapshot{
		adminID:     adminID,
		configured:  configured,
		permissions: permMap,
		rows:        rows,
	}
}

func newBatchAccountsTestRouter(s *Server, snapshot *adminGrantSnapshot, injectManualEgress bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/admin/api/v1")
	var grantRepo adminGrantRepository = &fakeBatchGrantRepo{}
	if snapshot != nil {
		grantRepo = &fakeBatchGrantRepo{
			configured: snapshot.configured,
			rows:       snapshot.rows,
		}
	}
	api.Use(func(c *gin.Context) {
		if injectManualEgress {
			c.Request = c.Request.WithContext(netproxy.WithManualEgress(c.Request.Context()))
		}
		c.Set(sessionKey, domain.Session{AdminID: 7, Username: "ops-admin"})
		c.Next()
	})
	api.Use(s.adminAPIResourceAuthorizationWithRepository(grantRepo))
	api.POST("/accounts/batch", s.adminAPIBatchCreateAccounts)
	api.POST("/accounts/batch-delete", s.adminAPIBatchDeleteAccounts)
	api.DELETE("/accounts/:id", s.adminAPIDeleteAccount)
	return r
}

func newBatchTestServer(t *testing.T, st adminAccountBatchStore, fam any, hme HMESyncService, obs MailSyncObserver) *Server {
	t.Helper()
	return &Server{
		shutdown:          make(chan struct{}),
		accountBatchStore: st,
		batchFamilyTarget: fam,
		hmeSync:           hme,
		mailSyncObserver:  obs,
		cipher:            newTestBatchCipher(t),
		logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		now:               func() time.Time { return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC) },
	}
}

func doJSONRequest(r http.Handler, method, path string, body []byte) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

func TestAdminRoutePolicyBatchAccounts(t *testing.T) {
	batchCreate := adminResourceRoutePolicy(http.MethodPost, "/accounts/batch")
	if !batchCreate.global || batchCreate.aggregate || batchCreate.account || !slices.Equal(batchCreate.permissions, []string{adminPermissionManageAccount}) {
		t.Fatalf("POST /accounts/batch policy mismatch: %+v", batchCreate)
	}
	batchCreatePrefixed := adminResourceRoutePolicy(http.MethodPost, "/admin/api/v1/accounts/batch")
	if !batchCreatePrefixed.global || !slices.Equal(batchCreatePrefixed.permissions, []string{adminPermissionManageAccount}) {
		t.Fatalf("prefixed POST /accounts/batch policy mismatch: %+v", batchCreatePrefixed)
	}

	batchDelete := adminResourceRoutePolicy(http.MethodPost, "/accounts/batch-delete")
	if !batchDelete.aggregate || batchDelete.global || batchDelete.account || !slices.Equal(batchDelete.permissions, []string{adminPermissionManageAccount}) {
		t.Fatalf("POST /accounts/batch-delete policy mismatch: %+v", batchDelete)
	}
	batchDeletePrefixed := adminResourceRoutePolicy(http.MethodPost, "/admin/api/v1/accounts/batch-delete")
	if !batchDeletePrefixed.aggregate || !slices.Equal(batchDeletePrefixed.permissions, []string{adminPermissionManageAccount}) {
		t.Fatalf("prefixed POST /accounts/batch-delete policy mismatch: %+v", batchDeletePrefixed)
	}

	singleDelete := adminResourceRoutePolicy(http.MethodDelete, "/accounts/:id")
	if !singleDelete.account || singleDelete.global || singleDelete.aggregate {
		t.Fatalf("DELETE /accounts/:id policy unexpectedly altered: %+v", singleDelete)
	}

	// 受限操作员仅有单账号 manage_account：禁止访问 global 的 /accounts/batch，允许进入 aggregate 的 /accounts/batch-delete。
	baseStore := newFakeBatchAccountStore()
	baseStore.seedAccount(domain.Account{ID: 10, Email: "a@icloud.com", Enabled: true})
	srv := newBatchTestServer(t, baseStore, nil, nil, nil)

	scopedSnap := newBatchAdminSnapshot(7, true, map[int64][]string{
		10: {adminPermissionManageAccount},
	})
	scopedRouter := newBatchAccountsTestRouter(srv, scopedSnap, false)

	wCreate := doJSONRequest(scopedRouter, http.MethodPost, "/admin/api/v1/accounts/batch", []byte(`{"items":[{"email":"x@icloud.com"}]}`))
	if wCreate.Code != http.StatusForbidden {
		t.Fatalf("scoped operator POST /accounts/batch status=%d want 403 body=%s", wCreate.Code, wCreate.Body.String())
	}

	wDelete := doJSONRequest(scopedRouter, http.MethodPost, "/admin/api/v1/accounts/batch-delete", []byte(`{"account_ids":[10],"dry_run":true}`))
	if wDelete.Code != http.StatusOK {
		t.Fatalf("scoped operator POST /accounts/batch-delete status=%d want 200 body=%s", wDelete.Code, wDelete.Body.String())
	}

	// 仅拥有 view 权限的操作员：禁止进入 /accounts/batch-delete。
	viewOnlySnap := newBatchAdminSnapshot(7, true, map[int64][]string{
		10: {adminPermissionView},
	})
	viewOnlyRouter := newBatchAccountsTestRouter(srv, viewOnlySnap, false)
	wDeleteDenied := doJSONRequest(viewOnlyRouter, http.MethodPost, "/admin/api/v1/accounts/batch-delete", []byte(`{"account_ids":[10],"dry_run":true}`))
	if wDeleteDenied.Code != http.StatusForbidden {
		t.Fatalf("view-only operator POST /accounts/batch-delete status=%d want 403 body=%s", wDeleteDenied.Code, wDeleteDenied.Body.String())
	}
}

func TestPrepareAccountAutoLoginDisabledPassword(t *testing.T) {
	srv := newBatchTestServer(t, nil, nil, nil, nil)
	ctx := context.Background()
	disabled := false
	enabled := true

	icloudAcc := domain.Account{
		Email:       "user@icloud.com",
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeNative,
	}

	// 1. disabled + 仅传密码（不传 CodeURL/CodeSource/Region）-> 默认 global + trusted_device_local，加密保存且 Enabled=false。
	cfg, msg, err := srv.prepareAccountAutoLogin(ctx, &adminAPIAutoLoginInput{
		Enabled:  &disabled,
		Password: "MySecretPassword#1",
	}, icloudAcc, domain.Account{})
	if err != nil || msg != "" {
		t.Fatalf("prepareAccountAutoLogin disabled+password unexpected err=%v msg=%q", err, msg)
	}
	if cfg == nil {
		t.Fatalf("expected non-nil config")
	}
	if cfg.Enabled {
		t.Fatalf("expected Enabled=false")
	}
	if cfg.Region != "global" {
		t.Fatalf("region=%q want global", cfg.Region)
	}
	if cfg.CodeSource != domain.AutoLoginCodeSourceTrustedDeviceLocal {
		t.Fatalf("codeSource=%q want %q", cfg.CodeSource, domain.AutoLoginCodeSourceTrustedDeviceLocal)
	}
	if cfg.CredentialsCiphertext == "" {
		t.Fatalf("expected encrypted credentials ciphertext")
	}
	creds, decErr := srv.cipher.DecryptAccountAutoLogin(icloudAcc.LoginID(), cfg.CredentialsCiphertext)
	if decErr != nil {
		t.Fatalf("DecryptAccountAutoLogin: %v", decErr)
	}
	if creds.Password != "MySecretPassword#1" || creds.CodeURL != "" || creds.CodeSource != domain.AutoLoginCodeSourceTrustedDeviceLocal {
		t.Fatalf("unexpected decrypted creds: %+v", creds)
	}
	if srv.autoLoginNeedsApproveSignin(ctx, cfg) {
		t.Fatalf("disabled config must not require approve_signin")
	}

	// 2. disabled + 非 iCloud 传密码 -> 拒绝。
	customAcc := domain.Account{
		Email:       "custom@example.com",
		MailboxType: domain.MailboxTypeCustom,
		EmailSuffix: "example.com",
		ReceiveMode: domain.ReceiveModeNone,
	}
	_, msg, err = srv.prepareAccountAutoLogin(ctx, &adminAPIAutoLoginInput{
		Enabled:  &disabled,
		Password: "secret",
	}, customAcc, domain.Account{})
	if err != nil || msg != "自动保活凭据仅适用于 iCloud 账号" {
		t.Fatalf("non-icloud disabled+password got err=%v msg=%q", err, msg)
	}

	// 3. disabled + 无密码无 CodeURL -> 早退不加密。
	cfgEmpty, msg, err := srv.prepareAccountAutoLogin(ctx, &adminAPIAutoLoginInput{
		Enabled: &disabled,
		Region:  "cn",
	}, icloudAcc, domain.Account{})
	if err != nil || msg != "" || cfgEmpty == nil || cfgEmpty.Enabled || cfgEmpty.CredentialsCiphertext != "" || cfgEmpty.Region != "cn" {
		t.Fatalf("disabled empty input unexpected result: cfg=%+v msg=%q err=%v", cfgEmpty, msg, err)
	}

	// 4. disabled + trusted_device_local 传 CodeURL -> 禁止。
	_, msg, err = srv.prepareAccountAutoLogin(ctx, &adminAPIAutoLoginInput{
		Enabled:    &disabled,
		CodeSource: domain.AutoLoginCodeSourceTrustedDeviceLocal,
		Password:   "secret",
		CodeURL:    "https://otp.example.com/code",
	}, icloudAcc, domain.Account{})
	if err != nil || msg != "本地受信任设备接码请留空接码链接" {
		t.Fatalf("trusted_device_local with code_url got err=%v msg=%q", err, msg)
	}

	// 5. disabled + external_url 传非法 CodeURL -> 仍严格校验 URL。
	_, msg, err = srv.prepareAccountAutoLogin(ctx, &adminAPIAutoLoginInput{
		Enabled:    &disabled,
		CodeSource: domain.AutoLoginCodeSourceURL,
		Password:   "secret",
		CodeURL:    "http://127.0.0.1/otp",
	}, icloudAcc, domain.Account{})
	if err != nil || !strings.Contains(msg, "接码链接格式无效") {
		t.Fatalf("disabled invalid code_url got err=%v msg=%q", err, msg)
	}

	// 6. disabled + trusted_device_local 传非法 FallbackCodeURL -> 仍严格校验 URL。
	badFallback := "http://localhost:8080/fallback"
	_, msg, err = srv.prepareAccountAutoLogin(ctx, &adminAPIAutoLoginInput{
		Enabled:         &disabled,
		CodeSource:      domain.AutoLoginCodeSourceTrustedDeviceLocal,
		Password:        "secret",
		FallbackCodeURL: &badFallback,
	}, icloudAcc, domain.Account{})
	if err != nil || !strings.Contains(msg, "备用接码链接格式无效") {
		t.Fatalf("disabled invalid fallback_code_url got err=%v msg=%q", err, msg)
	}

	// 7. enabled + external_url 缺少 CodeURL -> 仍强制必填。
	_, msg, err = srv.prepareAccountAutoLogin(ctx, &adminAPIAutoLoginInput{
		Enabled:    &enabled,
		Region:     "global",
		CodeSource: domain.AutoLoginCodeSourceURL,
		Password:   "secret",
	}, icloudAcc, domain.Account{})
	if err != nil || !strings.Contains(msg, "开启自动保活时") {
		t.Fatalf("enabled external_url missing code_url got err=%v msg=%q", err, msg)
	}

	// 8. enabled + trusted_device_local -> autoLoginNeedsApproveSignin 为 true。
	cfgLocalOn, msg, err := srv.prepareAccountAutoLogin(ctx, &adminAPIAutoLoginInput{
		Enabled:    &enabled,
		Region:     "global",
		CodeSource: domain.AutoLoginCodeSourceTrustedDeviceLocal,
		Password:   "secret",
	}, icloudAcc, domain.Account{})
	if err != nil || msg != "" {
		t.Fatalf("enabled trusted_device_local got err=%v msg=%q", err, msg)
	}
	if !srv.autoLoginNeedsApproveSignin(ctx, cfgLocalOn) {
		t.Fatalf("enabled trusted_device_local must require approve_signin")
	}

	// 9. enabled + external_url -> autoLoginNeedsApproveSignin 为 false。
	cfgURLOn, msg, err := srv.prepareAccountAutoLogin(ctx, &adminAPIAutoLoginInput{
		Enabled:    &enabled,
		Region:     "global",
		CodeSource: domain.AutoLoginCodeSourceURL,
		Password:   "secret",
		CodeURL:    "https://otp.example.com/code",
	}, icloudAcc, domain.Account{})
	if err != nil || msg != "" {
		t.Fatalf("enabled external_url got err=%v msg=%q", err, msg)
	}
	if srv.autoLoginNeedsApproveSignin(ctx, cfgURLOn) {
		t.Fatalf("enabled external_url must not require approve_signin when no local device")
	}
}

func TestAdminAccountsBatchCreate(t *testing.T) {
	globalFullSnap := newBatchAdminSnapshot(7, true, map[int64][]string{
		0: {adminPermissionManageAccount, adminPermissionApproveSignin},
	})

	t.Run("dry_run_defaults_and_disabled_password", func(t *testing.T) {
		baseStore := newFakeBatchAccountStore()
		fastStore := &fakeBatchAccountStoreWithFastPaths{fakeBatchAccountStore: baseStore}
		fam := &fakeBatchFamilyTarget{}
		hme := &fakeBatchHMESync{}
		srv := newBatchTestServer(t, fastStore, fam, hme, nil)
		router := newBatchAccountsTestRouter(srv, globalFullSnap, true)

		body := `{
			"dry_run": true,
			"on_duplicate": "skip",
			"defaults": {
				"account_role": "member",
				"enabled": false,
				"receive_mode": "apple_native",
				"region": "cn",
				"auto_login_enabled": false
			},
			"items": [
				{
					"name": "子号1",
					"email": "MemberOne@iCloud.com",
					"auto_login": {
						"password": "Pass#Member1"
					}
				},
				{
					"name": "主号1",
					"email": "primary1@icloud.com",
					"account_role": "primary",
					"enabled": true
				}
			]
		}`
		w := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch", []byte(body))
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d want 200 body=%s", w.Code, w.Body.String())
		}
		var env struct {
			Data adminAPIBatchCreateAccountsResponse `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if !env.Data.DryRun || env.Data.Requested != 2 || env.Data.Ready != 2 || env.Data.Created != 0 || env.Data.Skipped != 0 || env.Data.Failed != 0 {
			t.Fatalf("unexpected dry_run summary: %+v", env.Data)
		}
		if env.Data.Results[0].Email != "memberone@icloud.com" || env.Data.Results[0].AccountRole != "member" || env.Data.Results[0].Status != "ready" {
			t.Fatalf("unexpected result[0]: %+v", env.Data.Results[0])
		}
		if env.Data.Results[1].AccountRole != "primary" || env.Data.Results[1].Status != "ready" {
			t.Fatalf("unexpected result[1]: %+v", env.Data.Results[1])
		}
		if len(baseStore.createdEmails) != 0 || len(fam.probedIDs) != 0 || len(hme.batchNotifiedIDs) != 0 {
			t.Fatalf("dry_run must have zero side effects")
		}
		if len(baseStore.lookupManualEgress) != 1 || baseStore.lookupManualEgress[0] {
			t.Fatalf("lookup ctx must strip ManualEgress: %+v", baseStore.lookupManualEgress)
		}
	})

	t.Run("skip_fail_abort_dedupe_probes_autologin_and_manual_egress_strip", func(t *testing.T) {
		baseStore := newFakeBatchAccountStore()
		baseStore.seedAccount(domain.Account{ID: 1, Email: "exists@icloud.com", Enabled: true})
		baseStore.aliasEmails["alias@icloud.com"] = 1
		fastStore := &fakeBatchAccountStoreWithFastPaths{fakeBatchAccountStore: baseStore}
		fam := &fakeBatchFamilyTarget{}
		hme := &fakeBatchHMESync{}
		srv := newBatchTestServer(t, fastStore, fam, hme, nil)
		router := newBatchAccountsTestRouter(srv, globalFullSnap, true)

		// 1. on_duplicate=abort + 含校验错误 -> 400 + details.results + 零写入。
		abortInvalidBody := `{
			"on_duplicate": "abort",
			"items": [
				{"email": "valid1@icloud.com"},
				{"email": "not-an-email"}
			]
		}`
		wAbortInvalid := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch", []byte(abortInvalidBody))
		if wAbortInvalid.Code != http.StatusBadRequest {
			t.Fatalf("abort invalid status=%d want 400 body=%s", wAbortInvalid.Code, wAbortInvalid.Body.String())
		}
		if !strings.Contains(wAbortInvalid.Body.String(), "VALIDATION_FAILED") || !strings.Contains(wAbortInvalid.Body.String(), `"results"`) {
			t.Fatalf("abort invalid body missing details.results: %s", wAbortInvalid.Body.String())
		}
		if len(baseStore.createdEmails) != 0 {
			t.Fatalf("abort invalid must write 0 accounts")
		}

		// 2. on_duplicate=abort + 仅重复 -> 409 ACCOUNT_EXISTS + details.results + 零写入。
		abortDupBody := `{
			"on_duplicate": "abort",
			"items": [
				{"email": "valid2@icloud.com"},
				{"email": "exists@icloud.com"}
			]
		}`
		wAbortDup := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch", []byte(abortDupBody))
		if wAbortDup.Code != http.StatusConflict {
			t.Fatalf("abort dup status=%d want 409 body=%s", wAbortDup.Code, wAbortDup.Body.String())
		}
		if !strings.Contains(wAbortDup.Body.String(), "ACCOUNT_EXISTS") || !strings.Contains(wAbortDup.Body.String(), `"results"`) {
			t.Fatalf("abort dup body missing details.results: %s", wAbortDup.Body.String())
		}
		if len(baseStore.createdEmails) != 0 {
			t.Fatalf("abort dup must write 0 accounts")
		}

		// 3. on_duplicate=skip：含批内去重、库内主号冲突、库内别名冲突、禁用账号存加密密码、启用账号开启保活、启用账号仅存密码。
		skipBody := `{
			"on_duplicate": "skip",
			"defaults": {
				"region": "global",
				"receive_mode": "apple_native"
			},
			"items": [
				{
					"name": "启用且开保活",
					"email": "FreshAuto@iCloud.com",
					"enabled": true,
					"auto_login": {
						"enabled": true,
						"code_source": "external_url",
						"password": "Pass#Auto",
						"code_url": "https://otp.example.com/fresh"
					}
				},
				{
					"name": "批内重复",
					"email": "freshauto@icloud.com"
				},
				{
					"name": "已存在主号",
					"email": "exists@icloud.com"
				},
				{
					"name": "已存在别名",
					"email": "alias@icloud.com"
				},
				{
					"name": "启用仅存密码",
					"email": "enabled-pwd@icloud.com",
					"enabled": true,
					"auto_login": {
						"password": "Pass#SavedOnly"
					}
				},
				{
					"name": "禁用存加密密码",
					"email": "disabled-pwd@icloud.com",
					"enabled": false,
					"account_role": "member",
					"auto_login": {
						"password": "Pass#Disabled"
					}
				}
			]
		}`
		wSkip := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch", []byte(skipBody))
		if wSkip.Code != http.StatusOK {
			t.Fatalf("skip status=%d want 200 body=%s", wSkip.Code, wSkip.Body.String())
		}
		var env struct {
			Data adminAPIBatchCreateAccountsResponse `json:"data"`
		}
		if err := json.Unmarshal(wSkip.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if env.Data.Created != 3 || env.Data.Skipped != 3 || env.Data.Failed != 0 {
			t.Fatalf("unexpected counts: %+v", env.Data)
		}
		if env.Data.Results[1].Code != "DUPLICATE_IN_BATCH" || env.Data.Results[1].Status != "skipped" {
			t.Fatalf("result[1] mismatch: %+v", env.Data.Results[1])
		}
		if env.Data.Results[2].Code != "ACCOUNT_EXISTS" || env.Data.Results[2].Status != "skipped" {
			t.Fatalf("result[2] mismatch: %+v", env.Data.Results[2])
		}
		if env.Data.Results[3].Code != "ALIAS_CONFLICT" || env.Data.Results[3].Status != "skipped" {
			t.Fatalf("result[3] mismatch: %+v", env.Data.Results[3])
		}

		// 验证禁用账号已加密保存密码且 auto_login.enabled == false。
		disabledID := env.Data.Results[5].AccountID
		disabledAcc, err := baseStore.GetAccount(context.Background(), disabledID)
		if err != nil {
			t.Fatalf("GetAccount disabled: %v", err)
		}
		if disabledAcc.Enabled || disabledAcc.AccountRole != domain.AccountRoleMember {
			t.Fatalf("disabled account fields mismatch: %+v", disabledAcc)
		}
		if disabledAcc.AutoLogin == nil || disabledAcc.AutoLogin.Enabled || disabledAcc.AutoLogin.CredentialsCiphertext == "" {
			t.Fatalf("disabled account auto_login must be disabled with ciphertext: %+v", disabledAcc.AutoLogin)
		}
		dec, decErr := srv.cipher.DecryptAccountAutoLogin(disabledAcc.LoginID(), disabledAcc.AutoLogin.CredentialsCiphertext)
		if decErr != nil || dec.Password != "Pass#Disabled" {
			t.Fatalf("disabled account decrypted password mismatch: dec=%+v err=%v", dec, decErr)
		}

		// 验证 probe 只包含 2 个 enabled 账号（不含 disabled），autoLogin 通知只包含 1 个 enabled && auto_login.enabled 账号。
		autoID := env.Data.Results[0].AccountID
		enabledPwdID := env.Data.Results[4].AccountID
		if len(fam.probedIDs) != 1 || !slices.Equal(fam.probedIDs[0], []int64{autoID, enabledPwdID}) {
			t.Fatalf("probedIDs=%+v want [[%d %d]]", fam.probedIDs, autoID, enabledPwdID)
		}
		if len(hme.batchNotifiedIDs) != 1 || !slices.Equal(hme.batchNotifiedIDs[0], []int64{autoID}) {
			t.Fatalf("batchNotifiedIDs=%+v want [[%d]]", hme.batchNotifiedIDs, autoID)
		}

		// 验证所有 CreateAccount 与 FindExistingAccountAndAliasEmails 均无 ManualEgress 标志。
		for idx, isManual := range baseStore.createManualEgress {
			if isManual {
				t.Fatalf("CreateAccount[%d] received ManualEgress=true", idx)
			}
		}
		for idx, isManual := range baseStore.lookupManualEgress {
			if isManual {
				t.Fatalf("FindExistingAccountAndAliasEmails[%d] received ManualEgress=true", idx)
			}
		}

		// 4. on_duplicate=fail：使用 fallback store（不实现 batchAccountEmailLookup）也能正确报 failed + ACCOUNT_EXISTS。
		fallbackRouter := newBatchAccountsTestRouter(newBatchTestServer(t, baseStore, fam, hme, nil), globalFullSnap, false)
		failBody := `{
			"on_duplicate": "fail",
			"items": [
				{"email": "exists@icloud.com"},
				{"email": "brandnew@icloud.com"}
			]
		}`
		wFail := doJSONRequest(fallbackRouter, http.MethodPost, "/admin/api/v1/accounts/batch", []byte(failBody))
		if wFail.Code != http.StatusOK {
			t.Fatalf("fail mode status=%d want 200 body=%s", wFail.Code, wFail.Body.String())
		}
		var failEnv struct {
			Data adminAPIBatchCreateAccountsResponse `json:"data"`
		}
		if err := json.Unmarshal(wFail.Body.Bytes(), &failEnv); err != nil {
			t.Fatalf("unmarshal fail: %v", err)
		}
		if failEnv.Data.Created != 1 || failEnv.Data.Failed != 1 || failEnv.Data.Skipped != 0 {
			t.Fatalf("fail mode counts mismatch: %+v", failEnv.Data)
		}
		if failEnv.Data.Results[0].Status != "failed" || failEnv.Data.Results[0].Code != "ACCOUNT_EXISTS" {
			t.Fatalf("fail mode result[0] mismatch: %+v", failEnv.Data.Results[0])
		}
	})

	t.Run("over_100_items_rejected", func(t *testing.T) {
		srv := newBatchTestServer(t, newFakeBatchAccountStore(), nil, nil, nil)
		router := newBatchAccountsTestRouter(srv, globalFullSnap, false)
		items := make([]map[string]any, 101)
		for i := range items {
			items[i] = map[string]any{"email": fmt.Sprintf("u%d@icloud.com", i)}
		}
		raw, _ := json.Marshal(map[string]any{"items": items})
		w := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch", raw)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "VALIDATION_FAILED") {
			t.Fatalf("101 items status=%d body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("payload_over_512kib_and_64kib_dynamic_error_messages", func(t *testing.T) {
		srv := newBatchTestServer(t, newFakeBatchAccountStore(), nil, nil, nil)
		router := newBatchAccountsTestRouter(srv, globalFullSnap, false)

		// > 512 KiB 打 /accounts/batch -> 413 且动态显示 512 KiB。
		bigPad := strings.Repeat("a", int(adminAPIBatchMaxJSONBytes)+1024)
		bigBody := []byte(`{"items":[{"email":"x@icloud.com","name":"` + bigPad + `"}]}`)
		wBig := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch", bigBody)
		if wBig.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("over 512KiB status=%d want 413 body=%s", wBig.Code, wBig.Body.String())
		}
		if !strings.Contains(wBig.Body.String(), "JSON 请求体不能超过 512 KiB") {
			t.Fatalf("expected dynamic 512 KiB error message, got: %s", wBig.Body.String())
		}

		// > 64 KiB 打 /accounts/batch-delete -> 413 且动态显示 64 KiB。
		medPad := strings.Repeat(" ", int(adminAPIMaxJSONBytes)+1024)
		medBody := []byte(`{"account_ids":[1]` + medPad + `}`)
		wMed := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch-delete", medBody)
		if wMed.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("over 64KiB status=%d want 413 body=%s", wMed.Code, wMed.Body.String())
		}
		if !strings.Contains(wMed.Body.String(), "JSON 请求体不能超过 64 KiB") {
			t.Fatalf("expected dynamic 64 KiB error message, got: %s", wMed.Body.String())
		}
	})

	t.Run("approve_signin_precheck_403_zero_writes", func(t *testing.T) {
		baseStore := newFakeBatchAccountStore()
		srv := newBatchTestServer(t, baseStore, nil, nil, nil)
		// 有全局 manage_account，但缺少 approve_signin。
		noApproveSnap := newBatchAdminSnapshot(7, true, map[int64][]string{
			0: {adminPermissionManageAccount},
		})
		router := newBatchAccountsTestRouter(srv, noApproveSnap, false)

		body := `{
			"items": [
				{"email": "normal@icloud.com"},
				{
					"email": "local-auto@icloud.com",
					"auto_login": {
						"enabled": true,
						"region": "global",
						"code_source": "trusted_device_local",
						"password": "Pass#Local"
					}
				}
			]
		}`
		w := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch", []byte(body))
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "FORBIDDEN") {
			t.Fatalf("missing approve_signin status=%d want 403 body=%s", w.Code, w.Body.String())
		}
		if len(baseStore.createdEmails) != 0 {
			t.Fatalf("missing approve_signin must write 0 accounts, wrote=%v", baseStore.createdEmails)
		}
	})
}

func TestAdminAccountsBatchDelete(t *testing.T) {
	globalSnap := newBatchAdminSnapshot(7, true, map[int64][]string{
		0: {adminPermissionManageAccount, adminPermissionView},
	})

	t.Run("dry_run_detached_members_isolation_and_no_manual_egress", func(t *testing.T) {
		baseStore := newFakeBatchAccountStore()
		baseStore.seedAccount(domain.Account{ID: 10, Email: "org10@icloud.com", Name: "主号10", AccountRole: domain.AccountRolePrimary, Enabled: true})
		baseStore.seedAccount(domain.Account{ID: 11, Email: "visible11@icloud.com", Name: "可见子号", AccountRole: domain.AccountRoleMember, Enabled: true})
		baseStore.seedAccount(domain.Account{ID: 12, Email: "secret-other-12@icloud.com", Name: "他租户秘密子号", AccountRole: domain.AccountRoleMember, Enabled: true})
		baseStore.aliasCounts[10] = 3
		baseStore.aliasCounts[11] = 5
		baseStore.aliasCounts[12] = 7

		fastStore := &fakeBatchAccountStoreWithFastPaths{fakeBatchAccountStore: baseStore}
		fam := &fakeBatchFamilyTarget{
			treeMeta: map[int64]applefamily.AccountTreeMeta{
				10: {FamilyMembershipStatus: "organizer"},
				11: {FamilyMembershipStatus: "member", FamilyOrganizerAccountID: 10, FamilyOrganizerEmail: "org10@icloud.com"},
				12: {FamilyMembershipStatus: "member", FamilyOrganizerAccountID: 10, FamilyOrganizerEmail: "org10@icloud.com"},
			},
		}
		srv := newBatchTestServer(t, fastStore, fam, nil, nil)
		// 操作员有权删主号 10，仅可见子号 11，无权看/删子号 12。
		scopedSnap := newBatchAdminSnapshot(7, true, map[int64][]string{
			10: {adminPermissionManageAccount, adminPermissionView},
			11: {adminPermissionView},
		})
		router := newBatchAccountsTestRouter(srv, scopedSnap, true)

		w := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch-delete", []byte(`{"account_ids":[10],"cascade_members":false,"dry_run":true}`))
		if w.Code != http.StatusOK {
			t.Fatalf("dry_run status=%d want 200 body=%s", w.Code, w.Body.String())
		}
		rawBody := w.Body.String()
		if strings.Contains(rawBody, "secret-other-12@icloud.com") || strings.Contains(rawBody, "他租户秘密子号") {
			t.Fatalf("dry_run leaked unauthorized child info: %s", rawBody)
		}
		var env struct {
			Data adminAPIBatchDeleteAccountsResponse `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if !env.Data.DryRun || env.Data.Deleted != 0 || env.Data.TotalAliasesAffected != 3 {
			t.Fatalf("unexpected dry_run totals: %+v", env.Data)
		}
		if env.Data.Summary.PrimaryCount != 1 || env.Data.Summary.MemberCount != 0 ||
			env.Data.Summary.DetachedMemberCount != 1 || env.Data.Summary.UnauthorizedAttachedMemberCount != 1 {
			t.Fatalf("unexpected dry_run summary: %+v", env.Data.Summary)
		}
		if len(env.Data.DetachedMembers) != 1 || env.Data.DetachedMembers[0].AccountID != 11 || env.Data.DetachedMembers[0].AliasCount != 5 {
			t.Fatalf("unexpected detached_members: %+v", env.Data.DetachedMembers)
		}
		if len(baseStore.deletedOrder) != 0 {
			t.Fatalf("dry_run must delete 0 accounts")
		}
		if len(baseStore.listManualEgress) == 0 || baseStore.listManualEgress[0] {
			t.Fatalf("ListAccounts ctx must strip ManualEgress: %+v", baseStore.listManualEgress)
		}
		if len(baseStore.countManualEgress) == 0 || baseStore.countManualEgress[0] {
			t.Fatalf("CountAliasesByAccountIDs ctx must strip ManualEgress: %+v", baseStore.countManualEgress)
		}
	})

	t.Run("delete_member_only_and_delete_primary_keep_members", func(t *testing.T) {
		baseStore := newFakeBatchAccountStore()
		rec10 := int64(501)
		owner10 := int64(10)
		baseStore.seedAccount(domain.Account{ID: 10, Email: "org10@icloud.com", AccountRole: domain.AccountRolePrimary, Enabled: true, ReceiverID: &rec10})
		baseStore.seedAccount(domain.Account{ID: 11, Email: "mem11@icloud.com", AccountRole: domain.AccountRoleMember, Enabled: true})
		baseStore.seedAccount(domain.Account{ID: 12, Email: "mem12@icloud.com", AccountRole: domain.AccountRoleMember, Enabled: true})
		baseStore.receivers = []store.MailReceiver{
			{ID: 501, Shared: false},
			{ID: 601, Shared: true, OwnerAccountID: &owner10},
		}
		fam := &fakeBatchFamilyTarget{
			treeMeta: map[int64]applefamily.AccountTreeMeta{
				10: {FamilyMembershipStatus: "organizer"},
				11: {FamilyMembershipStatus: "member", FamilyOrganizerAccountID: 10, FamilyOrganizerEmail: "org10@icloud.com"},
				12: {FamilyMembershipStatus: "member", FamilyOrganizerAccountID: 10, FamilyOrganizerEmail: "org10@icloud.com"},
			},
			eventRecorder: baseStore,
		}
		hme := &fakeBatchHMESync{}
		obs := &fakeBatchMailSyncObserver{}
		srv := newBatchTestServer(t, baseStore, fam, hme, obs)
		router := newBatchAccountsTestRouter(srv, globalSnap, true)

		// A. 纯删子号 11。
		wMem := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch-delete", []byte(`{"account_ids":[11],"cascade_members":false}`))
		if wMem.Code != http.StatusOK {
			t.Fatalf("delete member status=%d body=%s", wMem.Code, wMem.Body.String())
		}
		if _, err := baseStore.GetAccount(context.Background(), 10); err != nil {
			t.Fatalf("organizer 10 must remain after deleting member 11: %v", err)
		}
		if _, err := baseStore.GetAccount(context.Background(), 11); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("member 11 should be deleted")
		}

		// B. 删主号 10 保留剩余子号 12。
		wOrg := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch-delete", []byte(`{"account_ids":[10],"cascade_members":false}`))
		if wOrg.Code != http.StatusOK {
			t.Fatalf("delete primary status=%d body=%s", wOrg.Code, wOrg.Body.String())
		}
		var env struct {
			Data adminAPIBatchDeleteAccountsResponse `json:"data"`
		}
		if err := json.Unmarshal(wOrg.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if env.Data.Deleted != 1 || len(env.Data.DetachedMembers) != 1 || env.Data.DetachedMembers[0].AccountID != 12 {
			t.Fatalf("delete primary keep members mismatch: %+v", env.Data)
		}
		if _, err := baseStore.GetAccount(context.Background(), 12); err != nil {
			t.Fatalf("member 12 must remain intact: %v", err)
		}
		// 校验主号 10 删除时正确快照共享收件器 501 + 601 并调用清理钩子与 HME 运行态驱逐。
		if len(obs.evictedWithRec) != 2 || obs.evictedWithRec[1].accountID != 10 || !slices.Equal(obs.evictedWithRec[1].receiverIDs, []int64{501, 601}) {
			t.Fatalf("receiver evictions mismatch: %+v", obs.evictedWithRec)
		}
		if !slices.Contains(fam.preparedIDs, int64(10)) || !slices.Contains(fam.cleanedIDs, int64(10)) {
			t.Fatalf("PrepareDeletedAccountCleanup not invoked for 10: prepared=%v cleaned=%v", fam.preparedIDs, fam.cleanedIDs)
		}
		if !slices.Contains(hme.evictedRuntimes, int64(10)) || !slices.Contains(hme.evictedTransports, int64(10)) {
			t.Fatalf("HME cleanup not invoked for 10: transports=%v runtimes=%v", hme.evictedTransports, hme.evictedRuntimes)
		}
		for idx, isManual := range baseStore.deleteManualEgress {
			if isManual {
				t.Fatalf("DeleteAccount[%d] received ManualEgress=true", idx)
			}
		}
	})

	t.Run("cascade_members_child_first_order", func(t *testing.T) {
		baseStore := newFakeBatchAccountStore()
		baseStore.seedAccount(domain.Account{ID: 10, Email: "org10@icloud.com", AccountRole: domain.AccountRolePrimary, Enabled: true})
		baseStore.seedAccount(domain.Account{ID: 5, Email: "org5@icloud.com", AccountRole: domain.AccountRolePrimary, Enabled: true})
		baseStore.seedAccount(domain.Account{ID: 30, Email: "m30@icloud.com", AccountRole: domain.AccountRoleMember, Enabled: true})
		baseStore.seedAccount(domain.Account{ID: 20, Email: "m20@icloud.com", AccountRole: domain.AccountRoleMember, Enabled: true})
		baseStore.seedAccount(domain.Account{ID: 40, Email: "m40@icloud.com", AccountRole: domain.AccountRoleMember, Enabled: true})

		fam := &fakeBatchFamilyTarget{
			treeMeta: map[int64]applefamily.AccountTreeMeta{
				10: {FamilyMembershipStatus: "organizer"},
				5:  {FamilyMembershipStatus: "organizer"},
				20: {FamilyMembershipStatus: "member", FamilyOrganizerAccountID: 10, FamilyOrganizerEmail: "org10@icloud.com"},
				30: {FamilyMembershipStatus: "member", FamilyOrganizerAccountID: 10, FamilyOrganizerEmail: "org10@icloud.com"},
				40: {FamilyMembershipStatus: "member", FamilyOrganizerAccountID: 5, FamilyOrganizerEmail: "org5@icloud.com"},
			},
		}
		srv := newBatchTestServer(t, baseStore, fam, nil, nil)
		router := newBatchAccountsTestRouter(srv, globalSnap, false)

		w := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch-delete", []byte(`{"account_ids":[10,5],"cascade_members":true}`))
		if w.Code != http.StatusOK {
			t.Fatalf("cascade delete status=%d body=%s", w.Code, w.Body.String())
		}
		// 必须严格先子后主、同组按 ID 升序：[20, 30, 40, 5, 10]。
		wantOrder := []int64{20, 30, 40, 5, 10}
		if !slices.Equal(baseStore.deletedOrder, wantOrder) {
			t.Fatalf("deletedOrder=%v want %v", baseStore.deletedOrder, wantOrder)
		}
		var env struct {
			Data adminAPIBatchDeleteAccountsResponse `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if env.Data.Deleted != 5 || env.Data.Summary.CascadedMemberCount != 3 || env.Data.Summary.PrimaryCount != 2 || env.Data.Summary.MemberCount != 3 {
			t.Fatalf("cascade summary mismatch: %+v", env.Data)
		}
		if !env.Data.Results[0].Cascaded || env.Data.Results[0].CascadedFromAccountID != 10 {
			t.Fatalf("result[0] cascade attribution mismatch: %+v", env.Data.Results[0])
		}
		if !env.Data.Results[2].Cascaded || env.Data.Results[2].CascadedFromAccountID != 5 {
			t.Fatalf("result[2] cascade attribution mismatch: %+v", env.Data.Results[2])
		}
	})

	t.Run("forbidden_cascade_member_rejects_only_that_organizer_and_no_leak", func(t *testing.T) {
		baseStore := newFakeBatchAccountStore()
		baseStore.seedAccount(domain.Account{ID: 10, Email: "org10@icloud.com", AccountRole: domain.AccountRolePrimary, Enabled: true})
		baseStore.seedAccount(domain.Account{ID: 11, Email: "allowed11@icloud.com", AccountRole: domain.AccountRoleMember, Enabled: true})
		baseStore.seedAccount(domain.Account{ID: 12, Email: "secret-tenant@icloud.com", Name: "隐藏租户子号", AccountRole: domain.AccountRoleMember, Enabled: true})
		baseStore.seedAccount(domain.Account{ID: 20, Email: "org20@icloud.com", AccountRole: domain.AccountRolePrimary, Enabled: true})
		baseStore.seedAccount(domain.Account{ID: 21, Email: "allowed21@icloud.com", AccountRole: domain.AccountRoleMember, Enabled: true})

		fam := &fakeBatchFamilyTarget{
			treeMeta: map[int64]applefamily.AccountTreeMeta{
				10: {FamilyMembershipStatus: "organizer"},
				11: {FamilyMembershipStatus: "member", FamilyOrganizerAccountID: 10},
				12: {FamilyMembershipStatus: "member", FamilyOrganizerAccountID: 10},
				20: {FamilyMembershipStatus: "organizer"},
				21: {FamilyMembershipStatus: "member", FamilyOrganizerAccountID: 20},
			},
		}
		srv := newBatchTestServer(t, baseStore, fam, nil, nil)
		// 对 10/11/20/21 有 manage_account，但对 12 没有任何权限。
		scopedSnap := newBatchAdminSnapshot(7, true, map[int64][]string{
			10: {adminPermissionManageAccount},
			11: {adminPermissionManageAccount},
			20: {adminPermissionManageAccount},
			21: {adminPermissionManageAccount},
		})
		router := newBatchAccountsTestRouter(srv, scopedSnap, false)

		w := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch-delete", []byte(`{"account_ids":[10,20],"cascade_members":true}`))
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d want 200 body=%s", w.Code, w.Body.String())
		}
		rawBody := w.Body.String()
		if strings.Contains(rawBody, "secret-tenant@icloud.com") || strings.Contains(rawBody, "隐藏租户子号") {
			t.Fatalf("FORBIDDEN_CASCADE_MEMBER leaked unauthorized child info: %s", rawBody)
		}

		// 仅 21 和 20 被删；10 及其有权子号 11、无权子号 12 均不得被删。
		if !slices.Equal(baseStore.deletedOrder, []int64{21, 20}) {
			t.Fatalf("deletedOrder=%v want [21 20]", baseStore.deletedOrder)
		}
		for _, keptID := range []int64{10, 11, 12} {
			if _, err := baseStore.GetAccount(context.Background(), keptID); err != nil {
				t.Fatalf("account %d should have been preserved, err=%v", keptID, err)
			}
		}

		var env struct {
			Data adminAPIBatchDeleteAccountsResponse `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if env.Data.Deleted != 2 || env.Data.Failed != 1 || env.Data.Summary.UnauthorizedAttachedMemberCount != 1 {
			t.Fatalf("summary mismatch: %+v", env.Data)
		}
		foundRejected := false
		for _, item := range env.Data.Results {
			if item.AccountID == 10 && item.Code == "FORBIDDEN_CASCADE_MEMBER" && !item.Deleted && !item.Deletable {
				foundRejected = true
			}
			if item.AccountID == 12 {
				t.Fatalf("unauthorized child 12 must not appear in results: %+v", item)
			}
		}
		if !foundRejected {
			t.Fatalf("missing FORBIDDEN_CASCADE_MEMBER result for organizer 10: %+v", env.Data.Results)
		}
	})

	t.Run("cascade_expanded_over_200_rejected_before_any_delete", func(t *testing.T) {
		baseStore := newFakeBatchAccountStore()
		treeMeta := make(map[int64]applefamily.AccountTreeMeta)
		orgIDs := make([]int64, 0, 41)
		nextID := int64(1)
		for i := 0; i < 41; i++ {
			orgID := nextID
			nextID++
			orgIDs = append(orgIDs, orgID)
			baseStore.seedAccount(domain.Account{ID: orgID, Email: fmt.Sprintf("org-%d@icloud.com", orgID), AccountRole: domain.AccountRolePrimary, Enabled: true})
			treeMeta[orgID] = applefamily.AccountTreeMeta{FamilyMembershipStatus: "organizer"}
			for j := 0; j < 4; j++ {
				childID := nextID
				nextID++
				baseStore.seedAccount(domain.Account{ID: childID, Email: fmt.Sprintf("child-%d@icloud.com", childID), AccountRole: domain.AccountRoleMember, Enabled: true})
				treeMeta[childID] = applefamily.AccountTreeMeta{FamilyMembershipStatus: "member", FamilyOrganizerAccountID: orgID}
			}
		}
		fam := &fakeBatchFamilyTarget{treeMeta: treeMeta}
		srv := newBatchTestServer(t, baseStore, fam, nil, nil)
		router := newBatchAccountsTestRouter(srv, globalSnap, false)

		raw, _ := json.Marshal(map[string]any{
			"account_ids":     orgIDs,
			"cascade_members": true,
		})
		w := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch-delete", raw)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "VALIDATION_FAILED") {
			t.Fatalf("expanded>200 status=%d want 400 body=%s", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), `"expanded_count":205`) {
			t.Fatalf("expected expanded_count=205 in details, got: %s", w.Body.String())
		}
		if len(baseStore.deletedOrder) != 0 {
			t.Fatalf("expanded>200 must delete 0 accounts, deleted=%d", len(baseStore.deletedOrder))
		}
	})

	t.Run("remote_handover_timeout_returns_200_and_bounded_async_evict", func(t *testing.T) {
		origBatchTimeout := batchAccountRemoteEvictTimeout
		origAsyncTimeout := batchAccountAsyncEvictTimeout
		batchAccountRemoteEvictTimeout = 20 * time.Millisecond
		batchAccountAsyncEvictTimeout = 500 * time.Millisecond
		defer func() {
			batchAccountRemoteEvictTimeout = origBatchTimeout
			batchAccountAsyncEvictTimeout = origAsyncTimeout
		}()

		baseStore := newFakeBatchAccountStore()
		ids := []int64{1, 2, 3, 4, 5, 6}
		for _, id := range ids {
			baseStore.seedAccount(domain.Account{ID: id, Email: fmt.Sprintf("h%d@icloud.com", id), Enabled: true})
		}
		srv := newBatchTestServer(t, baseStore, nil, nil, nil)

		var (
			firstPassCalls sync.Map
			activeAsync    atomic.Int32
			maxAsync       atomic.Int32
			asyncStarted   atomic.Int32
		)
		releaseAsync := make(chan struct{})
		srv.SetAccountRuntimeEvictor(func(ctx context.Context, accountID int64) error {
			if _, seen := firstPassCalls.LoadOrStore(accountID, true); !seen {
				// 首次 20ms 同步等待阶段故意阻塞直至 ctx 超时。
				<-ctx.Done()
				return ctx.Err()
			}
			// 后台补驱逐阶段统计并发峰值。
			cur := activeAsync.Add(1)
			asyncStarted.Add(1)
			for {
				prev := maxAsync.Load()
				if cur <= prev || maxAsync.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer activeAsync.Add(-1)
			select {
			case <-releaseAsync:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})

		router := newBatchAccountsTestRouter(srv, globalSnap, false)
		w := doJSONRequest(router, http.MethodPost, "/admin/api/v1/accounts/batch-delete", []byte(`{"account_ids":[1,2,3,4,5,6]}`))
		if w.Code != http.StatusOK {
			t.Fatalf("handover timeout batch delete status=%d want 200 body=%s", w.Code, w.Body.String())
		}
		var env struct {
			Data adminAPIBatchDeleteAccountsResponse `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if env.Data.Deleted != 6 || env.Data.Failed != 0 || env.Data.Summary.HandoverPendingCount != 6 {
			t.Fatalf("handover pending summary mismatch: %+v", env.Data)
		}
		for _, item := range env.Data.Results {
			if !item.Deleted || !item.RuntimeHandoverPending {
				t.Fatalf("expected deleted=true & runtime_handover_pending=true, got: %+v", item)
			}
		}

		// 等待后台池填满并发上限（4），校验不会超过 adminBatchEvictConcurrency。
		deadline := time.Now().Add(300 * time.Millisecond)
		for time.Now().Before(deadline) && asyncStarted.Load() < adminBatchEvictConcurrency {
			time.Sleep(5 * time.Millisecond)
		}
		close(releaseAsync)
		// 等待有界队列里的全部 6 个补驱逐任务消费完成，确保不丢唤醒、不残留后台 goroutine。
		drainDeadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(drainDeadline) && (asyncStarted.Load() < int32(len(ids)) || activeAsync.Load() > 0) {
			time.Sleep(5 * time.Millisecond)
		}
		if gotStarted := asyncStarted.Load(); gotStarted != int32(len(ids)) {
			t.Fatalf("async evict total started=%d want %d (bounded queue should drain all)", gotStarted, len(ids))
		}
		if gotMax := maxAsync.Load(); gotMax == 0 || gotMax > adminBatchEvictConcurrency {
			t.Fatalf("async evict max concurrency=%d want 1..%d", gotMax, adminBatchEvictConcurrency)
		}
	})
}

func TestAdminAPIDeleteAccountUnifiedCleanupAnd503Compat(t *testing.T) {
	globalSnap := newBatchAdminSnapshot(7, true, map[int64][]string{
		0: {adminPermissionManageAccount},
	})

	t.Run("success_204_snapshots_shared_receivers_and_cleans_up", func(t *testing.T) {
		baseStore := newFakeBatchAccountStore()
		rec101 := int64(101)
		owner10 := int64(10)
		owner99 := int64(99)
		baseStore.seedAccount(domain.Account{ID: 10, Email: "single10@icloud.com", Enabled: true, ReceiverID: &rec101})
		baseStore.receivers = []store.MailReceiver{
			{ID: 101, Shared: false},
			{ID: 202, Shared: true, OwnerAccountID: &owner10},
			{ID: 303, Shared: true, OwnerAccountID: &owner99},
		}
		fam := &fakeBatchFamilyTarget{eventRecorder: baseStore}
		hme := &fakeBatchHMESync{}
		obs := &fakeBatchMailSyncObserver{}
		srv := newBatchTestServer(t, baseStore, fam, hme, obs)
		router := newBatchAccountsTestRouter(srv, globalSnap, false)

		w := doJSONRequest(router, http.MethodDelete, "/admin/api/v1/accounts/10", nil)
		if w.Code != http.StatusNoContent {
			t.Fatalf("single delete status=%d want 204 body=%s", w.Code, w.Body.String())
		}
		if len(obs.evictedWithRec) != 1 || obs.evictedWithRec[0].accountID != 10 || !slices.Equal(obs.evictedWithRec[0].receiverIDs, []int64{101, 202}) {
			t.Fatalf("single delete receiver eviction mismatch: %+v", obs.evictedWithRec)
		}
		// 确认调用顺序：PrepareDeletedAccountCleanup 必须在 DeleteAccount 之前，cleanup 执行必须在 DeleteAccount 之后。
		wantEvents := []string{"prepare_cleanup:10", "delete:10", "run_cleanup:10"}
		if !slices.Equal(baseStore.callEvents, wantEvents) {
			t.Fatalf("single delete event order=%v want %v", baseStore.callEvents, wantEvents)
		}
		if !slices.Equal(hme.evictedTransports, []int64{10}) || !slices.Equal(hme.evictedRuntimes, []int64{10}) {
			t.Fatalf("single delete HME eviction mismatch: transports=%v runtimes=%v", hme.evictedTransports, hme.evictedRuntimes)
		}
	})

	t.Run("not_found_404", func(t *testing.T) {
		srv := newBatchTestServer(t, newFakeBatchAccountStore(), nil, nil, nil)
		router := newBatchAccountsTestRouter(srv, globalSnap, false)
		w := doJSONRequest(router, http.MethodDelete, "/admin/api/v1/accounts/999", nil)
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "NOT_FOUND") {
			t.Fatalf("not found status=%d want 404 body=%s", w.Code, w.Body.String())
		}
	})

	t.Run("remote_handover_error_preserves_503_compat", func(t *testing.T) {
		baseStore := newFakeBatchAccountStore()
		baseStore.seedAccount(domain.Account{ID: 15, Email: "single15@icloud.com", Enabled: true})
		srv := newBatchTestServer(t, baseStore, nil, nil, nil)
		srv.SetAccountRuntimeEvictor(func(context.Context, int64) error {
			return errors.New("sidecar busy")
		})
		router := newBatchAccountsTestRouter(srv, globalSnap, false)

		w := doJSONRequest(router, http.MethodDelete, "/admin/api/v1/accounts/15", nil)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("single delete handover err status=%d want 503 body=%s", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "ACCOUNT_RUNTIME_HANDOVER_PENDING") {
			t.Fatalf("expected ACCOUNT_RUNTIME_HANDOVER_PENDING, got: %s", w.Body.String())
		}
		if _, err := baseStore.GetAccount(context.Background(), 15); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("account 15 should already be deleted in store")
		}
	})
}
