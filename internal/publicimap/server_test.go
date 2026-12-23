package publicimap

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/secure"
)

func TestTLSSelectionAndIdleBye(t *testing.T) {
	dir := t.TempDir()
	cfg, _, err := LoadOrCreateTLSConfig(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"), "localhost", true)
	if err != nil {
		t.Fatal(err)
	}
	r := newMailboxFixture()
	service, err := NewService(r, &secure.Cipher{}, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	wakes := make(chan int64, 8)
	service.SetAliasDemandSync(func(_ context.Context, id int64) error {
		wakes <- id
		return nil
	})
	changes := make(chan struct{})
	service.SetMailboxChanges(func(int64) (<-chan struct{}, time.Duration) { return changes, 0 })
	if err := service.Listen("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	go service.Serve()
	// A stalled handshake must not hold up a second client.
	stalled, err := net.DialTimeout("tcp", service.Address(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()
	pair, err := cfg.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(pair.Leaf)
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", service.Address(), &tls.Config{RootCAs: roots, ServerName: "localhost"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReader(conn)
	until := func(prefix string) string {
		t.Helper()
		var result string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("waiting for %q: %v: %s", prefix, err, result)
			}
			result += line
			if strings.HasPrefix(line, prefix) {
				return result
			}
			if !strings.HasPrefix(line, "* ") {
				t.Fatalf("unexpected response: %s", result)
			}
		}
	}
	send := func(cmd string) {
		t.Helper()
		if _, err := fmt.Fprintf(conn, "%s\r\n", cmd); err != nil {
			t.Fatal(err)
		}
	}
	until("* OK")
	send("a LOGIN \"alias@example.org\" fixture")
	until("a OK")
	send("b SELECT INBOX")
	until("b OK")
	send("c FETCH 1:2 (FLAGS)")
	if got := until("c OK"); !strings.Contains(got, "UID 3 FLAGS (\\Seen)") || !strings.Contains(got, "UID 7 FLAGS ()") {
		t.Fatal(got)
	}
	send("d UID SEARCH UNSEEN")
	if got := until("d OK"); !strings.Contains(got, "* SEARCH 7\r\n") {
		t.Fatal(got)
	}
	send("e IDLE")
	until("+")
	send("DONE")
	until("e OK")
	send("f IDLE")
	until("+")
	r.validity.Add(1)
	close(changes)
	until("* BYE UIDVALIDITY changed")
	if _, err := reader.ReadByte(); err == nil || os.IsTimeout(err) {
		t.Fatalf("connection did not close after BYE: %v", err)
	}
	select {
	case id := <-wakes:
		if id != 11 || len(wakes) != 0 {
			t.Fatalf("alias=%d extra wakes=%d", id, len(wakes))
		}
	case <-time.After(time.Second):
		t.Fatal("no demand sync")
	}
}
