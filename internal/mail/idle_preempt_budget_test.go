package mail

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"

	"icloud-api/internal/domain"
)

func TestActiveIdleRenewIntervalIsRFC2177Safe(t *testing.T) {
	if activeIdleRenewInterval < 3*time.Minute || activeIdleRenewInterval > 10*time.Minute {
		t.Fatalf("activeIdleRenewInterval = %v, want within RFC 2177 safe window [3m, 10m]", activeIdleRenewInterval)
	}
}

func TestIdlePreemptImmediateDoneAndRelease(t *testing.T) {
	prevResume := idlePreemptResumeDelay
	idlePreemptResumeDelay = 80 * time.Millisecond
	t.Cleanup(func() { idlePreemptResumeDelay = prevResume })

	f := NewFetcher()
	f.IMAPTimeout = 2 * time.Second

	account := domain.Account{
		ID:           81,
		Enabled:      true,
		MailboxType:  domain.MailboxTypeCustom,
		IMAPHost:     "imap.example.test",
		IMAPPort:     993,
		IMAPUsername: "preempt@example.test",
	}
	host, address, username, err := accountEndpoint(account)
	if err != nil {
		t.Fatalf("accountEndpoint: %v", err)
	}

	idleEntered := make(chan int, 4)
	doneReceived := make(chan struct{}, 4)
	var idleCount atomic.Int32

	clientConn, serverConn := net.Pipe()
	_ = serverConn.SetDeadline(time.Now().Add(5 * time.Second))
	go func() {
		defer serverConn.Close()
		_, _ = fmt.Fprint(serverConn, "* PREAUTH [CAPABILITY IMAP4rev1 IDLE] ready\r\n")
		r := bufio.NewReader(serverConn)
		var idleTag string
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			trimmed := strings.TrimSpace(line)
			if trimmed == "DONE" {
				select {
				case doneReceived <- struct{}{}:
				default:
				}
				_, _ = fmt.Fprintf(serverConn, "%s OK idle terminated\r\n", idleTag)
				idleTag = ""
				continue
			}
			tag, cmd, _ := strings.Cut(trimmed, " ")
			switch {
			case strings.HasPrefix(cmd, "EXAMINE"), strings.HasPrefix(cmd, "SELECT"):
				_, _ = fmt.Fprintf(serverConn, "* 0 EXISTS\r\n* OK [UIDVALIDITY 11] ok\r\n* OK [UIDNEXT 1] ok\r\n%s OK selected\r\n", tag)
			case cmd == "IDLE":
				idleTag = tag
				_, _ = fmt.Fprint(serverConn, "+ idling\r\n")
				idleEntered <- int(idleCount.Add(1))
			default:
				_, _ = fmt.Fprintf(serverConn, "%s OK\r\n", tag)
			}
		}
	}()

	wrappedConn := &idleDeadlineConn{Conn: clientConn}
	imapClient := imapclient.New(wrappedConn, nil)
	pooled, err := f.connections.acquire(account.ID, false)
	if err != nil {
		t.Fatalf("acquire pooled session: %v", err)
	}
	pooled.mu.Lock()
	pooled.client = imapClient
	pooled.conn = wrappedConn
	pooled.identity = sha256.Sum256([]byte(fmt.Sprintf("%q", []string{address, host, username, "secret", ""})))
	pooled.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	watchErr := make(chan error, 1)
	go func() {
		watchErr <- f.WatchMailbox(WithActiveMailboxWatch(ctx), account, "secret", nil)
	}()

	select {
	case n := <-idleEntered:
		if n != 1 {
			t.Fatalf("first IDLE count = %d, want 1", n)
		}
	case err := <-watchErr:
		t.Fatalf("WatchMailbox exited before entering IDLE: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WatchMailbox to enter IDLE")
	}

	// Trigger non-blocking preemption: watcher must send DONE and release session.slot within milliseconds.
	start := time.Now()
	pooled.notifyPreemptIdle()

	select {
	case <-doneReceived:
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("preempt DONE took %v, want millisecond-level response", elapsed)
		}
	case err := <-watchErr:
		t.Fatalf("WatchMailbox exited during preemption: %v", err)
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for DONE after preemptIdle notification")
	}

	// Verify session.slot is immediately available for a demand fetch.
	select {
	case pooled.slot <- struct{}{}:
		<-pooled.slot
	case <-time.After(200 * time.Millisecond):
		t.Fatal("session.slot was not released promptly after preemptIdle")
	}

	// When no demand fetch claims the slot, the watcher must automatically resume IDLE.
	select {
	case n := <-idleEntered:
		if n != 2 {
			t.Fatalf("resumed IDLE count = %d, want 2", n)
		}
	case err := <-watchErr:
		t.Fatalf("WatchMailbox exited before resuming IDLE: %v", err)
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for WatchMailbox to resume IDLE after unclaimed preemption")
	}

	cancel()
	<-watchErr
	f.Close()
}

func TestAcquireArchiveLeaseSetupBudgetStartsAfterSlotAcquired(t *testing.T) {
	f := NewFetcher()
	defer f.Close()

	account := domain.Account{
		ID:           82,
		Enabled:      true,
		MailboxType:  domain.MailboxTypeCustom,
		IMAPHost:     "imap.example.test",
		IMAPPort:     993,
		IMAPUsername: "budget@example.test",
	}
	host, address, username, err := accountEndpoint(account)
	if err != nil {
		t.Fatalf("accountEndpoint: %v", err)
	}

	// 1. Holding session.slot longer than setupBudget must NOT burn setupBudget once released.
	t.Run("wait_for_slot_does_not_burn_setup_budget", func(t *testing.T) {
		clientConn, serverConn := net.Pipe()
		defer serverConn.Close()
		_ = serverConn.SetDeadline(time.Now().Add(4 * time.Second))
		go func() {
			_, _ = fmt.Fprint(serverConn, "* PREAUTH [CAPABILITY IMAP4rev1 IDLE] ready\r\n")
			_, _ = bufio.NewReader(serverConn).ReadString('\n')
		}()

		wrapped := &idleDeadlineConn{Conn: clientConn}
		hotClient := imapclient.New(wrapped, nil)
		defer hotClient.Close()

		pooled, err := f.connections.acquire(account.ID, false)
		if err != nil {
			t.Fatalf("acquire pooled session: %v", err)
		}
		pooled.mu.Lock()
		pooled.client = hotClient
		pooled.conn = wrapped
		pooled.identity = sha256.Sum256([]byte(fmt.Sprintf("%q", []string{address, host, username, "secret", ""})))
		pooled.mu.Unlock()

		// Occupy session.slot for 220ms (> 120ms setupBudget).
		pooled.slot <- struct{}{}
		go func() {
			time.Sleep(220 * time.Millisecond)
			<-pooled.slot
		}()

		settings := f.settings()
		settings.timeout = 120 * time.Millisecond

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		lease, err := acquireArchiveLease(ctx, account.ID, address, host, username, "secret", settings)
		if err != nil {
			t.Fatalf("acquireArchiveLease failed even though slot wait should not consume setupBudget: %v", err)
		}
		if !lease.reused {
			lease.release(false)
			t.Fatal("expected hot client reuse after slot release")
		}
		lease.release(true)
	})

	// 2. Once session.slot IS acquired, exceeding setupBudget during setup must still time out promptly.
	t.Run("setup_after_slot_acquired_enforces_budget", func(t *testing.T) {
		accountID := int64(83)
		clientConn, serverConn := net.Pipe()
		defer serverConn.Close()
		_ = serverConn.SetDeadline(time.Now().Add(4 * time.Second))
		idleReady := make(chan struct{})
		go func() {
			_, _ = fmt.Fprint(serverConn, "* PREAUTH [CAPABILITY IMAP4rev1 IDLE] ready\r\n")
			r := bufio.NewReader(serverConn)
			line, err := r.ReadString('\n')
			if err != nil || !strings.HasSuffix(line, " IDLE\r\n") {
				return
			}
			_, _ = fmt.Fprint(serverConn, "+ idling\r\n")
			close(idleReady)
			// Read DONE and deliberately stall without sending the tagged OK.
			_, _ = r.ReadString('\n')
			time.Sleep(2 * time.Second)
		}()

		wrapped := &idleDeadlineConn{Conn: clientConn}
		stalledClient := imapclient.New(wrapped, nil)
		defer stalledClient.Close()

		pooled, err := f.connections.acquire(accountID, false)
		if err != nil {
			t.Fatalf("acquire pooled session: %v", err)
		}
		pooled.mu.Lock()
		pooled.client = stalledClient
		pooled.conn = wrapped
		pooled.watching = true
		pooled.identity = sha256.Sum256([]byte(fmt.Sprintf("%q", []string{address, host, username, "secret", ""})))
		pooled.mu.Unlock()
		if err := pooled.startIdle(stalledClient, 2*time.Second); err != nil {
			t.Fatalf("startIdle: %v", err)
		}
		<-idleReady

		settings := f.settings()
		settings.timeout = 120 * time.Millisecond

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		started := time.Now()
		_, err = acquireArchiveLease(ctx, accountID, address, host, username, "secret", settings)
		elapsed := time.Since(started)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded when stalled after slot acquisition, got %v", err)
		}
		if elapsed > 800*time.Millisecond {
			t.Fatalf("setupBudget took %v, expected prompt timeout around 120ms", elapsed)
		}
	})
}
