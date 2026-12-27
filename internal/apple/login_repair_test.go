package apple

import (
	"fmt"
	"testing"
)

func TestDecodeRepairBootOrigins(t *testing.T) {
	const global = "https://idmsa.apple.com"
	const china = "https://idmsa.apple.com.cn"
	for _, tc := range []struct {
		host, origin string
		want         bool
	}{
		{"appleid.apple.com", global, true},
		{"account.apple.com", china, false},
		{"appleid.apple.com.cn", china, true},
		{"account.apple.com.cn", china, true},
		{"account.apple.com.cn", global, true},
		{" APPLEID.APPLE.COM.CN ", china, true},
		{"account.apple.com.cn", china + ".example.org", false},
		{"appleid.apple.com", global + "/", false},
		{"appleid.apple.com.cn", "http://idmsa.apple.com.cn", false},
	} {
		body := []byte(fmt.Sprintf(`<script type="application/json" id="boot_args">{"direct":{"sessionId":"session","scnt":"checkpoint","widgetKey":"widget","origin":%q}}</script>`, tc.origin))
		boot, ok := decodeRepairBoot(body, "widget", tc.host)
		if ok != tc.want || (ok && boot.Direct.Origin != tc.origin) {
			t.Errorf("host=%q origin=%q: accepted=%t, want %t", tc.host, tc.origin, ok, tc.want)
		}
		if _, ok := decodeRepairBoot(body, "different", tc.host); ok {
			t.Errorf("host=%q accepted a mismatched widget", tc.host)
		}
	}
}
