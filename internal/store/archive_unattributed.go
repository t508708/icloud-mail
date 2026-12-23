package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/mail"
)

const unattributedArchivePrefix = "quarantine"

func (s *Store) stageUnattributedMessages(receiver domain.MailReceiver, pending []mail.SharedPendingMessage) (staged map[uint32]stagedArchiveContent, returnedErr error) {
	staged = make(map[uint32]stagedArchiveContent)
	defer func() {
		if returnedErr != nil {
			s.cleanupUnattributedPublished(context.Background(), staged)
		}
	}()
	seen := make(map[uint32]bool)
	dirs := make(map[string]struct{})
	for _, p := range pending {
		if p.UID == 0 || p.UIDValidity == 0 || seen[p.UID] {
			return staged, errors.New("invalid or duplicate quarantined message identity")
		}
		seen[p.UID] = true
		if len(p.RawMIME) == 0 && p.RawMIMEPath == "" {
			continue
		}
		if s.mailArchiveDir == "" {
			return staged, errors.New("mail archive is not configured")
		}
		message := domain.ArchivedMessage{RawMIME: p.RawMIME, RawMIMEPath: p.RawMIMEPath, RawSize: p.RawBytes, RawSHA256: p.RawSHA256}
		size := int64(len(p.RawMIME))
		if p.RawMIMEPath != "" {
			source, err := filepath.Abs(p.RawMIMEPath)
			root := filepath.Clean(s.MailArchiveTempDir())
			if err != nil || !strings.HasPrefix(source, root+string(os.PathSeparator)) {
				return staged, errors.New("quarantined input is outside the archive temporary directory")
			}
			resolved, resolveErr := filepath.EvalSymlinks(source)
			resolvedRoot, rootErr := filepath.EvalSymlinks(root)
			relativeSource, relErr := filepath.Rel(root, source)
			if resolveErr != nil || rootErr != nil || relErr != nil || resolved != filepath.Join(resolvedRoot, relativeSource) {
				return staged, errors.New("quarantined input contains a symbolic link")
			}
			info, err := os.Lstat(source)
			if err != nil {
				return staged, err
			}
			if !info.Mode().IsRegular() {
				return staged, errors.New("quarantined input is not a regular file")
			}
			size = info.Size()
			if size > 100<<20 || (p.RawBytes > 0 && p.RawBytes != size) {
				return staged, errors.New("quarantined input exceeds the message limit or has incomplete bytes")
			}
			message.RawSHA256, err = hashArchiveFile(source)
			if err != nil {
				return staged, err
			}
			if p.RawSHA256 != "" && !strings.EqualFold(p.RawSHA256, message.RawSHA256) {
				return staged, errors.New("quarantined input digest changed")
			}
		}
		if size > 100<<20 || (p.RawBytes > 0 && p.RawBytes != size) {
			return staged, errors.New("quarantined input exceeds the message limit or has incomplete bytes")
		}
		if p.RawMIMEPath == "" && p.RawSHA256 != "" {
			digest := sha256.Sum256(p.RawMIME)
			if !strings.EqualFold(p.RawSHA256, hex.EncodeToString(digest[:])) {
				return staged, errors.New("quarantined input digest changed")
			}
		}
		var token [16]byte
		if _, err := rand.Read(token[:]); err != nil {
			return staged, err
		}
		relative := filepath.Join(unattributedArchivePrefix, fmt.Sprintf("receiver-%d-source-%d", receiver.ID, receiver.SourceVersion), fmt.Sprintf("uidv-%d", p.UIDValidity), fmt.Sprintf("uid-%d-%s.eml", p.UID, hex.EncodeToString(token[:])))
		path := filepath.Join(s.mailArchiveDir, relative)
		if err := s.ensureArchiveDir(filepath.Dir(path)); err != nil {
			return staged, err
		}
		resolvedRoot, rootErr := filepath.EvalSymlinks(s.mailArchiveDir)
		resolvedParent, parentErr := filepath.EvalSymlinks(filepath.Dir(path))
		if rootErr != nil || parentErr != nil || resolvedParent != filepath.Join(resolvedRoot, filepath.Dir(relative)) {
			return staged, errors.New("quarantine destination contains a symbolic link")
		}
		var content stagedArchiveContent
		var err error
		if p.RawMIMEPath == "" {
			content, err = s.publishArchiveBytes(p.RawMIME, path, relative)
		} else {
			content, err = s.publishStagedArchiveFile(message, path, relative)
		}
		if err != nil {
			return staged, err
		}
		staged[p.UID] = content
		if content.created {
			dirs[filepath.Dir(path)] = struct{}{}
		}
	}
	for dir := range dirs {
		if err := s.syncArchiveDir(dir); err != nil {
			return staged, err
		}
	}
	return staged, nil
}

func (s *Store) cleanupUnattributedInputs(pending []mail.SharedPendingMessage) {
	inputs := make([]domain.ArchivedMessage, 0, len(pending))
	for _, p := range pending {
		inputs = append(inputs, domain.ArchivedMessage{RawMIMEPath: p.RawMIMEPath})
	}
	s.cleanupArchiveInputs(inputs)
}

func (s *Store) removeUnreferencedArchiveFiles(ctx context.Context, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	rows, err := s.queryContext(ctx, `
		SELECT content_path FROM archived_messages WHERE content_path = ANY($1::text[])
		UNION ALL
		SELECT raw_content_path FROM unattributed_messages
		WHERE raw_content_path <> '' AND raw_content_path = ANY($1::text[])`, paths)
	if err != nil {
		return err
	}
	defer rows.Close()
	referenced := make(map[string]bool, len(paths))
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return err
		}
		referenced[path] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, relative := range paths {
		if referenced[relative] {
			continue
		}
		if path, ok := s.safeArchivePath(relative); ok {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func (s *Store) cleanupUnattributedPublished(ctx context.Context, staged map[uint32]stagedArchiveContent) {
	var paths []string
	for _, content := range staged {
		if content.created {
			paths = append(paths, content.path)
		}
	}
	_ = s.removeUnreferencedArchiveFiles(ctx, paths)
}

func (s *Store) OpenUnattributedContent(ctx context.Context, receiverID, id int64) (*os.File, error) {
	m, err := s.GetUnattributedMessage(ctx, receiverID, id)
	if err != nil {
		return nil, err
	}
	path, ok := s.safeArchivePath(m.RawContentPath)
	canonical := filepath.ToSlash(filepath.Clean(filepath.FromSlash(m.RawContentPath)))
	if !ok || canonical != m.RawContentPath || !strings.HasPrefix(canonical, unattributedArchivePrefix+"/") {
		return nil, ErrNotFound
	}
	resolved, resolveErr := filepath.EvalSymlinks(path)
	resolvedRoot, rootErr := filepath.EvalSymlinks(s.mailArchiveDir)
	if errors.Is(resolveErr, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if resolveErr != nil || rootErr != nil || resolved != filepath.Join(resolvedRoot, filepath.FromSlash(m.RawContentPath)) {
		return nil, errors.New("quarantined content contains a symbolic link")
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != m.RawContentBytes {
		_ = file.Close()
		return nil, errors.New("quarantined message size changed")
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		_ = file.Close()
		return nil, err
	}
	if hex.EncodeToString(digest.Sum(nil)) != m.RawContentSHA256 {
		_ = file.Close()
		return nil, errors.New("quarantined message digest changed")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func (s *Store) reconcileUnattributedArchive(ctx context.Context) error {
	rows, err := s.queryContext(ctx, `SELECT id,raw_content_path,raw_content_bytes FROM unattributed_messages WHERE raw_content_path<>''`)
	if err != nil {
		return err
	}
	type missingContent struct {
		id   int64
		path string
	}
	var missing []missingContent
	for rows.Next() {
		var m missingContent
		var size int64
		if err := rows.Scan(&m.id, &m.path, &size); err != nil {
			_ = rows.Close()
			return err
		}
		path, ok := s.safeArchivePath(m.path)
		info, statErr := os.Stat(path)
		if !ok || statErr != nil || !info.Mode().IsRegular() || info.Size() != size {
			missing = append(missing, m)
		}
	}
	readErr := rows.Err()
	closeErr := rows.Close()
	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}
	if len(missing) > 0 {
		ids, paths := make([]int64, len(missing)), make([]string, len(missing))
		for i, m := range missing {
			ids[i], paths[i] = m.id, m.path
		}
		if _, err := s.execContext(ctx, `
			UPDATE unattributed_messages u SET raw_content_path=''
			FROM unnest($1::bigint[], $2::text[]) AS m(id,path)
			WHERE u.id=m.id AND u.raw_content_path=m.path`, ids, paths); err != nil {
			return err
		}
	}
	return nil
}

// Quarantined bodies expire after retention; resolution metadata remains.
func (s *Store) cleanUnattributedArchive(ctx context.Context, retention time.Duration) error {
	s.unattributedArchiveMu.Lock()
	defer s.unattributedArchiveMu.Unlock()
	if s.mailArchiveDir == "" {
		return nil
	}
	if retention > 0 {
		err := s.deleteHistoryBatches(ctx, `WITH batch AS (SELECT id FROM unattributed_messages WHERE raw_content_path<>'' AND status<>'pending' AND COALESCE(resolved_at,created_at)<? ORDER BY id LIMIT 500)
			UPDATE unattributed_messages SET raw_content_path='' WHERE id IN (SELECT id FROM batch)`, timestamp(s.now().Add(-retention)))
		if err != nil {
			return err
		}
	}
	cutoff := s.now().Add(-30 * time.Minute)
	root := filepath.Join(s.mailArchiveDir, unattributedArchivePrefix)
	paths := make([]string, 0, 512)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.ModTime().After(cutoff) {
			return nil
		}
		relative, err := filepath.Rel(s.mailArchiveDir, path)
		if err != nil {
			return err
		}
		paths = append(paths, filepath.ToSlash(relative))
		if len(paths) == cap(paths) {
			if err := s.removeUnreferencedArchiveFiles(ctx, paths); err != nil {
				return err
			}
			paths = paths[:0]
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return s.removeUnreferencedArchiveFiles(ctx, paths)
}
