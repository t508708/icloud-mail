package applenative

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"icloud-api/internal/domain"
)

func TestProbeNativeHMEChannelsReadOnlyRedactionAndHeaders(t *testing.T) {
	var seenIdentityTok, seenMailGSTok, seenBasicAuth string
	var gsaPrivateHits, gsaRegHits, mailDomainHits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/appleid/account/manage/email/private/fetch":
			gsaPrivateHits.Add(1)
			seenIdentityTok = r.Header.Get("X-Apple-Identity-Token")
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(`{"dynamic.key@icloud.com":"secret","9876543210":"dsid_key","privateEmails":[{"email":"secret.user.01@privaterelay.appleid.com"},{"email":"secret.user.02@privaterelay.appleid.com"}]}`))
		case "/grandslam/ws/hme/fetchHmeList":
			gsaRegHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"errorCode":"404_NOT_FOUND","errorMessage":"sensitive-secret@icloud.com"}}`))
		case "/v2/hme/list":
			mailDomainHits.Add(1)
			seenMailGSTok = r.Header.Get("X-Apple-GS-Token")
			seenBasicAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"result":{"hmeEmails":[{"hme":"hidden.local@icloud.com"}]}}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	session := domain.NativeSessionSecrets{
		AppleID:             "owner.secret@icloud.com",
		ADSID:               "001122-ADSID",
		DSID:                "1234567890",
		MMEAuthToken:        "MME_SECRET_TOKEN",
		DeviceIdentityToken: "APPLEID_AUTH_SECRET",
		GSTokens: map[string]string{
			TokenICloudMail: "MAIL_GS_SECRET",
		},
		ServiceDataURLs: map[string]string{
			"premiumMailSettingsURL": srv.URL,
		},
	}

	report, err := ProbeNativeHMEChannels(
		context.Background(),
		srv.Client().Transport,
		func(context.Context) (map[string]string, error) {
			return map[string]string{
				"X-Apple-I-MD":   "otp-test",
				"X-Apple-I-MD-M": "mid-test",
			}, nil
		},
		nil,
		session,
		HMEProbeOptions{
			Mode: HMEProbeModeReadOnly,
			testEndpointOverrides: map[string]string{
				HMEProbeChannelGSAPrivateEmail + ":" + HMEProbeModeReadOnly: srv.URL + "/appleid/account/manage/email/private/fetch",
				HMEProbeChannelGSARegisterHME + ":" + HMEProbeModeReadOnly:  srv.URL + "/grandslam/ws/hme/fetchHmeList",
				HMEProbeChannelMailDomainWSGS + ":base":                     srv.URL,
			},
			testSkipURLAllowlist: true,
		},
	)
	if err != nil {
		t.Fatalf("ProbeNativeHMEChannels returned error: %v", err)
	}
	if report.CircuitBroken {
		t.Fatalf("expected circuit not broken for 200/404/200, got %+v", report)
	}
	if gsaPrivateHits.Load() != 1 || gsaRegHits.Load() != 1 || mailDomainHits.Load() != 1 {
		t.Fatalf("expected single-shot per channel, got hits=%d,%d,%d", gsaPrivateHits.Load(), gsaRegHits.Load(), mailDomainHits.Load())
	}
	wantIdentity := base64.StdEncoding.EncodeToString([]byte("001122-ADSID:APPLEID_AUTH_SECRET"))
	if seenIdentityTok != wantIdentity {
		t.Fatalf("unexpected X-Apple-Identity-Token: got %q want %q", seenIdentityTok, wantIdentity)
	}
	wantMailGS := base64.StdEncoding.EncodeToString([]byte("1234567890:MAIL_GS_SECRET"))
	if seenMailGSTok != wantMailGS {
		t.Fatalf("unexpected X-Apple-GS-Token: got %q want %q", seenMailGSTok, wantMailGS)
	}
	if !strings.HasPrefix(seenBasicAuth, "Basic ") {
		t.Fatalf("expected Basic auth on maildomainws_gs, got %q", seenBasicAuth)
	}

	if report.CompletedAt.IsZero() || report.CompletedAt.Before(report.StartedAt) {
		t.Fatalf("expected non-zero CompletedAt >= StartedAt, got started=%v completed=%v", report.StartedAt, report.CompletedAt)
	}
	if len(report.Results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(report.Results))
	}
	if report.Results[0].HTTPStatus != 200 || report.Results[0].ItemCount != 2 || report.Results[0].AddressDomain != "privaterelay.appleid.com" {
		t.Fatalf("unexpected gsa_private_email result: %+v", report.Results[0])
	}
	if report.Results[0].TopKeyCount != 3 || len(report.Results[0].TopKeys) != 1 || report.Results[0].TopKeys[0] != "privateEmails" {
		t.Fatalf("expected allowlisted TopKeys=[privateEmails] with TopKeyCount=3, got keys=%v count=%d", report.Results[0].TopKeys, report.Results[0].TopKeyCount)
	}
	if report.Results[1].HTTPStatus != 404 || report.Results[1].ErrorCode != "404_NOT_FOUND" {
		t.Fatalf("unexpected gsa_register_hme result: %+v", report.Results[1])
	}
	if report.Results[2].HTTPStatus != 200 || report.Results[2].ItemCount != 1 || report.Results[2].AddressDomain != "icloud.com" {
		t.Fatalf("unexpected maildomainws_gs result: %+v", report.Results[2])
	}

	// Ensure strict redaction: no email local-parts, dynamic map keys, DSIDs, or secrets may appear anywhere in JSON output.
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	rawJSON := string(encoded)
	for _, forbidden := range []string{
		"secret.user.01", "hidden.local", "owner.secret", "sensitive-secret",
		"dynamic.key@icloud.com", "9876543210",
		"1234567890", "001122-ADSID", "MME_SECRET_TOKEN", "APPLEID_AUTH_SECRET", "MAIL_GS_SECRET",
	} {
		if strings.Contains(rawJSON, forbidden) {
			t.Fatalf("redaction breach: found %q in report JSON: %s", forbidden, rawJSON)
		}
	}
}

func TestProbeNativeHMEChannelsCircuitBreaksOn401Or429(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"errorCode":"UNAUTHORIZED"}}`))
	}))
	defer srv.Close()

	session := domain.NativeSessionSecrets{
		AppleID:             "acct@icloud.com",
		ADSID:               "001122-ADSID",
		DSID:                "1234567890",
		MMEAuthToken:        "MME_SECRET",
		DeviceIdentityToken: "APPLEID_AUTH_SECRET",
		GSTokens:            map[string]string{TokenICloudMail: "MAIL_GS_SECRET"},
		ServiceDataURLs:     map[string]string{"premiumMailSettingsURL": srv.URL},
	}

	report, err := ProbeNativeHMEChannels(
		context.Background(),
		srv.Client().Transport,
		func(context.Context) (map[string]string, error) { return map[string]string{}, nil },
		nil,
		session,
		HMEProbeOptions{
			Mode: HMEProbeModeReadOnly,
			testEndpointOverrides: map[string]string{
				HMEProbeChannelGSAPrivateEmail + ":" + HMEProbeModeReadOnly: srv.URL + "/p1",
				HMEProbeChannelGSARegisterHME + ":" + HMEProbeModeReadOnly:  srv.URL + "/p2",
				HMEProbeChannelMailDomainWSGS + ":base":                     srv.URL,
			},
			testSkipURLAllowlist: true,
		},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !report.CircuitBroken {
		t.Fatalf("expected circuit broken after 401")
	}
	if hits.Load() != 1 {
		t.Fatalf("expected immediate stop after first 401 with zero retries and skipped remaining channels, got hits=%d", hits.Load())
	}
	if !report.Results[0].CircuitTriggered || !report.Results[1].Skipped || !report.Results[2].Skipped {
		t.Fatalf("unexpected circuit skip states: %+v", report.Results)
	}
}

func TestProbeNativeHMEChannelsSingleCreateRequiresExactlyOneChannel(t *testing.T) {
	_, err := ProbeNativeHMEChannels(
		context.Background(),
		http.DefaultTransport,
		func(context.Context) (map[string]string, error) { return map[string]string{}, nil },
		nil,
		domain.NativeSessionSecrets{},
		HMEProbeOptions{
			Mode: HMEProbeModeSingleCreate,
		},
	)
	if err == nil {
		t.Fatalf("expected error when single-create does not restrict to exactly one channel")
	}
}

type probeRoundTripFunc func(*http.Request) (*http.Response, error)

func (f probeRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProbeNativeHMEChannelsCachesFailedTokenExchangeWithinRun(t *testing.T) {
	var gsaExchanges atomic.Int32
	rt := probeRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		gsaExchanges.Add(1)
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     http.Header{"Content-Type": []string{"text/plain"}},
			Body:       http.NoBody,
		}, nil
	})

	session := domain.NativeSessionSecrets{
		AppleID: "acct@icloud.com",
		ADSID:   "001122-ADSID",
		DSID:    "1234567890",
		GSAAppSession: &domain.NativeGSAAppSession{
			IdentityToken: "idms-token",
			SessionKey:    make([]byte, 32),
			Ticket:        []byte("ticket-bytes"),
		},
	}

	report, err := ProbeNativeHMEChannels(
		context.Background(),
		rt,
		func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Apple-I-MD": "otp", "X-Apple-I-MD-M": "mid"}, nil
		},
		nil,
		session,
		HMEProbeOptions{
			Mode:     HMEProbeModeReadOnly,
			Channels: []string{HMEProbeChannelGSAPrivateEmail, HMEProbeChannelGSARegisterHME},
		},
	)
	if err != nil {
		t.Fatalf("ProbeNativeHMEChannels: %v", err)
	}
	if report.CompletedAt.IsZero() {
		t.Fatalf("expected non-zero CompletedAt")
	}
	if gsaExchanges.Load() != 1 {
		t.Fatalf("expected failed token exchange for %s to be cached within run (1 attempt), got %d", TokenAppleIDAuth, gsaExchanges.Load())
	}
	if len(report.Results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(report.Results))
	}
	if report.Results[0].TokenSource != "exchange_failed" || report.Results[1].TokenSource != "exchange_failed_cached" {
		t.Fatalf("unexpected token sources: r0=%q r1=%q", report.Results[0].TokenSource, report.Results[1].TokenSource)
	}
}
