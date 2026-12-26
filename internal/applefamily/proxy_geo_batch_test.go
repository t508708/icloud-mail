package applefamily

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

type cleanupTestRepo struct {
	*refinementAntiBanRepo
	nativeDevices map[int64]domain.NativeDevice
}

func (r *cleanupTestRepo) GetNativeDevice(_ context.Context, accountID int64) (domain.NativeDevice, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if dev, ok := r.nativeDevices[accountID]; ok {
		return dev, nil
	}
	return domain.NativeDevice{}, store.ErrNotFound
}

func TestScheduleProxyEgressProbesGroupsSharedProxyAndFansOut(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	repo := newRefinementAntiBanRepo()
	cipher := newRefinementCipher(t)
	svc := New(repo, cipher, config.Config{NativeTimeout: 5 * time.Second}, nil)
	svc.now = func() time.Time { return now }
	defer func() {
		svc.stopProxyGeoBatch()
		svc.Close()
	}()

	sharedEndpoint := "http://shared-user:pass@127.0.0.1:18081"
	otherEndpoint := "http://other-user:pass@127.0.0.1:18082"

	addAccount := func(id int64, email, endpoint string) {
		ct, err := cipher.EncryptAccountProxyValue(id, "endpoint", endpoint)
		if err != nil {
			t.Fatalf("encrypt proxy %d: %v", id, err)
		}
		repo.accounts[id] = domain.Account{
			ID:      id,
			Email:   email,
			Enabled: true,
			Proxy: &domain.AccountProxyConfig{
				AccountID:          id,
				Enabled:            true,
				EndpointCiphertext: ct,
				Revision:           1,
			},
		}
	}
	addAccount(101, "a101@icloud.com", sharedEndpoint)
	addAccount(102, "a102@icloud.com", sharedEndpoint)
	addAccount(103, "a103@icloud.com", otherEndpoint)

	var geoCalls atomic.Int32
	svc.SetProxyGeoProbeHooks([]string{"https://geo.test/"}, func(_ context.Context, proxy netproxy.Config, _ string) (int, []byte, error) {
		geoCalls.Add(1)
		ip := "203.0.113.10"
		if proxy.Endpoint == otherEndpoint {
			ip = "198.51.100.20"
		}
		return 200, []byte(`{"success":true,"ip":"` + ip + `","country_code":"US","timezone":{"id":"America/New_York"},"connection":{"asn":7922,"org":"Comcast","isp":"Comcast"}}`), nil
	})
	svc.SetProxyDNSProbeHook(func(_ context.Context, _ netproxy.Config, _ string) (int, []byte, error) {
		return 200, []byte(`{"dns":{"ip":"1.1.1.1"}}`), nil
	})

	svc.ScheduleProxyEgressProbes([]int64{101, 102, 103, 101, -1})

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		repo.mu.Lock()
		n := len(repo.profiles)
		repo.mu.Unlock()
		if n == 3 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	repo.mu.Lock()
	p101, ok101 := repo.profiles[101]
	p102, ok102 := repo.profiles[102]
	p103, ok103 := repo.profiles[103]
	repo.mu.Unlock()

	if !ok101 || !ok102 || !ok103 {
		t.Fatalf("expected all 3 accounts persisted, got ok=(%v,%v,%v)", ok101, ok102, ok103)
	}
	if p101.ExitIP != "203.0.113.10" || p102.ExitIP != "203.0.113.10" {
		t.Fatalf("shared proxy accounts should receive fanned-out exit IP, got %q and %q", p101.ExitIP, p102.ExitIP)
	}
	if p103.ExitIP != "198.51.100.20" {
		t.Fatalf("distinct proxy account got wrong exit IP: %q", p103.ExitIP)
	}
	if got := geoCalls.Load(); got != 2 {
		t.Fatalf("expected exactly 2 upstream GeoIP calls (1 per proxy group), got %d", got)
	}
}

func TestCaptureAndCleanupDeletedAccountDeletesSidecarProfileAndClearsRawID(t *testing.T) {
	repo := &cleanupTestRepo{
		refinementAntiBanRepo: newRefinementAntiBanRepo(),
		nativeDevices:         make(map[int64]domain.NativeDevice),
	}
	cipher := newRefinementCipher(t)

	var deleteCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/profiles/") {
			deleteCalls.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	sidecar := applenative.NewDeviceSidecarClient(srv.URL, "test-token", nil, 2*time.Second)
	svc := New(repo, cipher, config.Config{NativeTimeout: 2 * time.Second}, nil)
	svc.sidecar = sidecar
	defer svc.Close()

	rawID := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	account := domain.Account{ID: 205, Email: "del205@icloud.com", Enabled: true}
	ct, err := cipher.EncryptNativeDevice(account.ID, domain.NativeDeviceSecrets{
		SerialNumber:  "C02TEST20500",
		IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
	}, accountAppleLoginID(account))
	if err != nil {
		t.Fatalf("EncryptNativeDevice: %v", err)
	}
	repo.accounts[account.ID] = account
	repo.nativeDevices[account.ID] = domain.NativeDevice{
		AccountID:        account.ID,
		DeviceCiphertext: ct,
	}
	repo.profiles[account.ID] = domain.ProxyEgressProfile{AccountID: account.ID, ExitIP: "203.0.113.205"}

	snap := svc.CaptureDeletedAccountCleanup(context.Background(), account)
	if !snap.HasAccount || snap.AccountID != account.ID || !bytes.Equal(snap.RawDeviceID, rawID) {
		t.Fatalf("unexpected captured snapshot: has=%v id=%d rawLen=%d", snap.HasAccount, snap.AccountID, len(snap.RawDeviceID))
	}
	cleanupFn := svc.PrepareDeletedAccountCleanup(context.Background(), account)

	// Simulate DB delete before calling CleanupDeletedAccount
	delete(repo.accounts, account.ID)
	delete(repo.nativeDevices, account.ID)

	svc.CleanupDeletedAccount(context.Background(), snap)

	if deleteCalls.Load() != 1 {
		t.Fatalf("expected 1 sidecar DeleteProfile call, got %d", deleteCalls.Load())
	}
	for i, b := range snap.RawDeviceID {
		if b != 0 {
			t.Fatalf("expected RawDeviceID zeroed after cleanup, non-zero byte at %d: %d", i, b)
		}
	}
	repo.mu.Lock()
	_, profileStillExists := repo.profiles[account.ID]
	repo.mu.Unlock()
	if profileStillExists {
		t.Fatalf("expected proxy egress profile deleted")
	}

	cleanupFn(context.Background())
	if deleteCalls.Load() != 2 {
		t.Fatalf("expected PrepareDeletedAccountCleanup callback to trigger DeleteProfile, got %d", deleteCalls.Load())
	}
}
