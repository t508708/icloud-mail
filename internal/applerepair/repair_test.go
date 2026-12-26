package applerepair

import (
	"net/http"
	"net/url"
	"testing"
)

func TestStripDefaultHTTPSPortAndAllowedHost(t *testing.T) {
	u, _ := url.Parse("https://Account.Apple.com:443/widget/account/repair")
	host, ok := StripDefaultHTTPSPort(u)
	if !ok || host != "account.apple.com" || u.Host != "account.apple.com" {
		t.Fatalf("unexpected strip result: host=%q u.Host=%q ok=%v", host, u.Host, ok)
	}
	if !IsAllowedWidgetHost(host) || !IsAllowedWidgetHost("appleid.apple.com.cn") {
		t.Fatal("expected official widget hosts to be allowed")
	}
	if IsAllowedWidgetHost("evil.example.com") {
		t.Fatal("unexpected host allowed")
	}

	for _, raw := range []string{
		"https://appleid.apple.com:8443/widget/account/repair",
		"https://appleid.apple.com:/widget/account/repair",
	} {
		bad, _ := url.Parse(raw)
		if _, ok := StripDefaultHTTPSPort(bad); ok {
			t.Fatalf("expected port rejection for %q", raw)
		}
	}
}

func TestExtractBootArgsJSON(t *testing.T) {
	htmlDoc := []byte(`<html><body><script id="boot_args" type="application/json">{"direct":{"sessionId":"sid","scnt":"sc"}}</script></body></html>`)
	got, ok := ExtractBootArgsJSON(htmlDoc, true)
	if !ok || string(got) != `{"direct":{"sessionId":"sid","scnt":"sc"}}` {
		t.Fatalf("strict extract failed: ok=%v got=%q", ok, string(got))
	}

	dupDoc := []byte(`<script id="boot_args" type="application/json">{}</script><script id="boot_args" type="application/json">{}</script>`)
	if _, ok := ExtractBootArgsJSON(dupDoc, true); ok {
		t.Fatal("strict mode must reject duplicate boot_args tags")
	}

	classDoc := []byte(`<script class="boot_args">{"sessionId":"s2"}</script>`)
	if _, ok := ExtractBootArgsJSON(classDoc, true); ok {
		t.Fatal("strict mode must reject class-only boot_args")
	}
	gotLoose, ok := ExtractBootArgsJSON(classDoc, false)
	if !ok || string(gotLoose) != `{"sessionId":"s2"}` {
		t.Fatalf("loose extract failed: ok=%v got=%q", ok, string(gotLoose))
	}
}

func TestParsePrivacyConsentPlan_WebAndGSA(t *testing.T) {
	freeText := []byte(`{"message":"gcbd privacy notice text","repairType":"other"}`)
	if _, _, ok := ParsePrivacyConsentPlan(freeText, PrivacyConsentOptions{
		IsCN:                true,
		ScanMode:            ScanModeGSA,
		AllowHeaderFallback: true,
		FilterPrivacySteps:  true,
	}); ok {
		t.Fatal("GSA mode must not match free-text strings")
	}

	gsaBody := []byte(`{"repairType":"crossBorderPrivacyConsent","requiredSteps":["crossBorderPrivacyConsent","phoneNumber"]}`)
	plan, detected, ok := ParsePrivacyConsentPlan(gsaBody, PrivacyConsentOptions{
		IsCN:                true,
		ScanMode:            ScanModeGSA,
		AllowHeaderFallback: true,
		FilterPrivacySteps:  true,
	})
	if !ok || detected != "crossBorderPrivacyConsent" {
		t.Fatalf("expected GSA consent plan, got ok=%v detected=%q", ok, detected)
	}
	if len(plan.RequiredSteps) != 1 || plan.RequiredSteps[0] != "crossBorderPrivacyConsent" {
		t.Fatalf("expected filtered privacy steps, got %+v", plan.RequiredSteps)
	}
	if plan.PrivacyPrefs["gcbdCrossBorderPrivacyNoticeAccepted"] != true {
		t.Fatalf("expected CN GCBD pref, got %+v", plan.PrivacyPrefs)
	}

	webBody := []byte(`{"requiredSteps":["customPrivacyStep"],"nested":{"gcbdFlag":true}}`)
	webPlan, _, ok := ParsePrivacyConsentPlan(webBody, PrivacyConsentOptions{
		AllowSubstringStep: true,
		ScanMode:           ScanModeWeb,
	})
	if !ok || webPlan.PrivacyPrefs["gcbdCrossBorderPrivacyNoticeAccepted"] != true {
		t.Fatalf("expected Web consent plan with GCBD mention, got ok=%v plan=%+v", ok, webPlan)
	}
	payload := BuildConsentPayload(webPlan, false)
	if payload["repairContext"] == nil || payload["account"] == nil {
		t.Fatalf("unexpected consent payload: %+v", payload)
	}
}

func TestMaySkipCompleteAndSettled(t *testing.T) {
	skipBody := []byte(`{"repairType":"phone_number_requirement","phoneNumberRepair":true,"allowSkipPhoneNumberVerification":true,"requiredSteps":["phoneNumber"]}`)
	if !MaySkipPhoneRepair(skipBody) {
		t.Fatal("expected skippable phone repair")
	}
	if PrivacySettled(skipBody, nil, SettledOptions{ScanMode: ScanModeWeb}) {
		t.Fatal("skippable phone repair must not count as privacy settled")
	}

	hdr := http.Header{"X-Apple-Ak-Action": []string{"complete"}}
	if !IsComplete(nil, hdr, true) {
		t.Fatal("expected header-only completion in GSA mode")
	}
	if IsComplete(nil, hdr, false) {
		t.Fatal("Web mode must not accept empty body header-only completion")
	}
	if !IsComplete([]byte(`{"repairAttribute":"complete"}`), nil, false) {
		t.Fatal("expected complete JSON to satisfy Web completion")
	}
	if !PrivacySettled([]byte(`{}`), nil, SettledOptions{ScanMode: ScanModeWeb}) {
		t.Fatal("expected empty JSON object to settle privacy")
	}
	if !PrivacySettled(nil, http.Header{}, SettledOptions{ScanMode: ScanModeGSA, AllowEmptyBodyWhenNoAKRepairType: true}) {
		t.Fatal("expected empty body with no AK repair type to settle in GSA mode")
	}
}
