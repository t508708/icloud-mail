package applenative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIntelPresetsAndSerialMLBValidity(t *testing.T) {
	expectedNew := []string{
		"mbp_13_intel_2019",
		"mbp_13_2tb3_intel_2019",
		"mbp_13_4tb3_intel_2020",
		"mbp_13_2tb3_intel_2020",
		"mba_13_intel_2019",
		"mba_13_intel_2020",
		"imac_27_intel_2019",
		"imac_27_intel_2020",
	}
	seenModels := make(map[string]bool)
	for _, id := range expectedNew {
		preset, ok := GetDevicePreset(id)
		if !ok {
			t.Fatalf("missing preset %s", id)
		}
		if !preset.APSVerified || !preset.GSAInitVerified {
			t.Fatalf("preset %s must be APS and GSA verified", id)
		}
		model := preset.HardwareProfile.ModelIdentifier
		if !IsIntelMacModel(model) {
			t.Fatalf("preset %s model %s not recognized as Intel Mac", id, model)
		}
		seenModels[model] = true
		for i := byte(0); i < 8; i++ {
			seed := sha256.Sum256([]byte(id + ":" + string(rune('a'+i))))
			serial := DeriveValidIntelMacSerial(model, seed)
			if len(serial) != 12 {
				t.Fatalf("preset %s serial len=%d (%q), want 12", id, len(serial), serial)
			}
			mlb := DeriveOpenCoreMLB(model, serial)
			if len(mlb) != 17 {
				t.Fatalf("preset %s mlb len=%d (%q), want 17", id, len(mlb), mlb)
			}
		}
	}
	if len(seenModels) != 8 {
		t.Fatalf("expected 8 distinct new Intel models, got %d", len(seenModels))
	}
	// Existing presets must remain intact.
	for _, legacyID := range []string{"mbp_15_intel_2019", "mbp_16_intel_2019", "mba_13_intel_2018", "mini_intel_2018"} {
		if _, ok := GetDevicePreset(legacyID); !ok {
			t.Fatalf("legacy preset %s missing", legacyID)
		}
	}
}

func TestDeriveProfileMACZeroDriftAndV3AppleOUI(t *testing.T) {
	rawID, _ := hex.DecodeString("00112233445566778899aabbccddeeff")
	mac1 := DeriveProfileMAC(rawID, 1)
	sum1 := sha256.Sum256(append([]byte("appleservices-mac-network-v1\x00"), rawID...))
	want1 := append([]byte(nil), sum1[:6]...)
	want1[0] = (want1[0] | 2) & 0xfe
	if !bytes.Equal(mac1, want1) {
		t.Fatalf("v1 MAC drifted: got %x want %x", mac1, want1)
	}

	mac2 := DeriveProfileMAC(rawID, 2)
	sum2 := sha256.Sum256(append([]byte("icloud-mail-virtual-mac-v2\x00"), rawID...))
	want2 := append([]byte(nil), sum2[:6]...)
	want2[0] = (want2[0] | 2) & 0xfe
	if !bytes.Equal(mac2, want2) {
		t.Fatalf("v2 MAC drifted: got %x want %x", mac2, want2)
	}

	mac3 := DeriveProfileMAC(rawID, 3)
	if len(mac3) != 6 || mac3[0]&3 != 0 {
		t.Fatalf("v3 MAC must be 6-byte global unicast, got %x", mac3)
	}
	validOUI := false
	for _, oui := range appleMACOUIs {
		if bytes.Equal(mac3[:3], oui[:]) {
			validOUI = true
			break
		}
	}
	if !validOUI {
		t.Fatalf("v3 MAC %x does not use Apple OUI table", mac3)
	}
	if bytes.Equal(mac2, mac3) {
		t.Fatalf("v3 MAC should differ from v2 LAA MAC")
	}

	rom3 := DeriveDeterministicROM("12345678-1234-4321-8888-AABBCCDDEEFF", "C02ZQ123MD6R", mac3)
	if len(rom3) != 6 || bytes.Equal(rom3, mac3) {
		t.Fatalf("v3 ROM must be independent 6 bytes, mac=%x rom=%x", mac3, rom3)
	}
	vecMAC, _ := hex.DecodeString("38f9d3112233")
	romVec := DeriveDeterministicROM("12345678-1234-4321-8888-AABBCCDDEEFF", "C02ZQ123MD6R", vecMAC)
	if hex.EncodeToString(romVec) != "a0873d59ca54" {
		t.Fatalf("deterministic ROM mismatch with Python bridge: got %x want a0873d59ca54", romVec)
	}
	plat2, root2 := DeriveDeviceHardwareUUIDs("12345678-1234-4321-8888-aabbccddeeff", 2)
	plat3, root3 := DeriveDeviceHardwareUUIDs("12345678-1234-4321-8888-aabbccddeeff", 3)
	if plat2 != plat3 || root2 != root3 {
		t.Fatalf("v3 must reuse v2 UUIDv5 derivation")
	}
}

func TestDeterministicUSTimezonePool(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 64; i++ {
		seed := "SEED-" + string(rune('A'+(i%26))) + "-" + hex.EncodeToString([]byte{byte(i)})
		route := ResolveServiceRoute(map[string]string{
			"X-Apple-I-Country": "US",
			"X-Mme-Device-Id":   seed,
		})
		if route.Timezone == "" || route.Timezone == "UTC" {
			t.Fatalf("US route must not collapse to UTC, got %q", route.Timezone)
		}
		again := ResolveServiceRoute(map[string]string{
			"X-Apple-I-Country": "US",
			"X-Mme-Device-Id":   seed,
		})
		if route.Timezone != again.Timezone {
			t.Fatalf("US timezone not deterministic: %q vs %q", route.Timezone, again.Timezone)
		}
		seen[route.Timezone] = true
	}
	if len(seen) < 3 {
		t.Fatalf("expected diverse US timezones, got %v", seen)
	}
	cn := ResolveServiceRoute(map[string]string{"X-Apple-I-Country": "CN"})
	if cn.Timezone != "Asia/Shanghai" {
		t.Fatalf("CN timezone must stay Asia/Shanghai, got %q", cn.Timezone)
	}
}

func TestSidecarRequireProxyEnforcement(t *testing.T) {
	var seenRequire bool
	var seenProxy string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenRequire, _ = body["require_proxy"].(bool)
		seenProxy, _ = body["proxy_url"].(string)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"SIDECAR_PROXY_REQUIRED"}`))
	}))
	defer srv.Close()

	base := NewDeviceSidecarClient(srv.URL, "", nil, 0)
	rawID, _ := hex.DecodeString("00112233445566778899aabbccddeeff")
	token := make([]byte, 32)

	// Missing proxy_url when RequireProxy=true must fail client-side.
	noProxy := base.WithDeviceOptions(SidecarDeviceOptions{RequireProxy: true, IdentityVersion: 3})
	if _, err := noProxy.GetHeaders(context.Background(), rawID, "C02ZQ123MD6R", token); !errors.Is(err, ErrSidecarProxyRequired) {
		t.Fatalf("GetHeaders expected ErrSidecarProxyRequired, got %v", err)
	}
	if _, err := noProxy.GenerateNACAttestation(context.Background(), "acct-1", &SidecarNACHardware{SerialNumber: "C02ZQ123MD6R"}); !errors.Is(err, ErrSidecarProxyRequired) {
		t.Fatalf("GenerateNAC expected ErrSidecarProxyRequired, got %v", err)
	}

	// Present proxy_url sends require_proxy=true and maps server SIDECAR_PROXY_REQUIRED.
	withProxy := base.WithDeviceOptions(SidecarDeviceOptions{
		ProxyURL:        "socks5://127.0.0.1:1080",
		RequireProxy:    true,
		IdentityVersion: 3,
	})
	if _, err := withProxy.GenerateNACAttestation(context.Background(), "acct-1", &SidecarNACHardware{
		SerialNumber:    "C02ZQ123MD6R",
		DeviceID:        "12345678-1234-4321-8888-AABBCCDDEEFF",
		IdentityVersion: 3,
	}); !errors.Is(err, ErrSidecarProxyRequired) {
		t.Fatalf("expected mapped ErrSidecarProxyRequired, got %v", err)
	}
	if !seenRequire || seenProxy != "socks5://127.0.0.1:1080" {
		t.Fatalf("expected require_proxy=true and proxy_url forwarded, got require=%v proxy=%q", seenRequire, seenProxy)
	}
}
