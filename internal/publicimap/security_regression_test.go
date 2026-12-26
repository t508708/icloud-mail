package publicimap

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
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

func writeLargeMultipartAttachmentFile(t *testing.T, path string, attachFirst bool, rawAttachChunks int) (int64, int) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := bufio.NewWriterSize(f, 64*1024)

	// 76-byte base64 line represents 57 raw decoded bytes (57*4/3 = 76).
	b64Line := strings.Repeat("QUFB", 19) + "\r\n" // 76 chars of 'A' base64 -> 57 bytes of 'A'
	const linesPerChunk = 1024                     // ~78 KiB encoded, 58,368 decoded bytes per chunk
	decodedAttachSize := rawAttachChunks * linesPerChunk * 57

	if !attachFirst {
		htmlB64 := base64.StdEncoding.EncodeToString([]byte("<p>Small HTML 1.2</p>"))
		_, _ = w.WriteString("From: sender@example.org\r\n" +
			"To: alias@example.org\r\n" +
			"Subject: Large Attachment After Body\r\n" +
			"MIME-Version: 1.0\r\n" +
			"Content-Type: multipart/mixed; boundary=\"outer-mix\"\r\n" +
			"\r\n" +
			"--outer-mix\r\n" +
			"Content-Type: multipart/alternative; boundary=\"inner-alt\"\r\n" +
			"\r\n" +
			"--inner-alt\r\n" +
			"Content-Type: text/plain; charset=utf-8\r\n" +
			"\r\n" +
			"Hello small plain part 1.1!\r\n" +
			"--inner-alt\r\n" +
			"Content-Type: text/html; charset=utf-8\r\n" +
			"Content-Transfer-Encoding: base64\r\n" +
			"\r\n" +
			htmlB64 + "\r\n" +
			"--inner-alt--\r\n" +
			"--outer-mix\r\n" +
			"Content-Type: application/octet-stream; name=\"big.bin\"\r\n" +
			"Content-Transfer-Encoding: base64\r\n" +
			"\r\n")
		for range rawAttachChunks * linesPerChunk {
			_, _ = w.WriteString(b64Line)
		}
		_, _ = w.WriteString("--outer-mix--\r\n")
	} else {
		// LF-only header/body separator with 17 MiB attachment BEFORE the small text part.
		_, _ = w.WriteString("From: sender@example.org\n" +
			"Subject: Large Attachment First LF\n" +
			"MIME-Version: 1.0\n" +
			"Content-Type: multipart/mixed; boundary=\"lf-mix\"\n" +
			"\n" +
			"--lf-mix\n" +
			"Content-Type: application/octet-stream\n" +
			"Content-Transfer-Encoding: base64\n" +
			"\n")
		for range rawAttachChunks * linesPerChunk {
			_, _ = w.WriteString(b64Line)
		}
		_, _ = w.WriteString("--lf-mix\n" +
			"Content-Type: text/plain; charset=utf-8\n" +
			"\n" +
			"Trailing text after 17MiB attachment\n" +
			"--lf-mix--\n")
	}

	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	return info.Size(), decodedAttachSize
}

func TestFetchLargeMessageStreamingTextAndSmallPartAndBatchFraming(t *testing.T) {
	dir := t.TempDir()

	// Small message UID 10 (before the oversized message in batch).
	small1Raw := "From: a@example.org\r\nSubject: Small One\r\nContent-Type: text/plain\r\n\r\nSmall body one"
	small1Path := filepath.Join(dir, "small1.eml")
	if err := os.WriteFile(small1Path, []byte(small1Raw), 0o600); err != nil {
		t.Fatal(err)
	}

	// Oversized (>17 MiB) message UID 20: small nested multipart/alternative part 1 + 17 MiB attachment part 2.
	// 230 chunks * 1024 lines * 78 bytes ~= 18.3 MiB encoded (> 16 MiB maxFetchExtractBytes).
	large1Path := filepath.Join(dir, "large1.eml")
	large1Size, large1AttachDecodedSize := writeLargeMultipartAttachmentFile(t, large1Path, false, 230)
	if large1Size <= maxFetchExtractBytes {
		t.Fatalf("expected large1Size > %d, got %d", maxFetchExtractBytes, large1Size)
	}

	// Oversized (>17 MiB) message UID 21: 17 MiB attachment FIRST, small text part SECOND, LF-only headers.
	large2Path := filepath.Join(dir, "large2.eml")
	large2Size, _ := writeLargeMultipartAttachmentFile(t, large2Path, true, 230)
	if large2Size <= maxFetchExtractBytes {
		t.Fatalf("expected large2Size > %d, got %d", maxFetchExtractBytes, large2Size)
	}

	// Small message UID 30 (after the oversized message in batch).
	small3Raw := "From: c@example.org\r\nSubject: Small Three\r\nContent-Type: text/plain\r\n\r\nSmall body three"
	small3Path := filepath.Join(dir, "small3.eml")
	if err := os.WriteFile(small3Path, []byte(small3Raw), 0o600); err != nil {
		t.Fatal(err)
	}

	r := newMailboxFixture()
	r.binding.Alias.MailboxUIDNext = 31
	r.messages = []domain.ArchivedMailboxMessage{
		{MailboxUID: 10, ContentState: domain.ArchiveContentAvailable, ContentPath: small1Path, ContentBytes: int64(len(small1Raw))},
		{MailboxUID: 20, ContentState: domain.ArchiveContentAvailable, ContentPath: large1Path, ContentBytes: large1Size},
		{MailboxUID: 21, ContentState: domain.ArchiveContentAvailable, ContentPath: large2Path, ContentBytes: large2Size},
		{MailboxUID: 30, ContentState: domain.ArchiveContentAvailable, ContentPath: small3Path, ContentBytes: int64(len(small3Raw))},
	}

	tlsCfg, _, err := LoadOrCreateTLSConfig(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"), "localhost", true)
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(r, &secure.Cipher{}, tlsCfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Listen("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	go service.Serve()

	pair, err := tlsCfg.GetCertificate(nil)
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
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))

	br := bufio.NewReader(conn)
	readResp := func(tag string) (string, string) {
		t.Helper()
		var out strings.Builder
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("reading response for %q: %v (so far: %q)", tag, err, out.String())
			}
			out.WriteString(line)
			// Handle literal "{N}\r\n" payload safely so embedded newlines never spoof tags.
			trimmed := strings.TrimSuffix(line, "\r\n")
			if strings.HasSuffix(trimmed, "}") {
				if open := strings.LastIndexByte(trimmed, '{'); open >= 0 {
					var litLen int
					if _, scanErr := fmt.Sscanf(trimmed[open+1:len(trimmed)-1], "%d", &litLen); scanErr == nil && litLen >= 0 {
						litBuf := make([]byte, litLen)
						if _, err := io.ReadFull(br, litBuf); err != nil {
							t.Fatalf("reading literal (%d bytes) for %q: %v", litLen, tag, err)
						}
						out.Write(litBuf)
						continue
					}
				}
			}
			if tag == "*" && strings.HasPrefix(line, "* ") {
				return out.String(), line
			}
			if tag != "*" && strings.HasPrefix(line, tag+" ") {
				return out.String(), line
			}
		}
	}
	send := func(cmd string) {
		t.Helper()
		if _, err := fmt.Fprintf(conn, "%s\r\n", cmd); err != nil {
			t.Fatal(err)
		}
	}

	readResp("*")
	send(`a1 LOGIN "alias@example.org" fixture`)
	if _, status := readResp("a1"); !strings.HasPrefix(status, "a1 OK") {
		t.Fatalf("login failed: %s", status)
	}
	send("a2 SELECT INBOX")
	if _, status := readResp("a2"); !strings.HasPrefix(status, "a2 OK") {
		t.Fatalf("select failed: %s", status)
	}

	// 1. Streaming top-level BODY.PEEK[TEXT]<0.128> on >17 MiB messages (both CRLF and LF headers).
	send("t1 UID FETCH 20 (BODY.PEEK[TEXT]<0.128>)")
	resp1, status1 := readResp("t1")
	if !strings.HasPrefix(status1, "t1 OK") {
		t.Fatalf("expected OK for streaming BODY.PEEK[TEXT]<0.128> on large mail, got %s", resp1)
	}
	if !strings.Contains(resp1, "--outer-mix\r\n") || !strings.Contains(resp1, "multipart/alternative") {
		t.Fatalf("unexpected streaming TEXT preview on UID 20: %q", resp1)
	}

	send("t2 UID FETCH 21 (BODY.PEEK[TEXT]<0.64>)")
	resp2, status2 := readResp("t2")
	if !strings.HasPrefix(status2, "t2 OK") {
		t.Fatalf("expected OK for LF-header large mail BODY.PEEK[TEXT]<0.64>, got %s", resp2)
	}
	if !strings.Contains(resp2, "--lf-mix\n") {
		t.Fatalf("unexpected LF streaming TEXT preview on UID 21: %q", resp2)
	}

	// 2. Small sub-parts & BINARY extraction on >17 MiB message (both attachment-after and attachment-before).
	send("t3 UID FETCH 20 (BODY.PEEK[1.1] BODY.PEEK[1.1.MIME] BINARY.PEEK[1.2] BINARY.SIZE[1.2] BINARY.SIZE[2])")
	resp3, status3 := readResp("t3")
	if !strings.HasPrefix(status3, "t3 OK") {
		t.Fatalf("expected OK for small MIME parts on large mail, got %s", resp3)
	}
	if !strings.Contains(resp3, "Hello small plain part 1.1!") {
		t.Fatalf("missing BODY[1.1] plain text in response: %q", resp3)
	}
	if !strings.Contains(resp3, "text/plain; charset=utf-8") {
		t.Fatalf("missing BODY[1.1.MIME] header in response: %q", resp3)
	}
	if !strings.Contains(resp3, "<p>Small HTML 1.2</p>") {
		t.Fatalf("missing decoded BINARY[1.2] HTML in response: %q", resp3)
	}
	wantSize2 := fmt.Sprintf("BINARY.SIZE[2] %d", large1AttachDecodedSize)
	if !strings.Contains(resp3, "BINARY.SIZE[1.2] 21") || !strings.Contains(resp3, wantSize2) {
		t.Fatalf("unexpected BINARY.SIZE in response (want %s): %q", wantSize2, resp3)
	}

	send("t4 UID FETCH 21 (BODY.PEEK[2])")
	resp4, status4 := readResp("t4")
	if !strings.HasPrefix(status4, "t4 OK") {
		t.Fatalf("expected OK for trailing small part after 17 MiB attachment, got %s", resp4)
	}
	if !strings.Contains(resp4, "Trailing text after 17MiB attachment") {
		t.Fatalf("missing trailing small part text on UID 21: %q", resp4)
	}

	// 3. Oversized single part in a multi-message UID FETCH batch MUST fail BEFORE
	//    CreateMessage so wire framing stays valid for subsequent commands on the connection.
	send("t5 UID FETCH 10:30 (UID BODY.PEEK[2])")
	resp5, status5 := readResp("t5")
	if !strings.HasPrefix(status5, "t5 NO [LIMIT]") {
		t.Fatalf("expected NO [LIMIT] for oversized single part BODY[2], got status=%q full=%q", status5, resp5)
	}
	if !strings.Contains(resp5, "* 1 FETCH (UID 10") {
		t.Fatalf("expected message 1 (UID 10) to complete before oversized message 2: %q", resp5)
	}
	if strings.Contains(resp5, "* 2 FETCH (") {
		t.Fatalf("oversized part MUST fail before CreateMessage, but truncated frame was written: %q", resp5)
	}

	// Connection framing must remain completely healthy after the NO [LIMIT] error.
	send("t6 NOOP")
	if _, status6 := readResp("t6"); !strings.HasPrefix(status6, "t6 OK") {
		t.Fatalf("NOOP after oversized FETCH failed (framing corrupted): %s", status6)
	}
	send("t7 UID FETCH 30 (UID BODY.PEEK[1])")
	resp7, status7 := readResp("t7")
	if !strings.HasPrefix(status7, "t7 OK") || !strings.Contains(resp7, "Small body three") {
		t.Fatalf("subsequent UID FETCH 30 failed after NO [LIMIT]: status=%q full=%q", status7, resp7)
	}

	// 4. Repeated BINARY.SIZE on an oversized attachment shares a single command-wide
	//    scan budget so 6x ~13.7 MiB (~82 MiB > 64 MiB budget) fails with NO [LIMIT].
	_ = conn.SetDeadline(time.Now().Add(45 * time.Second))
	send("t8 UID FETCH 20 (BINARY.SIZE[2] BINARY.SIZE[2] BINARY.SIZE[2] BINARY.SIZE[2] BINARY.SIZE[2] BINARY.SIZE[2])")
	resp8, status8 := readResp("t8")
	if !strings.HasPrefix(status8, "t8 NO [LIMIT]") {
		t.Fatalf("expected NO [LIMIT] when repeated BINARY.SIZE exceeds command-wide budget, got status=%q full=%q", status8, resp8)
	}

	// 5. Section count above maxFetchSections returns NO [LIMIT] cleanly before CreateMessage.
	var manySections strings.Builder
	for i := 0; i < maxFetchSections+1; i++ {
		if i > 0 {
			manySections.WriteByte(' ')
		}
		manySections.WriteString("BODY.PEEK[HEADER]<0.1>")
	}
	send("t9 UID FETCH 10 (" + manySections.String() + ")")
	resp9, status9 := readResp("t9")
	if !strings.HasPrefix(status9, "t9 NO [LIMIT]") {
		t.Fatalf("expected NO [LIMIT] when FETCH exceeds maxFetchSections, got status=%q full=%q", status9, resp9)
	}

	// 6. Command-wide scan budget is shared across multiple messages in a single
	//    UID FETCH: UID 20 (2x ~18.3 MiB) + UID 21 (2x ~18.3 MiB) > 64 MiB fails
	//    on UID 21 before CreateMessage without corrupting wire framing.
	_ = conn.SetDeadline(time.Now().Add(45 * time.Second))
	send("t10 UID FETCH 20,21 (UID BINARY.SIZE[2] BINARY.SIZE[2])")
	resp10, status10 := readResp("t10")
	if !strings.HasPrefix(status10, "t10 NO [LIMIT]") {
		t.Fatalf("expected NO [LIMIT] for cross-message shared scanBudget, got status=%q full=%q", status10, resp10)
	}
	if !strings.Contains(resp10, "* 2 FETCH (UID 20") {
		t.Fatalf("expected UID 20 to succeed before UID 21 exhausts shared scanBudget: %q", resp10)
	}
	if strings.Contains(resp10, "* 3 FETCH (") {
		t.Fatalf("UID 21 must fail before CreateMessage, but truncated frame was written: %q", resp10)
	}
	send("t10n NOOP")
	if _, status := readResp("t10n"); !strings.HasPrefix(status, "t10n OK") {
		t.Fatalf("NOOP after cross-message NO [LIMIT] failed: %s", status)
	}

	// 7. Skipping a preceding 18 MiB attachment to extract a tiny trailing part
	//    meters raw skipped bytes against scanBudget (4x ~18.3 MiB > 64 MiB).
	_ = conn.SetDeadline(time.Now().Add(45 * time.Second))
	send("t11 UID FETCH 21 (BODY.PEEK[2] BODY.PEEK[2] BODY.PEEK[2] BODY.PEEK[2])")
	resp11, status11 := readResp("t11")
	if !strings.HasPrefix(status11, "t11 NO [LIMIT]") {
		t.Fatalf("expected NO [LIMIT] when repeated trailing BODY[2] scans exceed scanBudget, got status=%q full=%q", status11, resp11)
	}

	// 8. Exhausting scanBudget while skipping a partial offset inside
	//    readBoundedWithPartial must propagate NO [LIMIT] instead of returning empty data.
	_ = conn.SetDeadline(time.Now().Add(45 * time.Second))
	send("t12 UID FETCH 20 (BINARY.PEEK[2]<12000000.1> BINARY.PEEK[2]<12000000.1> BINARY.PEEK[2]<12000000.1> BINARY.PEEK[2]<12000000.1> BINARY.PEEK[2]<12000000.1>)")
	resp12, status12 := readResp("t12")
	if !strings.HasPrefix(status12, "t12 NO [LIMIT]") {
		t.Fatalf("expected NO [LIMIT] when partial offset skip exhausts scanBudget, got status=%q full=%q", status12, resp12)
	}
	send("t12n NOOP")
	if _, status := readResp("t12n"); !strings.HasPrefix(status, "t12n OK") {
		t.Fatalf("NOOP after partial skip NO [LIMIT] failed: %s", status)
	}

	// 9. BODYSTRUCTURE also shares scanBudget and runs before CreateMessage:
	//    on UID 20, BODYSTRUCTURE (~18.3 MiB) + 3x BINARY.SIZE[2] (~55 MiB) > 64 MiB
	//    triggers NO [LIMIT] without corrupting framing, while single BODYSTRUCTURE passes.
	_ = conn.SetDeadline(time.Now().Add(45 * time.Second))
	send("t13a UID FETCH 20 (BODYSTRUCTURE)")
	resp13a, status13a := readResp("t13a")
	if !strings.HasPrefix(status13a, "t13a OK") || !strings.Contains(resp13a, "BODYSTRUCTURE") {
		t.Fatalf("expected single BODYSTRUCTURE on UID 20 to succeed, got status=%q full=%q", status13a, resp13a)
	}
	send("t13b UID FETCH 20,21 (UID BODYSTRUCTURE BINARY.SIZE[2])")
	resp13b, status13b := readResp("t13b")
	if !strings.HasPrefix(status13b, "t13b NO [LIMIT]") {
		t.Fatalf("expected NO [LIMIT] when cross-message BODYSTRUCTURE+BINARY.SIZE exceeds scanBudget, got status=%q full=%q", status13b, resp13b)
	}
	if !strings.Contains(resp13b, "* 2 FETCH (UID 20") {
		t.Fatalf("expected UID 20 to succeed before UID 21 exceeds scanBudget: %q", resp13b)
	}
	if strings.Contains(resp13b, "* 3 FETCH (") {
		t.Fatalf("UID 21 BODYSTRUCTURE must fail before CreateMessage, got truncated frame: %q", resp13b)
	}
	send("t13n NOOP")
	if _, status := readResp("t13n"); !strings.HasPrefix(status, "t13n OK") {
		t.Fatalf("NOOP after BODYSTRUCTURE NO [LIMIT] failed: %s", status)
	}
}

func TestPrepareBodySectionTopLevelHeaderPartialClonesUnderlyingBuffer(t *testing.T) {
	largeHeader := "From: sender@example.org\r\nSubject: " + strings.Repeat("A", 32<<10) + "\r\n\r\nBody text"
	reader := strings.NewReader(largeHeader)
	session := &Session{ctx: context.Background()}
	budget := int64(maxFetchExtractBytes)
	scanBudget := int64(maxFetchScanBytes)
	prepared, err := session.prepareBodySection(reader, int64(len(largeHeader)), &imap.FetchItemBodySection{
		Specifier: imap.PartSpecifierHeader,
		Partial:   &imap.SectionPartial{Offset: 0, Size: 16},
		Peek:      true,
	}, &budget, &scanBudget)
	if err != nil {
		t.Fatalf("prepareBodySection failed: %v", err)
	}
	if len(prepared.data) != 16 {
		t.Fatalf("expected 16 bytes, got %d", len(prepared.data))
	}
	if cap(prepared.data) > 64 {
		t.Fatalf("expected cloned small slice without pinning 32KiB header backing array, got cap=%d", cap(prepared.data))
	}
}
