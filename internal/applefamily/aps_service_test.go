package applefamily

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func TestAPSResponseAccountMatches(t *testing.T) {
	worker := domain.Account{ID: 5, Email: "owner@example.com", MailboxType: domain.MailboxTypeICloud, MailboxConfigVersion: 10}
	current := worker
	current.MailboxConfigVersion = 11
	challenge := challengeSummary{LoginID: worker.Email, AccountRevision: 11}
	if !apsResponseAccountMatches(worker, current, &challenge) {
		t.Fatal("mailbox edit before notification invalidated a fresh decision")
	}
	if apsResponseAccountMatches(worker, current, nil) {
		t.Fatal("missing notification snapshot accepted a changed revision")
	}
	if !apsResponseAccountMatches(worker, worker, nil) {
		t.Fatal("unchanged connection rejected")
	}
	for name, change := range map[string]func(*domain.Account){
		"newer mailbox edit": func(a *domain.Account) { a.MailboxConfigVersion++ },
		"account":            func(a *domain.Account) { a.ID++ },
		"login":              func(a *domain.Account) { a.AppleLoginID = "other@example.com" },
		"email":              func(a *domain.Account) { a.Email = "other@example.com" },
		"proxy":              func(a *domain.Account) { a.Proxy = &domain.AccountProxyConfig{Revision: 2} },
	} {
		changed := current
		change(&changed)
		if apsResponseAccountMatches(worker, changed, &challenge) {
			t.Errorf("accepted changed %s", name)
		}
	}
}

func seedAPSRootCheckpointWorker(t *testing.T, svc *Service, account domain.Account, now time.Time, adsid string) (*apsWorker, string) {
	t.Helper()
	gen, err := svc.approvalGeneration(context.Background(), account.ID)
	if err != nil {
		t.Fatalf("approvalGeneration: %v", err)
	}
	wctx, wcancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var closeOnce sync.Once
	handle := uuid.NewString()
	worker := &apsWorker{
		account:    account,
		generation: gen,
		ctx:        wctx,
		done:       done,
		cancel: func() {
			wcancel()
			closeOnce.Do(func() { close(done) })
		},
		events: []apsEvent{
			{
				public: APSEvent{
					Transaction: handle,
					Command:     100,
					ReceivedAt:  now,
				},
				notice: applenative.APSNotice{
					Command:     100,
					ADSID:       adsid,
					Transaction: "apple-txn-100",
				},
			},
		},
	}
	svc.apsMu.Lock()
	svc.apsWorkers[account.ID] = worker
	svc.apsMu.Unlock()
	return worker, handle
}

func TestAPSRootCheckpointAutoApproveAndRespondSuccess(t *testing.T) {
	now := time.Date(2026, 12, 27, 13, 0, 0, 0, time.UTC)
	ctx := context.Background()
	svc, repo, cipher, _ := newOnboardTestEnv(t, now)

	const adsid = "adsid-root-cp-1"
	const hbToken = "hb-root-cp-secret"
	fix := seedCandidateOnboardAccount(t, ctx, repo, cipher, now, "root-cp-aps@icloud.com", false, true)

	cpCiphertext, err := cipher.EncryptNativeRootCheckpoint(fix.account.ID, domain.NativeSessionSecrets{
		AppleID:  fix.account.AppleLoginID,
		ADSID:    adsid,
		GSTokens: map[string]string{applenative.TokenHeartbeat: hbToken},
	}, fix.account.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeRootCheckpoint: %v", err)
	}
	if err := repo.SaveNativeSessionForAccount(ctx, domain.NativeSession{
		AccountID:         fix.account.ID,
		AccountEmail:      fix.account.Email,
		AppleID:           fix.account.AppleLoginID,
		Status:            "delegate_failed",
		LastErrorCode:     "ROOT_CHECKPOINT_PENDING",
		SessionCiphertext: cpCiphertext,
	}, 0); err != nil {
		t.Fatalf("SaveNativeSessionForAccount: %v", err)
	}

	// 断言普通 openFamily 零放宽：仍拒绝 ROOT_CHECKPOINT_PENDING。
	if conn, openErr := svc.openFamily(ctx, fix.account.ID); !errors.Is(openErr, ErrAuthRequired) {
		if conn != nil {
			conn.close()
		}
		t.Fatalf("ordinary openFamily must reject ROOT_CHECKPOINT_PENDING with ErrAuthRequired, got conn=%v err=%v", conn, openErr)
	}

	var teardownCalls atomic.Int32
	var refreshCalls atomic.Int32
	wantHBHeader := base64.StdEncoding.EncodeToString([]byte(adsid + ":" + hbToken))
	installMockAppleRoundTripper(t, svc, fix.account, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/grandslam/GsService2/teardown":
			teardownCalls.Add(1)
			if got := r.Header.Get("X-Apple-HB-Token"); got != wantHBHeader {
				t.Errorf("X-Apple-HB-Token=%q want %q", got, wantHBHeader)
			}
			bodyBytes, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(bodyBytes), "<string>defbtn</string>") {
				t.Errorf("expected approve action defbtn in teardown body, got %s", string(bodyBytes))
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		case "/grandslam/GsService2":
			refreshCalls.Add(1)
			t.Errorf("checkpoint APS respond must never call RefreshAppToken (/grandslam/GsService2)")
			return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		default:
			t.Errorf("unexpected upstream call: %s %s", r.Method, r.URL.String())
			return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
	}))

	worker, handle := seedAPSRootCheckpointWorker(t, svc, fix.account, now, adsid)
	if ok := svc.autoApproveLocalSignInAPSWithSource(worker, handle, "local_signin_window"); !ok {
		t.Fatalf("expected autoApproveLocalSignInAPSWithSource to succeed on ROOT_CHECKPOINT_PENDING")
	}
	if teardownCalls.Load() != 1 {
		t.Fatalf("expected 1 teardown call, got %d", teardownCalls.Load())
	}
	if refreshCalls.Load() != 0 {
		t.Fatalf("expected 0 RefreshAppToken calls, got %d", refreshCalls.Load())
	}
	if worker.events[0].public.RespondedAction != "approve" || !worker.events[0].consumed {
		t.Fatalf("expected event approved & consumed, got %+v", worker.events[0])
	}

	// 验证 checkpoint 行密文与状态绝未被覆写。
	afterSess, err := repo.GetNativeSession(ctx, fix.account.ID)
	if err != nil {
		t.Fatalf("GetNativeSession: %v", err)
	}
	if afterSess.Status != "delegate_failed" || afterSess.LastErrorCode != "ROOT_CHECKPOINT_PENDING" || afterSess.SessionCiphertext != cpCiphertext {
		t.Fatalf("checkpoint row must remain intact after APS approval, got status=%q code=%q sameCT=%v",
			afterSess.Status, afterSess.LastErrorCode, afterSess.SessionCiphertext == cpCiphertext)
	}
	var sawApproveAudit bool
	for _, entry := range repo.snapshotAuditLogs() {
		if strings.Contains(entry.Detail, "native_session_unavailable") {
			t.Fatalf("unexpected native_session_unavailable audit on ROOT_CHECKPOINT_PENDING: %+v", entry)
		}
		if entry.Action == "apple_aps_respond" && entry.Result == "approve" {
			sawApproveAudit = true
		}
	}
	if !sawApproveAudit {
		t.Fatalf("expected approve audit log for ROOT_CHECKPOINT_PENDING auto-approve, got %+v", repo.snapshotAuditLogs())
	}
}

func TestAPSRootCheckpointAllowsConcurrentUpgradeToAuthenticated(t *testing.T) {
	now := time.Date(2026, 12, 27, 13, 10, 0, 0, time.UTC)
	ctx := context.Background()
	svc, repo, cipher, _ := newOnboardTestEnv(t, now)

	const adsid = "adsid-root-upgrade"
	const hbToken = "hb-root-upgrade"
	fix := seedCandidateOnboardAccount(t, ctx, repo, cipher, now, "root-upgrade@icloud.com", false, true)

	cpCiphertext, err := cipher.EncryptNativeRootCheckpoint(fix.account.ID, domain.NativeSessionSecrets{
		AppleID:  fix.account.AppleLoginID,
		ADSID:    adsid,
		GSTokens: map[string]string{applenative.TokenHeartbeat: hbToken},
	}, fix.account.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeRootCheckpoint: %v", err)
	}
	if err := repo.SaveNativeSessionForAccount(ctx, domain.NativeSession{
		AccountID:         fix.account.ID,
		AccountEmail:      fix.account.Email,
		AppleID:           fix.account.AppleLoginID,
		Status:            "delegate_failed",
		LastErrorCode:     "ROOT_CHECKPOINT_PENDING",
		SessionCiphertext: cpCiphertext,
	}, 0); err != nil {
		t.Fatalf("SaveNativeSessionForAccount(checkpoint): %v", err)
	}

	authCiphertext, err := cipher.EncryptNativeSession(fix.account.ID, domain.NativeSessionSecrets{
		AppleID:         fix.account.AppleLoginID,
		ADSID:           adsid,
		DSID:            "77665544",
		MMEAuthToken:    "mme-upgraded",
		GSTokens:        map[string]string{applenative.TokenHeartbeat: hbToken},
		AuthenticatedAt: now,
		UpdatedAt:       now,
	}, fix.account.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeSession: %v", err)
	}

	installMockAppleRoundTripper(t, svc, fix.account, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/grandslam/GsService2/teardown" {
			t.Fatalf("unexpected request: %s", r.URL.Path)
		}
		// 模拟审批网络请求期间，主登录同步成功将 ROOT_CHECKPOINT_PENDING 升级为同账号 authenticated。
		if saveErr := repo.SaveNativeSessionForAccount(ctx, domain.NativeSession{
			AccountID:         fix.account.ID,
			AccountEmail:      fix.account.Email,
			AppleID:           fix.account.AppleLoginID,
			Status:            "authenticated",
			HasMMEToken:       true,
			SessionCiphertext: authCiphertext,
			AuthenticatedAt:   &now,
			LastValidatedAt:   &now,
		}, 0); saveErr != nil {
			t.Fatalf("concurrent upgrade SaveNativeSessionForAccount: %v", saveErr)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    r,
		}, nil
	}))

	worker, handle := seedAPSRootCheckpointWorker(t, svc, fix.account, now, adsid)
	if err := svc.RespondAPS(ctx, fix.account.ID, 0, handle, "approve"); err != nil {
		t.Fatalf("RespondAPS must succeed when session concurrently upgrades to same-account authenticated: %v", err)
	}
	if worker.events[0].public.RespondedAction != "approve" || !worker.events[0].consumed {
		t.Fatalf("expected event approved & consumed, got %+v", worker.events[0])
	}

	// 验证 checkAPSRespondConnection 对非法变更仍严格拒绝。
	conn := &familyConnection{
		account:          fix.account,
		deviceCiphertext: fix.device.DeviceCiphertext,
		rootCheckpoint:   true,
		session: domain.NativeSession{
			AccountID:         fix.account.ID,
			AppleID:           fix.account.AppleLoginID,
			Status:            "delegate_failed",
			LastErrorCode:     "ROOT_CHECKPOINT_PENDING",
			SessionCiphertext: cpCiphertext,
		},
	}
	// 同账号 authenticated 放行：
	if err := svc.checkAPSRespondConnection(ctx, conn); err != nil {
		t.Fatalf("checkAPSRespondConnection must allow same-account authenticated upgrade: %v", err)
	}
	// 不同账号 authenticated 拒绝：
	if err := repo.SaveNativeSessionForAccount(ctx, domain.NativeSession{
		AccountID:         fix.account.ID,
		AccountEmail:      fix.account.Email,
		AppleID:           "other-user@icloud.com",
		Status:            "authenticated",
		HasMMEToken:       true,
		SessionCiphertext: authCiphertext,
	}, 0); err != nil {
		t.Fatalf("SaveNativeSessionForAccount(other apple id): %v", err)
	}
	if err := svc.checkAPSRespondConnection(ctx, conn); !errors.Is(err, store.ErrNativeAccountChanged) {
		t.Fatalf("expected ErrNativeAccountChanged for different AppleID authenticated session, got %v", err)
	}
	// 另一份不同密文的 checkpoint 拒绝：
	if err := repo.SaveNativeSessionForAccount(ctx, domain.NativeSession{
		AccountID:         fix.account.ID,
		AccountEmail:      fix.account.Email,
		AppleID:           fix.account.AppleLoginID,
		Status:            "delegate_failed",
		LastErrorCode:     "ROOT_CHECKPOINT_PENDING",
		SessionCiphertext: cpCiphertext + "-mutated",
	}, 0); err != nil {
		t.Fatalf("SaveNativeSessionForAccount(mutated checkpoint): %v", err)
	}
	if err := svc.checkAPSRespondConnection(ctx, conn); !errors.Is(err, store.ErrNativeAccountChanged) {
		t.Fatalf("expected ErrNativeAccountChanged for mutated checkpoint ciphertext, got %v", err)
	}
}

func TestAPSRootCheckpointMissingHeartbeatNeverRefreshesOrOverwrites(t *testing.T) {
	now := time.Date(2026, 12, 27, 13, 20, 0, 0, time.UTC)
	ctx := context.Background()
	svc, repo, cipher, _ := newOnboardTestEnv(t, now)

	const adsid = "adsid-no-hb"
	fix := seedCandidateOnboardAccount(t, ctx, repo, cipher, now, "root-no-hb@icloud.com", false, true)

	// 1. 缺 TokenHeartbeat 的 ROOT_CHECKPOINT_PENDING（仅含 PET + ADSID + GSAAppSession）：
	//    autoApproveLocalSignInAPSWithSource 失败，RespondAPS 返回 ErrAPSHeartbeat，零上游刷新且不覆写 DB。
	cpNoHB, err := cipher.EncryptNativeRootCheckpoint(fix.account.ID, domain.NativeSessionSecrets{
		AppleID:  fix.account.AppleLoginID,
		ADSID:    adsid,
		GSTokens: map[string]string{applenative.TokenPET: "pet-only"},
		GSAAppSession: &domain.NativeGSAAppSession{
			IdentityToken: "idms-token",
			SessionKey:    make([]byte, 32),
			Ticket:        []byte("ticket"),
		},
	}, fix.account.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeRootCheckpoint: %v", err)
	}
	if err := repo.SaveNativeSessionForAccount(ctx, domain.NativeSession{
		AccountID:         fix.account.ID,
		AccountEmail:      fix.account.Email,
		AppleID:           fix.account.AppleLoginID,
		Status:            "delegate_failed",
		LastErrorCode:     "ROOT_CHECKPOINT_PENDING",
		SessionCiphertext: cpNoHB,
	}, 0); err != nil {
		t.Fatalf("SaveNativeSessionForAccount: %v", err)
	}

	var upstreamCalls atomic.Int32
	installMockAppleRoundTripper(t, svc, fix.account, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		upstreamCalls.Add(1)
		return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}))

	worker, handle := seedAPSRootCheckpointWorker(t, svc, fix.account, now, adsid)
	if ok := svc.autoApproveLocalSignInAPSWithSource(worker, handle, "local_signin_window"); ok {
		t.Fatalf("expected autoApproveLocalSignInAPSWithSource=false when checkpoint lacks TokenHeartbeat")
	}
	if err := svc.RespondAPS(ctx, fix.account.ID, 0, handle, "approve"); !errors.Is(err, ErrAPSHeartbeat) {
		t.Fatalf("expected RespondAPS to return ErrAPSHeartbeat when checkpoint lacks TokenHeartbeat, got %v", err)
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("expected 0 upstream calls when checkpoint lacks TokenHeartbeat, got %d", upstreamCalls.Load())
	}
	afterNoHB, err := repo.GetNativeSession(ctx, fix.account.ID)
	if err != nil {
		t.Fatalf("GetNativeSession: %v", err)
	}
	if afterNoHB.Status != "delegate_failed" || afterNoHB.LastErrorCode != "ROOT_CHECKPOINT_PENDING" || afterNoHB.SessionCiphertext != cpNoHB {
		t.Fatalf("checkpoint row must not be overwritten when heartbeat missing: %+v", afterNoHB)
	}
	var sawHeartbeatMissing bool
	for _, entry := range repo.snapshotAuditLogs() {
		if strings.Contains(entry.Detail, "heartbeat_missing") {
			sawHeartbeatMissing = true
		}
	}
	if !sawHeartbeatMissing {
		t.Fatalf("expected heartbeat_missing audit log, got %+v", repo.snapshotAuditLogs())
	}

	// 2. 即使有 TokenHeartbeat（且构造带 GSAAppSession）但上游 teardown 返回 401 (ErrNativeSessionExpired)，
	//    checkpoint 路径也绝不触发 RefreshAppToken 或 persistDeviceTokenUpdate 覆写 checkpoint。
	cpWithHB, err := cipher.EncryptNativeRootCheckpoint(fix.account.ID, domain.NativeSessionSecrets{
		AppleID:  fix.account.AppleLoginID,
		ADSID:    adsid,
		GSTokens: map[string]string{applenative.TokenHeartbeat: "hb-stale"},
		GSAAppSession: &domain.NativeGSAAppSession{
			IdentityToken: "idms-token",
			SessionKey:    make([]byte, 32),
			Ticket:        []byte("ticket"),
		},
	}, fix.account.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeRootCheckpoint(with hb): %v", err)
	}
	if err := repo.SaveNativeSessionForAccount(ctx, domain.NativeSession{
		AccountID:         fix.account.ID,
		AccountEmail:      fix.account.Email,
		AppleID:           fix.account.AppleLoginID,
		Status:            "delegate_failed",
		LastErrorCode:     "ROOT_CHECKPOINT_PENDING",
		SessionCiphertext: cpWithHB,
	}, 0); err != nil {
		t.Fatalf("SaveNativeSessionForAccount(with hb): %v", err)
	}

	var teardown401Calls atomic.Int32
	var refreshCalls atomic.Int32
	installMockAppleRoundTripper(t, svc, fix.account, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/grandslam/GsService2/teardown":
			teardown401Calls.Add(1)
			return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		case "/grandslam/GsService2":
			refreshCalls.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		default:
			t.Fatalf("unexpected request: %s", r.URL.Path)
			return nil, nil
		}
	}))
	_, handle2 := seedAPSRootCheckpointWorker(t, svc, fix.account, now, adsid)
	if err := svc.RespondAPS(ctx, fix.account.ID, 0, handle2, "approve"); !errors.Is(err, applenative.ErrNativeSessionExpired) {
		t.Fatalf("expected ErrNativeSessionExpired directly without refresh on checkpoint 401, got %v", err)
	}
	if teardown401Calls.Load() != 1 || refreshCalls.Load() != 0 {
		t.Fatalf("expected teardown=1 refresh=0 on checkpoint 401, got teardown=%d refresh=%d", teardown401Calls.Load(), refreshCalls.Load())
	}
	after401, err := repo.GetNativeSession(ctx, fix.account.ID)
	if err != nil {
		t.Fatalf("GetNativeSession: %v", err)
	}
	if after401.Status != "delegate_failed" || after401.LastErrorCode != "ROOT_CHECKPOINT_PENDING" || after401.SessionCiphertext != cpWithHB {
		t.Fatalf("checkpoint row must never be overwritten on teardown 401: %+v", after401)
	}
}
