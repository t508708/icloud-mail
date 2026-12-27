package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"icloud-api/internal/domain"
)

type archiveHashCacheEntry struct {
	size            int64
	modTimeUnixNano int64
	inode           uint64
	sha256          string
}

func archiveHashFileInfo(info os.FileInfo) archiveHashCacheEntry {
	entry := archiveHashCacheEntry{size: info.Size(), modTimeUnixNano: info.ModTime().UnixNano()}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		entry.inode = stat.Ino
	}
	return entry
}

func (s *Store) archivedContentHashCached(path string, info os.FileInfo) (string, bool) {
	if info == nil {
		return "", false
	}
	current := archiveHashFileInfo(info)
	s.archiveHashMu.Lock()
	entry, ok := s.archiveHashCache[path]
	s.archiveHashMu.Unlock()
	if !ok || entry.size != current.size || entry.modTimeUnixNano != current.modTimeUnixNano || entry.inode != current.inode {
		return "", false
	}
	return entry.sha256, true
}

func (s *Store) cacheArchivedContentHash(path string, info os.FileInfo, sum string) {
	if info == nil {
		return
	}
	entry := archiveHashFileInfo(info)
	entry.sha256 = sum
	s.archiveHashMu.Lock()
	defer s.archiveHashMu.Unlock()
	if s.archiveHashCache == nil {
		s.archiveHashCache = make(map[string]archiveHashCacheEntry)
	}
	if _, exists := s.archiveHashCache[path]; !exists {
		if len(s.archiveHashOrder) >= 2048 {
			delete(s.archiveHashCache, s.archiveHashOrder[0])
			s.archiveHashOrder = s.archiveHashOrder[1:]
		}
		s.archiveHashOrder = append(s.archiveHashOrder, path)
	}
	s.archiveHashCache[path] = entry
}

// Only committed publications may use the estimate. Maintenance always reads
// both tables, including content published by other processes.
func (s *Store) enforceMailArchiveLimitAfterSync(ctx context.Context, addedBytes int64) error {
	limit := s.mailArchivePolicySnapshot().DiskLimitBytes
	if limit >= 2<<20 && addedBytes >= 0 && s.archiveUsageKnown.Load() {
		used := s.archiveUsedBytes.Add(addedBytes)
		if used >= 0 && used <= limit-(1<<20) {
			return nil
		}
	}
	return s.EnforceMailArchiveLimit(ctx)
}

type archiveEvictionCandidate struct {
	id         int64
	accountID  int64
	path       string
	bytes      int64
	kind       int
	version    int64
	digest     string
	syncedAt   int64
	aliasLinks int64
}

func (s *Store) EnforceMailArchiveLimit(ctx context.Context) error {
	if s.mailArchiveDir == "" || s.mailArchivePolicySnapshot().DiskLimitBytes < 1 {
		return nil
	}
	s.archiveUsageMu.Lock()
	defer s.archiveUsageMu.Unlock()
	return s.enforceMailArchiveLimitLocked(ctx)
}

func (s *Store) enforceMailArchiveLimitLocked(ctx context.Context) error {
	limit, policyGen := s.mailArchivePolicyLimitSnapshot()
	if s.mailArchiveDir == "" || limit < 1 {
		return nil
	}
	// Commits during the database scan must follow it with a fresh measurement.
	s.archiveUsageKnown.Store(false)
	if err := s.reconcileArchiveFileGCIntents(ctx); err != nil {
		return err
	}
	if err := s.reconcileArchiveEvictionIntents(ctx); err != nil {
		return err
	}
	if !s.archiveEvictionPolicyCurrent(limit, policyGen) {
		return nil
	}
	var used int64
	if err := s.queryRowContext(ctx, `
		SELECT (SELECT COALESCE(SUM(content_bytes), 0) FROM archived_messages WHERE content_state = 'available')
		 + (SELECT COALESCE(SUM(raw_content_bytes), 0) FROM unattributed_messages WHERE raw_content_path <> '')`,
	).Scan(&used); err != nil {
		return fmt.Errorf("measure mail archive usage: %w", err)
	}
	for used > limit {
		if !s.archiveEvictionPolicyCurrent(limit, policyGen) {
			return nil
		}
		rows, err := s.queryContext(ctx, `
			SELECT id, account_id, content_path, content_bytes, kind, content_version, content_sha256, synced_at, alias_links FROM (
			 (SELECT id, account_id, content_path, content_bytes, internal_date, 0 AS kind, content_version, content_sha256, synced_at,
			        (SELECT COUNT(*) FROM alias_messages am WHERE am.message_id = archived_messages.id) AS alias_links
			 FROM archived_messages WHERE content_state='available' ORDER BY internal_date, id LIMIT 128)
			 UNION ALL
			 (SELECT id, 0 AS account_id, raw_content_path, raw_content_bytes, internal_date, 1 AS kind, 0 AS content_version, raw_content_sha256 AS content_sha256, 0 AS synced_at, 0 AS alias_links
			 FROM unattributed_messages WHERE raw_content_path<>'' ORDER BY internal_date, id LIMIT 128)
			) candidates ORDER BY internal_date, id, kind
			LIMIT 128`)
		if err != nil {
			return fmt.Errorf("select oldest archived content batch: %w", err)
		}
		batch := make([]archiveEvictionCandidate, 0, 128)
		for rows.Next() {
			var c archiveEvictionCandidate
			if scanErr := rows.Scan(&c.id, &c.accountID, &c.path, &c.bytes, &c.kind, &c.version, &c.digest, &c.syncedAt, &c.aliasLinks); scanErr != nil {
				_ = rows.Close()
				return fmt.Errorf("scan archived content candidate: %w", scanErr)
			}
			batch = append(batch, c)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read archived content candidates: %w", err)
		}
		if closeErr := rows.Close(); closeErr != nil {
			return closeErr
		}
		if len(batch) == 0 {
			return nil
		}
		progressed := false
		for _, item := range batch {
			if used <= limit {
				break
			}
			evicted, stale, err := s.evictArchiveLimitCandidate(ctx, item, limit, policyGen)
			if err != nil {
				return err
			}
			if stale {
				return nil
			}
			if evicted {
				if item.kind == 0 {
					s.invalidateAllMailboxCache()
				}
				progressed = true
				used -= item.bytes
			}
		}
		if !progressed {
			return nil
		}
	}
	s.archiveEvictPolicyMu.RLock()
	if s.archiveEvictionPolicyCurrentLocked(limit, policyGen) {
		s.archiveUsedBytes.Store(used)
		s.archiveUsageKnown.Store(true)
	}
	s.archiveEvictPolicyMu.RUnlock()
	return nil
}

func (s *Store) evictArchiveLimitCandidate(ctx context.Context, item archiveEvictionCandidate, limit int64, policyGen uint64) (evicted bool, stale bool, err error) {
	s.archiveEvictPolicyMu.RLock()
	defer s.archiveEvictPolicyMu.RUnlock()
	if !s.archiveEvictionPolicyCurrentLocked(limit, policyGen) {
		return false, true, nil
	}
	if item.kind == 0 {
		stagedIntent, stageErr := s.stageArchiveEvictionIntent(ctx, item.id, item.accountID, item.version, item.path, item.digest, item.syncedAt, item.aliasLinks)
		if stageErr != nil {
			return false, false, stageErr
		}
		if !stagedIntent {
			return false, false, nil
		}
		changed, finishErr := s.finishArchiveEvictionIntent(ctx, item.id)
		if finishErr != nil {
			return false, false, finishErr
		}
		return changed, false, nil
	}
	if _, ok := s.safeArchivePath(item.path); !ok {
		return false, false, fmt.Errorf("evict archived content %d: unsafe content path", item.id)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, false, fmt.Errorf("begin unattributed eviction tx: %w", err)
	}
	defer tx.Rollback()
	if item.accountID > 0 {
		if lockErr := s.lockAccountForUpdate(ctx, tx, item.accountID); lockErr != nil && !errors.Is(lockErr, ErrNotFound) {
			return false, false, lockErr
		}
	}
	result, err := s.txExecContext(ctx, tx, `UPDATE unattributed_messages SET raw_content_path='' WHERE id=? AND raw_content_path=?`, item.id, item.path)
	if err != nil {
		return false, false, fmt.Errorf("evict archived content metadata: %w", err)
	}
	changed, _ := result.RowsAffected()
	if changed > 0 && item.path != "" {
		if _, err := s.txExecContext(ctx, tx, `
			INSERT INTO archive_file_gc_intents(content_path,account_id,content_version,content_bytes,content_sha256,created_at)
			VALUES(?,?,?,?,?,?)
			ON CONFLICT(content_path) DO NOTHING`,
			item.path, item.accountID, item.version, item.bytes, item.digest, timestamp(s.now()),
		); err != nil {
			return false, false, fmt.Errorf("stage unattributed gc intent: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, false, fmt.Errorf("commit unattributed eviction: %w", err)
	}
	if changed > 0 && item.path != "" {
		s.archiveUsageKnown.Store(false)
		if gcErr := s.finishArchiveFileGCIntent(ctx, item.path); gcErr != nil {
			return true, false, fmt.Errorf("evict archived content file %d: %w", item.id, gcErr)
		}
	}
	return changed > 0, false, nil
}

// ReconcileMailArchive converts database rows whose published file vanished
// into metadata-only placeholders without discarding their original size or
// checksum. It is safe to run on every startup.
func (s *Store) ReconcileMailArchive(ctx context.Context) error {
	s.archiveDirs.Clear()
	s.archiveUsageKnown.Store(false)
	defer s.archiveUsageKnown.Store(false)
	defer s.invalidateAllMailboxCache()
	if err := s.reconcileArchiveFileGCIntents(ctx); err != nil {
		return err
	}
	if err := s.reconcileArchiveEvictionIntents(ctx); err != nil {
		return err
	}
	if err := s.reconcileMailArchiveQuarantines(ctx); err != nil {
		return err
	}
	if err := s.reconcileUnattributedArchive(ctx); err != nil {
		return err
	}
	const reconcileBatchSize = 1000
	type candidate struct {
		id    int64
		path  string
		bytes int64
	}
	var lastID int64
	for {
		rows, err := s.queryContext(ctx, `
			SELECT id, content_path, content_bytes
			FROM archived_messages
			WHERE content_state = 'available' AND id > ?
			ORDER BY id ASC LIMIT 1000`, lastID)
		if err != nil {
			return fmt.Errorf("list archived content for reconciliation: %w", err)
		}
		var missing []candidate
		batchCount := 0
		for rows.Next() {
			var item candidate
			if err := rows.Scan(&item.id, &item.path, &item.bytes); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan archived content for reconciliation: %w", err)
			}
			batchCount++
			if item.id > lastID {
				lastID = item.id
			}
			path, ok := s.safeArchivePath(item.path)
			info, statErr := os.Stat(path)
			if !ok || statErr != nil || !info.Mode().IsRegular() || info.Size() != item.bytes {
				missing = append(missing, item)
			}
		}
		rowsErr := rows.Err()
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close archived content reconciliation rows: %w", err)
		}
		if rowsErr != nil {
			return fmt.Errorf("iterate archived content for reconciliation: %w", rowsErr)
		}
		for _, item := range missing {
			if _, err := s.execContext(ctx, `
				UPDATE archived_messages SET content_path = '', content_state = 'missing'
				WHERE id = ? AND content_state = 'available' AND content_path=? AND content_bytes=?`, item.id, item.path, item.bytes); err != nil {
				return fmt.Errorf("mark missing archived content: %w", err)
			}
		}
		if batchCount < reconcileBatchSize {
			break
		}
	}
	return nil
}

func (s *Store) reconcileMailArchiveQuarantines(ctx context.Context) error {
	if s == nil || s.mailArchiveDir == "" {
		return nil
	}
	entries, err := os.ReadDir(s.MailArchiveTempDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list account archive quarantines: %w", err)
	}
	for _, entry := range entries {
		accountID, ok := archiveQuarantineAccountID(entry.Name())
		if !ok || !entry.IsDir() {
			continue
		}
		unlockArchive := s.lockMailArchiveAccount(accountID)
		root := filepath.Join(s.MailArchiveTempDir(), entry.Name())
		archived := filepath.Join(root, "archive")
		original := filepath.Join(s.mailArchiveDir, fmt.Sprintf("account-%d", accountID))

		var archivedRows int
		queryErr := s.queryRowContext(ctx,
			`SELECT COUNT(*) FROM archived_messages WHERE account_id = ?`, accountID,
		).Scan(&archivedRows)
		if queryErr != nil {
			unlockArchive()
			return fmt.Errorf("inspect quarantined account archive metadata: %w", queryErr)
		}
		originalInfo, statErr := os.Stat(original)
		switch {
		case statErr == nil:
			if !originalInfo.IsDir() {
				unlockArchive()
				return errors.New("account mail archive path is not a directory")
			}
			// A live directory means a committed source generation has already
			// published content. The quarantine is necessarily obsolete.
			if err := os.RemoveAll(root); err != nil {
				unlockArchive()
				return fmt.Errorf("discard obsolete account archive quarantine: %w", err)
			}
		case errors.Is(statErr, os.ErrNotExist) && archivedRows == 0:
			// The database-side reset committed before the process stopped.
			if err := os.RemoveAll(root); err != nil {
				unlockArchive()
				return fmt.Errorf("discard committed account archive quarantine: %w", err)
			}
		case errors.Is(statErr, os.ErrNotExist):
			// Metadata still references the previous source, so the SQL
			// transaction rolled back and its files must be restored.
			if err := os.Rename(archived, original); err != nil {
				unlockArchive()
				return fmt.Errorf("restore interrupted account archive quarantine: %w", err)
			}
			if err := os.Remove(root); err != nil && !errors.Is(err, os.ErrNotExist) {
				unlockArchive()
				return fmt.Errorf("remove restored account archive quarantine: %w", err)
			}
		default:
			unlockArchive()
			return fmt.Errorf("inspect account mail archive during reconciliation: %w", statErr)
		}
		unlockArchive()
	}
	return nil
}

func archiveQuarantineAccountID(name string) (int64, bool) {
	remainder := strings.TrimPrefix(name, archiveSourceResetPrefix)
	if remainder == name {
		return 0, false
	}
	idText, _, ok := strings.Cut(remainder, "-")
	if !ok {
		return 0, false
	}
	accountID, err := strconv.ParseInt(idText, 10, 64)
	return accountID, err == nil && accountID > 0
}

func (s *Store) safeArchivePath(relative string) (string, bool) {
	if s.mailArchiveDir == "" || relative == "" || filepath.IsAbs(relative) {
		return "", false
	}
	root := filepath.Clean(s.mailArchiveDir)
	path := filepath.Clean(filepath.Join(root, filepath.FromSlash(relative)))
	separator := string(os.PathSeparator)
	if path != root && !strings.HasPrefix(path, root+separator) {
		return "", false
	}
	return path, true
}

func (s *Store) openArchiveFile(message domain.ArchivedMailboxMessage) (*os.File, error) {
	path, ok := s.safeArchivePath(message.ContentPath)
	if !ok || message.ContentState != archiveContentAvailable {
		return nil, ErrNotFound
	}
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.markArchivedContentMissing(message)
			return nil, ErrNotFound
		}
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != message.ContentBytes {
		_ = file.Close()
		return nil, errors.New("archived message content size mismatch")
	}
	return file, nil
}

func (s *Store) OpenArchivedContent(message domain.ArchivedMailboxMessage) (*os.File, error) {
	file, err := s.openArchiveFile(message)
	if err != nil {
		return nil, err
	}
	digest := sha256.New()
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if cached, ok := s.archivedContentHashCached(message.ContentPath, info); ok && cached == message.ContentSHA256 {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			_ = file.Close()
			return nil, err
		}
		return file, nil
	}
	if _, err := io.Copy(digest, file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("read archived message: %w", err)
	}
	computed := hex.EncodeToString(digest.Sum(nil))
	if computed != message.ContentSHA256 {
		_ = file.Close()
		s.markArchivedContentMissing(message)
		return nil, errors.New("archived message content checksum mismatch")
	}
	s.cacheArchivedContentHash(message.ContentPath, info, computed)
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func (s *Store) markArchivedContentMissing(message domain.ArchivedMailboxMessage) {
	if message.ID < 1 {
		return
	}
	result, err := s.execContext(context.Background(), `
		UPDATE archived_messages SET content_path = '', content_state = 'missing'
		WHERE id = ? AND content_state = 'available' AND content_path=? AND content_sha256=?`, message.ID, message.ContentPath, message.ContentSHA256)
	if err == nil {
		if changed, _ := result.RowsAffected(); changed > 0 {
			s.archiveUsageKnown.Store(false)
			s.invalidateAllMailboxCache()
		}
	}
}

const archivedMailboxColumns = `
	m.id, am.alias_id, am.mailbox_uid, al.mailbox_uid_validity,
	m.message_id, m.internal_date, m.header_date, m.from_json, m.to_json, m.cc_json,
	m.subject, m.content_path, m.content_bytes, m.content_sha256, m.content_state,
	am.otp, m.body_truncated, m.created_at, m.parse_error`

func (s *Store) ListArchivedMailboxMessages(ctx context.Context, aliasID int64) ([]domain.ArchivedMailboxMessage, error) {
	return s.listArchivedMailboxMessagesAfter(ctx, aliasID, 0, 0)
}

// ListArchivedMailboxMessagesAfter returns ascending mailbox UIDs after afterUID.
// A page contains at most 1000 rows; a nonpositive limit selects that page size.
func (s *Store) ListArchivedMailboxMessagesAfter(ctx context.Context, aliasID int64, afterUID uint32, limit int) ([]domain.ArchivedMailboxMessage, error) {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	return s.listArchivedMailboxMessagesAfter(ctx, aliasID, afterUID, limit)
}

func (s *Store) listArchivedMailboxMessagesAfter(ctx context.Context, aliasID int64, afterUID uint32, limit int) ([]domain.ArchivedMailboxMessage, error) {
	query := `
		SELECT ` + archivedMailboxColumns + `
		FROM alias_messages am
		JOIN aliases al ON al.id = am.alias_id
		JOIN archived_messages m ON m.id = am.message_id
		WHERE am.alias_id = ? AND am.mailbox_uid > ? ORDER BY am.mailbox_uid`
	args := []any{aliasID, int64(afterUID)}
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.queryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list archived mailbox messages: %w", err)
	}
	defer rows.Close()
	var result []domain.ArchivedMailboxMessage
	for rows.Next() {
		message, err := scanArchivedMailboxMessage(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, message)
	}
	return result, rows.Err()
}

func scanArchivedMailboxMessage(scanner rowScanner) (domain.ArchivedMailboxMessage, error) {
	var message domain.ArchivedMailboxMessage
	var mailboxUID, uidValidity int64
	var internalDate, createdAt int64
	var headerDate sql.NullInt64
	var fromJSON, toJSON, ccJSON string
	if err := scanner.Scan(
		&message.ID, &message.AliasID, &mailboxUID, &uidValidity,
		&message.MessageID, &internalDate, &headerDate, &fromJSON, &toJSON, &ccJSON,
		&message.Subject, &message.ContentPath, &message.ContentBytes, &message.ContentSHA256,
		&message.ContentState, &message.OTP, &message.BodyTruncated, &createdAt, &message.ParseError,
	); err != nil {
		if err == sql.ErrNoRows {
			return domain.ArchivedMailboxMessage{}, ErrNotFound
		}
		return domain.ArchivedMailboxMessage{}, fmt.Errorf("scan archived mailbox message: %w", err)
	}
	if mailboxUID < 1 || mailboxUID > int64(^uint32(0)) || uidValidity < 1 || uidValidity > int64(^uint32(0)) {
		return domain.ArchivedMailboxMessage{}, errors.New("archived mailbox UID state is invalid")
	}
	message.MailboxUID = uint32(mailboxUID)
	message.UIDValidity = uint32(uidValidity)
	message.InternalDate = timeFromTimestamp(internalDate)
	message.HeaderDate = timePtr(headerDate)
	message.ArchivedAt = timeFromTimestamp(createdAt)
	if err := json.Unmarshal([]byte(fromJSON), &message.From); err != nil {
		return domain.ArchivedMailboxMessage{}, err
	}
	domain.PopulateHMESenderDisplay(message.From, "")
	if err := json.Unmarshal([]byte(toJSON), &message.To); err != nil {
		return domain.ArchivedMailboxMessage{}, err
	}
	if err := json.Unmarshal([]byte(ccJSON), &message.CC); err != nil {
		return domain.ArchivedMailboxMessage{}, err
	}
	return message, nil
}

// GetLatestAliasOTPAfter returns the newest valid OTP strictly after after.
func (s *Store) GetLatestAliasOTPAfter(ctx context.Context, aliasID int64, after time.Time) (domain.OTPRecord, error) {
	const validOTP = `am.otp ~ '^[0-9]{6}$'`
	rows, err := s.queryContext(ctx, `
		SELECT am.otp, m.internal_date, m.id
		FROM alias_messages am
		JOIN archived_messages m ON m.id = am.message_id
		WHERE am.alias_id = ? AND am.otp <> '' AND `+validOTP+` AND m.internal_date > ?
		ORDER BY m.internal_date DESC, m.id DESC LIMIT 1`, aliasID, timestamp(after))
	if err != nil {
		return domain.OTPRecord{}, fmt.Errorf("get latest alias OTP: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var record domain.OTPRecord
		var timestampValue int64
		if err := rows.Scan(&record.OTP, &timestampValue, &record.MessageID); err != nil {
			return domain.OTPRecord{}, fmt.Errorf("scan latest alias OTP: %w", err)
		}
		record.Time = timeFromTimestamp(timestampValue)
		return record, nil
	}
	if err := rows.Err(); err != nil {
		return domain.OTPRecord{}, fmt.Errorf("read latest alias OTP: %w", err)
	}
	return domain.OTPRecord{}, ErrNotFound
}

func (s *Store) MailArchiveStats(ctx context.Context) (ArchiveStats, error) {
	stats := ArchiveStats{ContentLimit: s.mailArchivePolicySnapshot().DiskLimitBytes}
	if err := s.queryRowContext(ctx, `
		SELECT COALESCE(SUM(CASE WHEN content_state = 'available' THEN content_bytes ELSE 0 END), 0), COUNT(*),
		       COALESCE(SUM(CASE WHEN content_state = 'evicted' THEN 1 ELSE 0 END), 0)
		FROM archived_messages`,
	).Scan(&stats.ContentBytes, &stats.MessageCount, &stats.EvictedCount); err != nil {
		return ArchiveStats{}, fmt.Errorf("read mail archive stats: %w", err)
	}
	var quarantineBytes int64
	if err := s.queryRowContext(ctx, `SELECT COALESCE(SUM(raw_content_bytes),0) FROM unattributed_messages WHERE raw_content_path<>''`).Scan(&quarantineBytes); err != nil {
		return ArchiveStats{}, fmt.Errorf("read quarantined archive usage: %w", err)
	}
	stats.ContentBytes += quarantineBytes
	return stats, nil
}

// ListArchivedUIDsByValidity returns locally available upstream UIDs grouped by
// UIDValidity that are already linked to the specified aliasID (> 0) for the
// account's current mail receiver source generation.
// Whole-account reads (aliasID <= 0) deliberately return an empty map here so
// single-alias archives can never cause whole-account reads to skip unlinked CC/BCC aliases.
func (s *Store) ListArchivedUIDsByValidity(ctx context.Context, accountID, aliasID int64) (map[uint32]map[uint32]struct{}, error) {
	if aliasID <= 0 {
		return map[uint32]map[uint32]struct{}{}, nil
	}
	var receiverID, version int64
	if err := s.queryRowContext(ctx, `SELECT COALESCE(a.receiver_id,0),COALESCE(r.source_version,0) FROM accounts a LEFT JOIN mail_receivers r ON r.id=a.receiver_id WHERE a.id=?`, accountID).Scan(&receiverID, &version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("resolve archive source for known UIDs: %w", err)
	}
	rows, err := s.queryContext(ctx, `
		SELECT m.uid_validity, m.upstream_uid
		FROM alias_messages am
		JOIN archived_messages m ON m.id = am.message_id
		WHERE am.alias_id = ? AND m.account_id = ? AND m.source_receiver_id = ? AND m.source_version = ? AND m.content_state = 'available'
		ORDER BY m.id DESC LIMIT 4096`,
		aliasID, accountID, receiverID, version)
	if err != nil {
		return nil, fmt.Errorf("list archived UIDs: %w", err)
	}
	defer rows.Close()
	out := make(map[uint32]map[uint32]struct{})
	for rows.Next() {
		var uv, uid int64
		if err := rows.Scan(&uv, &uid); err != nil {
			return nil, fmt.Errorf("scan archived UID: %w", err)
		}
		if uv <= 0 || uv > int64(^uint32(0)) || uid <= 0 || uid > int64(^uint32(0)) {
			continue
		}
		bucket := out[uint32(uv)]
		if bucket == nil {
			bucket = make(map[uint32]struct{})
			out[uint32(uv)] = bucket
		}
		bucket[uint32(uid)] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate archived UIDs: %w", err)
	}
	return out, nil
}
