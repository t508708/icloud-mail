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
