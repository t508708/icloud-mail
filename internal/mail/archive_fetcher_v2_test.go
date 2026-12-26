package mail

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

func TestArchiveCursorReset(t *testing.T) {
	state := &domain.IMAPSyncState{AccountID: 1, UIDValidity: 8, LastUID: 100}
	for _, tc := range []struct {
		next, validity uint32
		reset, rewind  bool
	}{
		{1, 8, true, true},
		{80, 8, true, true},
		{100, 8, true, true},
		{101, 8, false, false},
		{102, 8, false, false},
		{80, 9, true, false},
	} {
		reset, rewind := archiveCursorReset(state, 1, tc.validity, tc.next-1)
		if reset != tc.reset || rewind != tc.rewind {
			t.Errorf("UIDNEXT=%d UIDVALIDITY=%d: reset=%t rewind=%t", tc.next, tc.validity, reset, rewind)
		}
	}
}

func TestArchiveSequenceLowerBoundAfterAppend(t *testing.T) {
	for _, tc := range []struct {
		uids        []uint32
		last, upper uint32
		want        uint64
	}{
		{[]uint32{1, 5, 31, 38, 41, 42}, 10, 40, 3},
		{[]uint32{2, 6, 40, 50, 60, 70, 80}, 10, 40, 3},
		{[]uint32{2, 6, 41, 42}, 10, 40, 5},
		{[]uint32{41}, 0, 40, 2},
		{[]uint32{1, 2, 3}, 1, 3, 2},
		{nil, 0, 1, 1},
	} {
		got, err := archiveSequenceLowerBound(uint32(len(tc.uids)), tc.last, tc.upper, func(seq uint64) (uint32, error) {
			return tc.uids[seq-1], nil
		})
		if err != nil || got != tc.want {
			t.Errorf("UIDs=%v got %d, %v; want %d", tc.uids, got, err, tc.want)
		}
	}
	failure := errors.New("unstable mailbox")
	if _, err := archiveSequenceLowerBound(2, 1, 4, func(uint64) (uint32, error) { return 0, failure }); !errors.Is(err, failure) {
		t.Fatalf("lost probe error: %v", err)
	}
}

func allowLoopbackForTest(t *testing.T) {
	t.Helper()
	prev := netproxy.DefaultPolicy()
	allowed := prev
	allowed.Allow = append(append([]netip.Prefix(nil), prev.Allow...), netip.MustParsePrefix("127.0.0.1/32"))
	netproxy.SetDefaultPolicy(allowed)
	t.Cleanup(func() {
		netproxy.SetDefaultPolicy(prev)
	})
}

func TestArchiveTLSHandshakeTimeout(t *testing.T) {
	allowLoopbackForTest(t)
	t.Setenv(netproxy.EnvAppleTLSProfile, string(netproxy.AppleTLSProfileSafari))
	for _, tc := range []struct {
		host   string
		parent time.Duration
		dials  int
	}{
		{"p209-imap.mail.icloud.com.cn", 3 * time.Second, 2},
		{"imap.mail.icloud.com.cn", 20 * time.Millisecond, 1},
		{"imap.mail.icloud.com", 3 * time.Second, 1},
		{"imap.example.com", 3 * time.Second, 1},
	} {
		t.Run(tc.host, func(t *testing.T) {
			// The TCP backlog accepts the dial but never sends a TLS response.
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			ctx, cancel := context.WithTimeout(context.Background(), tc.parent)
			defer cancel()
			settings := fetchSettings{timeout: 100 * time.Millisecond, pool: &connectionPool{}}
			_, err = dialArchiveTLS(ctx, ln.Addr().String(), tc.host, settings)
			if !errors.Is(err, context.DeadlineExceeded) || int(settings.pool.metrics.FreshDials) != tc.dials {
				t.Fatalf("dials=%d want %d, err=%v", settings.pool.metrics.FreshDials, tc.dials, err)
			}
		})
	}
}

func TestDialArchiveIMAP_UsesUTLSForAppleHostsOnly(t *testing.T) {
	allowLoopbackForTest(t)
	t.Setenv(netproxy.EnvAppleTLSProfile, string(netproxy.AppleTLSProfileSafari))
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "IMAP Test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "imap.mail.me.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"imap.mail.me.com", "imap.example.com"},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}

	probe := func(serverName string) (*tls.ClientHelloInfo, error) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		var got *tls.ClientHelloInfo
		done := make(chan struct{})
		go func() {
			defer close(done)
			serverRaw, err := ln.Accept()
			if err != nil {
				return
			}
			defer serverRaw.Close()
			srv := tls.Server(serverRaw, &tls.Config{
				Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER, caDER}, PrivateKey: leafKey}},
				GetConfigForClient: func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
					got = chi
					return nil, nil
				},
			})
			_ = srv.SetDeadline(time.Now().Add(3 * time.Second))
			_ = srv.Handshake()
		}()
		_, hsErr := dialArchiveIMAP(context.Background(), ln.Addr().String(), serverName, fetchSettings{
			timeout: 3 * time.Second,
		})
		<-done
		return got, hsErr
	}

	appleCHI, appleErr := probe("imap.mail.me.com")
	if appleErr == nil || appleCHI == nil {
		t.Fatalf("expected strict cert failure with captured ClientHello for Apple host, err=%v chi=%v", appleErr, appleCHI)
	}
	if len(appleCHI.SupportedProtos) != 0 {
		t.Fatalf("expected no ALPN for Apple IMAP uTLS, got %v", appleCHI.SupportedProtos)
	}
	hasGREASE := false
	for _, cs := range appleCHI.CipherSuites {
		if cs&0x0f0f == 0x0a0a {
			hasGREASE = true
			break
		}
	}
	if !hasGREASE {
		t.Fatalf("expected Safari uTLS GREASE cipher suite for imap.mail.me.com, got %x", appleCHI.CipherSuites)
	}

	otherCHI, otherErr := probe("imap.example.com")
	if otherErr == nil || otherCHI == nil {
		t.Fatalf("expected strict cert failure with captured ClientHello for non-Apple host, err=%v chi=%v", otherErr, otherCHI)
	}
	for _, cs := range otherCHI.CipherSuites {
		if cs&0x0f0f == 0x0a0a {
			t.Fatalf("non-Apple IMAP host should stay on stdlib TLS without Safari GREASE, got %x", otherCHI.CipherSuites)
		}
	}
}

func TestFetchArchiveCandidateHeadersNoCCStrongFallback(t *testing.T) {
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

	oversized128 := "Cc: " + strings.Repeat("a@example.com, ", 10000) + "\r\n\r\n"
	oversized256 := "Cc: " + strings.Repeat("b@example.com, ", 20000) + "\r\n\r\n"
	oversized512 := "Subject: " + strings.Repeat("C", (512<<10)+64) + "\r\n\r\n"

	runFallback := func(t *testing.T, allowWeak bool, thirdHeader string, thirdStatus string) ([]archiveCandidate, []string, error) {
		t.Helper()
		conn, peer := net.Pipe()
		deadline := time.Now().Add(5 * time.Second)
		_ = conn.SetDeadline(deadline)
		_ = peer.SetDeadline(deadline)
		client := imapclient.New(conn, nil)
		defer client.Close()
		defer peer.Close()

		var cmds []string
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer peer.Close()
			_, _ = fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
			r := bufio.NewReader(peer)
			for step := 0; step < 3; step++ {
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				cmds = append(cmds, line)
				tag, _, _ := strings.Cut(strings.TrimSpace(line), " ")
				switch step {
				case 0:
					_, _ = fmt.Fprintf(peer, "* 1 FETCH (UID 42 RFC822.SIZE 900000 BODY[HEADER] {%d}\r\n%s)\r\n%s OK initial truncated\r\n", len(oversized128), oversized128, tag)
				case 1:
					_, _ = fmt.Fprintf(peer, "* 1 FETCH (UID 42 BODY[HEADER] {%d}\r\n%s)\r\n%s OK minimal still oversized\r\n", len(oversized256), oversized256, tag)
				case 2:
					if thirdHeader != "" {
						_, _ = fmt.Fprintf(peer, "* 1 FETCH (UID 42 BODY[HEADER] {%d}\r\n%s)\r\n%s %s\r\n", len(thirdHeader), thirdHeader, tag, thirdStatus)
					} else {
						_, _ = fmt.Fprintf(peer, "%s %s\r\n", tag, thirdStatus)
					}
				}
			}
		}()

		settings := NewFetcher().settings()
		settings.allowWeakRecipientHeaders = allowWeak
		got, err := fetchArchiveCandidateHeaders(client, []uint32{42}, aliases, account, settings)
		_ = client.Close()
		_ = peer.Close()
		<-done
		return got, cmds, err
	}

	t.Run("accepts unique strong Delivered-To after stripping oversized Cc and verifies requested fields", func(t *testing.T) {
		hdr := strings.Join([]string{
			"Delivered-To: alias-a@icloud.com",
			"Received: from p00-icloudmta-smtpin-us-west-1a-1 by p204-mailgateway-smtp-1 (mailgateway 2646B208)",
			"From: sender@example.com",
			"To: group@example.com",
			"Subject: Mass Cc Announcement",
			"Date: Sat, 26 Dec 2026 08:00:00 +0000",
			"Message-ID: <mass-cc-1@example.com>",
			"",
			"",
		}, "\r\n")
		candidates, cmds, err := runFallback(t, false, hdr, "OK fallback done")
		if err != nil {
			t.Fatalf("expected fallback archival to succeed, got %v", err)
		}
		if len(candidates) != 1 || candidates[0].uid != 42 || len(candidates[0].aliasIDs) != 1 || candidates[0].aliasIDs[0] != 101 {
			t.Fatalf("unexpected archived candidates: %+v", candidates)
		}
		if len(cmds) != 3 {
			t.Fatalf("expected 3 FETCH rounds (128K -> 256K -> 512K no-Cc), got %d", len(cmds))
		}
		third := strings.ToLower(cmds[2])
		for _, mustHave := range []string{
			"received", "x-icloud-hme", "delivered-to", "x-original-to",
			"envelope-to", "x-forwarded-to", "x-envelope-to", "to", "from", "subject", "date", "message-id",
		} {
			if !strings.Contains(third, mustHave) {
				t.Fatalf("expected no-Cc fallback FETCH command to include %q, got %s", mustHave, third)
			}
		}
		if strings.Contains(third, " cc ") || strings.Contains(third, "(cc ") || strings.Contains(third, " cc)") || strings.Contains(third, "resent-cc") {
			t.Fatalf("expected no-Cc fallback FETCH command to strip Cc/Resent-Cc, got %s", third)
		}
	})

	t.Run("accepts unique trusted Apple X-ICLOUD-HME in no-Cc fallback", func(t *testing.T) {
		hdr := strings.Join([]string{
			"Original-recipient: rfc822;owner@icloud.com",
			"Received: from p00-icloudmta-smtpin-us-west-1a-1 by p204-mailgateway-smtp-1 (mailgateway 2646B208)",
			"Received: from mail.sender.example ([198.51.100.8]) by p00-icloudmta-smtpin-us-west-1a-1",
			"From: sender@example.com",
			"To: alias-a@icloud.com",
			"Subject: Mass Cc HME",
			"Date: Sat, 26 Dec 2026 08:00:00 +0000",
			"Message-ID: <mass-cc-2@example.com>",
			"X-ICLOUD-HME: p=alias-a@icloud.com; d=; f=owner@icloud.com; r=to; s=sender@example.com",
			"",
			"",
		}, "\r\n")
		candidates, _, err := runFallback(t, false, hdr, "OK fallback done")
		if err != nil {
			t.Fatalf("expected trusted HME fallback to succeed, got %v", err)
		}
		if len(candidates) != 1 || len(candidates[0].aliasIDs) != 1 || candidates[0].aliasIDs[0] != 101 {
			t.Fatalf("unexpected HME fallback candidates: %+v", candidates)
		}
	})

	t.Run("rejects weak To-only match even when allowWeakRecipientHeaders is enabled", func(t *testing.T) {
		hdr := strings.Join([]string{
			"Received: from sender.example ([198.51.100.8]) by p00-icloudmta-smtpin-us-west-1a-1",
			"From: sender@example.com",
			"To: alias-a@icloud.com",
			"Subject: Weak only",
			"Date: Sat, 26 Dec 2026 08:00:00 +0000",
			"Message-ID: <mass-cc-weak@example.com>",
			"",
			"",
		}, "\r\n")
		candidates, _, err := runFallback(t, true, hdr, "OK fallback done")
		if err != nil {
			t.Fatalf("expected weak-only fallback to be skipped cleanly, got err=%v", err)
		}
		if len(candidates) != 0 {
			t.Fatalf("expected weak-only no-Cc fallback to be rejected, got %+v", candidates)
		}
	})

	t.Run("rejects multi-alias conflict in no-Cc fallback", func(t *testing.T) {
		hdr := strings.Join([]string{
			"Delivered-To: alias-a@icloud.com",
			"X-Original-To: alias-b@icloud.com",
			"From: sender@example.com",
			"To: alias-a@icloud.com, alias-b@icloud.com",
			"Subject: Conflict",
			"Date: Sat, 26 Dec 2026 08:00:00 +0000",
			"Message-ID: <mass-cc-conflict@example.com>",
			"",
			"",
		}, "\r\n")
		candidates, _, err := runFallback(t, true, hdr, "OK fallback done")
		if err != nil {
			t.Fatalf("expected multi-alias conflict to be skipped cleanly, got err=%v", err)
		}
		if len(candidates) != 0 {
			t.Fatalf("expected multi-alias conflict to be rejected, got %+v", candidates)
		}
	})

	t.Run("rejects spoofed trailing X-ICLOUD-HME without top Apple Received in no-Cc fallback", func(t *testing.T) {
		hdr := strings.Join([]string{
			"Received: from attacker.evil ([203.0.113.5]) by mx.example.net",
			"From: attacker@evil.example",
			"To: alias-a@icloud.com",
			"Subject: Spoofed HME",
			"Date: Sat, 26 Dec 2026 08:00:00 +0000",
			"Message-ID: <mass-cc-spoof@example.com>",
			"X-ICLOUD-HME: p=alias-a@icloud.com; d=; f=owner@icloud.com; r=to; s=attacker@evil.example",
			"",
			"",
		}, "\r\n")
		candidates, _, err := runFallback(t, true, hdr, "OK fallback done")
		if err != nil {
			t.Fatalf("expected spoofed HME to be skipped cleanly, got err=%v", err)
		}
		if len(candidates) != 0 {
			t.Fatalf("expected spoofed HME without trusted Apple hop to be rejected, got %+v", candidates)
		}
	})

	t.Run("skips cleanly when header still exceeds 512 KiB after stripping Cc", func(t *testing.T) {
		candidates, _, err := runFallback(t, false, oversized512, "OK still oversized")
		if err != nil {
			t.Fatalf("expected >512KiB no-Cc header to be skipped without batch failure, got %v", err)
		}
		if len(candidates) != 0 {
			t.Fatalf("expected >512KiB no-Cc header to be skipped, got %+v", candidates)
		}
	})

	t.Run("propagates IMAP NO error during no-Cc fallback instead of silently skipping", func(t *testing.T) {
		_, _, err := runFallback(t, false, oversized512, "NO temporary backend failure")
		if err == nil {
			t.Fatal("expected IMAP NO error to be returned")
		}
		var imapErr *imap.Error
		if !errors.As(err, &imapErr) || imapErr.Type != imap.StatusResponseTypeNo {
			t.Fatalf("expected *imap.Error NO, got %v", err)
		}
	})
}
