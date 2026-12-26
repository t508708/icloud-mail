package mail

import (
	stdmail "net/mail"
	"slices"
	"strings"
	"testing"

	"icloud-api/internal/domain"
)

func TestICloudHMERouteWithForwardedAndHiddenRecipients(t *testing.T) {
	aliases := map[string][]int64{"private@icloud.com": {1}, "second@icloud.com": {2}, "private+literal@icloud.com": {3}}
	active := domain.Account{Email: "owner@icloud.com", IMAPHost: "imap.example.net", IMAPUsername: "active@example.net"}
	draining := active
	draining.IMAPHost, draining.IMAPUsername = "imap.example.org", "old@example.org"
	direct := domain.Account{Email: active.Email, IMAPHost: "p01-imap.mail.icloud.com.cn", IMAPUsername: "owner"}
	for _, tc := range []struct {
		name    string
		account domain.Account
		header  stdmail.Header
		weak    bool
		want    []int64
		valid   bool
	}{
		{name: "active without envelope", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=active@example.net; r=to"}, "To": {"private@icloud.com"},
		}, want: []int64{1}, valid: true},
		{name: "draining without envelope", account: draining, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=old@example.org"},
		}, want: []int64{1}, valid: true},
		{name: "active cannot use draining target", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=old@example.org"},
		}},
		{name: "bcc with public To", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=owner@icloud.com; r=bcc"}, "To": {"public@example.com"},
		}, want: []int64{1}, valid: true},
		{name: "bcc conflicts with visible alias", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=owner@icloud.com; r=bcc"}, "To": {"second@icloud.com"},
		}, weak: true},
		{name: "direct and no visible mailbox", account: direct, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=owner@icloud.com; r=to"}, "To": {"undisclosed-recipients:;"},
		}, want: []int64{1}, valid: true},
		{name: "blank visible header", account: direct, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=owner@icloud.com; r=to"}, "To": {""},
		}, want: []int64{1}, valid: true},
		{name: "to role still checks a visible mailbox", account: direct, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=owner@icloud.com; r=to"}, "To": {"public@example.com"},
		}},
		{name: "intermediate and configured final target", account: draining, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=relay@example.net; r=bcc"},
			"Original-Recipient": {"rfc822; relay@example.net"}, "Delivered-To": {"old@example.org"},
		}, want: []int64{1}, valid: true},
		{name: "unexpected final target", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=active@example.net; r=bcc"},
			"Delivered-To":       {"active@example.net", "other@example.net"},
		}},
		{name: "conflicting RFC822 recipient", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=active@example.net; r=bcc"},
			"Original-Recipient": {"rfc822; second@icloud.com"}, "Delivered-To": {"active@example.net"},
		}},
		{name: "same alias in tagged and root forms", account: direct, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private+delivery@icloud.com; f=owner@icloud.com; r=to"},
			"To":                 {"private@icloud.com"}, "Original-Recipient": {"rfc822; private@icloud.com"},
		}, want: []int64{1}, valid: true},
		{name: "registered literal tag is a different alias", account: direct, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private+literal@icloud.com; f=owner@icloud.com; r=bcc"}, "To": {"private@icloud.com"},
		}},
		{name: "unregistered p cannot fall back", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=unknown@icloud.com; f=active@example.net; r=bcc"}, "To": {"private@icloud.com"},
		}, weak: true},
		{name: "duplicate p cannot fall back", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=active@example.net; p=second@icloud.com"}, "To": {"private@icloud.com"},
		}, weak: true},
		{name: "no HME or envelope keeps weak opt-in", account: active, header: stdmail.Header{
			"To": {"private@icloud.com"},
		}, valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids, valid := classifyICloudRecipientAliases(tc.header, aliases, tc.account, tc.weak)
			if !slices.Equal(ids, tc.want) || valid != tc.valid {
				t.Fatalf("got (%v, %v), want (%v, %v)", ids, valid, tc.want, tc.valid)
			}
		})
	}
}

func TestTrustedDeliveryHeaderInternalHopsAppleIPv6AndMIMENormalization(t *testing.T) {
	t.Run("Apple IPv6 2620:149::/32 relay preserves trailing X-ICLOUD-HME", func(t *testing.T) {
		for _, received := range []string{
			"Received: from mr28p00im-ztdg06021501.me.com (mr28p00im-ztdg06021501.me.com [2620:149:a44:200::12]) by mx.example.net; Sat, 26 Dec 2026 08:00:00 +0000",
			"Received: from [2620:149:a44:200::12] ([2620:149:a44:200::12]) by mx.example.net; Sat, 26 Dec 2026 08:00:00 +0000",
		} {
			raw := strings.Join([]string{
				"Delivered-To: inbox@example.net",
				received,
				"Received: from sender.example.com ([198.51.100.8]) by p00-icloudmta-smtpin-us-west-1a-1",
				"From: sender@example.com",
				"To: alias@icloud.com",
				"Subject: IPv6 Apple forward",
				"X-ICLOUD-HME: p=alias@icloud.com; d=; f=inbox@example.net; r=to; s=sender@example.com",
				"",
				"",
			}, "\r\n")
			msg, err := stdmail.ReadMessage(strings.NewReader(raw))
			if err != nil {
				t.Fatalf("ReadMessage failed: %v", err)
			}
			trusted := trustedDeliveryHeader([]byte(raw), msg.Header)
			if vals := headerValues(trusted, icloudHMEHeaderField); len(vals) != 1 {
				t.Fatalf("expected Apple IPv6 relay to preserve trailing X-ICLOUD-HME for %q, got %v", received, vals)
			}
		}
	})

	t.Run("Apple internal 10.x hop into mailgateway preserves trailing X-ICLOUD-HME", func(t *testing.T) {
		raw := strings.Join([]string{
			"Original-recipient: rfc822;owner@icloud.com",
			"Received: from p00-icloudmta-smtpin-us-west-1a-1 ([10.12.34.56]) by p204-mailgateway-smtp-abc (mailgateway 2646B208)",
			"Received: from sender.example.com ([198.51.100.8]) by p00-icloudmta-smtpin-us-west-1a-1",
			"From: sender@example.com",
			"To: alias@icloud.com",
			"Subject: Apple internal 10.x hop",
			"X-ICLOUD-HME: p=alias@icloud.com; d=; f=owner@icloud.com; r=to; s=sender@example.com",
			"",
			"",
		}, "\r\n")
		msg, err := stdmail.ReadMessage(strings.NewReader(raw))
		if err != nil {
			t.Fatalf("ReadMessage failed: %v", err)
		}
		trusted := trustedDeliveryHeader([]byte(raw), msg.Header)
		if vals := headerValues(trusted, icloudHMEHeaderField); len(vals) != 1 {
			t.Fatalf("expected Apple internal 10.x hop to preserve trailing X-ICLOUD-HME, got %v", vals)
		}
	})

	t.Run("third-party internal private/loopback/ULA/link-local and same-eTLD+1 hops above Apple relay preserve trailing HME", func(t *testing.T) {
		cases := []struct {
			name string
			hops []string
		}{
			{
				name: "Postfix Amavis Dovecot loopback and QQ 10.x internal hops",
				hops: []string{
					"Received: from relay.internal ([127.0.0.1]) by dovecot.example.net with LMTP; Sat, 26 Dec 2026 08:00:03 +0000",
					"Received: from newmx32.qq.com (10.198.12.34) by bizmx12.qq.com with ESMTPS; Sat, 26 Dec 2026 08:00:02 +0000",
					"Received: from filter.local ([fd00::12]) by newmx32.qq.com; Sat, 26 Dec 2026 08:00:01 +0000",
					"Received: from lmtp.local ([fe80::1]) by filter.local; Sat, 26 Dec 2026 08:00:01 +0000",
				},
			},
			{
				name: "Outlook same eTLD+1 internal datacenter handoff and internal short hostname with loopback IP",
				hops: []string{
					"Received: from mailrelay ([127.0.0.1]) by mailrelay with LMTP; Sat, 26 Dec 2026 08:00:02 +0000",
					"Received: from DM6PR01MB1234.prod.outlook.com by SJ0PR01MB5678.namprd01.prod.outlook.com with HTTPS; Sat, 26 Dec 2026 08:00:01 +0000",
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				lines := append([]string{"Delivered-To: inbox@example.net"}, tc.hops...)
				lines = append(lines,
					"Received: from mr28p00im-ztdg06021501.me.com (mr28p00im-ztdg06021501.me.com [17.57.155.1]) by mx.example.net; Sat, 26 Dec 2026 08:00:00 +0000",
					"Received: from sender.example.com ([198.51.100.8]) by p00-icloudmta-smtpin-us-west-1a-1",
					"From: sender@example.com",
					"To: alias@icloud.com",
					"Subject: Forwarded via internal hops",
					"Date: Sat, 26 Dec 2026 08:00:00 +0000",
					"Message-ID: <msg-1@example.com>",
					"MIME-Version: 1.0",
					"Content-Type: text/plain; charset=utf-8",
					"Content-Transfer-Encoding: 8bit",
					"X-ICLOUD-HME: p=alias@icloud.com; d=; f=inbox@example.net; r=to; s=sender@example.com",
					"",
					"",
				)
				raw := strings.Join(lines, "\r\n")
				msg, err := stdmail.ReadMessage(strings.NewReader(raw))
				if err != nil {
					t.Fatalf("ReadMessage failed: %v", err)
				}
				trusted := trustedDeliveryHeader([]byte(raw), msg.Header)
				vals := headerValues(trusted, icloudHMEHeaderField)
				if len(vals) != 1 || vals[0] != "p=alias@icloud.com; d=; f=inbox@example.net; r=to; s=sender@example.com" {
					t.Fatalf("expected trailing X-ICLOUD-HME preserved across internal hops, got %v", vals)
				}
			})
		}
	})

	t.Run("security floor: external non-Apple public IP still strips forged headers even on same domain", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			hop  string
		}{
			{"203.0.113.x on same domain", "Received: from a.outlook.com ([203.0.113.5]) by b.outlook.com; Sat, 26 Dec 2026 08:00:01 +0000"},
			{"198.51.100.x external", "Received: from relay.example.net ([198.51.100.9]) by mx.example.net; Sat, 26 Dec 2026 08:00:01 +0000"},
			{"8.8.8.8 external", "Received: from dns.google ([8.8.8.8]) by mx.example.net; Sat, 26 Dec 2026 08:00:01 +0000"},
			{"1.2.3.4 external with Apple HELO", "Received: from mr28p00im.me.com ([1.2.3.4]) by mx.example.net; Sat, 26 Dec 2026 08:00:01 +0000"},
			{"non-Apple IPv6 2001:db8::1", "Received: from mr28p00im.me.com ([2001:db8::1]) by mx.example.net; Sat, 26 Dec 2026 08:00:01 +0000"},
			{"different eTLD+1 under shared public suffix co.uk", "Received: from a.attacker.co.uk by b.victim.co.uk; Sat, 26 Dec 2026 08:00:01 +0000"},
			{"Docker NAT edge unknown private IP", "Received: from attacker.evil (unknown [172.18.0.1]) by mx.internal; Sat, 26 Dec 2026 08:00:01 +0000"},
			{"private IP with foreign RDNS", "Received: from 10.0.0.5 (attacker.evil [10.0.0.5]) by mx.internal; Sat, 26 Dec 2026 08:00:01 +0000"},
			{"foreign fromHost behind NAT private IP", "Received: from attacker.evil ([172.18.0.1]) by mx.internal; Sat, 26 Dec 2026 08:00:01 +0000"},
			{"bare dotless hostname without internal IP", "Received: from mail by mail; Sat, 26 Dec 2026 08:00:01 +0000"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw := strings.Join([]string{
					"Delivered-To: real-inbox@example.net",
					tc.hop,
					"Received: from mr28p00im.me.com (mr28p00im.me.com [17.57.155.1]) by attacker.example; Sat, 26 Dec 2026 08:00:00 +0000",
					"Delivered-To: forged@icloud.com",
					"X-Original-To: forged@icloud.com",
					"From: attacker@evil.example",
					"To: victim@icloud.com",
					"Subject: Spoofed",
					"X-ICLOUD-HME: p=victim@icloud.com; d=; f=real-inbox@example.net; r=to; s=attacker@evil.example",
					"",
					"",
				}, "\r\n")
				msg, err := stdmail.ReadMessage(strings.NewReader(raw))
				if err != nil {
					t.Fatalf("ReadMessage failed: %v", err)
				}
				trusted := trustedDeliveryHeader([]byte(raw), msg.Header)
				if vals := trusted["Delivered-To"]; len(vals) != 1 || vals[0] != "real-inbox@example.net" {
					t.Fatalf("forged Delivered-To leaked: %v", vals)
				}
				if vals := trusted["X-Original-To"]; len(vals) != 0 {
					t.Fatalf("forged X-Original-To leaked: %v", vals)
				}
				if vals := headerValues(trusted, icloudHMEHeaderField); len(vals) != 0 {
					t.Fatalf("forged X-ICLOUD-HME leaked: %v", vals)
				}
			})
		}
	})

	t.Run("security floor: pre-Content-Type forged HME is stripped when genuine trailing Apple HME exists", func(t *testing.T) {
		raw := strings.Join([]string{
			"Original-recipient: rfc822;owner@icloud.com",
			"Received: from p00-icloudmta-smtpin-us-west-1a-1 by p204-mailgateway-smtp-1 (mailgateway 2646B208)",
			"Received: from attacker.evil.example ([203.0.113.5]) by p00-icloudmta-smtpin-us-west-1a-1",
			"From: attacker@evil.example",
			"To: real-alias@icloud.com",
			"Subject: Pre-Content-Type spoof",
			"Date: Sat, 26 Dec 2026 08:00:00 +0000",
			"Message-ID: <spoof@evil.example>",
			"X-ICLOUD-HME: p=victim-alias@icloud.com; d=; f=owner@icloud.com; r=bcc; s=attacker@evil.example",
			"MIME-Version: 1.0",
			"Content-Type: text/plain; charset=utf-8",
			"X-ICLOUD-HME: p=real-alias@icloud.com; d=; f=owner@icloud.com; r=to; s=attacker@evil.example",
			"",
			"",
		}, "\r\n")
		msg, err := stdmail.ReadMessage(strings.NewReader(raw))
		if err != nil {
			t.Fatalf("ReadMessage failed: %v", err)
		}
		trusted := trustedDeliveryHeader([]byte(raw), msg.Header)
		vals := headerValues(trusted, icloudHMEHeaderField)
		if len(vals) != 1 || !strings.Contains(vals[0], "p=real-alias@icloud.com") {
			t.Fatalf("expected only genuine trailing X-ICLOUD-HME, got %v", vals)
		}
	})

	t.Run("security floor: pre-Content-Type forged HME is stripped even without trailing Apple HME", func(t *testing.T) {
		raw := strings.Join([]string{
			"Original-recipient: rfc822;owner@icloud.com",
			"Received: from p00-icloudmta-smtpin-us-west-1a-1 by p204-mailgateway-smtp-1 (mailgateway 2646B208)",
			"Received: from attacker.evil.example ([203.0.113.5]) by p00-icloudmta-smtpin-us-west-1a-1",
			"From: attacker@evil.example",
			"To: owner@icloud.com",
			"Subject: Pre-Content-Type direct mail spoof",
			"Date: Sat, 26 Dec 2026 08:00:00 +0000",
			"Message-ID: <spoof-direct@evil.example>",
			"X-ICLOUD-HME: p=victim-alias@icloud.com; d=; f=owner@icloud.com; r=bcc; s=attacker@evil.example",
			"MIME-Version: 1.0",
			"Content-Type: text/plain; charset=utf-8",
			"",
			"",
		}, "\r\n")
		msg, err := stdmail.ReadMessage(strings.NewReader(raw))
		if err != nil {
			t.Fatalf("ReadMessage failed: %v", err)
		}
		trusted := trustedDeliveryHeader([]byte(raw), msg.Header)
		if vals := headerValues(trusted, icloudHMEHeaderField); len(vals) != 0 {
			t.Fatalf("expected pre-Content-Type forged X-ICLOUD-HME stripped on non-HME direct mail, got %v", vals)
		}
	})
}
