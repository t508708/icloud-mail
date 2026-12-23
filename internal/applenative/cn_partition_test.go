package applenative

import (
	"net/http"
	"testing"

	"icloud-api/internal/domain"
)

func TestPreferChinaSetupAuthoritativeBeforeCountry(t *testing.T) {
	chnGlobalHeaders := map[string]string{"X-Apple-I-Country": "CN", "X-Apple-Requested-Partition": "0"}
	cases := []struct {
		name    string
		region  string
		headers map[string]string
		want    bool
	}{
		{"global region wins over CN country", "global", map[string]string{"X-Apple-I-Country": "CN"}, false},
		{"cn region wins over US country", "cn", map[string]string{"X-Apple-I-Country": "US"}, true},
		{"explicit partition 0 wins over CN country", "", chnGlobalHeaders, false},
		{"explicit partition 1", "", map[string]string{"X-Apple-Requested-Partition": "1"}, true},
		{"country only falls back when nothing else", "", map[string]string{"X-Apple-I-Country": "CN"}, true},
		{"alpha-3 CHN fallback", "", map[string]string{"X-Apple-I-Country": "CHN"}, true},
		{"nothing known", "", nil, false},
	}
	for _, tc := range cases {
		if got := preferChinaSetup(tc.region, tc.headers); got != tc.want {
			t.Fatalf("%s: preferChinaSetup=%v want %v", tc.name, got, tc.want)
		}
	}
	if origins := nativeTermsOrigins("global", map[string]string{"X-Apple-I-Country": "CN"}); origins[0] != "https://setup.icloud.com" {
		t.Fatalf("global+CHN must hit global setup first, got %v", origins)
	}
}

func TestNativeAnisetteHeadersKeepRealCountryOnGlobalForCHNAccounts(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "https://setup.icloud.com/x", nil)
	req.Header.Set("X-Apple-Requested-Partition", "0")
	headers := map[string]string{"X-Apple-I-Country": "CN", "X-Apple-Requested-Partition": "0"}
	applyNativeAnisetteAndDeviceHeaders(req, headers, "dev", "app", false)
	if got := req.Header.Get("X-Apple-I-Country"); got != "CN" {
		t.Fatalf("global request must keep real country, got %q", got)
	}
	if got := req.Header.Get("X-MMe-Country"); got != "CN" {
		t.Fatalf("X-MMe-Country=%q want CN", got)
	}
	if got := req.Header.Get("X-Apple-Requested-Partition"); got != "" {
		t.Fatalf("global request must not carry cn partition header, got %q", got)
	}
}

func TestRecordDelegatePartitionDecouplesCountryFromSetupRegion(t *testing.T) {
	var global DelegateTokens
	recordDelegatePartition(&global, false, "", "CHN")
	if global.ServiceDataURLs["nativeSetupRegion"] != "global" || global.ServiceDataURLs["nativeCountry"] != "CN" {
		t.Fatalf("global host + CHN country: %+v", global.ServiceDataURLs)
	}
	var cn DelegateTokens
	recordDelegatePartition(&cn, true, "", "")
	if cn.ServiceDataURLs["nativeSetupRegion"] != "cn" || cn.ServiceDataURLs["nativeCountry"] != "CN" {
		t.Fatalf("cn host without country: %+v", cn.ServiceDataURLs)
	}
	var us DelegateTokens
	recordDelegatePartition(&us, false, "us", "CN")
	if us.ServiceDataURLs["nativeCountry"] != "US" {
		t.Fatalf("response country must win: %+v", us.ServiceDataURLs)
	}
}

func TestICloudMailSetupChinaPartitionPrefersHostEvidence(t *testing.T) {
	headers := map[string]string{"X-Apple-I-Country": "CN"}
	globalSession := domain.NativeSessionSecrets{ServiceDataURLs: map[string]string{
		"nativeCountry":          "CN",
		"premiumMailSettingsURL": "https://p10-maildomainws.icloud.com/v1/hme",
	}}
	client := NewICloudMailSetupClient(nil, 0, globalSession, headers)
	if client.isChinaPartition() || client.region() != "global" {
		t.Fatal("CHN country on a global icloud.com host must stay global")
	}
	cnSession := domain.NativeSessionSecrets{ServiceDataURLs: map[string]string{
		"premiumMailSettingsURL": "https://p10-maildomainws.icloud.com.cn/v1/hme",
	}}
	if cn := NewICloudMailSetupClient(nil, 0, cnSession, nil); !cn.isChinaPartition() {
		t.Fatal("cn host must be cn partition")
	}
	unknown := NewICloudMailSetupClient(nil, 0, domain.NativeSessionSecrets{}, headers)
	if !unknown.isChinaPartition() {
		t.Fatal("without any host evidence the country is the fallback")
	}
	partitionZero := NewICloudMailSetupClient(nil, 0, domain.NativeSessionSecrets{}, map[string]string{"X-Apple-I-Country": "CN", "X-Apple-Requested-Partition": "0"})
	if partitionZero.isChinaPartition() {
		t.Fatal("explicit partition 0 must beat country fallback")
	}
}

func TestAuthoritativeRegionNativeSetupRegionBeatsCountry(t *testing.T) {
	s := domain.NativeSessionSecrets{ServiceDataURLs: map[string]string{"nativeCountry": "CN", "nativeSetupRegion": "global"}}
	if got := s.AuthoritativeRegion(); got != "global" {
		t.Fatalf("AuthoritativeRegion=%q want global", got)
	}
}
