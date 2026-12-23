package publicimap

import (
	"net"
	"testing"
	"time"
)

type deadlineRecorder struct {
	net.Conn
	read, both time.Time
}

func (c *deadlineRecorder) SetDeadline(t time.Time) error     { c.both = t; return nil }
func (c *deadlineRecorder) SetReadDeadline(t time.Time) error { c.read = t; return nil }

type singleListener struct {
	net.Listener
	conn net.Conn
}

func (l singleListener) Accept() (net.Conn, error) { return l.conn, nil }

func TestConnectionDeadlines(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	rec := &deadlineRecorder{Conn: server}
	l := budgetListener{Listener: singleListener{conn: rec}, budget: newConnectionBudget(1, 1)}
	start := time.Now()
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c := conn.(*budgetConn)
	check := func(deadline time.Time, want time.Duration) {
		t.Helper()
		if deadline.Before(start.Add(want)) || deadline.After(time.Now().Add(want)) {
			t.Fatalf("deadline=%v want %v", deadline, want)
		}
	}
	check(rec.both, 10*time.Second)
	long := start.Add(35 * time.Minute)
	_ = conn.SetReadDeadline(long)
	check(rec.read, 30*time.Second)
	_ = c.setIdle(true)
	check(rec.read, 30*time.Minute)
	until := rec.read
	_ = conn.SetReadDeadline(long)
	if !rec.read.Equal(until) {
		t.Fatal("IDLE extended by go-imap")
	}
	_ = c.setIdle(false)
	check(rec.read, 30*time.Second)
	_ = conn.SetReadDeadline(start)
	if !rec.read.Equal(start) {
		t.Fatal("short deadline overwritten")
	}
}
