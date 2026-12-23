package mail

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
	"icloud-api/internal/domain"
)

func TestJunkArchiveValidity(t *testing.T) {
	for _, inbox := range []uint32{7, 1<<31 | 7} {
		first, ok := junkArchiveValidity(inbox, 7)
		next, nextOK := junkArchiveValidity(inbox, 8)
		if !ok || !nextOK || first == 0 || first == inbox || next == inbox || first == next {
			t.Fatalf("inbox=%d junk=%d next=%d", inbox, first, next)
		}
	}
	for _, junk := range []uint32{0, 1 << 31, 1<<31 | 7} {
		if _, ok := junkArchiveValidity(7, junk); ok {
			t.Fatalf("accepted ambiguous Junk UIDVALIDITY %d", junk)
		}
	}
}

func TestJunkSpecialUseSeparateOTPBatch(t *testing.T) {
	conn, peer := net.Pipe()
	_ = peer.SetDeadline(time.Now().Add(4 * time.Second))
	client := imapclient.New(conn, nil)
	defer client.Close()
	defer peer.Close()
	header := "Delivered-To: code@example.org\r\nSubject: Verification code\r\n\r\n"
	raw := header + "Your code 234567\r\n"
	fetch := func(section, data string) string {
		return fmt.Sprintf("* 1 FETCH (UID 5 INTERNALDATE \"20-Dec-2026 01:00:00 +0000\" RFC822.SIZE %d BODY[%s] {%d}\r\n%s)\r\n", len(raw), section, len(data), data)
	}
	go func() {
		defer peer.Close()
		fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1 SPECIAL-USE] ready\r\n")
		r := bufio.NewReader(peer)
		for _, step := range []struct{ command, response string }{
			{"LIST ", "* LIST (\\Junk) \"/\" \"Spam\"\r\n"},
			{"EXAMINE ", "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] generation\r\n* OK [UIDNEXT 6] next\r\n"},
			{"UID SEARCH ", "* SEARCH 5\r\n"},
			{"UID FETCH ", fetch("HEADER", header)},
			{"UID FETCH ", fetch("", raw)},
		} {
			line, err := r.ReadString('\n')
			tag, cmd, _ := strings.Cut(line, " ")
			if err != nil || !strings.HasPrefix(cmd, step.command) || (step.command == "EXAMINE " && !strings.Contains(cmd, "Spam")) {
				return
			}
			fmt.Fprintf(peer, "%s%s OK complete\r\n", step.response, tag)
		}
	}()
	f := NewFetcher()
	f.ArchiveTempDir = t.TempDir()
	account := domain.Account{ID: 1, Enabled: true, MailboxType: domain.MailboxTypeCustom}
	aliases := []domain.Alias{{ID: 2, AccountID: 1, Enabled: true, Address: "code@example.org"}}
	inbox := domain.IMAPSyncState{AccountID: 1, UIDValidity: 7, LastUID: 5, UpdatedAt: time.Date(2026, 12, 20, 1, 3, 0, 0, time.UTC)}
	var got domain.MailboxSyncResult
	ctx := WithJunkArchive(context.Background(), func(_ context.Context, _ domain.Account, _ []domain.Alias, result domain.MailboxSyncResult, _ time.Time) error {
		got = result
		return nil
	})
	err := archiveRecentJunk(ctx, client, account, account, aliases, map[string][]int64{"code@example.org": {2}}, "example.org", inbox, f.settings(), ctx.Value(junkArchiveKey{}).(junkPublisher))
	if err != nil {
		t.Fatal(err)
	}
	if got.State.UIDValidity == inbox.UIDValidity || got.State.LastUID != 5 || len(got.ArchivedMessages) != 1 {
		t.Fatalf("unexpected Junk batch: state=%+v count=%d", got.State, len(got.ArchivedMessages))
	}
	msg := got.ArchivedMessages[0]
	if msg.UID != 5 || msg.UIDValidity != got.State.UIDValidity || msg.OTP != "234567" || len(msg.AliasIDs) != 1 || msg.AliasIDs[0] != 2 {
		t.Fatal("Junk message lost its identity, code or recipient")
	}
}
