package httpserver

import (
	"bytes"
	"strings"
	"testing"
)

func TestIssue90_AuditRedactionURLCredentialsAndSensitiveKeys(t *testing.T) {
	rawJSON := `{"proxy":"socks5h://alice:s3cr3tPass@10.0.0.5:1080","anisette":"abc","otp":"123456","credential":"xyz","oabs_cookie":"raw","note":"ok"}`
	got := redactAuditDetail(rawJSON)
	if strings.Contains(got, "alice:s3cr3tPass") || strings.Contains(got, "s3cr3tPass") {
		t.Fatalf("URL credentials leaked in JSON audit detail: %s", got)
	}
	if !strings.Contains(got, "socks5h://[REDACTED]@10.0.0.5:1080") {
		t.Fatalf("expected sanitized proxy URL host preserved, got: %s", got)
	}
	for _, secret := range []string{`"abc"`, `"123456"`, `"xyz"`, `"raw"`} {
		if strings.Contains(got, secret) {
			t.Fatalf("sensitive field value %s leaked: %s", secret, got)
		}
	}
	if !strings.Contains(got, `"note":"ok"`) {
		t.Fatalf("non-sensitive note should remain intact: %s", got)
	}

	plain := "upstream failed via http://bob:hunter2@proxy.internal:8080/path"
	gotPlain := redactAuditDetail(plain)
	if strings.Contains(gotPlain, "bob:hunter2") || strings.Contains(gotPlain, "hunter2") {
		t.Fatalf("URL credentials leaked in plain text audit detail: %s", gotPlain)
	}
	if !strings.Contains(gotPlain, "http://[REDACTED]@proxy.internal:8080/path") {
		t.Fatalf("expected host preserved in plain text audit detail, got: %s", gotPlain)
	}
}

func TestIssue90_PublicInboxCSPBlocksPlainHTTPImages(t *testing.T) {
	csp := publicInboxEmailCSP(true)
	if strings.Contains(csp, "http:") {
		t.Fatalf("publicInboxEmailCSP(true) must not allow plain http: images, got: %s", csp)
	}
	if !strings.Contains(csp, "img-src https: data: cid:") {
		t.Fatalf("unexpected img-src in publicInboxEmailCSP(true): %s", csp)
	}
	if strings.Contains(publicWebmailCSP, "http:") {
		t.Fatalf("publicWebmailCSP must not allow plain http: images, got: %s", publicWebmailCSP)
	}
}

func TestIssue90_StripHTMLInlineStyleAttrsUsesStrictAttrWhitelist(t *testing.T) {
	in := `<div style="color:red" data-evil="1" background="http://tracker.invalid/x.png"><a href="javascript:alert(1)" ping="https://evil.example">bad</a><a href="https://good.example" title="ok">good</a><img src="http://plain.example/a.png" srcset="https://evil.example/2x.png 2x"><img src="https://cdn.example/ok.png" srcset="https://evil.example/2x.png 2x" alt="pic"></div>`
	out := stripHTMLInlineStyleAttrs(in)
	for _, forbidden := range []string{"style=", "data-evil", "background=", "javascript:", "ping=", "srcset=", "http://plain.example"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("stripHTMLInlineStyleAttrs leaked forbidden token %q in output: %s", forbidden, out)
		}
	}
	if !strings.Contains(out, `href="https://good.example"`) || !strings.Contains(out, `src="https://cdn.example/ok.png"`) {
		t.Fatalf("stripHTMLInlineStyleAttrs dropped legitimate whitelisted attrs: %s", out)
	}
}

func TestIssue88_AppendOperationalFrameFormatsSSE(t *testing.T) {
	var buf bytes.Buffer
	if err := appendOperationalFrame(&buf, "cockpit_event", 42, map[string]string{"k": "v"}); err != nil {
		t.Fatalf("appendOperationalFrame failed: %v", err)
	}
	want := "id: 42\nevent: cockpit_event\ndata: {\"k\":\"v\"}\n\n"
	if buf.String() != want {
		t.Fatalf("got %q, want %q", buf.String(), want)
	}
}
