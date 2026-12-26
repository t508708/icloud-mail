package publicimap

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/textproto"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-sasl"
	"golang.org/x/net/html/charset"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type Repository interface {
	GetMailboxBindingByAddress(context.Context, string) (domain.MailboxBinding, error)
	GetMailboxBindingByIMAPPasswordHash(context.Context, []byte) (domain.MailboxBinding, error)
	ListArchivedMailboxMessages(context.Context, int64) ([]domain.ArchivedMailboxMessage, error)
	OpenArchivedContent(domain.ArchivedMailboxMessage) (*os.File, error)
}

type publicMailboxRepository interface {
	ListPublicMailboxMessages(context.Context, int64, int) ([]domain.ArchivedMailboxMessage, map[uint32]bool, error)
}

type archiveStatter interface {
	HasArchivedContentFile(domain.ArchivedMailboxMessage) bool
}

type Session struct {
	ctx                 context.Context
	cancel              context.CancelFunc
	repo                Repository
	cipher              *secure.Cipher
	now                 func() time.Time
	authCheck           func(string) bool
	authFailure         func(string)
	authSuccess         func(string)
	mailboxChanges      func(int64) (<-chan struct{}, time.Duration)
	aliasMailboxChanges func(int64) (<-chan struct{}, time.Duration)
	wake                func(int64)
	bye                 func(string) error
	transport           *budgetConn

	// go-imap doesn't join the IDLE goroutine on EOF or malformed DONE.
	mu                  sync.Mutex
	binding             domain.MailboxBinding
	credentialVersion   int64
	loadedUIDNext       uint32
	selectedUIDValidity uint32
	seen                map[uint32]bool
	refreshFlagsAt      time.Time
	selected            bool
	messages            []domain.ArchivedMailboxMessage
	uids                []uint32
}

var _ imapserver.SessionSASL = (*Session)(nil)
var _ imapserver.SessionMove = (*Session)(nil)

func NewSession(repo Repository, cipher *secure.Cipher) *Session {
	return newSession(context.Background(), repo, cipher)
}

func newSession(parent context.Context, repo Repository, cipher *secure.Cipher) *Session {
	ctx, cancel := context.WithCancel(parent)
	return &Session{ctx: ctx, cancel: cancel, repo: repo, cipher: cipher, now: time.Now}
}

func (s *Session) Close() error {
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.binding = domain.MailboxBinding{}
	s.credentialVersion = 0
	s.clearSelection()
	return nil
}

func isAuthLookupNotFound(err error) bool {
	return errors.Is(err, store.ErrNotFound) || errors.Is(err, sql.ErrNoRows)
}

func authServiceUnavailableError() error {
	return &imap.Error{
		Type: imap.StatusResponseTypeNo,
		Code: imap.ResponseCodeUnavailable,
		Text: "Authentication service temporarily unavailable",
	}
}

func (s *Session) Login(username, password string) error {
	if s.authCheck != nil && !s.authCheck(username) {
		return imapserver.ErrAuthFailed
	}
	binding, err := s.repo.GetMailboxBindingByIMAPPasswordHash(s.ctx, secure.HashToken(password))
	if err != nil {
		if !isAuthLookupNotFound(err) {
			return authServiceUnavailableError()
		}
		if s.authFailure != nil {
			s.authFailure(username)
		}
		return imapserver.ErrAuthFailed
	}
	if !sameMailboxIdentity(binding, username) {
		if s.authFailure != nil {
			s.authFailure(username)
		}
		return imapserver.ErrAuthFailed
	}
	if s.authSuccess != nil {
		s.authSuccess(username)
	}
	s.binding = binding
	s.credentialVersion = binding.Alias.CredentialVersion
	return nil
}

func (s *Session) AuthenticateMechanisms() []string {
	return []string{sasl.Plain, "XOAUTH2"}
}

func (s *Session) Authenticate(mechanism string) (sasl.Server, error) {
	switch strings.ToUpper(strings.TrimSpace(mechanism)) {
	case sasl.Plain:
		return sasl.NewPlainServer(func(identity, username, password string) error {
			if identity != "" && !strings.EqualFold(identity, username) {
				return imapserver.ErrAuthFailed
			}
			return s.Login(username, password)
		}), nil
	case "XOAUTH2":
		return &xoauth2Server{authenticate: s.loginAccessToken}, nil
	default:
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeCannot, Text: "SASL mechanism not supported"}
	}
}

func (s *Session) loginAccessToken(username, token string) error {
	if s.authCheck != nil && !s.authCheck(username) {
		return imapserver.ErrAuthFailed
	}
	binding, err := s.repo.GetMailboxBindingByAddress(s.ctx, domain.NormalizeEmail(username))
	if err != nil {
		if !isAuthLookupNotFound(err) {
			return authServiceUnavailableError()
		}
		if s.authFailure != nil {
			s.authFailure(username)
		}
		return imapserver.ErrAuthFailed
	}
	if !sameMailboxIdentity(binding, username) || s.cipher == nil {
		if s.authFailure != nil {
			s.authFailure(username)
		}
		return imapserver.ErrAuthFailed
	}
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now().UTC()
	}
	if !s.cipher.VerifyAliasAccessToken(
		token,
		binding.Alias.ID,
		binding.Alias.CredentialVersion,
		binding.Alias.RefreshTokenHash,
		now,
	) {
		if s.authFailure != nil {
			s.authFailure(username)
		}
		return imapserver.ErrAuthFailed
	}
	if s.authSuccess != nil {
		s.authSuccess(username)
	}
	s.binding = binding
	s.credentialVersion = binding.Alias.CredentialVersion
	return nil
}

func sameMailboxIdentity(binding domain.MailboxBinding, username string) bool {
	return binding.Alias.ID > 0 &&
		binding.Alias.CredentialMode == domain.AliasCredentialModeV2 &&
		binding.Alias.CredentialVersion > 0 && binding.Alias.Enabled && binding.Account.Enabled &&
		domain.NormalizeEmail(username) == domain.NormalizeEmail(binding.Alias.Address)
}

type xoauth2Server struct {
	done         bool
	authenticate func(string, string) error
}

func (server *xoauth2Server) Next(response []byte) ([]byte, bool, error) {
	if server.done {
		return nil, false, sasl.ErrUnexpectedClientResponse
	}
	if response == nil {
		return []byte{}, false, nil
	}
	server.done = true
	fields := strings.Split(string(response), "\x01")
	var username, authorization string
	for _, field := range fields {
		key, value, found := strings.Cut(field, "=")
		if !found {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "user":
			username = strings.TrimSpace(value)
		case "auth":
			authorization = strings.TrimSpace(value)
		}
	}
	scheme, token, found := strings.Cut(authorization, " ")
	if username == "" || !found || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return nil, true, imapserver.ErrAuthFailed
	}
	if err := server.authenticate(username, token); err != nil {
		return nil, true, err
	}
	return nil, true, nil
}

type publicMailboxSnapshotRepository interface {
	ListPublicMailboxMessagesSnapshot(ctx context.Context, aliasID int64, limit int) ([]domain.ArchivedMailboxMessage, map[uint32]bool, uint32, uint32, error)
}

type publicMailboxStatusCountsRepository interface {
	GetPublicMailboxStatusCounts(ctx context.Context, aliasID int64) (total int, unseen int, uidValidity uint32, uidNext uint32, totalBytes int64, err error)
}

func (s *Session) Select(mailbox string, _ *imap.SelectOptions) (*imap.SelectData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshBinding(); err != nil {
		return nil, err
	}
	if !isInbox(mailbox) {
		return nil, noSuchMailbox()
	}
	messages, seen, uidNext, err := s.loadMailbox()
	if err != nil {
		return nil, err
	}
	s.applyMailbox(messages, seen, uidNext)
	s.selectedUIDValidity = s.binding.Alias.MailboxUIDValidity
	s.selected = true
	s.wakeMailbox()
	data := &imap.SelectData{
		Flags:          []imap.Flag{imap.FlagSeen},
		PermanentFlags: []imap.Flag{},
		NumMessages:    uint32(len(messages)),
		UIDNext:        imap.UID(s.loadedUIDNext),
		UIDValidity:    s.selectedUIDValidity,
	}
	for i, message := range s.messages {
		if !seen[message.MailboxUID] {
			data.FirstUnseenSeqNum = uint32(i + 1)
			break
		}
	}
	return data, nil
}

func (s *Session) loadMailbox() ([]domain.ArchivedMailboxMessage, map[uint32]bool, uint32, error) {
	var messages []domain.ArchivedMailboxMessage
	var seen map[uint32]bool
	uidNext := s.binding.Alias.MailboxUIDNext
	var err error
	if repo, ok := s.repo.(publicMailboxSnapshotRepository); ok {
		var snapshotUIDValidity, snapshotUIDNext uint32
		messages, seen, snapshotUIDValidity, snapshotUIDNext, err = repo.ListPublicMailboxMessagesSnapshot(s.ctx, s.binding.Alias.ID, maxMailboxMessages+1)
		if err == nil {
			if snapshotUIDValidity != 0 && snapshotUIDValidity != s.binding.Alias.MailboxUIDValidity {
				return nil, nil, 0, s.endSession("UIDVALIDITY changed")
			}
			if snapshotUIDNext > 0 {
				uidNext = snapshotUIDNext
			}
		}
	} else if repo, ok := s.repo.(publicMailboxRepository); ok {
		messages, seen, err = repo.ListPublicMailboxMessages(s.ctx, s.binding.Alias.ID, maxMailboxMessages+1)
	} else {
		messages, err = s.repo.ListArchivedMailboxMessages(s.ctx, s.binding.Alias.ID)
	}
	if err != nil {
		return nil, nil, 0, err
	}
	if len(messages) > maxMailboxMessages {
		return nil, nil, 0, limitError("Mailbox message limit exceeded")
	}
	for _, msg := range messages {
		if msg.UIDValidity != 0 && msg.UIDValidity != s.binding.Alias.MailboxUIDValidity {
			return nil, nil, 0, s.endSession("UIDVALIDITY changed")
		}
	}
	return messages, seen, uidNext, nil
}

func (s *Session) applyMailbox(messages []domain.ArchivedMailboxMessage, seen map[uint32]bool, uidNext uint32) {
	s.setMessages(messages)
	s.seen = seen
	if uidNext == 0 {
		uidNext = s.binding.Alias.MailboxUIDNext
	}
	if uidNext > s.binding.Alias.MailboxUIDNext {
		s.binding.Alias.MailboxUIDNext = uidNext
	}
	s.loadedUIDNext = uidNext
	s.refreshFlagsAt = s.now().Add(time.Minute)
}

func (s *Session) wakeMailbox() {
	if s.wake != nil {
		s.wake(s.binding.Alias.ID)
	}
}

func (s *Session) Unselect() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearSelection()
	return nil
}

func (s *Session) clearSelection() {
	s.selected = false
	s.selectedUIDValidity = 0
	s.loadedUIDNext = 0
	s.seen = nil
	s.messages = nil
	s.uids = nil
}

func (s *Session) List(writer *imapserver.ListWriter, reference string, patterns []string, options *imap.ListOptions) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshBinding(); err != nil {
		return err
	}
	if len(patterns) == 0 {
		return writer.WriteList(&imap.ListData{Attrs: []imap.MailboxAttr{imap.MailboxAttrNoSelect}, Delim: '/'})
	}
	for _, pattern := range patterns {
		if !imapserver.MatchList("INBOX", '/', reference, pattern) {
			continue
		}
		data := &imap.ListData{Mailbox: "INBOX", Delim: '/', Attrs: []imap.MailboxAttr{imap.MailboxAttrNoInferiors}}
		if options != nil && options.ReturnStatus != nil {
			status, err := s.inboxStatus(options.ReturnStatus)
			if err != nil {
				return err
			}
			data.Status = status
		}
		return writer.WriteList(data)
	}
	return nil
}

func (s *Session) Status(mailbox string, options *imap.StatusOptions) (*imap.StatusData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !isInbox(mailbox) {
		return nil, noSuchMailbox()
	}
	if err := s.refreshBinding(); err != nil {
		return nil, err
	}
	return s.inboxStatus(options)
}

func (s *Session) inboxStatus(options *imap.StatusOptions) (*imap.StatusData, error) {
	data := &imap.StatusData{Mailbox: "INBOX"}
	if options == nil {
		return data, nil
	}
	zero := uint32(0)
	var messages []domain.ArchivedMailboxMessage
	var seen map[uint32]bool
	uidNext := s.binding.Alias.MailboxUIDNext
	if options.NumMessages || options.NumUnseen || options.Size {
		if s.selected && s.loadedUIDNext == s.binding.Alias.MailboxUIDNext && s.now().Before(s.refreshFlagsAt) {
			messages, seen = s.messages, s.seen
		} else if !options.Size {
			if statusRepo, ok := s.repo.(publicMailboxStatusCountsRepository); ok {
				total, unseen, statusUIDValidity, statusUIDNext, _, err := statusRepo.GetPublicMailboxStatusCounts(s.ctx, s.binding.Alias.ID)
				if err != nil {
					return nil, err
				}
				if statusUIDValidity != 0 && statusUIDValidity != s.binding.Alias.MailboxUIDValidity {
					return nil, s.endSession("UIDVALIDITY changed")
				}
				if total > maxMailboxMessages {
					return nil, limitError("Mailbox message limit exceeded")
				}
				if statusUIDNext > 0 {
					uidNext = statusUIDNext
				}
				if options.NumMessages {
					count := uint32(max(total, 0))
					data.NumMessages = &count
				}
				if options.NumRecent {
					data.NumRecent = &zero
				}
				if options.UIDNext {
					data.UIDNext = imap.UID(uidNext)
				}
				if options.UIDValidity {
					data.UIDValidity = s.binding.Alias.MailboxUIDValidity
				}
				if options.NumUnseen {
					unseenCount := uint32(max(unseen, 0))
					data.NumUnseen = &unseenCount
				}
				if options.NumDeleted {
					data.NumDeleted = &zero
				}
				return data, nil
			}
			var err error
			messages, seen, uidNext, err = s.loadMailbox()
			if err != nil {
				return nil, err
			}
		} else {
			var err error
			messages, seen, uidNext, err = s.loadMailbox()
			if err != nil {
				return nil, err
			}
		}
	}
	if options.NumMessages {
		count := uint32(len(messages))
		data.NumMessages = &count
	}
	if options.NumRecent {
		data.NumRecent = &zero
	}
	if options.UIDNext {
		data.UIDNext = imap.UID(uidNext)
	}
	if options.UIDValidity {
		data.UIDValidity = s.binding.Alias.MailboxUIDValidity
	}
	if options.NumUnseen {
		var unseen uint32
		for _, message := range messages {
			if !seen[message.MailboxUID] {
				unseen++
			}
		}
		data.NumUnseen = &unseen
	}
	if options.NumDeleted {
		data.NumDeleted = &zero
	}
	if options.Size {
		var total int64
		for _, message := range messages {
			total += s.messageSize(message)
		}
		data.Size = &total
	}
	return data, nil
}

func (s *Session) Fetch(writer *imapserver.FetchWriter, numberSet imap.NumSet, options *imap.FetchOptions) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.selected {
		return errors.New("INBOX is not selected")
	}
	if err := s.refreshBinding(); err != nil {
		return err
	}
	indexes := s.messageIndexes(numberSet)
	var maxMsgSize int64
	for _, index := range indexes {
		if msgSize := s.messageSize(s.messages[index]); msgSize > maxMsgSize {
			maxMsgSize = msgSize
		}
	}
	scanBudget := min(max(int64(maxFetchScanBytes), maxMsgSize*2), int64(maxSearchBytes))
	for _, index := range indexes {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		message := s.messages[index]
		sequence := uint32(index + 1)
		if err := s.fetchMessage(writer, message, sequence, options, &scanBudget); err != nil {
			return err
		}
	}
	return nil
}

type preparedBodySection struct {
	section   *imap.FetchItemBodySection
	streaming bool
	offset    int64
	length    int64
	data      []byte
}

type preparedBinarySection struct {
	section *imap.FetchItemBinarySection
	data    []byte
}

type preparedBinarySectionSize struct {
	section *imap.FetchItemBinarySectionSize
	size    uint32
}

func (s *Session) fetchMessage(writer *imapserver.FetchWriter, message domain.ArchivedMailboxMessage, sequence uint32, options *imap.FetchOptions, scanBudget *int64) error {
	totalSections := len(options.BodySection) + len(options.BinarySection) + len(options.BinarySectionSize)
	if totalSections > maxFetchSections {
		return limitError("FETCH section count limit exceeded")
	}
	var reader readSeekCloser
	var size int64
	if options.BodyStructure != nil || totalSections > 0 {
		var err error
		reader, size, err = s.openMessage(message)
		if err != nil {
			return err
		}
		defer reader.Close()
	}

	// Validate and prepare every body/binary section BEFORE CreateMessage so an
	// oversized part returns NO [LIMIT] cleanly without leaving a truncated FETCH
	// response frame on the wire for this batch.
	extractBudget := int64(maxFetchExtractBytes)
	preparedBodies := make([]preparedBodySection, 0, len(options.BodySection))
	for _, section := range options.BodySection {
		prepared, err := s.prepareBodySection(reader, size, section, &extractBudget, scanBudget)
		if err != nil {
			return err
		}
		preparedBodies = append(preparedBodies, prepared)
	}
	preparedBinaries := make([]preparedBinarySection, 0, len(options.BinarySection))
	for _, section := range options.BinarySection {
		data, err := s.extractBinarySectionBounded(reader, size, section, &extractBudget, scanBudget)
		if err != nil {
			return err
		}
		preparedBinaries = append(preparedBinaries, preparedBinarySection{section: section, data: data})
	}
	preparedBinarySizes := make([]preparedBinarySectionSize, 0, len(options.BinarySectionSize))
	for _, section := range options.BinarySectionSize {
		sectionSize, err := s.extractBinarySectionSizeBounded(reader, size, section, scanBudget)
		if err != nil {
			return err
		}
		preparedBinarySizes = append(preparedBinarySizes, preparedBinarySectionSize{section: section, size: sectionSize})
	}

	var preparedBodyStructure imap.BodyStructure
	if options.BodyStructure != nil {
		bsMetered := &fetchScanReader{
			ctx:       s.ctx,
			src:       io.NewSectionReader(reader, 0, size),
			remaining: scanBudget,
			limitMsg:  "FETCH scan limit exceeded",
		}
		preparedBodyStructure = imapserver.ExtractBodyStructure(bsMetered)
		if bsMetered.exceeded {
			return limitError("FETCH scan limit exceeded")
		}
		if err := s.ctx.Err(); err != nil {
			return err
		}
	}

	response := writer.CreateMessage(sequence)
	response.WriteUID(imap.UID(message.MailboxUID))
	if options.Flags {
		response.WriteFlags(messageFlags(s.seen[message.MailboxUID]))
	}
	if options.InternalDate {
		response.WriteInternalDate(message.InternalDate)
	}
	if options.RFC822Size {
		if reader != nil {
			response.WriteRFC822Size(size)
		} else {
			response.WriteRFC822Size(s.messageSize(message))
		}
	}
	if options.Envelope {
		response.WriteEnvelope(messageEnvelope(message))
	}
	if options.BodyStructure != nil {
		response.WriteBodyStructure(preparedBodyStructure)
	}
	for _, prepared := range preparedBodies {
		if err := writePreparedBodySection(response, reader, prepared); err != nil {
			return err
		}
	}
	for _, prepared := range preparedBinaries {
		literal := response.WriteBinarySection(prepared.section, int64(len(prepared.data)))
		if _, err := literal.Write(prepared.data); err != nil {
			_ = literal.Close()
			return err
		}
		if err := literal.Close(); err != nil {
			return err
		}
	}
	for _, prepared := range preparedBinarySizes {
		response.WriteBinarySectionSize(prepared.section, prepared.size)
	}
	if err := response.Close(); err != nil {
		return err
	}
	return nil
}

func (s *Session) writeBodySection(response *imapserver.FetchResponseWriter, reader *io.SectionReader, size int64, section *imap.FetchItemBodySection) error {
	budget := int64(maxFetchExtractBytes)
	scanBudget := min(max(int64(maxFetchScanBytes), size*2), int64(maxSearchBytes))
	prepared, err := s.prepareBodySection(reader, size, section, &budget, &scanBudget)
	if err != nil {
		return err
	}
	return writePreparedBodySection(response, reader, prepared)
}

func writePreparedBodySection(response *imapserver.FetchResponseWriter, reader io.ReaderAt, prepared preparedBodySection) error {
	if prepared.streaming {
		src := io.NewSectionReader(reader, prepared.offset, prepared.length)
		literal := response.WriteBodySection(prepared.section, prepared.length)
		_, writeErr := io.CopyN(literal, src, prepared.length)
		closeErr := literal.Close()
		return errors.Join(writeErr, closeErr)
	}
	literal := response.WriteBodySection(prepared.section, int64(len(prepared.data)))
	if _, err := literal.Write(prepared.data); err != nil {
		_ = literal.Close()
		return err
	}
	return literal.Close()
}

func clampPartialWindow(baseOffset, totalLen int64, partial *imap.SectionPartial) (int64, int64) {
	if totalLen < 0 {
		totalLen = 0
	}
	if partial == nil {
		return baseOffset, totalLen
	}
	off := partial.Offset
	if off < 0 {
		off = 0
	}
	if off > totalLen {
		off = totalLen
	}
	length := min(partial.Size, totalLen-off)
	if length < 0 {
		length = 0
	}
	return baseOffset + off, length
}

// findHeaderBodyOffset scans up to maxHeaderBytes from the beginning of a raw
// RFC 5322 message to locate the first empty line separating headers and body
// (\r\n\r\n, \n\n, or a leading empty line \r\n / \n).
func findHeaderBodyOffset(reader io.ReaderAt, size int64) (int64, bool, error) {
	limit := min(size, maxHeaderBytes)
	if limit <= 0 {
		return 0, false, nil
	}
	const (
		stateLineStart = iota
		stateLineStartCR
		stateInLine
	)
	state := stateLineStart
	src := io.NewSectionReader(reader, 0, limit)
	var buf [8192]byte
	var pos int64
	for {
		n, err := src.Read(buf[:])
		for i := 0; i < n; i++ {
			b := buf[i]
			switch state {
			case stateLineStart:
				switch b {
				case '\n':
					return pos + int64(i) + 1, true, nil
				case '\r':
					state = stateLineStartCR
				default:
					state = stateInLine
				}
			case stateLineStartCR:
				if b == '\n' {
					return pos + int64(i) + 1, true, nil
				}
				state = stateInLine
			case stateInLine:
				if b == '\n' {
					state = stateLineStart
				}
			}
		}
		pos += int64(n)
		if err == io.EOF {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
	}
}

func (s *Session) prepareBodySection(reader io.ReaderAt, size int64, section *imap.FetchItemBodySection, budget *int64, scanBudget *int64) (preparedBodySection, error) {
	wholeMessage := len(section.Part) == 0 && section.Specifier == imap.PartSpecifierNone &&
		len(section.HeaderFields) == 0 && len(section.HeaderFieldsNot) == 0
	if wholeMessage {
		offset, length := clampPartialWindow(0, size, section.Partial)
		return preparedBodySection{section: section, streaming: true, offset: offset, length: length}, nil
	}
	// Top-level BODY[TEXT] streams directly from the body offset with O(1) memory,
	// supporting partial previews (e.g. BODY.PEEK[TEXT]<0.1024>) on 100 MiB mail.
	if len(section.Part) == 0 && section.Specifier == imap.PartSpecifierText {
		bodyOffset, found, err := findHeaderBodyOffset(reader, size)
		if err != nil {
			return preparedBodySection{}, err
		}
		if !found {
			if size > maxHeaderBytes {
				return preparedBodySection{}, limitError("FETCH header limit exceeded")
			}
			bodyOffset = size
		}
		offset, length := clampPartialWindow(bodyOffset, size-bodyOffset, section.Partial)
		return preparedBodySection{section: section, streaming: true, offset: offset, length: length}, nil
	}
	if len(section.Part) == 0 && (section.Specifier == imap.PartSpecifierHeader || section.Specifier == imap.PartSpecifierMIME) {
		bodyOffset, found, err := findHeaderBodyOffset(reader, size)
		if err != nil {
			return preparedBodySection{}, err
		}
		if !found && size > maxHeaderBytes {
			return preparedBodySection{}, limitError("FETCH header limit exceeded")
		}
		headerLen := min(size, maxHeaderBytes)
		if found {
			headerLen = bodyOffset
		}
		content := imapserver.ExtractBodySection(io.NewSectionReader(reader, 0, headerLen), section)
		if int64(len(content)) > *budget {
			return preparedBodySection{}, limitError("FETCH body section exceeds limit")
		}
		*budget -= int64(len(content))
		return preparedBodySection{section: section, data: bytes.Clone(content)}, nil
	}
	data, err := s.extractBodyPartBounded(reader, size, section, budget, scanBudget)
	if err != nil {
		return preparedBodySection{}, err
	}
	return preparedBodySection{section: section, data: data}, nil
}

type rawHeaderField struct {
	key string
	raw []byte
}

type fetchMIMEHeader struct {
	fields     []rawHeaderField
	fromMap    textproto.MIMEHeader
	byLowerKey map[string][]string
}

func fetchMIMEHeaderFromMap(h textproto.MIMEHeader) fetchMIMEHeader {
	byLower := make(map[string][]string, len(h))
	for k, vals := range h {
		lk := strings.ToLower(k)
		byLower[lk] = append(byLower[lk], vals...)
	}
	return fetchMIMEHeader{fromMap: h, byLowerKey: byLower}
}

func (h fetchMIMEHeader) has(key string) bool {
	return len(h.byLowerKey[strings.ToLower(key)]) > 0
}

func (h fetchMIMEHeader) get(key string) string {
	vals := h.byLowerKey[strings.ToLower(key)]
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

func (h fetchMIMEHeader) contentType() (string, map[string]string) {
	raw := strings.TrimSpace(h.get("content-type"))
	if raw == "" {
		return "text/plain", nil
	}
	mediaType, params, err := mime.ParseMediaType(raw)
	if err != nil || mediaType == "" {
		return "text/plain", nil
	}
	return strings.ToLower(strings.TrimSpace(mediaType)), params
}

func (h fetchMIMEHeader) serialize(keepFields, dropFields []string) []byte {
	var keep map[string]struct{}
	if len(keepFields) > 0 {
		keep = make(map[string]struct{}, len(keepFields))
		for _, k := range keepFields {
			keep[strings.ToLower(k)] = struct{}{}
		}
	}
	var drop map[string]struct{}
	if len(dropFields) > 0 {
		drop = make(map[string]struct{}, len(dropFields))
		for _, k := range dropFields {
			drop[strings.ToLower(k)] = struct{}{}
		}
	}
	allowKey := func(k string) bool {
		lk := strings.ToLower(k)
		if keep != nil {
			if _, ok := keep[lk]; !ok {
				return false
			}
		}
		if drop != nil {
			if _, ok := drop[lk]; ok {
				return false
			}
		}
		return true
	}

	var buf bytes.Buffer
	if len(h.fields) > 0 {
		for _, f := range h.fields {
			if !allowKey(f.key) {
				continue
			}
			buf.Write(f.raw)
		}
		buf.WriteString("\r\n")
		return buf.Bytes()
	}
	if len(h.fromMap) > 0 {
		keys := make([]string, 0, len(h.fromMap))
		for k := range h.fromMap {
			if allowKey(k) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			for _, v := range h.fromMap[k] {
				buf.WriteString(k)
				buf.WriteString(": ")
				buf.WriteString(v)
				buf.WriteString("\r\n")
			}
		}
	}
	buf.WriteString("\r\n")
	return buf.Bytes()
}

func readBoundedMIMEHeader(br *bufio.Reader, limit int64) (fetchMIMEHeader, error) {
	hdr := fetchMIMEHeader{byLowerKey: make(map[string][]string)}
	var total int64
	for {
		line, err := readLineBounded(br, limit-total)
		if err != nil {
			return fetchMIMEHeader{}, err
		}
		total += int64(len(line))
		if len(line) == 0 {
			// EOF before header terminator.
			if len(hdr.fields) == 0 {
				return fetchMIMEHeader{}, io.EOF
			}
			return hdr, nil
		}
		if bytes.Equal(line, []byte("\r\n")) || bytes.Equal(line, []byte("\n")) {
			return hdr, nil
		}
		trimmed := strings.TrimRight(string(line), "\r\n")
		if (line[0] == ' ' || line[0] == '\t') && len(hdr.fields) > 0 {
			last := &hdr.fields[len(hdr.fields)-1]
			last.raw = append(last.raw, line...)
			lk := strings.ToLower(last.key)
			vals := hdr.byLowerKey[lk]
			if len(vals) > 0 {
				vals[len(vals)-1] += " " + strings.TrimSpace(trimmed)
			}
			continue
		}
		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			// Malformed header line; preserve raw line without indexing.
			continue
		}
		key := strings.TrimSpace(trimmed[:colon])
		val := strings.TrimSpace(trimmed[colon+1:])
		lineCopy := append([]byte(nil), line...)
		hdr.fields = append(hdr.fields, rawHeaderField{key: key, raw: lineCopy})
		lk := strings.ToLower(key)
		hdr.byLowerKey[lk] = append(hdr.byLowerKey[lk], val)
	}
}

func readLineBounded(br *bufio.Reader, remaining int64) ([]byte, error) {
	if remaining <= 0 {
		return nil, limitError("FETCH header limit exceeded")
	}
	var out []byte
	for {
		frag, err := br.ReadSlice('\n')
		if int64(len(out)+len(frag)) > remaining {
			return nil, limitError("FETCH header limit exceeded")
		}
		out = append(out, frag...)
		if err == nil {
			return out, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		return nil, err
	}
}

func openFetchMessagePart(header fetchMIMEHeader, body io.Reader, parentMediaType string) (fetchMIMEHeader, io.Reader, error) {
	mediaType, _ := header.contentType()
	if !header.has("content-type") && parentMediaType == "multipart/digest" {
		mediaType = "message/rfc822"
	}
	if mediaType == "message/rfc822" || mediaType == "message/global" {
		br := bufio.NewReader(body)
		childHeader, err := readBoundedMIMEHeader(br, maxHeaderBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return fetchMIMEHeader{byLowerKey: make(map[string][]string)}, br, nil
			}
			return fetchMIMEHeader{}, nil, err
		}
		return childHeader, br, nil
	}
	return header, body, nil
}

type fetchScanReader struct {
	ctx       context.Context
	src       io.Reader
	remaining *int64
	limitMsg  string
	exceeded  bool
}

func (r *fetchScanReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.remaining == nil {
		return r.src.Read(p)
	}
	if *r.remaining < 0 {
		r.exceeded = true
		return 0, limitError(r.limitMsg)
	}
	maxRead := *r.remaining + 1
	if int64(len(p)) > maxRead {
		p = p[:maxRead]
	}
	n, err := r.src.Read(p)
	if n > 0 {
		*r.remaining -= int64(n)
		if *r.remaining < 0 {
			r.exceeded = true
			return n, limitError(r.limitMsg)
		}
	}
	return n, err
}

// locateMIMEPart streams through MIME multipart containers with O(1) memory
// while skipping unrelated sibling parts (including >16 MiB attachments).
// Every raw byte read (including skipped sibling parts and pre-error reads) is
// metered against scanBudget with live context cancellation checks.
func (s *Session) locateMIMEPart(reader io.ReaderAt, size int64, partPath []int, scanBudget *int64, scanLimitMsg string) (string, fetchMIMEHeader, io.Reader, *fetchScanReader, error) {
	if len(partPath) > maxFetchMIMEDepth {
		return "", fetchMIMEHeader{}, nil, nil, limitError("FETCH MIME nesting limit exceeded")
	}
	for _, num := range partPath {
		if num < 1 {
			return "", fetchMIMEHeader{}, nil, nil, nil
		}
	}
	metered := &fetchScanReader{
		ctx:       s.ctx,
		src:       io.NewSectionReader(reader, 0, size),
		remaining: scanBudget,
		limitMsg:  scanLimitMsg,
	}
	br := bufio.NewReader(metered)
	header, err := readBoundedMIMEHeader(br, maxHeaderBytes)
	if err != nil {
		if metered.exceeded {
			return "", fetchMIMEHeader{}, nil, metered, limitError(scanLimitMsg)
		}
		if ctxErr := s.ctx.Err(); ctxErr != nil {
			return "", fetchMIMEHeader{}, nil, metered, ctxErr
		}
		if errors.Is(err, io.EOF) {
			return "", fetchMIMEHeader{}, nil, metered, nil
		}
		return "", fetchMIMEHeader{}, nil, metered, err
	}
	var body io.Reader = br

	// RFC 3501 / go-imap semantics: part 1 of a non-multipart message refers to
	// the message itself.
	mediaType, _ := header.contentType()
	if !strings.HasPrefix(mediaType, "multipart/") && len(partPath) > 0 && partPath[0] == 1 {
		partPath = partPath[1:]
	}

	var parentMediaType string
	partsScanned := 0
	for i := 0; i < len(partPath); i++ {
		if err := s.ctx.Err(); err != nil {
			return "", fetchMIMEHeader{}, nil, metered, err
		}
		partNum := partPath[i]
		header, body, err = openFetchMessagePart(header, body, parentMediaType)
		if err != nil {
			if metered.exceeded {
				return "", fetchMIMEHeader{}, nil, metered, limitError(scanLimitMsg)
			}
			return "", fetchMIMEHeader{}, nil, metered, err
		}
		mediaType, params := header.contentType()
		if !strings.HasPrefix(mediaType, "multipart/") {
			if partNum != 1 {
				return "", fetchMIMEHeader{}, nil, metered, nil
			}
			continue
		}
		boundary := strings.TrimSpace(params["boundary"])
		if boundary == "" {
			return "", fetchMIMEHeader{}, nil, metered, nil
		}
		mr := multipart.NewReader(body, boundary)
		found := false
		for j := 1; j <= partNum; j++ {
			if err := s.ctx.Err(); err != nil {
				return "", fetchMIMEHeader{}, nil, metered, err
			}
			partsScanned++
			if partsScanned > maxFetchMIMEParts {
				return "", fetchMIMEHeader{}, nil, metered, limitError("FETCH MIME part count limit exceeded")
			}
			p, nextErr := mr.NextRawPart()
			if nextErr != nil {
				if metered.exceeded {
					return "", fetchMIMEHeader{}, nil, metered, limitError(scanLimitMsg)
				}
				if ctxErr := s.ctx.Err(); ctxErr != nil {
					return "", fetchMIMEHeader{}, nil, metered, ctxErr
				}
				var limit *imap.Error
				if errors.As(nextErr, &limit) {
					return "", fetchMIMEHeader{}, nil, metered, nextErr
				}
				return "", fetchMIMEHeader{}, nil, metered, nil
			}
			if j == partNum {
				parentMediaType = mediaType
				header = fetchMIMEHeaderFromMap(p.Header)
				body = p
				found = true
				break
			}
			_ = p.Close()
		}
		if !found {
			return "", fetchMIMEHeader{}, nil, metered, nil
		}
	}
	return parentMediaType, header, body, metered, nil
}

func readBoundedWithPartial(src io.Reader, partial *imap.SectionPartial, budget *int64, limitMsg string) ([]byte, error) {
	if *budget < 0 {
		return nil, limitError(limitMsg)
	}
	if partial != nil {
		off := max(partial.Offset, 0)
		want := max(partial.Size, 0)
		if off > 0 {
			if _, err := io.CopyN(io.Discard, src, off); err != nil {
				if errors.Is(err, io.EOF) {
					return nil, nil
				}
				return nil, err
			}
		}
		if want == 0 {
			return nil, nil
		}
		readCap := min(want, *budget+1)
		var buf bytes.Buffer
		if _, err := io.Copy(&buf, io.LimitReader(src, readCap)); err != nil {
			return nil, err
		}
		if int64(buf.Len()) > *budget {
			return nil, limitError(limitMsg)
		}
		*budget -= int64(buf.Len())
		return buf.Bytes(), nil
	}
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(src, *budget+1)); err != nil {
		return nil, err
	}
	if int64(buf.Len()) > *budget {
		return nil, limitError(limitMsg)
	}
	*budget -= int64(buf.Len())
	return buf.Bytes(), nil
}

func (s *Session) extractBodyPartBounded(reader io.ReaderAt, size int64, section *imap.FetchItemBodySection, budget *int64, scanBudget *int64) ([]byte, error) {
	const scanLimitMsg = "FETCH scan limit exceeded"
	parentMediaType, header, body, metered, err := s.locateMIMEPart(reader, size, section.Part, scanBudget, scanLimitMsg)
	if err != nil || body == nil {
		return nil, err
	}
	if len(section.Part) > 0 {
		switch section.Specifier {
		case imap.PartSpecifierHeader, imap.PartSpecifierText:
			header, body, err = openFetchMessagePart(header, body, parentMediaType)
			if err != nil {
				if metered != nil && metered.exceeded {
					return nil, limitError(scanLimitMsg)
				}
				return nil, err
			}
		}
	}

	writeHeader := true
	switch section.Specifier {
	case imap.PartSpecifierNone:
		writeHeader = len(section.Part) == 0
	case imap.PartSpecifierText:
		writeHeader = false
	}

	var readers []io.Reader
	if writeHeader {
		hdrBytes := header.serialize(section.HeaderFields, section.HeaderFieldsNot)
		readers = append(readers, bytes.NewReader(hdrBytes))
	}
	switch section.Specifier {
	case imap.PartSpecifierNone, imap.PartSpecifierText:
		readers = append(readers, body)
	}
	if len(readers) == 0 {
		return nil, nil
	}
	var src io.Reader = readers[0]
	if len(readers) > 1 {
		src = io.MultiReader(readers...)
	}
	data, err := readBoundedWithPartial(src, section.Partial, budget, "FETCH body section exceeds limit")
	if metered != nil && metered.exceeded {
		return nil, limitError(scanLimitMsg)
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (s *Session) extractBinarySectionBounded(reader io.ReaderAt, size int64, section *imap.FetchItemBinarySection, budget *int64, scanBudget *int64) ([]byte, error) {
	const scanLimitMsg = "FETCH scan limit exceeded"
	_, header, body, metered, err := s.locateMIMEPart(reader, size, section.Part, scanBudget, scanLimitMsg)
	if err != nil || body == nil {
		return nil, err
	}
	decoded := decodeTransferEncoding(body, header.get("content-transfer-encoding"))
	var src io.Reader = decoded
	if len(section.Part) == 0 {
		src = io.MultiReader(bytes.NewReader(header.serialize(nil, nil)), decoded)
	}
	data, err := readBoundedWithPartial(src, section.Partial, budget, "FETCH binary section exceeds limit")
	if metered != nil && metered.exceeded {
		return nil, limitError(scanLimitMsg)
	}
	if err != nil {
		var limit *imap.Error
		if errors.As(err, &limit) || s.ctx.Err() != nil {
			return nil, err
		}
		// Match go-imap's graceful empty result on malformed CTE payloads.
		return nil, nil
	}
	return data, nil
}

func (s *Session) extractBinarySectionSizeBounded(reader io.ReaderAt, size int64, section *imap.FetchItemBinarySectionSize, scanBudget *int64) (uint32, error) {
	const scanLimitMsg = "FETCH binary section size exceeds limit"
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	if scanBudget == nil || *scanBudget < 0 {
		return 0, limitError(scanLimitMsg)
	}
	_, header, body, metered, err := s.locateMIMEPart(reader, size, section.Part, scanBudget, scanLimitMsg)
	if err != nil || body == nil {
		return 0, err
	}
	decoded := decodeTransferEncoding(body, header.get("content-transfer-encoding"))
	var src io.Reader = decoded
	if len(section.Part) == 0 {
		src = io.MultiReader(bytes.NewReader(header.serialize(nil, nil)), decoded)
	}
	var buf [32 << 10]byte
	var n int64
	for {
		if err := s.ctx.Err(); err != nil {
			return 0, err
		}
		readN, readErr := src.Read(buf[:])
		n += int64(readN)
		if metered != nil && metered.exceeded {
			return 0, limitError(scanLimitMsg)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			var limit *imap.Error
			if errors.As(readErr, &limit) || s.ctx.Err() != nil {
				return 0, readErr
			}
			return 0, nil
		}
	}
	if n > int64(^uint32(0)) {
		return ^uint32(0), nil
	}
	return uint32(n), nil
}

func (s *Session) Search(kind imapserver.NumKind, criteria *imap.SearchCriteria, _ *imap.SearchOptions) (*imap.SearchData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.selected {
		return nil, errors.New("INBOX is not selected")
	}
	if err := s.refreshBinding(); err != nil {
		return nil, err
	}
	if err := checkSearchCriteria(criteria, 0); err != nil {
		return nil, err
	}
	remaining := int64(maxSearchBytes)
	var sequenceSet imap.SeqSet
	var uidSet imap.UIDSet
	data := &imap.SearchData{}
	candidates := s.searchCandidateIndexes(criteria)
	compiled := s.compileSearchCriteria(criteria)
	for _, index := range candidates {
		if err := s.ctx.Err(); err != nil {
			return nil, err
		}
		message := s.messages[index]
		sequence := uint32(index + 1)
		content := searchContent{session: s, message: message, remaining: &remaining}
		matched, err := s.messageMatchesCompiled(&content, sequence, criteria, compiled, true)
		if content.file != nil {
			_ = content.file.Close()
		}
		if err != nil {
			return nil, err
		}
		if !matched {
			continue
		}
		var number uint32
		if kind == imapserver.NumKindUID {
			uidSet.AddNum(imap.UID(message.MailboxUID))
			number = message.MailboxUID
		} else {
			sequenceSet.AddNum(sequence)
			number = sequence
		}
		if data.Min == 0 || number < data.Min {
			data.Min = number
		}
		if number > data.Max {
			data.Max = number
		}
		data.Count++
	}
	if kind == imapserver.NumKindUID {
		data.All = uidSet
	} else {
		data.All = sequenceSet
	}
	return data, nil
}

// Check even unreachable branches and searches on empty mailboxes.
func checkSearchCriteria(criteria *imap.SearchCriteria, depth int) error {
	nodes := 0
	return checkSearchCriteriaNodes(criteria, depth, &nodes)
}

func checkSearchCriteriaNodes(criteria *imap.SearchCriteria, depth int, nodes *int) error {
	if criteria == nil {
		return nil
	}
	if depth > maxSearchDepth {
		return limitError("SEARCH nesting limit exceeded")
	}
	*nodes++
	if *nodes > maxSearchNodes {
		return limitError("SEARCH criteria limit exceeded")
	}
	if criteria.ModSeq != nil {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeCannot, Text: "MODSEQ is not supported"}
	}
	for i := range criteria.Not {
		if err := checkSearchCriteriaNodes(&criteria.Not[i], depth+1, nodes); err != nil {
			return err
		}
	}
	for i := range criteria.Or {
		for j := range criteria.Or[i] {
			if err := checkSearchCriteriaNodes(&criteria.Or[i][j], depth+1, nodes); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Session) messageMatches(content *searchContent, sequence uint32, criteria *imap.SearchCriteria) (bool, error) {
	return s.messageMatchesCompiled(content, sequence, criteria, nil, false)
}

func (s *Session) messageMatchesCompiled(content *searchContent, sequence uint32, criteria *imap.SearchCriteria, compiled *compiledSearchCriteria, skipTopRanges bool) (bool, error) {
	if err := s.ctx.Err(); err != nil {
		return false, err
	}
	if criteria == nil {
		return true, nil
	}
	message := content.message
	if !skipTopRanges {
		if compiled != nil && len(compiled.seqRanges[criteria]) > 0 {
			for _, ranges := range compiled.seqRanges[criteria] {
				if !sortedRangesContain(ranges, sequence) {
					return false, nil
				}
			}
		} else {
			for _, set := range criteria.SeqNum {
				if !numericRangeContains(set, sequence, uint32(len(s.messages))) {
					return false, nil
				}
			}
		}
		if compiled != nil && len(compiled.uidRanges[criteria]) > 0 {
			for _, ranges := range compiled.uidRanges[criteria] {
				if !sortedRangesContain(ranges, message.MailboxUID) {
					return false, nil
				}
			}
		} else {
			for _, set := range criteria.UID {
				maximum := uint32(0)
				if len(s.uids) > 0 {
					maximum = s.uids[len(s.uids)-1]
				}
				if !numericRangeContains(set, message.MailboxUID, maximum) {
					return false, nil
				}
			}
		}
	}
	if !dateMatches(message.InternalDate, criteria.Since, criteria.Before) {
		return false, nil
	}
	if (!criteria.SentSince.IsZero() || !criteria.SentBefore.IsZero()) &&
		(message.HeaderDate == nil || !dateMatches(*message.HeaderDate, criteria.SentSince, criteria.SentBefore)) {
		return false, nil
	}
	seen := s.seen[message.MailboxUID]
	for _, flag := range criteria.Flag {
		if !seen || !strings.EqualFold(string(flag), string(imap.FlagSeen)) {
			return false, nil
		}
	}
	for _, flag := range criteria.NotFlag {
		if seen && strings.EqualFold(string(flag), string(imap.FlagSeen)) {
			return false, nil
		}
	}
	if criteria.Larger != 0 || criteria.Smaller != 0 {
		size, err := content.size()
		if err != nil || (criteria.Larger != 0 && size <= criteria.Larger) || (criteria.Smaller != 0 && size >= criteria.Smaller) {
			return false, err
		}
	}
	if len(criteria.Header)+len(criteria.Body)+len(criteria.Text) > 0 {
		if err := content.open(); err != nil {
			return false, err
		}
		if len(criteria.Header)+len(criteria.Body) > 0 {
			if err := content.readHeader(); err != nil {
				return false, err
			}
		}
	}
	for _, header := range criteria.Header {
		if !content.matchHeader(header) {
			return false, nil
		}
	}
	for _, pattern := range criteria.Body {
		if matched, err := content.contains(content.bodyOffset, pattern); err != nil || !matched {
			return false, err
		}
	}
	for _, pattern := range criteria.Text {
		if matched, err := content.contains(0, pattern); err != nil || !matched {
			return false, err
		}
	}
	for i := range criteria.Not {
		matched, err := s.messageMatchesCompiled(content, sequence, &criteria.Not[i], compiled, false)
		if err != nil || matched {
			return false, err
		}
	}
	for i := range criteria.Or {
		pair := &criteria.Or[i]
		left, err := s.messageMatchesCompiled(content, sequence, &pair[0], compiled, false)
		if err != nil {
			return false, err
		}
		if left {
			continue
		}
		right, err := s.messageMatchesCompiled(content, sequence, &pair[1], compiled, false)
		if err != nil || !right {
			return false, err
		}
	}
	return true, nil
}

// One verified file per message, one disk budget for the entire SEARCH.
type searchContent struct {
	session    *Session
	message    domain.ArchivedMailboxMessage
	remaining  *int64
	opened     bool
	file       *os.File
	header     textproto.MIMEHeader
	bodyOffset int64
}

func (c *searchContent) open() error {
	if c.opened || c.message.ContentState != domain.ArchiveContentAvailable || c.message.ContentBytes <= 0 {
		return nil
	}
	// Store.OpenArchivedContent reads the whole file before returning it.
	if c.message.ContentBytes > *c.remaining {
		return limitError("SEARCH scan limit exceeded")
	}
	*c.remaining -= c.message.ContentBytes
	c.opened = true
	file, err := c.session.repo.OpenArchivedContent(c.message)
	if err == nil {
		c.file = file
	}
	return nil
}

func (c *searchContent) size() (int64, error) {
	if _, ok := c.session.repo.(archiveStatter); ok {
		return c.session.messageSize(c.message), nil
	}
	if err := c.open(); err != nil {
		return 0, err
	}
	if c.file != nil {
		return c.message.ContentBytes, nil
	}
	return int64(len(placeholderMIME(c.message, c.session.binding.Alias.Address))), nil
}

func (c *searchContent) ReadAt(p []byte, off int64) (int, error) {
	if err := c.session.ctx.Err(); err != nil {
		return 0, err
	}
	if *c.remaining == 0 {
		return 0, limitError("SEARCH scan limit exceeded")
	}
	n, err := c.file.ReadAt(p[:min(int64(len(p)), *c.remaining)], off)
	*c.remaining -= int64(n)
	if n < len(p) && err == nil {
		err = limitError("SEARCH scan limit exceeded")
	}
	return n, err
}

func (c *searchContent) readHeader() error {
	if c.file == nil || c.header != nil {
		return nil
	}
	section := io.NewSectionReader(c, 0, min(c.message.ContentBytes, maxHeaderBytes))
	reader := bufio.NewReader(section)
	header, err := textproto.NewReader(reader).ReadMIMEHeader()
	if err != nil {
		var limit *imap.Error
		if errors.As(err, &limit) || c.session.ctx.Err() != nil {
			return err
		}
		if errors.Is(err, io.EOF) && c.message.ContentBytes > maxHeaderBytes {
			return limitError("SEARCH header limit exceeded")
		}
		// Malformed headers have no reliable body offset.
		c.header, c.bodyOffset = textproto.MIMEHeader{}, -1
		return nil
	}
	position, err := section.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	c.header, c.bodyOffset = header, position-int64(reader.Buffered())
	return nil
}

func newMIMEWordDecoder() mime.WordDecoder {
	return mime.WordDecoder{
		CharsetReader: func(label string, input io.Reader) (io.Reader, error) {
			return charset.NewReaderLabel(label, input)
		},
	}
}

func (c *searchContent) matchHeader(field imap.SearchCriteriaHeaderField) bool {
	needle := strings.ToLower(field.Value)
	if c.file == nil {
		value := messageHeaderValue(c.message, field.Key)
		return value != "" && strings.Contains(strings.ToLower(value), needle)
	}
	decoder := newMIMEWordDecoder()
	for _, value := range c.header.Values(field.Key) {
		if strings.Contains(strings.ToLower(value), needle) {
			return true
		}
		if decoded, err := decoder.DecodeHeader(value); err == nil && strings.Contains(strings.ToLower(decoded), needle) {
			return true
		}
	}
	return false
}

func (c *searchContent) contains(offset int64, pattern string) (bool, error) {
	if c.file == nil || offset < 0 {
		return false, nil
	}
	if pattern == "" {
		return true, nil
	}
	matched, err := readerContainsFoldContext(
		c.session.ctx,
		io.NewSectionReader(c, offset, c.message.ContentBytes-offset),
		pattern,
	)
	if err != nil || matched {
		return matched, err
	}
	return c.containsDecodedMIME(offset, pattern)
}

func (c *searchContent) containsDecodedMIME(offset int64, pattern string) (bool, error) {
	if c.file == nil || *c.remaining <= 0 {
		return false, nil
	}
	if err := c.readHeader(); err != nil {
		return false, err
	}
	if c.bodyOffset < 0 {
		return false, nil
	}
	if offset == 0 {
		needle := strings.ToLower(pattern)
		decoder := newMIMEWordDecoder()
		for _, values := range c.header {
			for _, value := range values {
				if decoded, err := decoder.DecodeHeader(value); err == nil && strings.Contains(strings.ToLower(decoded), needle) {
					return true, nil
				}
			}
		}
	}
	ct := c.header.Get("Content-Type")
	cte := strings.ToLower(strings.TrimSpace(c.header.Get("Content-Transfer-Encoding")))
	mediaType, params, _ := mime.ParseMediaType(ct)
	isMultipart := strings.HasPrefix(strings.ToLower(mediaType), "multipart/") && params["boundary"] != ""
	needsDecode := isMultipart ||
		cte == "base64" || cte == "quoted-printable" ||
		(params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") && !strings.EqualFold(params["charset"], "us-ascii"))
	if !needsDecode {
		return false, nil
	}
	rawBudget := min(c.message.ContentBytes-c.bodyOffset, *c.remaining)
	if rawBudget <= 0 {
		return false, nil
	}
	decodeBudget := min(int64(maxSearchDecodeBytes), *c.remaining)
	if decodeBudget <= 0 {
		return false, nil
	}
	// Separate raw MIME stream budget (charged once at the outermost reader) from
	// decoded text budget (charged once per decoded leaf stream) so nested
	// multipart containers never double-deduct a single budget.
	section := io.NewSectionReader(c, c.bodyOffset, rawBudget)
	rawLimited := &budgetedReader{r: section, remaining: &rawBudget}
	partsVisited := 0
	return c.matchDecodedPart(rawLimited, c.header, pattern, 0, &partsVisited, &decodeBudget)
}

func decodeTransferEncoding(r io.Reader, cte string) io.Reader {
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, &stripWhitespaceReader{r: r})
	case "quoted-printable":
		return quotedprintable.NewReader(r)
	default:
		return r
	}
}

type stripWhitespaceReader struct {
	r io.Reader
}

func (s *stripWhitespaceReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	out := 0
	for i := 0; i < n; i++ {
		switch p[i] {
		case '\r', '\n', ' ', '\t':
			continue
		default:
			p[out] = p[i]
			out++
		}
	}
	if out == 0 && err == nil && n > 0 {
		return s.Read(p)
	}
	return out, err
}

func (c *searchContent) matchDecodedPart(
	body io.Reader,
	header textproto.MIMEHeader,
	pattern string,
	depth int,
	partsVisited *int,
	decodeBudget *int64,
) (bool, error) {
	if err := c.session.ctx.Err(); err != nil {
		return false, err
	}
	if depth > 8 || *partsVisited >= 64 || *decodeBudget <= 0 {
		return false, nil
	}
	*partsVisited++
	mediaType, params, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || mediaType == "" {
		mediaType = "text/plain"
		params = nil
	}
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	decoded := decodeTransferEncoding(body, header.Get("Content-Transfer-Encoding"))
	if strings.HasPrefix(mediaType, "multipart/") {
		boundary := strings.TrimSpace(params["boundary"])
		if boundary == "" {
			return false, nil
		}
		mr := multipart.NewReader(decoded, boundary)
		for *partsVisited < 64 && *decodeBudget > 0 {
			if err := c.session.ctx.Err(); err != nil {
				return false, err
			}
			part, nextErr := mr.NextRawPart()
			if nextErr != nil {
				var limit *imap.Error
				if errors.As(nextErr, &limit) || c.session.ctx.Err() != nil {
					return false, nextErr
				}
				return false, nil
			}
			matched, matchErr := c.matchDecodedPart(part, part.Header, pattern, depth+1, partsVisited, decodeBudget)
			_ = part.Close()
			if matchErr != nil || matched {
				return matched, matchErr
			}
		}
		return false, nil
	}
	if !strings.HasPrefix(mediaType, "text/") && mediaType != "message/rfc822" {
		return false, nil
	}
	r := io.Reader(&budgetedReader{r: decoded, remaining: decodeBudget})
	if cs := strings.TrimSpace(params["charset"]); cs != "" && !strings.EqualFold(cs, "utf-8") && !strings.EqualFold(cs, "us-ascii") {
		if converted, csErr := charset.NewReaderLabel(cs, r); csErr == nil {
			r = converted
		}
	}
	matched, err := readerContainsFoldContext(c.session.ctx, r, pattern)
	if err != nil {
		var limit *imap.Error
		if errors.As(err, &limit) || c.session.ctx.Err() != nil {
			return false, err
		}
		// Ignore malformed base64/quoted-printable payloads during search fallback.
		return false, nil
	}
	return matched, nil
}

type budgetedReader struct {
	r         io.Reader
	remaining *int64
}

func (b *budgetedReader) Read(p []byte) (int, error) {
	if *b.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > *b.remaining {
		p = p[:*b.remaining]
	}
	n, err := b.r.Read(p)
	*b.remaining -= int64(n)
	return n, err
}

func (s *Session) Poll(writer *imapserver.UpdateWriter, _ bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.poll(writer, true)
}

func (s *Session) poll(writer *imapserver.UpdateWriter, triggerWake bool) error {
	if !s.selected {
		return nil
	}
	if err := s.refreshBinding(); err != nil {
		return err
	}
	if triggerWake {
		s.wakeMailbox()
	}
	// Consumption alone doesn't advance UIDNEXT. Bound how often it triggers
	// a snapshot read, even on busy connections.
	_, hasSnapshot := s.repo.(publicMailboxSnapshotRepository)
	_, hasPublicFlags := s.repo.(publicMailboxRepository)
	hasFlags := hasSnapshot || hasPublicFlags
	if s.binding.Alias.MailboxUIDNext == s.loadedUIDNext && (!hasFlags || s.now().Before(s.refreshFlagsAt)) {
		return nil
	}
	messages, seen, uidNext, err := s.loadMailbox()
	if err != nil {
		return err
	}
	oldUIDs, oldSeen := s.uids, s.seen
	s.applyMailbox(messages, seen, uidNext)
	// Never silently renumber an existing selection after archive removal.
	for i, uid := range oldUIDs {
		if i >= len(s.uids) || s.uids[i] != uid {
			return s.endSession("Mailbox sequence changed")
		}
	}
	if len(messages) != len(oldUIDs) {
		if err := writer.WriteNumMessages(uint32(len(messages))); err != nil {
			return err
		}
	}
	for i, uid := range oldUIDs {
		if oldSeen[uid] != seen[uid] {
			if err := writer.WriteMessageFlags(uint32(i+1), imap.UID(uid), messageFlags(seen[uid])); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Session) Idle(writer *imapserver.UpdateWriter, stop <-chan struct{}) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-stop:
		return nil
	default:
	}
	if s.transport != nil {
		if err := s.transport.setIdle(true); err != nil {
			return err
		}
		defer s.transport.setIdle(false)
	}
	timeout := time.NewTimer(idleTimeout)
	defer timeout.Stop()
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	var changes <-chan struct{}
	var aliasScoped bool
	subscribe := func() {
		if !s.selected {
			return
		}
		if s.aliasMailboxChanges != nil {
			if ch, _ := s.aliasMailboxChanges(s.binding.Alias.ID); ch != nil {
				changes = ch
				aliasScoped = true
				return
			}
		}
		if s.mailboxChanges != nil {
			changes, _ = s.mailboxChanges(s.binding.Account.ID)
			aliasScoped = false
		}
	}
	subscribe()
	triggerWake := true
	for {
		if err := s.poll(writer, triggerWake); err != nil {
			// Returning alone leaves go-imap blocked on the client's DONE.
			if s.transport != nil {
				_ = s.transport.Close()
			}
			return err
		}
		select {
		case <-timeout.C:
			return s.endSession("IDLE timeout")
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-stop:
			return nil
		case <-ticker.C:
			triggerWake = true
			if changes == nil {
				subscribe()
			}
		case _, open := <-changes:
			// Account-level broadcasts fan out across all idling aliases under
			// the same account; refresh binding and only read messages if this
			// alias's UIDNEXT or flag window actually moved, without triggering
			// a thundering-herd upstream demand sync for unaffected aliases.
			triggerWake = aliasScoped
			if !open {
				previous := changes
				subscribe()
				if changes == previous {
					changes = nil
				}
			}
		}
	}
}

func (s *Session) Create(string, *imap.CreateOptions) error { return readOnlyError() }
func (s *Session) Delete(string) error                      { return readOnlyError() }
func (s *Session) Rename(string, string, *imap.RenameOptions) error {
	return readOnlyError()
}
func (s *Session) Subscribe(string) error   { return readOnlyError() }
func (s *Session) Unsubscribe(string) error { return readOnlyError() }
func (s *Session) Append(string, imap.LiteralReader, *imap.AppendOptions) (*imap.AppendData, error) {
	return nil, readOnlyError()
}
func (s *Session) Store(*imapserver.FetchWriter, imap.NumSet, *imap.StoreFlags, *imap.StoreOptions) error {
	return readOnlyError()
}
func (s *Session) Copy(imap.NumSet, string) (*imap.CopyData, error) {
	return nil, readOnlyError()
}
func (s *Session) Move(*imapserver.MoveWriter, imap.NumSet, string) error {
	return readOnlyError()
}
func (s *Session) Expunge(*imapserver.ExpungeWriter, *imap.UIDSet) error {
	return readOnlyError()
}

func readOnlyError() error {
	return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCode("READ-ONLY"), Text: "Mailbox is read-only"}
}

func limitError(text string) error {
	return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeLimit, Text: text}
}

func messageFlags(seen bool) []imap.Flag {
	if seen {
		return []imap.Flag{imap.FlagSeen}
	}
	return nil
}

func (s *Session) endSession(reason string) error {
	s.clearSelection()
	s.cancel()
	if s.bye != nil {
		_ = s.bye(reason)
	}
	return &imap.Error{Type: imap.StatusResponseTypeBye, Text: reason}
}

func noSuchMailbox() error {
	return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeNonExistent, Text: "No such mailbox"}
}

func isInbox(value string) bool { return strings.EqualFold(strings.TrimSpace(value), "INBOX") }

func (s *Session) ensureAuthenticated() error {
	if s.binding.Alias.ID < 1 || s.credentialVersion < 1 {
		return imapserver.ErrAuthFailed
	}
	return nil
}

func (s *Session) refreshBinding() error {
	if err := s.ensureAuthenticated(); err != nil {
		return err
	}
	binding, err := s.repo.GetMailboxBindingByAddress(s.ctx, s.binding.Alias.Address)
	if err == nil && s.selected && binding.Alias.MailboxUIDValidity != s.selectedUIDValidity {
		return s.endSession("UIDVALIDITY changed")
	}
	if err != nil ||
		binding.Alias.ID != s.binding.Alias.ID ||
		binding.Alias.AccountID != s.binding.Alias.AccountID ||
		binding.Account.ID != s.binding.Account.ID ||
		domain.NormalizeEmail(binding.Alias.Address) != domain.NormalizeEmail(s.binding.Alias.Address) ||
		binding.Alias.CredentialMode != domain.AliasCredentialModeV2 ||
		!binding.Alias.Enabled || !binding.Account.Enabled ||
		binding.Alias.CredentialVersion != s.credentialVersion {
		return imapserver.ErrAuthFailed
	}
	s.binding = binding
	return nil
}

type readSeekCloser interface {
	io.Reader
	io.ReaderAt
	io.Seeker
	io.Closer
}

type bytesReadSeekCloser struct{ *bytes.Reader }

func (bytesReadSeekCloser) Close() error { return nil }

func (s *Session) openMessage(message domain.ArchivedMailboxMessage) (readSeekCloser, int64, error) {
	if message.ContentState == domain.ArchiveContentAvailable {
		file, err := s.repo.OpenArchivedContent(message)
		if err == nil {
			return file, message.ContentBytes, nil
		}
	}
	content := placeholderMIME(message, s.binding.Alias.Address)
	return bytesReadSeekCloser{bytes.NewReader(content)}, int64(len(content)), nil
}

func (s *Session) messageSize(message domain.ArchivedMailboxMessage) int64 {
	if message.ContentState == domain.ArchiveContentAvailable && message.ContentBytes > 0 {
		if statter, ok := s.repo.(archiveStatter); ok {
			if statter.HasArchivedContentFile(message) {
				return message.ContentBytes
			}
			return int64(len(placeholderMIME(message, s.binding.Alias.Address)))
		}
		file, err := s.repo.OpenArchivedContent(message)
		if err == nil {
			_ = file.Close()
			return message.ContentBytes
		}
	}
	return int64(len(placeholderMIME(message, s.binding.Alias.Address)))
}

func placeholderMIME(message domain.ArchivedMailboxMessage, recipient string) []byte {
	subject := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(message.Subject, "\r", " "), "\n", " "))
	if subject == "" {
		subject = "Archived message"
	}
	reason := "邮件正文不可用"
	switch message.ContentState {
	case domain.ArchiveContentEvicted:
		reason = "邮件正文已按全局容量上限淘汰"
	case domain.ArchiveContentOversized:
		reason = "邮件超过单封 100 MiB 上限，仅保留元数据"
	case domain.ArchiveContentMissing:
		reason = "邮件归档文件缺失，仅保留元数据"
	case domain.ArchiveContentMetadata:
		reason = "该邮件来自升级前快照，仅迁移了标题与时间"
	}
	date := message.InternalDate
	if date.IsZero() {
		date = time.Unix(0, 0).UTC()
	}
	messageID := sanitizeHeader(message.MessageID)
	if messageID == "" {
		messageID = fmt.Sprintf("<archive-%d@localhost>", message.ID)
	} else if !strings.HasPrefix(messageID, "<") || !strings.HasSuffix(messageID, ">") {
		messageID = "<" + strings.Trim(messageID, "<>") + ">"
	}
	return []byte(fmt.Sprintf(
		"From: archive@localhost\r\nTo: %s\r\nDate: %s\r\nSubject: %s\r\nMessage-ID: %s\r\nX-Mail-Archive-State: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n%s。\r\n原标题：%s\r\n",
		sanitizeHeader(recipient), date.Format(time.RFC1123Z), mime.QEncoding.Encode("utf-8", subject),
		messageID, sanitizeHeader(message.ContentState), reason, subject,
	))
}

func sanitizeHeader(value string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(value, "\r", ""), "\n", ""))
}

func messageEnvelope(message domain.ArchivedMailboxMessage) *imap.Envelope {
	date := message.InternalDate
	if message.HeaderDate != nil {
		date = *message.HeaderDate
	}
	return &imap.Envelope{
		Date:      date,
		Subject:   message.Subject,
		From:      imapAddresses(message.From),
		To:        imapAddresses(message.To),
		Cc:        imapAddresses(message.CC),
		MessageID: strings.Trim(strings.TrimSpace(message.MessageID), "<>"),
	}
}

func imapAddresses(addresses []domain.MailAddress) []imap.Address {
	result := make([]imap.Address, 0, len(addresses))
	for _, address := range addresses {
		mailbox, host, ok := strings.Cut(address.Email, "@")
		if !ok {
			continue
		}
		result = append(result, imap.Address{Name: address.Name, Mailbox: mailbox, Host: host})
	}
	return result
}

func dateMatches(value, since, before time.Time) bool {
	value = time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, time.UTC)
	return (since.IsZero() || !value.Before(since)) && (before.IsZero() || value.Before(before))
}

func messageHeaderValue(message domain.ArchivedMailboxMessage, key string) string {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "subject":
		return message.Subject
	case "message-id":
		return message.MessageID
	case "from":
		return joinAddresses(message.From)
	case "to":
		return joinAddresses(message.To)
	case "cc":
		return joinAddresses(message.CC)
	case "date":
		if message.HeaderDate != nil {
			return message.HeaderDate.Format(time.RFC1123Z)
		}
	}
	return ""
}

func joinAddresses(addresses []domain.MailAddress) string {
	values := make([]string, 0, len(addresses))
	for _, address := range addresses {
		values = append(values, address.Name+" "+address.Email)
	}
	sort.Strings(values)
	return strings.Join(values, ", ")
}

var searchReaders = sync.Pool{New: func() any { return bufio.NewReader(nil) }}

func readerContainsFold(reader io.Reader, pattern string) (bool, error) {
	return readerContainsFoldContext(context.Background(), reader, pattern)
}

func readerContainsFoldContext(ctx context.Context, reader io.Reader, pattern string) (bool, error) {
	if pattern == "" {
		return true, nil
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	// KMP carries only the matched prefix across reads, including split UTF-8.
	needle := []rune(strings.ToLower(pattern))
	prefix := make([]int, len(needle))
	advance := func(n int, r rune) int {
		for n > 0 && needle[n] != r {
			n = prefix[n-1]
		}
		if needle[n] == r {
			n++
		}
		return n
	}
	for i := 1; i < len(needle); i++ {
		prefix[i] = advance(prefix[i-1], needle[i])
	}
	buffer := searchReaders.Get().(*bufio.Reader)
	buffer.Reset(reader)
	defer func() {
		buffer.Reset(nil)
		searchReaders.Put(buffer)
	}()
	matched := 0
	readCount := 0
	for {
		if ctx != nil && readCount&0xff == 0 {
			if err := ctx.Err(); err != nil {
				return false, err
			}
		}
		readCount++
		r, _, err := buffer.ReadRune()
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		matched = advance(matched, unicode.ToLower(r))
		if matched == len(needle) {
			return true, nil
		}
	}
}
