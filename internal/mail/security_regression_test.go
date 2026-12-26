package mail

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	stdmail "net/mail"
	"strings"
	"testing"
	"time"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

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
	if vals := headerValues(trusted, icloudHMEHeaderField); len(vals) != 0 {
		t.Fatalf("expected forged X-ICLOUD-HME below external Received to be ignored, got %v", vals)
	}
}

func TestTrustedDeliveryHeaderPreservesAppleTrailingHMEAndBlocksSpoofing(t *testing.T) {
	t.Run("real Apple iCloud direct HME header order", func(t *testing.T) {
		raw := strings.Join([]string{
			"Original-recipient: rfc822;owner@icloud.com",
			"Received: from p00-icloudmta-smtpin-us-west-1a-60-percent-30 by p204-mailgateway-smtp-684cf676db-ppm7q (mailgateway 2646B208)",
			" with ESMTPS id 0123456789 for <owner@icloud.com>; Sat, 26 Dec 2026 08:00:00 +0000",
			"Received: from o44.ptr7625.openai.com (o44.ptr7625.openai.com [134.128.94.71])",
			" by p00-icloudmta-smtpin-us-west-1a-60-percent-30 with ESMTPS; Sat, 26 Dec 2026 07:59:59 +0000",
			"Received: from MjAyMTY3MDY (unknown)",
			" by recvd-58fb5c4666-ghl9w with SMTP; Sat, 26 Dec 2026 07:59:58 +0000",
			"Date: Sat, 26 Dec 2026 07:59:58 +0000",
			"From: noreply@tm.openai.com",
			"Subject: Your ChatGPT code is 482910",
			"To: prop.shader.95@icloud.com",
			"X-ICLOUD-HME: p=prop.shader.95@icloud.com; d=; f=owner@icloud.com; r=to; s=noreply@tm.openai.com",
			"",
			"",
		}, "\r\n")

		msg, err := stdmail.ReadMessage(strings.NewReader(raw))
		if err != nil {
			t.Fatalf("ReadMessage failed: %v", err)
		}
		trusted := trustedDeliveryHeader([]byte(raw), msg.Header)
		if vals := headerValues(trusted, icloudHMEHeaderField); len(vals) != 1 || !strings.Contains(vals[0], "p=prop.shader.95@icloud.com") {
			t.Fatalf("expected trailing Apple X-ICLOUD-HME to be preserved, got %v", vals)
		}
		account := domain.Account{
			ID:          12,
			Email:       "owner@icloud.com",
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeNative,
			Enabled:     true,
		}
		aliases := map[string][]int64{"prop.shader.95@icloud.com": {9153}}
		ids, determinate := classifyArchiveRecipientAliases(trusted, aliases, account, false)
		if !determinate || len(ids) != 1 || ids[0] != 9153 {
			t.Fatalf("expected alias 9153 with determinate=true, got ids=%v determinate=%v", ids, determinate)
		}
	})

	t.Run("mid-header forged HME stripped while trailing Apple HME preserved", func(t *testing.T) {
		raw := strings.Join([]string{
			"Original-recipient: rfc822;owner@icloud.com",
			"Received: from p00-icloudmta-smtpin-us-east-1a-100-percent-1 by p204-mailgateway-smtp-abc (mailgateway 2646B208)",
			"Received: from attacker.evil.example ([203.0.113.5]) by p00-icloudmta-smtpin-us-east-1a-100-percent-1",
			"X-ICLOUD-HME: p=victim@icloud.com; d=; f=owner@icloud.com; r=to; s=attacker@evil.example",
			"Delivered-To: victim@icloud.com",
			"From: attacker@evil.example",
			"To: real-alias@icloud.com",
			"Subject: Test",
			"X-ICLOUD-HME: p=real-alias@icloud.com; d=; f=owner@icloud.com; r=to; s=attacker@evil.example",
			"",
			"",
		}, "\r\n")

		msg, err := stdmail.ReadMessage(strings.NewReader(raw))
		if err != nil {
			t.Fatalf("ReadMessage failed: %v", err)
		}
		trusted := trustedDeliveryHeader([]byte(raw), msg.Header)
		if vals := trusted["Delivered-To"]; len(vals) != 0 {
			t.Fatalf("expected forged Delivered-To to be stripped, got %v", vals)
		}
		vals := headerValues(trusted, icloudHMEHeaderField)
		if len(vals) != 1 || !strings.Contains(vals[0], "p=real-alias@icloud.com") {
			t.Fatalf("expected only trailing real X-ICLOUD-HME, got %v", vals)
		}
	})

	t.Run("trailing forged HME without Apple relay is stripped", func(t *testing.T) {
		raw := strings.Join([]string{
			"Delivered-To: inbox@example.net",
			"Received: from attacker.evil.example ([203.0.113.9]) by mx.example.net; Sat, 26 Dec 2026 08:00:00 +0000",
			"From: attacker@evil.example",
			"To: victim@icloud.com",
			"Subject: Spoofed trailing HME",
			"X-ICLOUD-HME: p=victim@icloud.com; d=; f=inbox@example.net; r=to; s=attacker@evil.example",
			"",
			"",
		}, "\r\n")

		msg, err := stdmail.ReadMessage(strings.NewReader(raw))
		if err != nil {
			t.Fatalf("ReadMessage failed: %v", err)
		}
		trusted := trustedDeliveryHeader([]byte(raw), msg.Header)
		if vals := headerValues(trusted, icloudHMEHeaderField); len(vals) != 0 {
			t.Fatalf("expected trailing forged X-ICLOUD-HME without Apple relay to be stripped, got %v", vals)
		}
	})

	t.Run("spoofed lower Apple Received below external hop is rejected", func(t *testing.T) {
		raw := strings.Join([]string{
			"Delivered-To: inbox@example.net",
			"Received: from attacker.evil.example ([203.0.113.9]) by mx.example.net; Sat, 26 Dec 2026 08:00:01 +0000",
			"Received: from outbound.mail.icloud.com by relay.attacker.example; Sat, 26 Dec 2026 08:00:00 +0000",
			"From: attacker@evil.example",
			"To: victim@icloud.com",
			"Subject: Spoofed lower Apple Received",
			"X-ICLOUD-HME: p=victim@icloud.com; d=; f=inbox@example.net; r=to; s=attacker@evil.example",
			"",
			"",
		}, "\r\n")

		msg, err := stdmail.ReadMessage(strings.NewReader(raw))
		if err != nil {
			t.Fatalf("ReadMessage failed: %v", err)
		}
		trusted := trustedDeliveryHeader([]byte(raw), msg.Header)
		if vals := headerValues(trusted, icloudHMEHeaderField); len(vals) != 0 {
			t.Fatalf("expected trailing HME without top-level Apple Received to be stripped, got %v", vals)
		}
	})

	t.Run("HELO spoofing, comment by-keyword spoofing, bare IPv6, and fake pod substrings are blocked", func(t *testing.T) {
		cases := []struct {
			name     string
			received string
		}{
			{
				name:     "EHLO mail.icloud.com with external RDNS/IP",
				received: "Received: from mail.icloud.com (attacker.evil [203.0.113.5]) by mx.example.net; Sat, 26 Dec 2026 08:00:00 +0000",
			},
			{
				name:     "EHLO localhost with public IP",
				received: "Received: from localhost ([203.0.113.5]) by mx.example.net; Sat, 26 Dec 2026 08:00:00 +0000",
			},
			{
				name:     "EHLO p00-icloudmta-1 with public IP",
				received: "Received: from p00-icloudmta-1 ([203.0.113.5]) by mx.example.net; Sat, 26 Dec 2026 08:00:00 +0000",
			},
			{
				name:     "comment containing by p00-icloudmta-1",
				received: "Received: from box (helo by p00-icloudmta-1 [203.0.113.5]) by mx.example.net; Sat, 26 Dec 2026 08:00:00 +0000",
			},
			{
				name:     "bare IPv6 without brackets",
				received: "Received: from 2001:db8::1 (2001:db8::1) by mx.example.net; Sat, 26 Dec 2026 08:00:00 +0000",
			},
			{
				name:     "fake substring fake-icloudmta-1",
				received: "Received: from fake-icloudmta-1 by mx.example.net; Sat, 26 Dec 2026 08:00:00 +0000",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				raw := strings.Join([]string{
					"Delivered-To: real@icloud.com",
					tc.received,
					"Delivered-To: forged@icloud.com",
					"From: attacker@evil.example",
					"To: victim@icloud.com",
					"Subject: Spoof test",
					"X-ICLOUD-HME: p=victim@icloud.com; d=; f=real@icloud.com; r=to; s=attacker@evil.example",
					"",
					"",
				}, "\r\n")
				msg, err := stdmail.ReadMessage(strings.NewReader(raw))
				if err != nil {
					t.Fatalf("ReadMessage failed: %v", err)
				}
				trusted := trustedDeliveryHeader([]byte(raw), msg.Header)
				if vals := trusted["Delivered-To"]; len(vals) != 1 || vals[0] != "real@icloud.com" {
					t.Fatalf("forged Delivered-To bypassed guard: %v", vals)
				}
				if vals := headerValues(trusted, icloudHMEHeaderField); len(vals) != 0 {
					t.Fatalf("forged trailing X-ICLOUD-HME bypassed guard: %v", vals)
				}
			})
		}
	})

	t.Run("tab-separated Apple Received is recognized and no-Received keeps strict trailing boundary", func(t *testing.T) {
		tabRaw := strings.Join([]string{
			"Original-recipient: rfc822;owner@icloud.com",
			"Received:\tfrom\tp00-icloudmta-smtpin-us-west-1a-1\tby\tp204-mailgateway-smtp-1 (mailgateway 2646B208)",
			"Received: from sender.example.com ([198.51.100.8]) by p00-icloudmta-smtpin-us-west-1a-1",
			"From: sender@example.com",
			"To: alias@icloud.com",
			"Subject: Tab Received",
			"X-ICLOUD-HME: p=alias@icloud.com; d=; f=owner@icloud.com; r=to; s=sender@example.com",
			"",
			"",
		}, "\r\n")
		msg, err := stdmail.ReadMessage(strings.NewReader(tabRaw))
		if err != nil {
			t.Fatalf("ReadMessage failed: %v", err)
		}
		trusted := trustedDeliveryHeader([]byte(tabRaw), msg.Header)
		if vals := headerValues(trusted, icloudHMEHeaderField); len(vals) != 1 {
			t.Fatalf("expected tab-separated Apple Received to preserve trailing HME, got %v", vals)
		}

		noRcvForged := strings.Join([]string{
			"Delivered-To: real@icloud.com",
			"From: attacker@evil.example",
			"Subject: Forged without Received",
			"X-ICLOUD-HME: p=victim@icloud.com; d=; f=real@icloud.com; r=to; s=attacker@evil.example",
			"",
			"",
		}, "\r\n")
		msg2, err := stdmail.ReadMessage(strings.NewReader(noRcvForged))
		if err != nil {
			t.Fatalf("ReadMessage failed: %v", err)
		}
		trusted2 := trustedDeliveryHeader([]byte(noRcvForged), msg2.Header)
		if vals := headerValues(trusted2, icloudHMEHeaderField); len(vals) != 0 {
			t.Fatalf("expected forged trailing HME without Received when top Delivered-To exists to be stripped, got %v", vals)
		}
	})

	t.Run("single-hop Apple forward to third-party mailbox works in strict mode", func(t *testing.T) {
		raw := strings.Join([]string{
			"Delivered-To: inbox@example.net",
			"Received: by mx.example.net with LMTP; Sat, 26 Dec 2026 08:00:01 +0000",
			"Received: from outbound.mail.icloud.com (outbound.mail.icloud.com [17.57.155.1]) by mx.example.net; Sat, 26 Dec 2026 08:00:00 +0000",
			"Received: from o44.ptr7625.openai.com by p00-icloudmta-smtpin-us-west-1a-100-percent-1",
			"From: sender@openai.com",
			"To: alias@icloud.com",
			"Subject: Single-hop Apple forward",
			"X-ICLOUD-HME: p=alias@icloud.com; d=; f=inbox@example.net; r=to; s=sender@openai.com",
			"X-Spam-Status: No",
			"",
			"",
		}, "\r\n")

		msg, err := stdmail.ReadMessage(strings.NewReader(raw))
		if err != nil {
			t.Fatalf("ReadMessage failed: %v", err)
		}
		trusted := trustedDeliveryHeader([]byte(raw), msg.Header)
		if vals := headerValues(trusted, icloudHMEHeaderField); len(vals) != 1 {
			t.Fatalf("expected single-hop Apple forwarded trailing X-ICLOUD-HME to be preserved, got %v", vals)
		}
	})

	t.Run("webmail archive preserves trailing Apple X-ICLOUD-HME", func(t *testing.T) {
		f := NewFetcher()
		f.ArchiveTempDir = t.TempDir()
		now := time.Date(2026, 12, 26, 8, 5, 0, 0, time.UTC)
		account := domain.Account{ID: 12, Email: "owner@icloud.com", MailboxType: domain.MailboxTypeICloud, ReceiveMode: domain.ReceiveModeNative, Enabled: true}
		alias := domain.Alias{ID: 9153, AccountID: 12, Address: "prop.shader.95@icloud.com", Enabled: true}
		longHeader := strings.Join([]string{
			"Original-recipient: rfc822;owner@icloud.com",
			"Received: from p00-icloudmta-smtpin-us-west-2a-100-percent-25 by p204-mailgateway-smtp-684cf676db-n2xkc (mailgateway 2646B208)",
			"Received: from v5104.v5375b7fa.use4.send.mailgun.net (v5104.v5375b7fa.use4.send.mailgun.net [159.112.244.104])",
			"Date: Sat, 26 Dec 2026 08:00:00 +0000",
			"From: no-reply@example.com",
			"Subject: Verification code",
			"To: prop.shader.95@icloud.com",
			"X-ICLOUD-HME: p=prop.shader.95@icloud.com; d=; f=owner@icloud.com; r=to; s=no-reply@example.com",
		}, "\r\n")
		res, err := f.ArchiveWebMail(context.Background(), account, alias, []domain.Alias{alias}, apple.WebMailResult{
			UIDValidity: 1,
			Messages: []apple.WebMailMessage{{
				UID:        7605,
				LongHeader: longHeader,
				TextBody:   "Your verification code is 654321",
				ReceivedAt: now,
			}},
		})
		if err != nil {
			t.Fatalf("ArchiveWebMail failed: %v", err)
		}
		if len(res.ArchivedMessages) != 1 || res.ArchivedMessages[0].OTP != "654321" {
			t.Fatalf("expected 1 archived message with OTP 654321, got %+v", res.ArchivedMessages)
		}
	})
}

func TestClassifyCandidateFromHeaderSkipsIndeterminateMessageWithoutStallingBatch(t *testing.T) {
	account := domain.Account{
		ID:          12,
		Email:       "owner@icloud.com",
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeNative,
		Enabled:     true,
	}
	aliases := map[string][]int64{
		"alias-a@icloud.com": {101},
		"alias-b@icloud.com": {102},
	}
	// Poison message: conflicting aliases between X-ICLOUD-HME and visible To.
	raw := strings.Join([]string{
		"Original-recipient: rfc822;owner@icloud.com",
		"Received: from p00-icloudmta-smtpin-us-west-1a-100-percent-1 by p204-mailgateway-smtp-1 (mailgateway 2646B208)",
		"Received: from mail.spammer.example by p00-icloudmta-smtpin-us-west-1a-100-percent-1",
		"From: spam@spammer.example",
		"To: alias-a@icloud.com, alias-b@icloud.com",
		"Subject: Conflicting aliases",
		"X-ICLOUD-HME: p=alias-a@icloud.com; d=; f=owner@icloud.com; r=to; s=spam@spammer.example",
		"",
		"",
	}, "\r\n")

	_, include, err := classifyCandidateFromHeader(
		archiveCandidate{uid: 7600},
		[]byte(raw),
		aliases,
		account,
		fetchSettings{},
	)
	if err != nil {
		t.Fatalf("indeterminate poison message must be skipped without returning batch error, got %v", err)
	}
	if include {
		t.Fatal("indeterminate poison message must not be included for archival")
	}

	// Malformed header syntax must also skip rather than permanently stall the account.
	_, include, err = classifyCandidateFromHeader(
		archiveCandidate{uid: 7601},
		[]byte("NotAValidHeaderWithoutColon\r\n\r\n"),
		aliases,
		account,
		fetchSettings{},
	)
	if err != nil || include {
		t.Fatalf("malformed header must be skipped safely, got include=%v err=%v", include, err)
	}
}

func TestFetchCandidateHeadersFailsOnOmittedBodySection(t *testing.T) {
	conn, peer := net.Pipe()
	_ = peer.SetDeadline(time.Now().Add(4 * time.Second))
	client := imapclient.New(conn, nil)
	defer client.Close()
	defer peer.Close()

	go func() {
		defer peer.Close()
		_, _ = fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		r := bufio.NewReader(peer)
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		tag, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		// Server returns UID without any BODY[HEADER] literal.
		_, _ = fmt.Fprintf(peer, "* 1 FETCH (UID 42 RFC822.SIZE 100)\r\n%s OK fetch done\r\n", tag)
	}()

	account := domain.Account{ID: 12, Email: "owner@icloud.com", MailboxType: domain.MailboxTypeICloud, Enabled: true}
	_, err := fetchArchiveCandidateHeaders(client, []uint32{42}, map[string][]int64{"a@icloud.com": {1}}, account, NewFetcher().settings())
	if err == nil || !strings.Contains(err.Error(), "omitted header literal") {
		t.Fatalf("expected omitted header literal error instead of silent cursor advance, got %v", err)
	}
}

func TestFetchMinimalCandidateHeaderFailsOnOmittedUIDOrBody(t *testing.T) {
	conn, peer := net.Pipe()
	_ = peer.SetDeadline(time.Now().Add(4 * time.Second))
	client := imapclient.New(conn, nil)
	defer client.Close()
	defer peer.Close()

	go func() {
		defer peer.Close()
		_, _ = fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		r := bufio.NewReader(peer)
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		tag, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		// Server replies OK without returning requested UID 77.
		_, _ = fmt.Fprintf(peer, "%s OK fetch empty\r\n", tag)
	}()

	_, err := fetchMinimalCandidateHeader(client, 77, 1024)
	if err == nil || !strings.Contains(err.Error(), "omitted header literal") {
		t.Fatalf("expected omitted header literal error from fetchMinimalCandidateHeader, got %v", err)
	}
}

func TestFetchCandidateHeadersRejectsMismatchedBodySection(t *testing.T) {
	cases := []struct {
		name     string
		response string
	}{
		{
			name:     "body_text_instead_of_header",
			response: "* 1 FETCH (UID 42 RFC822.SIZE 100 BODY[TEXT] {12}\r\nhello world\n)\r\n",
		},
		{
			name:     "incomplete_header_fields_subset",
			response: "* 1 FETCH (UID 42 RFC822.SIZE 100 BODY[HEADER.FIELDS (Subject)]<0> {18}\r\nSubject: only-one\r\n)\r\n",
		},
		{
			name:     "non_zero_partial_offset",
			response: "* 1 FETCH (UID 42 RFC822.SIZE 100 BODY[HEADER]<10> {18}\r\nSubject: offset10\r\n)\r\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, peer := net.Pipe()
			_ = peer.SetDeadline(time.Now().Add(4 * time.Second))
			client := imapclient.New(conn, nil)
			defer client.Close()
			defer peer.Close()

			go func() {
				defer peer.Close()
				_, _ = fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
				r := bufio.NewReader(peer)
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				tag, _, _ := strings.Cut(strings.TrimSpace(line), " ")
				_, _ = fmt.Fprintf(peer, "%s%s OK fetch done\r\n", tc.response, tag)
			}()

			account := domain.Account{ID: 12, Email: "owner@icloud.com", MailboxType: domain.MailboxTypeICloud, Enabled: true}
			_, err := fetchArchiveCandidateHeaders(client, []uint32{42}, map[string][]int64{"a@icloud.com": {1}}, account, NewFetcher().settings())
			if err == nil || !strings.Contains(err.Error(), "omitted header literal") {
				t.Fatalf("case %s: expected mismatched section to fail with omitted header literal, got %v", tc.name, err)
			}
		})
	}
}

func TestFetchMinimalCandidateHeaderPrioritizesIMAPErrorOverExceeded(t *testing.T) {
	conn, peer := net.Pipe()
	_ = peer.SetDeadline(time.Now().Add(4 * time.Second))
	client := imapclient.New(conn, nil)
	defer client.Close()
	defer peer.Close()

	oversized := "Subject: " + strings.Repeat("A", (256<<10)+64) + "\r\n\r\n"
	go func() {
		defer peer.Close()
		_, _ = fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		r := bufio.NewReader(peer)
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		tag, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		_, _ = fmt.Fprintf(peer, "* 1 FETCH (UID 88 BODY[HEADER] {%d}\r\n%s)\r\n%s NO temporary backend error\r\n", len(oversized), oversized, tag)
	}()

	_, err := fetchMinimalCandidateHeader(client, 88, 1024)
	if err == nil {
		t.Fatal("expected IMAP NO error to be returned")
	}
	if errors.Is(err, errMinimalHeaderExceeded) {
		t.Fatalf("must not mask IMAP NO error as errMinimalHeaderExceeded, got %v", err)
	}
	var imapErr *imap.Error
	if !errors.As(err, &imapErr) || imapErr.Type != imap.StatusResponseTypeNo {
		t.Fatalf("expected *imap.Error NO, got %T %v", err, err)
	}
}

func TestFetchMinimalCandidateHeaderRequestsWeakRecipientHeadersForConflictCheck(t *testing.T) {
	conn, peer := net.Pipe()
	_ = peer.SetDeadline(time.Now().Add(4 * time.Second))
	client := imapclient.New(conn, nil)
	defer client.Close()
	defer peer.Close()

	oversized := "Subject: " + strings.Repeat("B", (256<<10)+32) + "\r\n\r\n"
	cmdCh := make(chan string, 1)
	go func() {
		defer peer.Close()
		_, _ = fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		r := bufio.NewReader(peer)
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		cmdCh <- line
		tag, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		_, _ = fmt.Fprintf(peer, "* 1 FETCH (UID 89 BODY[HEADER] {%d}\r\n%s)\r\n%s OK fetch done\r\n", len(oversized), oversized, tag)
	}()

	_, err := fetchMinimalCandidateHeader(client, 89, 1024)
	if !errors.Is(err, errMinimalHeaderExceeded) {
		t.Fatalf("expected errMinimalHeaderExceeded on OK oversized response, got %v", err)
	}
	cmd := strings.ToLower(<-cmdCh)
	for _, want := range []string{"received", "x-icloud-hme", "cc", "apparently-to", "resent-to", "resent-cc"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("expected minimal header fetch command to include %q for conflict checks, got %s", want, cmd)
		}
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
