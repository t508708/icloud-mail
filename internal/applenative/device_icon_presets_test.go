package applenative

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"icloud-api/internal/domain"
)

func TestDeviceIconPresetsPoolAndLegacyFallback(t *testing.T) {
	safeIntelIDs := map[string]bool{
		"mbp_15_intel_2019":      true,
		"mbp_16_intel_2019":      true,
		"mba_13_intel_2018":      true,
		"mini_intel_2018":        true,
		"mbp_13_intel_2019":      true,
		"mbp_13_2tb3_intel_2019": true,
		"mba_13_intel_2019":      true,
		"mba_13_intel_2020":      true,
		"imac_27_intel_2019":     true,
		"imac_27_intel_2020":     true,
	}
	excludedIntelIDs := map[string]string{
		"mbp_13_4tb3_intel_2020": "MacBookPro16,2",
		"mbp_13_2tb3_intel_2020": "MacBookPro16,3",
	}

	autoEligibleCount := 0
	appleSiliconCount := 0
	mobileCount := 0
	for _, p := range ListDevicePresets() {
		switch {
		case safeIntelIDs[p.ID]:
			if !p.APSVerified || !p.GSAInitVerified || !p.IconVerified || !p.AutoSelectEligible {
				t.Fatalf("safe Intel preset %s flags mismatch: aps=%v gsa=%v icon=%v auto=%v",
					p.ID, p.APSVerified, p.GSAInitVerified, p.IconVerified, p.AutoSelectEligible)
			}
			autoEligibleCount++
		case excludedIntelIDs[p.ID] != "":
			if p.HardwareProfile.ModelIdentifier != excludedIntelIDs[p.ID] {
				t.Fatalf("preset %s model=%q want %q", p.ID, p.HardwareProfile.ModelIdentifier, excludedIntelIDs[p.ID])
			}
			if !p.APSVerified || !p.GSAInitVerified {
				t.Fatalf("excluded Intel preset %s must retain APSVerified/GSAInitVerified for legacy compatibility", p.ID)
			}
			if p.IconVerified || p.AutoSelectEligible {
				t.Fatalf("excluded Intel preset %s must have IconVerified=false AutoSelectEligible=false, got icon=%v auto=%v",
					p.ID, p.IconVerified, p.AutoSelectEligible)
			}
			if !strings.Contains(p.VerificationNote, "图标") {
				t.Fatalf("excluded Intel preset %s missing icon VerificationNote: %q", p.ID, p.VerificationNote)
			}
			if _, err := ResolveDevicePresetForCreation(p.ID); err != nil {
				t.Fatalf("ResolveDevicePresetForCreation(%s) must stay compatible, got err=%v", p.ID, err)
			}
		case p.Platform == "macos":
			if IsIntelMacModel(p.HardwareProfile.ModelIdentifier) {
				t.Fatalf("unexpected Intel Mac preset %s (%s)", p.ID, p.HardwareProfile.ModelIdentifier)
			}
			if !p.IconVerified || p.AutoSelectEligible {
				t.Fatalf("Apple Silicon preset %s must have IconVerified=true AutoSelectEligible=false, got icon=%v auto=%v",
					p.ID, p.IconVerified, p.AutoSelectEligible)
			}
			appleSiliconCount++
		default:
			if p.IconVerified || p.AutoSelectEligible {
				t.Fatalf("mobile preset %s must have IconVerified=false AutoSelectEligible=false, got icon=%v auto=%v",
					p.ID, p.IconVerified, p.AutoSelectEligible)
			}
			mobileCount++
		}
	}
	if autoEligibleCount != 10 {
		t.Fatalf("expected 10 auto-select-eligible Intel presets, got %d", autoEligibleCount)
	}
	if appleSiliconCount != 15 {
		t.Fatalf("expected 15 Apple Silicon Mac presets, got %d", appleSiliconCount)
	}
	if mobileCount != 2 {
		t.Fatalf("expected 2 mobile presets, got %d", mobileCount)
	}

	// mba_13_intel_2018 revision 2 uses macOS 14.7.1 / 23H222 / 2000.
	mba, ok := GetDevicePreset("mba_13_intel_2018")
	if !ok {
		t.Fatal("mba_13_intel_2018 preset missing")
	}
	if mba.PresetRevision != 2 || mba.HardwareProfile.PresetRevision != 2 {
		t.Fatalf("mba_13_intel_2018 revision=%d hwRev=%d want 2/2", mba.PresetRevision, mba.HardwareProfile.PresetRevision)
	}
	if mba.HardwareProfile.OSVersion != "14.7.1" || mba.HardwareProfile.OSBuild != "23H222" || mba.HardwareProfile.OSBuildNum != 2000 {
		t.Fatalf("mba_13_intel_2018 profile=%+v want 14.7.1/23H222/2000", mba.HardwareProfile)
	}
	if !strings.Contains(mba.HardwareProfile.AKDUserAgent, "CFNetwork/1498.700.2 Darwin/23.6.0") {
		t.Fatalf("mba_13_intel_2018 AKDUserAgent=%q want CFNetwork/1498.700.2 Darwin/23.6.0", mba.HardwareProfile.AKDUserAgent)
	}

	// Legacy accounts with DevicePresetID="mba_13_intel_2018" and nil HardwareProfile retain rev 1 (15.3.2 / 24D81).
	legacyResolved := ResolveDeviceHardwareProfile(domain.NativeDeviceSecrets{
		DevicePresetID:  "mba_13_intel_2018",
		HardwareProfile: nil,
	})
	if legacyResolved.OSVersion != "15.3.2" || legacyResolved.OSBuild != "24D81" || legacyResolved.OSBuildNum != 2100 || legacyResolved.PresetRevision != 1 {
		t.Fatalf("legacy mba_13_intel_2018 fallback=%+v want 15.3.2/24D81/2100 rev 1", legacyResolved)
	}
	if !strings.Contains(legacyResolved.AKDUserAgent, "CFNetwork/1568.400.1 Darwin/24.3.0") {
		t.Fatalf("legacy mba_13_intel_2018 AKDUserAgent=%q want CFNetwork/1568.400.1 Darwin/24.3.0", legacyResolved.AKDUserAgent)
	}

	// New accounts with persisted HardwareProfile (rev 2) resolve directly to 14.7.1 / 23H222.
	newProfile := mba.HardwareProfile
	newResolved := ResolveDeviceHardwareProfile(domain.NativeDeviceSecrets{
		DevicePresetID:  "mba_13_intel_2018",
		PresetRevision:  2,
		HardwareProfile: &newProfile,
	})
	if newResolved.OSVersion != "14.7.1" || newResolved.OSBuild != "23H222" || newResolved.OSBuildNum != 2000 || newResolved.PresetRevision != 2 {
		t.Fatalf("new mba_13_intel_2018 resolved=%+v want 14.7.1/23H222/2000 rev 2", newResolved)
	}
	rev2WithoutProfile := ResolveDeviceHardwareProfile(domain.NativeDeviceSecrets{
		DevicePresetID:  "mba_13_intel_2018",
		PresetRevision:  2,
		HardwareProfile: nil,
	})
	if rev2WithoutProfile.OSVersion != "14.7.1" || rev2WithoutProfile.OSBuild != "23H222" || rev2WithoutProfile.PresetRevision != 2 {
		t.Fatalf("rev2 nil HardwareProfile should resolve to current rev 2 preset, got %+v", rev2WithoutProfile)
	}
}

func TestDeviceIconProfileHealth(t *testing.T) {
	cases := []struct {
		name         string
		model        string
		boardID      string
		wantStatus   string
		wantAdvisory bool
	}{
		{"empty_model", "", "", "unknown", false},
		{"blank_model", "   ", "Mac-937A206F2EE63C01", "unknown", false},
		{"missing_cdn_16_2", "MacBookPro16,2", "Mac-5F9802EFE386AA28", "missing_cdn_icon", true},
		{"missing_cdn_16_3_lower", "macbookpro16,3", "Mac-E7203C0F68AA0004", "missing_cdn_icon", true},
		{"legacy_mixed_apple_silicon", "Mac16,1", "Mac-937A206F2EE63C01", "legacy_mixed_profile", true},
		{"legacy_mixed_trimmed_board", "MacBookAir10,1", " Mac-1234 ", "legacy_mixed_profile", true},
		{"partial_legacy_cdn_m4", "Mac16,1", "J604AP", "partial_legacy_cdn", true},
		{"partial_legacy_cdn_imac", "iMac21,1", "J456AP", "partial_legacy_cdn", true},
		{"verified_mbp_15_1", "MacBookPro15,1", "Mac-937A206F2EE63C01", "verified", false},
		{"verified_mba_8_1_case", "macbookair8,1", "Mac-827FAC58A8FDFA22", "verified", false},
		{"verified_imac_20_1", "iMac20,1", "Mac-CFF7D910A743CAAF", "verified", false},
		{"unknown_iphone", "iPhone17,1", "D93AP", "unknown", false},
		{"unknown_intel_mac", "MacPro7,1", "Mac-27AD2F918AE68F61", "unknown", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, advisory := DeviceProfileIconHealth(tc.model, tc.boardID)
			if status != tc.wantStatus {
				t.Fatalf("DeviceProfileIconHealth(%q, %q) status=%q want %q", tc.model, tc.boardID, status, tc.wantStatus)
			}
			if tc.wantAdvisory && advisory == "" {
				t.Fatalf("DeviceProfileIconHealth(%q, %q) expected non-empty advisory", tc.model, tc.boardID)
			}
			if !tc.wantAdvisory && advisory != "" {
				t.Fatalf("DeviceProfileIconHealth(%q, %q) expected empty advisory, got %q", tc.model, tc.boardID, advisory)
			}
		})
	}
}

func TestDeviceIconListAccountDevicesParsingAndSanitization(t *testing.T) {
	payload := `{
		"manageDevices": {
			"devices": [
				{
					"id": "dev-cdn-2x",
					"name": "MacBook Pro",
					"modelName": "MacBook Pro 16\"",
					"deviceClass": "MacBookPro",
					"qualifiedDeviceClass": "Mac",
					"listImageLocation2x": "https://appleid.cdn-apple.com/static/device/mbp@2x.png",
					"listImageLocation": "https://appleid.cdn-apple.com/static/device/mbp.png",
					"infoboxImageLocation2x": "https://statici.icloud.com/fmipmobile/deviceImages-9.0/MacBookPro/online-infobox@2x.png",
					"osVersion": "macOS 15.3.2"
				},
				{
					"id": "dev-fallback-infobox",
					"name": "iMac",
					"modelName": "iMac 27\"",
					"qualifiedDeviceClass": "iMac",
					"listImageLocation2x": "http://appleid.cdn-apple.com/insecure.png",
					"listImageLocation": "https://evil.example.com/icon.png",
					"infoboxImageLocation2x": "https://appleid.cdn-apple.com:443/port.png",
					"infoboxImageLocation": "https://statici.icloud.com/fmipmobile/deviceImages-9.0/iMac/online-infobox.png"
				},
				{
					"id": "dev-blocked-all",
					"name": "Blocked",
					"modelName": "Mac mini",
					"deviceClass": "Macmini",
					"listImageLocation2x": "https://user:pass@appleid.cdn-apple.com/auth.png",
					"listImageLocation": "https://appleid.cdn-apple.com/ctrl\n.png",
					"infoboxImageLocation2x": "https://appleid.cdn-apple.com.evil.com/fake.png",
					"infoboxImageLocation": "https://statici.icloud.com/del\u007f.png"
				}
			]
		}
	}`

	client := &GSAClient{
		client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return pkgBResp(r, http.StatusOK, "application/json", payload), nil
		})},
		headers: func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Apple-I-MD": "otp-1", "X-Apple-I-MD-M": "mid-1"}, nil
		},
	}

	devices, err := client.ListAccountDevices(context.Background(), "adsid-1", "tok-1")
	if err != nil {
		t.Fatalf("ListAccountDevices: %v", err)
	}
	if len(devices) != 3 {
		t.Fatalf("got %d devices, want 3", len(devices))
	}

	if devices[0].DeviceClass != "MacBookPro" || devices[0].IconURL != "https://appleid.cdn-apple.com/static/device/mbp@2x.png" {
		t.Fatalf("device[0] unexpected class/icon: %+v", devices[0])
	}
	if devices[1].DeviceClass != "iMac" || devices[1].IconURL != "https://statici.icloud.com/fmipmobile/deviceImages-9.0/iMac/online-infobox.png" {
		t.Fatalf("device[1] expected qualifiedDeviceClass fallback and infoboxImageLocation fallback, got: %+v", devices[1])
	}
	if devices[2].DeviceClass != "Macmini" || devices[2].IconURL != "" {
		t.Fatalf("device[2] expected malicious icon URLs rejected, got: %+v", devices[2])
	}

	// Direct sanitizer edge cases.
	badURLs := []string{
		"",
		"http://appleid.cdn-apple.com/icon.png",
		"https://evil.com/icon.png",
		"https://appleid.cdn-apple.com.attacker.com/icon.png",
		"https://appleid.cdn-apple.com:443/icon.png",
		"https://appleid.cdn-apple.com:/icon.png",
		"https://alice:bob@appleid.cdn-apple.com/icon.png",
		"https://appleid.cdn-apple.com/icon.png\r\n",
		"https://appleid.cdn-apple.com/\x00icon.png",
		"https://statici.icloud.com/icon\x7f.png",
		"https://appleid.cdn-apple.com",
		"javascript:alert(1)",
	}
	for _, raw := range badURLs {
		if got := sanitizeAppleDeviceIconURL(raw); got != "" {
			t.Fatalf("sanitizeAppleDeviceIconURL(%q) = %q, want empty", raw, got)
		}
	}
	for _, raw := range []string{
		"https://appleid.cdn-apple.com/static/device/mac.png",
		"https://STATICI.ICLOUD.COM/fmipmobile/deviceImages-9.0/MacBookAir/online-list@2x.png",
	} {
		if got := sanitizeAppleDeviceIconURL(raw); got == "" {
			t.Fatalf("sanitizeAppleDeviceIconURL(%q) unexpectedly rejected", raw)
		}
	}
}
