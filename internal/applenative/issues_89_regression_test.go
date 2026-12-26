package applenative

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestIssue89_DeviceSidecarDerivesMACForIdentityVersion2(t *testing.T) {
	var seen map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = nil
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seen)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"headers":{"X-Apple-I-MD":"otp","X-Apple-I-MD-M":"mid"}}`))
	}))
	defer srv.Close()

	rawID, _ := hex.DecodeString("00112233445566778899aabbccddeeff")
	token := bytes.Repeat([]byte{0x22}, 32)
	wantV1 := base64.StdEncoding.EncodeToString(DeriveProfileMAC(rawID, 1))
	wantV2 := base64.StdEncoding.EncodeToString(DeriveProfileMAC(rawID, 2))
	wantV3 := base64.StdEncoding.EncodeToString(DeriveProfileMAC(rawID, 3))
	explicitMAC := []byte{0x02, 0x11, 0x22, 0x33, 0x44, 0x55}
	wantExplicit := base64.StdEncoding.EncodeToString(explicitMAC)

	cases := []struct {
		name string
		opts SidecarDeviceOptions
		want string
	}{
		{
			name: "identity_v2_profile_0_preserves_legacy_v1_mac",
			opts: SidecarDeviceOptions{ProxyURL: "socks5://127.0.0.1:1080", IdentityVersion: 2, ProfileVersion: 0},
			want: wantV1,
		},
		{
			name: "identity_v2_profile_1_preserves_legacy_v1_mac",
			opts: SidecarDeviceOptions{ProxyURL: "socks5://127.0.0.1:1080", IdentityVersion: 2, ProfileVersion: 1},
			want: wantV1,
		},
		{
			name: "identity_v2_profile_2_derives_v2_mac",
			opts: SidecarDeviceOptions{ProxyURL: "socks5://127.0.0.1:1080", IdentityVersion: 2, ProfileVersion: 2},
			want: wantV2,
		},
		{
			name: "identity_v3_derives_v3_mac",
			opts: SidecarDeviceOptions{ProxyURL: "socks5://127.0.0.1:1080", IdentityVersion: 3, ProfileVersion: 1},
			want: wantV3,
		},
		{
			name: "explicit_mac_always_wins",
			opts: SidecarDeviceOptions{ProxyURL: "socks5://127.0.0.1:1080", IdentityVersion: 2, ProfileVersion: 2, MACAddress: explicitMAC},
			want: wantExplicit,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := NewDeviceSidecarClient(srv.URL, "", nil, 5*time.Second).WithDeviceOptions(tc.opts)
			if _, err := client.GetHeaders(context.Background(), rawID, "C02ZQ123MD6R", token); err != nil {
				t.Fatalf("GetHeaders failed: %v", err)
			}
			if got, _ := seen["mac_address_b64"].(string); got != tc.want {
				t.Fatalf("mac_address_b64=%q, want %q", got, tc.want)
			}
			if _, leaked := seen["profile_version"]; leaked {
				t.Fatalf("profile_version must not be serialized into sidecar payload")
			}
		})
	}
}
