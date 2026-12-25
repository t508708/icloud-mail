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
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seen)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"headers":{"X-Apple-I-MD":"otp","X-Apple-I-MD-M":"mid"}}`))
	}))
	defer srv.Close()

	rawID, _ := hex.DecodeString("00112233445566778899aabbccddeeff")
	token := bytes.Repeat([]byte{0x22}, 32)
	client := NewDeviceSidecarClient(srv.URL, "", nil, 5*time.Second).WithDeviceOptions(SidecarDeviceOptions{
		ProxyURL:        "socks5://127.0.0.1:1080",
		IdentityVersion: 2,
	})
	if _, err := client.GetHeaders(context.Background(), rawID, "C02ZQ123MD6R", token); err != nil {
		t.Fatalf("GetHeaders failed: %v", err)
	}
	want := base64.StdEncoding.EncodeToString(DeriveProfileMAC(rawID, 2))
	if got, _ := seen["mac_address_b64"].(string); got != want {
		t.Fatalf("identity_version=2 mac_address_b64=%q, want %q", got, want)
	}
}
