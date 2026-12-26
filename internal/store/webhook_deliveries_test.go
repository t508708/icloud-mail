package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

func TestWebhookJournalKeepsRawPayloadForDeliveryAndRedactsReads(t *testing.T) {
	var queries []string
	var insertArgs []driver.NamedValue
	conn := &stubConn{execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
		queries = append(queries, query)
		if strings.Contains(query, "INSERT INTO webhook_deliveries") {
			insertArgs = append([]driver.NamedValue(nil), args...)
		}
		return driver.RowsAffected(1), nil
	}}
	s := newStubStore(conn, time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	defer s.db.Close()
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	payload := `{"event_type":"mail.otp.extracted","otp":"849201"}`
	if err := s.journalWebhookTx(context.Background(), tx, "evt-1", "https://webhook.example/hook", payload, "otp.extracted"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if len(queries) != 2 || !strings.Contains(queries[0], "NOT EXISTS") || !strings.Contains(queries[0], "p.status IN ('pending','sending')") {
		t.Fatalf("journal cleanup query missing replay guard: %v", queries)
	}
	if len(insertArgs) != 4 || insertArgs[2].Value != payload {
		t.Fatalf("journal must preserve raw payload, args=%v", insertArgs)
	}
	if got := redactWebhookPayload(payload); !strings.Contains(got, `"otp":"[REDACTED]"`) {
		t.Fatalf("read redaction missing: %s", got)
	}
}
