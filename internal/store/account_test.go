package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestDisableAccountStopsJobsAndRetainsCreationCooldowns(t *testing.T) {
	stop := errors.New("stop before finishing account update")
	aliasStopped, jobsCancelled := false, false
	s := newStubStore(&stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "SELECT updated_at FROM accounts") {
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{int64(1)}}}, nil
			}
			if strings.Contains(q, "SELECT password_ciphertext") {
				return &stubRows{cols: strings.Split("password,enabled,email,host,port,username,apple_login,mode,role,aliases,type,suffix,updated", ","), data: [][]driver.Value{{"", true, "a@example.com", "imap.example.com", int64(993), "a@example.com", "", "imap", "primary", false, "icloud", "", int64(1)}}}, nil
			}
			t.Fatalf("unexpected account read: %s", q)
			return nil, nil
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "DELETE FROM apple_creation_cooldowns") || strings.Contains(q, "DELETE FROM apple_creation_channel_cooldowns") || strings.Contains(q, "UPDATE account_auto_login_states") {
				t.Fatalf("account disable erased backoff: %s", q)
			}
			if strings.Contains(q, "UPDATE alias_creation_jobs") {
				aliasStopped = strings.Contains(q, "status='stopped'") && strings.Contains(q, "next_run_at=NULL")
			}
			if strings.Contains(q, "UPDATE account_jobs") {
				jobsCancelled = strings.Contains(q, "status='cancelled'") && strings.Contains(q, "locked_until=NULL")
				return nil, stop
			}
			return driver.RowsAffected(1), nil
		},
	}, time.Now())
	defer s.db.Close()
	_, err := s.UpdateAccount(context.Background(), domain.Account{ID: 7, Email: "a@example.com", IMAPHost: "imap.example.com", IMAPPort: 993, IMAPUsername: "a@example.com", AccountRole: "primary", ReceiveMode: "imap", MailboxType: "icloud", Enabled: false})
	if !errors.Is(err, stop) || !aliasStopped || !jobsCancelled {
		t.Fatalf("aliasStopped=%v jobsCancelled=%v err=%v", aliasStopped, jobsCancelled, err)
	}
}
