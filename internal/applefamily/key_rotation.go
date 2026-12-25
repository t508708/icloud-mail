package applefamily

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

const keyRotationBatchSize = 50
const keyRotationStoreTimeout = 15 * time.Second
const keyRotationConflictAttempts = 8

var ErrKeyRotationUnavailable = errors.New("KEY_ROTATION_UNAVAILABLE")
var ErrKeyRotationTargetChanged = errors.New("KEY_ROTATION_TARGET_CHANGED")
var ErrKeyRotationV2WriteDisabled = errors.New("v2 ciphertext writes must be enabled before key rotation or retirement")

var keyRotationTables = store.EncryptedRotationTargets

// Store contract: Start resumes a running/failed job for this target, retaining
// its cursor and counters, or creates one with the supplied administrator/count.
// Save fences on Version; CompareAndSwapAndAdvance must update the row (including
// generation key_id) and job progress in one transaction. Empty replacement means
// authenticate the unchanged row snapshot and advance without rewriting it.
// A conflict changes neither. Job fields required by the DTO are TotalRecords,
// RotatedRecords, CursorTable, CursorID, StartedByAdminID and LastErrorMessage.
// StartedByAdminID retains the original initiator across resume requests.
type keyRotationRepository interface {
	LatestKeyRotationJob(context.Context) (store.KeyRotationJob, error)
	CountEncryptedRotationRows(context.Context) (int64, error)
	StartKeyRotationJob(context.Context, string, int64, int64) (store.KeyRotationJob, error)
	SaveKeyRotationProgress(context.Context, store.KeyRotationJob) (store.KeyRotationJob, error)
	ListEncryptedRotationRows(context.Context, string, string, int) ([]store.EncryptedRotationRow, error)
	CompareAndSwapAndAdvanceKeyRotationRow(context.Context, store.EncryptedRotationRow, string, store.KeyRotationJob) (store.KeyRotationJob, error)
}

type keyLifecycleRepository interface {
	InspectCiphertextKeyInventory(context.Context) (store.CiphertextKeyInventory, error)
	RetirePrimaryMasterKey(context.Context, *secure.Cipher) (store.CiphertextKeyInventory, error)
}

type keyRejectUnkeyedTokensRepository interface {
	GetRejectUnkeyedTokens(context.Context) (bool, error)
	SetRejectUnkeyedTokens(context.Context, bool) (bool, error)
}

var _ keyRotationRepository = (*store.Store)(nil)
var _ keyLifecycleRepository = (*store.Store)(nil)
var _ keyRejectUnkeyedTokensRepository = (*store.Store)(nil)

// KeyRotationStatus contains only key names and durable progress, never payloads.
type KeyRotationStatus struct {
	ActiveKeyID         string                `json:"active_key_id"`
	LoadedKeyIDs        []string              `json:"loaded_key_ids"`
	V2WriteEnabled      bool                  `json:"v2_write_enabled"`
	RejectUnkeyedTokens bool                  `json:"reject_unkeyed_tokens"`
	Job                 *KeyRotationJobStatus `json:"job"`
}

type KeyRotationJobStatus struct {
	ProcessedRecords      int64      `json:"processed_records"`
	ProcessedRows         int64      `json:"processed_rows"`
	AlreadyCurrentRecords int64      `json:"already_current_records"`
	ID                    string     `json:"id"`
	Status                string     `json:"status"`
	TargetKeyID           string     `json:"target_key_id"`
	TotalRecords          int64      `json:"total_records"`
	RotatedRecords        int64      `json:"rotated_records"`
	CursorTable           string     `json:"cursor_table"`
	CursorID              string     `json:"cursor_id"`
	StartedByAdminID      int64      `json:"started_by_admin_id"`
	LastErrorMessage      string     `json:"last_error_message"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
	StartedAt             time.Time  `json:"started_at"`
	CompletedAt           *time.Time `json:"completed_at"`
}

func (s *Service) rotationStatus(job *store.KeyRotationJob) KeyRotationStatus {
	status := KeyRotationStatus{
		ActiveKeyID:         s.cipher.ActiveKeyID(),
		LoadedKeyIDs:        s.cipher.LoadedKeyIDs(),
		V2WriteEnabled:      s.cipher != nil && s.cipher.V2WriteEnabled(),
		RejectUnkeyedTokens: s.cipher != nil && s.cipher.RejectUnkeyedTokens(),
	}
	if job != nil {
		processed := job.Processed
		if job.Status == "completed" && job.TotalRecords > processed {
			processed = job.TotalRecords
		}
		status.Job = &KeyRotationJobStatus{
			ID: job.ID, Status: job.Status, TargetKeyID: job.TargetKeyID,
			TotalRecords: job.TotalRecords, RotatedRecords: job.RotatedRecords,
			ProcessedRecords: processed, ProcessedRows: processed, AlreadyCurrentRecords: max(0, processed-job.RotatedRecords),
			CursorTable: job.CursorTable, CursorID: job.CursorID,
			StartedByAdminID: job.StartedByAdminID, LastErrorMessage: rotationErrorMessage(job.LastErrorMessage),
			CreatedAt: job.CreatedAt, UpdatedAt: job.UpdatedAt,
			StartedAt: job.StartedAt, CompletedAt: job.CompletedAt,
		}
	}
	return status
}

func (s *Service) configRejectUnkeyedTokens() bool {
	if s != nil {
		v := reflect.ValueOf(s)
		if v.Kind() == reflect.Ptr && !v.IsNil() {
			elem := v.Elem()
			if elem.Kind() == reflect.Struct {
				if cfgField := elem.FieldByName("cfg"); cfgField.IsValid() && cfgField.Kind() == reflect.Struct {
					if f := cfgField.FieldByName("RejectUnkeyedTokens"); f.IsValid() && f.Kind() == reflect.Bool && f.Bool() {
						return true
					}
				}
			}
		}
	}
	if raw := strings.TrimSpace(os.Getenv("ICLOUD_API_REJECT_UNKEYED_TOKENS")); raw != "" {
		if parsed, err := strconv.ParseBool(raw); err == nil && parsed {
			return true
		}
	}
	return false
}

func (s *Service) KeyRotationStatus(ctx context.Context) (KeyRotationStatus, error) {
	if err := ctx.Err(); err != nil {
		return KeyRotationStatus{}, err
	}
	repo, ok := s.repo.(keyRotationRepository)
	if !ok || s.cipher == nil || s.cipher.ActiveKeyID() == "" {
		return KeyRotationStatus{}, ErrKeyRotationUnavailable
	}
	readCtx, cancel := context.WithTimeout(ctx, keyRotationStoreTimeout)
	defer cancel()
	if getter, ok := s.repo.(interface {
		GetRejectUnkeyedTokens(context.Context) (bool, error)
	}); ok {
		dbReject, err := getter.GetRejectUnkeyedTokens(readCtx)
		if err != nil {
			return KeyRotationStatus{}, rotationPublicError(ctx, err)
		}
		if (dbReject || s.configRejectUnkeyedTokens()) && !s.cipher.RejectUnkeyedTokens() {
			s.cipher.SetRejectUnkeyedTokens(true)
		}
	} else if s.configRejectUnkeyedTokens() && !s.cipher.RejectUnkeyedTokens() {
		s.cipher.SetRejectUnkeyedTokens(true)
	}
	job, err := repo.LatestKeyRotationJob(readCtx)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, store.ErrNotFound) {
		return s.rotationStatus(nil), nil
	}
	if err != nil {
		return KeyRotationStatus{}, rotationPublicError(ctx, err)
	}
	return s.rotationStatus(&job), nil
}

func (s *Service) StartKeyRotation(ctx context.Context, adminID int64) (KeyRotationStatus, error) {
	if err := ctx.Err(); err != nil {
		return KeyRotationStatus{}, err
	}
	if adminID < 1 {
		return KeyRotationStatus{}, ErrKeyRotationUnavailable
	}
	// Close holds closeMu until closed is published, covering its early stop calls.
	if err := s.lockKeyRotationStart(ctx); err != nil {
		return KeyRotationStatus{}, err
	}
	defer s.closeMu.Unlock()
	s.challengeMu.Lock()
	closed := s.closed
	s.challengeMu.Unlock()
	if closed {
		return KeyRotationStatus{}, ErrAccountUnavailable
	}
	repo, ok := s.repo.(keyRotationRepository)
	if !ok || s.cipher == nil || s.cipher.ActiveKeyID() == "" {
		return KeyRotationStatus{}, ErrKeyRotationUnavailable
	}
	if !s.cipher.V2WriteEnabled() {
		return KeyRotationStatus{}, ErrKeyRotationV2WriteDisabled
	}
	s.rotationMu.Lock()
	defer s.rotationMu.Unlock()
	if s.rotationDone != nil {
		select {
		case <-s.rotationDone:
		default:
			return s.KeyRotationStatus(ctx)
		}
	}
	startCtx, cancel := context.WithTimeout(ctx, keyRotationStoreTimeout)
	defer cancel()
	total, err := repo.CountEncryptedRotationRows(startCtx)
	if err != nil {
		return KeyRotationStatus{}, rotationPublicError(ctx, err)
	}
	job, err := repo.StartKeyRotationJob(startCtx, s.cipher.ActiveKeyID(), adminID, total)
	if err != nil {
		return KeyRotationStatus{}, rotationPublicError(ctx, err)
	}
	if job.TargetKeyID != s.cipher.ActiveKeyID() {
		return KeyRotationStatus{}, ErrKeyRotationTargetChanged
	}
	if err := ctx.Err(); err != nil {
		// The running job remains durable for the next explicit start.
		return KeyRotationStatus{}, err
	}
	if job.Status != "running" {
		if job.Status == "completed" {
			if lifecycleRepo, ok := s.repo.(keyLifecycleRepository); ok {
				inv, invErr := lifecycleRepo.InspectCiphertextKeyInventory(startCtx)
				if invErr != nil {
					return KeyRotationStatus{}, rotationPublicError(ctx, invErr)
				}
				if inventoryHasLegacyKeyRows(inv, job.TargetKeyID) {
					resumed := job
					resumed.Status = "running"
					resumed.CursorTable = ""
					resumed.CursorID = ""
					resumed.LastErrorMessage = ""
					resumed.TotalRecords = total
					resumed.CompletedAt = nil
					updated, saveErr := repo.SaveKeyRotationProgress(startCtx, resumed)
					if saveErr != nil {
						return KeyRotationStatus{}, rotationPublicError(ctx, saveErr)
					}
					job = updated
				}
			}
		}
		if job.Status != "running" {
			return s.rotationStatus(&job), nil
		}
	}
	job.LastErrorMessage = ""
	// The request ends after scheduling; Close owns the worker lifetime.
	runCtx, runCancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.rotationCancel, s.rotationDone = runCancel, done
	go func() {
		defer close(done)
		defer runCancel()
		s.runKeyRotation(runCtx, repo, job)
	}()
	return s.rotationStatus(&job), nil
}

func (s *Service) stopKeyRotation() {
	s.rotationMu.Lock()
	cancel, done := s.rotationCancel, s.rotationDone
	if cancel != nil {
		cancel()
	}
	s.rotationMu.Unlock()
	if done != nil {
		<-done
	}
}

func (s *Service) lockKeyRotationStart(ctx context.Context) error {
	return s.closeMu.LockContext(ctx)
}

func rotationPublicError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, store.ErrKeyRotationConflict) {
		return store.ErrKeyRotationConflict
	}
	return ErrKeyRotationUnavailable
}

func rotationErrorMessage(code string) string {
	switch code {
	case "", "credential_rewrap_failed", "record_conflict", "storage_unavailable", "invalid_cursor", "target_changed", "legacy_key_rows_remaining":
		return code
	default:
		return "storage_unavailable"
	}
}

func inventoryHasLegacyKeyRows(inv store.CiphertextKeyInventory, targetKeyID string) bool {
	if inv.UnkeyedCount > 0 || inv.LegacyEnvelopeCount > 0 || inv.CorruptCount > 0 {
		return true
	}
	for keyID, count := range inv.ByKeyID {
		if count > 0 && keyID != targetKeyID {
			return true
		}
	}
	for keyID, count := range inv.V2ByKeyID {
		if count > 0 && keyID != targetKeyID {
			return true
		}
	}
	if targetKeyID != "" && inv.TotalNonEmpty > inv.V2ByKeyID[targetKeyID] {
		return true
	}
	return false
}

func (s *Service) runKeyRotation(ctx context.Context, repo keyRotationRepository, job store.KeyRotationJob) {
	job.LastErrorMessage = ""
	fail := func(code string) {
		if ctx.Err() != nil {
			return
		}
		failed := job
		failed.Status, failed.LastErrorMessage = "failed", code
		writeCtx, cancel := context.WithTimeout(ctx, keyRotationStoreTimeout)
		defer cancel()
		if _, saveErr := repo.SaveKeyRotationProgress(writeCtx, failed); saveErr != nil {
			slog.WarnContext(writeCtx, "key_rotation_fail_progress_save_failed", "job_id", job.ID, "code", code, "error", saveErr.Error())
		}
	}
	index := 0
	rescanPasses := 0
	if job.CursorTable == "" && job.CursorID != "" {
		fail("invalid_cursor")
		return
	}
	if job.CursorTable != "" {
		for index < len(keyRotationTables) && keyRotationTables[index] != job.CursorTable {
			index++
		}
		if index == len(keyRotationTables) {
			fail("invalid_cursor")
			return
		}
	}
	conflicts := 0
	for index < len(keyRotationTables) {
		if ctx.Err() != nil {
			return
		}
		if job.TargetKeyID != s.cipher.ActiveKeyID() {
			fail("target_changed")
			return
		}
		table := keyRotationTables[index]
		readCtx, cancel := context.WithTimeout(ctx, keyRotationStoreTimeout)
		rows, err := repo.ListEncryptedRotationRows(readCtx, table, job.CursorID, keyRotationBatchSize)
		cancel()
		if err != nil {
			fail("storage_unavailable")
			return
		}
		if len(rows) == 0 {
			next := job
			next.CursorID = ""
			if index+1 == len(keyRotationTables) {
				if lifecycleRepo, ok := s.repo.(keyLifecycleRepository); ok {
					invCtx, invCancel := context.WithTimeout(ctx, keyRotationStoreTimeout)
					inv, invErr := lifecycleRepo.InspectCiphertextKeyInventory(invCtx)
					invCancel()
					if invErr != nil {
						fail("storage_unavailable")
						return
					}
					if inventoryHasLegacyKeyRows(inv, job.TargetKeyID) {
						if rescanPasses < 1 {
							rescanPasses++
							next.Status = "running"
							next.CursorTable = keyRotationTables[0]
							next.CursorID = ""
							writeCtx, cancel := context.WithTimeout(ctx, keyRotationStoreTimeout)
							updated, saveErr := repo.SaveKeyRotationProgress(writeCtx, next)
							cancel()
							if saveErr != nil {
								fail("storage_unavailable")
								return
							}
							job = updated
							index = 0
							continue
						}
						fail("legacy_key_rows_remaining")
						return
					}
				}
				next.Status = "completed"
			} else {
				next.CursorTable = keyRotationTables[index+1]
			}
			writeCtx, cancel := context.WithTimeout(ctx, keyRotationStoreTimeout)
			updated, err := repo.SaveKeyRotationProgress(writeCtx, next)
			cancel()
			if err != nil {
				fail("storage_unavailable")
				return
			}
			job = updated
			index++
			continue
		}
		retry := false
		for _, row := range rows {
			if ctx.Err() != nil {
				return
			}
			if row.Table != table {
				fail("invalid_cursor")
				return
			}
			replacement, err := s.rewrapKeyRotationRow(row)
			if err != nil {
				fail("credential_rewrap_failed")
				return
			}
			next := job
			next.CursorTable, next.CursorID = table, row.RowID
			next.Processed++
			next.LastErrorMessage = ""
			writeCtx, cancel := context.WithTimeout(ctx, keyRotationStoreTimeout)
			var updated store.KeyRotationJob
			if replacement != "" {
				next.RotatedRecords++
			}
			updated, err = repo.CompareAndSwapAndAdvanceKeyRotationRow(writeCtx, row, replacement, next)
			cancel()
			if errors.Is(err, store.ErrKeyRotationConflict) {
				conflicts++
				if conflicts >= keyRotationConflictAttempts {
					fail("record_conflict")
					return
				}
				// Re-read from the last committed cursor, including the conflicting row.
				retry = true
				break
			}
			if err != nil {
				fail("storage_unavailable")
				return
			}
			job, conflicts = updated, 0
		}
		if retry {
			continue
		}
	}
}

func (s *Service) rewrapKeyRotationRow(row store.EncryptedRotationRow) (string, error) {
	replacement, err := store.RewrapEncryptedRotationRow(s.cipher, row)
	if err != nil {
		return "", ErrKeyRotationUnavailable
	}
	return replacement, nil
}

func (s *Service) KeyInventory(ctx context.Context) (store.CiphertextKeyInventory, error) {
	if err := ctx.Err(); err != nil {
		return store.CiphertextKeyInventory{}, err
	}
	repo, ok := s.repo.(keyLifecycleRepository)
	if !ok || s.cipher == nil || s.cipher.ActiveKeyID() == "" {
		return store.CiphertextKeyInventory{}, ErrKeyRotationUnavailable
	}
	readCtx, cancel := context.WithTimeout(ctx, keyRotationStoreTimeout)
	defer cancel()
	inv, err := repo.InspectCiphertextKeyInventory(readCtx)
	if err != nil {
		return store.CiphertextKeyInventory{}, rotationPublicError(ctx, err)
	}
	return inv, nil
}

func (s *Service) SetRejectUnkeyedTokens(ctx context.Context, reject bool) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.cipher == nil || s.cipher.ActiveKeyID() == "" {
		return false, ErrKeyRotationUnavailable
	}
	if !s.cipher.V2WriteEnabled() && reject {
		return false, ErrKeyRotationV2WriteDisabled
	}
	persisted := reject
	if setter, ok := s.repo.(interface {
		SetRejectUnkeyedTokens(context.Context, bool) (bool, error)
	}); ok {
		writeCtx, cancel := context.WithTimeout(ctx, keyRotationStoreTimeout)
		defer cancel()
		var err error
		persisted, err = setter.SetRejectUnkeyedTokens(writeCtx, reject)
		if err != nil {
			if errors.Is(err, store.ErrPrimaryKeyRetirementBlocked) {
				return false, store.ErrPrimaryKeyRetirementBlocked
			}
			return false, rotationPublicError(ctx, err)
		}
	}
	effective := persisted || s.configRejectUnkeyedTokens()
	s.cipher.SetRejectUnkeyedTokens(effective)
	return effective, nil
}

func (s *Service) RetirePrimaryMasterKey(ctx context.Context) (store.CiphertextKeyInventory, error) {
	if err := ctx.Err(); err != nil {
		return store.CiphertextKeyInventory{}, err
	}
	repo, ok := s.repo.(keyLifecycleRepository)
	if !ok || s.cipher == nil || s.cipher.ActiveKeyID() == "" {
		return store.CiphertextKeyInventory{}, ErrKeyRotationUnavailable
	}
	if !s.cipher.V2WriteEnabled() {
		return store.CiphertextKeyInventory{}, ErrKeyRotationV2WriteDisabled
	}
	writeCtx, cancel := context.WithTimeout(ctx, keyRotationStoreTimeout)
	defer cancel()
	inv, err := repo.RetirePrimaryMasterKey(writeCtx, s.cipher)
	if err != nil {
		if errors.Is(err, store.ErrPrimaryKeyRetirementBlocked) {
			return inv, store.ErrPrimaryKeyRetirementBlocked
		}
		return store.CiphertextKeyInventory{}, rotationPublicError(ctx, err)
	}
	return inv, nil
}
