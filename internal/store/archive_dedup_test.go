package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

func TestArchiveDedupMessageIDPrecedence(t *testing.T) {
	first := archiveDedupEntry{id: 1, accountID: 1, messageID: "<Local@EXAMPLE.COM>", subject: "Code", otp: "123456"}
	for _, tc := range []struct {
		name, id, otp, subject string
		account                int64
		delay                  time.Duration
		want                   bool
	}{
		{"normalized", " <Local@exam\r\n ple.com> ", "", "other", 1, time.Hour, true},
		{"resend", "<Other@example.com>", "123456", "Code", 1, time.Second, false},
		{"local case", "<local@example.com>", "123456", "Code", 1, time.Second, false},
		{"other account", first.messageID, "123456", "Code", 2, time.Second, false},
		{"fallback", " \t", "123456", "Code", 1, 90 * time.Second, true},
		{"late", "", "123456", "Code", 1, 90*time.Second + 1, false},
		{"different subject", "", "123456", "other", 1, 0, false},
		{"missing otp", "", "", "Code", 1, 0, false},
	} {
		other := archiveDedupEntry{id: 2, accountID: tc.account, messageID: tc.id, otp: tc.otp, subject: tc.subject, receivedAt: int64(tc.delay)}
		groups := archiveDedupGroups([]archiveDedupEntry{other, first})
		if first.matches(other) != tc.want || other.matches(first) != tc.want || (len(groups) == 1) != tc.want {
			t.Errorf("%s: want match=%v, groups=%+v", tc.name, tc.want, groups)
		}
	}
}

func TestArchiveDedupEmptyKeeperAdoptsOneMessageID(t *testing.T) {
	groups := archiveDedupGroups([]archiveDedupEntry{
		{id: 1, accountID: 1, messageID: "<a@EXAMPLE>", otp: "123456"},
		{id: 2, accountID: 1, messageID: "<b@example>", otp: "123456"},
		{id: 3, accountID: 1, state: archiveContentAvailable, otp: "123456", receivedAt: int64(time.Second)},
		{id: 4, accountID: 1, messageID: "<a@example>", receivedAt: int64(time.Hour)},
	})
	if len(groups) != 2 || len(groups[0]) != 3 || groups[0][0].id != 3 || groups[0][1].id != 1 || groups[0][2].id != 4 || groups[1][0].id != 2 {
		t.Fatalf("unexpected keeper or bridged resends: %+v", groups)
	}
}

func TestArchiveDedupPublicationExcludesDifferentIDs(t *testing.T) {
	s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if !strings.Contains(q, "linked.dedup_message_id=incoming.message_id") ||
			!strings.Contains(q, "COALESCE(NULLIF(existing.message_id,''), linked.dedup_message_id)=''") ||
			len(args) != 11 {
			t.Fatalf("unexpected candidates: %s %v", q, args)
		}
		return &stubRows{cols: []string{"id", "account_id", "raw_message_id", "message_id", "subject", "internal_date", "content_state", "uid", "otp"}, data: [][]driver.Value{
			{int64(1), int64(1), "<a@example>", "<a@example>", "Code", int64(1), "", int64(1), "123456"},
			{int64(2), int64(1), "<b@example>", "<b@example>", "Code", int64(2), "", int64(0), ""},
		}}, nil
	}}, time.Now())
	defer s.db.Close()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if handled, err := s.deduplicateAliasArchiveTx(context.Background(), tx, 9, 2, "123456"); err != nil || handled {
		t.Fatalf("resend handled=%v err=%v", handled, err)
	}
}

func TestArchiveDedupPersistsAdoptedIDAcrossSequentialPublications(t *testing.T) {
	var persistedDedupID string
	var persistedKeeper int64
	step := 0
	conn := &stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			step++
			cols := []string{"id", "account_id", "raw_message_id", "message_id", "subject", "internal_date", "content_state", "uid", "otp"}
			switch step {
			case 1:
				// Publication 2: message A arrives within 90s of an earlier available message with empty Message-ID.
				return &stubRows{cols: cols, data: [][]driver.Value{
					{int64(10), int64(1), "", persistedDedupID, "Code", int64(1 * time.Second), archiveContentAvailable, int64(1), "123456"},
					{int64(11), int64(1), "<A@EXAMPLE.COM>", "<A@EXAMPLE.COM>", "Code", int64(10 * time.Second), archiveContentAvailable, int64(0), ""},
				}}, nil
			case 2:
				// Publication 3: resend message B arrives within 90s; SQL/Go see keeper #10's persisted dedup_message_id.
				return &stubRows{cols: cols, data: [][]driver.Value{
					{int64(10), int64(1), "", persistedDedupID, "Code", int64(1 * time.Second), archiveContentAvailable, int64(1), "123456"},
					{int64(12), int64(1), "<B@example.com>", "<B@example.com>", "Code", int64(20 * time.Second), archiveContentAvailable, int64(0), ""},
				}}, nil
			case 3:
				// Publication 4: another channel re-delivers message A later; matches keeper #10 via persisted dedup_message_id.
				return &stubRows{cols: cols, data: [][]driver.Value{
					{int64(10), int64(1), "", persistedDedupID, "Code", int64(1 * time.Second), archiveContentAvailable, int64(1), "123456"},
					{int64(13), int64(1), "<A@example.com>", "<A@example.com>", "Code", int64(2 * time.Hour), archiveContentAvailable, int64(0), ""},
				}}, nil
			default:
				t.Fatalf("unexpected query step %d", step)
				return nil, nil
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "UPDATE alias_messages am SET message_id=d.keeper, otp=d.code, dedup_message_id=d.dedup_message_id") {
				keepers, _ := args[2].Value.([]int64)
				dedupIDs, _ := args[4].Value.([]string)
				if len(keepers) != 1 || len(dedupIDs) != 1 {
					t.Fatalf("unexpected alias_messages update args: %#v", args)
				}
				persistedKeeper = keepers[0]
				persistedDedupID = dedupIDs[0]
			}
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, time.Now())
	defer s.db.Close()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	// Step 1: message A merges into empty-ID keeper #10 and persists normalized "<A@example.com>".
	handled, err := s.deduplicateAliasArchiveTx(context.Background(), tx, 9, 11, "123456")
	if err != nil || !handled {
		t.Fatalf("step 1 (A into empty keeper): handled=%v err=%v", handled, err)
	}
	if persistedKeeper != 10 || persistedDedupID != "<A@example.com>" {
		t.Fatalf("expected keeper=10 dedup_message_id=<A@example.com>, got keeper=%d dedup=%q", persistedKeeper, persistedDedupID)
	}

	// Step 2: distinct resend B must NOT be absorbed by keeper #10.
	handled, err = s.deduplicateAliasArchiveTx(context.Background(), tx, 9, 12, "123456")
	if err != nil || handled {
		t.Fatalf("step 2 (distinct resend B): want handled=false err=nil, got handled=%v err=%v", handled, err)
	}

	// Step 3: late duplicate of message A still deduplicates against keeper #10 and retains adopted ID.
	handled, err = s.deduplicateAliasArchiveTx(context.Background(), tx, 9, 13, "")
	if err != nil || !handled {
		t.Fatalf("step 3 (duplicate A via persisted dedup_message_id): handled=%v err=%v", handled, err)
	}
	if persistedDedupID != "<A@example.com>" {
		t.Fatalf("expected persisted dedup_message_id retained, got %q", persistedDedupID)
	}
}
