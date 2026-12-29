package applefamily

import (
	"context"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
)

func TestDeviceIconRandomSelectionAndSnapshotPassthrough(t *testing.T) {
	usage := make(map[string]int)
	counts := make(map[string]int)
	for i := 0; i < 200; i++ {
		p, err := randomDevicePreset("", usage)
		if err != nil {
			t.Fatalf("iteration %d: randomDevicePreset failed: %v", i, err)
		}
		if p.HardwareProfile.ModelIdentifier == "MacBookPro16,2" || p.HardwareProfile.ModelIdentifier == "MacBookPro16,3" {
			t.Fatalf("iteration %d: unexpectedly selected missing-icon model %s (%s)", i, p.ID, p.HardwareProfile.ModelIdentifier)
		}
		if !p.IconVerified || !p.AutoSelectEligible || !p.APSVerified || !p.GSAInitVerified || p.Platform != "macos" {
			t.Fatalf("iteration %d: selected ineligible preset %+v", i, p)
		}
		usage[p.ID]++
		counts[p.ID]++
	}
	if len(counts) != 10 {
		t.Fatalf("expected all 10 verified Intel presets covered, got %d (%v)", len(counts), counts)
	}
	for id, n := range counts {
		if n != 20 {
			t.Fatalf("expected balanced selection (20 each over 200 draws), got %s=%d (%v)", id, n, counts)
		}
	}

	// Explicit selection of excluded legacy preset remains supported for compatibility.
	for _, legacyID := range []string{"mbp_13_4tb3_intel_2020", "mbp_13_2tb3_intel_2020"} {
		p, err := randomDevicePreset(legacyID, nil)
		if err != nil || p.ID != legacyID {
			t.Fatalf("explicit randomDevicePreset(%q) = (%+v, %v), want compatible preset", legacyID, p, err)
		}
	}

	// Snapshot conversion preserves DeviceClass and IconURL in both directions.
	cached := cachedAccountDevices([]domain.TrustedDeviceSnapshotItem{{
		ID:          "dev-1",
		Name:        "My Mac",
		ModelName:   "MacBook Pro",
		DeviceClass: "MacBookPro",
		IconURL:     "https://appleid.cdn-apple.com/static/device/mbp@2x.png",
		OSVersion:   "macOS 15.3.2",
	}})
	if len(cached) != 1 || cached[0].DeviceClass != "MacBookPro" || cached[0].IconURL != "https://appleid.cdn-apple.com/static/device/mbp@2x.png" {
		t.Fatalf("cachedAccountDevices dropped icon metadata: %+v", cached)
	}
}

func TestDeviceIconPreserveRemotePersonaCrossModelSerialIsolation(t *testing.T) {
	svc := &Service{now: func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) }}
	ctx := context.Background()

	preset, ok := applenative.GetDevicePreset("mbp_15_intel_2019")
	if !ok {
		t.Fatal("missing mbp_15_intel_2019 preset")
	}
	hw := preset.HardwareProfile
	identity := domain.NativeDeviceSecrets{
		DevicePresetID:  preset.ID,
		PresetRevision:  preset.PresetRevision,
		HardwareProfile: &hw,
		SerialNumber:    "C02LOCAL1234",
		IdentifierB64:   "AQIDBAUGBwgJCgsMDQ4PEA==",
	}

	t.Run("cross_model_missing_serial_never_backfills_local", func(t *testing.T) {
		got := svc.accountDeviceHeadersMode(ctx, 0, identity, map[string]string{
			"X-Mme-Client-Info": "<Mac16,1> <Mac OS X;15.2;24C101> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
			"User-Agent":        "akd/1.0 CFNetwork/1568.300.101 Darwin/24.2.0",
		}, true)
		if serial := lookupHeader(got, "X-Apple-I-SRL-NO"); serial != "" {
			t.Fatalf("cross-model remote persona must not backfill local serial, got %q", serial)
		}
	})

	t.Run("cross_model_strips_synthesized_local_serial", func(t *testing.T) {
		got := svc.accountDeviceHeadersMode(ctx, 0, identity, map[string]string{
			"X-Mme-Client-Info": "<Mac16,1> <Mac OS X;15.2;24C101> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
			"User-Agent":        "akd/1.0 CFNetwork/1568.300.101 Darwin/24.2.0",
			"X-Apple-I-SRL-NO":  "C02LOCAL1234",
		}, true)
		if serial := lookupHeader(got, "X-Apple-I-SRL-NO"); serial != "" {
			t.Fatalf("cross-model remote persona must strip synthesized local serial, got %q", serial)
		}
	})

	t.Run("cross_model_keeps_distinct_remote_serial", func(t *testing.T) {
		got := svc.accountDeviceHeadersMode(ctx, 0, identity, map[string]string{
			"X-Mme-Client-Info": "<Mac16,1> <Mac OS X;15.2;24C101> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
			"User-Agent":        "akd/1.0 CFNetwork/1568.300.101 Darwin/24.2.0",
			"X-Apple-I-SRL-NO":  "REMOTEM4SRL1",
		}, true)
		if serial := lookupHeader(got, "X-Apple-I-SRL-NO"); serial != "REMOTEM4SRL1" {
			t.Fatalf("cross-model remote persona should keep remote serial, got %q", serial)
		}
	})

	t.Run("same_model_backfills_and_retains_local_serial", func(t *testing.T) {
		gotBackfill := svc.accountDeviceHeadersMode(ctx, 0, identity, map[string]string{
			"X-Mme-Client-Info": "<MacBookPro15,1> <Mac OS X;15.3.2;24D81> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
			"User-Agent":        "akd/1.0 CFNetwork/1568.400.1 Darwin/24.3.0",
		}, true)
		if serial := lookupHeader(gotBackfill, "X-Apple-I-SRL-NO"); serial != "C02LOCAL1234" {
			t.Fatalf("same-model remote persona should backfill local serial, got %q", serial)
		}

		gotKept := svc.accountDeviceHeadersMode(ctx, 0, identity, map[string]string{
			"X-Mme-Client-Info": "<MacBookPro15,1> <Mac OS X;15.3.2;24D81> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
			"User-Agent":        "akd/1.0 CFNetwork/1568.400.1 Darwin/24.3.0",
			"X-Apple-I-SRL-NO":  "C02LOCAL1234",
		}, true)
		if serial := lookupHeader(gotKept, "X-Apple-I-SRL-NO"); serial != "C02LOCAL1234" {
			t.Fatalf("same-model remote persona should retain local serial, got %q", serial)
		}
	})
}
