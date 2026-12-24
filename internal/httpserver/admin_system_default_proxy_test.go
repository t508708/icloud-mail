package httpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
)

type fakeSystemDefaultProxyStore struct {
	mu    sync.Mutex
	cfg   domain.SystemDefaultProxyConfig
	saves int
}

func (f *fakeSystemDefaultProxyStore) GetSystemDefaultProxyConfig(context.Context) (domain.SystemDefaultProxyConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cfg, nil
}

func (f *fakeSystemDefaultProxyStore) SaveSystemDefaultProxyConfig(_ context.Context, cfg domain.SystemDefaultProxyConfig) (domain.SystemDefaultProxyConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saves++
	cfg.Revision = f.cfg.Revision + 1
	cfg.UpdatedAt = time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	f.cfg = cfg
	return cfg, nil
}

func saveAndRestoreDefaultEgress(t *testing.T) {
	t.Helper()
	prev := netproxy.DefaultEgressInfo()
	prevPolicy := netproxy.DefaultPolicy()
	t.Cleanup(func() {
		netproxy.SetEnvDefaultEgress(prev.EnvConfig)
		if prev.Source == netproxy.EgressSourceAdmin {
			netproxy.SetAdminDefaultEgress(prev.Config)
		} else {
			netproxy.SetAdminDefaultEgress(netproxy.Config{})
		}
		netproxy.SetDefaultPolicy(prevPolicy)
	})
}

func TestSystemDefaultProxyRoutePolicyAndLabels(t *testing.T) {
	cases := []struct {
		method string
		route  string
		perm   string
	}{
		{http.MethodGet, "/system/antiban/default-proxy", adminPermissionView},
		{http.MethodPut, "/system/antiban/default-proxy", adminPermissionManageKeys},
		{http.MethodPost, "/system/antiban/default-proxy/test", adminPermissionManageKeys},
	}
	for _, tc := range cases {
		policy := adminResourceRoutePolicy(tc.method, tc.route)
		if !policy.global || !slices.Equal(policy.permissions, []string{tc.perm}) {
			t.Fatalf("%s %s policy mismatch: %+v", tc.method, tc.route, policy)
		}
		if got := additionalHTTPOperation(tc.route, tc.method); got == "" {
			t.Fatalf("missing operation label for %s %s", tc.method, tc.route)
		}
	}
}

func TestSystemDefaultProxyHandlersLifecycleAndRedaction(t *testing.T) {
	saveAndRestoreDefaultEgress(t)
	netproxy.SetEnvDefaultEgress(netproxy.Config{Endpoint: "http://envuser:envsecret@env.example.com:8080"})
	netproxy.SetAdminDefaultEgress(netproxy.Config{})

	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x55}, 32))
	if err != nil {
		t.Fatal(err)
	}
	dpStore := &fakeSystemDefaultProxyStore{}
	repo := newFakeAntiBanHTTPTestRepo()
	familySvc := applefamily.New(repo, cipher, config.Config{}, nil)

	var evictCalls atomic.Int32
	s := &Server{
		cipher:             cipher,
		systemDefaultProxy: dpStore,
		familyService:      familySvc,
		defaultEgressEvict: func(context.Context) { evictCalls.Add(1) },
	}

	viewRouter := newTestAntiBanRouter(s, newRestrictedSnapshot(adminPermissionView))
	manageRouter := newTestAntiBanRouter(s, newRestrictedSnapshot(adminPermissionView, adminPermissionManageKeys))

	// View-only operator can GET masked state (and see it in /system/antiban), but cannot PUT or test.
	w := httptest.NewRecorder()
	viewRouter.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/api/v1/system/antiban/default-proxy", nil))
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET default-proxy failed: code=%d cc=%q body=%s", w.Code, w.Header().Get("Cache-Control"), w.Body.String())
	}
	if strings.Contains(w.Body.String(), "envsecret") || strings.Contains(w.Body.String(), "envuser") {
		t.Fatalf("GET default-proxy leaked env credentials: %s", w.Body.String())
	}
	var envResp struct {
		Data systemDefaultProxyDTO `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envResp); err != nil {
		t.Fatal(err)
	}
	if envResp.Data.EffectiveSource != "env" || !envResp.Data.EnvConfigured || envResp.Data.EnvSummary != "http://env.example.com:8080" {
		t.Fatalf("unexpected initial DTO: %+v", envResp.Data)
	}

	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/antiban/default-proxy", bytes.NewBufferString(`{"enabled":true,"endpoint":"http://proxy.example.com:9090"}`))
	req.Header.Set("Content-Type", "application/json")
	viewRouter.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("view-only PUT expected 403, got %d body=%s", w.Code, w.Body.String())
	}

	// Validation errors: clear_upstream conflict, enabled without endpoint, loopback blocked.
	for name, body := range map[string]string{
		"clear_upstream_conflict": `{"enabled":false,"clear_upstream":true,"upstream":"http://up.example.com:8080"}`,
		"enabled_empty_endpoint":  `{"enabled":true}`,
		"loopback_blocked":        `{"enabled":true,"endpoint":"http://u:secret@127.0.0.1:17902"}`,
	} {
		w = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/antiban/default-proxy", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		manageRouter.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s expected 400, got %d body=%s", name, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "secret") {
			t.Fatalf("%s leaked credentials: %s", name, w.Body.String())
		}
	}

	// Save admin override -> hot applies, redacts credentials, evicts pools.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/antiban/default-proxy",
		bytes.NewBufferString(`{"enabled":true,"endpoint":"http://adminuser:adminsecret@exit.example.com:17902","upstream":"socks5://upuser:upsecret@relay.example.com:1080"}`))
	req.Header.Set("Content-Type", "application/json")
	manageRouter.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT default-proxy failed: code=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "adminsecret") || strings.Contains(w.Body.String(), "upsecret") || strings.Contains(w.Body.String(), "adminuser") {
		t.Fatalf("PUT default-proxy leaked credentials: %s", w.Body.String())
	}
	var savedResp struct {
		Data systemDefaultProxyDTO `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &savedResp); err != nil {
		t.Fatal(err)
	}
	if !savedResp.Data.Enabled || !savedResp.Data.Configured || !savedResp.Data.UpstreamConfigured ||
		!savedResp.Data.EndpointHasAuth || !savedResp.Data.UpstreamHasAuth ||
		savedResp.Data.EndpointMasked != "http://***@exit.example.com:17902" ||
		savedResp.Data.EffectiveSource != "admin" || savedResp.Data.Revision != 1 || evictCalls.Load() != 1 {
		t.Fatalf("unexpected saved DTO or evict count (%d): %+v", evictCalls.Load(), savedResp.Data)
	}
	if got := netproxy.DefaultEgressInfo(); got.Source != netproxy.EgressSourceAdmin || got.Config.Endpoint != "http://adminuser:adminsecret@exit.example.com:17902" {
		t.Fatalf("runtime default egress not hot-applied: %+v", got)
	}

	// Overview endpoint embeds masked default_proxy.
	w = httptest.NewRecorder()
	viewRouter.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/api/v1/system/antiban", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /system/antiban failed: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "adminsecret") || !strings.Contains(w.Body.String(), `"default_proxy":{`) {
		t.Fatalf("GET /system/antiban missing masked default_proxy: %s", w.Body.String())
	}

	// Disable without clearing keeps encrypted config but reverts runtime to env baseline and evicts.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/antiban/default-proxy", bytes.NewBufferString(`{"enabled":false}`))
	req.Header.Set("Content-Type", "application/json")
	manageRouter.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT disable failed: %d %s", w.Code, w.Body.String())
	}
	if got := netproxy.DefaultEgressInfo(); got.Source != netproxy.EgressSourceEnv || evictCalls.Load() != 2 {
		t.Fatalf("expected revert to env and evict=2, got %+v evict=%d", got, evictCalls.Load())
	}

	// Clear all wipes stored ciphertexts, stays reverted to env, and evicts again.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/admin/api/v1/system/antiban/default-proxy", bytes.NewBufferString(`{"clear_all":true}`))
	req.Header.Set("Content-Type", "application/json")
	manageRouter.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT clear_all failed: %d %s", w.Code, w.Body.String())
	}
	if dpStore.cfg.EndpointCiphertext != "" || dpStore.cfg.UpstreamCiphertext != "" || evictCalls.Load() != 3 {
		t.Fatalf("expected cleared ciphertexts and evict=3, got %+v evict=%d", dpStore.cfg, evictCalls.Load())
	}
}

func TestSystemDefaultProxyTestEndpoint(t *testing.T) {
	saveAndRestoreDefaultEgress(t)
	netproxy.SetEnvDefaultEgress(netproxy.Config{})
	netproxy.SetAdminDefaultEgress(netproxy.Config{})

	policy, err := netproxy.ParsePolicy("false", "127.0.0.1/32")
	if err != nil {
		t.Fatal(err)
	}
	netproxy.SetDefaultPolicy(policy)

	// Local HTTPS target stub for iCloud and GSA probes.
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer target.Close()
	prevICloud := systemDefaultProxyICloudURL
	prevGSA := systemDefaultProxyGSAURL
	systemDefaultProxyICloudURL = target.URL
	systemDefaultProxyGSAURL = target.URL
	t.Cleanup(func() {
		systemDefaultProxyICloudURL = prevICloud
		systemDefaultProxyGSAURL = prevGSA
	})

	// Minimal HTTP CONNECT tunnel proxy on loopback.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			clientConn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func(cc net.Conn) {
				defer cc.Close()
				br := bufio.NewReader(cc)
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				for {
					h, err := br.ReadString('\n')
					if err != nil || h == "\r\n" {
						break
					}
				}
				parts := strings.Fields(line)
				if len(parts) < 2 || parts[0] != http.MethodConnect {
					_, _ = cc.Write([]byte("HTTP/1.1 405 Method Not Allowed\r\n\r\n"))
					return
				}
				up, err := net.DialTimeout("tcp", parts[1], 3*time.Second)
				if err != nil {
					_, _ = cc.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
					return
				}
				defer up.Close()
				_, _ = cc.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
				go func() { _, _ = io.Copy(up, br) }()
				_, _ = io.Copy(cc, up)
			}(clientConn)
		}
	}()

	s := &Server{systemDefaultProxy: &fakeSystemDefaultProxyStore{}}
	manageRouter := newTestAntiBanRouter(s, newRestrictedSnapshot(adminPermissionView, adminPermissionManageKeys))

	// Empty config with no active fallback returns 400.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/api/v1/system/antiban/default-proxy/test", bytes.NewBufferString(`{}`))
	req.Header.Set("Content-Type", "application/json")
	manageRouter.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("empty test expected 400, got %d body=%s", w.Code, w.Body.String())
	}

	// Self-signed target cert causes proxy connect failure without leaking credentials.
	proxyURL := "http://probeuser:probesecret@" + ln.Addr().String()
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/api/v1/system/antiban/default-proxy/test",
		bytes.NewBufferString(`{"endpoint":"`+proxyURL+`"}`))
	req.Header.Set("Content-Type", "application/json")
	manageRouter.ServeHTTP(w, req)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 for self-signed TLS target, got %d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "probesecret") || strings.Contains(w.Body.String(), "probeuser") {
		t.Fatalf("test error leaked credentials: %s", w.Body.String())
	}

	// Use an unreachable HTTP plain URL isn't needed; verify clear_upstream conflict returns 400.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/api/v1/system/antiban/default-proxy/test",
		bytes.NewBufferString(`{"clear_upstream":true,"upstream":"http://up.example.com:8080"}`))
	req.Header.Set("Content-Type", "application/json")
	manageRouter.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("clear_upstream conflict expected 400, got %d body=%s", w.Code, w.Body.String())
	}
}
