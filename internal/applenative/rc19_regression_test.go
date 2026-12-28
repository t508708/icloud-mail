package applenative

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type rc19StorageTransport struct {
	server *httptest.Server
}

func (rt rc19StorageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	u, err := url.Parse(rt.server.URL)
	if err != nil {
		return nil, err
	}
	clone := req.Clone(req.Context())
	clone.URL.Scheme = u.Scheme
	clone.URL.Host = u.Host
	return rt.server.Client().Transport.RoundTrip(clone)
}

func TestRC19_StorageInfoIsFullAndFetchOverQuota(t *testing.T) {
	if (StorageInfo{Available: false, OverQuota: true, TotalBytes: 100, UsedBytes: 100}).IsFull() {
		t.Fatal("unavailable storage must not report full")
	}
	if !(StorageInfo{Available: true, OverQuota: true, TotalBytes: 50 << 30, UsedBytes: 49 << 30}).IsFull() {
		t.Fatal("explicit over_quota must report full")
	}
	if !(StorageInfo{Available: true, TotalBytes: 50 << 30, UsedBytes: 50 << 30}).IsFull() {
		t.Fatal("used >= total must report full")
	}
	if (StorageInfo{Available: true, TotalBytes: 50 << 30, UsedBytes: 40 << 30, AvailableBytes: 10 << 30}).IsFull() {
		t.Fatal("40/50GB must not report full")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"status": 0,
			"quota_status": {"over_quota": true},
			"storage_data": {
				"quota_info_in_bytes": {
					"total_quota": 53687091200,
					"total_used": 53700000000,
					"total_available": -12908800
				},
				"storage_info_in_bytes": {
					"commerce_storage_in_bytes": 53687091200
				}
			}
		}`))
	}))
	defer srv.Close()

	client := NewStorageClient(
		rc19StorageTransport{server: srv},
		5*time.Second,
		domain.NativeSessionSecrets{
			DSID:         "123456",
			ADSID:        "001234-test-adsid",
			MMEAuthToken: "tok",
			ServiceDataURLs: map[string]string{
				"storageInfoURL": "https://p01-quota.icloud.com/quotaservice/external/ios/$dsid$/storageUsageInfo",
			},
		},
		nil,
	)
	info, err := client.FetchStorageInfo(context.Background())
	if err != nil {
		t.Fatalf("FetchStorageInfo: %v", err)
	}
	if !info.Available || !info.OverQuota || !info.IsFull() {
		t.Fatalf("expected available+overQuota+full, got %+v", info)
	}
	if info.AvailableBytes != 0 {
		t.Fatalf("negative total_available should clamp to 0, got %d", info.AvailableBytes)
	}
	if info.TotalBytes != 53687091200 || info.UsedBytes != 53700000000 {
		t.Fatalf("unexpected quota bytes: %+v", info)
	}
}

func TestRC19_IsTwoFactorCodeValidationError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"verification_code", ErrVerificationCode, true},
		{"wrapped_verification_code", fmt.Errorf("wrap: %w", ErrVerificationCode), true},
		{"gsa_status_27589", &GSAStatusError{Code: -27589}, true},
		{"wrapped_gsa_status_27589", fmt.Errorf("validate: %w", &GSAStatusError{Code: -27589}), true},
		{"gsa_auth_27589", &GSAAuthError{AppleErrorCode: "-27589"}, true},
		{"gsa_auth_wrong_password", &GSAAuthError{AppleErrorCode: "-20101"}, false},
		{"gsa_status_other", &GSAStatusError{Code: -22406}, false},
		{"generic", errors.New("network timeout"), false},
	}
	for _, tc := range cases {
		if got := IsTwoFactorCodeValidationError(tc.err); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}
