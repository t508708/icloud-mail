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

func TestEvictAllIdleConnectionsIdempotent(t *testing.T) {
	f := NewFetcher()
	s1, err := f.connections.acquire(101, false)
	if err != nil {
		t.Fatalf("acquire 101: %v", err)
	}
	s2, err := f.connections.acquire(102, false)
	if err != nil {
		t.Fatalf("acquire 102: %v", err)
	}

	f.EvictAllIdleConnections()
	// Calling twice must remain safe and idempotent.
	f.EvictAllIdleConnections()

	f.connections.mu.Lock()
	remaining := len(f.connections.sessions)
	f.connections.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected 0 pooled sessions after EvictAllIdleConnections, got %d", remaining)
	}
	if s1.ctx.Err() == nil || s2.ctx.Err() == nil {
		t.Fatal("expected evicted sessions to have canceled contexts")
	}
}

func TestRenewIdleBlockedByEgressGuardClosesSession(t *testing.T) {
	errPanic := errors.New("PANIC_STOP_ACTIVE")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clientConn, serverConn := net.Pipe()
	defer serverConn.Close()

	session := &activeConnection{
		ctx:      ctx,
		cancel:   cancel,
		conn:     &idleDeadlineConn{Conn: clientConn},
		watching: true,
		slot:     make(chan struct{}, 1),
		events:   make(chan struct{}, 1),
	}
	settings := fetchSettings{
		timeout: time.Second,
		egressGuard: func(_ context.Context, accountID int64) error {
			if accountID != 77 {
				t.Errorf("unexpected guard accountID=%d", accountID)
			}
			return errPanic
		},
	}

	err := session.renewIdle(context.Background(), 77, settings)
	if !errors.Is(err, errPanic) {
		t.Fatalf("renewIdle err = %v, want %v", err, errPanic)
	}
	if session.ctx.Err() == nil {
		t.Fatal("expected session context to be canceled when egressGuard blocks renewIdle")
	}
}

func TestWatchMailboxExitsImmediatelyOnPanicStopGuard(t *testing.T) {
	prevInterval := idleGuardCheckInterval
	idleGuardCheckInterval = 15 * time.Millisecond
	t.Cleanup(func() { idleGuardCheckInterval = prevInterval })

	errPanic := errors.New("PANIC_STOP_ACTIVE")
	var blocked atomic.Bool

	f := NewFetcher()
	f.IMAPTimeout = 2 * time.Second
	f.SetEgressGuard(func(_ context.Context, _ int64) error {
		if blocked.Load() {
			return errPanic
		}
		return nil
	})

	account := domain.Account{
		ID:           55,
		Enabled:      true,
		MailboxType:  domain.MailboxTypeCustom,
		IMAPHost:     "imap.example.test",
		IMAPPort:     993,
		IMAPUsername: "user@example.test",
	}
	host, address, username, err := accountEndpoint(account)
	if err != nil {
		t.Fatalf("accountEndpoint: %v", err)
	}

	inIdle := make(chan struct{})
	connClosed := make(chan struct{})
	clientConn, serverConn := net.Pipe()
	_ = serverConn.SetDeadline(time.Now().Add(4 * time.Second))
	go func() {
		defer close(connClosed)
		defer serverConn.Close()
		_, _ = fmt.Fprint(serverConn, "* PREAUTH [CAPABILITY IMAP4rev1 IDLE] ready\r\n")
		r := bufio.NewReader(serverConn)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			switch {
			case strings.HasPrefix(cmd, "EXAMINE"), strings.HasPrefix(cmd, "SELECT"):
				_, _ = fmt.Fprintf(serverConn, "* 0 EXISTS\r\n* OK [UIDVALIDITY 11] ok\r\n* OK [UIDNEXT 1] ok\r\n%s OK selected\r\n", tag)
			case cmd == "IDLE":
				_, _ = fmt.Fprint(serverConn, "+ idling\r\n")
				select {
				case <-inIdle:
				default:
					close(inIdle)
				}
			case line == "DONE\r\n":
				return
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
	errCh := make(chan error, 1)
	go func() {
		errCh <- f.WatchMailbox(ctx, account, "secret", nil)
	}()

	select {
	case <-inIdle:
	case err := <-errCh:
		t.Fatalf("WatchMailbox exited before entering IDLE: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WatchMailbox to enter IDLE")
	}

	blocked.Store(true)
	select {
	case err := <-errCh:
		if !errors.Is(err, errPanic) {
			t.Fatalf("WatchMailbox err = %v, want %v", err, errPanic)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WatchMailbox did not exit promptly after PanicStop activated")
	}
	select {
	case <-connClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("underlying IMAP connection was not closed after PanicStop")
	}
}

func TestJunkMailboxCacheMinHeapEvictsOldestEntry(t *testing.T) {
	var cache junkMailboxCache
	base := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)

	// Fill to capacity with monotonically increasing timestamps.
	for i := 0; i < maxJunkMailboxEntries; i++ {
		cache.set(junkCacheKey{accountID: int64(i + 1), host: "imap.example.test"}, junkCacheEntry{
			mailboxName: "Junk",
			uidValidity: 10,
			lastUID:     uint32(i + 1),
			updatedAt:   base.Add(time.Duration(i) * time.Second),
		})
	}
	// Refresh account 1 so account 2 becomes the oldest entry in the min-heap.
	refreshedKey := junkCacheKey{accountID: 1, host: "imap.example.test"}
	cache.set(refreshedKey, junkCacheEntry{
		mailboxName: "Junk",
		uidValidity: 10,
		lastUID:     999,
		updatedAt:   base.Add(time.Duration(maxJunkMailboxEntries+100) * time.Second),
	})

	// Insert one more entry; capacity must remain bounded and account 2 must be evicted.
	newestKey := junkCacheKey{accountID: int64(maxJunkMailboxEntries + 1), host: "imap.example.test"}
	cache.set(newestKey, junkCacheEntry{
		mailboxName: "Junk",
		uidValidity: 10,
		lastUID:     1,
		updatedAt:   base.Add(time.Duration(maxJunkMailboxEntries+200) * time.Second),
	})

	if len(cache.entries) != maxJunkMailboxEntries || len(cache.order) != maxJunkMailboxEntries {
		t.Fatalf("unexpected cache size: entries=%d heap=%d want=%d", len(cache.entries), len(cache.order), maxJunkMailboxEntries)
	}
	if _, ok := cache.get(junkCacheKey{accountID: 2, host: "imap.example.test"}); ok {
		t.Fatal("expected oldest untouched entry (account 2) to be evicted")
	}
	if entry, ok := cache.get(refreshedKey); !ok || entry.lastUID != 999 {
		t.Fatalf("expected refreshed entry (account 1) to stay cached, got ok=%v entry=%+v", ok, entry)
	}
	if _, ok := cache.get(newestKey); !ok {
		t.Fatal("expected newly inserted entry to be present")
	}
}

func TestArchiveRecentJunkClearsCursorOnStaleCachedMailbox(t *testing.T) {
	conn, peer := net.Pipe()
	_ = peer.SetDeadline(time.Now().Add(4 * time.Second))
	client := imapclient.New(conn, nil)
	defer client.Close()
	defer peer.Close()

	header := "Delivered-To: code@example.org\r\nSubject: Verification code\r\n\r\n"
	raw := header + "Your code 778899\r\n"
	fetch := func(section, data string) string {
		return fmt.Sprintf("* 1 FETCH (UID 8 INTERNALDATE \"20-Dec-2026 01:02:00 +0000\" RFC822.SIZE %d BODY[%s] {%d}\r\n%s)\r\n", len(raw), section, len(data), data)
	}

	var observedSearchCmd string
	go func() {
		defer peer.Close()
		_, _ = fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1 SPECIAL-USE] ready\r\n")
		r := bufio.NewReader(peer)
		steps := []struct {
			expect string
			reply  func(tag string) string
		}{
			{"EXAMINE OldJunk", func(tag string) string { return tag + " NO [TRYCREATE] mailbox renamed\r\n" }},
			{"LIST ", func(tag string) string {
				return "* LIST (\\Junk) \"/\" \"NewJunk\"\r\n" + tag + " OK list done\r\n"
			}},
			{"EXAMINE NewJunk", func(tag string) string {
				// Intentionally reuse the exact same UIDVALIDITY=7 and UIDNEXT=11 (upper=10)
				// as the stale cached mailbox. Without clearing hasCached, lastUID=10 >= upper
				// would skip UID 8 completely!
				return "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] gen\r\n* OK [UIDNEXT 11] next\r\n" + tag + " OK examine done\r\n"
			}},
			{"UID SEARCH ", func(tag string) string { return "* SEARCH 8\r\n" + tag + " OK search done\r\n" }},
			{"UID FETCH ", func(tag string) string { return fetch("HEADER", header) + tag + " OK fetch hdr\r\n" }},
			{"UID FETCH ", func(tag string) string { return fetch("", raw) + tag + " OK fetch body\r\n" }},
		}
		for _, step := range steps {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			if strings.HasPrefix(cmd, "UID SEARCH ") {
				observedSearchCmd = cmd
			}
			if !strings.HasPrefix(cmd, step.expect) && !(step.expect == "EXAMINE OldJunk" && strings.Contains(cmd, "OldJunk")) && !(step.expect == "EXAMINE NewJunk" && strings.Contains(cmd, "NewJunk")) {
				return
			}
			_, _ = fmt.Fprint(peer, step.reply(tag))
		}
	}()

	f := NewFetcher()
	f.ArchiveTempDir = t.TempDir()
	account := domain.Account{ID: 9, Enabled: true, MailboxType: domain.MailboxTypeCustom, IMAPUsername: "user@example.org"}
	aliases := []domain.Alias{{ID: 2, AccountID: 9, Enabled: true, Address: "code@example.org"}}
	inbox := domain.IMAPSyncState{AccountID: 9, UIDValidity: 7, LastUID: 10, UpdatedAt: time.Date(2026, 12, 20, 1, 3, 0, 0, time.UTC)}
	settings := f.settings()
	cacheKey := junkCacheKey{accountID: 9, host: "example.org", username: "user@example.org"}
	settings.junkCache.set(cacheKey, junkCacheEntry{
		mailboxName: "OldJunk",
		uidValidity: 7,
		lastUID:     10,
		updatedAt:   inbox.UpdatedAt.Add(-time.Minute),
	})

	var got domain.MailboxSyncResult
	ctx := WithJunkArchive(context.Background(), func(_ context.Context, _ domain.Account, _ []domain.Alias, result domain.MailboxSyncResult, _ time.Time) error {
		got = result
		return nil
	})
	if err := archiveRecentJunk(ctx, client, account, account, aliases, map[string][]int64{"code@example.org": {2}}, "example.org", inbox, settings, ctx.Value(junkArchiveKey{}).(junkPublisher)); err != nil {
		t.Fatalf("archiveRecentJunk: %v", err)
	}
	if observedSearchCmd == "" {
		t.Fatal("expected UID SEARCH to run after stale cached Junk mailbox failed EXAMINE")
	}
	if len(got.ArchivedMessages) != 1 || got.ArchivedMessages[0].UID != 8 || got.ArchivedMessages[0].OTP != "778899" {
		t.Fatalf("expected rediscovered Junk message UID=8 OTP=778899, got %+v", got.ArchivedMessages)
	}
	updated, ok := settings.junkCache.get(cacheKey)
	if !ok || updated.mailboxName != "NewJunk" || updated.lastUID != 10 {
		t.Fatalf("unexpected updated junk cache entry: ok=%v entry=%+v", ok, updated)
	}
}

func TestArchiveRecentJunkOverLimitAdvancesContiguousCursorOnly(t *testing.T) {
	conn, peer := net.Pipe()
	_ = peer.SetDeadline(time.Now().Add(4 * time.Second))
	client := imapclient.New(conn, nil)
	defer client.Close()
	defer peer.Close()

	hdr5 := "Delivered-To: code@example.org\r\nSubject: Code 1\r\n\r\n"
	raw5 := hdr5 + "Your code 111111\r\n"
	hdr8 := "Delivered-To: code@example.org\r\nSubject: Code 2\r\n\r\n"
	raw8 := hdr8 + "Your code 222222\r\n"
	fetchResp := func(seq int, uid uint32, section, data string, size int) string {
		return fmt.Sprintf("* %d FETCH (UID %d INTERNALDATE \"20-Dec-2026 01:02:00 +0000\" RFC822.SIZE %d BODY[%s] {%d}\r\n%s)\r\n", seq, uid, size, section, len(data), data)
	}

	var fetchedUIDHeaderCmd string
	go func() {
		defer peer.Close()
		_, _ = fmt.Fprint(peer, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		r := bufio.NewReader(peer)
		for step := 0; step < 4; step++ {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			switch step {
			case 0: // EXAMINE Junk
				_, _ = fmt.Fprintf(peer, "* 4 EXISTS\r\n* OK [UIDVALIDITY 9] gen\r\n* OK [UIDNEXT 21] next\r\n%s OK examine\r\n", tag)
			case 1: // UID SEARCH returns 4 candidates while limit=2
				_, _ = fmt.Fprintf(peer, "* SEARCH 5 8 12 18\r\n%s OK search\r\n", tag)
			case 2: // UID FETCH headers (must request only 5 and 8, never 12/18)
				fetchedUIDHeaderCmd = cmd
				_, _ = fmt.Fprint(peer,
					fetchResp(1, 5, "HEADER", hdr5, len(raw5))+
						fetchResp(2, 8, "HEADER", hdr8, len(raw8))+
						tag+" OK fetch hdr\r\n")
			case 3: // UID FETCH bodies
				_, _ = fmt.Fprint(peer,
					fetchResp(1, 5, "", raw5, len(raw5))+
						fetchResp(2, 8, "", raw8, len(raw8))+
						tag+" OK fetch body\r\n")
			}
		}
	}()

	f := NewFetcher()
	f.ArchiveTempDir = t.TempDir()
	f.MaxIncrementalCandidates = 2
	account := domain.Account{ID: 12, Enabled: true, MailboxType: domain.MailboxTypeCustom, IMAPUsername: "u@example.org"}
	aliases := []domain.Alias{{ID: 3, AccountID: 12, Enabled: true, Address: "code@example.org"}}
	inbox := domain.IMAPSyncState{AccountID: 12, UIDValidity: 3, LastUID: 10, UpdatedAt: time.Date(2026, 12, 20, 1, 3, 0, 0, time.UTC)}
	settings := f.settings()
	cacheKey := junkCacheKey{accountID: 12, host: "example.org", username: "u@example.org"}

	var got domain.MailboxSyncResult
	ctx := WithJunkArchive(context.Background(), func(_ context.Context, _ domain.Account, _ []domain.Alias, result domain.MailboxSyncResult, _ time.Time) error {
		got = result
		return nil
	})
	if err := archiveRecentJunk(ctx, client, account, account, aliases, map[string][]int64{"code@example.org": {3}}, "example.org", inbox, settings, ctx.Value(junkArchiveKey{}).(junkPublisher)); err != nil {
		t.Fatalf("archiveRecentJunk: %v", err)
	}
	if strings.Contains(fetchedUIDHeaderCmd, "12") || strings.Contains(fetchedUIDHeaderCmd, "18") {
		t.Fatalf("expected only oldest contiguous batch (5,8), got command: %s", fetchedUIDHeaderCmd)
	}
	if got.State.LastUID != 8 {
		t.Fatalf("published LastUID = %d, want 8 (must not skip to upper=20)", got.State.LastUID)
	}
	cached, ok := settings.junkCache.get(cacheKey)
	if !ok || cached.lastUID != 8 {
		t.Fatalf("cached lastUID = %d (ok=%v), want 8 so UIDs 12 and 18 are fetched next round", cached.lastUID, ok)
	}
}
