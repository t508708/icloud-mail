package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/secure"
)

var ErrKeyRotationConflict = errors.New("key rotation compare-and-swap conflict")
var ErrKeyRotationInput = errors.New("invalid key rotation input")

type KeyRotationJob struct {
	ID               string     `json:"id"`
	SourceKeyID      string     `json:"source_key_id"`
	TargetKeyID      string     `json:"target_key_id"`
	Status           string     `json:"status"`
	Version          int64      `json:"version"`
	Cursor           string     `json:"cursor"`
	Processed        int64      `json:"processed"`
	Failed           int64      `json:"failed"`
	CursorTable      string     `json:"cursor_table"`
	CursorID         string     `json:"cursor_id"`
	ResumeCount      int64      `json:"resume_count"`
	TotalRecords     int64      `json:"total_records"`
	RotatedRecords   int64      `json:"rotated_records"`
	StartedByAdminID int64      `json:"started_by_admin_id"`
	ResumedByAdminID int64      `json:"resumed_by_admin_id"`
	LastErrorMessage string     `json:"last_error_message"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	StartedAt        time.Time  `json:"started_at"`
	CompletedAt      *time.Time `json:"completed_at"`
}

func (s *Store) migrateKeyRotationJobs(ctx context.Context, tx *sql.Tx) error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS key_rotation_jobs (
		id TEXT PRIMARY KEY, source_key_id TEXT NOT NULL, target_key_id TEXT NOT NULL,
		status TEXT NOT NULL CHECK(status IN ('running','completed','failed','cancelled')),
		version BIGINT NOT NULL CHECK(version > 0), cursor TEXT NOT NULL DEFAULT '',
		processed BIGINT NOT NULL DEFAULT 0 CHECK(processed >= 0),
		failed BIGINT NOT NULL DEFAULT 0 CHECK(failed >= 0 AND failed <= processed),
		requested_by_admin_id BIGINT NOT NULL DEFAULT 0,
		total BIGINT NOT NULL DEFAULT 0 CHECK(total >= 0),
		cursor_table TEXT NOT NULL DEFAULT '', cursor_id TEXT NOT NULL DEFAULT '',
		resume_count BIGINT NOT NULL DEFAULT 0 CHECK(resume_count >= 0),
		rotated_records BIGINT NOT NULL DEFAULT 0 CHECK(rotated_records>=0),
		resumed_by_admin_id BIGINT NOT NULL DEFAULT 0,
		last_error_message TEXT NOT NULL DEFAULT '',
		started_at BIGINT NOT NULL, completed_at BIGINT,
		created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS key_rotation_jobs_one_running ON key_rotation_jobs(status) WHERE status='running'`,
	} {
		if _, err := s.txExecContext(ctx, tx, q); err != nil {
			return fmt.Errorf("migrate key rotation jobs: %w", err)
		}
	}
	for _, column := range []struct{ name, definition string }{{"started_at", "BIGINT NOT NULL DEFAULT 0"}, {"completed_at", "BIGINT"}} {
		if _, err := s.txExecContext(ctx, tx, `ALTER TABLE key_rotation_jobs ADD COLUMN IF NOT EXISTS `+column.name+` `+column.definition); err != nil {
			return err
		}
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE key_rotation_jobs SET started_at=created_at WHERE started_at=0`); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE key_rotation_jobs SET completed_at=updated_at WHERE status IN ('completed','failed','cancelled') AND completed_at IS NULL`); err != nil {
		return err
	}
	return nil
}

// CreateKeyRotationJob reuses an ID only when its key pair matches exactly.
func (s *Store) CreateKeyRotationJob(ctx context.Context, id, sourceKeyID, targetKeyID string, requestedBy ...int64) (KeyRotationJob, error) {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(sourceKeyID) == "" || strings.TrimSpace(targetKeyID) == "" || sourceKeyID == targetKeyID {
		return KeyRotationJob{}, ErrKeyRotationInput
	}
	if len(requestedBy) > 1 || (len(requestedBy) == 1 && requestedBy[0] < 1) {
		return KeyRotationJob{}, ErrKeyRotationInput
	}
	actor := int64(0)
	if len(requestedBy) == 1 {
		actor = requestedBy[0]
	}
	now := timestamp(s.now())
	r, err := s.execContext(ctx, `INSERT INTO key_rotation_jobs(id,source_key_id,target_key_id,status,version,cursor,processed,failed,requested_by_admin_id,created_at,updated_at,started_at)
		VALUES(?,?,?,'running',1,'',0,0,?,?,?,?) ON CONFLICT DO NOTHING`, id, sourceKeyID, targetKeyID, actor, now, now, now)
	if err != nil {
		if isUniqueConstraintError(err) || strings.Contains(strings.ToLower(err.Error()), "23505") {
			return KeyRotationJob{}, ErrKeyRotationConflict
		}
		return KeyRotationJob{}, err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return KeyRotationJob{}, err
	}
	j, err := s.GetKeyRotationJob(ctx, id)
	if errors.Is(err, sql.ErrNoRows) && n == 0 {
		return KeyRotationJob{}, ErrKeyRotationConflict
	}
	if err != nil {
		return KeyRotationJob{}, err
	}
	if j.SourceKeyID != sourceKeyID || j.TargetKeyID != targetKeyID {
		return KeyRotationJob{}, ErrKeyRotationConflict
	}
	return j, nil
}

func (s *Store) GetKeyRotationJob(ctx context.Context, id string) (KeyRotationJob, error) {
	var j KeyRotationJob
	var created, updated int64
	var started int64
	var completed sql.NullInt64
	err := s.queryRowContext(ctx, `SELECT id,source_key_id,target_key_id,status,version,cursor,processed,failed,requested_by_admin_id,total,cursor_table,cursor_id,resume_count,rotated_records,last_error_message,resumed_by_admin_id,created_at,updated_at,started_at,completed_at FROM key_rotation_jobs WHERE id=?`, id).Scan(
		&j.ID, &j.SourceKeyID, &j.TargetKeyID, &j.Status, &j.Version, &j.Cursor, &j.Processed, &j.Failed, &j.StartedByAdminID, &j.TotalRecords, &j.CursorTable, &j.CursorID, &j.ResumeCount, &j.RotatedRecords, &j.LastErrorMessage, &j.ResumedByAdminID, &created, &updated, &started, &completed)
	j.StartedAt = time.Unix(0, started).UTC()
	if completed.Valid {
		t := time.Unix(0, completed.Int64).UTC()
		j.CompletedAt = &t
	}
	j.CreatedAt = time.Unix(0, created).UTC()
	j.UpdatedAt = time.Unix(0, updated).UTC()
	return j, err
}

func (s *Store) LatestKeyRotationJob(ctx context.Context) (KeyRotationJob, error) {
	var id string
	if err := s.queryRowContext(ctx, `SELECT id FROM key_rotation_jobs ORDER BY created_at DESC,id DESC LIMIT 1`).Scan(&id); err != nil {
		return KeyRotationJob{}, err
	}
	return s.GetKeyRotationJob(ctx, id)
}

func (s *Store) RunningKeyRotationJob(ctx context.Context) (KeyRotationJob, error) {
	var id string
	if err := s.queryRowContext(ctx, `SELECT id FROM key_rotation_jobs WHERE status='running'`).Scan(&id); err != nil {
		return KeyRotationJob{}, err
	}
	return s.GetKeyRotationJob(ctx, id)
}

// SaveKeyRotationProgress persists a resumable cursor and its absolute counters.
func (s *Store) SaveKeyRotationProgress(ctx context.Context, j KeyRotationJob) (KeyRotationJob, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return KeyRotationJob{}, err
	}
	defer tx.Rollback()
	if err = s.saveKeyRotationProgressTx(ctx, tx, j); err != nil {
		return KeyRotationJob{}, err
	}
	if err = tx.Commit(); err != nil {
		return KeyRotationJob{}, err
	}
	return s.GetKeyRotationJob(ctx, j.ID)
}

func (s *Store) saveKeyRotationProgressTx(ctx context.Context, tx *sql.Tx, j KeyRotationJob) error {
	if j.Processed > j.TotalRecords {
		j.TotalRecords = j.Processed
	}
	if j.Version < 1 || j.TotalRecords < 0 || j.Processed < 0 || j.Failed < 0 || j.Failed > j.Processed || j.RotatedRecords < 0 || j.RotatedRecords > j.Processed {
		return ErrKeyRotationInput
	}
	if j.CursorTable != "" {
		if _, ok := encryptedRotationTables[j.CursorTable]; !ok {
			return ErrKeyRotationInput
		}
	}
	if j.Status != "running" && j.Status != "completed" && j.Status != "failed" && j.Status != "cancelled" {
		return ErrKeyRotationInput
	}
	switch j.LastErrorMessage {
	case "", "credential_rewrap_failed", "record_conflict", "storage_unavailable", "invalid_cursor", "target_changed":
	default:
		return ErrKeyRotationInput
	}
	now := timestamp(s.now())
	var completed any
	if j.Status != "running" {
		completed = now
	}
	r, err := s.txExecContext(ctx, tx, `UPDATE key_rotation_jobs SET status=?,cursor=?,cursor_table=?,cursor_id=?,total=?,processed=?,failed=?,rotated_records=?,last_error_message=?,version=version+1,updated_at=?,completed_at=? WHERE id=? AND version=? AND target_key_id=? AND status='running' AND processed<=? AND failed<=? AND rotated_records<=?`, j.Status, j.Cursor, j.CursorTable, j.CursorID, j.TotalRecords, j.Processed, j.Failed, j.RotatedRecords, j.LastErrorMessage, now, completed, j.ID, j.Version, j.TargetKeyID, j.Processed, j.Failed, j.RotatedRecords)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrKeyRotationConflict
	}
	return nil
}

func (s *Store) CountEncryptedRotationRows(ctx context.Context) (int64, error) {
	var total int64
	for _, target := range EncryptedRotationTargets {
		spec := encryptedRotationTables[target]
		var q string
		if spec.joinsAccount {
			q = `SELECT COUNT(*) FROM ` + spec.table + ` r JOIN accounts a ON a.id=r.account_id WHERE r.` + spec.cipherColumn + `<>''`
		} else {
			q = `SELECT COUNT(*) FROM ` + spec.table + ` WHERE ` + spec.cipherColumn + `<>''`
		}
		var n int64
		if err := s.queryRowContext(ctx, q).Scan(&n); err != nil {
			if strings.Contains(err.Error(), "SQL logic error: no such ") {
				continue
			}
			return 0, err
		}
		total += n
	}
	return total, nil
}

func (s *Store) StartKeyRotationJob(ctx context.Context, target string, adminID, total int64) (KeyRotationJob, error) {
	if strings.TrimSpace(target) == "" || adminID < 1 || total < 0 {
		return KeyRotationJob{}, ErrKeyRotationInput
	}
	job, err := s.RunningKeyRotationJob(ctx)
	if err == nil {
		if job.TargetKeyID != target {
			return KeyRotationJob{}, ErrKeyRotationConflict
		}
		return job, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return KeyRotationJob{}, err
	}
	latest, err := s.LatestKeyRotationJob(ctx)
	if err == nil && latest.Status == "failed" && latest.TargetKeyID == target {
		return s.ResumeKeyRotationJob(ctx, latest.ID, latest.Version, adminID)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return KeyRotationJob{}, err
	}
	id, err := deviceFirstID()
	if err != nil {
		return KeyRotationJob{}, err
	}
	now := timestamp(s.now())
	r, err := s.execContext(ctx, `INSERT INTO key_rotation_jobs(id,source_key_id,target_key_id,status,version,total,requested_by_admin_id,created_at,updated_at,started_at) VALUES(?,'',?,'running',1,?,?,?,?,?) ON CONFLICT DO NOTHING`, id, target, total, adminID, now, now, now)
	if err != nil {
		return KeyRotationJob{}, err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return KeyRotationJob{}, err
	}
	if n == 0 {
		job, err = s.RunningKeyRotationJob(ctx)
		if err == nil && job.TargetKeyID == target {
			return job, nil
		}
		return KeyRotationJob{}, ErrKeyRotationConflict
	}
	return s.GetKeyRotationJob(ctx, id)
}

func (s *Store) CompareAndSwapAndAdvanceKeyRotationRow(ctx context.Context, row EncryptedRotationRow, replacement string, next KeyRotationJob) (KeyRotationJob, error) {
	if next.Status != "running" || next.CursorTable != row.Table || next.CursorID != row.RowID {
		return KeyRotationJob{}, ErrKeyRotationInput
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return KeyRotationJob{}, err
	}
	defer tx.Rollback()
	key := []string(nil)
	if row.Table == "device_generations" {
		key = []string{next.TargetKeyID}
	}
	if err = s.compareAndSwapEncryptedRotationRowTx(ctx, tx, row, replacement, key...); err != nil {
		return KeyRotationJob{}, err
	}
	if err = s.saveKeyRotationProgressTx(ctx, tx, next); err != nil {
		return KeyRotationJob{}, err
	}
	if err = tx.Commit(); err != nil {
		return KeyRotationJob{}, err
	}
	return s.GetKeyRotationJob(ctx, next.ID)
}

func (s *Store) ResumeKeyRotationJob(ctx context.Context, id string, version, requestedBy int64) (KeyRotationJob, error) {
	if version < 1 || requestedBy < 1 {
		return KeyRotationJob{}, ErrKeyRotationInput
	}
	r, err := s.execContext(ctx, `UPDATE key_rotation_jobs SET status='running',version=version+1,resume_count=resume_count+1,resumed_by_admin_id=?,updated_at=?,completed_at=NULL WHERE id=? AND version=? AND status='failed'`, requestedBy, timestamp(s.now()), id, version)
	if err != nil {
		if isUniqueConstraintError(err) || strings.Contains(strings.ToLower(err.Error()), "23505") {
			return KeyRotationJob{}, ErrKeyRotationConflict
		}
		return KeyRotationJob{}, err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return KeyRotationJob{}, err
	}
	if n != 1 {
		return KeyRotationJob{}, ErrKeyRotationConflict
	}
	return s.GetKeyRotationJob(ctx, id)
}

// AdvanceKeyRotationJob persists absolute counters under a durable version fence.
func (s *Store) AdvanceKeyRotationJob(ctx context.Context, id string, version int64, status, cursor string, processed, failed int64) (KeyRotationJob, error) {
	if version < 1 || processed < 0 || failed < 0 || failed > processed || (status != "running" && status != "completed" && status != "failed" && status != "cancelled") {
		return KeyRotationJob{}, ErrKeyRotationInput
	}
	now := timestamp(s.now())
	var completed any
	if status != "running" {
		completed = now
	}
	r, err := s.execContext(ctx, `UPDATE key_rotation_jobs SET status=?,cursor=?,processed=?,failed=?,version=version+1,updated_at=?,completed_at=?
		WHERE id=? AND version=? AND status='running' AND processed<=? AND failed<=?`, status, cursor, processed, failed, now, completed, id, version, processed, failed)
	if err != nil {
		return KeyRotationJob{}, err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return KeyRotationJob{}, err
	}
	if n != 1 {
		return KeyRotationJob{}, ErrKeyRotationConflict
	}
	return s.GetKeyRotationJob(ctx, id)
}

type EncryptedRotationRow struct {
	Table              string `json:"-"`
	RowID              string `json:"-"`
	AccountID          int64  `json:"-"`
	EntityID           int64  `json:"-"`
	LoginID            string `json:"-"`
	LoginSnapshot      string `json:"-"`
	DSIDSnapshot       string `json:"-"`
	Generation         int64  `json:"-"`
	OrganizerAccountID int64  `json:"-"`
	TargetAccountID    int64  `json:"-"`
	OwnerAdminID       int64  `json:"-"`
	TargetEmailHash    string `json:"-"`
	Ciphertext         string `json:"-"`
	Status             string `json:"-"`
	KeyID              string `json:"-"`
}

func expectedRotationVersionForRow(spec rotationTargetSpec, loginID string) string {
	switch spec.target {
	case "apple_native_devices", "apple_native_sessions", "apple_store_sessions", "device_generations":
		if strings.TrimSpace(loginID) == "" {
			return spec.legacyVersion
		}
		return spec.modernVersion
	default:
		return spec.modernVersion
	}
}

const accountLoginSQLExpr = `LOWER(TRIM(CASE WHEN a.apple_login_id<>'' THEN a.apple_login_id ELSE a.email END))`

// ListEncryptedRotationRows uses a stable per-table keyset. Empty bundles are skipped.
// Ciphertext and identity fields are internal material and must never reach HTTP DTOs.
func (s *Store) ListEncryptedRotationRows(ctx context.Context, table, after string, limit int) ([]EncryptedRotationRow, error) {
	spec, ok := encryptedRotationTables[table]
	if !ok || limit < 1 || limit > 1000 {
		return nil, ErrKeyRotationInput
	}
	var cursor any = after
	if spec.pkIsInt {
		n := int64(0)
		var err error
		if after != "" {
			n, err = strconv.ParseInt(after, 10, 64)
		}
		if err != nil || n < 0 {
			return nil, ErrKeyRotationInput
		}
		cursor = n
	}

	columns := []string{"r." + spec.pkColumn, "r." + spec.cipherColumn}
	from := spec.table + " r"
	if spec.joinsAccount || table == "apple_app_passwords" {
		from += " JOIN accounts a ON a.id=r.account_id"
	}
	// Registry fields retain the identities and snapshots consumed by CAS and AAD.
	for _, field := range spec.rowFields {
		columns = append(columns, field.expression)
	}
	q := "SELECT " + strings.Join(columns, ", ") + " FROM " + from +
		" WHERE r." + spec.pkColumn + ">? AND r." + spec.cipherColumn + "<>'' ORDER BY r." + spec.pkColumn + " LIMIT ?"
	if !spec.joinsAccount && table != "apple_app_passwords" {
		q = strings.ReplaceAll(q, "r.", "")
		q = strings.ReplaceAll(q, spec.table+" r", spec.table)
	}
	rows, err := s.queryContext(ctx, q, cursor, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []EncryptedRotationRow{}
	for rows.Next() {
		row := EncryptedRotationRow{Table: table}
		dest := []any{&row.RowID, &row.Ciphertext}
		for _, field := range spec.rowFields {
			dest = append(dest, field.destination(&row))
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		if spec.pkIsInt {
			row.EntityID, _ = strconv.ParseInt(row.RowID, 10, 64)
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

// CompareAndSwapEncryptedRotationRow leaves timestamps and capability state untouched.
func (s *Store) CompareAndSwapEncryptedRotationRow(ctx context.Context, row EncryptedRotationRow, replacement string, targetKeyID ...string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.compareAndSwapEncryptedRotationRowTx(ctx, tx, row, replacement, targetKeyID...); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) compareAndSwapEncryptedRotationRowTx(ctx context.Context, tx *sql.Tx, row EncryptedRotationRow, replacement string, targetKeyID ...string) error {
	spec, ok := encryptedRotationTables[row.Table]
	if !ok || row.RowID == "" || row.Ciphertext == "" || replacement == row.Ciphertext {
		return ErrKeyRotationInput
	}
	// An already-active ciphertext still needs the full snapshot CAS before progress advances.
	if replacement == "" {
		replacement = row.Ciphertext
	}
	if len(targetKeyID) > 1 || (len(targetKeyID) == 1 && (row.Table != "device_generations" || strings.TrimSpace(targetKeyID[0]) == "")) {
		return ErrKeyRotationInput
	}

	var pkInt int64
	if spec.pkIsInt {
		parsed, err := strconv.ParseInt(row.RowID, 10, 64)
		if err != nil || parsed < 1 {
			return ErrKeyRotationInput
		}
		pkInt = parsed
	}

	if spec.joinsAccount {
		if row.AccountID < 1 || row.LoginID == "" || (spec.pkIsInt && pkInt != row.AccountID) {
			return ErrKeyRotationInput
		}
		if _, err := s.lockAccountVersionForUpdate(ctx, tx, row.AccountID); err != nil {
			return err
		}
		var login string
		if err := s.txQueryRowContext(ctx, tx, `SELECT LOWER(TRIM(CASE WHEN apple_login_id<>'' THEN apple_login_id ELSE email END)) FROM accounts WHERE id=?`, row.AccountID).Scan(&login); err != nil {
			return err
		}
		if login != row.LoginID {
			return ErrKeyRotationConflict
		}
	} else {
		switch row.Table {
		case "accounts", "account_proxy_configs:endpoint", "account_proxy_configs:upstream":
			if (row.AccountID != 0 && row.AccountID != pkInt) || (row.EntityID != 0 && row.EntityID != pkInt) {
				return ErrKeyRotationInput
			}
			if row.Table == "accounts" {
				if _, err := s.lockAccountVersionForUpdate(ctx, tx, pkInt); err != nil {
					return err
				}
			}
		case "mail_receivers", "pending_alias_api_keys", "aliases":
			if row.EntityID != 0 && row.EntityID != pkInt {
				return ErrKeyRotationInput
			}
		case "system_default_proxy_config:endpoint", "system_default_proxy_config:upstream":
			if pkInt != 1 || (row.EntityID != 0 && row.EntityID != 1) {
				return ErrKeyRotationInput
			}
		case "hme_creation_intents":
			if row.AccountID < 1 {
				return ErrKeyRotationInput
			}
		case "device_app_passwords", "apple_app_passwords":
			if row.AccountID < 1 || (row.EntityID != 0 && row.EntityID != pkInt) {
				return ErrKeyRotationInput
			}
			if _, err := s.lockAccountVersionForUpdate(ctx, tx, row.AccountID); err != nil {
				return err
			}
		case "apple_family_invitations":
			if row.OrganizerAccountID < 1 || row.TargetAccountID < 1 || row.OwnerAdminID < 0 || strings.TrimSpace(row.TargetEmailHash) == "" {
				return ErrKeyRotationInput
			}
		}
	}
	var key any = row.RowID
	if spec.pkIsInt {
		key = pkInt
	}
	q := "UPDATE " + spec.table + " SET " + spec.cipherColumn + "=?"
	args := []any{replacement}
	if len(targetKeyID) == 1 {
		q += ",key_id=?"
		args = append(args, targetKeyID[0])
	}
	q += " WHERE " + spec.pkColumn + "=?"
	args = append(args, key)
	for _, field := range spec.casFields {
		column := strings.TrimPrefix(field.expression, "r.")
		column = strings.ReplaceAll(column, "{cipher}", spec.cipherColumn)
		q += " AND " + column + "=?"
		switch value := field.destination(&row).(type) {
		case *string:
			args = append(args, *value)
		case *int64:
			args = append(args, *value)
		}
	}
	if row.Table == "apple_app_passwords" {
		q += ` AND EXISTS (SELECT 1 FROM accounts a WHERE a.id=apple_app_passwords.account_id AND ` + accountLoginSQLExpr + `=?)`
		args = append(args, row.LoginID)
	}

	r, err := s.txExecContext(ctx, tx, q, args...)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrKeyRotationConflict
	}
	return nil
}

func resolvePositiveRowIntID(first, second int64, rowID string) (int64, error) {
	parsed, err := strconv.ParseInt(rowID, 10, 64)
	if err != nil || parsed < 1 {
		return 0, ErrKeyRotationInput
	}
	if first != 0 && first != parsed {
		return 0, ErrKeyRotationInput
	}
	if second != 0 && second != parsed {
		return 0, ErrKeyRotationInput
	}
	return parsed, nil
}

// RewrapEncryptedRotationRow authenticates row.Ciphertext against its row-bound
// AAD and re-encrypts it under cipher.ActiveKeyID() in the modern envelope
// format when needed. It returns ("", nil) if and only if row.Ciphertext is
// already a 3-part keyed envelope on cipher.ActiveKeyID() with expectedVersion.
func RewrapEncryptedRotationRow(cipher *secure.Cipher, row EncryptedRotationRow) (string, error) {
	if cipher == nil || cipher.ActiveKeyID() == "" || row.RowID == "" || row.Ciphertext == "" {
		return "", ErrKeyRotationInput
	}
	spec, ok := encryptedRotationTables[row.Table]
	if !ok {
		return "", ErrKeyRotationInput
	}
	info, err := secure.InspectCiphertextEnvelope(row.Ciphertext)
	if err != nil {
		return "", fmt.Errorf("inspect %s envelope: %w", row.Table, err)
	}
	expectedVersion := expectedRotationVersionForRow(spec, row.LoginID)

	if row.Table == "apple_app_passwords" && row.LoginSnapshot == "" {
		expectedVersion = spec.legacyVersion
	}
	replacement, err := spec.rewrap(cipher, row, info.Keyed && info.KeyID == cipher.ActiveKeyID() && info.Version == expectedVersion)
	if err != nil {
		return "", err
	}
	if replacement == "" {
		return "", nil
	}

	newInfo, err := secure.InspectCiphertextEnvelope(replacement)
	if err != nil || newInfo.KeyID != cipher.ActiveKeyID() {
		return "", fmt.Errorf("unexpected rewrapped key ID for %s", row.Table)
	}
	if !newInfo.Keyed && !info.Keyed && info.KeyID == newInfo.KeyID && info.Version == newInfo.Version {
		return "", nil
	}
	return replacement, nil
}
