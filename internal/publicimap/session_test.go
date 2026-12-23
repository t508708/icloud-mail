package publicimap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"

	"icloud-api/internal/domain"
)

type mailboxFixture struct {
	Repository
	binding      domain.MailboxBinding
	validity     atomic.Uint32
	messages     []domain.ArchivedMailboxMessage
	seen         map[uint32]bool
	limit, opens int
}

func newMailboxFixture() *mailboxFixture {
	r := &mailboxFixture{
		messages: []domain.ArchivedMailboxMessage{{MailboxUID: 7}, {MailboxUID: 3}},
		seen:     map[uint32]bool{3: true},
	}
	r.binding.Account.ID = 42
	r.binding.Account.Enabled = true
	a := &r.binding.Alias
	a.ID, a.AccountID, a.Address = 11, 42, "alias@example.org"
	a.CredentialMode, a.CredentialVersion, a.Enabled = domain.AliasCredentialModeV2, 1, true
	a.MailboxUIDNext = 8
	r.validity.Store(15)
	return r
}

func (r *mailboxFixture) GetMailboxBindingByAddress(context.Context, string) (domain.MailboxBinding, error) {
	b := r.binding
	b.Alias.MailboxUIDValidity = r.validity.Load()
	return b, nil
}

func (r *mailboxFixture) GetMailboxBindingByIMAPPasswordHash(ctx context.Context, _ []byte) (domain.MailboxBinding, error) {
	return r.GetMailboxBindingByAddress(ctx, "")
}

func (r *mailboxFixture) ListPublicMailboxMessages(_ context.Context, id int64, limit int) ([]domain.ArchivedMailboxMessage, map[uint32]bool, error) {
	if id != r.binding.Alias.ID {
		return nil, nil, errors.New("wrong alias")
	}
	r.limit = limit
	return append([]domain.ArchivedMailboxMessage(nil), r.messages...), r.seen, nil
}

func (r *mailboxFixture) OpenArchivedContent(m domain.ArchivedMailboxMessage) (*os.File, error) {
	r.opens++
	return os.Open(m.ContentPath)
}

func (r *mailboxFixture) session(t *testing.T) *Session {
	t.Helper()
	s := NewSession(r, nil)
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Login(r.binding.Alias.Address, "fixture"); err != nil {
		t.Fatal(err)
	}
	return s
}

func requireLimit(t *testing.T, err error) {
	t.Helper()
	var resp *imap.Error
	if !errors.As(err, &resp) || resp.Type != imap.StatusResponseTypeNo || resp.Code != imap.ResponseCodeLimit {
		t.Fatalf("expected NO [LIMIT], got %v", err)
	}
}

func TestMailboxSnapshotLimit(t *testing.T) {
	r := newMailboxFixture()
	s := r.session(t)
	status, err := s.Status("INBOX", &imap.StatusOptions{NumMessages: true, NumUnseen: true})
	if err != nil || *status.NumMessages != 2 || *status.NumUnseen != 1 || r.limit != maxMailboxMessages+1 {
		t.Fatalf("status=%+v err=%v limit=%d", status, err, r.limit)
	}
	data, err := s.Select("INBOX", nil)
	if err != nil || data.FirstUnseenSeqNum != 2 || data.UIDValidity != 15 {
		t.Fatalf("select=%+v err=%v", data, err)
	}
	r.binding.Alias.MailboxUIDNext++
	r.messages = make([]domain.ArchivedMailboxMessage, maxMailboxMessages+1)
	requireLimit(t, s.Poll(nil, true))
	if len(s.messages) != 2 || s.loadedUIDNext != 8 {
		t.Fatal("oversized snapshot replaced selection")
	}
	_, err = s.Status("INBOX", &imap.StatusOptions{Size: true})
	requireLimit(t, err)
	_ = s.Unselect()
	_, err = s.Select("INBOX", nil)
	requireLimit(t, err)
}

func TestUIDValidityEndsSelection(t *testing.T) {
	r := newMailboxFixture()
	s := r.session(t)
	if _, err := s.Select("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	r.validity.Add(1)
	_, err := s.Search(imapserver.NumKindUID, nil, nil)
	var resp *imap.Error
	if !errors.As(err, &resp) || resp.Type != imap.StatusResponseTypeBye || s.selected || s.ctx.Err() == nil || len(s.messages) != 0 {
		t.Fatalf("stale selection: %v", err)
	}
}

func TestSearchArchiveAndMetadata(t *testing.T) {
	r := newMailboxFixture()
	raw := "X-Test: first\r\nX-Test: Another\r\n value\r\nSubject: =?UTF-8?Q?real=20subject?=\r\nX-Empty:\r\n\r\nBody only"
	path := filepath.Join(t.TempDir(), "archive.eml")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	r.messages = []domain.ArchivedMailboxMessage{
		{MailboxUID: 3, Subject: "stale", ContentState: domain.ArchiveContentAvailable, ContentPath: path, ContentBytes: int64(len(raw))},
		{MailboxUID: 5, Subject: "kept", ContentState: domain.ArchiveContentMissing},
		{MailboxUID: 7, ContentState: domain.ArchiveContentAvailable, ContentPath: path + ".missing", ContentBytes: 10},
	}
	s := r.session(t)
	if _, err := s.Select("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	header := func(key, value string) imap.SearchCriteria {
		return imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: key, Value: value}}}
	}
	for _, tc := range []struct {
		criteria imap.SearchCriteria
		want     string
	}{
		{header("x-test", "another value"), "3"},
		{header("Subject", "real subject"), "3"},
		{header("Subject", "stale"), ""},
		{header("Subject", "kept"), "5"},
		{header("X-Empty", ""), "3"},
		{header("X-Absent", ""), ""},
		{imap.SearchCriteria{Body: []string{"another"}}, ""},
		{imap.SearchCriteria{Body: []string{"body only"}}, "3"},
		{imap.SearchCriteria{Body: []string{"kept"}}, ""},
		{imap.SearchCriteria{Text: []string{"X-Mail-Archive-State"}}, ""},
		{imap.SearchCriteria{Text: []string{"another"}}, "3"},
		{imap.SearchCriteria{NotFlag: []imap.Flag{imap.FlagSeen, imap.FlagDeleted}}, "5,7"},
		{imap.SearchCriteria{Not: []imap.SearchCriteria{{NotFlag: []imap.Flag{imap.FlagSeen}}}}, "3"},
	} {
		got, err := s.Search(imapserver.NumKindUID, &tc.criteria, nil)
		if err != nil || got.All.String() != tc.want {
			t.Fatalf("criteria=%+v got=%+v err=%v want=%q", tc.criteria, got, err, tc.want)
		}
	}
}

func TestSearchLimits(t *testing.T) {
	r := newMailboxFixture()
	s := r.session(t)
	if _, err := s.Select("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	var nested imap.SearchCriteria
	for range maxSearchDepth {
		nested = imap.SearchCriteria{Not: []imap.SearchCriteria{nested}}
	}
	if err := checkSearchCriteria(&nested, 0); err != nil {
		t.Fatal(err)
	}
	criteria := imap.SearchCriteria{Or: [][2]imap.SearchCriteria{{{}, nested}}}
	_, err := s.Search(imapserver.NumKindUID, &criteria, nil)
	requireLimit(t, err)
	for i := range s.messages {
		s.messages[i].ContentState = domain.ArchiveContentAvailable
		s.messages[i].ContentBytes = maxSearchBytes/2 + 1
	}
	_, err = s.Search(imapserver.NumKindUID, &imap.SearchCriteria{Body: []string{"missing"}}, nil)
	requireLimit(t, err)
	if r.opens != 1 {
		t.Fatalf("budget checked too late: %d opens", r.opens)
	}
}

func TestSearchRepeatedReadsShareBudget(t *testing.T) {
	r := newMailboxFixture()
	s := r.session(t)
	path := filepath.Join(t.TempDir(), "archive.eml")
	const raw = "X-Test: hello\r\n\r\nworld"
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	remaining := int64(2*len(raw) + 2)
	content := searchContent{
		session: s, remaining: &remaining,
		message: domain.ArchivedMailboxMessage{ContentPath: path, ContentState: domain.ArchiveContentAvailable, ContentBytes: int64(len(raw))},
	}
	if err := content.open(); err != nil || content.file == nil {
		t.Fatalf("open: %v", err)
	}
	defer content.file.Close()
	if ok, err := content.contains(0, "world"); !ok || err != nil {
		t.Fatalf("first read: %v %v", ok, err)
	}
	_, err := content.contains(0, "world")
	requireLimit(t, err)
	if remaining != 0 || r.opens != 1 {
		t.Fatalf("remaining=%d opens=%d", remaining, r.opens)
	}
}
