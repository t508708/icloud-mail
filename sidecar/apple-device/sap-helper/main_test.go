package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sidecar-sap-helper/internal/sap"
)

type fakeSigner struct {
	sig    []byte
	closed bool
}

func (f *fakeSigner) Sign(_ context.Context, _ []byte) ([]byte, error) {
	return f.sig, nil
}

func (f *fakeSigner) Close() error {
	f.closed = true
	return nil
}

func TestConfiguredMaxSignersDefaultsAndCap(t *testing.T) {
	t.Setenv("SIDECAR_SAP_MAX_SIGNERS_PER_WORKER", "")
	if got := configuredMaxSigners(); got != 8 {
		t.Fatalf("default configuredMaxSigners()=%d, want 8", got)
	}
	t.Setenv("SIDECAR_SAP_MAX_SIGNERS_PER_WORKER", "16")
	if got := configuredMaxSigners(); got != 16 {
		t.Fatalf("configuredMaxSigners(16)=%d, want 16", got)
	}
	t.Setenv("SIDECAR_SAP_MAX_SIGNERS_PER_WORKER", "999")
	if got := configuredMaxSigners(); got != 32 {
		t.Fatalf("configuredMaxSigners(999)=%d, want 32", got)
	}
}

func TestSetupClientRouteCacheCapacityAndAppleRootCA(t *testing.T) {
	pool := newSignerPool(8, time.Minute)
	defer pool.closeAll()

	clients := make([]*http.Client, 0, 32)
	for i := 0; i < 32; i++ {
		c, err := pool.setupClient(fmt.Sprintf("http://127.0.0.1:%d", 20000+i))
		if err != nil {
			t.Fatalf("setupClient[%d] failed: %v", i, err)
		}
		clients = append(clients, c)
	}
	// All 32 routes should still be cached (same client pointer for route 0).
	c0Again, err := pool.setupClient("http://127.0.0.1:20000")
	if err != nil {
		t.Fatalf("setupClient[0] reuse failed: %v", err)
	}
	if c0Again != clients[0] {
		t.Fatal("expected route 0 to remain cached at capacity 32")
	}

	// Verify TLS config mounts Apple Root CA without disabling verification.
	tr, ok := c0Again.Transport.(*http.Transport)
	if !ok || tr.TLSClientConfig == nil {
		t.Fatal("expected *http.Transport with TLSClientConfig")
	}
	if tr.TLSClientConfig.RootCAs == nil {
		t.Fatal("expected non-nil RootCAs with Apple Root CA")
	}
	if tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("TLS verification must never be disabled")
	}
	if tr.TLSClientConfig.MinVersion < tls.VersionTLS12 {
		t.Fatalf("expected TLS >= 1.2, got %x", tr.TLSClientConfig.MinVersion)
	}
}

func TestHandleSignForwardsDynamicUserAgentAndOSVersion(t *testing.T) {
	pool := newSignerPool(8, time.Minute)
	defer pool.closeAll()

	var captured sap.Config
	pool.newSignerFn = func(ctx context.Context, cfg sap.Config) (sap.ActionSigner, error) {
		captured = cfg
		return &fakeSigner{sig: []byte("signed-bytes")}, nil
	}

	req := rpcRequest{
		ID:          1,
		HardwareHex: "AABBCCDDEEFF",
		SetupURL:    "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/signSapSetup",
		CertURL:     "https://static.ips.apple.com/sap/cert.plist",
		Version:     200,
		BodyB64:     base64.StdEncoding.EncodeToString([]byte("payload")),
		ProxyURL:    "socks5h://user:pass@127.0.0.1:1080",
		UserAgent:   "AppStore/3.0 (Macintosh; OS X 15.2; 24C101)",
		OSVersion:   "15.2",
		TimeoutMS:   5000,
	}
	sigB64, err := handleSignContext(context.Background(), pool, req)
	if err != nil {
		t.Fatalf("handleSignContext failed: %v", err)
	}
	if sigB64 != base64.StdEncoding.EncodeToString([]byte("signed-bytes")) {
		t.Fatalf("unexpected signature %q", sigB64)
	}
	if captured.UserAgent != req.UserAgent {
		t.Fatalf("expected UserAgent=%q, got %q", req.UserAgent, captured.UserAgent)
	}
	if captured.OSVersion != req.OSVersion {
		t.Fatalf("expected OSVersion=%q, got %q", req.OSVersion, captured.OSVersion)
	}
	if captured.HTTPClient == nil {
		t.Fatal("expected non-nil HTTPClient for socks5h proxy")
	}
}

type trackedSigner struct{ closes atomic.Int32 }

func (s *trackedSigner) Sign(context.Context, []byte) ([]byte, error) { return []byte("ok"), nil }
func (s *trackedSigner) Close() error                                 { s.closes.Add(1); return nil }

func TestPoolEvictsRoutesAndIdleSigners(t *testing.T) {
	p := newSignerPool(1, time.Minute)
	defer p.closeAll()
	p.maxRoutes = 2
	first, err := p.setupClient("http://127.0.0.1:18001")
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"http://127.0.0.1:18002", "http://127.0.0.1:18003"} {
		if _, err := p.setupClient(route); err != nil {
			t.Fatal(err)
		}
	}
	if len(p.routes) != 2 {
		t.Fatalf("route count=%d", len(p.routes))
	}
	recreated, err := p.setupClient("http://127.0.0.1:18001")
	if err != nil || recreated == first {
		t.Fatal("oldest route was not evicted")
	}
	now := time.Now()
	p.nowFn = func() time.Time { return now }
	s := &trackedSigner{}
	if err := p.acquireCreateSlot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !p.promoteCreateToInUse(s) {
		t.Fatal("pool unexpectedly closed")
	}
	p.checkin("a", s)
	now = now.Add(time.Minute)
	if p.evictExpired() != 1 || s.closes.Load() != 1 {
		t.Fatal("expired signer was not closed once")
	}
	creating, idle, inUse, closing, peak := p.stats()
	if creating+idle+inUse+closing != 0 || peak > 1 {
		t.Fatal("pool exceeded capacity or retained signer")
	}
}

func TestPoolCloseWakesWaitersAndClosesLateCreation(t *testing.T) {
	p := newSignerPool(1, time.Minute)
	p.startJanitor(time.Hour)
	p.startJanitor(time.Hour)
	if err := p.acquireCreateSlot(context.Background()); err != nil {
		t.Fatal(err)
	}
	waiter := make(chan error, 1)
	go func() { waiter <- p.acquireCreateSlot(context.Background()) }()
	done := make(chan struct{})
	go func() { p.closeAll(); close(done) }()
	select {
	case err := <-waiter:
		if err == nil || err.Error() != "sap_pool_closed" {
			t.Fatalf("waiter err=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiting creation was not woken")
	}
	s := &trackedSigner{}
	if p.promoteCreateToInUse(s) {
		t.Fatal("closed pool accepted signer")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("close did not finish")
	}
	if s.closes.Load() != 1 {
		t.Fatalf("close count=%d", s.closes.Load())
	}
	if _, err := p.setupClient(""); err == nil {
		t.Fatal("closed pool accepted route")
	}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(p.closeAll)
	}
	wg.Wait()
	p.startJanitor(time.Millisecond)
}

func TestPoolReleasesFailedFactoryResult(t *testing.T) {
	p := newSignerPool(1, time.Minute)
	defer p.closeAll()
	s := &trackedSigner{}
	p.newSignerFn = func(context.Context, sap.Config) (sap.ActionSigner, error) {
		return s, errors.New("setup error")
	}
	req := rpcRequest{HardwareHex: "AABBCCDDEEFF", SetupURL: "https://setup.apple.com/", CertURL: "https://cert.apple.com/", BodyB64: "eA=="}
	if _, err := handleSignContext(context.Background(), p, req); err == nil {
		t.Fatal("factory error ignored")
	}
	if s.closes.Load() != 1 {
		t.Fatal("partial signer was not closed")
	}
	creating, idle, inUse, closing, _ := p.stats()
	if creating+idle+inUse+closing != 0 {
		t.Fatal("factory failure leaked a slot")
	}
	req.ProxyURL = "http://127.0.0.1:65536"
	if _, err := handleSignContext(context.Background(), p, req); err == nil {
		t.Fatal("invalid proxy accepted")
	}
	creating, _, _, _, _ = p.stats()
	if creating != 0 {
		t.Fatal("invalid proxy leaked a slot")
	}
}

type blockingSignSigner struct {
	started chan struct{}
	closes  atomic.Int32
}

func (b *blockingSignSigner) Sign(ctx context.Context, _ []byte) ([]byte, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (b *blockingSignSigner) Close() error {
	b.closes.Add(1)
	return nil
}

func TestHandleSignEnforcesSignTimeout(t *testing.T) {
	p := newSignerPool(2, time.Minute)
	defer p.closeAll()

	blocker := &blockingSignSigner{started: make(chan struct{}, 1)}
	p.newSignerFn = func(context.Context, sap.Config) (sap.ActionSigner, error) {
		return blocker, nil
	}

	req := rpcRequest{
		ID:          7,
		HardwareHex: "AABBCCDDEEFF",
		SetupURL:    "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/signSapSetup",
		CertURL:     "https://static.ips.apple.com/sap/cert.plist",
		Version:     200,
		BodyB64:     base64.StdEncoding.EncodeToString([]byte("payload")),
		TimeoutMS:   120,
	}
	start := time.Now()
	_, err := handleSignContext(context.Background(), p, req)
	elapsed := time.Since(start)
	if err == nil || err.Error() != "sap_sign_timeout" {
		t.Fatalf("expected sap_sign_timeout, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("sign timeout took too long: %v", elapsed)
	}
	if blocker.closes.Load() != 1 {
		t.Fatalf("expected timed-out signer to be discarded/closed once, got %d", blocker.closes.Load())
	}
	creating, idle, inUse, closing, _ := p.stats()
	if creating+idle+inUse+closing != 0 {
		t.Fatalf("pool leaked slots after sign timeout: creating=%d idle=%d inUse=%d closing=%d", creating, idle, inUse, closing)
	}
}

func TestServeRPCShutdownNotBlockedByFullSlots(t *testing.T) {
	p := newSignerPool(1, time.Minute)
	defer p.closeAll()

	blocker := &blockingSignSigner{started: make(chan struct{}, 2)}
	p.newSignerFn = func(context.Context, sap.Config) (sap.ActionSigner, error) {
		return blocker, nil
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inR.Close()
	defer outR.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer outW.Close()
		serveRPC(inR, outW, p)
	}()

	reader := bufio.NewScanner(outR)
	if !reader.Scan() {
		t.Fatal("missing ready banner")
	}
	var ready rpcResponse
	if err := json.Unmarshal(reader.Bytes(), &ready); err != nil || !ready.Ready {
		t.Fatalf("unexpected ready banner: %s (%v)", reader.Text(), err)
	}

	// Saturate the single slot with two in-flight requests (1 active + 1 queued on slots).
	signReq1 := rpcRequest{
		ID:          1,
		HardwareHex: "AABBCCDDEEFF",
		SetupURL:    "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/signSapSetup",
		CertURL:     "https://static.ips.apple.com/sap/cert.plist",
		Version:     200,
		BodyB64:     base64.StdEncoding.EncodeToString([]byte("payload-1")),
		TimeoutMS:   30000,
	}
	signReq2 := signReq1
	signReq2.ID = 2

	enc := json.NewEncoder(inW)
	if err := enc.Encode(signReq1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-blocker.started:
	case <-time.After(2 * time.Second):
		t.Fatal("first sign request did not reach Sign()")
	}
	if err := enc.Encode(signReq2); err != nil {
		t.Fatal(err)
	}
	// Send shutdown while slots are completely saturated; stdin loop must NOT block.
	if err := enc.Encode(rpcRequest{ID: 99, Op: "shutdown"}); err != nil {
		t.Fatal(err)
	}
	_ = inW.Close()

	responses := make(map[int64]rpcResponse)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for reader.Scan() {
			var resp rpcResponse
			if err := json.Unmarshal(reader.Bytes(), &resp); err == nil {
				responses[resp.ID] = resp
			}
		}
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serveRPC shutdown hung when worker slots were saturated")
	}
	<-readDone

	shutdownResp, ok := responses[99]
	if !ok || !shutdownResp.OK {
		t.Fatalf("expected shutdown ok:true, got %+v (all=%+v)", shutdownResp, responses)
	}
	if responses[1].Error != "sap_pool_closed" {
		t.Fatalf("expected req 1 cancelled with sap_pool_closed, got %+v", responses[1])
	}
	if responses[2].Error != "sap_pool_closed" {
		t.Fatalf("expected req 2 cancelled with sap_pool_closed, got %+v", responses[2])
	}
}
