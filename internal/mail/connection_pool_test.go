package mail

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
)

type idleDoneRecordingConn struct {
	net.Conn
	timeout     time.Duration
	shortened   atomic.Bool
	deadlineSet chan bool
}

func (c *idleDoneRecordingConn) SetReadDeadline(deadline time.Time) error {
	if !deadline.IsZero() && time.Until(deadline) <= c.timeout {
		c.shortened.Store(true)
	}
	return c.Conn.SetReadDeadline(deadline)
}

func (c *idleDoneRecordingConn) Write(p []byte) (int, error) {
	if string(p) == "DONE\r\n" {
		c.deadlineSet <- c.shortened.Load()
	}
	return c.Conn.Write(p)
}

func TestStopIdleShortensReadDeadlineBeforeDone(t *testing.T) {
	const timeout = 150 * time.Millisecond
	clientConn, server := net.Pipe()
	defer server.Close()
	_ = server.SetDeadline(time.Now().Add(3 * time.Second))
	recorded := &idleDoneRecordingConn{Conn: clientConn, timeout: timeout, deadlineSet: make(chan bool, 1)}
	conn := &idleDeadlineConn{Conn: recorded}
	client := imapclient.New(conn, nil)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	session := &activeConnection{ctx: ctx, client: client, conn: conn, watching: true}
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- func() error {
			if _, err := fmt.Fprint(server, "* PREAUTH [CAPABILITY IMAP4rev1 IDLE] ready\r\n"); err != nil {
				return err
			}
			reader := bufio.NewReader(server)
			line, err := reader.ReadString('\n')
			if err != nil || !strings.HasSuffix(line, " IDLE\r\n") {
				return fmt.Errorf("expected IDLE, got %q (%v)", line, err)
			}
			if _, err := fmt.Fprint(server, "+ idling\r\n"); err != nil {
				return err
			}
			line, err = reader.ReadString('\n')
			if err != nil || line != "DONE\r\n" {
				return fmt.Errorf("expected DONE, got %q (%v)", line, err)
			}
			// Keep the tagged completion pending even after another response.
			_, err = fmt.Fprint(server, "* 1 EXISTS\r\n")
			return err
		}()
	}()
	if err := session.startIdle(client, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- session.stopIdleWithin(timeout) }()
	select {
	case err := <-stopped:
		if err == nil {
			t.Fatal("stopIdle succeeded without a tagged completion")
		}
	case <-time.After(time.Second):
		t.Fatal("stopIdle did not return within the shortened timeout")
	}
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
	select {
	case shortened := <-recorded.deadlineSet:
		if !shortened {
			t.Fatal("DONE was sent before the read deadline was shortened")
		}
	default:
		t.Fatal("DONE was not written")
	}
}
