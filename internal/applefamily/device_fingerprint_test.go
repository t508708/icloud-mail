package applefamily

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type fakeDeviceRepo struct {
	Repository
	mu       sync.Mutex
	accounts map[int64]domain.Account
	devices  map[int64]domain.NativeDevice
	aps      map[int64]store.AppleAPSDevice
}

func newFakeDeviceRepo() *fakeDeviceRepo {
	return &fakeDeviceRepo{
		accounts: make(map[int64]domain.Account),
		devices:  make(map[int64]domain.NativeDevice),
		aps:      make(map[int64]store.AppleAPSDevice),
	}
}

func (r *fakeDeviceRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	acc, ok := r.accounts[id]
	if !ok {
		return domain.Account{}, sql.ErrNoRows
	}
	return acc, nil
}

func (r *fakeDeviceRepo) GetNativeDevice(_ context.Context, id int64) (domain.NativeDevice, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	dev, ok := r.devices[id]
	if !ok {
		return domain.NativeDevice{}, sql.ErrNoRows
	}
	return dev, nil
}

func (r *fakeDeviceRepo) SaveNativeDeviceForAccount(_ context.Context, dev domain.NativeDevice, _ string, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.devices[dev.AccountID] = dev
	return nil
}

func (r *fakeDeviceRepo) CompareAndSwapNativeDeviceForAccount(_ context.Context, expected string, dev domain.NativeDevice, _ string, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.devices[dev.AccountID].DeviceCiphertext != expected {
		return store.ErrNativeAccountChanged
	}
	r.devices[dev.AccountID] = dev
	return nil
}

func (r *fakeDeviceRepo) GetAppleAPSDevice(_ context.Context, id int64) (store.AppleAPSDevice, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	aps, ok := r.aps[id]
	if !ok {
		return store.AppleAPSDevice{}, sql.ErrNoRows
	}
	return aps, nil
}

func (r *fakeDeviceRepo) ListNativeIdentityPeers(_ context.Context, except int64) ([]store.NativeIdentityPeer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []store.NativeIdentityPeer
	for id, dev := range r.devices {
		if id == except {
			continue
		}
		acc := r.accounts[id]
		out = append(out, store.NativeIdentityPeer{
			AccountID:    id,
			AppleID:      accountAppleLoginID(acc),
			Ciphertext:   dev.DeviceCiphertext,
			DeviceName:   r.aps[id].DeviceName,
			DeviceIDHash: dev.DeviceIDHash,
		})
	}
	return out, nil
}

func (r *fakeDeviceRepo) PublishUniqueNativeDevice(_ context.Context, expected string, dev domain.NativeDevice, _ string, _ int64, _ bool, _ bool, check func([]store.NativeIdentityPeer) error) error {
	peers, err := r.ListNativeIdentityPeers(context.Background(), dev.AccountID)
	if err != nil {
		return err
	}
	if check != nil {
		if err := check(peers); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.devices[dev.AccountID].DeviceCiphertext != expected {
		return store.ErrNativeAccountChanged
	}
	r.devices[dev.AccountID] = dev
	return nil
}

func newTestDeviceService(t *testing.T, sidecar *applenative.DeviceSidecarClient) (*Service, *fakeDeviceRepo, *secure.Cipher) {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	cipher, err := secure.NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	repo := newFakeDeviceRepo()
	svc := &Service{
		repo:    repo,
		cipher:  cipher,
		cfg:     config.Config{NativeTimeout: 10 * time.Second},
		sidecar: sidecar,
		now:     time.Now,
	}
	return svc, repo, cipher
}

func TestGenerateAndPreviewAutoBalancedUniqueDevices(t *testing.T) {
	svc, repo, cipher := newTestDeviceService(t, nil)
	ctx := context.Background()

	// accountID=0 preview with "auto" works without an existing account.
	preview, err := svc.PreviewDeviceIdentity(ctx, 0, "auto")
	if err != nil {
		t.Fatalf("PreviewDeviceIdentity(0, auto): %v", err)
	}
	if preview.PresetID == "" || preview.SerialNumber == "" || preview.MLB == "" || preview.MACAddressHex == "" {
		t.Fatalf("incomplete preview: %+v", preview)
	}

	seenPresets := make(map[string]int)
	seenSerials := make(map[string]bool)
	seenMACs := make(map[string]bool)
	seenMLBs := make(map[string]bool)
	seenIDs := make(map[string]bool)
	seenNames := make(map[string]bool)

	for i := int64(1); i <= 12; i++ {
		acc := domain.Account{ID: i, Email: "u" + string(rune('a'+i)) + "@example.com", AppleLoginID: "u" + string(rune('a'+i)) + "@example.com"}
		repo.accounts[i] = acc
		presetArg := ""
		if i%2 == 0 {
			presetArg = "auto"
		}
		id, err := svc.generateDeviceIdentity(ctx, i, DeviceIdentityInput{PresetID: presetArg})
		if err != nil {
			t.Fatalf("generateDeviceIdentity %d: %v", i, err)
		}
		if id.IdentityVersion != 3 || id.ProfileVersion != 3 {
			t.Fatalf("new device must be v3/v3, got id=%d profile=%d", id.IdentityVersion, id.ProfileVersion)
		}
		macHex, mlb := identityMACAndMLB(id)
		if len(macHex) != 12 || len(mlb) != 17 {
			t.Fatalf("invalid mac/mlb: %q %q", macHex, mlb)
		}
		if seenSerials[id.SerialNumber] || seenMACs[macHex] || seenMLBs[mlb] || seenIDs[id.IdentifierB64] || seenNames[id.PreferredDeviceName] {
			t.Fatalf("collision detected for account %d", i)
		}
		seenPresets[id.DevicePresetID]++
		seenSerials[id.SerialNumber] = true
		seenMACs[macHex] = true
		seenMLBs[mlb] = true
		seenIDs[id.IdentifierB64] = true
		seenNames[id.PreferredDeviceName] = true

		ct, err := cipher.EncryptNativeDevice(i, id, acc.AppleLoginID)
		if err != nil {
			t.Fatalf("EncryptNativeDevice: %v", err)
		}
		hash, _ := deviceIdentityHash(id.IdentifierB64)
		repo.devices[i] = domain.NativeDevice{
			AccountID:        i,
			Provider:         "sidecar_adi",
			DeviceIDHash:     hash,
			DeviceCiphertext: ct,
		}
	}
	if len(seenPresets) != 10 {
		t.Fatalf("expected least-used balancing across all 10 icon-verified Intel presets, got %d (%v)", len(seenPresets), seenPresets)
	}
	if seenPresets["mbp_13_4tb3_intel_2020"] > 0 || seenPresets["mbp_13_2tb3_intel_2020"] > 0 {
		t.Fatalf("auto preset pool must exclude CDN-404 presets, got %v", seenPresets)
	}
}

func TestDeviceIdentityImmutabilityAndLegacyMACZeroDrift(t *testing.T) {
	svc, repo, cipher := newTestDeviceService(t, nil)
	ctx := context.Background()
	acc := domain.Account{ID: 7, Email: "old@example.com", AppleLoginID: "old@example.com"}
	repo.accounts[7] = acc

	rawID, _ := hex.DecodeString("0102030405060708090a0b0c0d0e0f10")
	oldID := domain.NativeDeviceSecrets{
		IdentifierB64:       base64.StdEncoding.EncodeToString(rawID),
		SerialNumber:        "C02OLD12MD6R",
		PreferredDeviceName: "Legacy Mac",
		IdentityVersion:     2,
		ProfileVersion:      2,
		DevicePresetID:      "mbp_16_intel_2019",
	}
	ct, err := cipher.EncryptNativeDevice(7, oldID, acc.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeDevice: %v", err)
	}
	repo.devices[7] = domain.NativeDevice{
		AccountID:        7,
		Provider:         "sidecar_adi",
		Provisioned:      true,
		HasAPSCredential: true,
		DeviceCiphertext: ct,
	}

	// Legacy v2 MAC must never drift to v3 Apple OUI.
	gotMAC, err := svc.persistentDeviceMAC(ctx, 7, oldID)
	if err != nil {
		t.Fatalf("persistentDeviceMAC: %v", err)
	}
	wantMAC := applenative.DeriveProfileMAC(rawID, 2)
	if !bytes.Equal(gotMAC, wantMAC) {
		t.Fatalf("legacy v2 MAC drifted: got %x want %x", gotMAC, wantMAC)
	}

	// ensureDeviceIdentityOnce must not overwrite existing provider "sidecar_adi" with "remote_v3".
	if _, err := svc.ensureDeviceIdentityOnce(ctx, acc, oldID, "remote_v3", false); err != nil {
		t.Fatalf("ensureDeviceIdentityOnce: %v", err)
	}
	if got := repo.devices[7].Provider; got != "sidecar_adi" {
		t.Fatalf("expected provider sidecar_adi preserved, got %q", got)
	}

	// Changing immutable SerialNumber must fail.
	tampered := oldID
	tampered.SerialNumber = "C02TAMPERED1"
	if _, err := svc.ensureDeviceIdentityOnce(ctx, acc, tampered, "sidecar_adi", false); !errors.Is(err, store.ErrNativeAccountChanged) {
		t.Fatalf("expected ErrNativeAccountChanged on tampered serial, got %v", err)
	}
}

func TestOptionalAccountNACProxyFailClosed(t *testing.T) {
	var hits atomic.Int32
	var seenRequireProxy atomic.Bool
	var seenProxyURL string
	var seenUpstreamProxyURL string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if req, ok := body["require_proxy"].(bool); ok {
			seenRequireProxy.Store(req)
		}
		mu.Lock()
		if p, ok := body["proxy_url"].(string); ok {
			seenProxyURL = p
		} else {
			seenProxyURL = ""
		}
		if up, ok := body["upstream_proxy_url"].(string); ok {
			seenUpstreamProxyURL = up
		} else {
			seenUpstreamProxyURL = ""
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"available":true,"validation_b64":"AQID","product_name":"MacBookPro16,2","os_build":"23G93","serial_number":"C02TEST1JHCC"}`))
	}))
	defer srv.Close()

	sidecar := applenative.NewDeviceSidecarClient(srv.URL, "", nil, 5*time.Second)
	svc, repo, cipher := newTestDeviceService(t, sidecar)
	ctx := context.Background()

	// 1) Proxy enabled with undecryptable endpoint must fail closed (0 sidecar calls).
	repo.accounts[1] = domain.Account{
		ID:           1,
		Email:        "badproxy@example.com",
		AppleLoginID: "badproxy@example.com",
		Proxy: &domain.AccountProxyConfig{
			AccountID:          1,
			Enabled:            true,
			EndpointCiphertext: "corrupted",
		},
	}
	if att := svc.optionalAccountNACAttestation(ctx, 1); att != nil {
		t.Fatalf("expected nil attestation when proxy decrypt fails, got %+v", att)
	}
	if hits.Load() != 0 {
		t.Fatalf("sidecar must not be called when proxy decrypt fails, hits=%d", hits.Load())
	}

	// 2) Chained proxy (Upstream != "") is supported via Sidecar chain proxy and passes both proxy_url and upstream_proxy_url.
	epCT, _ := cipher.EncryptAccountProxyValue(2, "endpoint", "socks5://127.0.0.1:1080")
	upCT, _ := cipher.EncryptAccountProxyValue(2, "upstream", "http://127.0.0.1:8080")
	repo.accounts[2] = domain.Account{
		ID:           2,
		Email:        "chain@example.com",
		AppleLoginID: "chain@example.com",
		Proxy: &domain.AccountProxyConfig{
			AccountID:          2,
			Enabled:            true,
			EndpointCiphertext: epCT,
			UpstreamCiphertext: upCT,
		},
	}
	if att := svc.optionalAccountNACAttestation(ctx, 2); att == nil {
		t.Fatal("expected attestation for chained proxy via sidecar chain support")
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 sidecar call for chained proxy, hits=%d", hits.Load())
	}
	mu.Lock()
	chainProxy := seenProxyURL
	chainUpstream := seenUpstreamProxyURL
	mu.Unlock()
	if !seenRequireProxy.Load() || chainProxy != "socks5://127.0.0.1:1080" || chainUpstream != "http://127.0.0.1:8080" {
		t.Fatalf("expected chained proxy forwarded to sidecar, got require=%v proxy=%q upstream=%q", seenRequireProxy.Load(), chainProxy, chainUpstream)
	}

	// 3) Single-hop enabled proxy passes proxy_url and require_proxy=true.
	epCT3, _ := cipher.EncryptAccountProxyValue(3, "endpoint", "socks5://127.0.0.1:1083")
	repo.accounts[3] = domain.Account{
		ID:           3,
		Email:        "okproxy@example.com",
		AppleLoginID: "okproxy@example.com",
		Proxy: &domain.AccountProxyConfig{
			AccountID:          3,
			Enabled:            true,
			EndpointCiphertext: epCT3,
		},
	}
	if att := svc.optionalAccountNACAttestation(ctx, 3); att == nil {
		t.Fatal("expected attestation for valid single-hop proxy")
	}
	mu.Lock()
	gotProxy := seenProxyURL
	mu.Unlock()
	if !seenRequireProxy.Load() || gotProxy != "socks5://127.0.0.1:1083" {
		t.Fatalf("expected require_proxy=true proxy_url=socks5://127.0.0.1:1083, got %v %q", seenRequireProxy.Load(), gotProxy)
	}
}

func TestAlignHeadersPlatformUUIDRejectsForeignUUID(t *testing.T) {
	headers := map[string]string{"X-Mme-Device-Id": "11111111-1111-1111-1111-111111111111"}
	got, err := alignHeadersPlatformUUID(headers, "99999999-9999-9999-9999-999999999999", "11111111-1111-1111-1111-111111111111", "account_xnu")
	if !errors.Is(err, errNACPlatformUUIDMismatch) || got != "" || headers["X-Mme-Device-Id"] != "11111111-1111-1111-1111-111111111111" {
		t.Fatalf("expected foreign NAC UUID rejected, got %q header=%q", got, headers["X-Mme-Device-Id"])
	}

	// Empty header without expected UUID accepts the supplied UUID.
	emptyHeaders := map[string]string{}
	got, err = alignHeadersPlatformUUID(emptyHeaders, "22222222-2222-2222-2222-222222222222", "", "")
	if err != nil || got != "22222222-2222-2222-2222-222222222222" || emptyHeaders["X-Apple-I-MD-LU"] == "" {
		t.Fatalf("expected empty header aligned, got %q lu=%q", got, emptyHeaders["X-Apple-I-MD-LU"])
	}

	// Non-empty header without expected UUID rejects mismatch.
	got, err = alignHeadersPlatformUUID(emptyHeaders, "33333333-3333-3333-3333-333333333333", "", "")
	if !errors.Is(err, errNACPlatformUUIDMismatch) || got != "" {
		t.Fatalf("expected mismatch rejected, got %q", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDelegate409NeverCallsBaselineNAC(t *testing.T) {
	var nacCalls atomic.Int32
	var baselineKeySeen atomic.Bool
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nacCalls.Add(1)
		if strings.Contains(r.URL.Path, "baseline-") {
			baselineKeySeen.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"available":true,"validation_b64":"AQID","product_name":"MacBookPro16,2","os_build":"23G93","serial_number":"C02TEST1JHCC"}`))
	}))
	defer sidecarSrv.Close()

	sidecar := applenative.NewDeviceSidecarClient(sidecarSrv.URL, "", nil, 5*time.Second)
	svc, repo, _ := newTestDeviceService(t, sidecar)
	repo.accounts[11] = domain.Account{ID: 11, Email: "t@example.com", AppleLoginID: "t@example.com"}

	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/setup/signin/v2/login") || strings.Contains(r.URL.Path, "loginDelegates") {
			body := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>ErrorID</key><string>ICLOUD_UNSUPPORTED_DEVICE</string></dict></plist>`
			return &http.Response{
				StatusCode: http.StatusConflict,
				Header:     http.Header{"Content-Type": []string{"text/plist"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"text/plain"}},
			Body:       io.NopCloser(strings.NewReader("skip terms")),
			Request:    r,
		}, nil
	})

	_, err := svc.acceptNativeTermsAndActivateDelegates(context.Background(), nativeAccountTermsActivationInput{
		AccountID: 11,
		AppleID:   "t@example.com",
		ADSID:     "adsid-1",
		PET:       "pet-1",
		DeviceID:  "11111111-1111-1111-1111-111111111111",
		Transport: rt,
		Headers:   map[string]string{"X-Mme-Device-Id": "11111111-1111-1111-1111-111111111111"},
	})
	if err == nil {
		t.Fatal("expected 409 hardware rejection error")
	}
	if code := applenative.DelegateDiagnosticCode(err); code != "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE" && code != "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE" {
		t.Fatalf("unexpected diagnostic code: %q (err=%v)", code, err)
	}
	if baselineKeySeen.Load() {
		t.Fatal("must never invoke baseline-* NAC fallback after 409")
	}
}

func TestPersistentDeviceMACBackwardCompatibility(t *testing.T) {
	svc, repo, cipher := newTestDeviceService(t, nil)
	ctx := context.Background()

	rawID, _ := hex.DecodeString("00112233445566778899aabbccddeeff")
	idB64 := base64.StdEncoding.EncodeToString(rawID)
	wantV1 := applenative.DeriveProfileMAC(rawID, 1)
	wantV2 := applenative.DeriveProfileMAC(rawID, 2)
	wantV3 := applenative.DeriveProfileMAC(rawID, 3)

	cases := []struct {
		name            string
		accountID       int64
		identityVersion int
		profileVersion  int
		wantMAC         []byte
	}{
		{"v2_profile0_keeps_v1", 101, 2, 0, wantV1},
		{"v2_profile1_keeps_v1", 102, 2, 1, wantV1},
		{"v2_profile2_keeps_v2", 103, 2, 2, wantV2},
		{"v3_profile0_uses_v3", 104, 3, 0, wantV3},
		{"v3_profile1_uses_v3", 105, 3, 1, wantV3},
		{"v3_profile3_uses_v3", 106, 3, 3, wantV3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := svc.persistentDeviceMAC(ctx, tc.accountID, domain.NativeDeviceSecrets{
				IdentifierB64:   idB64,
				IdentityVersion: tc.identityVersion,
				ProfileVersion:  tc.profileVersion,
			})
			if err != nil {
				t.Fatalf("persistentDeviceMAC failed: %v", err)
			}
			if !bytes.Equal(got, tc.wantMAC) {
				t.Fatalf("got MAC %x, want %x", got, tc.wantMAC)
			}
		})
	}

	// Persisted APS MAC must take precedence over derived MAC even for legacy IdentityVersion=2/ProfileVersion=1.
	savedMAC := []byte{0x02, 0xaa, 0xbb, 0xcc, 0xdd, 0xee}
	apsCT, err := cipher.EncryptAppleAPS(107, secure.AppleAPSSecrets{
		CertificatePEM: "-----BEGIN CERTIFICATE-----\ntest\n-----END CERTIFICATE-----",
		PrivateKeyPEM:  "-----BEGIN PRIVATE KEY-----\ntest\n-----END PRIVATE KEY-----",
		MACAddress:     savedMAC,
	})
	if err != nil {
		t.Fatalf("EncryptAppleAPS: %v", err)
	}
	repo.aps[107] = store.AppleAPSDevice{AccountID: 107, Ciphertext: apsCT}
	gotSaved, err := svc.persistentDeviceMAC(ctx, 107, domain.NativeDeviceSecrets{
		IdentifierB64:   idB64,
		IdentityVersion: 2,
		ProfileVersion:  1,
	})
	if err != nil {
		t.Fatalf("persistentDeviceMAC with saved APS failed: %v", err)
	}
	if !bytes.Equal(gotSaved, savedMAC) {
		t.Fatalf("saved APS MAC drifted: got %x want %x", gotSaved, savedMAC)
	}
}
