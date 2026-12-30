package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	stdmail "net/mail"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"icloud-api/internal/domain"
)

const (
	archiveContentAvailable = domain.ArchiveContentAvailable
	archiveContentEvicted   = domain.ArchiveContentEvicted
	archiveContentMetadata  = domain.ArchiveContentMetadata
	archiveContentOversized = domain.ArchiveContentOversized
	archiveContentMissing   = domain.ArchiveContentMissing
	maxOTPHistory           = 100
)

type ArchiveStats struct {
	ContentBytes int64
	ContentLimit int64
	MessageCount int64
	EvictedCount int64
}

const archiveSourceResetPrefix = "source-reset-account-"

type archiveAccountLock struct {
	mu    sync.Mutex
	users int
}

func (s *Store) lockMailArchiveAccount(accountID int64) func() {
	if s == nil || accountID < 1 {
		return func() {}
	}
	s.mailArchiveLocksMu.Lock()
	if s.mailArchiveAccountLocks == nil {
		s.mailArchiveAccountLocks = make(map[int64]*archiveAccountLock)
	}
	entry := s.mailArchiveAccountLocks[accountID]
	if entry == nil {
		entry = &archiveAccountLock{}
		s.mailArchiveAccountLocks[accountID] = entry
	}
	entry.users++
	s.mailArchiveLocksMu.Unlock()
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.mailArchiveLocksMu.Lock()
		entry.users--
		if entry.users == 0 {
			delete(s.mailArchiveAccountLocks, accountID)
		}
		s.mailArchiveLocksMu.Unlock()
	}
}

type mailArchiveQuarantine struct {
	original string
	root     string
	archived string
}

func (s *Store) quarantineMailArchiveAccount(accountID int64) (mailArchiveQuarantine, error) {
	if s == nil || s.mailArchiveDir == "" || accountID < 1 {
		return mailArchiveQuarantine{}, nil
	}
	original := filepath.Join(s.mailArchiveDir, fmt.Sprintf("account-%d", accountID))
	s.archiveDirs.Range(func(key, _ any) bool {
		if strings.HasPrefix(key.(string), original+string(os.PathSeparator)) {
			s.archiveDirs.Delete(key)
		}
		return true
	})
	info, err := os.Stat(original)
	if errors.Is(err, os.ErrNotExist) {
		return mailArchiveQuarantine{}, nil
	}
	if err != nil {
		return mailArchiveQuarantine{}, fmt.Errorf("inspect account mail archive: %w", err)
	}
	if !info.IsDir() {
		return mailArchiveQuarantine{}, errors.New("account mail archive path is not a directory")
	}
	root, err := os.MkdirTemp(
		s.MailArchiveTempDir(),
		fmt.Sprintf("%s%d-", archiveSourceResetPrefix, accountID),
	)
	if err != nil {
		return mailArchiveQuarantine{}, fmt.Errorf("create account archive quarantine: %w", err)
	}
	quarantine := mailArchiveQuarantine{
		original: original,
		root:     root,
		archived: filepath.Join(root, "archive"),
	}
	if err := os.Rename(original, quarantine.archived); err != nil {
		_ = os.Remove(root)
		return mailArchiveQuarantine{}, fmt.Errorf("quarantine account mail archive: %w", err)
	}
	return quarantine, nil
}

func (q mailArchiveQuarantine) restore() error {
	if q.archived == "" {
		return nil
	}
	if err := os.Rename(q.archived, q.original); err != nil {
		return fmt.Errorf("restore account mail archive: %w", err)
	}
	if err := os.Remove(q.root); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove account archive quarantine: %w", err)
	}
	return nil
}

func (q mailArchiveQuarantine) discard() {
	if q.root != "" {
		_ = os.RemoveAll(q.root)
	}
}

func (s *Store) ConfigureMailArchive(directory string, limit int64) error {
	directory = strings.TrimSpace(directory)
	if directory == "" || limit < 0 {
		return errors.New("mail archive directory and non-negative limit are required")
	}
	abs, err := filepath.Abs(directory)
	if err != nil {
		return fmt.Errorf("resolve mail archive directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(abs, ".tmp"), 0o700); err != nil {
		return fmt.Errorf("create mail archive directory: %w", err)
	}
	if err := os.Chmod(abs, 0o700); err != nil {
		return fmt.Errorf("protect mail archive directory: %w", err)
	}
	s.archiveDirs.Clear()
	s.mailArchiveDir = abs
	s.mailArchivePolicyMu.Lock()
	defaults := s.mailArchiveDefaultSnapshot()
	defaults.DiskLimitBytes = limit
	s.setMailArchiveDefaults(defaults)
	policy := s.mailArchivePolicySnapshot()
	policy.DiskLimitBytes = limit
	s.setMailArchivePolicy(policy)
	s.mailArchivePolicyMu.Unlock()
	s.InvalidateArchiveGovernance()
	return nil
}

func (s *Store) MailArchiveTempDir() string {
	if s == nil || s.mailArchiveDir == "" {
		return ""
	}
	return filepath.Join(s.mailArchiveDir, ".tmp")
}

type stagedArchiveContent struct {
	path       string
	bytes      int64
	version    int64
	reusedID   int64
	sha256     string
	created    bool
	superseded string
}

type staleReusedArchiveError struct{}

func (staleReusedArchiveError) Error() string { return ErrAliasMailboxSyncStale.Error() }
func (staleReusedArchiveError) Unwrap() error { return ErrAliasMailboxSyncStale }

var errStaleReusedArchiveContent error = staleReusedArchiveError{}

func archiveMessageKey(message domain.ArchivedMessage) string {
	return fmt.Sprintf("%d/%d/%d/%d/%d", message.AccountID, message.ReceiverID, message.SourceVersion, message.UIDValidity, message.UID)
}

func (s *Store) ensureArchiveDir(dir string) error {
	if _, ok := s.archiveDirs.Load(dir); ok {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create archive message directory: %w", err)
	}
	s.archiveDirs.Store(dir, struct{}{})
	return nil
}

func (s *Store) renameArchiveFile(source, target string) error {
	err := os.Rename(source, target)
	if errors.Is(err, os.ErrNotExist) {
		// A peer may have reset the directory since it was cached.
		dir := filepath.Dir(target)
		if _, cached := s.archiveDirs.LoadAndDelete(dir); cached {
			if err := s.ensureArchiveDir(dir); err != nil {
				return err
			}
			return os.Rename(source, target)
		}
	}
	return err
}

type existingArchiveRow struct {
	relative       string
	state          string
	size           int64
	digest         string
	messageID      string
	version        int64
	id             int64
	pendingCleanup bool
}

type archiveScopeKey struct {
	accountID     int64
	receiverID    int64
	sourceVersion int64
	uidValidity   uint32
}

func (s *Store) prefetchArchiveDestinations(ctx context.Context, messages []domain.ArchivedMessage) (map[string]existingArchiveRow, error) {
	if len(messages) <= 1 {
		return nil, nil
	}
	var scope archiveScopeKey
	hasScope := false
	uids := make([]int64, 0, len(messages))
	seenUID := make(map[int64]struct{}, len(messages))
	for _, message := range messages {
		if message.ContentState == archiveContentOversized ||
			(len(message.RawMIME) == 0 && strings.TrimSpace(message.RawMIMEPath) == "") {
			continue
		}
		cur := archiveScopeKey{
			accountID:     message.AccountID,
			receiverID:    message.ReceiverID,
			sourceVersion: message.SourceVersion,
			uidValidity:   message.UIDValidity,
		}
		if !hasScope {
			scope = cur
			hasScope = true
		} else if cur != scope {
			return nil, nil
		}
		uid := int64(message.UID)
		if _, dup := seenUID[uid]; !dup {
			seenUID[uid] = struct{}{}
			uids = append(uids, uid)
		}
	}
	if !hasScope || len(uids) <= 1 {
		return nil, nil
	}
	rows, err := s.queryContext(ctx, `
		SELECT upstream_uid, content_path, content_state, content_bytes, content_sha256, message_id, content_version, id,
		       (EXISTS(SELECT 1 FROM archive_eviction_intents WHERE message_id = archived_messages.id)
		        OR EXISTS(SELECT 1 FROM archive_file_gc_intents WHERE content_path = archived_messages.content_path))
		FROM archived_messages
		WHERE account_id=$1 AND source_receiver_id=$2 AND source_version=$3 AND uid_validity=$4 AND upstream_uid = ANY($5::bigint[])`,
		scope.accountID, scope.receiverID, scope.sourceVersion, int64(scope.uidValidity), uids,
	)
	if err != nil {
		return nil, fmt.Errorf("read existing archive destination: %w", err)
	}
	defer rows.Close()
	result := make(map[string]existingArchiveRow, len(uids))
	for rows.Next() {
		var uid int64
		var row existingArchiveRow
		if err := rows.Scan(
			&uid, &row.relative, &row.state, &row.size, &row.digest,
			&row.messageID, &row.version, &row.id, &row.pendingCleanup,
		); err != nil {
			return nil, fmt.Errorf("read existing archive destination: %w", err)
		}
		key := fmt.Sprintf("%d/%d/%d/%d/%d", scope.accountID, scope.receiverID, scope.sourceVersion, scope.uidValidity, uid)
		result[key] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read existing archive destination: %w", err)
	}
	return result, nil
}

type archivePublishJob struct {
	key        string
	message    domain.ArchivedMessage
	finalPath  string
	relative   string
	version    int64
	superseded string
}

func (s *Store) stageArchiveMessages(ctx context.Context, messages []domain.ArchivedMessage, imap bool) (_ map[string]stagedArchiveContent, returnedErr error) {
	staged := make(map[string]stagedArchiveContent, len(messages))
	dirs := make(map[string]struct{})
	defer func() {
		if returnedErr != nil {
			s.cleanupPublishedArchive(staged)
		}
	}()
	if len(messages) == 0 {
		return staged, nil
	}
	if s.mailArchiveDir == "" {
		return nil, errors.New("mail archive is not configured")
	}

	hasDuplicateKey := false
	if len(messages) > 1 {
		seenKeys := make(map[string]struct{}, len(messages))
		for _, message := range messages {
			if message.ContentState == archiveContentOversized ||
				(len(message.RawMIME) == 0 && strings.TrimSpace(message.RawMIMEPath) == "") {
				continue
			}
			k := archiveMessageKey(message)
			if _, dup := seenKeys[k]; dup {
				hasDuplicateKey = true
				break
			}
			seenKeys[k] = struct{}{}
		}
	}

	prefetched, err := s.prefetchArchiveDestinations(ctx, messages)
	if err != nil {
		return nil, err
	}

	var jobs []archivePublishJob
	if !hasDuplicateKey && len(messages) > 1 {
		jobs = make([]archivePublishJob, 0, len(messages))
	}

	for _, message := range messages {
		if message.ContentState == archiveContentOversized ||
			(len(message.RawMIME) == 0 && strings.TrimSpace(message.RawMIMEPath) == "") {
			continue
		}
		relative := filepath.Join(
			fmt.Sprintf("account-%d", message.AccountID),
			fmt.Sprintf("receiver-%d-source-%d", message.ReceiverID, message.SourceVersion),
			fmt.Sprintf("uidv-%d", message.UIDValidity),
			fmt.Sprintf("uid-%d.eml", message.UID),
		)
		key := archiveMessageKey(message)
		var superseded string
		var version, reusedID int64
		var preservedRaw []byte
		if previous, exists := staged[key]; exists {
			relative = filepath.FromSlash(previous.path)
			version = previous.version
			reusedID = previous.reusedID
			superseded = previous.superseded
		} else {
			var err error
			relative, superseded, version, reusedID, preservedRaw, err = s.archiveContentDestinationWithPrefetch(ctx, message, relative, imap, prefetched)
			if err != nil {
				return nil, err
			}
		}
		finalPath := filepath.Join(s.mailArchiveDir, relative)
		if err := s.ensureArchiveDir(filepath.Dir(finalPath)); err != nil {
			return nil, err
		}
		if !hasDuplicateKey && len(messages) > 1 && reusedID == 0 && len(preservedRaw) == 0 {
			jobs = append(jobs, archivePublishJob{
				key:        key,
				message:    message,
				finalPath:  finalPath,
				relative:   relative,
				version:    version,
				superseded: superseded,
			})
			continue
		}

		var content stagedArchiveContent
		var pubErr error
		if reusedID > 0 {
			content.path = filepath.ToSlash(relative)
			pubErr = s.queryRowContext(ctx, `
				SELECT content_bytes, content_sha256 FROM archived_messages
				WHERE id=? AND content_version=? AND content_path=? AND content_state='available'
				  AND NOT EXISTS (SELECT 1 FROM archive_eviction_intents WHERE message_id = archived_messages.id)
				  AND NOT EXISTS (SELECT 1 FROM archive_file_gc_intents WHERE content_path = archived_messages.content_path)`,
				reusedID, version, content.path,
			).Scan(&content.bytes, &content.sha256)
			if errors.Is(pubErr, sql.ErrNoRows) {
				reusedID = 0
				relative, superseded, version, pubErr = s.newArchiveContentDestination(ctx, message, filepath.Join(
					fmt.Sprintf("account-%d", message.AccountID),
					fmt.Sprintf("receiver-%d-source-%d", message.ReceiverID, message.SourceVersion),
					fmt.Sprintf("uidv-%d", message.UIDValidity),
					fmt.Sprintf("uid-%d.eml", message.UID),
				), relative, version)
				if pubErr != nil {
					return nil, pubErr
				}
				finalPath = filepath.Join(s.mailArchiveDir, relative)
				if mkErr := s.ensureArchiveDir(filepath.Dir(finalPath)); mkErr != nil {
					return nil, mkErr
				}
				if message.RawMIMEPath != "" {
					content, pubErr = s.publishStagedArchiveFile(message, finalPath, relative)
				} else {
					content, pubErr = s.publishArchiveBytes(message.RawMIME, finalPath, relative)
				}
			}
		} else if len(preservedRaw) > 0 {
			content, pubErr = s.publishArchiveBytes(preservedRaw, finalPath, relative)
			if pubErr == nil && strings.TrimSpace(message.RawMIMEPath) != "" {
				s.cleanupArchiveInputs([]domain.ArchivedMessage{message})
			}
		} else if message.RawMIMEPath != "" {
			content, pubErr = s.publishStagedArchiveFile(message, finalPath, relative)
		} else {
			content, pubErr = s.publishArchiveBytes(message.RawMIME, finalPath, relative)
		}
		if pubErr != nil {
			return nil, pubErr
		}
		if previous, exists := staged[key]; exists && (previous.path != content.path || previous.sha256 != content.sha256) {
			s.cleanupPublishedArchive(map[string]stagedArchiveContent{key: content})
			return nil, errors.New("duplicate archived message identity has conflicting content")
		}
		if content.created {
			dirs[filepath.Dir(finalPath)] = struct{}{}
		}
		content.created = content.created || staged[key].created
		content.version = version
		content.reusedID = reusedID
		content.superseded = superseded
		if content.superseded == "" {
			content.superseded = staged[key].superseded
		}
		staged[key] = content
	}

	if len(jobs) > 0 {
		results := make([]stagedArchiveContent, len(jobs))
		errs := make([]error, len(jobs))
		runJob := func(i int) {
			job := jobs[i]
			var c stagedArchiveContent
			var e error
			if job.message.RawMIMEPath != "" {
				c, e = s.publishStagedArchiveFile(job.message, job.finalPath, job.relative)
			} else {
				c, e = s.publishArchiveBytes(job.message.RawMIME, job.finalPath, job.relative)
			}
			if e == nil {
				c.version = job.version
				c.superseded = job.superseded
			}
			results[i] = c
			errs[i] = e
		}
		if len(jobs) == 1 {
			runJob(0)
		} else {
			workers := min(16, len(jobs))
			var nextIdx atomic.Int32
			var wg sync.WaitGroup
			wg.Add(workers)
			for range workers {
				go func() {
					defer wg.Done()
					for {
						i := int(nextIdx.Add(1) - 1)
						if i >= len(jobs) {
							return
						}
						runJob(i)
					}
				}()
			}
			wg.Wait()
		}
		var firstErr error
		for i, job := range jobs {
			if errs[i] != nil {
				if firstErr == nil {
					firstErr = errs[i]
				}
				continue
			}
			c := results[i]
			if c.created {
				dirs[filepath.Dir(job.finalPath)] = struct{}{}
			}
			staged[job.key] = c
		}
		if firstErr != nil {
			return nil, firstErr
		}
	}

	for dir := range dirs {
		if err := s.syncArchiveDir(dir); err != nil {
			return nil, err
		}
	}
	return staged, nil
}

// Web projections and IMAP MIME share a UID but use different files. A pending
// eviction requires a new version so stale cleanup cannot remove the new file.
func (s *Store) archiveContentDestinationWithPrefetch(
	ctx context.Context,
	message domain.ArchivedMessage,
	fallback string,
	imap bool,
	prefetched map[string]existingArchiveRow,
) (string, string, int64, int64, []byte, error) {
	var relative, state, digest, messageID string
	var size, version, id int64
	var pendingCleanup bool
	var err error
	if prefetched != nil {
		if row, ok := prefetched[archiveMessageKey(message)]; ok {
			relative, state, size, digest, messageID, version, id, pendingCleanup =
				row.relative, row.state, row.size, row.digest, row.messageID, row.version, row.id, row.pendingCleanup
		} else {
			err = sql.ErrNoRows
		}
	} else {
		err = s.queryRowContext(ctx, `
		SELECT content_path, content_state, content_bytes, content_sha256, message_id, content_version, id,
		       (EXISTS(SELECT 1 FROM archive_eviction_intents WHERE message_id = archived_messages.id)
		        OR EXISTS(SELECT 1 FROM archive_file_gc_intents WHERE content_path = archived_messages.content_path))
		FROM archived_messages
		WHERE account_id=? AND source_receiver_id=? AND source_version=? AND uid_validity=? AND upstream_uid=?`,
			message.AccountID, message.ReceiverID, message.SourceVersion, int64(message.UIDValidity), int64(message.UID)).Scan(&relative, &state, &size, &digest, &messageID, &version, &id, &pendingCleanup)
	}
	if err != nil && err != sql.ErrNoRows {
		return "", "", 0, 0, nil, fmt.Errorf("read existing archive destination: %w", err)
	}
	if state != archiveContentAvailable || relative == "" {
		path, prev, next, allocErr := s.newArchiveContentDestination(ctx, message, fallback, relative, version)
		return path, prev, next, 0, nil, allocErr
	}
	existingPath, ok := s.safeArchivePath(relative)
	if !ok {
		return "", "", 0, 0, nil, errors.New("existing archive destination is unsafe")
	}
	if !imap {
		if !pendingCleanup {
			if _, exists, err := matchingArchiveFile(existingPath, size, digest); err != nil {
				return "", "", 0, 0, nil, err
			} else if exists {
				return relative, "", version, id, nil, nil
			}
			path, prev, next, allocErr := s.newArchiveContentDestination(ctx, message, fallback, relative, version)
			return path, prev, next, 0, nil, allocErr
		}
		existingRaw, readErr := os.ReadFile(existingPath)
		if errors.Is(readErr, os.ErrNotExist) {
			path, prev, next, allocErr := s.newArchiveContentDestination(ctx, message, fallback, relative, version)
			return path, prev, next, 0, nil, allocErr
		}
		if readErr != nil {
			return "", "", 0, 0, nil, fmt.Errorf("inspect archived message: %w", readErr)
		}
		if int64(len(existingRaw)) != size {
			return "", "", 0, 0, nil, errors.New("archived message identity conflicts with an existing file")
		}
		existingSum := sha256.Sum256(existingRaw)
		if hex.EncodeToString(existingSum[:]) != digest {
			return "", "", 0, 0, nil, errors.New("archived message checksum conflicts with an existing file")
		}
		path, prev, next, allocErr := s.newArchiveContentDestination(ctx, message, fallback, relative, version)
		if allocErr != nil {
			return "", "", 0, 0, nil, allocErr
		}
		return path, prev, next, 0, existingRaw, nil
	}
	incomingDigest := strings.ToLower(strings.TrimSpace(message.RawSHA256))
	if message.RawMIMEPath == "" {
		sum := sha256.Sum256(message.RawMIME)
		incomingDigest = hex.EncodeToString(sum[:])
	} else if !validSHA256Hex(incomingDigest) {
		source, pathErr := filepath.Abs(strings.TrimSpace(message.RawMIMEPath))
		root := filepath.Clean(s.MailArchiveTempDir())
		if pathErr != nil || source == root || !strings.HasPrefix(source, root+string(os.PathSeparator)) {
			return "", "", 0, 0, nil, errors.New("staged archive message is outside the archive temporary directory")
		}
		incomingDigest, err = hashArchiveFile(message.RawMIMEPath)
		if err != nil {
			return "", "", 0, 0, nil, err
		}
	}
	if _, exists, err := matchingArchiveFile(existingPath, size, digest); err != nil {
		if incomingDigest == digest {
			path, prev, next, allocErr := s.newArchiveContentDestination(ctx, message, fallback, relative, version)
			return path, prev, next, 0, nil, allocErr
		}
		return "", "", 0, 0, nil, err
	} else if !exists {
		path, prev, next, allocErr := s.newArchiveContentDestination(ctx, message, fallback, relative, version)
		return path, prev, next, 0, nil, allocErr
	}
	if incomingDigest == digest {
		if !pendingCleanup {
			return relative, "", version, id, nil, nil
		}
		path, prev, next, allocErr := s.newArchiveContentDestination(ctx, message, fallback, relative, version)
		return path, prev, next, 0, nil, allocErr
	}
	messageID = domain.NormalizeMessageID(sanitizePostgresText(messageID))
	if messageID == "" || messageID != domain.NormalizeMessageID(sanitizePostgresText(message.MessageID)) {
		return "", "", 0, 0, nil, errors.New("archived message content conflicts with an existing publication")
	}
	file, err := os.Open(existingPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			path, prev, next, allocErr := s.newArchiveContentDestination(ctx, message, fallback, relative, version)
			return path, prev, next, 0, nil, allocErr
		}
		return "", "", 0, 0, nil, fmt.Errorf("open existing archive header: %w", err)
	}
	header, readErr := stdmail.ReadMessage(io.LimitReader(file, 256<<10))
	_ = file.Close()
	if readErr != nil || header.Header.Get("X-Mail-Archive-Source") != "icloud-web-text-parts" ||
		domain.NormalizeMessageID(sanitizePostgresText(header.Header.Get("Message-Id"))) != messageID {
		return "", "", 0, 0, nil, errors.New("archived message content conflicts with an existing publication")
	}
	path, prev, next, allocErr := s.newArchiveContentDestination(ctx, message, fallback, relative, version)
	return path, prev, next, 0, nil, allocErr
}

// A database sequence also separates publishers in different server processes.
// Allocated numbers survive failed publications and are never reused.
func (s *Store) newArchiveContentDestination(ctx context.Context, message domain.ArchivedMessage, fallback, previous string, version int64) (string, string, int64, error) {
	s.archiveRevMu.Lock()
	defer s.archiveRevMu.Unlock()
	// A different connection may have published a newer version from its
	// own sequence cache. Skip any blocks that predate that publication.
	for s.archiveRevNext <= version || s.archiveRevNext > s.archiveRevMax {
		var end int64
		if err := s.queryRowContext(ctx, `SELECT nextval('archive_content_revision_seq')`).Scan(&end); err != nil {
			return "", "", 0, fmt.Errorf("allocate archive content version: %w", err)
		}
		s.archiveRevNext, s.archiveRevMax = end-255, end
	}
	next := s.archiveRevNext
	s.archiveRevNext++
	path := filepath.Join(filepath.Dir(fallback), fmt.Sprintf("uid-%d-v%d.eml", message.UID, next))
	return path, previous, next, nil
}

func (s *Store) cleanupSupersededArchive(ctx context.Context, staged map[string]stagedArchiveContent) {
	var paths []string
	for _, content := range staged {
		if content.superseded == "" || content.superseded == content.path {
			continue
		}
		paths = append(paths, content.superseded)
	}
	_ = s.removeUnreferencedArchiveFiles(ctx, paths)
}

func (s *Store) publishArchiveBytes(raw []byte, finalPath, relative string) (stagedArchiveContent, error) {
	digest := sha256.Sum256(raw)
	digestText := hex.EncodeToString(digest[:])
	if existing, ok, err := matchingArchiveFile(finalPath, int64(len(raw)), digestText); err != nil {
		return stagedArchiveContent{}, err
	} else if ok {
		return stagedArchiveContent{path: filepath.ToSlash(relative), bytes: existing, sha256: digestText}, nil
	}
	temporary, err := os.CreateTemp(s.MailArchiveTempDir(), "message-*.tmp")
	if err != nil {
		return stagedArchiveContent{}, fmt.Errorf("create archive temporary file: %w", err)
	}
	temporaryPath := temporary.Name()
	removeTemporary := true
	defer func() {
		if removeTemporary {
			_ = os.Remove(temporaryPath)
		}
	}()
	err = writeAndSyncTempFile(temporary, raw)
	if err != nil {
		return stagedArchiveContent{}, fmt.Errorf("write archive message: %w", err)
	}
	if err := s.renameArchiveFile(temporaryPath, finalPath); err != nil {
		return stagedArchiveContent{}, fmt.Errorf("publish archive message: %w", err)
	}
	removeTemporary = false
	return stagedArchiveContent{path: filepath.ToSlash(relative), bytes: int64(len(raw)), sha256: digestText, created: true}, nil
}

func fdatasyncFile(file *os.File) error {
	rawConn, err := file.SyscallConn()
	if err != nil {
		return file.Sync()
	}
	var syncErr error
	if ctrlErr := rawConn.Control(func(fd uintptr) {
		for {
			syncErr = syscall.Fdatasync(int(fd))
			if !errors.Is(syncErr, syscall.EINTR) {
				return
			}
		}
	}); ctrlErr != nil {
		return ctrlErr
	}
	return syncErr
}

func writeAndSyncTempFile(file *os.File, raw []byte) error {
	n, err := file.Write(raw)
	if err == nil && n != len(raw) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = fdatasyncFile(file)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

func syncArchiveDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

type dirSyncWaiter struct {
	ready chan struct{}
	done  chan struct{}
	err   error
}

type dirSyncGroup struct {
	mu       sync.Mutex
	inflight bool
	pending  *dirSyncWaiter
}

// syncArchiveDir coalesces concurrent directory fsyncs while preserving strict
// start-after-arrive durability: every caller waits for a full directory Sync
// that started strictly after its rename completed.
func (s *Store) syncArchiveDir(path string) error {
	clean := filepath.Clean(path)
	val, _ := s.archiveDirSync.LoadOrStore(clean, &dirSyncGroup{})
	g := val.(*dirSyncGroup)

	g.mu.Lock()
	if !g.inflight {
		g.inflight = true
		g.mu.Unlock()
		err := syncArchiveDirectory(clean)
		g.mu.Lock()
		if next := g.pending; next != nil {
			g.pending = nil
			close(next.ready)
			g.mu.Unlock()
			return err
		}
		g.inflight = false
		g.mu.Unlock()
		return err
	}
	if g.pending == nil {
		batch := &dirSyncWaiter{
			ready: make(chan struct{}),
			done:  make(chan struct{}),
		}
		g.pending = batch
		g.mu.Unlock()
		<-batch.ready
		batch.err = syncArchiveDirectory(clean)
		close(batch.done)
		g.mu.Lock()
		if next := g.pending; next != nil {
			g.pending = nil
			close(next.ready)
			g.mu.Unlock()
			return batch.err
		}
		g.inflight = false
		g.mu.Unlock()
		return batch.err
	}
	batch := g.pending
	g.mu.Unlock()
	<-batch.done
	return batch.err
}

func (s *Store) publishStagedArchiveFile(message domain.ArchivedMessage, finalPath, relative string) (_ stagedArchiveContent, returnedErr error) {
	source, err := filepath.Abs(strings.TrimSpace(message.RawMIMEPath))
	if err != nil {
		return stagedArchiveContent{}, fmt.Errorf("resolve staged archive message: %w", err)
	}
	temporaryRoot := filepath.Clean(s.MailArchiveTempDir())
	if source == temporaryRoot || !strings.HasPrefix(filepath.Clean(source), temporaryRoot+string(os.PathSeparator)) {
		return stagedArchiveContent{}, errors.New("staged archive message is outside the archive temporary directory")
	}
	defer func() {
		if returnedErr != nil {
			_ = os.Remove(source)
		}
	}()
	info, err := os.Lstat(source)
	if err != nil {
		return stagedArchiveContent{}, fmt.Errorf("read staged archive message: %w", err)
	}
	if !info.Mode().IsRegular() {
		return stagedArchiveContent{}, errors.New("staged archive message is not a regular file")
	}
	if message.RawSize > 0 && message.RawSize != info.Size() {
		return stagedArchiveContent{}, errors.New("staged archive message size changed")
	}
	digestText := strings.ToLower(strings.TrimSpace(message.RawSHA256))
	if !validSHA256Hex(digestText) {
		digestText, err = hashArchiveFile(source)
		if err != nil {
			return stagedArchiveContent{}, err
		}
	}
	if existing, ok, err := matchingArchiveFile(finalPath, info.Size(), digestText); err != nil {
		return stagedArchiveContent{}, err
	} else if ok {
		_ = os.Remove(source)
		return stagedArchiveContent{path: filepath.ToSlash(relative), bytes: existing, sha256: digestText}, nil
	}
	file, err := os.OpenFile(source, os.O_RDWR, 0)
	if err != nil {
		return stagedArchiveContent{}, fmt.Errorf("open staged archive message: %w", err)
	}
	err = file.Chmod(0o600)
	if err == nil {
		now := time.Now()
		err = os.Chtimes(source, now, now)
	}
	if err == nil {
		err = fdatasyncFile(file)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(source)
		return stagedArchiveContent{}, fmt.Errorf("finish staged archive message: %w", err)
	}
	if err := s.renameArchiveFile(source, finalPath); err != nil {
		return stagedArchiveContent{}, fmt.Errorf("publish staged archive message: %w", err)
	}
	return stagedArchiveContent{path: filepath.ToSlash(relative), bytes: info.Size(), sha256: digestText, created: true}, nil
}

func (s *Store) cleanupPublishedArchive(staged map[string]stagedArchiveContent) {
	for _, content := range staged {
		if !content.created {
			continue
		}
		if path, ok := s.safeArchivePath(content.path); ok {
			_ = os.Remove(path)
		}
	}
}

func (s *Store) cleanupArchiveInputs(messages []domain.ArchivedMessage) {
	temporaryRoot := filepath.Clean(s.MailArchiveTempDir())
	if temporaryRoot == "." || temporaryRoot == "" {
		return
	}
	for _, message := range messages {
		path, err := filepath.Abs(strings.TrimSpace(message.RawMIMEPath))
		if err != nil || path == temporaryRoot || !strings.HasPrefix(filepath.Clean(path), temporaryRoot+string(os.PathSeparator)) {
			continue
		}
		_ = os.Remove(path)
	}
}

func matchingArchiveFile(path string, size int64, digest string) (int64, bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("inspect archived message: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() != size {
		return 0, false, errors.New("archived message identity conflicts with an existing file")
	}
	existingDigest, err := hashArchiveFile(path)
	if err != nil {
		return 0, false, err
	}
	if existingDigest != digest {
		return 0, false, errors.New("archived message checksum conflicts with an existing file")
	}
	return info.Size(), true, nil
}

func hashArchiveFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open archived message for checksum: %w", err)
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", fmt.Errorf("checksum archived message: %w", err)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func validSHA256Hex(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func (s *Store) persistArchivedMessagesTx(
	ctx context.Context,
	tx *sql.Tx,
	messages []domain.ArchivedMessage,
	staged map[string]stagedArchiveContent,
	syncedAt time.Time,
) error {
	active, _ := activeArchivePublications.Load(tx)
	publication, _ := active.(*archivePublicationTx)
	var ordered []int64
	for _, message := range messages {
		if publication != nil {
			if _, locked := publication.lockedAccounts[message.AccountID]; locked {
				continue
			}
		}
		ordered = append(ordered, message.AccountID)
	}
	slices.Sort(ordered)
	for _, id := range slices.Compact(ordered) {
		if err := s.lockAccountForUpdate(ctx, tx, id); err != nil {
			return err
		}
	}
	for _, message := range messages {
		if message.AccountID < 1 || message.UIDValidity == 0 || message.UID == 0 || len(message.AliasIDs) == 0 {
			return errors.New("archive message identity is incomplete")
		}
		fromJSON, err := marshalJSONList(message.From)
		if err != nil {
			return fmt.Errorf("encode archived message senders: %w", err)
		}
		toJSON, err := marshalJSONList(message.To)
		if err != nil {
			return fmt.Errorf("encode archived message recipients: %w", err)
		}
		ccJSON, err := marshalJSONList(message.CC)
		if err != nil {
			return fmt.Errorf("encode archived message cc: %w", err)
		}
		contentState := archiveContentMetadata
		content := staged[archiveMessageKey(message)]
		if content.reusedID > 0 {
			var exists int
			err := s.txQueryRowContext(ctx, tx, `
				SELECT 1 FROM archived_messages
				WHERE id=? AND account_id=? AND source_receiver_id=? AND source_version=?
				  AND uid_validity=? AND upstream_uid=? AND content_version=? AND content_path=?
				  AND content_sha256=? AND content_state='available'
				  AND NOT EXISTS (SELECT 1 FROM archive_eviction_intents WHERE message_id = archived_messages.id)
				  AND NOT EXISTS (SELECT 1 FROM archive_file_gc_intents WHERE content_path = archived_messages.content_path)`,
				content.reusedID, message.AccountID, message.ReceiverID, message.SourceVersion, int64(message.UIDValidity), int64(message.UID), content.version, content.path, content.sha256).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				return errStaleReusedArchiveContent
			}
			if err != nil {
				return err
			}
		}
		if content.path != "" {
			contentState = archiveContentAvailable
		} else if message.ContentState == archiveContentOversized {
			contentState = archiveContentOversized
			content.bytes = message.RawSize
			content.sha256 = strings.ToLower(strings.TrimSpace(message.RawSHA256))
		} else if message.RawSize > 0 {
			content.bytes = message.RawSize
			content.sha256 = strings.ToLower(strings.TrimSpace(message.RawSHA256))
		}
		var archivedID int64
		if content.version < 1 {
			content.version = 1
		}
		messageID := domain.NormalizeMessageID(sanitizePostgresText(message.MessageID))
		searchText, searchBody, searchAttachments := s.inboxSearchProjection(message, content.path)
		err = s.txQueryRowContext(ctx, tx, `
			INSERT INTO archived_messages(
				account_id, uid_validity, upstream_uid, message_id, internal_date, header_date,
				from_json, to_json, cc_json, subject, content_path, content_bytes,
				content_sha256, content_state, body_truncated, synced_at, created_at,source_receiver_id,source_version,parse_error,content_version,
				search_text,search_body,search_has_attachment,search_version
			) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,?,?,?, ?,?,?,?,1)
			ON CONFLICT(account_id,source_receiver_id,source_version,uid_validity,upstream_uid) DO UPDATE SET
				message_id = excluded.message_id,
				internal_date = excluded.internal_date,
				header_date = excluded.header_date,
				from_json = excluded.from_json,
				to_json = excluded.to_json,
				cc_json = excluded.cc_json,
				subject = excluded.subject,
				search_text = excluded.search_text,
				search_body = CASE WHEN excluded.content_state = 'available' OR archived_messages.search_version = 0 THEN excluded.search_body ELSE archived_messages.search_body END,
				search_has_attachment = CASE WHEN excluded.content_state = 'available' OR archived_messages.search_version = 0 THEN excluded.search_has_attachment ELSE archived_messages.search_has_attachment END,
				search_version = 1,
				content_path = CASE WHEN excluded.content_state = 'available' THEN excluded.content_path ELSE archived_messages.content_path END,
				content_bytes = CASE WHEN excluded.content_state = 'available' OR archived_messages.content_bytes = 0 THEN excluded.content_bytes ELSE archived_messages.content_bytes END,
				content_sha256 = CASE WHEN excluded.content_state = 'available' OR archived_messages.content_sha256 = '' THEN excluded.content_sha256 ELSE archived_messages.content_sha256 END,
				content_state = CASE WHEN excluded.content_state = 'available' THEN excluded.content_state ELSE archived_messages.content_state END,
				content_version = CASE WHEN excluded.content_state = 'available' THEN excluded.content_version ELSE archived_messages.content_version END,
				body_truncated = excluded.body_truncated,
				parse_error = excluded.parse_error,
				synced_at = CASE WHEN excluded.synced_at > archived_messages.synced_at THEN excluded.synced_at ELSE archived_messages.synced_at + 1 END
			WHERE excluded.content_state <> 'available' OR excluded.content_version > archived_messages.content_version
				OR (excluded.content_version = archived_messages.content_version AND archived_messages.content_state = 'available' AND excluded.content_path = archived_messages.content_path)
			RETURNING id`,
			message.AccountID, int64(message.UIDValidity), int64(message.UID), messageID,
			timestamp(message.InternalDate), nullableTimestamp(message.HeaderDate), fromJSON, toJSON, ccJSON,
			sanitizePostgresText(message.Subject), content.path, content.bytes, content.sha256, contentState,
			message.BodyTruncated, timestamp(syncedAt), timestamp(syncedAt), message.ReceiverID, message.SourceVersion, sanitizePostgresText(message.ParseError), content.version,
			searchText, searchBody, searchAttachments,
		).Scan(&archivedID)
		if err != nil {
			return fmt.Errorf("upsert archived message: %w", err)
		}
		if publication != nil && content.path != "" && content.reusedID == 0 {
			// Count a replacement conservatively until the next database sum.
			publication.addedBytes += content.bytes
		}
		aliasIDs := append([]int64(nil), message.AliasIDs...)
		slices.Sort(aliasIDs)
		otp := strings.TrimSpace(message.OTP)
		if !domain.IsSixDigitOTP(otp) {
			otp = ""
		}
		if len(slices.Compact(aliasIDs)) != len(aliasIDs) || aliasIDs[0] < 1 {
			return errors.New("archive message contains invalid or duplicate alias ID")
		}
		pending := aliasIDs[:0]
		for _, aliasID := range aliasIDs {
			if publication != nil {
				publication.aliases[aliasID] = struct{}{}
			}
			// The link statement already checks the exact archived ID.
			if messageID == "" && otp == "" {
				pending = append(pending, aliasID)
				continue
			}
			handled, err := s.deduplicateAliasArchiveTx(ctx, tx, aliasID, archivedID, otp)
			if err != nil {
				return fmt.Errorf("deduplicate archived alias message: %w", err)
			}
			if !handled {
				pending = append(pending, aliasID)
			}
		}
		added, err := s.linkArchiveAliasesTx(ctx, tx, publication, pending, archivedID, otp, timestamp(message.InternalDate))
		if err != nil {
			return fmt.Errorf("link archived message to alias: %w", err)
		}
		for _, aliasID := range added {
			if err := s.enqueueAliasWebhookEventsTx(ctx, tx, aliasID, archivedID, otp != "", fromJSON, toJSON, ccJSON, message.Subject, s.now()); err != nil {
				return fmt.Errorf("enqueue alias webhook events: %w", err)
			}
		}
	}
	return nil
}

func (s *Store) linkArchiveAliasesTx(ctx context.Context, tx *sql.Tx, publication *archivePublicationTx, ids []int64, messageID int64, otp string, createdAt int64) ([]int64, error) {
	// Existing links may belong to other aliases sharing this publication. Their
	// metadata changed too, but only newly inserted links emit webhook events.
	rows, err := s.txQueryContext(ctx, tx, `
		WITH existing AS (
			SELECT alias_id FROM alias_messages WHERE message_id=$2
		), candidates AS (
			SELECT a.id, ($3::text <> '' AND (a.mailbox_uid_next > $5 OR
			       (SELECT count(*) FROM alias_messages am WHERE am.alias_id=a.id AND am.otp<>'') >= $5)) AS may_exceed
			FROM aliases a
			WHERE a.id=ANY($1::bigint[]) AND a.mailbox_uid_next < 4294967295
			  AND NOT EXISTS (SELECT FROM existing e WHERE e.alias_id=a.id)
			ORDER BY a.id FOR UPDATE OF a
		), allocated AS (
			UPDATE aliases a SET mailbox_uid_next=a.mailbox_uid_next+1
			FROM candidates c WHERE a.id=c.id
			RETURNING a.id, a.mailbox_uid_next-1 AS uid, c.may_exceed
		), inserted AS (
			INSERT INTO alias_messages(alias_id,message_id,mailbox_uid,otp,created_at)
			SELECT id,$2,uid,$3,$4 FROM allocated
			RETURNING alias_id
		)
		SELECT i.alias_id,true,a.may_exceed FROM inserted i JOIN allocated a ON a.id=i.alias_id
		UNION ALL SELECT alias_id,false,false FROM existing
		ORDER BY alias_id`, ids, messageID, otp, createdAt, maxOTPHistory)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	added := make([]int64, 0, len(ids))
	var prune []int64
	missing := len(ids)
	for rows.Next() {
		var id int64
		var inserted, mayExceed bool
		if err := rows.Scan(&id, &inserted, &mayExceed); err != nil {
			return nil, err
		}
		if inserted {
			added = append(added, id)
			if otp != "" && mayExceed {
				prune = append(prune, id)
			}
			missing--
		} else {
			if publication != nil {
				publication.aliases[id] = struct{}{}
			}
			if _, ok := slices.BinarySearch(ids, id); ok {
				missing--
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if missing != 0 {
		return nil, fmt.Errorf("allocate alias mailbox UID: %w", sql.ErrNoRows)
	}
	// A second statement sees the inserts, including a late message that may
	// itself fall outside the history window.
	if len(prune) > 0 {
		if _, err := s.txExecContext(ctx, tx, `
			WITH ranked AS (
				SELECT am.alias_id, am.message_id, row_number() OVER (
					PARTITION BY am.alias_id ORDER BY m.internal_date DESC, m.id DESC
				) AS pos
				FROM alias_messages am JOIN archived_messages m ON m.id=am.message_id
				WHERE am.alias_id=ANY($1::bigint[]) AND am.otp<>''
			)
			UPDATE alias_messages am SET otp=''
			FROM ranked r WHERE r.pos>$2 AND am.alias_id=r.alias_id AND am.message_id=r.message_id`,
			prune, maxOTPHistory); err != nil {
			return nil, fmt.Errorf("prune alias OTP history: %w", err)
		}
	}
	return added, nil
}
