package applenative

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"howett.net/plist"
	"icloud-api/internal/domain"
)

func pkgBResp(req *http.Request, status int, contentType, body string) *http.Response {
	hdr := make(http.Header)
	if contentType != "" {
		hdr.Set("Content-Type", contentType)
	}
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     hdr,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func TestPkgB_FamilyHeadersDSIDAndAnisetteMirrorAndPartition(t *testing.T) {
	t.Run("dsid_tokens_omit_empty_and_mirror_anisette_and_partition", func(t *testing.T) {
		base := map[string]string{
			"X-Apple-I-MD":                "old-otp",
			"X-Apple-MD":                  "old-otp",
			"X-Apple-I-MD-M":              "old-mid",
			"X-Apple-MD-M":                "old-mid",
			"X-Apple-I-MD-RINFO":          "17106176",
			"X-Apple-I-MD-LU":             "OLDLU",
			"User-Agent":                  "akd/1.0 CFNetwork/1568.400.1 Darwin/24.3.0",
			"X-MMe-Client-Info":           "<MacBookPro15,1> <Mac OS X;15.9.9;24Z999> <com.apple.akd/1.0>",
			"X-Apple-Requested-Partition": "1",
		}
		fresh := map[string]string{
			"X-Apple-I-MD":       "fresh-otp-99",
			"X-Apple-I-MD-M":     "fresh-mid-99",
			"X-Apple-I-MD-RINFO": "50660608",
			"X-Apple-I-MD-LU":    "FRESHLU",
		}
		merged := mergeFreshFamilyAnisetteHeaders(base, fresh)
		if merged["X-Apple-MD"] != "fresh-otp-99" || merged["X-Apple-I-MD"] != "fresh-otp-99" {
			t.Fatalf("expected mirrored X-Apple-MD/X-Apple-I-MD, got %+v", merged)
		}
		if merged["X-Apple-MD-M"] != "fresh-mid-99" || merged["X-Apple-MD-RINFO"] != "50660608" || merged["X-Apple-MD-LU"] != "FRESHLU" {
			t.Fatalf("expected all X-Apple-MD* mirrored, got %+v", merged)
		}
		if merged["User-Agent"] == "" || !strings.Contains(merged["User-Agent"], "CFNetwork/1568.400.1") {
			t.Fatalf("mergeFreshFamilyAnisetteHeaders must preserve valid User-Agent, got %q", merged["User-Agent"])
		}

		// Apply to global host with empty FamilyToken -> no malformed "dsid:" and no Partition: 1.
		reqGlobal, _ := http.NewRequest(http.MethodGet, "https://setup.icloud.com/setup/mac/family/getFamilyDetails", nil)
		creds := FamilyCredentials{
			AppleID:         "org@icloud.com",
			ADSID:           "001234-01-adsid",
			DSID:            "123456789",
			MMEAuthToken:    "mme-secret",
			ICloudToken:     "icloud-gs",
			FamilyToken:     "",
			AnisetteHeaders: merged,
		}
		fc := NewFamilyClient(nil, 5*time.Second)
		fc.applyHeaders(reqGlobal, creds, devicePersonaFromHeaders(creds.AnisetteHeaders), familyAPI, "")
		wantGS := base64.StdEncoding.EncodeToString([]byte("123456789:icloud-gs"))
		if got := reqGlobal.Header.Get("X-Apple-GS-Token"); got != wantGS {
			t.Fatalf("X-Apple-GS-Token=%q want DSID-based %q", got, wantGS)
		}
		if got := reqGlobal.Header.Get("X-Apple-Family-GS-Token"); got != "" {
			t.Fatalf("empty FamilyToken must NOT emit malformed header, got %q", got)
		}
		if got := reqGlobal.Header.Get("X-Apple-Requested-Partition"); got == "1" {
			t.Fatalf("global host must not carry Partition=1, got %q", got)
		}
		ua := reqGlobal.Header.Get("User-Agent")
		if strings.Contains(ua, "com.apple.Preferences/1.0 Setup/1.0") || !strings.Contains(ua, "CFNetwork/") {
			t.Fatalf("unexpected malformed family User-Agent: %q", ua)
		}

		// Apply to CN host with both tokens -> Partition must be "1" and FamilyToken uses DSID.
		reqCN, _ := http.NewRequest(http.MethodGet, "https://setup.icloud.com.cn/setup/mac/family/getFamilyDetails", nil)
		creds.FamilyToken = "family-gs"
		creds.AnisetteHeaders["X-Apple-Requested-Partition"] = "0"
		fc.applyHeaders(reqCN, creds, devicePersonaFromHeaders(creds.AnisetteHeaders), familyAPI, "")
		wantFam := base64.StdEncoding.EncodeToString([]byte("123456789:family-gs"))
		if got := reqCN.Header.Get("X-Apple-Family-GS-Token"); got != wantFam {
			t.Fatalf("X-Apple-Family-GS-Token=%q want DSID-based %q", got, wantFam)
		}
		if got := reqCN.Header.Get("X-Apple-Requested-Partition"); got != "1" {
			t.Fatalf("CN host must carry Partition=1, got %q", got)
		}
	})

	t.Run("unknown_os_version_fallback_never_emits_bare_setup_ua", func(t *testing.T) {
		headers := map[string]string{
			"X-MMe-Client-Info": "<MacBookPro15,1> <Mac OS X;99.9.9;99Z99> <com.apple.akd/1.0>",
		}
		persona := devicePersonaFromHeaders(headers)
		if !strings.Contains(persona.HardwareProfile.SetupUserAgent, "CFNetwork/") || !strings.Contains(persona.HardwareProfile.SetupUserAgent, "Darwin/") {
			t.Fatalf("fallback SetupUserAgent missing CFNetwork/Darwin: %q", persona.HardwareProfile.SetupUserAgent)
		}
		req, _ := http.NewRequest(http.MethodGet, "https://setup.icloud.com/setup/mac/family/getFamilyDetails", nil)
		fc := NewFamilyClient(nil, 5*time.Second)
		fc.applyHeaders(req, FamilyCredentials{
			DSID:            "123456",
			ADSID:           "adsid-1",
			MMEAuthToken:    "mme",
			AnisetteHeaders: headers,
		}, persona, familyAPI, "")
		ua := req.Header.Get("User-Agent")
		if ua == "com.apple.Preferences/1.0 Setup/1.0" || !strings.Contains(ua, "CFNetwork/") {
			t.Fatalf("malformed fallback User-Agent: %q", ua)
		}
	})
}

func TestPkgB_FamilyMutationsBagAndAuthRejectedBeforeWriteAndTwoHopInvite(t *testing.T) {
	creds := FamilyCredentials{
		AppleID:      "org@icloud.com",
		ADSID:        "000100-01-adsid",
		DSID:         "100001",
		MMEAuthToken: "mme-tok",
		ICloudToken:  "ic-tok",
		FamilyToken:  "fam-tok",
		DeviceID:     "DEV-PKGB-001",
		AnisetteHeaders: map[string]string{
			"X-Apple-I-MD":   "otp-1",
			"X-Apple-I-MD-M": "mid-1",
		},
	}

	t.Run("bag_keys_checkiCloudMembership_and_whitelisted_urls", func(t *testing.T) {
		var seenPaths []string
		var created atomic.Bool
		bagJSON := `{
			"urls": {
				"getFamilyDetails": "https://setup.icloud.com/setup/mac/family/getFamilyDetails",
				"checkiCloudMembership": "https://setup.icloud.com/setup/mac/family/v2/checkiCloudMembership",
				"createFamily": "https://setup.icloud.com/setup/mac/family/v2/createFamily",
				"leaveFamily": "https://evil.example.com/setup/mac/family/leaveFamily",
				"removeFamilyMember": "https://setup.icloud.com/setup/mac/family/v2/removeFamilyMember",
				"updateStorage": "https://setup.icloud.com/setup/mac/family/v2/updateStorage"
			}
		}`
		detailsAfterCreateJSON := `{
			"status": 0,
			"is-member-of-family": true,
			"family": {"family-id": "fam-1", "organizer": "100001"},
			"family-members": [
				{"member-dsid": "100001", "member-apple-id": "org@icloud.com", "member-is-organizer": true, "is-me": true},
				{"member-dsid": "200002", "member-apple-id": "child@icloud.com", "member-is-organizer": false, "is-me": false}
			]
		}`
		client := NewFamilyClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenPaths = append(seenPaths, r.URL.Host+r.URL.Path)
			switch {
			case strings.HasSuffix(r.URL.Path, "/configurations/init"):
				return pkgBResp(r, http.StatusOK, "application/json", bagJSON), nil
			case strings.HasSuffix(r.URL.Path, "/v2/checkiCloudMembership"):
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0,"is-valid-icloud-account":true,"terms-accepted":true,"skipPaymentVerification":true,"isPVKEnabled":false}`), nil
			case strings.HasSuffix(r.URL.Path, "/v2/createFamily"):
				created.Store(true)
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0}`), nil
			case strings.HasSuffix(r.URL.Path, "/setup/mac/family/leaveFamily"):
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0}`), nil
			case strings.HasSuffix(r.URL.Path, "/getFamilyDetails"):
				if created.Load() {
					return pkgBResp(r, http.StatusOK, "application/json", detailsAfterCreateJSON), nil
				}
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0,"is-member-of-family":false}`), nil
			default:
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0}`), nil
			}
		}), 5*time.Second)

		check, err := client.CheckICloudMember(context.Background(), creds, "child@icloud.com")
		if err != nil || !check.ValidICloud || !check.CanAddDirect {
			t.Fatalf("CheckICloudMember via checkiCloudMembership failed: check=%+v err=%v", check, err)
		}
		if _, err := client.CreateFamily(context.Background(), creds); err != nil {
			t.Fatalf("CreateFamily via bag URL failed: %v", err)
		}
		// Evil leaveFamily bag URL must be rejected and fall back to default setup.icloud.com path.
		var leaveHitDefault bool
		clientLeave := NewFamilyClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "evil.example.com" {
				t.Fatalf("must never follow non-Apple bag URL: %s", r.URL.String())
			}
			if strings.HasSuffix(r.URL.Path, "/configurations/init") {
				return pkgBResp(r, http.StatusOK, "application/json", bagJSON), nil
			}
			if strings.HasSuffix(r.URL.Path, "/setup/mac/family/leaveFamily") {
				leaveHitDefault = true
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0,"is-member-of-family":false}`), nil
			}
			if strings.HasSuffix(r.URL.Path, "/getFamilyDetails") {
				if leaveHitDefault {
					return pkgBResp(r, http.StatusOK, "application/json", `{"status":0,"is-member-of-family":false}`), nil
				}
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0,"is-member-of-family":true,"family-id":"fam-2","family-members":[{"member-dsid":"999999","member-apple-id":"org@icloud.com","member-is-organizer":true,"is-me":false},{"member-dsid":"100001","member-apple-id":"member@icloud.com","member-is-organizer":false,"is-me":true}]}`), nil
			}
			return pkgBResp(r, http.StatusOK, "application/json", `{"status":0}`), nil
		}), 5*time.Second)
		if _, err := clientLeave.LeaveFamily(context.Background(), creds); err != nil {
			t.Fatalf("LeaveFamily fallback failed: %v", err)
		}
		if !leaveHitDefault {
			t.Fatal("expected LeaveFamily to reject non-Apple bag URL and hit default path")
		}
		foundCreateV2 := false
		for _, p := range seenPaths {
			if p == "setup.icloud.com/setup/mac/family/v2/createFamily" {
				foundCreateV2 = true
			}
		}
		if !foundCreateV2 {
			t.Fatalf("expected CreateFamily to consume whitelisted bag URL, seen=%v", seenPaths)
		}
	})

	t.Run("write_401_vs_confirm_read_401_AuthRejectedBeforeWrite", func(t *testing.T) {
		// Case 1: Write itself receives HTTP 401 -> AuthRejectedBeforeWrite == true.
		writeClient := NewFamilyClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/configurations/init") {
				return pkgBResp(r, http.StatusOK, "application/json", `{"urls":{"createFamily":"https://setup.icloud.com/setup/mac/family/createFamily","getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails"}}`), nil
			}
			if strings.HasSuffix(r.URL.Path, "/getFamilyDetails") {
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0,"is-member-of-family":false}`), nil
			}
			if strings.HasSuffix(r.URL.Path, "/createFamily") {
				return pkgBResp(r, http.StatusUnauthorized, "application/json", `{"status":1}`), nil
			}
			return pkgBResp(r, http.StatusOK, "application/json", `{"status":0}`), nil
		}), 5*time.Second)
		_, err := writeClient.CreateFamily(context.Background(), creds)
		var upErr *FamilyUpstreamError
		if !errors.As(err, &upErr) || !upErr.IsAuthRejectedBeforeWrite() || upErr.HTTPStatus != http.StatusUnauthorized {
			t.Fatalf("expected AuthRejectedBeforeWrite=true HTTP 401, got err=%v upErr=%+v", err, upErr)
		}

		// Case 2: Write succeeds (200), post-write confirm read gets HTTP 401 -> AuthRejectedBeforeWrite MUST be false!
		writeDone := false
		confirmClient := NewFamilyClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/configurations/init") {
				return pkgBResp(r, http.StatusOK, "application/json", `{"urls":{"createFamily":"https://setup.icloud.com/setup/mac/family/createFamily","getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails"}}`), nil
			}
			if strings.HasSuffix(r.URL.Path, "/createFamily") {
				writeDone = true
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0}`), nil
			}
			if strings.HasSuffix(r.URL.Path, "/getFamilyDetails") {
				if writeDone {
					return pkgBResp(r, http.StatusUnauthorized, "application/json", `{"status":1}`), nil
				}
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0,"is-member-of-family":false}`), nil
			}
			return pkgBResp(r, http.StatusOK, "application/json", `{"status":0}`), nil
		}), 5*time.Second)
		_, err = confirmClient.CreateFamily(context.Background(), creds)
		upErr = nil
		if err == nil {
			t.Fatal("expected confirm read 401 to fail")
		}
		if errors.As(err, &upErr) && upErr.IsAuthRejectedBeforeWrite() {
			t.Fatalf("post-write confirm read 401 must NEVER set AuthRejectedBeforeWrite=true: %+v", upErr)
		}
	})

	t.Run("accept_invitation_404_invalidates_bag_without_write_replay_and_preserves_code", func(t *testing.T) {
		var bagCalls atomic.Int32
		var staleHits, freshHits atomic.Int32
		bagCache := NewFamilyBagCache(15 * time.Minute)
		client := NewFamilyClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/configurations/init"):
				n := bagCalls.Add(1)
				if n == 1 {
					return pkgBResp(r, http.StatusOK, "application/json", `{"urls":{"acceptFamilyInvitation":"https://setup.icloud.com/setup/mac/family/staleAccept","getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails"}}`), nil
				}
				return pkgBResp(r, http.StatusOK, "application/json", `{"urls":{"acceptFamilyInvitation":"https://setup.icloud.com/setup/mac/family/freshAccept","getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails"}}`), nil
			case strings.HasSuffix(r.URL.Path, "/staleAccept"):
				staleHits.Add(1)
				return pkgBResp(r, http.StatusNotFound, "application/json", `{}`), nil
			case strings.HasSuffix(r.URL.Path, "/freshAccept"):
				freshHits.Add(1)
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0}`), nil
			case strings.HasSuffix(r.URL.Path, "/getFamilyDetails"):
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-3","organizer":"999"},"family-members":[{"member-dsid":"999","member-apple-id":"org@icloud.com","member-is-organizer":true,"is-me":false},{"member-dsid":"100001","member-apple-id":"org@icloud.com","member-is-organizer":false,"is-me":true}]}`), nil
			default:
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0}`), nil
			}
		}), 5*time.Second)
		client.BagCache = bagCache

		// Pre-populate cache via a read-only call so acceptInvite runs from cached bag.
		if _, _, _, err := client.familyEndpointsWithSource(context.Background(), creds); err != nil {
			t.Fatalf("warm bag cache failed: %v", err)
		}

		callerCode := []byte("INVITE-CODE-KEEP-ME")
		_, err := client.AcceptFamilyInvitation(context.Background(), creds, func() ([]byte, error) {
			return callerCode, nil
		}, nil)
		if err == nil {
			t.Fatal("expected AcceptFamilyInvitation to return 404 without replaying write POST")
		}
		if staleHits.Load() != 1 || freshHits.Load() != 0 {
			t.Fatalf("must NOT replay POST on 404: staleHits=%d freshHits=%d", staleHits.Load(), freshHits.Load())
		}
		if string(callerCode) != "INVITE-CODE-KEEP-ME" {
			t.Fatalf("AcceptFamilyInvitation must not zero caller's invite code buffer, got %q", string(callerCode))
		}
		// Cache must have been invalidated so a subsequent bag fetch gets the fresh endpoint.
		urls, _, fromCache, err := client.familyEndpointsWithSource(context.Background(), creds)
		if err != nil {
			t.Fatalf("subsequent bag fetch failed: %v", err)
		}
		if fromCache || familyString(urls["acceptFamilyInvitation"]) != "https://setup.icloud.com/setup/mac/family/freshAccept" {
			t.Fatalf("expected invalidated cache to load fresh endpoint, fromCache=%v urls=%v", fromCache, urls)
		}
	})

	t.Run("mutation_303_redirect_then_401_marks_unconfirmed_not_before_write", func(t *testing.T) {
		client := NewFamilyClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/addFamilyMember"):
				resp := pkgBResp(r, http.StatusSeeOther, "application/json", `{}`)
				resp.Header.Set("Location", "https://setup.icloud.com/setup/mac/family/postRedirectResult")
				return resp, nil
			case strings.HasSuffix(r.URL.Path, "/postRedirectResult"):
				return pkgBResp(r, http.StatusUnauthorized, "application/json", `{"status":1,"status-message":"Unauthorized"}`), nil
			default:
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0}`), nil
			}
		}), 5*time.Second)

		_, err := client.writeFamilyJSON(context.Background(), "addFamilyMember", "https://setup.icloud.com/setup/mac/family/addFamilyMember", map[string]any{"appleId": "member@icloud.com"}, creds)
		if err == nil {
			t.Fatal("expected error after 303->401")
		}
		if !errors.Is(err, ErrFamilyWriteUnconfirmed) {
			t.Fatalf("expected ErrFamilyWriteUnconfirmed after 303->401, got %v", err)
		}
		var upErr *FamilyUpstreamError
		if !errors.As(err, &upErr) || upErr == nil {
			t.Fatalf("expected FamilyUpstreamError, got %T: %v", err, err)
		}
		if upErr.IsAuthRejectedBeforeWrite() {
			t.Fatalf("303 redirect followed by 401 must NEVER set AuthRejectedBeforeWrite=true: %+v", upErr)
		}
	})

	t.Run("two_hop_invite_build_and_register_preserves_code_on_401", func(t *testing.T) {
		var buildHits, regHits atomic.Int32
		client := NewFamilyClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/configurations/init"):
				return pkgBResp(r, http.StatusOK, "application/json", `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails","checkFamilyMember":"https://setup.icloud.com/setup/mac/family/checkFamilyMember","buildInvite":"https://setup.icloud.com/setup/mac/family/buildInvite","registerInviteSent":"https://setup.icloud.com/setup/mac/family/registerInviteSent"}}`), nil
			case strings.HasSuffix(r.URL.Path, "/getFamilyDetails"):
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-4","organizer":"100001"},"family-members":[{"member-dsid":"100001","member-apple-id":"org@icloud.com","member-is-organizer":true,"is-me":true}]}`), nil
			case strings.HasSuffix(r.URL.Path, "/checkFamilyMember"):
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0,"is-valid-icloud-account":true,"terms-accepted":true,"eligible":true}`), nil
			case strings.HasSuffix(r.URL.Path, "/buildInvite"):
				buildHits.Add(1)
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0,"inviteCode":"TWO-HOP-CODE-777"}`), nil
			case strings.HasSuffix(r.URL.Path, "/registerInviteSent"):
				n := regHits.Add(1)
				if n == 1 {
					return pkgBResp(r, http.StatusUnauthorized, "application/json", `{"status":1}`), nil
				}
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0}`), nil
			default:
				return pkgBResp(r, http.StatusOK, "application/json", `{"status":0}`), nil
			}
		}), 5*time.Second)

		code, err := client.BuildFamilyInvite(context.Background(), creds, "child@icloud.com")
		if err != nil || string(code) != "TWO-HOP-CODE-777" {
			t.Fatalf("BuildFamilyInvite failed: code=%q err=%v", string(code), err)
		}
		err = client.RegisterFamilyInviteSent(context.Background(), creds, "child@icloud.com", code)
		var upErr *FamilyUpstreamError
		if !errors.As(err, &upErr) || !upErr.IsAuthRejectedBeforeWrite() {
			t.Fatalf("expected RegisterFamilyInviteSent 401 AuthRejectedBeforeWrite=true, got %v", err)
		}
		if string(code) != "TWO-HOP-CODE-777" {
			t.Fatalf("RegisterFamilyInviteSent must not wipe caller invite code: got %q", string(code))
		}
		if err := client.RegisterFamilyInviteSent(context.Background(), creds, "child@icloud.com", code); err != nil {
			t.Fatalf("second RegisterFamilyInviteSent failed: %v", err)
		}
		if buildHits.Load() != 1 || regHits.Load() != 2 {
			t.Fatalf("expected buildHits=1 regHits=2, got build=%d reg=%d", buildHits.Load(), regHits.Load())
		}
	})
}

func TestPkgB_GSADevicePostDataErrorsAndPerAttemptOTP(t *testing.T) {
	t.Run("postdata_421_and_ec_errors_map_to_ErrDeviceIdentityRequired", func(t *testing.T) {
		cases := []struct {
			name   string
			status int
			ec     int
		}{
			{"http_421", http.StatusMisdirectedRequest, 0},
			{"ec_-22411", http.StatusOK, -22411},
			{"ec_-22406", http.StatusOK, -22406},
			{"ec_-20101", http.StatusOK, -20101},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var bodyBytes []byte
				if tc.ec != 0 {
					bodyBytes, _ = plist.Marshal(map[string]any{
						"Response": map[string]any{
							"Status": map[string]any{"ec": tc.ec, "em": "device identity error"},
						},
					}, plist.XMLFormat)
				}
				client := &GSAClient{
					client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						return &http.Response{
							StatusCode: tc.status,
							Header:     http.Header{"Content-Type": {"application/x-plist"}},
							Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
							Request:    r,
						}, nil
					})},
					headers: func(context.Context) (map[string]string, error) {
						return map[string]string{"X-Apple-I-MD": "otp-1", "X-Apple-I-MD-M": "mid-1"}, nil
					},
				}
				err := client.RegisterDevice(context.Background(), "adsid-1", "hb-tok", "Test Mac", make([]byte, 32))
				if !errors.Is(err, ErrDeviceIdentityRequired) {
					t.Fatalf("case %s: got %v, want ErrDeviceIdentityRequired", tc.name, err)
				}
			})
		}
	})

	t.Run("transient_retry_mints_fresh_otp_per_attempt", func(t *testing.T) {
		var hdrSeq atomic.Int32
		var seenOTPs []string
		var reqSeq atomic.Int32
		client := &GSAClient{
			client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				seenOTPs = append(seenOTPs, r.Header.Get("X-Apple-I-MD"))
				if reqSeq.Add(1) == 1 {
					return nil, errors.New("connection reset by peer")
				}
				return pkgBResp(r, http.StatusOK, "application/json", `{"manageDevices":{"devices":[{"id":"dev-1","name":"My Mac"}]}}`), nil
			})},
			headers: func(context.Context) (map[string]string, error) {
				n := hdrSeq.Add(1)
				return map[string]string{
					"X-Apple-I-MD":   fmt.Sprintf("gsa-otp-%d", n),
					"X-Apple-I-MD-M": "mid-1",
				}, nil
			},
		}
		devs, err := client.ListAccountDevices(context.Background(), "adsid-1", "aid-tok")
		if err != nil || len(devs) != 1 {
			t.Fatalf("ListAccountDevices failed: devs=%+v err=%v", devs, err)
		}
		if len(seenOTPs) != 2 || seenOTPs[0] == seenOTPs[1] || seenOTPs[0] == "" || seenOTPs[1] == "" {
			t.Fatalf("expected fresh OTP per retry attempt, got %v", seenOTPs)
		}
	})
}

func TestPkgB_DevicePresetsAndPersonaFallback(t *testing.T) {
	for _, id := range []string{"mbp_15_intel_2019", "mbp_16_intel_2019", "mini_intel_2018"} {
		p, ok := GetDevicePreset(id)
		if !ok {
			t.Fatalf("preset %s missing", id)
		}
		if p.HardwareProfile.OSVersion != "15.3.2" || p.HardwareProfile.OSBuild != "24D81" || p.HardwareProfile.OSBuildNum != 2100 {
			t.Fatalf("preset %s hardware profile=%+v, want macOS 15.3.2 / 24D81 / 2100", id, p.HardwareProfile)
		}
		if !strings.Contains(p.HardwareProfile.HelperUserAgent, "CFNetwork/1568.400.1 Darwin/24.3.0") {
			t.Fatalf("preset %s HelperUserAgent=%q, want CFNetwork/1568.400.1 Darwin/24.3.0", id, p.HardwareProfile.HelperUserAgent)
		}
	}
	mba2018, ok := GetDevicePreset("mba_13_intel_2018")
	if !ok {
		t.Fatal("preset mba_13_intel_2018 missing")
	}
	if mba2018.PresetRevision != 2 || mba2018.HardwareProfile.PresetRevision != 2 {
		t.Fatalf("preset mba_13_intel_2018 revision=%d hwRev=%d, want 2/2", mba2018.PresetRevision, mba2018.HardwareProfile.PresetRevision)
	}
	if mba2018.HardwareProfile.OSVersion != "14.7.1" || mba2018.HardwareProfile.OSBuild != "23H222" || mba2018.HardwareProfile.OSBuildNum != 2000 {
		t.Fatalf("preset mba_13_intel_2018 hardware profile=%+v, want macOS 14.7.1 / 23H222 / 2000", mba2018.HardwareProfile)
	}
	if !strings.Contains(mba2018.HardwareProfile.HelperUserAgent, "CFNetwork/1498.700.2 Darwin/23.6.0") {
		t.Fatalf("preset mba_13_intel_2018 HelperUserAgent=%q, want CFNetwork/1498.700.2 Darwin/23.6.0", mba2018.HardwareProfile.HelperUserAgent)
	}
	for _, p := range ListDevicePresets() {
		if p.HardwareProfile.OSVersion == "13.4.1" {
			t.Fatalf("preset %s still uses EOL macOS 13.4.1", p.ID)
		}
	}
	if off := TimezoneOffsetForIANA("Asia/Shanghai", time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)); off != "28800" {
		t.Fatalf("TimezoneOffsetForIANA(Asia/Shanghai)=%q want 28800", off)
	}
}

func TestPkgB_PerHopAnisetteForHMEMailStorageAndDelegateCrossPartition(t *testing.T) {
	sess := domain.NativeSessionSecrets{
		AppleID:      "user@icloud.com",
		ADSID:        "adsid-1",
		DSID:         "100001",
		MMEAuthToken: "mme-1",
		ServiceDataURLs: map[string]string{
			"premiumMailSettingsURL": "https://p10-maildomainws.icloud.com",
			"storageInfoURL":         "https://p01-quota.icloud.com/quotaservice/external/ios/$dsid$/storageUsageInfo",
		},
	}
	staticHeaders := map[string]string{
		"X-Apple-I-MD":   "stale-otp",
		"X-Apple-I-MD-M": "mid-0",
	}

	t.Run("hme_per_hop_header_source", func(t *testing.T) {
		var seq atomic.Int32
		var seenMD, seenMirror []string
		hme := NewHMEClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenMD = append(seenMD, r.Header.Get("X-Apple-I-MD"))
			seenMirror = append(seenMirror, r.Header.Get("X-Apple-MD"))
			if len(seenMD) == 1 {
				return pkgBResp(r, http.StatusNotFound, "application/json", `{}`), nil
			}
			return pkgBResp(r, http.StatusOK, "application/json", `{"success":true,"result":{"hmeEmails":[]}}`), nil
		}), 5*time.Second, sess, staticHeaders)
		hme.SetHeaderSource(func(context.Context) (map[string]string, error) {
			n := seq.Add(1)
			return map[string]string{"X-Apple-I-MD": fmt.Sprintf("hme-otp-%d", n), "X-Apple-I-MD-M": "mid-live"}, nil
		})
		if _, err := hme.ListAliases(context.Background()); err != nil {
			t.Fatalf("ListAliases: %v", err)
		}
		if len(seenMD) != 2 || seenMD[0] == seenMD[1] || seenMD[0] != "hme-otp-1" || seenMD[1] != "hme-otp-2" {
			t.Fatalf("expected distinct fresh OTP per HME hop, got %v", seenMD)
		}
		if seenMirror[0] != "hme-otp-1" || seenMirror[1] != "hme-otp-2" {
			t.Fatalf("expected mirrored X-Apple-MD per HME hop, got %v", seenMirror)
		}
	})

	t.Run("storage_per_hop_header_source", func(t *testing.T) {
		var seq atomic.Int32
		var seenMD []string
		var calls atomic.Int32
		st := NewStorageClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenMD = append(seenMD, r.Header.Get("X-Apple-I-MD"))
			if calls.Add(1) == 1 {
				return nil, errors.New("connection reset by peer")
			}
			return pkgBResp(r, http.StatusOK, "application/json", `{"status":0,"storage_data":{"quota_info_in_bytes":{"total_quota":100,"total_used":10,"total_available":90}}}`), nil
		}), 5*time.Second, sess, staticHeaders)
		st.SetHeaderSource(func(context.Context) (map[string]string, error) {
			n := seq.Add(1)
			return map[string]string{"X-Apple-I-MD": fmt.Sprintf("st-otp-%d", n), "X-Apple-I-MD-M": "mid-live"}, nil
		})
		if _, err := st.FetchStorageInfo(context.Background()); err != nil {
			t.Fatalf("FetchStorageInfo: %v", err)
		}
		if len(seenMD) != 2 || seenMD[0] == seenMD[1] || seenMD[0] != "st-otp-1" || seenMD[1] != "st-otp-2" {
			t.Fatalf("expected distinct fresh OTP per StorageClient retry, got %v", seenMD)
		}
	})

	t.Run("delegate_cross_partition_refreshes_anisette", func(t *testing.T) {
		var refreshSeq atomic.Int32
		var seenOTPs, seenHosts []string
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenOTPs = append(seenOTPs, r.Header.Get("X-Apple-I-MD"))
			seenHosts = append(seenHosts, r.URL.Hostname())
			if len(seenHosts) == 1 {
				resp := pkgBResp(r, http.StatusUnauthorized, "text/plist", "")
				resp.Header.Set("X-Apple-MMe-Host", "setup.icloud.com.cn")
				return resp, nil
			}
			plistBody, _ := plist.Marshal(map[string]any{
				"dsid": "100001",
				"delegates": map[string]any{
					"com.apple.mobileme": map[string]any{
						"status": 0,
						"service-data": map[string]any{
							"tokens": map[string]any{
								"mmeAuthToken": "fresh-cn-mme",
							},
						},
					},
				},
			}, plist.XMLFormat)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/x-plist"}},
				Body:       io.NopCloser(bytes.NewReader(plistBody)),
				Request:    r,
			}, nil
		})
		toks, err := LoginDelegatesV2(context.Background(), DelegateV2Input{
			Transport: rt,
			Timeout:   5 * time.Second,
			Headers: map[string]string{
				"X-Apple-I-MD":   "initial-global-otp",
				"X-Apple-I-MD-M": "mid-1",
			},
			Email:   "user@icloud.com",
			AltDSID: "adsid-1",
			PET:     "pet-1",
			RefreshHeaders: func(context.Context) (map[string]string, error) {
				n := refreshSeq.Add(1)
				return map[string]string{
					"X-Apple-I-MD":   fmt.Sprintf("refreshed-cn-otp-%d", n),
					"X-Apple-I-MD-M": "mid-1",
				}, nil
			},
		})
		if err != nil || toks.MMEAuthToken != "fresh-cn-mme" {
			t.Fatalf("LoginDelegatesV2 cross-partition failed: toks=%+v err=%v", toks, err)
		}
		if len(seenOTPs) != 2 || seenOTPs[0] != "initial-global-otp" || seenOTPs[1] != "refreshed-cn-otp-1" {
			t.Fatalf("expected fresh Anisette OTP on cross-partition retry, got otps=%v hosts=%v", seenOTPs, seenHosts)
		}
	})
}

func TestPkgB_APSCourierIndependentHandshakeBudget(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(9),
		DNSNames:     []string{apsServerName},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)

	raw, peer := net.Pipe()
	defer peer.Close()
	defer raw.Close()
	_ = peer.SetDeadline(time.Now().Add(5 * time.Second))
	server := tls.Server(peer, &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		NextProtos:   []string{apsALPN},
	})

	// connectTimeout=300ms: first dial attempt burns 220ms and fails, leaving only ~80ms
	// of connectTimeout. Courier server delays ConnectAck by 220ms; with an independent
	// handshakeTimeout=1s this MUST succeed instead of timing out at 300ms.
	var dialAttempt atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := apsCourierClient{
		roots:            roots,
		heartbeat:        5 * time.Second,
		connectTimeout:   350 * time.Millisecond,
		handshakeTimeout: 1200 * time.Millisecond,
		dial: func(dialCtx context.Context, network, addr string) (net.Conn, error) {
			if dialAttempt.Add(1) == 1 {
				time.Sleep(220 * time.Millisecond)
				return nil, errors.New("first courier unreachable")
			}
			return raw, nil
		},
	}

	connectedCh := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- client.listen(ctx, &APSCredentials{cert, key}, make([]byte, 32), func([]byte) error {
			connectedCh <- struct{}{}
			return nil
		}, func(APSNotice) {})
	}()

	if frame, err := readAPSFrame(server); err != nil || frame.command != apsConnect {
		t.Fatalf("read apsConnect: cmd=%d err=%v", frame.command, err)
	}
	// Delay ack beyond connectTimeout remaining window (220ms > 130ms remaining),
	// proving apsConnectCourier has its own independent handshake budget.
	time.Sleep(220 * time.Millisecond)
	if err := writeAPSFrame(server, apsFrame{apsConnectAck, []apsField{{1, []byte{0}}}}); err != nil {
		t.Fatalf("write apsConnectAck: %v", err)
	}

	select {
	case <-connectedCh:
		cancel()
	case err := <-done:
		t.Fatalf("listen exited before connected (handshake starved by dial budget?): %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Courier handshake")
	}

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("listen exit=%v want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("listen did not exit after cancel")
	}
}

func TestPkgB_MutationRedirectSafetyAndUnconfirmedPreservation(t *testing.T) {
	creds := FamilyCredentials{
		AppleID:         "child@icloud.com",
		DSID:            "100031",
		ADSID:           "adsid-31",
		MMEAuthToken:    "mme-31",
		FamilyToken:     "fam-31",
		ICloudToken:     "icl-31",
		DeviceID:        "DEV-31",
		AnisetteHeaders: map[string]string{"X-Apple-I-MD": "otp", "X-Apple-I-MD-M": "mid"},
	}
	bagBody := `{"urls":{"acceptFamilyInvitation":"https://setup.icloud.com/setup/mac/family/acceptFamilyInvitation"}}`

	t.Run("mutation_302_never_reposts_body_and_returns_unconfirmed", func(t *testing.T) {
		var postHits atomic.Int32
		client := NewFamilyClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/configurations/init") {
				return pkgBResp(r, http.StatusOK, "application/json", bagBody), nil
			}
			if r.Method == http.MethodPost {
				postHits.Add(1)
				resp := pkgBResp(r, http.StatusFound, "application/json", "")
				resp.Header.Set("Location", "https://setup.icloud.com/setup/mac/family/acceptFamilyInvitation?step=2")
				return resp, nil
			}
			t.Fatalf("unexpected second hop %s %s after mutation 302", r.Method, r.URL.String())
			return nil, nil
		}), 5*time.Second)

		_, err := client.AcceptFamilyInvitation(context.Background(), creds, func() ([]byte, error) { return []byte("INV-302"), nil }, nil)
		if !errors.Is(err, ErrFamilyWriteUnconfirmed) {
			t.Fatalf("302 mutation err = %v, want ErrFamilyWriteUnconfirmed", err)
		}
		var up *FamilyUpstreamError
		if errors.As(err, &up) && up.IsAuthRejectedBeforeWrite() {
			t.Fatalf("302 mutation must not set AuthRejectedBeforeWrite=true")
		}
		if postHits.Load() != 1 {
			t.Fatalf("expected exactly 1 POST before stopping on 302, got %d", postHits.Load())
		}
	})

	t.Run("mutation_303_to_409_or_200_business_error_preserves_unconfirmed", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			body   string
		}{
			{"303_then_409_already_in_family", http.StatusConflict, `{"status":1,"status-message":"already in your family"}`},
			{"303_then_200_business_error", http.StatusOK, `{"status":1,"status-message":"already in your family"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				client := NewFamilyClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch {
					case strings.HasSuffix(r.URL.Path, "/configurations/init"):
						return pkgBResp(r, http.StatusOK, "application/json", bagBody), nil
					case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/acceptFamilyInvitation"):
						resp := pkgBResp(r, http.StatusSeeOther, "application/json", "")
						resp.Header.Set("Location", "https://setup.icloud.com/setup/mac/family/result")
						return resp, nil
					case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/result"):
						return pkgBResp(r, tc.status, "application/json", tc.body), nil
					default:
						return pkgBResp(r, http.StatusOK, "application/json", `{"status":0}`), nil
					}
				}), 5*time.Second)

				_, err := client.AcceptFamilyInvitation(context.Background(), creds, func() ([]byte, error) { return []byte("INV-303"), nil }, nil)
				if !errors.Is(err, ErrFamilyWriteUnconfirmed) {
					t.Fatalf("%s: err = %v, want ErrFamilyWriteUnconfirmed (never downgraded to FamilyPreconditionError)", tc.name, err)
				}
				var pre *FamilyPreconditionError
				if errors.As(err, &pre) {
					t.Fatalf("%s: must not convert post-redirect unconfirmed error to FamilyPreconditionError: %+v", tc.name, pre)
				}
			})
		}
	})
}
