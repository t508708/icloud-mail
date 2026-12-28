package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

func TestTrackCListDueICloudWebKeepAliveIDsSQLAndCursor(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	staleBefore := now.Add(-6 * time.Hour)

	type queryCall struct {
		sql  string
		args []driver.NamedValue
	}
	var calls []queryCall

	conn := &stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			copied := append([]driver.NamedValue(nil), args...)
			calls = append(calls, queryCall{sql: q, args: copied})
			if len(calls) == 1 {
				return &stubRows{
					cols: []string{"account_id"},
					data: [][]driver.Value{{int64(11)}, {int64(22)}},
				}, nil
			}
			return &stubRows{
				cols: []string{"account_id"},
				data: [][]driver.Value{{int64(99)}},
			}, nil
		},
	}

	s := newStubStore(conn, now)
	defer s.Close()

	page1, err := s.ListDueICloudWebKeepAliveIDs(context.Background(), staleBefore, 64, 0)
	if err != nil {
		t.Fatalf("page1 ListDueICloudWebKeepAliveIDs failed: %v", err)
	}
	if len(page1) != 2 || page1[0] != 11 || page1[1] != 22 {
		t.Fatalf("page1 = %v, want [11 22]", page1)
	}

	page2, err := s.ListDueICloudWebKeepAliveIDs(context.Background(), staleBefore, 64, 22)
	if err != nil {
		t.Fatalf("page2 ListDueICloudWebKeepAliveIDs failed: %v", err)
	}
	if len(page2) != 1 || page2[0] != 99 {
		t.Fatalf("page2 = %v, want [99]", page2)
	}

	if len(calls) != 2 {
		t.Fatalf("query call count = %d, want 2", len(calls))
	}
	sqlText := calls[0].sql
	for _, want := range []string{
		"LEFT JOIN alias_creation_schedules acs ON acs.account_id=a.id",
		"LOWER(TRIM(COALESCE(a.receive_mode,'')))='webmail'",
		"COALESCE(acs.enabled, FALSE)=TRUE",
		"FROM account_auto_login_states als",
		"JOIN account_auto_login_configs alc ON alc.account_id=als.account_id AND alc.revision=als.config_revision",
		"als.account_id=a.id AND als.channel='icloud_web' AND alc.enabled=TRUE AND als.demanded_at IS NOT NULL",
		"ORDER BY w.account_id LIMIT",
	} {
		if !strings.Contains(sqlText, want) {
			t.Fatalf("ListDueICloudWebKeepAliveIDs SQL missing %q:\n%s", want, sqlText)
		}
	}
	if len(calls[0].args) != 3 || calls[0].args[0].Value != timestamp(staleBefore) || calls[0].args[1].Value != int64(0) || calls[0].args[2].Value != int64(64) {
		t.Fatalf("page1 args = %+v, want [%d, 0, 64]", calls[0].args, timestamp(staleBefore))
	}
	if len(calls[1].args) != 3 || calls[1].args[1].Value != int64(22) || calls[1].args[2].Value != int64(64) {
		t.Fatalf("page2 args = %+v, want cursor=22 limit=64", calls[1].args)
	}
}

func TestTrackCListStandbyWebHealCandidateIDsSQLFilter(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	staleBefore := now.Add(-36 * time.Hour)

	var capturedSQL string
	var capturedArgs []driver.NamedValue
	conn := &stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			capturedSQL = q
			capturedArgs = append([]driver.NamedValue(nil), args...)
			return &stubRows{
				cols: []string{"id"},
				data: [][]driver.Value{{int64(7)}, {int64(19)}},
			}, nil
		},
	}

	s := newStubStore(conn, now)
	defer s.Close()

	ids, err := s.ListStandbyWebHealCandidateIDs(context.Background(), now, staleBefore, 16, 5)
	if err != nil {
		t.Fatalf("ListStandbyWebHealCandidateIDs failed: %v", err)
	}
	if len(ids) != 2 || ids[0] != 7 || ids[1] != 19 {
		t.Fatalf("ids = %v, want [7 19]", ids)
	}
	for _, want := range []string{
		"LEFT JOIN alias_creation_schedules acs ON acs.account_id=a.id",
		"AND (LOWER(TRIM(COALESCE(a.receive_mode,'')))='webmail' OR COALESCE(acs.enabled, FALSE)=TRUE)",
		"ORDER BY a.id LIMIT",
	} {
		if !strings.Contains(capturedSQL, want) {
			t.Fatalf("ListStandbyWebHealCandidateIDs SQL missing %q:\n%s", want, capturedSQL)
		}
	}
	if len(capturedArgs) != 8 || capturedArgs[0].Value != int64(5) || capturedArgs[7].Value != int64(16) {
		t.Fatalf("args = %+v, want after=5 and limit=16", capturedArgs)
	}
}
