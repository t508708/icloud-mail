package publicimap

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"

	"icloud-api/internal/domain"
)

type snapshotAndStatusFixture struct {
	*mailboxFixture
	snapshotCalls       atomic.Int32
	statusCalls         atomic.Int32
	legacyCalls         atomic.Int32
	snapshotUIDValidity uint32
	snapshotNext        uint32
	statusTotal         int
	statusUnseen        int
	statusUIDValidity   uint32
	statusUIDNext       uint32
	statusBytes         int64
}

func (f *snapshotAndStatusFixture) ListPublicMailboxMessages(ctx context.Context, id int64, limit int) ([]domain.ArchivedMailboxMessage, map[uint32]bool, error) {
	f.legacyCalls.Add(1)
	return f.mailboxFixture.ListPublicMailboxMessages(ctx, id, limit)
}

func (f *snapshotAndStatusFixture) ListPublicMailboxMessagesSnapshot(_ context.Context, id int64, limit int) ([]domain.ArchivedMailboxMessage, map[uint32]bool, uint32, uint32, error) {
	f.snapshotCalls.Add(1)
	if id != f.binding.Alias.ID {
		return nil, nil, 0, 0, fmt.Errorf("wrong alias %d", id)
	}
	f.limit = limit
	uidValidity := f.snapshotUIDValidity
	if uidValidity == 0 {
		uidValidity = f.binding.Alias.MailboxUIDValidity
	}
	return append([]domain.ArchivedMailboxMessage(nil), f.messages...), f.seen, uidValidity, f.snapshotNext, nil
}

func (f *snapshotAndStatusFixture) GetPublicMailboxStatusCounts(_ context.Context, id int64) (int, int, uint32, uint32, int64, error) {
	f.statusCalls.Add(1)
	if id != f.binding.Alias.ID {
		return 0, 0, 0, 0, 0, fmt.Errorf("wrong alias %d", id)
	}
	uidValidity := f.statusUIDValidity
	if uidValidity == 0 {
		uidValidity = f.binding.Alias.MailboxUIDValidity
	}
	return f.statusTotal, f.statusUnseen, uidValidity, f.statusUIDNext, f.statusBytes, nil
}

func TestSessionUsesSnapshotAndLightweightStatusCounts(t *testing.T) {
	base := newMailboxFixture()
	base.binding.Alias.MailboxUIDNext = 8
	base.messages = []domain.ArchivedMailboxMessage{
		{MailboxUID: 3, Subject: "Evicted", ContentState: domain.ArchiveContentEvicted, ContentBytes: 9999},
		{MailboxUID: 7, Subject: "Missing", ContentState: domain.ArchiveContentMissing, ContentBytes: 8888},
		{MailboxUID: 9, Subject: "Metadata", ContentState: domain.ArchiveContentMetadata, ContentBytes: 0},
	}
	base.seen = map[uint32]bool{3: true}

	fix := &snapshotAndStatusFixture{
		mailboxFixture: base,
		snapshotNext:   10,
		statusTotal:    3,
		statusUnseen:   2,
		statusUIDNext:  10,
		statusBytes:    18887,
	}

	s := NewSession(fix, nil)
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Login(base.binding.Alias.Address, "fixture"); err != nil {
		t.Fatal(err)
	}

	// Unselected STATUS without Size must use lightweight GetPublicMailboxStatusCounts without listing messages.
	st, err := s.Status("INBOX", &imap.StatusOptions{
		NumMessages: true,
		NumUnseen:   true,
		UIDNext:     true,
		UIDValidity: true,
	})
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if fix.statusCalls.Load() != 1 || fix.snapshotCalls.Load() != 0 || fix.legacyCalls.Load() != 0 {
		t.Fatalf("unexpected repo calls on STATUS: status=%d snapshot=%d legacy=%d",
			fix.statusCalls.Load(), fix.snapshotCalls.Load(), fix.legacyCalls.Load())
	}
	if *st.NumMessages != 3 || *st.NumUnseen != 2 || st.UIDNext != 10 {
		t.Fatalf("unexpected STATUS data: %+v", st)
	}

	// Unselected STATUS with Size must compute servable size via messageSize (matching FETCH RFC822.SIZE),
	// rather than summing raw DB content_bytes for evicted/missing/metadata placeholders.
	stSize, err := s.Status("INBOX", &imap.StatusOptions{
		NumMessages: true,
		UIDNext:     true,
		UIDValidity: true,
		Size:        true,
	})
	if err != nil {
		t.Fatalf("Status(Size): %v", err)
	}
	if fix.snapshotCalls.Load() != 1 || fix.statusCalls.Load() != 1 {
		t.Fatalf("STATUS(Size) should use snapshot messageSize path: snapshot=%d status=%d",
			fix.snapshotCalls.Load(), fix.statusCalls.Load())
	}
	var wantSize int64
	for _, msg := range base.messages {
		wantSize += s.messageSize(msg)
	}
	if stSize.Size == nil || *stSize.Size != wantSize || *stSize.Size == fix.statusBytes {
		t.Fatalf("STATUS(Size)=%v want exact messageSize sum=%d (raw DB=%d)", stSize.Size, wantSize, fix.statusBytes)
	}

	// SELECT must use atomic ListPublicMailboxMessagesSnapshot and adopt snapshot UIDNext.
	sel, err := s.Select("INBOX", nil)
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	if fix.snapshotCalls.Load() != 2 || fix.legacyCalls.Load() != 0 {
		t.Fatalf("expected snapshot call on Select: snapshot=%d legacy=%d", fix.snapshotCalls.Load(), fix.legacyCalls.Load())
	}
	if sel.NumMessages != 3 || sel.UIDNext != 10 || sel.FirstUnseenSeqNum != 2 {
		t.Fatalf("unexpected SELECT data: %+v", sel)
	}

	// UIDVALIDITY generation drift between refreshBinding and empty snapshot/status must end session
	// instead of pairing old UIDVALIDITY with new UIDNEXT.
	for _, mode := range []string{"select_empty", "status_empty"} {
		t.Run(mode, func(t *testing.T) {
			driftBase := newMailboxFixture()
			driftBase.binding.Alias.MailboxUIDValidity = 1
			driftBase.binding.Alias.MailboxUIDNext = 5
			driftBase.messages = nil
			driftFix := &snapshotAndStatusFixture{
				mailboxFixture:      driftBase,
				snapshotUIDValidity: 2,
				snapshotNext:        1,
				statusUIDValidity:   2,
				statusUIDNext:       1,
			}
			ds := NewSession(driftFix, nil)
			t.Cleanup(func() { _ = ds.Close() })
			if err := ds.Login(driftBase.binding.Alias.Address, "fixture"); err != nil {
				t.Fatal(err)
			}
			var opErr error
			if mode == "select_empty" {
				_, opErr = ds.Select("INBOX", nil)
			} else {
				_, opErr = ds.Status("INBOX", &imap.StatusOptions{NumMessages: true, UIDNext: true, UIDValidity: true})
			}
			var imapErr *imap.Error
			if !errors.As(opErr, &imapErr) || imapErr.Type != imap.StatusResponseTypeBye {
				t.Fatalf("%s expected BYE on UIDVALIDITY drift, got %v", mode, opErr)
			}
		})
	}
}

func TestTwoPointerRangeIntersectionMatchesBruteForce(t *testing.T) {
	r := newMailboxFixture()
	r.messages = make([]domain.ArchivedMailboxMessage, 0, 120)
	for i := 0; i < 120; i++ {
		// Sparse ascending UIDs: 5, 12, 19, ...
		r.messages = append(r.messages, domain.ArchivedMailboxMessage{
			MailboxUID: uint32(5 + i*7),
		})
	}
	s := r.session(t)
	if _, err := s.Select("INBOX", nil); err != nil {
		t.Fatal(err)
	}

	// Unsorted, overlapping, reversed, and open-ended (*) UID ranges.
	var uidSet imap.UIDSet
	uidSet.AddRange(140, 200)
	uidSet.AddRange(20, 60)
	uidSet.AddRange(50, 90)
	uidSet.AddRange(800, 0) // open-ended to max UID
	uidSet.AddNum(5)

	gotIdx := s.messageIndexes(uidSet)
	var wantIdx []int
	maxUID := s.uids[len(s.uids)-1]
	for i, uid := range s.uids {
		if uid == 5 || (uid >= 20 && uid <= 90) || (uid >= 140 && uid <= 200) || (uid >= 800 && uid <= maxUID) {
			wantIdx = append(wantIdx, i)
		}
	}
	if len(gotIdx) != len(wantIdx) {
		t.Fatalf("UID intersection count=%d want=%d", len(gotIdx), len(wantIdx))
	}
	for i := range wantIdx {
		if gotIdx[i] != wantIdx[i] {
			t.Fatalf("UID intersection[%d]=%d want=%d", i, gotIdx[i], wantIdx[i])
		}
	}

	// Combined top-level UID + SeqNum + nested NOT/OR criteria.
	var seqSet imap.SeqSet
	seqSet.AddRange(10, 30)
	seqSet.AddRange(1, 5)
	var notUID imap.UIDSet
	notUID.AddRange(40, 80)
	criteria := &imap.SearchCriteria{
		UID:    []imap.UIDSet{uidSet},
		SeqNum: []imap.SeqSet{seqSet},
		Not: []imap.SearchCriteria{
			{UID: []imap.UIDSet{notUID}},
		},
	}
	res, err := s.Search(imapserver.NumKindUID, criteria, nil)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	var wantUIDs imap.UIDSet
	for i, uid := range s.uids {
		seq := uint32(i + 1)
		inUID := uid == 5 || (uid >= 20 && uid <= 90) || (uid >= 140 && uid <= 200) || (uid >= 800 && uid <= maxUID)
		inSeq := (seq >= 1 && seq <= 5) || (seq >= 10 && seq <= 30)
		inNot := uid >= 40 && uid <= 80
		if inUID && inSeq && !inNot {
			wantUIDs.AddNum(imap.UID(uid))
		}
	}
	if res.All.String() != wantUIDs.String() {
		t.Fatalf("Search got=%q want=%q", res.All.String(), wantUIDs.String())
	}
}

func TestSearchNestedMultipartLongBodySeparateRawAndDecodeBudgets(t *testing.T) {
	r := newMailboxFixture()
	dir := t.TempDir()

	// Build a 3-level nested multipart message:
	// - 512 KiB base64 binary attachment (must not consume decodeBudget)
	// - 2.5 MiB base64 text/plain body with target keyword at the very end.
	// If raw and decoded budgets were shared/double-charged across multipart layers,
	// a 2.5 MiB body (3.3 MiB base64) would exceed the 4 MiB decodeBudget and truncate!
	attachment := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("A"), 512<<10))
	var plainBuf bytes.Buffer
	plainBuf.Write(bytes.Repeat([]byte("filler line for long multipart body\n"), 70000)) // ~2.52 MiB
	plainBuf.WriteString("FINAL_UNIQUE_TOKEN_982341\n")
	encodedText := base64.StdEncoding.EncodeToString(plainBuf.Bytes())

	raw := strings.Join([]string{
		"Subject: Large Nested Multipart",
		"MIME-Version: 1.0",
		"Content-Type: multipart/mixed; boundary=\"outer\"",
		"",
		"--outer",
		"Content-Type: application/octet-stream",
		"Content-Transfer-Encoding: base64",
		"",
		attachment,
		"--outer",
		"Content-Type: multipart/alternative; boundary=\"inner\"",
		"",
		"--inner",
		"Content-Type: text/plain; charset=utf-8",
		"Content-Transfer-Encoding: base64",
		"",
		encodedText,
		"--inner--",
		"--outer--",
		"",
	}, "\r\n")

	emlPath := filepath.Join(dir, "nested_long.eml")
	if err := os.WriteFile(emlPath, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	r.messages = []domain.ArchivedMailboxMessage{
		{
			MailboxUID:   21,
			ContentState: domain.ArchiveContentAvailable,
			ContentPath:  emlPath,
			ContentBytes: int64(len(raw)),
		},
	}
	s := r.session(t)
	if _, err := s.Select("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	res, err := s.Search(imapserver.NumKindUID, &imap.SearchCriteria{
		Body: []string{"final_unique_token_982341"},
	}, nil)
	if err != nil {
		t.Fatalf("Search nested long multipart: %v", err)
	}
	if res.All.String() != "21" {
		t.Fatalf("expected nested long multipart body to match UID 21, got %q", res.All.String())
	}
}

func TestAuthFailureLimiterResetDoesNotClearIPAggregateBucket(t *testing.T) {
	now := time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC)
	l := newAuthFailures(64)
	attackerIP := "198.51.100.77"

	// Record authFailureLimit-1 failures across different victim addresses.
	for i := 0; i < authFailureLimit-1; i++ {
		l.record(attackerIP, fmt.Sprintf("victim%d@example.org", i), now)
	}
	// A successful login for an attacker-controlled mailbox calls reset().
	// It must only clear the ip+address bucket, NEVER the IP-wide aggregate bucket.
	l.reset(attackerIP, "attacker-own@example.org")

	// One more failure from the same IP must cross authFailureLimit and block the IP.
	l.record(attackerIP, "victim-final@example.org", now.Add(time.Second))
	if l.allowed(attackerIP, "fresh-target@example.org", now.Add(2*time.Second)) {
		t.Fatal("reset() cleared the IP aggregate bucket, allowing brute-force bypass")
	}
}

func TestDemandLimiterCooldownAnchoredAfterCompletion(t *testing.T) {
	var mu sync.Mutex
	current := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return current
	}
	advance := func(d time.Duration) {
		mu.Lock()
		current = current.Add(d)
		mu.Unlock()
	}

	started := make(chan struct{}, 2)
	release := make(chan struct{})
	done := make(chan struct{}, 2)
	var runs atomic.Int32

	limiter := &demandLimiter{
		now: nowFn,
		syncAlias: func(_ context.Context, _ int64) error {
			n := runs.Add(1)
			started <- struct{}{}
			if n == 1 {
				<-release
			}
			done <- struct{}{}
			return nil
		},
	}

	limiter.wake(context.Background(), 42)
	<-started
	// Simulate upstream taking 15s before completing.
	advance(15 * time.Second)
	close(release)
	<-done

	// Wait until demandLimiter goroutine updates l.next[42] after completion.
	deadline := time.Now().Add(time.Second)
	for {
		limiter.mu.Lock()
		next := limiter.next[42]
		active := limiter.active
		limiter.mu.Unlock()
		if active == 0 && !next.IsZero() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for demandLimiter to record post-completion cooldown")
		}
		time.Sleep(time.Millisecond)
	}

	// At t0 + 25s (25s after start, but only 10s after completion < demandInterval=20s),
	// wake must STILL be suppressed.
	advance(10 * time.Second)
	limiter.wake(context.Background(), 42)
	select {
	case <-started:
		t.Fatal("demandLimiter fired again before post-completion cooldown elapsed")
	case <-time.After(30 * time.Millisecond):
	}

	// At t0 + 36s (21s after completion > demandInterval=20s), wake must run again.
	advance(11 * time.Second)
	limiter.wake(context.Background(), 42)
	select {
	case <-started:
		<-done
	case <-time.After(time.Second):
		t.Fatal("demandLimiter did not trigger after post-completion cooldown expired")
	}
	if runs.Load() != 2 {
		t.Fatalf("runs = %d, want 2", runs.Load())
	}
}
