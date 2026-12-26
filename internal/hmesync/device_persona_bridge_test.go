package hmesync

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func TestFrozenSafariWebUserAgent(t *testing.T) {
	cases := []struct {
		osVersion   string
		wantVersion string
		wantMajor   string
	}{
		{"12.6", "15.6", "Version/15."},
		{"13.1", "16.1", "Version/16."},
		{"13.4.1", "16.4", "Version/16."},
		{"13.6.7", "16.6", "Version/16."},
		{"14.4.1", "17.4", "Version/17."},
		{"14.6.1", "17.6", "Version/17."},
		{"14.7.1", "17.6", "Version/17."},
		{"15.1", "18.1", "Version/18."},
		{"15.2", "18.2", "Version/18."},
		{"15.4", "18.4", "Version/18."},
		{"15.5", "18.5", "Version/18."},
		{"15.6", "18.6", "Version/18."},
		{"15.7.1", "18.6", "Version/18."},
		{"26.0", "26.0", "Version/26."},
		{"26.3.1", "26.3", "Version/26."},
		{"26.6", "26.6", "Version/26."},
		{"26.9", "26.0", "Version/26."},
		{"16.0", "18.6", "Version/18."},
		{"", "18.6", "Version/18."},
	}
	for _, tc := range cases {
		ver := frozenSafariVersion(tc.osVersion)
		if ver != tc.wantVersion {
			t.Fatalf("frozenSafariVersion(%q) = %q, want %q", tc.osVersion, ver, tc.wantVersion)
		}
		ua := fmt.Sprintf("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/%s Safari/605.1.15", ver)
		if !strings.Contains(ua, "Macintosh; Intel Mac OS X 10_15_7") {
			t.Fatalf("UA must freeze OS X 10_15_7: %q", ua)
		}
		if !strings.Contains(ua, "AppleWebKit/605.1.15 (KHTML, like Gecko) "+tc.wantMajor) || !strings.HasSuffix(ua, "Safari/605.1.15") {
			t.Fatalf("UA must match expected Safari major %q format: %q", tc.wantMajor, ua)
		}
		for _, forbidden := range []string{"13_4_1", "14_6_1", "15_2", "15_4"} {
			if strings.Contains(ua, forbidden) {
				t.Fatalf("UA must not leak non-existent OS token %q: %q", forbidden, ua)
			}
		}
	}
}

type personaBridgeTestRepo struct {
	Repository
	device domain.NativeDevice
}

func (r *personaBridgeTestRepo) GetNativeDevice(_ context.Context, id int64) (domain.NativeDevice, error) {
	if r.device.AccountID == id {
		return r.device, nil
	}
	return domain.NativeDevice{}, store.ErrNotFound
}

func (r *personaBridgeTestRepo) GetAppleWebSession(context.Context, int64) (domain.AppleWebSession, error) {
	return domain.AppleWebSession{}, store.ErrNotFound
}

type personaBridgeTestCipher struct {
	SessionCipher
	secrets domain.NativeDeviceSecrets
}

func (c personaBridgeTestCipher) DecryptNativeDevice(int64, string, ...string) (domain.NativeDeviceSecrets, error) {
	return c.secrets, nil
}

func TestAccountDevicePersonaPropagatesHardwareModel(t *testing.T) {
	cases := []struct {
		name      string
		presetID  string
		wantModel string
	}{
		{name: "apple_silicon_m4", presetID: "mbp_m4_2024", wantModel: "Mac16,1"},
		{name: "intel_mbp_2019", presetID: "mbp_15_intel_2019", wantModel: "MacBookPro15,1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &personaBridgeTestRepo{
				device: domain.NativeDevice{AccountID: 77, DeviceCiphertext: "cipher"},
			}
			cipher := personaBridgeTestCipher{
				secrets: domain.NativeDeviceSecrets{DevicePresetID: tc.presetID},
			}
			svc, err := New(repo, cipher, stubAppleClient{}, stubLocker{})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ctx, err := svc.accountDevicePersona(context.Background(), domain.Account{ID: 77, Email: "user@icloud.com"})
			if err != nil {
				t.Fatalf("accountDevicePersona: %v", err)
			}
			if !apple.HasAccountPersona(ctx) {
				t.Fatal("expected AccountPersona bound in context")
			}
			if got := apple.AccountDeviceModelFromContext(ctx); got != tc.wantModel {
				t.Fatalf("AccountDeviceModelFromContext = %q, want %q", got, tc.wantModel)
			}
		})
	}
}
