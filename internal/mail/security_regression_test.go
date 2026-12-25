package mail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	stdmail "net/mail"
	"strings"
	"testing"
	"time"

	imap "github.com/emersion/go-imap/v2"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

func TestJunkMailboxCacheBoundedAndReusable(t *testing.T) {
	cache := &junkMailboxCache{}
	key := junkCacheKey{accountID: 42, host: "imap.mail.me.com", username: "user@icloud.com", targetAliasID: 7}
	if _, ok := cache.get(key); ok {
		t.Fatal("expected empty junk cache miss")
	}
	now := time.Now().UTC()
	cache.set(key, junkCacheEntry{
		mailboxName: "Junk",
		uidValidity: 99,
		lastUID:     1234,
		updatedAt:   now,
	})
	got, ok := cache.get(key)
	if !ok || got.mailboxName != "Junk" || got.uidValidity != 99 || got.lastUID != 1234 {
		t.Fatalf("unexpected cached junk entry: %+v ok=%v", got, ok)
	}
}

func TestParseMIMEInnerMultipartHeaderBudgetPreventsOOM(t *testing.T) {
	// Verify via streaming reader that parsing halts at the 256 KiB inner header cap instead of reading all 1 MiB.
	var oversized bytes.Buffer
	oversized.WriteString("From: sender@example.com\r\n")
	oversized.WriteString("To: alias@icloud.com\r\n")
	oversized.WriteString("Subject: Oversized inner header\r\n")
	oversized.WriteString("MIME-Version: 1.0\r\n")
	oversized.WriteString("Content-Type: multipart/mixed; boundary=\"bnd-1\"\r\n\r\n")
	oversized.WriteString("--bnd-1\r\n")
	oversized.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	for i := 0; i < 2000; i++ {
		oversized.WriteString(fmt.Sprintf("X-Pad-%04d: %s\r\n", i, strings.Repeat("A", 512)))
	}
	oversized.WriteString("\r\nhello\r\n--bnd-1--\r\n")

	cr := bytes.NewReader(oversized.Bytes())
	before := cr.Len()
	parsed, err := parseMIMEMessageReader(cr, int64(before), defaultMIMELimits(1024*1024, 1024*1024+defaultMetadataResultBytes))
	consumed := before - cr.Len()
	if err != nil {
		t.Fatalf("expected bounded truncation without hard failure, got %v", err)
	}
	if !parsed.bodyTruncated {
		t.Fatal("expected bodyTruncated=true when inner multipart header exceeds budget")
	}
	if parsed.textBody != "" {
		t.Fatalf("expected oversized inner part to be aborted before reading body, got %q", parsed.textBody)
	}
	if consumed > maxInnerPartHeaderBytes+64*1024 {
		t.Fatalf("inner multipart header consumed %d bytes, exceeded bounded budget", consumed)
	}
}

func TestDegradedParseExtractsOTPFromHTMLBody(t *testing.T) {
	archived := domain.ArchivedMessage{Subject: "您的登录验证码"}
	parsed := parsedMessage{
		htmlBody: `<p>以下是您的验证码。</p><div>839201</div>`,
	}
	if err := applyParsedArchiveResult(&archived, parsed, &MIMEParseError{Err: errors.New("mime: invalid media parameter")}); err != nil {
		t.Fatalf("degraded parse should be recoverable: %v", err)
	}
	if archived.OTP != "839201" {
		t.Fatalf("expected OTP 839201 from degraded HTML body, got %q", archived.OTP)
	}
}

func TestWebMailArchiveMissingDateDoesNotAbortBatch(t *testing.T) {
	f := NewFetcher()
	f.ArchiveTempDir = t.TempDir()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	f.now = func() time.Time { return now }

	account := domain.Account{ID: 1, Email: "owner@icloud.com", Enabled: true}
	alias := domain.Alias{ID: 10, AccountID: 1, Address: "alias@icloud.com", Enabled: true}
	remote := apple.WebMailResult{
		UIDValidity: 7,
		Messages: []apple.WebMailMessage{
			{
				UID:        101,
				LongHeader: "Delivered-To: alias@icloud.com\r\nFrom: no-reply@example.com\r\nTo: alias@icloud.com\r\nSubject: Missing date",
				TextBody:   "Your verification code is 123456",
			},
			{
				UID:        102,
				LongHeader: "Delivered-To: alias@icloud.com\r\nFrom: no-reply@example.com\r\nTo: alias@icloud.com\r\nSubject: Valid date",
				TextBody:   "Your verification code is 654321",
				ReceivedAt: now.Add(-time.Minute),
			},
		},
	}

	res, err := f.ArchiveWebMail(context.Background(), account, alias, []domain.Alias{alias}, remote)
	if err != nil {
		t.Fatalf("missing date on one message must not abort batch: %v", err)
	}
	if len(res.ArchivedMessages) != 2 {
		t.Fatalf("expected 2 archived messages, got %d", len(res.ArchivedMessages))
	}
	if res.ArchivedMessages[0].InternalDate.IsZero() {
		t.Fatal("missing date message should fallback to syncedAt")
	}
}

func TestExtractOTPSecurityAndPrecision(t *testing.T) {
	// URL numbers in subject must be masked.
	if got := ExtractOTP("See https://example.com/123456/details", "Hello world, no code here.", ""); got != "" {
		t.Fatalf("expected URL digits in subject to be masked, got %q", got)
	}
	// Order/Postal/Amount numbers without OTP keyword must not be extracted as OTP.
	if got := ExtractOTP("Invoice receipt", "Order #941050 shipped to Postal Code 941050 total $123456.", ""); got != "" {
		t.Fatalf("expected order/postal/amount numbers to be rejected, got %q", got)
	}
	// Support PIN keyword.
	if got := ExtractOTP("Security alert", "Your login PIN is 482910 for this device.", ""); got != "482910" {
		t.Fatalf("expected PIN 482910, got %q", got)
	}
	// Block boundary period before standalone code block should not break keyword association.
	html := `<p>以下是您的验证码。</p><div>839201</div><p>Postal Code 941050</p>`
	if got := ExtractOTP("通知", "", html); got != "839201" {
		t.Fatalf("expected 839201 over postal code 941050, got %q", got)
	}
	// Large UTF-8 HTML truncation must remain valid and still find trailing OTP.
	bigPrefix := strings.Repeat("中文填充内容", 20000)
	bigHTML := "<p>" + bigPrefix + "</p><p>Your verification code is 778899</p>"
	if got := ExtractOTP("验证码", "", bigHTML); got != "778899" {
		t.Fatalf("expected 778899 after UTF-8 safe tail truncation, got %q", got)
	}
}

func TestTrustedDeliveryHeaderIgnoresForgedHeadersBelowExternalReceived(t *testing.T) {
	raw := strings.Join([]string{
		"Delivered-To: real-alias@icloud.com",
		"Received: from mx.icloud.com by mail.icloud.com; Fri, 25 Dec 2026 12:00:00 +0000",
		"Received: from attacker.evil.example by mx.icloud.com; Fri, 25 Dec 2026 11:59:59 +0000",
		"Delivered-To: victim-alias@icloud.com",
		"X-Original-To: victim-alias@icloud.com",
		"X-ICLOUD-HME: m=1; a=victim-alias@icloud.com; f=owner@icloud.com",
		"From: attacker@evil.example",
		"To: victim-alias@icloud.com",
		"Subject: Forged delivery header",
		"",
		"",
	}, "\r\n")

	msg, err := stdmail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ReadMessage failed: %v", err)
	}
	trusted := trustedDeliveryHeader([]byte(raw), msg.Header)
	if vals := trusted["Delivered-To"]; len(vals) != 1 || vals[0] != "real-alias@icloud.com" {
		t.Fatalf("expected only top Delivered-To real-alias@icloud.com, got %v", vals)
	}
	if vals := trusted["X-Original-To"]; len(vals) != 0 {
		t.Fatalf("expected forged X-Original-To below external Received to be ignored, got %v", vals)
	}
	if vals := trusted[icloudHMEHeaderField]; len(vals) != 0 {
		t.Fatalf("expected forged X-ICLOUD-HME below external Received to be ignored, got %v", vals)
	}
}

func TestRedactNativeErrorDoesNotLeakViaUnwrap(t *testing.T) {
	auth := NativeIMAPAuth{
		DSID:            "1234567890",
		MMEAuthToken:    "mme-secret-token",
		ClientInfo:      "<MacBookPro18,1> <secret-client-info>",
		SessionIdentity: "sess-ident-secret-999",
	}
	imapErr := &imap.Error{
		Type: imap.StatusResponseTypeNo,
		Text: "AUTHENTICATIONFAILED for mme-secret-token <MacBookPro18,1> <secret-client-info> sess-ident-secret-999",
	}
	redacted := redactNativeError(imapErr, auth)
	if strings.Contains(redacted.Error(), "mme-secret-token") ||
		strings.Contains(redacted.Error(), "secret-client-info") ||
		strings.Contains(redacted.Error(), "sess-ident-secret-999") {
		t.Fatalf("redacted error leaked secret: %q", redacted.Error())
	}
	if errors.Unwrap(redacted) != nil {
		t.Fatal("redacted native error must not expose raw secret via errors.Unwrap")
	}
	var gotIMAP *imap.Error
	if !errors.As(redacted, &gotIMAP) {
		t.Fatal("expected errors.As(*imap.Error) to succeed with redacted copy")
	}
	if strings.Contains(gotIMAP.Text, "mme-secret-token") || strings.Contains(gotIMAP.Text, "secret-client-info") {
		t.Fatalf("errors.As(*imap.Error) leaked secret: %q", gotIMAP.Text)
	}
}

func TestFetcherProxyOwnershipAndDirectSSRFAndEgressGuard(t *testing.T) {
	f := NewFetcher()
	f.ProxyDecrypt = func(s string) (string, error) { return s, nil }
	// Cross-account proxy ownership mismatch must fail.
	_, err := f.accountSettings(domain.Account{
		ID: 10,
		Proxy: &domain.AccountProxyConfig{
			AccountID:          99,
			Enabled:            true,
			EndpointCiphertext: "http://1.2.3.4:8080",
		},
	}, f.settings())
	if err == nil || !strings.Contains(err.Error(), "ownership mismatch") {
		t.Fatalf("expected ownership mismatch error, got %v", err)
	}

	// Direct IMAP dial to loopback must be blocked by netproxy policy.
	settings := fetchSettings{timeout: time.Second}
	_, err = settings.dialContext(context.Background(), "127.0.0.1:993")
	if !errors.Is(err, netproxy.ErrBlockedAddress) {
		t.Fatalf("expected ErrBlockedAddress on loopback direct IMAP dial, got %v", err)
	}

	// Egress guard blocks connection acquisition before dialing.
	guardErr := errors.New("panic stop active")
	f.SetEgressGuard(func(ctx context.Context, accountID int64) error {
		if accountID == 77 {
			return guardErr
		}
		return nil
	})
	guarded := f.settings()
	_, err = acquireArchiveLease(context.Background(), 77, "imap.example.com:993", "imap.example.com", "u", "p", guarded)
	if !errors.Is(err, guardErr) {
		t.Fatalf("expected egress guard error, got %v", err)
	}
}
