package applefamily

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type onboardFailFastRepo struct {
	*finishTestRepo
	createCalls int
	deleteCalls int
}

func (r *onboardFailFastRepo) CreateAccount(_ context.Context, acc domain.Account) (domain.Account, error) {
	r.createCalls++
	return acc, nil
}

func (r *onboardFailFastRepo) DeleteAccount(_ context.Context, _ int64) error {
	r.deleteCalls++
	return nil
}

func (r *onboardFailFastRepo) GetAccountByEmail(_ context.Context, _ string) (domain.Account, error) {
	return domain.Account{}, store.ErrNotFound
}

func (r *onboardFailFastRepo) GetAccountAutoLoginConfig(_ context.Context, _ int64) (domain.AccountAutoLoginConfig, error) {
	return domain.AccountAutoLoginConfig{}, store.ErrNotFound
}

func (r *onboardFailFastRepo) UpdateAccountAutoLoginConfig(_ context.Context, _ domain.AccountAutoLoginConfig) error {
	return nil
}

func (r *onboardFailFastRepo) CreateDeviceGeneration(_ context.Context, gen store.DeviceGeneration) (store.DeviceGeneration, error) {
	return gen, nil
}

func (r *onboardFailFastRepo) GetLatestDeviceGeneration(_ context.Context, _ int64) (store.DeviceGeneration, error) {
	return store.DeviceGeneration{}, store.ErrNotFound
}

func (r *onboardFailFastRepo) GetActiveDeviceGeneration(_ context.Context, _ int64) (store.DeviceGeneration, error) {
	return store.DeviceGeneration{}, store.ErrNotFound
}

func (r *onboardFailFastRepo) ActivateDeviceGeneration(_ context.Context, _ store.DeviceGeneration) error {
	return nil
}

func (r *onboardFailFastRepo) ListCapabilitySessions(_ context.Context, _ int64) ([]store.CapabilitySession, error) {
	return nil, nil
}

func (r *onboardFailFastRepo) SaveCapabilitySession(_ context.Context, _ store.CapabilitySession) error {
	return nil
}

type stubHeadersProvider struct{}

func (stubHeadersProvider) Headers(context.Context, int64, domain.NativeDeviceSecrets, http.RoundTripper) (map[string]string, error) {
	return map[string]string{"X-Apple-I-MD": "otp"}, nil
}

type migrationTestRepo struct {
	*finishTestRepo
}

func (r *migrationTestRepo) CompareAndSwapNativeDeviceAndAPSForAccount(context.Context, string, string, domain.NativeDevice, store.AppleAPSDevice, string, int64) error {
	return nil
}

func TestStartDeviceOnboard_FailsFastWhenNativeProviderUnconfigured(t *testing.T) {
	baseSvc, baseRepo, cipher := newTestDeviceService(t, nil)
	_ = baseSvc
	repo := &onboardFailFastRepo{
		finishTestRepo: &finishTestRepo{
			fakeDeviceRepo: baseRepo,
			sessions:       map[int64]domain.NativeSession{},
		},
	}
	svc := New(repo, cipher, config.Config{NativeTimeout: time.Second}, nil)
	_, err := svc.StartDeviceOnboard(context.Background(), 1, DeviceOnboardInput{
		AccountRole:  domain.AccountRolePrimary,
		AppleLoginID: "new-user@example.com",
		Password:     []byte("secret-pass"),
		Region:       "global",
	})
	if !errors.Is(err, ErrAnisetteNotConfigured) {
		t.Fatalf("expected ErrAnisetteNotConfigured, got %v", err)
	}
	if repo.createCalls != 0 || repo.deleteCalls != 0 {
		t.Fatalf("StartDeviceOnboard must fail before creating/deleting account: create=%d delete=%d", repo.createCalls, repo.deleteCalls)
	}
}

func TestInspectSidecarDeviceBootstrap_RemoteV3MigrationWhenOldAnisetteGone(t *testing.T) {
	sidecar := applenative.NewDeviceSidecarClient("http://device-sidecar.test:7979", "tok", nil, time.Second)
	acc := domain.Account{ID: 41, Email: "legacy@example.com", AppleLoginID: "legacy@example.com"}

	makeIdentity := func(withToken bool) domain.NativeDeviceSecrets {
		sec := domain.NativeDeviceSecrets{
			IdentifierB64:  base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}),
			SerialNumber:   "C02LEGACY001",
			AnisetteServer: "https://old-public-anisette.example",
		}
		if withToken {
			sec.APSTokenB64 = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x22}, 32))
		}
		return sec
	}

	t.Run("old_remote_v3_offline_without_token_provisions_sidecar_aps", func(t *testing.T) {
		_, baseRepo, cipher := newTestDeviceService(t, sidecar)
		repo := &migrationTestRepo{finishTestRepo: &finishTestRepo{fakeDeviceRepo: baseRepo, sessions: map[int64]domain.NativeSession{}}}
		repo.accounts[acc.ID] = acc
		ct, err := cipher.EncryptNativeDevice(acc.ID, makeIdentity(false), acc.AppleLoginID)
		if err != nil {
			t.Fatal(err)
		}
		repo.devices[acc.ID] = domain.NativeDevice{
			AccountID: acc.ID, Provider: "remote_v3", Provisioned: true, DeviceCiphertext: ct,
		}
		svc := New(repo, cipher, config.Config{NativeTimeout: time.Second, DeviceSidecarURL: "http://device-sidecar.test:7979", DeviceSidecarToken: "tok"}, nil)
		action, _, _, _, err := svc.inspectSidecarDeviceBootstrap(context.Background(), acc)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if action != sidecarBootstrapProvisionAPS {
			t.Fatalf("expected sidecarBootstrapProvisionAPS when old remote_v3 unavailable, got %v", action)
		}
		// ensureDevice also routes to sidecar_adi (not ErrAnisetteNotConfigured) once old remote_v3 is unavailable.
		if _, _, devErr := svc.ensureDevice(context.Background(), acc, nil); !errors.Is(devErr, applenative.ErrAPSCredential) {
			t.Fatalf("expected ensureDevice to route to sidecar_adi and request APS credential, got %v", devErr)
		}
	})

	t.Run("old_remote_v3_offline_with_token_syncs_sidecar_identity", func(t *testing.T) {
		_, baseRepo, cipher := newTestDeviceService(t, sidecar)
		repo := &migrationTestRepo{finishTestRepo: &finishTestRepo{fakeDeviceRepo: baseRepo, sessions: map[int64]domain.NativeSession{}}}
		repo.accounts[acc.ID] = acc
		ct, err := cipher.EncryptNativeDevice(acc.ID, makeIdentity(true), acc.AppleLoginID)
		if err != nil {
			t.Fatal(err)
		}
		repo.devices[acc.ID] = domain.NativeDevice{
			AccountID: acc.ID, Provider: "remote_v3", Provisioned: true, DeviceCiphertext: ct,
		}
		svc := New(repo, cipher, config.Config{
			NativeTimeout:      time.Second,
			DeviceSidecarURL:   "http://device-sidecar.test:7979",
			DeviceSidecarToken: "tok",
			AnisetteServers:    []string{"http://anisette:6969"},
		}, stubHeadersProvider{})
		action, _, _, tokenB64, err := svc.inspectSidecarDeviceBootstrap(context.Background(), acc)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if action != sidecarBootstrapSyncIdentity || tokenB64 == "" {
			t.Fatalf("expected sidecarBootstrapSyncIdentity with preserved token, got action=%v tokenLen=%d", action, len(tokenB64))
		}
	})

	t.Run("active_remote_v3_server_still_configured_stays_untouched", func(t *testing.T) {
		_, baseRepo, cipher := newTestDeviceService(t, sidecar)
		repo := &migrationTestRepo{finishTestRepo: &finishTestRepo{fakeDeviceRepo: baseRepo, sessions: map[int64]domain.NativeSession{}}}
		repo.accounts[acc.ID] = acc
		ct, err := cipher.EncryptNativeDevice(acc.ID, makeIdentity(false), acc.AppleLoginID)
		if err != nil {
			t.Fatal(err)
		}
		repo.devices[acc.ID] = domain.NativeDevice{
			AccountID: acc.ID, Provider: "remote_v3", Provisioned: true, DeviceCiphertext: ct,
		}
		svc := New(repo, cipher, config.Config{
			NativeTimeout:      time.Second,
			DeviceSidecarURL:   "http://device-sidecar.test:7979",
			DeviceSidecarToken: "tok",
			AnisetteServers:    []string{"https://old-public-anisette.example"},
		}, stubHeadersProvider{})
		action, _, _, _, err := svc.inspectSidecarDeviceBootstrap(context.Background(), acc)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if action != sidecarBootstrapNone {
			t.Fatalf("expected sidecarBootstrapNone when remote_v3 server still active, got %v", action)
		}
	})
}

func TestRemoteV3AnisetteAvailableTrailingSlash(t *testing.T) {
	const base = "https://anisette.example/v3"
	for _, tc := range []struct {
		saved, configured string
		want              bool
	}{
		{" " + base + "/ ", base, true},
		{base, " " + base + "/// ", true},
		{base + "/", base + "/other/", false},
		{"", base, true},
	} {
		svc := &Service{headers: stubHeadersProvider{}, cfg: config.Config{AnisetteServers: []string{"https://other.example", tc.configured}}}
		if got := svc.remoteV3AnisetteAvailable(domain.NativeDeviceSecrets{AnisetteServer: tc.saved}); got != tc.want {
			t.Errorf("saved=%q configured=%q got %v want %v", tc.saved, tc.configured, got, tc.want)
		}
	}
}

func TestNativeProviderConfigured(t *testing.T) {
	if (*Service)(nil).NativeProviderConfigured() {
		t.Fatal("nil Service must report false")
	}
	if (&Service{}).NativeProviderConfigured() {
		t.Fatal("empty Service must report false")
	}
	if (&Service{cfg: config.Config{AnisetteServers: []string{"http://anisette:6969"}}}).NativeProviderConfigured() {
		t.Fatal("AnisetteServers without headers or sidecar must report false")
	}
	if !(&Service{headers: stubHeadersProvider{}, cfg: config.Config{AnisetteServers: []string{"http://anisette:6969"}}}).NativeProviderConfigured() {
		t.Fatal("AnisetteServers with headers must report true")
	}
	if !(&Service{sidecar: applenative.NewDeviceSidecarClient("http://device-sidecar:7979", "tok", nil, time.Second)}).NativeProviderConfigured() {
		t.Fatal("sidecar must report true")
	}
}
