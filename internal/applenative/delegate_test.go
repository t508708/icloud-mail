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
			// Only a non-terminal rejection on the other partition should reach refresh.
			Region: "global", PreferredOrigin: "https://setup.icloud.com.cn",
			RefreshNACAttestation: func(context.Context) (*SidecarNACAttestation, error) {
				return nil, ErrNativeTermsMismatch
			},
			Transport: nacDelegateTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				body := `<plist version="1.0"><dict><key>status</key><integer>42</integer></dict></plist>`
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			}),
		})
		if !errors.Is(err, ErrNativeTermsMismatch) || calls != 1 {
			t.Fatalf("identity conflict lost: calls=%d err=%v", calls, err)
		}
	}
}

func TestDelegateV1Unproven3005(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusConflict, http.StatusOK} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := 0
			tr := nacDelegateTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				body := `<plist version="1.0"><dict><key>status</key><integer>3005</integer></dict></plist>`
				return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})
			_, err := LoginDelegatesWithRegion(t.Context(), tr, 0, "global", nil, "u@example.com", "1", "pet")
			if calls != 1 || !IsUnprovenInvalidMacIdentityDelegateError(err) {
				t.Fatalf("expected one unproven rejection: calls=%d err=%v", calls, err)
			}
			for _, code := range []string{"DELEGATE_HTTP_409_NOT_ACTIVATED", "DELEGATE_ERR_TERMS_UPDATE_NEEDED"} {
				next := &DelegateError{Code: code}
				if got := PreferDelegateError(err, next); got != next {
					t.Fatalf("got %v, want %v", got, next)
				}
			}
		})
	}
}

func TestDelegatePlistRejectionStopsRetries(t *testing.T) {
	for _, login := range []struct {
		name string
		fn   func(context.Context, DelegateV2Input) (DelegateTokens, error)
	}{
		{"v1", func(ctx context.Context, in DelegateV2Input) (DelegateTokens, error) {
			return LoginDelegatesWithRegion(ctx, in.Transport, 0, in.Region, nil, in.Email, in.AltDSID, in.PET)
		}},
		{"prefpane", LoginDelegatesPrefpane},
		{"v2", LoginDelegatesV2},
	} {
		for _, tc := range []struct {
			code, fields, preferredOrigin string
		}{
			{"DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE", "<key>ErrorID</key><string>ICLOUD_UNSUPPORTED_DEVICE</string>", "https://setup.icloud.com.cn"},
			{"DELEGATE_STATUS_3005", "<key>status</key><integer>3005</integer>", "https://setup.icloud.com.cn"},
			{"DELEGATE_STATUS_42", "<key>status</key><integer>42</integer>", ""},
		} {
			withNAC := login.name != "v1"
			if !withNAC && tc.preferredOrigin == "" {
				continue // V1 may retry non-terminal errors.
			}
			t.Run(login.name+"/"+tc.code, func(t *testing.T) {
				calls, refreshes := 0, 0
				input := DelegateV2Input{
					Email: "u@example.com", AltDSID: "1", PET: "pet", Region: "global", PreferredOrigin: tc.preferredOrigin,
					Transport: nacDelegateTransport(func(r *http.Request) (*http.Response, error) {
						calls++
						body := `<plist version="1.0"><dict>` + tc.fields + "</dict></plist>"
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
					}),
					RefreshNAC: func(context.Context) ([]byte, error) {
						refreshes++
						return []byte{2}, nil
					},
				}
				if withNAC {
					input.NACValidation = []byte{1}
				}
				_, err := login.fn(t.Context(), input)
				hasNAC, _, _ := DelegateNACDiagnostics(err)
				if DelegateDiagnosticCode(err) != tc.code || calls != 1 || refreshes != 0 || hasNAC == nil || *hasNAC != withNAC {
					t.Fatalf("err=%v calls=%d refreshes=%d want NAC=%v", err, calls, refreshes, withNAC)
				}
			})
		}
	}
}

func TestDelegateUnproven3005PriorityAndPrecedence(t *testing.T) {
	missing, attached := false, true
	unproven3005 := &DelegateError{Code: "DELEGATE_HTTP_400_REASON_3005", HasNAC: &missing, NACReason: "nac_hardware_enc_unavailable"}
	proven3005 := &DelegateError{Code: "DELEGATE_HTTP_400_REASON_3005", HasNAC: &attached, NACSource: "oabs_export"}
	oabsMismatch3005 := &DelegateError{Code: "DELEGATE_HTTP_400_REASON_3005", HasNAC: &missing, NACReason: NACReasonOABSAccountMismatch}
	oabsShared3005 := &DelegateError{Code: "DELEGATE_HTTP_400_REASON_3005", HasNAC: &missing, NACReason: NACReasonOABSSharedDisabled}

	if got := delegateErrorPriority(unproven3005); got != 2 {
		t.Fatalf("unproven 3005 priority=%d want 2", got)
	}
	if got := delegateErrorPriority(proven3005); got != 5 {
		t.Fatalf("proven 3005 priority=%d want 5", got)
	}
	if got := delegateErrorPriority(oabsMismatch3005); got != 5 {
		t.Fatalf("oabs mismatch 3005 priority=%d want 5", got)
	}
	if got := delegateErrorPriority(oabsShared3005); got != 5 {
		t.Fatalf("oabs shared disabled 3005 priority=%d want 5", got)
	}

	generic403 := &DelegateError{Code: "DELEGATE_HTTP_403"}
	generic401 := &DelegateError{Code: "DELEGATE_HTTP_401"}
	mobileme1 := &DelegateError{Code: "DELEGATE_MOBILEME_STATUS_1"}
	status3001 := &DelegateError{Code: "DELEGATE_HTTP_409_STATUS_3001"}
	notActivated := &DelegateError{Code: "DELEGATE_HTTP_409_NOT_ACTIVATED"}

	if got := PreferDelegateError(notActivated, unproven3005); got != notActivated {
		t.Fatalf("unproven 3005 masked NOT_ACTIVATED: %v", got)
	}
	if got := PreferDelegateError(mobileme1, unproven3005); got != mobileme1 {
		t.Fatalf("unproven 3005 masked MOBILEME_STATUS_1: %v", got)
	}
	if got := PreferDelegateError(status3001, unproven3005); got != status3001 {
		t.Fatalf("unproven 3005 masked STATUS_3001: %v", got)
	}
	if got := PreferDelegateError(unproven3005, notActivated); got != notActivated {
		t.Fatalf("NOT_ACTIVATED lost to unproven 3005: %v", got)
	}
	if got := PreferDelegateError(generic403, unproven3005); got != unproven3005 {
		t.Fatalf("bare 403 masked unproven 3005 diagnostics: %v", got)
	}
	if got := PreferDelegateError(unproven3005, generic403); got != unproven3005 {
		t.Fatalf("unproven 3005 lost to bare 403: %v", got)
	}
	if got := PreferDelegateError(generic401, unproven3005); got != unproven3005 {
		t.Fatalf("bare 401 masked unproven 3005 diagnostics: %v", got)
	}
	if got := PreferDelegateError(notActivated, oabsMismatch3005); got != oabsMismatch3005 {
		t.Fatalf("OABS mismatch 3005 lost to NOT_ACTIVATED: %v", got)
	}
	if got := PreferDelegateError(notActivated, proven3005); got != proven3005 {
		t.Fatalf("proven 3005 lost to NOT_ACTIVATED: %v", got)
	}
}

func TestLoginDelegatesWithRegionCrossPartitionAndTerminalStop(t *testing.T) {
	okPlist := `<plist version="1.0"><dict><key>dsid</key><string>12345</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>tok-ok</string></dict></dict></dict></dict></dict></plist>`

	t.Run("explicit_cn_hits_cn_first", func(t *testing.T) {
		var hosts []string
		tr := nacDelegateTransport(func(r *http.Request) (*http.Response, error) {
			hosts = append(hosts, r.URL.Host)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okPlist)), Request: r}, nil
		})
		tokens, err := LoginDelegatesWithRegion(context.Background(), tr, 0, "cn", nil, "cn@example.com", "1", "pet")
		if err != nil || tokens.MMEAuthToken != "tok-ok" {
			t.Fatalf("LoginDelegatesWithRegion cn failed: tokens=%+v err=%v", tokens, err)
		}
		if len(hosts) != 1 || hosts[0] != "setup.icloud.com.cn" {
			t.Fatalf("expected single CN host, got %v", hosts)
		}
	})

	t.Run("ambiguous_403_first_hop_retries_other_partition", func(t *testing.T) {
		var hosts []string
		tr := nacDelegateTransport(func(r *http.Request) (*http.Response, error) {
			hosts = append(hosts, r.URL.Host)
			if r.URL.Host == "setup.icloud.com" {
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("forbidden")), Request: r}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okPlist)), Request: r}, nil
		})
		tokens, err := LoginDelegatesWithRegion(context.Background(), tr, 0, "global", nil, "cn@example.com", "1", "pet")
		if err != nil || tokens.MMEAuthToken != "tok-ok" {
			t.Fatalf("expected cross-partition recovery, tokens=%+v err=%v", tokens, err)
		}
		if len(hosts) != 2 || hosts[0] != "setup.icloud.com" || hosts[1] != "setup.icloud.com.cn" {
			t.Fatalf("expected global->cn fallback, got %v", hosts)
		}
	})

	for _, tc := range []struct {
		name   string
		status int
		hdr    http.Header
		body   string
	}{
		{"not_activated", http.StatusConflict, http.Header{}, `<plist version="1.0"><dict><key>ErrorID</key><string>NOT_ACTIVATED</string></dict></plist>`},
		{"not_activated_with_redirect_header", http.StatusConflict, http.Header{"X-Apple-MMe-Host": {"setup.icloud.com.cn"}}, `<plist version="1.0"><dict><key>ErrorID</key><string>NOT_ACTIVATED</string></dict></plist>`},
		{"status_3001", http.StatusConflict, http.Header{}, `<plist version="1.0"><dict><key>status</key><integer>3001</integer></dict></plist>`},
		{"reason_3005", http.StatusBadRequest, http.Header{"X-Apple-Reason-Code": {"3005"}}, `bad request`},
		{"reason_3005_401_with_redirect", http.StatusUnauthorized, http.Header{"X-Apple-Reason-Code": {"3005"}, "X-Apple-MMe-Host": {"setup.icloud.com.cn"}}, `invalid mac identity`},
		{"unsupported_device", http.StatusConflict, http.Header{}, `<plist version="1.0"><dict><key>ErrorID</key><string>ICLOUD_UNSUPPORTED_DEVICE</string></dict></plist>`},
		{"device_account_limit_403", http.StatusForbidden, http.Header{}, `<plist version="1.0"><dict><key>ErrorID</key><string>DEVICE_ACCOUNT_LIMIT</string></dict></plist>`},
		{"not_icloud_account_409", http.StatusConflict, http.Header{}, `<plist version="1.0"><dict><key>ErrorID</key><string>NOT_ICLOUD_ACCOUNT</string></dict></plist>`},
	} {
		t.Run("terminal_rejection_does_not_retry_other_partition/"+tc.name, func(t *testing.T) {
			calls := 0
			tr := nacDelegateTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: tc.status, Header: tc.hdr.Clone(), Body: io.NopCloser(strings.NewReader(tc.body)), Request: r}, nil
			})
			_, err := LoginDelegatesWithRegion(context.Background(), tr, 0, "global", nil, "u@example.com", "1", "pet")
			if err == nil || calls != 1 {
				t.Fatalf("terminal rejection %s should stop after 1 call, got calls=%d err=%v", tc.name, calls, err)
			}
		})
	}

	t.Run("v2_with_nac_does_not_burn_second_nac_on_403_or_409_3005", func(t *testing.T) {
		for _, mode := range []string{"403", "409_3005", "409_3005_redirect"} {
			calls, refreshes := 0, 0
			_, err := LoginDelegatesV2(context.Background(), DelegateV2Input{
				Email: "u@example.com", AltDSID: "1", PET: "pet", Region: "global",
				NACValidation: []byte{1, 2, 3}, NACSource: "oabs_export",
				RefreshNACAttestation: func(context.Context) (*SidecarNACAttestation, error) {
					refreshes++
					return &SidecarNACAttestation{Validation: []byte{4, 5, 6}, HardwareSource: "oabs_export"}, nil
				},
				Transport: nacDelegateTransport(func(r *http.Request) (*http.Response, error) {
					calls++
					if mode == "403" {
						return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("forbidden")), Request: r}, nil
					}
					hdr := http.Header{}
					if mode == "409_3005_redirect" {
						hdr.Set("X-Apple-MMe-Host", "setup.icloud.com.cn")
					}
					return &http.Response{StatusCode: http.StatusConflict, Header: hdr, Body: io.NopCloser(strings.NewReader(`<plist version="1.0"><dict><key>status</key><integer>3005</integer></dict></plist>`)), Request: r}, nil
				}),
			})
			if err == nil || calls != 1 || refreshes != 0 {
				t.Fatalf("mode=%s expected calls=1 refreshes=0, got calls=%d refreshes=%d err=%v", mode, calls, refreshes, err)
			}
		}
	})
}

func TestPrepareNativeAccountTermsCrossPartitionAndRedirect(t *testing.T) {
	t.Run("ambiguous_409_retries_other_partition", func(t *testing.T) {
		var hosts []string
		tr := nacDelegateTransport(func(r *http.Request) (*http.Response, error) {
			hosts = append(hosts, r.URL.Host)
			if r.URL.Host == "setup.icloud.com" {
				return &http.Response{StatusCode: http.StatusConflict, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("wrong partition")), Request: r}, nil
			}
			html := `<input name="setuptoken_field" value="tok"><input name="appleId" value="cn@example.com">`
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(html)), Request: r}, nil
		})
		plan, err := PrepareNativeAccountTerms(context.Background(), NativeAccountTermsInput{
			Transport: tr, AppleID: "cn@example.com", ADSID: "1", PET: "pet", Region: "global",
		})
		if err != nil || plan == nil || plan.Origin != "https://setup.icloud.com.cn" {
			t.Fatalf("expected CN fallback for PrepareNativeAccountTerms, plan=%+v err=%v", plan, err)
		}
		if len(hosts) != 2 || hosts[0] != "setup.icloud.com" || hosts[1] != "setup.icloud.com.cn" {
			t.Fatalf("unexpected hosts: %v", hosts)
		}
	})

	t.Run("stops_immediately_on_terminal_3005_or_unsupported_device", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			hdr    http.Header
			body   string
		}{
			{"403_reason_3005_with_redirect", http.StatusForbidden, http.Header{"X-Apple-Reason-Code": {"3005"}, "X-Apple-MMe-Host": {"setup.icloud.com.cn"}}, "invalid mac identity"},
			{"409_unsupported_device", http.StatusConflict, http.Header{}, `<plist version="1.0"><dict><key>ErrorID</key><string>ICLOUD_UNSUPPORTED_DEVICE</string></dict></plist>`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var hosts []string
				tr := nacDelegateTransport(func(r *http.Request) (*http.Response, error) {
					hosts = append(hosts, r.URL.Host)
					return &http.Response{StatusCode: tc.status, Header: tc.hdr.Clone(), Body: io.NopCloser(strings.NewReader(tc.body)), Request: r}, nil
				})
				_, err := PrepareNativeAccountTerms(context.Background(), NativeAccountTermsInput{
					Transport: tr, AppleID: "u@example.com", ADSID: "1", PET: "pet", Region: "global",
				})
				if err == nil {
					t.Fatalf("%s: expected error", tc.name)
				}
				if len(hosts) != 1 {
					t.Fatalf("%s: expected 1 hop on terminal rejection, got hosts=%v", tc.name, hosts)
				}
			})
		}
	})
}

func TestPreferDelegateErrorPreservesUnprovenNACReason(t *testing.T) {
	v1Err := AttachDelegateNACDiagnostics(&DelegateError{
		Code:           "DELEGATE_HTTP_400_REASON_3005",
		UpstreamReason: "invalid_mac_identity",
	}, false, "", "")
	actErr := AttachDelegateNACDiagnostics(&DelegateError{
		Code:           "DELEGATE_HTTP_400_REASON_3005",
		UpstreamReason: "invalid_mac_identity",
	}, false, "nac_hardware_enc_unavailable", "pure")

	got := PreferDelegateError(v1Err, actErr)
	var de *DelegateError
	if !errors.As(got, &de) {
		t.Fatalf("expected DelegateError, got %T (%v)", got, got)
	}
	if de.NACReason != "nac_hardware_enc_unavailable" || de.NACSource != "pure" {
		t.Fatalf("expected specific NACReason to be preserved, got reason=%q source=%q", de.NACReason, de.NACSource)
	}
	// If previous already has a concrete NACReason, keep previous.
	kept := PreferDelegateError(actErr, v1Err)
	if !errors.As(kept, &de) || de.NACReason != "nac_hardware_enc_unavailable" {
		t.Fatalf("expected existing NACReason to be kept, got %+v", de)
	}
}
