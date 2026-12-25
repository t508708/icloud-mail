package publicimap

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func TestSearchASTNodeLimitAndContextCancel(t *testing.T) {
	r := newMailboxFixture()
	s := r.session(t)
	if _, err := s.Select("INBOX", nil); err != nil {
		t.Fatal(err)
	}

	// Build a shallow binary OR tree of depth 8 (2^8 - 1 = 255 > maxSearchNodes=128)
	// which passes maxSearchDepth=32 but must be rejected by maxSearchNodes.
	tree := imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: "Subject", Value: "x"}}}
	for range 7 {
		tree = imap.SearchCriteria{Or: [][2]imap.SearchCriteria{{tree, tree}}}
	}
	if err := checkSearchCriteria(&tree, 0); err == nil {
		t.Fatal("expected AST node limit error for shallow exponential OR tree")
	} else {
		requireLimit(t, err)
	}
	if _, err := s.Search(imapserver.NumKindUID, &tree, nil); err == nil {
		t.Fatal("expected Search to reject oversized AST")
	} else {
		requireLimit(t, err)
	}

	// Verify messageMatches respects canceled session context.
	s.cancel()
	content := searchContent{session: s, message: r.messages[0]}
	if _, err := s.messageMatches(&content, 1, &imap.SearchCriteria{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from messageMatches, got %v", err)
	}
}

func TestSearchDecodedQPBase64AndCharsetHeaders(t *testing.T) {
	r := newMailboxFixture()
	dir := t.TempDir()

	// Quoted-printable UTF-8 Chinese text (mirrors Webmail archive encoding).
	qpRaw := "Subject: =?GBK?B?0e7W0NDF?=\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n\r\n" +
		"=E9=AA=8C=E8=AF=81=E7=A0=81=3A 847291\r\n"
	qpPath := filepath.Join(dir, "qp.eml")
	if err := os.WriteFile(qpPath, []byte(qpRaw), 0600); err != nil {
		t.Fatal(err)
	}

	// Multipart with base64 HTML part containing OTP keyword.
	b64Body := base64.StdEncoding.EncodeToString([]byte("<html><body>Your Login Token: 661904</body></html>"))
	mpRaw := "Subject: Security Alert\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/alternative; boundary=\"bnd123\"\r\n\r\n" +
		"--bnd123\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		b64Body + "\r\n" +
		"--bnd123--\r\n"
	mpPath := filepath.Join(dir, "mp.eml")
	if err := os.WriteFile(mpPath, []byte(mpRaw), 0600); err != nil {
		t.Fatal(err)
	}

	r.messages = []domain.ArchivedMailboxMessage{
		{MailboxUID: 10, ContentState: domain.ArchiveContentAvailable, ContentPath: qpPath, ContentBytes: int64(len(qpRaw))},
		{MailboxUID: 11, ContentState: domain.ArchiveContentAvailable, ContentPath: mpPath, ContentBytes: int64(len(mpRaw))},
	}
	s := r.session(t)
	if _, err := s.Select("INBOX", nil); err != nil {
		t.Fatal(err)
	}

	// Body search matches decoded QP UTF-8 Chinese.
	res, err := s.Search(imapserver.NumKindUID, &imap.SearchCriteria{Body: []string{"验证码: 847291"}}, nil)
	if err != nil || res.All.String() != "10" {
		t.Fatalf("QP decoded body search got=%+v err=%v", res, err)
	}
	// Body search matches decoded multipart base64 HTML.
	res, err = s.Search(imapserver.NumKindUID, &imap.SearchCriteria{Body: []string{"login token: 661904"}}, nil)
	if err != nil || res.All.String() != "11" {
		t.Fatalf("Base64 decoded body search got=%+v err=%v", res, err)
	}
	// Header search matches GBK RFC2047 subject ("验证码" in GBK is 0xD1 0xE9 0xD6 0xA4 0xC2 0xEB; test 0xD1 0xEE 0xD6 0xD0 0xD0 0xC5).
	// Verify CharsetReader decoded non-UTF-8 RFC2047 word without error.
	res, err = s.Search(imapserver.NumKindUID, &imap.SearchCriteria{
		Header: []imap.SearchCriteriaHeaderField{{Key: "Subject", Value: "杨中信"}},
	}, nil)
	if err != nil || res.All.String() != "10" {
		t.Fatalf("GBK RFC2047 header search got=%+v err=%v", res, err)
	}
}

func TestAuthLimiterIPv6Slash64NoGlobalVictimLockAndRetainBlocked(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	l := newAuthFailures(4)

	// Attacker exhausts failures from IPv6 subnet 2001:db8:1:2::/64 using distinct /128 addresses.
	for i := range authFailureLimit {
		host := fmt.Sprintf("2001:db8:1:2::%x", i+1)
		l.record(host, "victim@example.org", now)
	}
	// Another /128 in the SAME /64 must be blocked.
	if l.allowed("2001:db8:1:2::ffff", "victim@example.org", now.Add(time.Second)) {
		t.Fatal("expected another /128 in same IPv6 /64 to be rate limited")
	}
	// Legitimate user from a DIFFERENT IP must NOT be locked out of victim@example.org.
	if !l.allowed("198.51.100.20", "victim@example.org", now.Add(time.Second)) {
		t.Fatal("attacker failures from one IP must not lock out victim mailbox from another IP")
	}
	// Flooding with unrelated IPs must NOT evict the active penalty block.
	for i := range 20 {
		l.record("203.0.113."+string(rune('1'+(i%9)))+string(rune('0'+(i/9))), "other@example.org", now.Add(2*time.Second))
	}
	if l.allowed("2001:db8:1:2::1", "victim@example.org", now.Add(3*time.Second)) {
		t.Fatal("active auth penalty block must not be evicted when limiter is at capacity")
	}

	// Connection budget also buckets IPv6 by /64.
	cb := newConnectionBudget(10, 2)
	if !cb.acquire("2001:db8:abcd:1::1") || !cb.acquire("2001:db8:abcd:1::2") {
		t.Fatal("first two connections in /64 should succeed")
	}
	if cb.acquire("2001:db8:abcd:1::3") {
		t.Fatal("third connection in same IPv6 /64 must be rejected by perIP=2")
	}
	cb.release("2001:db8:abcd:1::1")
	if !cb.acquire("2001:db8:abcd:1::99") {
		t.Fatal("releasing a /64 connection must free slot in same /64")
	}
}

type failingAuthRepo struct {
	*mailboxFixture
	lookupErr error
}

func (r *failingAuthRepo) GetMailboxBindingByIMAPPasswordHash(context.Context, []byte) (domain.MailboxBinding, error) {
	return domain.MailboxBinding{}, r.lookupErr
}

func (r *failingAuthRepo) GetMailboxBindingByAddress(context.Context, string) (domain.MailboxBinding, error) {
	return domain.MailboxBinding{}, r.lookupErr
}

func TestLoginDBErrorDoesNotCountAsAuthFailure(t *testing.T) {
	var failures int
	base := newMailboxFixture()

	// DB outage error must NOT trigger authFailure callback.
	dbErrRepo := &failingAuthRepo{mailboxFixture: base, lookupErr: errors.New("connection refused")}
	s := NewSession(dbErrRepo, nil)
	s.authFailure = func(string) { failures++ }
	err := s.Login("alias@example.org", "any-pass")
	var imapErr *imap.Error
	if !errors.As(err, &imapErr) || imapErr.Code != imap.ResponseCodeUnavailable {
		t.Fatalf("expected NO [UNAVAILABLE] on DB error, got %v", err)
	}
	if failures != 0 {
		t.Fatalf("DB error must not record auth failure, got %d", failures)
	}

	// ErrNotFound / sql.ErrNoRows MUST record auth failure.
	for _, nf := range []error{store.ErrNotFound, sql.ErrNoRows} {
		failures = 0
		notFoundRepo := &failingAuthRepo{mailboxFixture: base, lookupErr: nf}
		s2 := NewSession(notFoundRepo, nil)
		s2.authFailure = func(string) { failures++ }
		if err := s2.Login("alias@example.org", "bad-pass"); !errors.Is(err, imapserver.ErrAuthFailed) {
			t.Fatalf("expected ErrAuthFailed for %v, got %v", nf, err)
		}
		if failures != 1 {
			t.Fatalf("expected auth failure count=1 for %v, got %d", nf, failures)
		}
	}
}

type flakyAcceptListener struct {
	net.Listener
	step int
	good net.Conn
	bad  net.Conn
}

type failingDeadlineConn struct {
	net.Conn
	closed atomic.Bool
}

func (c *failingDeadlineConn) SetDeadline(time.Time) error { return errors.New("set deadline failed") }
func (c *failingDeadlineConn) Close() error                { c.closed.Store(true); return c.Conn.Close() }

type tempNetErr struct{}

func (tempNetErr) Error() string   { return "temporary accept error" }
func (tempNetErr) Timeout() bool   { return true }
func (tempNetErr) Temporary() bool { return true }

func (l *flakyAcceptListener) Accept() (net.Conn, error) {
	l.step++
	switch l.step {
	case 1:
		return nil, tempNetErr{}
	case 2:
		return l.bad, nil
	default:
		return l.good, nil
	}
}

func TestBudgetListenerAcceptSurvivesSingleConnAndTempErrorsAndSetsWriteDeadline(t *testing.T) {
	badServer, badClient := net.Pipe()
	defer badClient.Close()
	badConn := &failingDeadlineConn{Conn: badServer}

	goodServer, goodClient := net.Pipe()
	defer goodClient.Close()
	rec := &writeDeadlineRecorder{Conn: goodServer}

	bl := &budgetListener{
		Listener: &flakyAcceptListener{bad: badConn, good: rec},
		budget:   newConnectionBudget(4, 4),
	}
	conn, err := bl.Accept()
	if err != nil {
		t.Fatalf("budgetListener.Accept must survive transient and single-conn SetDeadline errors: %v", err)
	}
	defer conn.Close()
	if !badConn.closed.Load() {
		t.Fatal("connection failing SetDeadline must be closed")
	}

	// Verify budgetConn.Write applies writeTimeout deadline.
	go func() {
		buf := make([]byte, 16)
		_, _ = goodClient.Read(buf)
	}()
	before := time.Now()
	if _, err := conn.Write([]byte("OK\r\n")); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	if rec.writeDeadline.Before(before.Add(writeTimeout - time.Second)) {
		t.Fatalf("expected write deadline around +%v, got %v", writeTimeout, rec.writeDeadline)
	}
}

type writeDeadlineRecorder struct {
	net.Conn
	writeDeadline time.Time
}

func (c *writeDeadlineRecorder) SetDeadline(time.Time) error { return nil }
func (c *writeDeadlineRecorder) SetWriteDeadline(t time.Time) error {
	c.writeDeadline = t
	return c.Conn.SetWriteDeadline(t)
}

func TestFetchNonWholeSectionRejectsOversizedExtraction(t *testing.T) {
	r := newMailboxFixture()
	s := r.session(t)
	if _, err := s.Select("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	oversized := int64(maxFetchExtractBytes + 1024)
	reader := io.NewSectionReader(bytes.NewReader(make([]byte, 64)), 0, 64)
	err := s.writeBodySection(nil, reader, oversized, &imap.FetchItemBodySection{
		Specifier: imap.PartSpecifierText,
	})
	requireLimit(t, err)
}
