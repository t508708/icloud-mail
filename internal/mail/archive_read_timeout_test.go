package mail

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"

	"icloud-api/internal/domain"
)

type deadlineRecordingConn struct {
	net.Conn
	mu             sync.Mutex
	deadlines      []time.Time
	readDeadlines  []time.Time
	writeDeadlines []time.Time
}

func (c *deadlineRecordingConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadlines = append(c.deadlines, t)
	c.mu.Unlock()
	return c.Conn.SetDeadline(t)
}

func (c *deadlineRecordingConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.readDeadlines = append(c.readDeadlines, t)
	c.mu.Unlock()
	return c.Conn.SetReadDeadline(t)
}

func (c *deadlineRecordingConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.writeDeadlines = append(c.writeDeadlines, t)
	c.mu.Unlock()
	return c.Conn.SetWriteDeadline(t)
}

func (c *deadlineRecordingConn) lastReadDeadline() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.readDeadlines) == 0 {
		return time.Time{}
	}
	return c.readDeadlines[len(c.readDeadlines)-1]
}

func (c *deadlineRecordingConn) lastWriteDeadline() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.writeDeadlines) == 0 {
		return time.Time{}
	}
	return c.writeDeadlines[len(c.writeDeadlines)-1]
}

func (c *deadlineRecordingConn) lastDeadline() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.deadlines) == 0 {
		return time.Time{}
	}
	return c.deadlines[len(c.deadlines)-1]
}

func TestIdleDeadlineConnActiveTimeoutLifecycle(t *testing.T) {
	t.Run("setActiveTimeout wakes blocked Read and clamps long or zero SetReadDeadline", func(t *testing.T) {
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()

		rec := &deadlineRecordingConn{Conn: clientConn}
		wrapped := &idleDeadlineConn{Conn: rec}

		// Start a blocked Read before enabling activeTimeout, mirroring go-imap's
		// background decoder waiting on a pooled connection with zero deadline.
		readErrCh := make(chan error, 1)
		go func() {
			buf := make([]byte, 8)
			_, err := wrapped.Read(buf)
			readErrCh <- err
		}()

		time.Sleep(20 * time.Millisecond)
		const active = 100 * time.Millisecond
		started := time.Now()
		wrapped.setActiveTimeout(active)

		select {
		case err := <-readErrCh:
			if !isTimeoutError(err) {
				t.Fatalf("blocked Read err = %v, want net.Error timeout", err)
			}
			if elapsed := time.Since(started); elapsed > time.Second {
				t.Fatalf("blocked Read took %v to wake after setActiveTimeout(%v)", elapsed, active)
			}
		case <-time.After(time.Second):
			t.Fatal("blocked Read did not wake within activeTimeout")
		}

		// Zero and overly long read deadlines must be clamped to activeTimeout.
		if err := wrapped.SetReadDeadline(time.Time{}); err != nil {
			t.Fatalf("SetReadDeadline(zero): %v", err)
		}
		if until := time.Until(rec.lastReadDeadline()); until <= 0 || until > active+25*time.Millisecond {
			t.Fatalf("zero SetReadDeadline was not clamped: until=%v (active=%v)", until, active)
		}

		if err := wrapped.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
			t.Fatalf("SetReadDeadline(30s): %v", err)
		}
		if until := time.Until(rec.lastReadDeadline()); until <= 0 || until > active+25*time.Millisecond {
			t.Fatalf("30s SetReadDeadline was not clamped: until=%v (active=%v)", until, active)
		}

		// Shorter read deadlines must be preserved without stretching.
		short := 25 * time.Millisecond
		if err := wrapped.SetReadDeadline(time.Now().Add(short)); err != nil {
			t.Fatalf("SetReadDeadline(short): %v", err)
		}
		if until := time.Until(rec.lastReadDeadline()); until > short+20*time.Millisecond {
			t.Fatalf("short SetReadDeadline was unexpectedly stretched: until=%v", until)
		}

		// Write refreshes write deadline when activeTimeout > 0.
		drainDone := make(chan struct{})
		go func() {
			defer close(drainDone)
			buf := make([]byte, 8)
			_, _ = serverConn.Read(buf)
		}()
		if _, err := wrapped.Write([]byte("ping")); err != nil {
			t.Fatalf("Write: %v", err)
		}
		<-drainDone
		if until := time.Until(rec.lastWriteDeadline()); until <= 0 || until > active+25*time.Millisecond {
			t.Fatalf("Write did not refresh write deadline: until=%v", until)
		}
	})

	t.Run("setActiveTimeout zero clears deadline and does not kill idle pooled conn", func(t *testing.T) {
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()

		rec := &deadlineRecordingConn{Conn: clientConn}
		wrapped := &idleDeadlineConn{Conn: rec}

		wrapped.setActiveTimeout(60 * time.Millisecond)
		wrapped.setActiveTimeout(0)
		if !rec.lastDeadline().IsZero() {
			t.Fatalf("expected zero deadline after setActiveTimeout(0), got %v", rec.lastDeadline())
		}

		// Peer replies well past the previous 60ms activeTimeout; Read must succeed.
		go func() {
			time.Sleep(150 * time.Millisecond)
			_, _ = serverConn.Write([]byte("ok"))
		}()
		buf := make([]byte, 2)
		n, err := wrapped.Read(buf)
		if err != nil || string(buf[:n]) != "ok" {
			t.Fatalf("Read after clearing activeTimeout: n=%d buf=%q err=%v", n, string(buf[:n]), err)
		}
	})

	t.Run("enableIdle clears activeTimeout and stretches read deadline to idleKeepaliveReadHorizon", func(t *testing.T) {
		clientConn, serverConn := net.Pipe()
		defer clientConn.Close()
		defer serverConn.Close()

		rec := &deadlineRecordingConn{Conn: clientConn}
		wrapped := &idleDeadlineConn{Conn: rec}

		wrapped.setActiveTimeout(80 * time.Millisecond)
		if err := wrapped.enableIdle(); err != nil {
			t.Fatalf("enableIdle: %v", err)
		}
		if !rec.lastWriteDeadline().IsZero() {
			t.Fatalf("enableIdle should clear write deadline, got %v", rec.lastWriteDeadline())
		}
		if until := time.Until(rec.lastReadDeadline()); until < idleKeepaliveReadHorizon-time.Minute {
			t.Fatalf("enableIdle read deadline = %v, want ~%v", until, idleKeepaliveReadHorizon)
		}

		// go-imap's 30s respReadTimeout while idling must still be stretched to 29m.
		if err := wrapped.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
			t.Fatalf("SetReadDeadline while idling: %v", err)
		}
		if until := time.Until(rec.lastReadDeadline()); until < idleKeepaliveReadHorizon-time.Minute {
			t.Fatalf("idling SetReadDeadline(30s) = %v, want ~%v", until, idleKeepaliveReadHorizon)
		}

		// After disableIdle, activeTimeout must remain 0 (cleared by enableIdle).
		wrapped.disableIdle()
		if err := wrapped.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatalf("SetReadDeadline after disableIdle: %v", err)
		}
		if until := time.Until(rec.lastReadDeadline()); until < 3*time.Second || until > 6*time.Second {
			t.Fatalf("post-disableIdle SetReadDeadline(5s) unexpectedly clamped: until=%v", until)
		}
	})
}

func TestArchiveTLSRetryTimeoutCNBounded(t *testing.T) {
	for _, tc := range []struct {
		host    string
		timeout time.Duration
		want    time.Duration
	}{
		{"imap.mail.icloud.com.cn", 8 * time.Second, 8 * time.Second},
		{"p209-imap.mail.icloud.com.cn", 15 * time.Second, 10 * time.Second},
		{"p209-imap.mail.icloud.com.cn", 100 * time.Millisecond, 100 * time.Millisecond},
		{"imap.mail.icloud.com", 8 * time.Second, 0},
		{"imap.example.com", 8 * time.Second, 0},
	} {
		if got := archiveTLSRetryTimeout(tc.host, tc.timeout); got != tc.want {
			t.Errorf("archiveTLSRetryTimeout(%q, %v) = %v, want %v", tc.host, tc.timeout, got, tc.want)
		}
	}
}

func newTestAccountAndSettings(f *Fetcher, accountID int64, timeout time.Duration) (domain.Account, []domain.Alias, fetchSettings, string, string, string) {
	account := domain.Account{
		ID:           accountID,
		Email:        fmt.Sprintf("owner-%d@example.test", accountID),
		Enabled:      true,
		MailboxType:  domain.MailboxTypeCustom,
		IMAPHost:     "imap.example.test",
		IMAPPort:     993,
		IMAPUsername: fmt.Sprintf("owner-%d@example.test", accountID),
	}
	aliases := []domain.Alias{{
		ID:        accountID*100 + 1,
		AccountID: accountID,
		Address:   fmt.Sprintf("alias-%d@example.test", accountID),
		Enabled:   true,
	}}
	host, address, username, _ := accountEndpoint(account)
	settings := f.settings()
	settings.timeout = timeout
	settings.now = func() time.Time { return time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC) }
	return account, aliases, settings, host, address, username
}

func seedReusedPooledClient(t *testing.T, f *Fetcher, accountID int64, address, host, username, password string, clientConn net.Conn) (*activeConnection, *imapclient.Client, *idleDeadlineConn) {
	t.Helper()
	wrapped := &idleDeadlineConn{Conn: clientConn}
	client := imapclient.New(wrapped, nil)
	pooled, err := f.connections.acquire(accountID, false)
	if err != nil {
		t.Fatalf("acquire pooled session: %v", err)
	}
	pooled.mu.Lock()
	pooled.client = client
	pooled.conn = wrapped
	pooled.identity = sha256.Sum256([]byte(fmt.Sprintf("%q", []string{address, host, username, password, ""})))
	pooled.lastUsed = time.Now()
	pooled.mu.Unlock()
	return pooled, client, wrapped
}

func TestArchiveFetchIncremental_ReusedHalfOpenSelectReconnectsOnce(t *testing.T) {
	f := NewFetcher()
	f.IMAPTimeout = 120 * time.Millisecond
	t.Cleanup(f.Close)

	account, aliases, settings, host, address, username := newTestAccountAndSettings(f, 12, 120*time.Millisecond)
	const password = "secret"

	// 1. Seed a reused pooled connection whose server goes black-hole on SELECT/EXAMINE.
	staleClientConn, staleServerConn := net.Pipe()
	t.Cleanup(func() { _ = staleServerConn.Close() })
	staleSelectSeen := make(chan struct{}, 1)
	go func() {
		_, _ = fmt.Fprint(staleServerConn, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		r := bufio.NewReader(staleServerConn)
		line, err := r.ReadString('\n')
		if err == nil && (strings.Contains(line, "EXAMINE") || strings.Contains(line, "SELECT")) {
			select {
			case staleSelectSeen <- struct{}{}:
			default:
			}
		}
		// Simulate TCP half-open black hole: never reply until client closes.
		buf := make([]byte, 64)
		for {
			if _, err := staleServerConn.Read(buf); err != nil {
				return
			}
		}
	}()
	pooled, staleClient, _ := seedReusedPooledClient(t, f, account.ID, address, host, username, password, staleClientConn)

	// 2. Intercept fresh dials so the single automatic rebuild connects to a healthy fake server.
	var dialCount atomic.Int32
	prevDialer := archiveIMAPDialer
	archiveIMAPDialer = func(ctx context.Context, addr, srv string, s fetchSettings) (*imapclient.Client, error) {
		dialCount.Add(1)
		cConn, sConn := net.Pipe()
		t.Cleanup(func() { _ = sConn.Close() })
		go func() {
			defer sConn.Close()
			_, _ = fmt.Fprint(sConn, "* OK [CAPABILITY IMAP4rev1] fresh ready\r\n")
			r := bufio.NewReader(sConn)
			for {
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
				switch {
				case strings.HasPrefix(cmd, "LOGIN "):
					_, _ = fmt.Fprintf(sConn, "%s OK logged in\r\n", tag)
				case strings.HasPrefix(cmd, "EXAMINE "), strings.HasPrefix(cmd, "SELECT "):
					_, _ = fmt.Fprintf(sConn, "* 10 EXISTS\r\n* OK [UIDVALIDITY 42] ok\r\n* OK [UIDNEXT 11] ok\r\n%s OK [READ-ONLY] selected\r\n", tag)
				default:
					_, _ = fmt.Fprintf(sConn, "%s OK\r\n", tag)
				}
			}
		}()
		wrapped := &idleDeadlineConn{Conn: cConn}
		if s.connection != nil {
			s.connection.mu.Lock()
			s.connection.conn = wrapped
			s.connection.mu.Unlock()
		}
		if slot, ok := ctx.Value(archiveConnSlotKey{}).(*archiveConnSlot); ok && slot != nil {
			slot.set(wrapped)
		}
		return imapclient.New(wrapped, nil), nil
	}
	t.Cleanup(func() { archiveIMAPDialer = prevDialer })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	prevState := &domain.IMAPSyncState{
		AccountID:   account.ID,
		UIDValidity: 42,
		LastUID:     10,
	}

	started := time.Now()
	res, err := f.fetchArchiveIncremental(ctx, account, password, aliases, prevState, nil, settings)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("fetchArchiveIncremental failed after half-open reused SELECT: %v (elapsed=%v)", err, elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("half-open recovery took %v, expected well below 5s outer ctx", elapsed)
	}
	select {
	case <-staleSelectSeen:
	default:
		t.Fatal("expected initial SELECT to be attempted on reused connection")
	}
	if got := dialCount.Load(); got != 1 {
		t.Fatalf("fresh dial count = %d, want 1 (single rebuild)", got)
	}
	select {
	case <-staleClient.Closed():
	case <-time.After(time.Second):
		t.Fatal("stale half-open client was not closed")
	}
	if res.ConnectionReused {
		t.Fatal("expected ConnectionReused=false after rebuilding fresh connection")
	}
	if res.State.UIDValidity != 42 || res.State.LastUID != 10 {
		t.Fatalf("unexpected sync state: %+v", res.State)
	}

	// Verify activeTimeout was cleared before returning the healthy rebuilt connection to the pool.
	pooled.mu.Lock()
	rebuiltConn := pooled.conn
	rebuiltClient := pooled.client
	pooled.mu.Unlock()
	if rebuiltConn == nil || rebuiltClient == nil || rebuiltClient == staleClient {
		t.Fatal("expected healthy rebuilt connection stored in pool")
	}
	rebuiltConn.mu.Lock()
	remainingTimeout := rebuiltConn.activeTimeout
	rebuiltConn.mu.Unlock()
	if remainingTimeout != 0 {
		t.Fatalf("rebuilt pooled conn activeTimeout = %v, want 0", remainingTimeout)
	}
}

func TestArchiveFetchIncremental_ReusedHalfOpenNoReconnectOnParentCancel(t *testing.T) {
	f := NewFetcher()
	f.IMAPTimeout = time.Second
	t.Cleanup(f.Close)

	account, aliases, settings, host, address, username := newTestAccountAndSettings(f, 14, time.Second)
	const password = "secret"

	staleClientConn, staleServerConn := net.Pipe()
	t.Cleanup(func() { _ = staleServerConn.Close() })
	selectSeen := make(chan struct{}, 1)
	go func() {
		_, _ = fmt.Fprint(staleServerConn, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		r := bufio.NewReader(staleServerConn)
		_, _ = r.ReadString('\n')
		close(selectSeen)
		buf := make([]byte, 64)
		for {
			if _, err := staleServerConn.Read(buf); err != nil {
				return
			}
		}
	}()
	seedReusedPooledClient(t, f, account.ID, address, host, username, password, staleClientConn)

	var dialCount atomic.Int32
	prevDialer := archiveIMAPDialer
	archiveIMAPDialer = func(context.Context, string, string, fetchSettings) (*imapclient.Client, error) {
		dialCount.Add(1)
		return nil, errors.New("unexpected reconnect")
	}
	t.Cleanup(func() { archiveIMAPDialer = prevDialer })

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-selectSeen
		cancel()
	}()
	_, err := f.fetchArchiveIncremental(ctx, account, password, aliases, nil, nil, settings)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if dialCount.Load() != 0 {
		t.Fatalf("expected 0 reconnect dials on caller cancel, got %d", dialCount.Load())
	}
}

func TestArchiveFetchIncremental_ActiveReadPhaseHalfOpenTimeout(t *testing.T) {
	for _, tc := range []struct {
		name   string
		pooled bool
	}{
		{name: "pooled", pooled: true},
		{name: "unpooled", pooled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := NewFetcher()
			f.IMAPTimeout = 100 * time.Millisecond
			t.Cleanup(f.Close)

			account, aliases, settings, _, _, _ := newTestAccountAndSettings(f, 15, 100*time.Millisecond)
			if !tc.pooled {
				settings.pool = nil
				settings.connection = nil
			}
			const password = "secret"

			var dialedClient *imapclient.Client
			searchSeen := make(chan struct{}, 1)
			prevDialer := archiveIMAPDialer
			archiveIMAPDialer = func(ctx context.Context, addr, srv string, s fetchSettings) (*imapclient.Client, error) {
				cConn, sConn := net.Pipe()
				t.Cleanup(func() { _ = sConn.Close() })
				go func() {
					defer sConn.Close()
					_, _ = fmt.Fprint(sConn, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
					r := bufio.NewReader(sConn)
					for {
						line, err := r.ReadString('\n')
						if err != nil {
							return
						}
						tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
						switch {
						case strings.HasPrefix(cmd, "LOGIN "):
							_, _ = fmt.Fprintf(sConn, "%s OK logged in\r\n", tag)
						case strings.HasPrefix(cmd, "EXAMINE "), strings.HasPrefix(cmd, "SELECT "):
							_, _ = fmt.Fprintf(sConn, "* 5 EXISTS\r\n* OK [UIDVALIDITY 77] ok\r\n* OK [UIDNEXT 15] ok\r\n%s OK [READ-ONLY] selected\r\n", tag)
						case strings.HasPrefix(cmd, "UID SEARCH"):
							select {
							case searchSeen <- struct{}{}:
							default:
							}
							// Black-hole during active read phase: never respond until closed.
							buf := make([]byte, 64)
							for {
								if _, err := sConn.Read(buf); err != nil {
									return
								}
							}
						default:
							_, _ = fmt.Fprintf(sConn, "%s OK\r\n", tag)
						}
					}
				}()
				wrapped := &idleDeadlineConn{Conn: cConn}
				if s.connection != nil {
					s.connection.mu.Lock()
					s.connection.conn = wrapped
					s.connection.mu.Unlock()
				}
				if slot, ok := ctx.Value(archiveConnSlotKey{}).(*archiveConnSlot); ok && slot != nil {
					slot.set(wrapped)
				}
				dialedClient = imapclient.New(wrapped, nil)
				return dialedClient, nil
			}
			t.Cleanup(func() { archiveIMAPDialer = prevDialer })

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			prevState := &domain.IMAPSyncState{
				AccountID:   account.ID,
				UIDValidity: 77,
				LastUID:     10,
			}

			started := time.Now()
			_, err := f.fetchArchiveIncremental(ctx, account, password, aliases, prevState, nil, settings)
			elapsed := time.Since(started)
			if err == nil {
				t.Fatal("expected timeout error during black-hole UID SEARCH, got nil")
			}
			select {
			case <-searchSeen:
			default:
				t.Fatal("expected UID SEARCH command to reach server before timeout")
			}
			if elapsed > 2*time.Second {
				t.Fatalf("read phase hung for %v, expected activeIOTimeout (~200ms) well below 5s outer ctx", elapsed)
			}
			if !isTimeoutError(err) && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected timeout error, got: %v", err)
			}
			if dialedClient == nil {
				t.Fatal("expected dialer to be invoked")
			}
			select {
			case <-dialedClient.Closed():
			case <-time.After(time.Second):
				t.Fatal("black-hole client was not closed on active read timeout")
			}
			if tc.pooled {
				f.connections.mu.Lock()
				session := f.connections.sessions[account.ID]
				f.connections.mu.Unlock()
				if session != nil {
					session.mu.Lock()
					kept := session.client
					session.mu.Unlock()
					if kept != nil {
						t.Fatal("expected timed-out bad connection to be discarded from pool")
					}
				}
			}
		})
	}
}
