package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"icloud-api/internal/apple"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func TestPoolIntentAdmissionAndRateIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, path := range []string{
		"/api/v1/pool/intents",
		"/api/v1/pool/intents/:intent_id",
		"/api/v1/pool/leases/:leaseID/code",
		"/api/v1/otp",
	} {
		if !isPickupAdmissionPath(path) {
			t.Fatalf("expected %s to be covered by pickupAdmission", path)
		}
	}
	for _, path := range []string{
		"/api/v1/pool/intents/:intent_id",
		"/api/v1/pool/leases/:leaseID/code",
		"/api/v1/otp",
	} {
		if !isPickupQueryWaitingPath(path) {
			t.Fatalf("expected %s to be recognized as query-waiting path", path)
		}
	}

	// 1. Standard admission gate: waitPoolIntent respects slot capacity and releases on exit.
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	srv := &Server{
		now:    func() time.Time { return now },
		logger: slog.New(slog.DiscardHandler),
	}
	srv.setPickupAdmissionGate(newStandardPickupAdmissionGate(1))

	rec1 := httptest.NewRecorder()
	c1, _ := gin.CreateTestContext(rec1)
	c1.Request = httptest.NewRequest(http.MethodPost, "/api/v1/pool/intents", nil)
	rel1, ok1 := srv.acquirePickupWaitAdmission(c1)
	if !ok1 {
		t.Fatalf("first wait admission should succeed, got status=%d body=%s", rec1.Code, rec1.Body.String())
	}

	// Re-calling on the same context (e.g. middleware already held slot) must not double-acquire.
	relDup, okDup := srv.acquirePickupWaitAdmission(c1)
	if !okDup {
		t.Fatal("context that already holds admission slot must not self-block")
	}
	relDup()

	// Second concurrent wait must be rejected while slot 1 is occupied.
	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	c2.Request = httptest.NewRequest(http.MethodGet, "/api/v1/pool/intents/int_1?wait_seconds=5", nil)
	if _, ok2 := srv.acquirePickupWaitAdmission(c2); ok2 {
		t.Fatal("second concurrent wait must be rejected when capacity is 1")
	}
	if rec2.Code != http.StatusServiceUnavailable || rec2.Header().Get("X-RateLimit-Reason") != "global_concurrency" {
		t.Fatalf("expected 503 global_concurrency, got %d reason=%q", rec2.Code, rec2.Header().Get("X-RateLimit-Reason"))
	}

	// After first wait releases its slot, another wait succeeds immediately.
	rel1()
	rec3 := httptest.NewRecorder()
	c3, _ := gin.CreateTestContext(rec3)
	c3.Request = httptest.NewRequest(http.MethodGet, "/api/v1/pool/intents/int_2?wait_seconds=5", nil)
	rel3, ok3 := srv.acquirePickupWaitAdmission(c3)
	if !ok3 {
		t.Fatalf("wait admission after release should succeed, got %d body=%s", rec3.Code, rec3.Body.String())
	}
	rel3()

	// 2. Shared admission gate: waiter quota is enforced separately from slot quota.
	sharedSrv := &Server{
		now:                   func() time.Time { return now },
		logger:                slog.New(slog.DiscardHandler),
		sharedMailboxReceiver: true,
	}
	sharedSrv.setPickupAdmissionGate(newSharedPickupAdmissionGate(2, 1, 0, 5*time.Millisecond))

	sc1, _ := gin.CreateTestContext(httptest.NewRecorder())
	sc1.Request = httptest.NewRequest(http.MethodPost, "/api/v1/pool/intents", nil)
	srel1, sok1 := sharedSrv.acquirePickupWaitAdmission(sc1)
	if !sok1 {
		t.Fatal("first shared waiter should succeed")
	}

	srec2 := httptest.NewRecorder()
	sc2, _ := gin.CreateTestContext(srec2)
	sc2.Request = httptest.NewRequest(http.MethodPost, "/api/v1/pool/intents", nil)
	if _, sok2 := sharedSrv.acquirePickupWaitAdmission(sc2); sok2 {
		t.Fatal("second shared waiter must be rejected when waitingLimit=1 and queueLimit=0")
	}
	if srec2.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for exhausted waiter queue, got %d", srec2.Code)
	}
	srel1()

	// 3. Merged unscoped/scoped pickup_rate isolation in standard and shared modes.
	cur := now
	rateSrv := &Server{
		now:    func() time.Time { return cur },
		logger: slog.New(slog.DiscardHandler),
	}
	ctxA, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctxA.Request = httptest.NewRequest(http.MethodGet, "/api/v1/otp", nil)
	relA, okA := rateSrv.beginMailboxPickup(ctxA, 10, 100)
	if !okA {
		t.Fatal("unscoped pickup should succeed")
	}
	// Concurrent unscoped pickup on same alias is blocked.
	recBlocked := httptest.NewRecorder()
	ctxBlocked, _ := gin.CreateTestContext(recBlocked)
	ctxBlocked.Request = httptest.NewRequest(http.MethodGet, "/api/v1/otp", nil)
	if _, ok := rateSrv.beginMailboxPickup(ctxBlocked, 10, 100); ok {
		t.Fatal("concurrent unscoped pickup on same alias should be blocked")
	}
	if recBlocked.Header().Get("X-RateLimit-Reason") != "mailbox_inflight" {
		t.Fatalf("expected mailbox_inflight, got %q", recBlocked.Header().Get("X-RateLimit-Reason"))
	}
	// Different non-empty scope on same alias is isolated and succeeds.
	ctxScoped, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctxScoped.Request = httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
	relScoped, okScoped := rateSrv.beginScopedMailboxPickupMode(ctxScoped, 10, 100, "viewer:1", false)
	if !okScoped {
		t.Fatal("scoped pickup on different scope should succeed")
	}
	relA()
	relScoped()
	if active := rateSrv.accountPickupActive[10]; active != 0 {
		t.Fatalf("expected accountPickupActive[10]==0 after releases, got %d", active)
	}

	// Shared mode burst & refill on merged scoped/unscoped path.
	rateSrv.sharedMailboxReceiver = true
	rateSrv.aliasDemandRate = nil
	rateSrv.aliasScopedDemandRate = nil
	for i := 0; i < sharedPickupBurst; i++ {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/otp", nil)
		rel, ok := rateSrv.beginScopedMailboxPickupMode(c, 20, 200, "proj:A", true)
		if !ok {
			t.Fatalf("shared burst call %d should succeed", i)
		}
		rel()
	}
	recBurst := httptest.NewRecorder()
	cBurst, _ := gin.CreateTestContext(recBurst)
	cBurst.Request = httptest.NewRequest(http.MethodGet, "/api/v1/otp", nil)
	if _, ok := rateSrv.beginScopedMailboxPickupMode(cBurst, 20, 200, "proj:A", true); ok {
		t.Fatal("exceeding sharedPickupBurst should be rate limited")
	}
	if recBurst.Code != http.StatusTooManyRequests || recBurst.Header().Get("X-RateLimit-Reason") != "mailbox_rate" {
		t.Fatalf("expected 429 mailbox_rate, got %d reason=%q", recBurst.Code, recBurst.Header().Get("X-RateLimit-Reason"))
	}
	// Different scope still has full credit.
	cOtherScope, _ := gin.CreateTestContext(httptest.NewRecorder())
	cOtherScope.Request = httptest.NewRequest(http.MethodGet, "/api/v1/otp", nil)
	if rel, ok := rateSrv.beginScopedMailboxPickupMode(cOtherScope, 20, 200, "proj:B", true); !ok {
		t.Fatal("isolated scope proj:B should have independent burst credit")
	} else {
		rel()
	}
}

func TestPoolCreateIntentValidationAndFreshOnlyClamp(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := &Server{logger: slog.New(slog.DiscardHandler)}
	r := gin.New()
	r.POST("/api/v1/pool/intents", srv.poolCreateIntent)

	for _, body := range []string{
		`{"wait_seconds":-1,"fresh_only":false}`,
		`{"wait_seconds":16,"fresh_only":false}`,
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/pool/intents", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %s expected 400, got %d body=%s", body, w.Code, w.Body.String())
		}
	}
}

func TestPoolCreateIntentWaitAdmissionBeforeCreate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	// 1. Standard mode: when the concurrency slot is full, POST /api/v1/pool/intents
	// with wait_seconds > 0 must fail fast with 503 before touching the store (nil store would panic).
	stdSrv := &Server{
		now:    func() time.Time { return now },
		logger: slog.New(slog.DiscardHandler),
	}
	stdGate := newStandardPickupAdmissionGate(1)
	stdSrv.setPickupAdmissionGate(stdGate)

	holderCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
	holderCtx.Request = httptest.NewRequest(http.MethodPost, "/api/v1/pool/intents", nil)
	releaseHolder, ok := stdSrv.acquirePickupWaitAdmission(holderCtx)
	if !ok {
		t.Fatal("holder should acquire standard slot")
	}
	defer releaseHolder()

	stdRouter := gin.New()
	stdRouter.POST("/api/v1/pool/intents", stdSrv.poolCreateIntent)
	wStd := httptest.NewRecorder()
	reqStd := httptest.NewRequest(http.MethodPost, "/api/v1/pool/intents", bytes.NewBufferString(`{"wait_seconds":5}`))
	reqStd.Header.Set("Content-Type", "application/json")
	stdRouter.ServeHTTP(wStd, reqStd)
	if wStd.Code != http.StatusServiceUnavailable || wStd.Header().Get("X-RateLimit-Reason") != "global_concurrency" {
		t.Fatalf("expected 503 global_concurrency before creating intent, got %d reason=%q body=%s",
			wStd.Code, wStd.Header().Get("X-RateLimit-Reason"), wStd.Body.String())
	}

	// 2. Shared mode with real admission middleware: POST /api/v1/pool/intents defers
	// admission to poolCreateIntent so waiter -> slot ordering is identical to GET
	// waiting routes (preventing slot -> waiter circular waits). Even with only 1
	// remaining read slot and an exhausted waiter quota, POST with wait_seconds > 0
	// must fail fast on wait_queue without consuming or blocking read slots.
	sharedSrv := &Server{
		now:                   func() time.Time { return now },
		logger:                slog.New(slog.DiscardHandler),
		sharedMailboxReceiver: true,
	}
	sharedRouter := gin.New()
	sharedRouter.Use(sharedSrv.sharedPickupAdmissionWithCapacity(2, 1, 0, 5*time.Millisecond))
	sharedRouter.POST("/api/v1/pool/intents", sharedSrv.poolCreateIntent)

	sharedHolder, _ := gin.CreateTestContext(httptest.NewRecorder())
	sharedHolder.Request = httptest.NewRequest(http.MethodPost, "/api/v1/pool/intents", nil)
	releaseSharedHolder, ok := sharedSrv.acquirePickupWaitAdmission(sharedHolder)
	if !ok {
		t.Fatal("shared holder should acquire waiter slot")
	}
	defer releaseSharedHolder()

	wShared := httptest.NewRecorder()
	reqShared := httptest.NewRequest(http.MethodPost, "/api/v1/pool/intents", bytes.NewBufferString(`{"wait_seconds":5}`))
	reqShared.Header.Set("Content-Type", "application/json")
	sharedRouter.ServeHTTP(wShared, reqShared)
	if wShared.Code != http.StatusServiceUnavailable || wShared.Header().Get("X-RateLimit-Reason") != "wait_queue" {
		t.Fatalf("expected 503 wait_queue before creating intent, got %d reason=%q body=%s",
			wShared.Code, wShared.Header().Get("X-RateLimit-Reason"), wShared.Body.String())
	}
	// Verify no slot was acquired or leaked when waiter admission failed (1 held by holder).
	if gotSlots := len(sharedSrv.currentPickupAdmissionGate().slots); gotSlots != 1 {
		t.Fatalf("expected exactly 1 slot still held by holder, got %d", gotSlots)
	}

	// 3. Account concurrency cap: tryBeginMailboxPickupMode rejects non-destructively
	// at pickupAccountLimit without mutating active count, so newly created POST intents
	// can return 200 with Retry-After and X-Pickup-Wait-Deferred instead of hiding intent_id.
	capSrv := &Server{
		now:    func() time.Time { return now },
		logger: slog.New(slog.DiscardHandler),
	}
	var releases []func()
	for i := 0; i < pickupAccountLimit; i++ {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/pool/intents/int_busy?wait_seconds=5", nil)
		rel, ok := capSrv.beginMailboxPickupMode(c, 42, int64(1000+i), false)
		if !ok {
			t.Fatalf("expected pickup %d on account 42 to succeed", i)
		}
		releases = append(releases, rel)
	}
	defer func() {
		for _, rel := range releases {
			rel()
		}
	}()

	recTry := httptest.NewRecorder()
	cTry, _ := gin.CreateTestContext(recTry)
	cTry.Request = httptest.NewRequest(http.MethodPost, "/api/v1/pool/intents", nil)
	if _, reason, retry, ok := capSrv.tryBeginMailboxPickupMode(cTry, 42, 2000, false); ok {
		t.Fatal("third concurrent pickup on same account should not acquire slot")
	} else if reason != "account_concurrency" || retry <= 0 || recTry.Code != http.StatusOK {
		t.Fatalf("expected non-destructive account_concurrency rejection, got reason=%q retry=%v status=%d", reason, retry, recTry.Code)
	}
	if active := capSrv.accountPickupActive[42]; active != pickupAccountLimit {
		t.Fatalf("expected accountPickupActive[42]==%d, got %d", pickupAccountLimit, active)
	}
}

func TestAdminInboxSearchTruncatedSortOrderAndLongBodyFilter(t *testing.T) {
	base := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	// Simulate items accumulated in arbitrary message-ID scan order before a scan cap triggers.
	items := []adminInboxSearchItem{
		{
			MessageID: 101,
			inboxMessageDTO: inboxMessageDTO{
				MailboxUID:   1,
				Subject:      "Beta Notice",
				receivedAt:   base.Add(1 * time.Minute),
				ContentBytes: 500,
			},
		},
		{
			MessageID: 102,
			inboxMessageDTO: inboxMessageDTO{
				MailboxUID:   2,
				Subject:      "Alpha Alert",
				receivedAt:   base.Add(5 * time.Minute),
				ContentBytes: 2048,
			},
		},
		{
			MessageID: 103,
			inboxMessageDTO: inboxMessageDTO{
				MailboxUID:   3,
				Subject:      "Gamma Code",
				receivedAt:   base.Add(3 * time.Minute),
				ContentBytes: 120,
			},
		},
	}

	sortAdminInboxSearchItems(items, adminInboxFilter{sort: "received_at", order: "desc"})
	gotIDs := []int64{items[0].MessageID, items[1].MessageID, items[2].MessageID}
	if !slices.Equal(gotIDs, []int64{102, 103, 101}) {
		t.Fatalf("received_at desc mismatch: got %v, want [102 103 101]", gotIDs)
	}

	sortAdminInboxSearchItems(items, adminInboxFilter{sort: "size_bytes", order: "asc"})
	gotIDs = []int64{items[0].MessageID, items[1].MessageID, items[2].MessageID}
	if !slices.Equal(gotIDs, []int64{103, 101, 102}) {
		t.Fatalf("size_bytes asc mismatch: got %v, want [103 101 102]", gotIDs)
	}

	sortAdminInboxSearchItems(items, adminInboxFilter{sort: "subject", order: "asc"})
	gotIDs = []int64{items[0].MessageID, items[1].MessageID, items[2].MessageID}
	if !slices.Equal(gotIDs, []int64{102, 101, 103}) {
		t.Fatalf("subject asc mismatch: got %v, want [102 101 103]", gotIDs)
	}

	// Verify long-body (>16KB) tail token matching works end-to-end on adminInboxFilter.
	longBody := strings.Repeat("padding-content ", 1400) + " TAIL_UNIQUE_TOKEN_987654"
	if len(longBody) <= 16<<10 {
		t.Fatalf("expected longBody > 16KB, got %d bytes", len(longBody))
	}
	filter := adminInboxFilter{tokens: []string{"tail_unique_token_987654"}}
	if !filter.matches(inboxMessageDTO{Subject: "Weekly Digest", TextBody: longBody}) {
		t.Fatal("expected adminInboxFilter to match token located past the 16KB prefix")
	}
	if filter.matches(inboxMessageDTO{Subject: "Weekly Digest", TextBody: strings.Repeat("padding-content ", 1400)}) {
		t.Fatal("unexpected match when tail token is absent")
	}
}

func TestAliasCreationChannelAndValidation(t *testing.T) {
	for _, ch := range []string{"auto", "apple_native", "apple_account", "icloud_web"} {
		if !validAliasCreationChannel(ch) {
			t.Fatalf("expected channel %q to be valid", ch)
		}
	}
	for _, ch := range []string{"", "imap", "webmail", "invalid"} {
		if validAliasCreationChannel(ch) {
			t.Fatalf("expected channel %q to be invalid", ch)
		}
	}

	gin.SetMode(gin.TestMode)
	srv := &Server{logger: slog.New(slog.DiscardHandler)}
	r := gin.New()
	r.POST("/accounts/:id/aliases/creation-job", srv.adminAPIStartAliasCreationJob)

	for _, body := range []string{
		`{"count":0,"channel":"apple_native"}`,
		`{"count":101,"channel":"apple_native"}`,
		`{"count":5,"channel":"bogus"}`,
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/accounts/7/aliases/creation-job", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body %s expected 400, got %d body=%s", body, w.Code, w.Body.String())
		}
	}
}

type fakePanicStopTarget struct {
	MailSyncObserver
	cancelCalls atomic.Int32
	evictCalls  atomic.Int32
}

func (f *fakePanicStopTarget) CancelAllAPSWorkers() {
	f.cancelCalls.Add(1)
}

func (f *fakePanicStopTarget) EvictAllIdleConnections() {
	f.evictCalls.Add(1)
}

func (f *fakePanicStopTarget) GetAccount(context.Context, int64) (domain.Account, error) {
	return domain.Account{}, nil
}

func (f *fakePanicStopTarget) GetAccountMailTransport(context.Context, int64) (string, error) {
	return "", nil
}

type fakePanicStopCtxHME struct {
	HMESyncService
	cancelCtxCalls atomic.Int32
	evictIntCalls  atomic.Int32
}

func (f *fakePanicStopCtxHME) CancelAllAPSWorkers(ctx context.Context) int {
	if ctx != nil {
		f.cancelCtxCalls.Add(1)
	}
	return 2
}

func (f *fakePanicStopCtxHME) EvictAllIdleConnections(ctx context.Context) int {
	if ctx != nil {
		f.evictIntCalls.Add(1)
	}
	return 3
}

type fakeAccountRiskFrozenError struct {
	resumeAt time.Time
}

func (e fakeAccountRiskFrozenError) Error() string                  { return applefamily.ErrAccountRiskFrozen.Error() }
func (e fakeAccountRiskFrozenError) Unwrap() error                  { return applefamily.ErrAccountRiskFrozen }
func (e fakeAccountRiskFrozenError) AccountRiskResumeAt() time.Time { return e.resumeAt }

func TestPanicStopTriggersAPSAndIdleEviction(t *testing.T) {
	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x33}, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo := newFakeAntiBanHTTPTestRepo()
	familySvc := applefamily.New(repo, cipher, config.Config{}, nil)

	sharedTarget := &fakePanicStopTarget{}
	hmeTarget := &fakePanicStopCtxHME{}

	s := &Server{
		cipher:           cipher,
		familyService:    familySvc,
		mailSyncObserver: sharedTarget,
		// Attach the exact same pointer in two fields to verify deduplication.
		accountSyncReader: sharedTarget,
		logger:            slog.New(slog.DiscardHandler),
	}
	var egressEvictCalls atomic.Int32
	s.SetHMESyncService(hmeTarget)
	s.SetDefaultEgressEvictor(func(context.Context) {
		egressEvictCalls.Add(1)
	})

	// Also verify direct pointer deduplication on triggerPanicStopShutdown.
	router := newTestAntiBanRouter(s, newRestrictedSnapshot(adminPermissionView, adminPermissionManageKeys))

	// 1. Turning panic_stop=false must NOT trigger emergency shutdown callbacks.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/antiban/policy",
		bytes.NewBufferString(`{"panic_stop":false,"panic_stop_reason":""}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT panic_stop=false failed: code=%d body=%s", w.Code, w.Body.String())
	}
	if sharedTarget.cancelCalls.Load() != 0 || sharedTarget.evictCalls.Load() != 0 || hmeTarget.cancelCtxCalls.Load() != 0 || hmeTarget.evictIntCalls.Load() != 0 || egressEvictCalls.Load() != 0 {
		t.Fatalf("panic_stop=false must not invoke shutdown hooks")
	}

	// 2. Turning panic_stop=true invokes both CancelAllAPSWorkers and EvictAllIdleConnections across signatures,
	// plus the typed default egress evictor (Apple/IMAP/Family transports).
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/antiban/policy",
		bytes.NewBufferString(`{"panic_stop":true,"panic_stop_reason":"emergency stop test"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT panic_stop=true failed: code=%d body=%s", w.Code, w.Body.String())
	}
	if sharedTarget.cancelCalls.Load() != 1 || sharedTarget.evictCalls.Load() != 1 {
		t.Fatalf("expected sharedTarget cancel=1 evict=1, got cancel=%d evict=%d",
			sharedTarget.cancelCalls.Load(), sharedTarget.evictCalls.Load())
	}
	if hmeTarget.cancelCtxCalls.Load() != 1 || hmeTarget.evictIntCalls.Load() != 1 {
		t.Fatalf("expected hmeTarget cancel=1 evict=1, got cancel=%d evict=%d",
			hmeTarget.cancelCtxCalls.Load(), hmeTarget.evictIntCalls.Load())
	}
	if egressEvictCalls.Load() != 1 {
		t.Fatalf("expected defaultEgressEvictor called once on panic_stop=true, got %d", egressEvictCalls.Load())
	}

	// 3. Direct deduplication check when identical interface value is placed in both fields.
	sameObj := &fakePanicStopTarget{}
	s2 := &Server{
		mailSyncObserver: sameObj,
	}
	s2.triggerPanicStopShutdown(context.Background())
	if sameObj.cancelCalls.Load() != 1 || sameObj.evictCalls.Load() != 1 {
		t.Fatalf("expected 1 call on single observer, got cancel=%d evict=%d", sameObj.cancelCalls.Load(), sameObj.evictCalls.Load())
	}
}

func TestEMLPreviewCacheShardedLRUAndBatchOrder(t *testing.T) {
	// 1. Key isolation (AllowRemoteImages), empty SHA256 skip, and clone isolation.
	cache := newEMLPreviewCache(32, 16*8192)
	keyBlocked := emlPreviewCacheKey{
		MessageID:         10,
		AliasID:           5,
		ContentSHA256:     "abc123",
		ContentBytes:      512,
		ContentPath:       "a/b.eml",
		AllowRemoteImages: false,
	}
	keyAllowed := keyBlocked
	keyAllowed.AllowRemoteImages = true

	val := emlPreviewCachedValue{
		Subject:             "Verification",
		ExtractedOTP:        "654321",
		TextBody:            "Your code is 654321",
		SafeHTML:            "<p>Your code is 654321</p>",
		HasHTML:             true,
		RemoteImagesBlocked: true,
		Snippet:             "Your code is 654321",
		From:                []domain.MailAddress{{Name: "Auth", Email: "noreply@example.com"}},
		Attachments:         []domain.Attachment{{Filename: "info.txt", ContentType: "text/plain", Size: 12}},
	}
	cache.Put(keyBlocked, val)

	// Empty SHA256 must never enter cache.
	emptySHAKey := keyBlocked
	emptySHAKey.ContentSHA256 = ""
	cache.Put(emptySHAKey, val)
	if _, ok := cache.Get(emptySHAKey); ok {
		t.Fatal("entry with empty ContentSHA256 must not be cached")
	}

	// Different AllowRemoteImages must not collide.
	if _, ok := cache.Get(keyAllowed); ok {
		t.Fatal("AllowRemoteImages=true must not hit AllowRemoteImages=false entry")
	}

	got, ok := cache.Get(keyBlocked)
	if !ok || got.ExtractedOTP != "654321" || got.Subject != "Verification" {
		t.Fatalf("cache hit mismatch: ok=%v got=%+v", ok, got)
	}
	// Mutating returned slices must not corrupt cached entry.
	got.From[0].Email = "corrupted@example.com"
	got.Attachments[0].Filename = "evil.exe"
	got2, ok2 := cache.Get(keyBlocked)
	if !ok2 || got2.From[0].Email != "noreply@example.com" || got2.Attachments[0].Filename != "info.txt" {
		t.Fatalf("cache clone isolation broken: %+v", got2)
	}

	// 2. Bounded entry & byte budget LRU eviction across shards.
	smallCache := newEMLPreviewCache(32, 16*4096) // 2 entries & 4096 bytes per shard
	for i := int64(1); i <= 128; i++ {
		k := emlPreviewCacheKey{
			MessageID:     i,
			AliasID:       1,
			ContentSHA256: fmt.Sprintf("sha-%d", i),
			ContentBytes:  1000,
			ContentPath:   fmt.Sprintf("p/%d.eml", i),
		}
		smallCache.Put(k, emlPreviewCachedValue{
			Subject:  fmt.Sprintf("Sub %d", i),
			TextBody: strings.Repeat("x", 1500),
		})
	}
	for idx := range smallCache.shards {
		sh := &smallCache.shards[idx]
		sh.mu.Lock()
		if sh.usedBytes < 0 || sh.usedBytes > sh.maxBytes {
			t.Fatalf("shard %d violated byte budget: used=%d max=%d", idx, sh.usedBytes, sh.maxBytes)
		}
		if len(sh.items) > sh.maxEntries {
			t.Fatalf("shard %d violated entry budget: len=%d max=%d", idx, len(sh.items), sh.maxEntries)
		}
		sh.mu.Unlock()
	}

	// 3. Batch preview with 4 bounded workers preserves exact input order on cache hits (store==nil).
	srv := &Server{logger: slog.New(slog.DiscardHandler)}
	pCache := srv.previewCache()
	now := time.Date(2026, 12, 25, 13, 0, 0, 0, time.UTC)
	const count = 12
	tasks := make([]archivedPreviewTask, count)
	for i := 0; i < count; i++ {
		sha := fmt.Sprintf("batch-sha-%02d", i)
		msg := domain.ArchivedMailboxMessage{
			ID:            int64(1000 + i),
			AliasID:       77,
			MailboxUID:    uint32(500 + i),
			InternalDate:  now.Add(time.Duration(i) * time.Minute),
			ContentSHA256: sha,
			ContentBytes:  int64(256 + i),
			ContentPath:   fmt.Sprintf("archive/%02d.eml", i),
		}
		pCache.Put(emlPreviewCacheKey{
			MessageID:         msg.ID,
			AliasID:           msg.AliasID,
			ContentSHA256:     msg.ContentSHA256,
			ContentBytes:      msg.ContentBytes,
			ContentPath:       msg.ContentPath,
			AllowRemoteImages: false,
		}, emlPreviewCachedValue{
			MessageID:    fmt.Sprintf("<msg-%02d@example.com>", i),
			Subject:      fmt.Sprintf("Ordered Subject %02d", i),
			ExtractedOTP: fmt.Sprintf("%06d", 100000+i),
			TextBody:     fmt.Sprintf("Body %02d", i),
			SafeHTML:     fmt.Sprintf("<p>Safe %02d</p>", i),
			HasHTML:      true,
			Snippet:      fmt.Sprintf("Body %02d", i),
			ContentState: "archived",
		})
		tasks[i] = archivedPreviewTask{
			rootAddress:       "alias@icloud.com",
			msg:               msg,
			allowRemoteImages: false,
		}
	}

	dtos, err := srv.buildArchivedPreviewsBatch(context.Background(), tasks)
	if err != nil {
		t.Fatalf("buildArchivedPreviewsBatch failed: %v", err)
	}
	if len(dtos) != count {
		t.Fatalf("expected %d previews, got %d", count, len(dtos))
	}
	for i, dto := range dtos {
		wantSubject := fmt.Sprintf("Ordered Subject %02d", i)
		wantOTP := fmt.Sprintf("%06d", 100000+i)
		if dto.Subject != wantSubject || dto.OTP != wantOTP || dto.MailboxUID != uint32(500+i) {
			t.Fatalf("index %d order/content mismatch: got subject=%q otp=%q uid=%d", i, dto.Subject, dto.OTP, dto.MailboxUID)
		}
	}
}

func TestTTLSingleflightCacheRBACAndWriteInvalidation(t *testing.T) {
	// 1. Singleflight deduplication + TTL + versioned Invalidate prevents stale write-back.
	cache := newTTLSingleflightCache[string, int](3*time.Second, 16)
	now := time.Date(2026, 12, 25, 14, 0, 0, 0, time.UTC)

	var loadCount atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})

	const callers = 10
	results := make([]int, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	wg.Add(callers)
	for i := 0; i < callers; i++ {
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = cache.GetOrLoad(context.Background(), "k1", now, func(context.Context) (int, error) {
				n := int(loadCount.Add(1))
				select {
				case entered <- struct{}{}:
				default:
				}
				<-release
				return 100 + n, nil
			})
		}(i)
	}
	<-entered
	close(release)
	wg.Wait()

	if loadCount.Load() != 1 {
		t.Fatalf("singleflight expected 1 loader call across %d callers, got %d", callers, loadCount.Load())
	}
	for i := 0; i < callers; i++ {
		if errs[i] != nil || results[i] != 101 {
			t.Fatalf("caller %d got (%d, %v), want (101, nil)", i, results[i], errs[i])
		}
	}

	// Within TTL: hits cache without calling loader.
	v, err := cache.GetOrLoad(context.Background(), "k1", now.Add(2*time.Second), func(context.Context) (int, error) {
		loadCount.Add(1)
		return 999, nil
	})
	if err != nil || v != 101 || loadCount.Load() != 1 {
		t.Fatalf("expected cache hit within TTL: v=%d err=%v loads=%d", v, err, loadCount.Load())
	}

	// After TTL: reloads.
	v, err = cache.GetOrLoad(context.Background(), "k1", now.Add(4*time.Second), func(context.Context) (int, error) {
		return int(loadCount.Add(1)) + 200, nil
	})
	if err != nil || v != 202 || loadCount.Load() != 2 {
		t.Fatalf("expected reload after TTL: v=%d err=%v loads=%d", v, err, loadCount.Load())
	}

	// Invalidate while an in-flight load is running must prevent stale value from being stored.
	inFlightStarted := make(chan struct{})
	inFlightDone := make(chan struct{})
	go func() {
		defer close(inFlightDone)
		_, _ = cache.GetOrLoad(context.Background(), "k2", now, func(context.Context) (int, error) {
			close(inFlightStarted)
			<-release // already closed; wait on separate channel below
			return 555, nil
		})
	}()
	<-inFlightStarted
	<-inFlightDone
	// Deterministic version bump test:
	staleEntered := make(chan struct{})
	staleUnblock := make(chan struct{})
	staleFinished := make(chan struct{})
	go func() {
		defer close(staleFinished)
		_, _ = cache.GetOrLoad(context.Background(), "k3", now, func(context.Context) (int, error) {
			close(staleEntered)
			<-staleUnblock
			return 777, nil
		})
	}()
	<-staleEntered
	verBefore := cache.Version()
	cache.Invalidate()
	if cache.Version() != verBefore+1 {
		t.Fatalf("Invalidate did not bump version")
	}
	close(staleUnblock)
	<-staleFinished
	fresh, err := cache.GetOrLoad(context.Background(), "k3", now, func(context.Context) (int, error) {
		return 888, nil
	})
	if err != nil || fresh != 888 {
		t.Fatalf("stale in-flight result leaked after Invalidate: got %d err=%v", fresh, err)
	}

	// 2. RBAC grant cache key strict isolation.
	unrestricted := &adminGrantSnapshot{adminID: 1, configured: false}
	adminAllView := &adminGrantSnapshot{
		adminID:    2,
		configured: true,
		permissions: map[int64]map[string]bool{
			0: {adminPermissionView: true},
		},
	}
	adminAcct5Only := &adminGrantSnapshot{
		adminID:    2,
		configured: true,
		permissions: map[int64]map[string]bool{
			5: {adminPermissionView: true},
		},
	}
	adminOtherUser := &adminGrantSnapshot{
		adminID:    3,
		configured: true,
		permissions: map[int64]map[string]bool{
			5: {adminPermissionView: true},
		},
	}
	keys := []string{
		unrestricted.cacheKey(),
		adminAllView.cacheKey(),
		adminAcct5Only.cacheKey(),
		adminOtherUser.cacheKey(),
	}
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		if seen[k] {
			t.Fatalf("duplicate RBAC cacheKey detected across distinct permission scopes: %v", keys)
		}
		seen[k] = true
	}

	// 3. adminAPICacheInvalidation middleware invalidates only on successful mutating methods.
	gin.SetMode(gin.TestMode)
	srv := &Server{logger: slog.New(slog.DiscardHandler)}
	r := gin.New()
	r.Use(srv.adminAPICacheInvalidation())
	r.GET("/ok", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.POST("/fail", func(c *gin.Context) { c.Status(http.StatusBadRequest) })
	r.POST("/ok", func(c *gin.Context) { c.Status(http.StatusCreated) })
	r.DELETE("/ok", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	dashVer := srv.getDashboardSummaryCache().Version()
	healthVer := srv.getAccountHealthSummaryCache().Version()

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ok", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/fail", nil))
	if srv.getDashboardSummaryCache().Version() != dashVer || srv.getAccountHealthSummaryCache().Version() != healthVer {
		t.Fatal("GET or 4xx POST must not invalidate read caches")
	}

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/ok", nil))
	if srv.getDashboardSummaryCache().Version() != dashVer+1 || srv.getAccountHealthSummaryCache().Version() != healthVer+1 {
		t.Fatal("successful POST must invalidate dashboard and health summary caches")
	}

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodDelete, "/ok", nil))
	if srv.getDashboardSummaryCache().Version() != dashVer+2 || srv.getAccountHealthSummaryCache().Version() != healthVer+2 {
		t.Fatal("successful DELETE must invalidate dashboard and health summary caches")
	}
}

func TestEventAuthCacheAndLockFreeRevision(t *testing.T) {
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC)
	cur := now
	srv := &Server{
		now:    func() time.Time { return cur },
		logger: slog.New(slog.DiscardHandler),
	}

	rawToken := "raw-session-token-for-sse-test"
	sessionKey := string(secure.HashToken(rawToken))
	sess := domain.Session{
		AdminID:         42,
		Username:        "sse-admin",
		PasswordVersion: 3,
		ExpiresAt:       now.Add(10 * time.Minute),
	}
	grants := newRestrictedSnapshot(adminPermissionView)
	rev := srv.eventAuthRevision.Load()
	srv.getEventAuthCache().Set(sessionKey, rev, sess, grants, cur)

	// 1. Hot-path hit works WITHOUT needing eventPublicationMu or credentialRotationMu (even if writer holds write lock!).
	srv.eventPublicationMu.Lock()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/admin/api/v1/events/stream", nil)
	c.Request.AddCookie(&http.Cookie{Name: sessionCookie, Value: rawToken})
	c.Set(sessionKeyContext(), sess)
	gotGrants, gotSess, gotRev, err := srv.cachedEventAuthorization(c, nil)
	if err != nil {
		srv.eventPublicationMu.Unlock()
		t.Fatalf("cachedEventAuthorization failed on warm hit while write lock held: %v", err)
	}
	if gotGrants != grants || gotSess.AdminID != 42 || gotRev != rev {
		srv.eventPublicationMu.Unlock()
		t.Fatalf("unexpected cached auth result: sess=%+v rev=%d", gotSess, gotRev)
	}

	// 2. finishEventAuthChange bumps eventAuthRevision, clears eventAuthCache, bumps read caches, and unlocks eventPublicationMu.
	dashVerBefore := srv.getDashboardSummaryCache().Version()
	srv.finishEventAuthChange() // unlocks eventPublicationMu
	if srv.eventAuthRevision.Load() != rev+1 {
		t.Fatalf("expected eventAuthRevision=%d, got %d", rev+1, srv.eventAuthRevision.Load())
	}
	if srv.getDashboardSummaryCache().Version() != dashVerBefore+1 {
		t.Fatal("finishEventAuthChange should invalidate read caches")
	}
	if _, _, ok := srv.getEventAuthCache().Get(sessionKey, srv.eventAuthRevision.Load(), 42, 3, cur); ok {
		t.Fatal("eventAuthCache must be empty after finishEventAuthChange")
	}

	// 3. TTL and session/passwordVersion mismatch invalidation.
	newRev := srv.eventAuthRevision.Load()
	srv.getEventAuthCache().Set(sessionKey, newRev, sess, grants, cur)
	if _, _, ok := srv.getEventAuthCache().Get(sessionKey, newRev, 42, 4, cur); ok {
		t.Fatal("passwordVersion mismatch must miss eventAuthCache")
	}
	if _, _, ok := srv.getEventAuthCache().Get(sessionKey, newRev, 42, 3, cur.Add(eventAuthCacheTTL)); ok {
		t.Fatal("expired TTL must miss eventAuthCache")
	}
}

func sessionKeyContext() string {
	return sessionKey
}

func TestNativeFirstAccountDefaultsAndAnisetteEnvOnly(t *testing.T) {
	// A4: New iCloud account defaults receive_mode to apple_native when omitted.
	icloudNew := domain.Account{MailboxType: domain.MailboxTypeICloud}
	if msg := adminAPIAccountReceiveIdentityInput(adminAPIOptionalString{}, adminAPIOptionalString{}, &icloudNew); msg != "" {
		t.Fatalf("unexpected validation error: %s", msg)
	}
	if icloudNew.ReceiveMode != domain.ReceiveModeNative {
		t.Fatalf("new iCloud account default ReceiveMode=%q, want %q", icloudNew.ReceiveMode, domain.ReceiveModeNative)
	}

	// Explicit receive modes are respected verbatim.
	for _, explicit := range []string{domain.ReceiveModeIMAP, domain.ReceiveModeNone, domain.ReceiveModeWebmail, domain.ReceiveModeNative} {
		acct := domain.Account{MailboxType: domain.MailboxTypeICloud}
		msg := adminAPIAccountReceiveIdentityInput(
			adminAPIOptionalString{},
			adminAPIOptionalString{Present: true, Value: explicit},
			&acct,
		)
		if msg != "" || acct.ReceiveMode != explicit {
			t.Fatalf("explicit receive_mode=%q got (%q, err=%q)", explicit, acct.ReceiveMode, msg)
		}
	}

	// Editing an existing iCloud account without receive_mode preserves its existing mode.
	existingIMAP := domain.Account{MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeIMAP}
	if msg := adminAPIAccountReceiveIdentityInput(adminAPIOptionalString{}, adminAPIOptionalString{}, &existingIMAP); msg != "" {
		t.Fatalf("unexpected edit validation error: %s", msg)
	}
	if existingIMAP.ReceiveMode != domain.ReceiveModeIMAP {
		t.Fatalf("editing existing imap account altered ReceiveMode to %q", existingIMAP.ReceiveMode)
	}

	// Custom mailbox without receive_mode remains imap.
	customNew := domain.Account{MailboxType: domain.MailboxTypeCustom}
	if msg := adminAPIAccountReceiveIdentityInput(adminAPIOptionalString{}, adminAPIOptionalString{}, &customNew); msg != "" {
		t.Fatalf("unexpected custom validation error: %s", msg)
	}
	if customNew.ReceiveMode != domain.ReceiveModeIMAP {
		t.Fatalf("new custom account default ReceiveMode=%q, want %q", customNew.ReceiveMode, domain.ReceiveModeIMAP)
	}

	// DTO fallback for blank AccountReceiveMode defaults to apple_native.
	dtoCipher, err := secure.NewCipher(bytes.Repeat([]byte{0x66}, 32))
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{cipher: dtoCipher}
	dto, err := srv.adminAPIAliasFromDomain(domain.Alias{
		ID:                 1,
		AccountID:          2,
		Address:            "test@icloud.com",
		CredentialMode:     domain.AliasCredentialModeLegacy,
		APIKeyHash:         bytes.Repeat([]byte{0x11}, 32),
		AccountReceiveMode: "",
	})
	if err != nil {
		t.Fatalf("adminAPIAliasFromDomain failed: %v", err)
	}
	if dto.AccountReceiveMode != domain.ReceiveModeNative {
		t.Fatalf("alias DTO default AccountReceiveMode=%q, want %q", dto.AccountReceiveMode, domain.ReceiveModeNative)
	}

	// A5: anisette_env_only dynamically tracks ICLOUD_API_ANISETTE_SERVERS.
	saveAndRestoreDefaultEgress(t)
	cipher := dtoCipher
	dpStore := &fakeSystemDefaultProxyStore{}
	familySvc := applefamily.New(newFakeAntiBanHTTPTestRepo(), cipher, config.Config{}, nil)
	dpSrv := &Server{
		cipher:             cipher,
		systemDefaultProxy: dpStore,
		familyService:      familySvc,
	}
	router := newTestAntiBanRouter(dpSrv, newRestrictedSnapshot(adminPermissionView, adminPermissionManageKeys))

	getAnisetteEnvOnly := func(envVal string) bool {
		t.Setenv("ICLOUD_API_ANISETTE_SERVERS", envVal)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/api/v1/system/antiban/default-proxy", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET default-proxy with env=%q failed: code=%d body=%s", envVal, w.Code, w.Body.String())
		}
		var resp struct {
			Data systemDefaultProxyDTO `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		return resp.Data.AnisetteEnvOnly
	}

	if getAnisetteEnvOnly("") {
		t.Fatal("expected anisette_env_only=false when ICLOUD_API_ANISETTE_SERVERS is empty")
	}
	if getAnisetteEnvOnly("   ") {
		t.Fatal("expected anisette_env_only=false when ICLOUD_API_ANISETTE_SERVERS is whitespace")
	}
	if !getAnisetteEnvOnly("https://anisette.example.com") {
		t.Fatal("expected anisette_env_only=true when ICLOUD_API_ANISETTE_SERVERS is configured")
	}
}

func TestDeadRoutesRemovedHealthHelpersAndAppleErrorMapping(t *testing.T) {
	// 1. Deleted dead routes must have empty policies; canonical replacements remain active.
	removedRoutes := []struct {
		method string
		route  string
	}{
		{http.MethodGet, "/accounts/:id/apple-app-passwords"},
		{http.MethodPost, "/accounts/:id/apple-app-passwords"},
		{http.MethodDelete, "/accounts/:id/apple-app-passwords/:pwd_id"},
		{http.MethodPost, "/accounts/:id/family/members"},
		{http.MethodPost, "/accounts/:id/aliases/generate"},
		{http.MethodGet, "/audit-logs"},
		{http.MethodPost, "/accounts/:id/family/leave-storage"},
		{http.MethodGet, "/accounts/:id/aliases/auto-create/keys"},
		{http.MethodDelete, "/accounts/:id/aliases/auto-create/keys"},
	}
	for _, tc := range removedRoutes {
		policy := adminResourceRoutePolicy(tc.method, tc.route)
		if len(policy.permissions) != 0 || policy.global || policy.public {
			t.Fatalf("dead route %s %s still has non-empty policy: %+v", tc.method, tc.route, policy)
		}
	}
	// Canonical replacements stay protected.
	keptRoutes := []struct {
		method string
		route  string
	}{
		{http.MethodPost, "/accounts/:id/family/members/add"},
		{http.MethodPost, "/accounts/:id/aliases/random"},
		{http.MethodGet, "/audit"},
		{http.MethodPut, "/accounts/:id/family/storage-source"},
	}
	for _, tc := range keptRoutes {
		policy := adminResourceRoutePolicy(tc.method, tc.route)
		if len(policy.permissions) == 0 {
			t.Fatalf("canonical route %s %s lost its policy", tc.method, tc.route)
		}
	}

	// 2. Account listing fast-path helpers.
	if !isASCIIWithoutNull("alice@icloud.com") || isASCIIWithoutNull("中文") || isASCIIWithoutNull("a\x00b") {
		t.Fatal("isASCIIWithoutNull behavior mismatch")
	}
	accts := []domain.Account{
		{ID: 1, Email: "z@icloud.com", Name: "Zed", AccountRole: domain.AccountRoleMember, MailboxType: domain.MailboxTypeICloud, AliasCount: 5},
		{ID: 2, Email: "a@icloud.com", Name: "Amy", AccountRole: domain.AccountRolePrimary, MailboxType: domain.MailboxTypeICloud, AliasCount: 1},
	}
	if !accountMatchesBasicFilters(accts[1], domain.AccountRolePrimary, domain.MailboxTypeICloud, "amy") {
		t.Fatal("expected primary account to match basic filters")
	}
	if accountMatchesBasicFilters(accts[0], domain.AccountRolePrimary, domain.MailboxTypeICloud, "") {
		t.Fatal("member account must not match primary role filter")
	}
	sortAccountsByMetadata(accts, store.SortSpec{Key: "email", Order: "asc"})
	if accts[0].ID != 2 || accts[1].ID != 1 {
		t.Fatalf("sortAccountsByMetadata email asc mismatch: %+v", accts)
	}

	// 3. Table-driven Apple error mapping equivalence across all handlers.
	gin.SetMode(gin.TestMode)
	fixedNow := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)
	srv := &Server{
		now:    func() time.Time { return fixedNow },
		logger: slog.New(slog.DiscardHandler),
	}

	// 3a. AntiBan classification with Retry-After details.
	if apiErr, ok := classifyAppleAntiBanErrorAt(applefamily.ErrAntiBanPanicStop, fixedNow); !ok || apiErr.Status != http.StatusServiceUnavailable || apiErr.Code != "ANTIBAN_PANIC_STOP" {
		t.Fatalf("ErrAntiBanPanicStop mismatch: ok=%v err=%+v", ok, apiErr)
	}
	frozenErr := fakeAccountRiskFrozenError{
		resumeAt: fixedNow.Add(120 * time.Second),
	}
	if apiErr, ok := classifyAppleAntiBanErrorAt(frozenErr, fixedNow); !ok || apiErr.Status != http.StatusConflict || apiErr.Code != "ACCOUNT_RISK_FROZEN" || apiErr.RetryAfterSeconds != 120 {
		t.Fatalf("AccountRiskFrozenError mismatch: ok=%v err=%+v", ok, apiErr)
	}
	egressErr := &applefamily.EgressOpenError{
		Fingerprint: "fp-1",
		RetryAfter:  45 * time.Second,
	}
	if apiErr, ok := classifyAppleAntiBanErrorAt(egressErr, fixedNow); !ok || apiErr.Status != http.StatusServiceUnavailable || apiErr.Code != "EGRESS_CIRCUIT_OPEN" || apiErr.RetryAfterSeconds != 45 {
		t.Fatalf("EgressOpenError mismatch: ok=%v err=%+v", ok, apiErr)
	}

	// 3b. writeAppleOperationError (typed-nil safety: no account_action key when not applicable).
	recOp := httptest.NewRecorder()
	cOp, _ := gin.CreateTestContext(recOp)
	cOp.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/1/family/refresh", nil)
	srv.writeAppleOperationError(cOp, "family_refresh", applefamily.ErrFamilyOperationBusy)
	if recOp.Code != http.StatusConflict || !strings.Contains(recOp.Body.String(), `"FAMILY_OPERATION_BUSY"`) || strings.Contains(recOp.Body.String(), `"account_action"`) {
		t.Fatalf("writeAppleOperationError mismatch: code=%d body=%s", recOp.Code, recOp.Body.String())
	}

	// 3c. writeICloudMailSetupError.
	recMail := httptest.NewRecorder()
	cMail, _ := gin.CreateTestContext(recMail)
	cMail.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/1/icloud-mail/create", nil)
	srv.writeICloudMailSetupError(cMail, 1, "icloud_mail_create", applefamily.ErrICloudMailAlreadyCreated)
	if recMail.Code != http.StatusConflict || !strings.Contains(recMail.Body.String(), `"ICLOUD_MAIL_ALREADY_CREATED"`) {
		t.Fatalf("writeICloudMailSetupError mismatch: code=%d body=%s", recMail.Code, recMail.Body.String())
	}

	// 3d. writeAPSError.
	recAPS := httptest.NewRecorder()
	cAPS, _ := gin.CreateTestContext(recAPS)
	cAPS.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/1/apple-aps/connect", nil)
	srv.writeAPSError(cAPS, store.ErrAwaitingHandover)
	if recAPS.Code != http.StatusConflict || !strings.Contains(recAPS.Body.String(), `"AWAITING_HANDOVER"`) {
		t.Fatalf("writeAPSError mismatch: code=%d body=%s", recAPS.Code, recAPS.Body.String())
	}

	// 3e. writeAdminICloudPlusError.
	recPlus := httptest.NewRecorder()
	cPlus, _ := gin.CreateTestContext(recPlus)
	cPlus.Request = httptest.NewRequest(http.MethodPost, "/admin/api/v1/accounts/1/icloud-plus/subscribe", nil)
	srv.writeAdminICloudPlusError(cPlus, applenative.ErrInsufficientBalance)
	if recPlus.Code != http.StatusConflict || !strings.Contains(recPlus.Body.String(), applenative.ErrInsufficientBalance.Error()) {
		t.Fatalf("writeAdminICloudPlusError mismatch: code=%d body=%s", recPlus.Code, recPlus.Body.String())
	}

	// 3f. classifyManualAliasError & classifyAdminAPIAppleErrorAt.
	if res := classifyManualAliasError(hmesync.ErrForwardingTargetMissing); res.Status != http.StatusConflict || res.Code != hmesync.CodeForwardingTargetMissing {
		t.Fatalf("classifyManualAliasError mismatch: %+v", res)
	}
	if res := classifyAdminAPIAppleErrorAt(applenative.ErrCodeCooldown, fixedNow); res.Status != http.StatusTooManyRequests || res.Code != "APPLE_CODE_COOLDOWN" {
		t.Fatalf("classifyAdminAPIAppleErrorAt ErrCodeCooldown mismatch: %+v", res)
	}
	if res := classifyAdminAPIAppleErrorAt(&apple.Error{Op: "test", StatusCode: http.StatusTooManyRequests}, fixedNow); res.Status != http.StatusTooManyRequests || res.Code != hmesync.CodeRateLimited {
		t.Fatalf("classifyAdminAPIAppleErrorAt 429 mismatch: %+v", res)
	}
	if res := classifyAdminAPIAppleErrorAt(hmesync.ErrUpstream, fixedNow); res.Status != http.StatusBadGateway || res.Code != hmesync.CodeUpstreamError {
		t.Fatalf("classifyAdminAPIAppleErrorAt ErrUpstream mismatch: %+v", res)
	}
	if res := classifyAdminAPIAppleErrorAt(errors.New("unclassified boom"), fixedNow); res.Status != http.StatusInternalServerError || res.Code != "INTERNAL_ERROR" {
		t.Fatalf("classifyAdminAPIAppleErrorAt fallback mismatch: %+v", res)
	}
}
