package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

func TestArchiveDedupAllowsDistinctMessageIDsWithSameOTP(t *testing.T) {
	base := time.Date(2026, 12, 29, 6, 21, 41, 0, time.UTC).UnixNano()

	t.Run("distinct_message_ids_not_merged", func(t *testing.T) {
		entries := []archiveDedupEntry{
			{
				id:         1450,
				accountID:  6,
				uid:        5,
				receivedAt: base,
				messageID:  "<M90T1RUrQYmqRPalqGsKjw@geopod-ismtpd-18>",
				subject:    "Your temporary ChatGPT login code",
				state:      archiveContentAvailable,
				otp:        "135255",
			},
			{
				id:         1451,
				accountID:  6,
				receivedAt: base + int64(10*time.Second),
				messageID:  "<Og4Hl0TuRu-aX3-irEamgg@geopod-ismtpd-canary-0>",
				subject:    "Your temporary ChatGPT login code",
				state:      archiveContentAvailable,
				otp:        "135255",
			},
			{
				id:         1452,
				accountID:  6,
				receivedAt: base + int64(78*time.Second),
				messageID:  "<HvcJtJ7kSE-JEo9N3BZZoA@geopod-ismtpd-9>",
				subject:    "Your temporary ChatGPT login code",
				state:      archiveContentAvailable,
				otp:        "135255",
			},
		}
		groups := archiveDedupGroups(entries)
		if len(groups) != 3 {
			t.Fatalf("len(groups) = %d, want 3 (distinct Message-IDs must not be collapsed by 90s OTP dedup)", len(groups))
		}
	})

	t.Run("same_message_id_still_deduplicated", func(t *testing.T) {
		entries := []archiveDedupEntry{
			{
				id:         100,
				accountID:  6,
				uid:        1,
				receivedAt: base,
				messageID:  "<dup@geopod-ismtpd-18>",
				subject:    "Your temporary ChatGPT login code",
				state:      archiveContentAvailable,
				otp:        "135255",
			},
			{
				id:         101,
				accountID:  6,
				receivedAt: base + int64(5*time.Second),
				messageID:  "<dup@geopod-ismtpd-18>",
				subject:    "Your temporary ChatGPT login code",
				state:      archiveContentAvailable,
				otp:        "135255",
			},
		}
		groups := archiveDedupGroups(entries)
		if len(groups) != 1 {
			t.Fatalf("len(groups) = %d, want 1", len(groups))
		}
	})

	t.Run("empty_message_id_keeps_90s_otp_fallback", func(t *testing.T) {
		entries := []archiveDedupEntry{
			{
				id:         200,
				accountID:  6,
				uid:        2,
				receivedAt: base,
				messageID:  "",
				subject:    "Your temporary ChatGPT login code",
				state:      archiveContentAvailable,
				otp:        "135255",
			},
			{
				id:         201,
				accountID:  6,
				receivedAt: base + int64(20*time.Second),
				messageID:  "",
				subject:    "Your temporary ChatGPT login code",
				state:      archiveContentAvailable,
				otp:        "135255",
			},
		}
		groups := archiveDedupGroups(entries)
		if len(groups) != 1 {
			t.Fatalf("len(groups) = %d, want 1", len(groups))
		}
	})

	t.Run("sql_guards_non_empty_distinct_message_ids", func(t *testing.T) {
		var seenQuery string
		conn := &archiveTestConn{
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				seenQuery = query
				return &stubRows{
					cols: []string{"id", "account_id", "message_id", "subject", "internal_date", "content_state", "uid", "otp"},
					data: [][]driver.Value{{
						int64(1451), int64(6), "<Og4Hl0TuRu-aX3-irEamgg@geopod-ismtpd-canary-0>",
						"Your temporary ChatGPT login code", base + int64(10*time.Second),
						archiveContentAvailable, int64(0), "",
					}},
				}, nil
			},
		}
		s := newArchiveTestStore(conn, time.Unix(0, base))
		defer s.db.Close()

		ctx := context.Background()
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
		if err != nil {
			t.Fatalf("BeginTx: %v", err)
		}
		defer tx.Rollback()

		handled, err := s.deduplicateAliasArchiveTx(ctx, tx, 131, 1451, "135255")
		if err != nil {
			t.Fatalf("deduplicateAliasArchiveTx: %v", err)
		}
		if handled {
			t.Fatal("handled = true, want false for distinct incoming Message-ID")
		}
		if !strings.Contains(seenQuery, "(incoming.message_id='' OR existing.message_id='')") {
			t.Fatalf("expected SQL fallback guard for empty message_id, got: %s", seenQuery)
		}
	})
}
