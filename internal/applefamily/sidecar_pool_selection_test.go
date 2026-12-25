package applefamily

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

type sidecarAffinityTestRepo struct {
	*finishTestRepo
	affinities map[int64]string
}

func (r *sidecarAffinityTestRepo) GetAccountSidecarNode(_ context.Context, accountID int64) (string, error) {
	node, ok := r.affinities[accountID]
	if !ok {
		return "", store.ErrNotFound
	}
	return node, nil
}

func (r *sidecarAffinityTestRepo) BindAccountSidecarNode(_ context.Context, account domain.Account, node string) (string, error) {
	if existing, ok := r.affinities[account.ID]; ok {
		return existing, nil
	}
	r.affinities[account.ID] = node
	return node, nil
}

func (r *sidecarAffinityTestRepo) CommitAccountSidecarNode(_ context.Context, lease store.AccountRuntimeLease, _ store.DeviceGeneration, node string) error {
	r.affinities[lease.AccountID] = node
	return nil
}

func (r *sidecarAffinityTestRepo) CommitAccountSidecarNodeFrom(_ context.Context, lease store.AccountRuntimeLease, _ store.DeviceGeneration, _, node string) error {
	r.affinities[lease.AccountID] = node
	return nil
}

func saveAndRestoreDefaultEgress(t *testing.T) {
	t.Helper()
	prev := netproxy.DefaultEgressInfo()
	t.Cleanup(func() {
		netproxy.SetEnvDefaultEgress(prev.EnvConfig)
		if prev.Source == netproxy.EgressSourceAdmin {
			netproxy.SetAdminDefaultEgress(prev.Config)
		} else {
			netproxy.SetAdminDefaultEgress(netproxy.Config{})
		}
	})
}

func TestSelectedSidecar_GlobalAndDedicatedProxyFallbackAndMultiNodeFailClosed(t *testing.T) {
	saveAndRestoreDefaultEgress(t)

	_, baseRepo, cipher := newTestDeviceService(t, nil)
	defaultProxy := netproxy.Config{Endpoint: "http://proxy-user:proxy-pass@127.0.0.1:17902"}
	identity, err := accountEgressIdentity(defaultProxy)
	if err != nil {
		t.Fatalf("accountEgressIdentity failed: %v", err)
	}
	fp := identity.Fingerprint()
	if fp == "" || fp == "direct" {
		t.Fatalf("expected non-direct fingerprint, got %q", fp)
	}

	t.Run("single_default_node_with_global_default_proxy_routes_to_default_and_propagates_proxy", func(t *testing.T) {
		netproxy.SetEnvDefaultEgress(netproxy.Config{})
		netproxy.SetAdminDefaultEgress(defaultProxy)

		var gotBody struct {
			ProxyURL     string `json:"proxy_url"`
			RequireProxy bool   `json:"require_proxy"`
		}
		var gotToken string
		rawID := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
		wantPath := "/v1/profiles/" + applenative.DeriveDeviceProfileKey(rawID) + "/headers"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != wantPath {
				http.NotFound(w, r)
				return
			}
			gotToken = r.Header.Get("X-Sidecar-Token")
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"headers":{"X-Apple-I-MD":"otp","X-Apple-I-MD-M":"mid"}}`))
		}))
		defer srv.Close()

		repo := &sidecarAffinityTestRepo{
			finishTestRepo: &finishTestRepo{fakeDeviceRepo: baseRepo, sessions: map[int64]domain.NativeSession{}},
			affinities:     map[int64]string{},
		}
		svc := New(repo, cipher, config.Config{
			DeviceSidecarURL:   srv.URL,
			DeviceSidecarToken: "test-token-1234567890",
			NativeTimeout:      5 * time.Second,
		}, nil)

		acc := domain.Account{ID: 101, Email: "new-acct@example.com", AppleLoginID: "new-acct@example.com"}
		deviceIdentity := domain.NativeDeviceSecrets{
			IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
			SerialNumber:  "C02NEWACCT01",
		}
		client, err := svc.accountSidecar(context.Background(), acc, deviceIdentity)
		if err != nil {
			t.Fatalf("accountSidecar failed with global default proxy: %v", err)
		}
		if repo.affinities[acc.ID] != "default" {
			t.Fatalf("bound sidecar node=%q want=%q", repo.affinities[acc.ID], "default")
		}
		pushToken := make([]byte, 32)
		if _, err := client.GetHeaders(context.Background(), rawID, deviceIdentity.SerialNumber, pushToken, applenative.ResolveDeviceHardwareProfile(deviceIdentity)); err != nil {
			t.Fatalf("GetHeaders through default sidecar failed: %v", err)
		}
		if gotToken != "test-token-1234567890" {
			t.Fatalf("sidecar token=%q want=%q", gotToken, "test-token-1234567890")
		}
		if gotBody.ProxyURL != defaultProxy.Endpoint || !gotBody.RequireProxy {
			t.Fatalf("sidecar did not receive global default proxy: proxy_url=%q require_proxy=%v", gotBody.ProxyURL, gotBody.RequireProxy)
		}
	})

	t.Run("single_default_node_with_dedicated_account_proxy_routes_to_default_and_propagates_chain", func(t *testing.T) {
		netproxy.SetEnvDefaultEgress(netproxy.Config{})
		netproxy.SetAdminDefaultEgress(netproxy.Config{})

		var gotBody struct {
			ProxyURL         string `json:"proxy_url"`
			UpstreamProxyURL string `json:"upstream_proxy_url"`
			RequireProxy     bool   `json:"require_proxy"`
		}
		rawID := []byte{2, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
		wantPath := "/v1/profiles/" + applenative.DeriveDeviceProfileKey(rawID) + "/headers"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != wantPath {
				http.NotFound(w, r)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"headers":{"X-Apple-I-MD":"otp","X-Apple-I-MD-M":"mid"}}`))
		}))
		defer srv.Close()

		epCipher, err := cipher.EncryptAccountProxyValue(102, "endpoint", "http://127.0.0.1:18888")
		if err != nil {
			t.Fatalf("encrypt proxy: %v", err)
		}
		upCipher, err := cipher.EncryptAccountProxyValue(102, "upstream", "http://127.0.0.1:18889")
		if err != nil {
			t.Fatalf("encrypt upstream proxy: %v", err)
		}
		repo := &sidecarAffinityTestRepo{
			finishTestRepo: &finishTestRepo{fakeDeviceRepo: baseRepo, sessions: map[int64]domain.NativeSession{}},
			affinities:     map[int64]string{},
		}
		svc := New(repo, cipher, config.Config{
			DeviceSidecarURL:   srv.URL,
			DeviceSidecarToken: "test-token-1234567890",
			NativeTimeout:      5 * time.Second,
		}, nil)
		acc := domain.Account{
			ID:           102,
			Email:        "ded@example.com",
			AppleLoginID: "ded@example.com",
			Proxy: &domain.AccountProxyConfig{
				AccountID:          102,
				Enabled:            true,
				EndpointCiphertext: epCipher,
				UpstreamCiphertext: upCipher,
			},
		}
		deviceIdentity := domain.NativeDeviceSecrets{
			IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
			SerialNumber:  "C02DEDACCT02",
		}
		client, err := svc.accountSidecar(context.Background(), acc, deviceIdentity)
		if err != nil {
			t.Fatalf("accountSidecar failed with dedicated proxy: %v", err)
		}
		if repo.affinities[acc.ID] != "default" {
			t.Fatalf("bound sidecar node=%q want=%q", repo.affinities[acc.ID], "default")
		}
		pushToken := make([]byte, 32)
		if _, err := client.GetHeaders(context.Background(), rawID, deviceIdentity.SerialNumber, pushToken, applenative.ResolveDeviceHardwareProfile(deviceIdentity)); err != nil {
			t.Fatalf("GetHeaders through default sidecar failed: %v", err)
		}
		if gotBody.ProxyURL != "http://127.0.0.1:18888" || gotBody.UpstreamProxyURL != "http://127.0.0.1:18889" || !gotBody.RequireProxy {
			t.Fatalf("sidecar did not receive dedicated proxy chain: proxy_url=%q upstream=%q require_proxy=%v", gotBody.ProxyURL, gotBody.UpstreamProxyURL, gotBody.RequireProxy)
		}
	})

	t.Run("direct_account_without_proxy_routes_to_default_without_require_proxy", func(t *testing.T) {
		netproxy.SetEnvDefaultEgress(netproxy.Config{})
		netproxy.SetAdminDefaultEgress(netproxy.Config{})

		var gotBody struct {
			ProxyURL     string `json:"proxy_url"`
			RequireProxy bool   `json:"require_proxy"`
		}
		rawID := []byte{3, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
		wantPath := "/v1/profiles/" + applenative.DeriveDeviceProfileKey(rawID) + "/headers"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != wantPath {
				http.NotFound(w, r)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"headers":{"X-Apple-I-MD":"otp","X-Apple-I-MD-M":"mid"}}`))
		}))
		defer srv.Close()

		repo := &sidecarAffinityTestRepo{
			finishTestRepo: &finishTestRepo{fakeDeviceRepo: baseRepo, sessions: map[int64]domain.NativeSession{}},
			affinities:     map[int64]string{},
		}
		svc := New(repo, cipher, config.Config{
			DeviceSidecarURL:   srv.URL,
			DeviceSidecarToken: "test-token-1234567890",
			NativeTimeout:      5 * time.Second,
		}, nil)
		acc := domain.Account{ID: 109, Email: "direct@example.com", AppleLoginID: "direct@example.com"}
		deviceIdentity := domain.NativeDeviceSecrets{
			IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
			SerialNumber:  "C02DIRECT09",
		}
		client, err := svc.accountSidecar(context.Background(), acc, deviceIdentity)
		if err != nil {
			t.Fatalf("accountSidecar failed for direct account: %v", err)
		}
		if repo.affinities[acc.ID] != "default" {
			t.Fatalf("bound sidecar node=%q want=%q", repo.affinities[acc.ID], "default")
		}
		pushToken := make([]byte, 32)
		if _, err := client.GetHeaders(context.Background(), rawID, deviceIdentity.SerialNumber, pushToken, applenative.ResolveDeviceHardwareProfile(deviceIdentity)); err != nil {
			t.Fatalf("GetHeaders for direct account failed: %v", err)
		}
		if gotBody.ProxyURL != "" || gotBody.RequireProxy {
			t.Fatalf("direct account should not force proxy: proxy_url=%q require_proxy=%v", gotBody.ProxyURL, gotBody.RequireProxy)
		}
	})

	t.Run("multinode_pool_with_default_fails_closed_for_unmapped_proxy", func(t *testing.T) {
		netproxy.SetEnvDefaultEgress(defaultProxy)
		netproxy.SetAdminDefaultEgress(netproxy.Config{})

		repo := &sidecarAffinityTestRepo{
			finishTestRepo: &finishTestRepo{fakeDeviceRepo: baseRepo, sessions: map[int64]domain.NativeSession{}},
			affinities:     map[int64]string{},
		}
		svc := New(repo, cipher, config.Config{
			DeviceSidecarURL: "http://127.0.0.1:17979",
			DeviceSidecarNodes: map[string]string{
				"us": "http://127.0.0.1:17980",
			},
			DeviceSidecarToken: "test-token-1234567890",
			NativeTimeout:      5 * time.Second,
		}, nil)
		acc := domain.Account{ID: 107, Email: "mixed@example.com", AppleLoginID: "mixed@example.com"}
		_, err := svc.selectedSidecar(context.Background(), acc)
		if !errors.Is(err, applenative.ErrSidecarNodeUnknown) {
			t.Fatalf("expected ErrSidecarNodeUnknown for unmapped proxy in mixed multi-node pool, got %v", err)
		}
		if _, bound := repo.affinities[acc.ID]; bound {
			t.Fatalf("unmapped proxy must not persist affinity, got %q", repo.affinities[acc.ID])
		}
	})

	t.Run("single_default_node_with_explicit_egress_group_table_fails_closed_for_unmapped_proxy", func(t *testing.T) {
		netproxy.SetEnvDefaultEgress(defaultProxy)
		netproxy.SetAdminDefaultEgress(netproxy.Config{})

		repo := &sidecarAffinityTestRepo{
			finishTestRepo: &finishTestRepo{fakeDeviceRepo: baseRepo, sessions: map[int64]domain.NativeSession{}},
			affinities:     map[int64]string{},
		}
		svc := New(repo, cipher, config.Config{
			DeviceSidecarURL: "http://127.0.0.1:17979",
			DeviceSidecarEgressGroups: map[string]string{
				"direct": "default",
			},
			DeviceSidecarToken: "test-token-1234567890",
			NativeTimeout:      5 * time.Second,
		}, nil)
		acc := domain.Account{ID: 108, Email: "allowlist@example.com", AppleLoginID: "allowlist@example.com"}
		_, err := svc.selectedSidecar(context.Background(), acc)
		if !errors.Is(err, applenative.ErrSidecarNodeUnknown) {
			t.Fatalf("expected ErrSidecarNodeUnknown when explicit route table does not match proxy, got %v", err)
		}
		if _, bound := repo.affinities[acc.ID]; bound {
			t.Fatalf("unmapped proxy must not persist affinity, got %q", repo.affinities[acc.ID])
		}
	})

	t.Run("explicit_egress_group_mapping_wins_over_default", func(t *testing.T) {
		netproxy.SetEnvDefaultEgress(defaultProxy)
		netproxy.SetAdminDefaultEgress(netproxy.Config{})

		repo := &sidecarAffinityTestRepo{
			finishTestRepo: &finishTestRepo{fakeDeviceRepo: baseRepo, sessions: map[int64]domain.NativeSession{}},
			affinities:     map[int64]string{},
		}
		svc := New(repo, cipher, config.Config{
			DeviceSidecarURL: "http://127.0.0.1:17979",
			DeviceSidecarNodes: map[string]string{
				"us": "http://127.0.0.1:17980",
			},
			DeviceSidecarEgressGroups: map[string]string{
				fp: "us",
			},
			DeviceSidecarToken: "test-token-1234567890",
			NativeTimeout:      5 * time.Second,
		}, nil)
		acc := domain.Account{ID: 103, Email: "us@example.com", AppleLoginID: "us@example.com"}
		if _, err := svc.selectedSidecar(context.Background(), acc); err != nil {
			t.Fatalf("selectedSidecar failed with explicit mapping: %v", err)
		}
		if repo.affinities[acc.ID] != "us" {
			t.Fatalf("bound sidecar node=%q want=%q", repo.affinities[acc.ID], "us")
		}
	})

	t.Run("explicit_egress_group_mapping_to_missing_node_fails_closed_even_when_default_exists", func(t *testing.T) {
		netproxy.SetEnvDefaultEgress(defaultProxy)
		netproxy.SetAdminDefaultEgress(netproxy.Config{})

		repo := &sidecarAffinityTestRepo{
			finishTestRepo: &finishTestRepo{fakeDeviceRepo: baseRepo, sessions: map[int64]domain.NativeSession{}},
			affinities:     map[int64]string{},
		}
		svc := New(repo, cipher, config.Config{
			DeviceSidecarURL: "http://127.0.0.1:17979",
			DeviceSidecarEgressGroups: map[string]string{
				fp: "missing-node",
			},
			DeviceSidecarToken: "test-token-1234567890",
			NativeTimeout:      5 * time.Second,
		}, nil)
		acc := domain.Account{ID: 104, Email: "badmap@example.com", AppleLoginID: "badmap@example.com"}
		_, err := svc.selectedSidecar(context.Background(), acc)
		if !errors.Is(err, applenative.ErrSidecarNodeUnknown) {
			t.Fatalf("expected ErrSidecarNodeUnknown for invalid explicit mapping, got %v", err)
		}
	})

	t.Run("strict_multinode_pool_without_default_fails_closed_for_unmapped_proxy", func(t *testing.T) {
		netproxy.SetEnvDefaultEgress(defaultProxy)
		netproxy.SetAdminDefaultEgress(netproxy.Config{})

		repo := &sidecarAffinityTestRepo{
			finishTestRepo: &finishTestRepo{fakeDeviceRepo: baseRepo, sessions: map[int64]domain.NativeSession{}},
			affinities:     map[int64]string{},
		}
		svc := New(repo, cipher, config.Config{
			DeviceSidecarNodes: map[string]string{
				"us": "http://127.0.0.1:17980",
				"jp": "http://127.0.0.1:17981",
			},
			DeviceSidecarToken: "test-token-1234567890",
			NativeTimeout:      5 * time.Second,
		}, nil)
		acc := domain.Account{ID: 105, Email: "strict@example.com", AppleLoginID: "strict@example.com"}
		_, err := svc.selectedSidecar(context.Background(), acc)
		if !errors.Is(err, applenative.ErrSidecarNodeUnknown) {
			t.Fatalf("expected ErrSidecarNodeUnknown when no default node exists, got %v", err)
		}
	})

	t.Run("existing_affinity_is_preserved", func(t *testing.T) {
		netproxy.SetEnvDefaultEgress(defaultProxy)
		netproxy.SetAdminDefaultEgress(netproxy.Config{})

		repo := &sidecarAffinityTestRepo{
			finishTestRepo: &finishTestRepo{fakeDeviceRepo: baseRepo, sessions: map[int64]domain.NativeSession{}},
			affinities:     map[int64]string{106: "jp"},
		}
		svc := New(repo, cipher, config.Config{
			DeviceSidecarURL: "http://127.0.0.1:17979",
			DeviceSidecarNodes: map[string]string{
				"jp": "http://127.0.0.1:17981",
			},
			DeviceSidecarToken: "test-token-1234567890",
			NativeTimeout:      5 * time.Second,
		}, nil)
		acc := domain.Account{ID: 106, Email: "pinned@example.com", AppleLoginID: "pinned@example.com"}
		if _, err := svc.selectedSidecar(context.Background(), acc); err != nil {
			t.Fatalf("selectedSidecar failed for existing affinity: %v", err)
		}
		if repo.affinities[acc.ID] != "jp" {
			t.Fatalf("existing affinity mutated to %q, want %q", repo.affinities[acc.ID], "jp")
		}
	})
}
