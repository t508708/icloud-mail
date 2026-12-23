package applefamily

import (
	"context"
	"crypto/tls"
	"testing"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
)

func TestNativeRegionIsCNPrefersAuthoritativePartition(t *testing.T) {
	cases := []struct {
		region, country string
		want            bool
	}{
		{"global", "CN", false}, // CHN 注册国 + 全球服务主机：不得误判贵州
		{"global", "CHN", false},
		{"GLOBAL", "CN", false},
		{"cn", "US", true},
		{"cn", "", true},
		{"", "CN", true}, // 分区未知时才回退国家码
		{"", "US", false},
		{"", "", false},
	}
	for _, tc := range cases {
		if got := nativeRegionIsCN(tc.region, tc.country); got != tc.want {
			t.Fatalf("nativeRegionIsCN(%q,%q)=%v want %v", tc.region, tc.country, got, tc.want)
		}
	}
}

func TestDelegateTokensInChinaDecoupledFromCountry(t *testing.T) {
	global := applenative.DelegateTokens{ServiceDataURLs: map[string]string{"nativeCountry": "CN", "nativeSetupRegion": "global"}}
	if delegateTokensInChina(global) {
		t.Fatal("global setup host with CN country must not be treated as cn partition")
	}
	cn := applenative.DelegateTokens{ServiceDataURLs: map[string]string{"nativeSetupRegion": "cn"}}
	if !delegateTokensInChina(cn) {
		t.Fatal("cn setup host must be cn partition")
	}
	legacy := applenative.DelegateTokens{ServiceDataURLs: map[string]string{"nativeCountry": "CN"}}
	if !delegateTokensInChina(legacy) {
		t.Fatal("legacy tokens without nativeSetupRegion fall back to nativeCountry")
	}
}

func TestAuthoritativeRegionIgnoresCHNCountryWhenGlobalHost(t *testing.T) {
	secrets := domain.NativeSessionSecrets{ServiceDataURLs: map[string]string{
		"nativeCountry":          "CN",
		"premiumMailSettingsURL": "https://p10-maildomainws.icloud.com/v1/hme",
	}}
	if got := secrets.AuthoritativeRegion(); got != "global" {
		t.Fatalf("AuthoritativeRegion=%q want global", got)
	}
	s := &Service{}
	if got := s.authoritativeRegionHint(context.Background(), 1, secrets); got != "global" {
		t.Fatalf("authoritativeRegionHint=%q want global", got)
	}
}

func TestFamilyTLSConfigKeyIsContentBased(t *testing.T) {
	a := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: "x.example"}
	b := a.Clone()
	if familyTLSConfigKey(a) != familyTLSConfigKey(b) {
		t.Fatal("cloned tls.Config must map to the same pool key")
	}
	c := &tls.Config{MinVersion: tls.VersionTLS13, ServerName: "x.example"}
	if familyTLSConfigKey(a) == familyTLSConfigKey(c) {
		t.Fatal("different tls settings must not share a pool key")
	}
	if familyTLSConfigKey(nil) != "default" {
		t.Fatal("nil tls config key must stay default")
	}
}
