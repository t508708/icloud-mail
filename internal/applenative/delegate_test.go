package applenative

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestDelegateNACErrorPriority(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{nil, 0},
		{&DelegateError{Code: ""}, 0},
		{&DelegateError{Code: "DELEGATE_HTTP_401"}, 1},
		{&DelegateError{Code: "DELEGATE_HTTP_403"}, 2},
		{&DelegateError{Code: "DELEGATE_HTTP_409_STATUS_3001"}, 3},
		{&DelegateError{Code: "DELEGATE_ERR_NOT_ACTIVATED"}, 4},
		{&DelegateError{Code: "DELEGATE_HTTP_409_NOT_ACTIVATED"}, 4},
		{&DelegateError{Code: DelegateCodeNACRefreshFailed}, 4},
		{&DelegateError{Code: "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE"}, 6},
		{&DelegateError{Code: "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE"}, 6},
	} {
		if got := delegateErrorPriority(tc.err); got != tc.want {
			t.Fatalf("priority(%+v)=%d want %d", tc.err, got, tc.want)
		}
	}

	errNotActivated := &DelegateError{Code: "DELEGATE_ERR_NOT_ACTIVATED"}
	http409NotActivated := &DelegateError{Code: "DELEGATE_HTTP_409_NOT_ACTIVATED"}
	http409Status3005 := &DelegateError{Code: "DELEGATE_HTTP_409_STATUS_3005"}
	unsupported := &DelegateError{Code: "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE"}

	if got := PreferDelegateError(errNotActivated, http409Status3005); got != http409Status3005 {
		t.Fatalf("PreferDelegateError(DELEGATE_ERR_NOT_ACTIVATED, 3005) = %v, want 3005", got)
	}
	if got := PreferDelegateError(http409NotActivated, http409Status3005); got != http409Status3005 {
		t.Fatalf("PreferDelegateError(DELEGATE_HTTP_409_NOT_ACTIVATED, 3005) = %v, want 3005", got)
	}
	if got := PreferDelegateError(unsupported, http409Status3005); got != unsupported {
		t.Fatalf("PreferDelegateError(ICLOUD_UNSUPPORTED_DEVICE, 3005) = %v, want ICLOUD_UNSUPPORTED_DEVICE", got)
	}

	for _, de := range []*DelegateError{
		{Code: "DELEGATE_STATUS_3005"},
		{Code: "DELEGATE_MOBILEME_STATUS_3005"},
		{Code: "DELEGATE_HTTP_409_STATUS_3005"},
		{Code: "DELEGATE_HTTP_409_3005"},
		{Code: "DELEGATE_HTTP_403", Detail: "http=403 err_id=3005"},
		{Code: "DELEGATE_HTTP_403", Detail: "http=403 reason=invalid_mac_identity"},
		{Code: "DELEGATE_ERR_INVALID_MAC_IDENTITY"},
	} {
		if p := delegateErrorPriority(de); p != 5 {
			t.Fatalf("priority(%+v)=%d want 5", de, p)
		}
		generic := &DelegateError{Code: "DELEGATE_HTTP_403"}
		if PreferDelegateError(de, generic) != de || PreferDelegateError(generic, de) != de ||
			PreferDelegateError(de, errNotActivated) != de || PreferDelegateError(errNotActivated, de) != de ||
			PreferDelegateError(de, http409NotActivated) != de || PreferDelegateError(http409NotActivated, de) != de ||
			PreferDelegateError(de, unsupported) != unsupported || PreferDelegateError(unsupported, de) != unsupported {
			t.Fatalf("error precedence lost for %+v", de)
		}
	}
	if IsInvalidMacIdentityDelegateError(&DelegateError{Code: "DELEGATE_HTTP_409_13005"}) {
		t.Fatalf("unexpectedly classified 13005 as 3005")
	}
}

func TestDelegateNACDiagnosticsPreserveUpstream(t *testing.T) {
	de := &DelegateError{Code: "DELEGATE_STATUS_3005", Detail: "status=3005; reason=invalid_mac_identity"}
	err := AttachDelegateNACDiagnostics(de, false, "nac_asset_not_mounted", "account_xnu")
	if !errors.Is(err, ErrDelegateRejected) || de.HasNAC == nil || *de.HasNAC || de.NACReason != "nac_asset_not_mounted" || de.UpstreamReason != "invalid_mac_identity" || de.Code != "DELEGATE_STATUS_3005" || de.Detail != "status=3005; reason=invalid_mac_identity" {
		t.Fatalf("diagnostics lost: %+v", de)
	}
	for _, allowed := range []string{NACReasonOABSAccountMismatch, NACReasonOABSSharedDisabled} {
		AttachDelegateNACDiagnostics(de, false, allowed, "")
		if de.NACReason != allowed {
			t.Fatalf("whitelisted reason %q dropped: %+v", allowed, de)
		}
	}
	AttachDelegateNACDiagnostics(de, true, "ignored", "oabs_export")
	if !*de.HasNAC || de.NACReason != "" || de.NACSource != "oabs_export" {
		t.Fatalf("attached diagnostics: %+v", de)
	}
	for _, bad := range []string{"secret\ntext", "nac_unlisted_reason"} {
		AttachDelegateNACDiagnostics(de, false, bad, "secret/value")
		if de.NACReason != "nac_unavailable" || de.NACSource != "" {
			t.Fatalf("unbounded diagnostics for %q: %+v", bad, de)
		}
	}
}

type nacDelegateTransport func(*http.Request) (*http.Response, error)

func (f nacDelegateTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDelegateNACDiagnosticsFollowRejectedRequest(t *testing.T) {
	for _, login := range []struct {
		name string
		fn   func(context.Context, DelegateV2Input) (DelegateTokens, error)
	}{{"v2", LoginDelegatesV2}, {"prefpane", LoginDelegatesPrefpane}} {
		for _, attached := range []bool{false, true} {
			t.Run(login.name+"/attached="+map[bool]string{true: "true", false: "false"}[attached], func(t *testing.T) {
				calls := 0
				input := DelegateV2Input{Email: "a@example.com", AltDSID: "1", PET: "pet", NACReason: "nac_oabs_code_required", NACSource: "oabs_export"}
				if attached {
					input.NACValidation = []byte{1, 2, 3}
					input.RefreshNACAttestation = func(context.Context) (*SidecarNACAttestation, error) {
						return &SidecarNACAttestation{Validation: []byte{4}, HardwareSource: "account_xnu"}, nil
					}
				}
				input.Transport = nacDelegateTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					if got := r.Header.Get("X-Mme-Nas-Qualify") != ""; got != attached {
						t.Errorf("request proof=%v want %v", got, attached)
					}
					body := `<plist version="1.0"><dict><key>status</key><integer>3005</integer><key>description</key><string>invalid_mac_identity</string></dict></plist>`
					status := http.StatusOK
					if calls > 1 {
						status, body = http.StatusForbidden, "forbidden"
					}
					return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
				})
				_, err := login.fn(context.Background(), input)
				var de *DelegateError
				if !errors.As(err, &de) || !IsInvalidMacIdentityDelegateError(err) || de.HasNAC == nil || *de.HasNAC != attached || de.UpstreamReason != "invalid_mac_identity" {
					t.Fatalf("request diagnostics: %+v", err)
				}
				if attached && de.NACSource != "oabs_export" || !attached && de.NACReason != "nac_oabs_code_required" {
					t.Fatalf("wrong rejected request metadata: %+v", de)
				}
			})
		}
	}
}

func TestDelegateNACRefreshIdentityConflictStopsRequests(t *testing.T) {
	for _, login := range []func(context.Context, DelegateV2Input) (DelegateTokens, error){LoginDelegatesV2, LoginDelegatesPrefpane} {
		calls := 0
		_, err := login(context.Background(), DelegateV2Input{
			Email: "a@example.com", AltDSID: "1", PET: "pet", NACValidation: []byte{1},
			RefreshNACAttestation: func(context.Context) (*SidecarNACAttestation, error) {
				return nil, ErrNativeTermsMismatch
			},
			Transport: nacDelegateTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				body := `<plist version="1.0"><dict><key>status</key><integer>3005</integer></dict></plist>`
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			}),
		})
		if !errors.Is(err, ErrNativeTermsMismatch) || calls != 1 {
			t.Fatalf("identity conflict lost: calls=%d err=%v", calls, err)
		}
	}
}
