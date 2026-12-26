package mail

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	stdmail "net/mail"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"icloud-api/internal/domain"
)

func TestSharedReceiverRecipientRouting(t *testing.T) {
	receiver := domain.MailReceiver{Email: "inbox@example.net"}
	index := newSharedRecipientIndex([]domain.Alias{
		{ID: 1, AccountID: 10, AccountEmail: "owner@icloud.com", Address: "root@icloud.com", Enabled: true},
		{ID: 2, AccountID: 20, AccountEmail: "another-owner@icloud.com", Address: "second@icloud.com", Enabled: true},
		{ID: 3, AccountID: 20, Address: "root+literal@icloud.com", Enabled: true},
		{ID: 4, AccountID: 10, Address: "dup@icloud.com", Enabled: true},
		{ID: 5, AccountID: 20, Address: "dup@icloud.com", Enabled: true},
	}, sharedReceiverAddresses(receiver))
	for _, tc := range []struct {
		name   string
		header stdmail.Header
		weak   bool
		id     int64
		reason string
	}{
		{name: "weak off", header: stdmail.Header{"To": {"root+tag@icloud.com"}}, reason: "missing_recipient"},
		{name: "weak on", header: stdmail.Header{"To": {"root+tag@icloud.com"}}, weak: true, id: 1},
		{name: "strong same-domain tag", header: stdmail.Header{"Delivered-To": {"root+tag@icloud.com"}}, id: 1},
		{name: "literal tag takes precedence", header: stdmail.Header{"Delivered-To": {"root+literal@icloud.com"}}, id: 3},
		{name: "different domain", header: stdmail.Header{"To": {"root+tag@example.org"}}, weak: true, reason: "missing_recipient"},
		{name: "duplicate root", header: stdmail.Header{"Delivered-To": {"dup+tag@icloud.com"}}, reason: "ambiguous_recipient"},
		{name: "strong takes precedence", header: stdmail.Header{"Delivered-To": {"second@icloud.com"}, "To": {"root@icloud.com"}}, weak: true, id: 2},
		{name: "weak fallback after configured physical recipient", header: stdmail.Header{"Delivered-To": {"inbox@example.net"}, "To": {"root+tag@icloud.com"}}, weak: true, id: 1},
		{name: "no weak fallback after unrelated recipient", header: stdmail.Header{"Delivered-To": {"other@example.net"}, "To": {"root+tag@icloud.com"}}, weak: true, reason: "missing_recipient"},
		{name: "HME bcc", header: stdmail.Header{
			icloudHMEHeaderField: {"p=root+tag@icloud.com; f=inbox@example.net; r=bcc"}, "To": {"public@example.org"},
		}, id: 1},
		{name: "HME owner with no visible address", header: stdmail.Header{
			icloudHMEHeaderField: {"p=root@icloud.com; f=owner@icloud.com"}, "To": {""},
		}, weak: true, id: 1},
		{name: "HME visible conflict with weak off", header: stdmail.Header{
			icloudHMEHeaderField: {"p=root@icloud.com; f=inbox@example.net; r=bcc"}, "Cc": {"second+tag@icloud.com"},
		}, reason: "ambiguous_recipient"},
		{name: "HME envelope conflict", header: stdmail.Header{
			icloudHMEHeaderField: {"p=root@icloud.com; f=inbox@example.net; r=bcc"}, "Original-Recipient": {"rfc822; second@icloud.com"},
		}, reason: "ambiguous_recipient"},
		{name: "HME unrelated physical recipient", header: stdmail.Header{
			icloudHMEHeaderField: {"p=root@icloud.com; f=inbox@example.net; r=bcc"}, "Delivered-To": {"other@example.net"},
		}, reason: "ambiguous_recipient"},
		{name: "HME intermediate with final source", header: stdmail.Header{
			icloudHMEHeaderField: {"p=root@icloud.com; f=intermediate@example.org; r=bcc"},
			"X-Original-To":      {"intermediate@example.org"}, "Delivered-To": {"inbox@example.net"},
		}, id: 1},
		{name: "HME intermediate names another account owner", header: stdmail.Header{
			icloudHMEHeaderField: {"p=root@icloud.com; f=another-owner@icloud.com; r=bcc"},
			"X-Original-To":      {"another-owner@icloud.com"}, "Delivered-To": {"inbox@example.net"},
		}, reason: "malformed_hme"},
		{name: "HME unknown p cannot use another alias", header: stdmail.Header{
			icloudHMEHeaderField: {"p=missing@icloud.com; f=inbox@example.net; r=bcc"}, "Delivered-To": {"second@icloud.com"},
		}, reason: "ambiguous_recipient"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alias, reason := index.recipient(tc.header, tc.weak)
			if alias.ID != tc.id || reason != tc.reason {
				t.Fatalf("got (%d, %q), want (%d, %q)", alias.ID, reason, tc.id, tc.reason)
			}
		})
	}
}

func TestSharedReceiverUIDReanchorKeepsCheckpoint(t *testing.T) {
	const checkpoint = 500
	probeErr := errors.New("probe interrupted")
	for _, tc := range []struct {
		name  string
		count uint32
		tails []uint32
		err   error
		fail  bool
	}{
		{name: "empty"},
		{name: "expunged tail", count: 12, tails: []uint32{400, 400}},
		{name: "shifting tail", count: 12, tails: []uint32{600, 601}, fail: true},
		{name: "failed probe", count: 12, err: probeErr, fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got, err := reanchorSharedReceiverUpperUID(context.Background(), checkpoint, tc.count, func(sequence uint32) (uint32, error) {
				if sequence != tc.count || tc.count == 0 {
					t.Fatalf("unexpected sequence probe: %d", sequence)
				}
				if tc.err != nil {
					return 0, tc.err
				}
				uid := tc.tails[calls]
				calls++
				return uid, nil
			})
			if got != checkpoint || (err != nil) != tc.fail || (tc.err != nil && !errors.Is(err, tc.err)) {
				t.Fatalf("got (%d, %v), want checkpoint %d with error=%v", got, err, checkpoint, tc.fail)
			}
		})
	}
}

func TestSharedReceiverDiscoversSparseUIDsPastStaleUIDNext(t *testing.T) {
	conn, peer := net.Pipe()
	t.Cleanup(func() { _ = conn.Close(); _ = peer.Close() })
	deadline := time.Now().Add(5 * time.Second)
	_ = conn.SetDeadline(deadline)
	_ = peer.SetDeadline(deadline)
	go serveSharedReceiverUIDFixture(peer, []uint32{5, 17, 67, 100, 600, 1300, 9000})
	client := imapclient.New(conn, nil)
	t.Cleanup(func() { _ = client.Close() })
	box, err := client.Select("INBOX", &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		t.Fatal(err)
	}
	previous := &domain.IMAPSyncState{UIDValidity: 7, LastUID: 100}
	settings := fetchSettings{maxCandidates: 10, maxIncrementalCandidates: 1}
	uids, more, cursor, err := discoverSharedReceiverUIDs(context.Background(), client, box, previous, settings)
	if err != nil || !slices.Equal(uids, []uint32{600}) || !more || cursor != 600 {
		t.Fatalf("got UIDs %v, more=%v, cursor=%d, err=%v", uids, more, cursor, err)
	}
}

func serveSharedReceiverUIDFixture(peer net.Conn, uids []uint32) {
	defer peer.Close()
	_, _ = fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
	scanner := bufio.NewScanner(peer)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			return
		}
		tag := fields[0]
		switch fields[1] {
		case "EXAMINE":
			_, _ = fmt.Fprintf(peer, "* %d EXISTS\r\n* OK [UIDVALIDITY 7] stable\r\n* OK [UIDNEXT 90] stale\r\n%s OK [READ-ONLY] selected\r\n", len(uids), tag)
		case "FETCH":
			if len(fields) < 3 {
				return
			}
			start, end, hasEnd := strings.Cut(fields[2], ":")
			first, err1 := strconv.Atoi(start)
			if !hasEnd {
				end = start
			}
			last, err2 := strconv.Atoi(end)
			if err1 != nil || err2 != nil || first < 1 || last < first || last > len(uids) || last-first > 1 {
				_, _ = fmt.Fprintf(peer, "%s BAD expected a bounded sequence probe\r\n", tag)
				continue
			}
			for i := first; i <= last; i++ {
				_, _ = fmt.Fprintf(peer, "* %d FETCH (UID %d FLAGS ())\r\n", i, uids[i-1])
			}
			_, _ = fmt.Fprintf(peer, "%s OK fetched\r\n", tag)
		default:
			_, _ = fmt.Fprintf(peer, "%s BAD unexpected command\r\n", tag)
		}
	}
}

func TestFetchSharedReceiverNormalizesNonNativeCarrierForCrossMemberProxy(t *testing.T) {
	sentinel := errors.New("proxy decrypt reached")
	var gotOwnerID int64
	f := NewFetcher()
	f.ProxyAccountDecrypt = func(ownerID int64, field, ciphertext string) (string, error) {
		gotOwnerID = ownerID
		return "", sentinel
	}

	receiver := domain.MailReceiver{
		ID:            77,
		Enabled:       true,
		Shared:        true,
		SourceVersion: 1,
		ReceiverType:  domain.ReceiveModeIMAP,
		IMAPHost:      "imap.example.net",
		IMAPPort:      993,
		IMAPUsername:  "shared@example.net",
	}
	// Triggered by member B (ID=20) while pinned proxy belongs to member A (AccountID=10).
	memberB := domain.Account{
		ID:          20,
		Email:       "member-b@icloud.com",
		Enabled:     true,
		ReceiveMode: domain.ReceiveModeIMAP,
		Proxy: &domain.AccountProxyConfig{
			AccountID:          10,
			Enabled:            true,
			EndpointCiphertext: "enc-endpoint",
		},
	}

	_, err := f.FetchSharedReceiver(context.Background(), receiver, memberB, "secret-pass", []domain.Alias{
		{ID: 1, AccountID: 20, Address: "alias-b@icloud.com", Enabled: true},
	}, nil)
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected non-native shared receiver to pass proxy ownership check and reach decryptor, got %v", err)
	}
	if gotOwnerID != 10 {
		t.Fatalf("expected proxy AAD ownerID=10, got %d", gotOwnerID)
	}
}

func TestSharedCandidateHeadersDrainSkipsUnrelatedAndHandlesOversizedHeader(t *testing.T) {
	conn, peer := net.Pipe()
	t.Cleanup(func() { _ = conn.Close(); _ = peer.Close() })
	deadline := time.Now().Add(5 * time.Second)
	_ = conn.SetDeadline(deadline)
	_ = peer.SetDeadline(deadline)

	const maxHdr = 512
	matchingHeader := "From: sender@example.org\r\nSubject: Normal\r\nDelivered-To: target@icloud.com\r\nMessage-ID: <m1@example.org>\r\n\r\n"
	unrelatedHeader := "From: sender@example.org\r\nSubject: Other Member\r\nDelivered-To: someone-else@icloud.com\r\nMessage-ID: <m2@example.org>\r\n\r\n"
	hugeCC := strings.Repeat("peer@example.org, ", 16000)
	oversizedHeader := "From: sender@example.org\r\nSubject: Big CC\r\nX-ICLOUD-HME: p=target@icloud.com; f=shared@example.net; r=to\r\nCc: " + hugeCC + "tail@example.org\r\nMessage-ID: <m3@example.org>\r\n\r\n"
	noCCHeader := "From: sender@example.org\r\nSubject: Big CC\r\nX-ICLOUD-HME: p=target@icloud.com; f=shared@example.net; r=to\r\nMessage-ID: <m3@example.org>\r\n\r\n"

	respSection := func(rawRest string) string {
		start := strings.Index(rawRest, "BODY.PEEK[")
		if start < 0 {
			return "BODY[HEADER.FIELDS (TO)]<0>"
		}
		end := strings.IndexByte(rawRest[start:], ']')
		if end < 0 {
			return "BODY[HEADER.FIELDS (TO)]<0>"
		}
		return "BODY" + rawRest[start+len("BODY.PEEK"):start+end+1] + "<0>"
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = fmt.Fprint(peer, "* OK ready\r\n")
		reader := bufio.NewReader(peer)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			parts := strings.SplitN(line, " ", 3)
			if len(parts) < 2 {
				continue
			}
			tag, cmd := parts[0], strings.ToUpper(parts[1])
			rest := ""
			if len(parts) == 3 {
				rest = parts[2]
			}
			switch cmd {
			case "LOGOUT":
				_, _ = fmt.Fprintf(peer, "* BYE\r\n%s OK logged out\r\n", tag)
				return
			case "UID":
				upper := strings.ToUpper(rest)
				sec := respSection(rest)
				switch {
				case strings.HasPrefix(upper, "FETCH 10:12 ") || strings.HasPrefix(upper, "FETCH 10,11,12 "):
					trunc := oversizedHeader[:maxHdr+1]
					_, _ = fmt.Fprintf(peer, "* 1 FETCH (UID 10 INTERNALDATE \"01-Jan-2026 00:00:00 +0000\" RFC822.SIZE 128 FLAGS () %s {%d}\r\n%s)\r\n", sec, len(matchingHeader), matchingHeader)
					_, _ = fmt.Fprintf(peer, "* 2 FETCH (UID 11 INTERNALDATE \"01-Jan-2026 00:00:00 +0000\" RFC822.SIZE 99999 FLAGS () %s {%d}\r\n%s)\r\n", sec, len(unrelatedHeader), unrelatedHeader)
					_, _ = fmt.Fprintf(peer, "* 3 FETCH (UID 12 INTERNALDATE \"01-Jan-2026 00:00:00 +0000\" RFC822.SIZE 4096 FLAGS () %s {%d}\r\n%s)\r\n", sec, len(trunc), trunc)
					_, _ = fmt.Fprintf(peer, "%s OK fetched\r\n", tag)
				case strings.HasPrefix(upper, "FETCH 12 ") && strings.Contains(upper, "\"CC\""):
					// Minimal header fetch with CC still exceeds narrowLimit (256 KiB).
					trunc := oversizedHeader[:(256<<10)+1]
					_, _ = fmt.Fprintf(peer, "* 3 FETCH (UID 12 %s {%d}\r\n%s)\r\n", sec, len(trunc), trunc)
					_, _ = fmt.Fprintf(peer, "%s OK fetched\r\n", tag)
				case strings.HasPrefix(upper, "FETCH 12 "):
					// No-CC strong fallback header fits comfortably.
					_, _ = fmt.Fprintf(peer, "* 3 FETCH (UID 12 %s {%d}\r\n%s)\r\n", sec, len(noCCHeader), noCCHeader)
					_, _ = fmt.Fprintf(peer, "%s OK fetched\r\n", tag)
				default:
					_, _ = fmt.Fprintf(peer, "%s BAD unexpected UID command: %s\r\n", tag, rest)
				}
			default:
				_, _ = fmt.Fprintf(peer, "%s BAD unexpected command\r\n", tag)
			}
		}
	}()

	client := imapclient.New(conn, nil)
	if err := client.WaitGreeting(); err != nil {
		t.Fatal(err)
	}
	recipients := newSharedRecipientIndex([]domain.Alias{
		{ID: 7, AccountID: 20, Address: "target@icloud.com", Enabled: true},
	}, sharedReceiverAddresses(domain.MailReceiver{Email: "shared@example.net"}))
	settings := NewFetcher().settings()
	settings.maxHeaderBytes = maxHdr

	candidates, pending, owners, err := sharedCandidateHeaders(client, []uint32{10, 11, 12}, recipients, 99, settings, false)
	if err != nil {
		t.Fatalf("sharedCandidateHeaders drain failed: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("drain mode must never collect unrelated pending messages, got %d pending", len(pending))
	}
	var gotUIDs []uint32
	for _, c := range candidates {
		gotUIDs = append(gotUIDs, c.uid)
		if owners[c.uid] != 20 {
			t.Fatalf("expected owner 20 for UID %d, got %d", c.uid, owners[c.uid])
		}
	}
	if !slices.Equal(gotUIDs, []uint32{10, 12}) {
		t.Fatalf("expected matched UIDs [10 12] (skipping unrelated UID 11 and recovering oversized Cc UID 12), got %v", gotUIDs)
	}
	_ = client.Logout().Wait()
	<-done
}
