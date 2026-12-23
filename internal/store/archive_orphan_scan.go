package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	orphanArchiveGracePeriod = 6 * time.Hour
)

var (
	orphanArchiveMaxScan   = 2000
	orphanArchiveMaxDelete = 200
)

// compareSlashPathSegments compares two slash-separated relative paths using
// per-segment lexicographical ordering, matching filepath.WalkDir's traversal
// order even when sibling directory names share prefixes (e.g. "sub" vs "sub-1").
func compareSlashPathSegments(a, b string) int {
	pa := strings.Split(a, "/")
	pb := strings.Split(b, "/")
	limit := len(pa)
	if len(pb) < limit {
		limit = len(pb)
	}
	for i := 0; i < limit; i++ {
		if pa[i] < pb[i] {
			return -1
		}
		if pa[i] > pb[i] {
			return 1
		}
	}
	if len(pa) < len(pb) {
		return -1
	}
	if len(pa) > len(pb) {
		return 1
	}
	return 0
}

var archiveAccountDirPattern = regexp.MustCompile(`^account-([1-9][0-9]*)$`)

// ScanOrphanArchiveFiles recursively walks account-<id> subtrees for regular
// .eml files older than 6 hours, skipping .tmp, quarantine, and all symlinks.
// Each candidate is revalidated with safeArchivePath + second Lstat + 4-table
// reference check under the account archive and DB row locks before removal.
func (s *Store) ScanOrphanArchiveFiles(ctx context.Context) error {
	if s.mailArchiveDir == "" {
		return nil
	}
	resolvedRoot, err := filepath.EvalSymlinks(s.mailArchiveDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	s.orphanArchiveCursorMu.Lock()
	startCursor := s.orphanArchiveCursor
	s.orphanArchiveCursorMu.Unlock()

	cutoff := s.now().Add(-orphanArchiveGracePeriod)
	type candidate struct {
		rel     string
		account int64
		size    int64
		mod     time.Time
	}
	candidates := make([]candidate, 0, orphanArchiveMaxDelete)
	scanned := 0
	lastScanned := ""
	hitLimit := false
	walkErr := filepath.WalkDir(s.mailArchiveDir, func(path string, entry os.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if path == s.mailArchiveDir {
			return nil
		}
		name := entry.Name()
		if entry.Type()&os.ModeSymlink != 0 {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(s.mailArchiveDir, path)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		parts := strings.Split(relSlash, "/")
		if len(parts) == 1 {
			if !entry.IsDir() {
				return nil
			}
			if name == ".tmp" || name == unattributedArchivePrefix || !archiveAccountDirPattern.MatchString(name) {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			if name == ".tmp" || name == unattributedArchivePrefix {
				return filepath.SkipDir
			}
			return nil
		}
		if startCursor != "" && compareSlashPathSegments(relSlash, startCursor) <= 0 {
			return nil
		}
		if scanned >= orphanArchiveMaxScan {
			hitLimit = true
			return filepath.SkipAll
		}
		scanned++
		lastScanned = relSlash
		if !strings.EqualFold(filepath.Ext(name), ".eml") {
			return nil
		}
		match := archiveAccountDirPattern.FindStringSubmatch(parts[0])
		if len(match) != 2 {
			return nil
		}
		accountID, parseErr := strconv.ParseInt(match[1], 10, 64)
		if parseErr != nil || accountID < 1 {
			return nil
		}
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !info.ModTime().Before(cutoff) {
			return nil
		}
		candidates = append(candidates, candidate{
			rel:     relSlash,
			account: accountID,
			size:    info.Size(),
			mod:     info.ModTime(),
		})
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, filepath.SkipAll) && !errors.Is(walkErr, os.ErrNotExist) {
		return walkErr
	}
	deleted := 0
	processedLast := ""
	stoppedEarly := false
	var firstErr error
	for _, c := range candidates {
		if deleted >= orphanArchiveMaxDelete {
			stoppedEarly = true
			break
		}
		if err := ctx.Err(); err != nil {
			stoppedEarly = true
			if firstErr == nil {
				firstErr = err
			}
			break
		}
		removed, err := s.removeOrphanArchiveCandidate(ctx, resolvedRoot, c.rel, c.account, c.size, c.mod, cutoff)
		if err != nil {
			if ctx.Err() != nil {
				stoppedEarly = true
				if firstErr == nil {
					firstErr = ctx.Err()
				}
				break
			}
			// Do not let a single persistently failing candidate stall subsequent
			// orphan cleanup; record the first error and advance past it.
			if firstErr == nil {
				firstErr = err
			}
			processedLast = c.rel
			continue
		}
		processedLast = c.rel
		if removed {
			deleted++
		}
	}
	if deleted > 0 {
		s.archiveUsageKnown.Store(false)
	}
	s.orphanArchiveCursorMu.Lock()
	switch {
	case stoppedEarly:
		if processedLast != "" {
			s.orphanArchiveCursor = processedLast
		}
	case hitLimit:
		if lastScanned != "" {
			s.orphanArchiveCursor = lastScanned
		}
	default:
		s.orphanArchiveCursor = ""
	}
	s.orphanArchiveCursorMu.Unlock()
	return firstErr
}

func (s *Store) removeOrphanArchiveCandidate(
	ctx context.Context,
	resolvedRoot, rel string,
	accountID, expectedSize int64,
	expectedMod, cutoff time.Time,
) (bool, error) {
	unlock := s.lockMailArchiveAccount(accountID)
	defer unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	if err := s.lockAccountForUpdate(ctx, tx, accountID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	targetPath, ok := s.safeArchivePath(rel)
	if !ok {
		return false, nil
	}
	resolvedParent, err := filepath.EvalSymlinks(filepath.Dir(targetPath))
	if err != nil {
		return false, nil
	}
	expectedParent := filepath.Join(resolvedRoot, filepath.FromSlash(filepath.Dir(rel)))
	if resolvedParent != expectedParent {
		return false, nil
	}
	info, err := os.Lstat(targetPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		info.Size() != expectedSize || !info.ModTime().Equal(expectedMod) || !info.ModTime().Before(cutoff) {
		return false, nil
	}
	var refs int
	if err := s.txQueryRowContext(ctx, tx, `SELECT
		(SELECT COUNT(*) FROM archived_messages WHERE content_path=?) +
		(SELECT COUNT(*) FROM unattributed_messages WHERE raw_content_path=?) +
		(SELECT COUNT(*) FROM archive_eviction_intents WHERE content_path=?) +
		(SELECT COUNT(*) FROM archive_file_gc_intents WHERE content_path=?)`,
		rel, rel, rel, rel,
	).Scan(&refs); err != nil {
		return false, err
	}
	if refs > 0 {
		return false, nil
	}
	if err := os.Remove(targetPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("remove orphan archive %s: %w", rel, err)
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
