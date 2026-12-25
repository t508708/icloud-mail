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

// EncryptedRotationTargets lists encrypted columns in deterministic rotation
// order. The first 5 entries preserve the
// legacy Apple native/device rotation prefix order.
var EncryptedRotationTargets = []string{
	"apple_native_devices",
	"apple_native_sessions",
	"apple_aps_devices",
	"apple_store_sessions",
	"device_generations",
	"accounts",
	"mail_receivers",
	"account_proxy_configs:endpoint",
	"account_proxy_configs:upstream",
	"system_default_proxy_config:endpoint",
	"system_default_proxy_config:upstream",
	"pool_clients",
	"pending_alias_api_keys",
	"hme_creation_intents",
	"aliases",
	"apple_web_sessions",
	"apple_account_sessions",
	"account_auto_login_configs",
	"apple_family_invitations",
	"device_app_passwords",
	"apple_store_sessions:framework",
	"apple_app_passwords",
	"pool_clients:token",
}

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

type rotationTargetSpec struct {
	target        string
	table         string
	pkColumn      string
	pkIsInt       bool
	cipherColumn  string
	modernVersion string
	legacyVersion string
	joinsAccount  bool
}

var encryptedRotationTables = map[string]rotationTargetSpec{
	"apple_native_devices": {
		target: "apple_native_devices", table: "apple_native_devices",
		pkColumn: "account_id", pkIsInt: true, cipherColumn: "device_ciphertext",
		modernVersion: "an2", legacyVersion: "an1", joinsAccount: true,
	},
	"apple_native_sessions": {
		target: "apple_native_sessions", table: "apple_native_sessions",
		pkColumn: "account_id", pkIsInt: true, cipherColumn: "session_ciphertext",
		modernVersion: "ans2", legacyVersion: "ans1", joinsAccount: true,
	},
	"apple_aps_devices": {
		target: "apple_aps_devices", table: "apple_aps_devices",
		pkColumn: "account_id", pkIsInt: true, cipherColumn: "encrypted_payload",
		modernVersion: "aap2", legacyVersion: "aap1", joinsAccount: true,
	},
	"apple_store_sessions": {
		target: "apple_store_sessions", table: "apple_store_sessions",
		pkColumn: "account_id", pkIsInt: true, cipherColumn: "encrypted_payload",
		modernVersion: "ast2", legacyVersion: "ast1", joinsAccount: true,
	},
	"device_generations": {
		target: "device_generations", table: "device_generations",
		pkColumn: "id", pkIsInt: false, cipherColumn: "encrypted_bundle",
		modernVersion: "dg2", legacyVersion: "dg1", joinsAccount: true,
	},
	"accounts": {
		target: "accounts", table: "accounts",
		pkColumn: "id", pkIsInt: true, cipherColumn: "password_ciphertext",
		modernVersion: "ap2", legacyVersion: "v1", joinsAccount: false,
	},
	"mail_receivers": {
		target: "mail_receivers", table: "mail_receivers",
		pkColumn: "id", pkIsInt: true, cipherColumn: "password_ciphertext",
		modernVersion: "mrp2", legacyVersion: "v1", joinsAccount: false,
	},
	"account_proxy_configs:endpoint": {
		target: "account_proxy_configs:endpoint", table: "account_proxy_configs",
		pkColumn: "account_id", pkIsInt: true, cipherColumn: "endpoint_ciphertext",
		modernVersion: "apc2", legacyVersion: "v1", joinsAccount: false,
	},
	"account_proxy_configs:upstream": {
		target: "account_proxy_configs:upstream", table: "account_proxy_configs",
		pkColumn: "account_id", pkIsInt: true, cipherColumn: "upstream_ciphertext",
		modernVersion: "apc2", legacyVersion: "v1", joinsAccount: false,
	},
	"system_default_proxy_config:endpoint": {
		target: "system_default_proxy_config:endpoint", table: "system_default_proxy_config",
		pkColumn: "id", pkIsInt: true, cipherColumn: "endpoint_ciphertext",
		modernVersion: "spc2", legacyVersion: "v1", joinsAccount: false,
	},
	"system_default_proxy_config:upstream": {
		target: "system_default_proxy_config:upstream", table: "system_default_proxy_config",
		pkColumn: "id", pkIsInt: true, cipherColumn: "upstream_ciphertext",
		modernVersion: "spc2", legacyVersion: "v1", joinsAccount: false,
	},
	"pool_clients": {
		target: "pool_clients", table: "pool_clients",
		pkColumn: "id", pkIsInt: false, cipherColumn: "webhook_secret_ciphertext",
		modernVersion: "whs2", legacyVersion: "v1", joinsAccount: false,
	},
	"pool_clients:token": {
		target: "pool_clients:token", table: "pool_clients",
		pkColumn: "id", pkIsInt: false, cipherColumn: "token_ciphertext",
		modernVersion: "pck2",
	},
	"pending_alias_api_keys": {
		target: "pending_alias_api_keys", table: "pending_alias_api_keys",
		pkColumn: "alias_id", pkIsInt: true, cipherColumn: "api_key_ciphertext",
		modernVersion: "ak2", legacyVersion: "ak1", joinsAccount: false,
	},
	"hme_creation_intents": {
		target: "hme_creation_intents", table: "hme_creation_intents",
		pkColumn: "id", pkIsInt: false, cipherColumn: "api_key_ciphertext",
		modernVersion: "ak2i", legacyVersion: "ak1", joinsAccount: false,
	},
	"aliases": {
		target: "aliases", table: "aliases",
		pkColumn: "id", pkIsInt: true, cipherColumn: "credential_ciphertext",
		modernVersion: "mc2", legacyVersion: "mc1", joinsAccount: false,
	},
	"apple_web_sessions": {
		target: "apple_web_sessions", table: "apple_web_sessions",
		pkColumn: "account_id", pkIsInt: true, cipherColumn: "session_ciphertext",
		modernVersion: "as2", legacyVersion: "as1", joinsAccount: true,
	},
	"apple_account_sessions": {
		target: "apple_account_sessions", table: "apple_account_sessions",
		pkColumn: "account_id", pkIsInt: true, cipherColumn: "session_ciphertext",
		modernVersion: "as2", legacyVersion: "as1", joinsAccount: true,
	},
	"account_auto_login_configs": {
		target: "account_auto_login_configs", table: "account_auto_login_configs",
		pkColumn: "account_id", pkIsInt: true, cipherColumn: "credentials_ciphertext",
		modernVersion: "al2", legacyVersion: "al1", joinsAccount: true,
	},
	"apple_family_invitations": {
		target: "apple_family_invitations", table: "apple_family_invitations",
		pkColumn: "id", pkIsInt: false, cipherColumn: "encrypted_invite_code",
		modernVersion: "afi2", legacyVersion: "afi1", joinsAccount: false,
	},
	"device_app_passwords": {
		target: "device_app_passwords", table: "device_app_passwords",
		pkColumn: "id", pkIsInt: true, cipherColumn: "password_ciphertext",
		modernVersion: "app2", legacyVersion: "", joinsAccount: false,
	},
	"apple_app_passwords": {
		target: "apple_app_passwords", table: "apple_app_passwords",
		pkColumn: "id", pkIsInt: true, cipherColumn: "password_enc",
		modernVersion: "as2", legacyVersion: "app2",
	},
	"apple_store_sessions:framework": {
		target: "apple_store_sessions:framework", table: "apple_store_sessions",
		pkColumn: "account_id", pkIsInt: true, cipherColumn: "store_framework_state_enc",
		modernVersion: "as2", legacyVersion: "as1", joinsAccount: true,
	},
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

	if spec.joinsAccount {
		generation := "0"
		snapshot := "''"
		if table == "apple_store_sessions:framework" {
			snapshot = "r.apple_id"
		}
		status, keyID := "''", "''"
		if table == "apple_native_sessions" {
			status = "r.status"
		}
		if table == "device_generations" {
			generation = "r.generation_no"
			keyID = "r.key_id"
		}
		q := `SELECT r.` + spec.pkColumn + `,r.account_id,` + accountLoginSQLExpr + `,` + generation + `,r.` + spec.cipherColumn + `,` + status + `,` + keyID + `,` + snapshot + `
			FROM ` + spec.table + ` r JOIN accounts a ON a.id=r.account_id
			WHERE r.` + spec.pkColumn + `>? AND r.` + spec.cipherColumn + `<>'' ORDER BY r.` + spec.pkColumn + ` LIMIT ?`
		rows, err := s.queryContext(ctx, q, cursor, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		result := []EncryptedRotationRow{}
		for rows.Next() {
			r := EncryptedRotationRow{Table: table}
			if err := rows.Scan(&r.RowID, &r.AccountID, &r.LoginID, &r.Generation, &r.Ciphertext, &r.Status, &r.KeyID, &r.LoginSnapshot); err != nil {
				return nil, err
			}
			if spec.pkIsInt {
				r.EntityID = r.AccountID
			}
			result = append(result, r)
		}
		return result, rows.Err()
	}

	switch table {
	case "accounts":
		rows, err := s.queryContext(ctx,
			`SELECT id, password_ciphertext FROM accounts WHERE id>? AND password_ciphertext<>'' ORDER BY id LIMIT ?`,
			cursor, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		result := []EncryptedRotationRow{}
		for rows.Next() {
			var id int64
			var ct string
			if err := rows.Scan(&id, &ct); err != nil {
				return nil, err
			}
			result = append(result, EncryptedRotationRow{
				Table:      table,
				RowID:      strconv.FormatInt(id, 10),
				AccountID:  id,
				EntityID:   id,
				Ciphertext: ct,
			})
		}
		return result, rows.Err()

	case "mail_receivers", "pending_alias_api_keys", "aliases":
		q := `SELECT ` + spec.pkColumn + `, ` + spec.cipherColumn + ` FROM ` + spec.table +
			` WHERE ` + spec.pkColumn + `>? AND ` + spec.cipherColumn + `<>'' ORDER BY ` + spec.pkColumn + ` LIMIT ?`
		rows, err := s.queryContext(ctx, q, cursor, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		result := []EncryptedRotationRow{}
		for rows.Next() {
			var id int64
			var ct string
			if err := rows.Scan(&id, &ct); err != nil {
				return nil, err
			}
			result = append(result, EncryptedRotationRow{
				Table:      table,
				RowID:      strconv.FormatInt(id, 10),
				EntityID:   id,
				Ciphertext: ct,
			})
		}
		return result, rows.Err()

	case "account_proxy_configs:endpoint", "account_proxy_configs:upstream":
		q := `SELECT account_id, ` + spec.cipherColumn + ` FROM account_proxy_configs` +
			` WHERE account_id>? AND ` + spec.cipherColumn + `<>'' ORDER BY account_id LIMIT ?`
		rows, err := s.queryContext(ctx, q, cursor, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		result := []EncryptedRotationRow{}
		for rows.Next() {
			var accountID int64
			var ct string
			if err := rows.Scan(&accountID, &ct); err != nil {
				return nil, err
			}
			result = append(result, EncryptedRotationRow{
				Table:      table,
				RowID:      strconv.FormatInt(accountID, 10),
				AccountID:  accountID,
				EntityID:   accountID,
				Ciphertext: ct,
			})
		}
		return result, rows.Err()

	case "system_default_proxy_config:endpoint", "system_default_proxy_config:upstream":
		q := `SELECT id, ` + spec.cipherColumn + ` FROM system_default_proxy_config` +
			` WHERE id>? AND ` + spec.cipherColumn + `<>'' ORDER BY id LIMIT ?`
		rows, err := s.queryContext(ctx, q, cursor, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		result := []EncryptedRotationRow{}
		for rows.Next() {
			var id int64
			var ct string
			if err := rows.Scan(&id, &ct); err != nil {
				return nil, err
			}
			result = append(result, EncryptedRotationRow{
				Table:      table,
				RowID:      strconv.FormatInt(id, 10),
				EntityID:   id,
				Ciphertext: ct,
			})
		}
		return result, rows.Err()

	case "pool_clients", "pool_clients:token":
		rows, err := s.queryContext(ctx,
			`SELECT id, `+spec.cipherColumn+` FROM pool_clients WHERE id>? AND `+spec.cipherColumn+`<>'' ORDER BY id LIMIT ?`,
			cursor, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		result := []EncryptedRotationRow{}
		for rows.Next() {
			var id, ct string
			if err := rows.Scan(&id, &ct); err != nil {
				return nil, err
			}
			result = append(result, EncryptedRotationRow{
				Table:      table,
				RowID:      id,
				Ciphertext: ct,
			})
		}
		return result, rows.Err()

	case "hme_creation_intents":
		rows, err := s.queryContext(ctx,
			`SELECT id, account_id, api_key_ciphertext FROM hme_creation_intents WHERE id>? AND api_key_ciphertext<>'' ORDER BY id LIMIT ?`,
			cursor, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		result := []EncryptedRotationRow{}
		for rows.Next() {
			var id, ct string
			var accountID int64
			if err := rows.Scan(&id, &accountID, &ct); err != nil {
				return nil, err
			}
			result = append(result, EncryptedRotationRow{
				Table:      table,
				RowID:      id,
				AccountID:  accountID,
				Ciphertext: ct,
			})
		}
		return result, rows.Err()

	case "device_app_passwords", "apple_app_passwords":
		q := `SELECT id, account_id, password_ciphertext, '', '', '', '' FROM device_app_passwords
			WHERE id>? AND password_ciphertext<>'' ORDER BY id LIMIT ?`
		if table == "apple_app_passwords" {
			// Include hidden historical rows so retiring a key never strands them.
			q = `SELECT r.id, r.account_id, r.password_enc, r.status, r.login_id_snapshot, r.dsid_snapshot, ` + accountLoginSQLExpr + `
				FROM apple_app_passwords r JOIN accounts a ON a.id=r.account_id
				WHERE r.id>? AND r.password_enc<>'' ORDER BY r.id LIMIT ?`
		}
		rows, err := s.queryContext(ctx, q, cursor, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		result := []EncryptedRotationRow{}
		for rows.Next() {
			r := EncryptedRotationRow{Table: table}
			if err := rows.Scan(&r.EntityID, &r.AccountID, &r.Ciphertext, &r.Status, &r.LoginSnapshot, &r.DSIDSnapshot, &r.LoginID); err != nil {
				return nil, err
			}
			r.RowID = strconv.FormatInt(r.EntityID, 10)
			result = append(result, r)
		}
		return result, rows.Err()

	case "apple_family_invitations":
		rows, err := s.queryContext(ctx,
			`SELECT id, organizer_account_id, target_account_id, owner_admin_id, target_email_hash, encrypted_invite_code
			 FROM apple_family_invitations WHERE id>? AND encrypted_invite_code<>'' ORDER BY id LIMIT ?`,
			cursor, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		result := []EncryptedRotationRow{}
		for rows.Next() {
			r := EncryptedRotationRow{Table: table}
			if err := rows.Scan(&r.RowID, &r.OrganizerAccountID, &r.TargetAccountID, &r.OwnerAdminID, &r.TargetEmailHash, &r.Ciphertext); err != nil {
				return nil, err
			}
			result = append(result, r)
		}
		return result, rows.Err()

	default:
		return nil, ErrKeyRotationInput
	}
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
		if row.AccountID < 1 || row.LoginID == "" {
			return ErrKeyRotationInput
		}
		if spec.pkIsInt && pkInt != row.AccountID {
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
		var key any = row.RowID
		if spec.pkIsInt {
			key = pkInt
		}
		q := `UPDATE ` + spec.table + ` SET ` + spec.cipherColumn + `=? WHERE ` + spec.pkColumn + `=? AND account_id=? AND ` + spec.cipherColumn + `=?`
		args := []any{replacement, key, row.AccountID, row.Ciphertext}
		if len(targetKeyID) == 1 {
			q = `UPDATE device_generations SET encrypted_bundle=?,key_id=? WHERE id=? AND account_id=? AND encrypted_bundle=?`
			args = []any{replacement, targetKeyID[0], key, row.AccountID, row.Ciphertext}
		}
		if row.Table == "device_generations" {
			q += ` AND generation_no=? AND key_id=?`
			args = append(args, row.Generation, row.KeyID)
		}
		if row.Table == "apple_native_sessions" {
			q += ` AND status=?`
			args = append(args, row.Status)
		}
		if row.Table == "apple_store_sessions:framework" {
			q += ` AND apple_id=?`
			args = append(args, row.LoginSnapshot)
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

	var q string
	var args []any
	switch row.Table {
	case "accounts":
		if (row.AccountID != 0 && row.AccountID != pkInt) || (row.EntityID != 0 && row.EntityID != pkInt) {
			return ErrKeyRotationInput
		}
		if _, err := s.lockAccountVersionForUpdate(ctx, tx, pkInt); err != nil {
			return err
		}
		q = `UPDATE accounts SET password_ciphertext=? WHERE id=? AND password_ciphertext=?`
		args = []any{replacement, pkInt, row.Ciphertext}

	case "mail_receivers", "pending_alias_api_keys", "aliases":
		if row.EntityID != 0 && row.EntityID != pkInt {
			return ErrKeyRotationInput
		}
		q = `UPDATE ` + spec.table + ` SET ` + spec.cipherColumn + `=? WHERE ` + spec.pkColumn + `=? AND ` + spec.cipherColumn + `=?`
		args = []any{replacement, pkInt, row.Ciphertext}

	case "account_proxy_configs:endpoint", "account_proxy_configs:upstream":
		if (row.AccountID != 0 && row.AccountID != pkInt) || (row.EntityID != 0 && row.EntityID != pkInt) {
			return ErrKeyRotationInput
		}
		q = `UPDATE account_proxy_configs SET ` + spec.cipherColumn + `=? WHERE account_id=? AND ` + spec.cipherColumn + `=?`
		args = []any{replacement, pkInt, row.Ciphertext}

	case "system_default_proxy_config:endpoint", "system_default_proxy_config:upstream":
		if pkInt != 1 || (row.EntityID != 0 && row.EntityID != 1) {
			return ErrKeyRotationInput
		}
		q = `UPDATE system_default_proxy_config SET ` + spec.cipherColumn + `=? WHERE id=? AND ` + spec.cipherColumn + `=?`
		args = []any{replacement, pkInt, row.Ciphertext}

	case "pool_clients", "pool_clients:token":
		q = `UPDATE pool_clients SET ` + spec.cipherColumn + `=? WHERE id=? AND ` + spec.cipherColumn + `=?`
		args = []any{replacement, row.RowID, row.Ciphertext}

	case "hme_creation_intents":
		if row.AccountID < 1 {
			return ErrKeyRotationInput
		}
		q = `UPDATE hme_creation_intents SET api_key_ciphertext=? WHERE id=? AND account_id=? AND api_key_ciphertext=?`
		args = []any{replacement, row.RowID, row.AccountID, row.Ciphertext}

	case "device_app_passwords", "apple_app_passwords":
		if row.AccountID < 1 || (row.EntityID != 0 && row.EntityID != pkInt) {
			return ErrKeyRotationInput
		}
		if _, err := s.lockAccountVersionForUpdate(ctx, tx, row.AccountID); err != nil {
			return err
		}
		q = `UPDATE ` + spec.table + ` SET ` + spec.cipherColumn + `=? WHERE id=? AND account_id=? AND ` + spec.cipherColumn + `=?`
		args = []any{replacement, pkInt, row.AccountID, row.Ciphertext}
		if row.Table == "apple_app_passwords" {
			q += ` AND status=? AND login_id_snapshot=? AND dsid_snapshot=? AND EXISTS (
				SELECT 1 FROM accounts a WHERE a.id=apple_app_passwords.account_id AND ` + accountLoginSQLExpr + `=?)`
			args = append(args, row.Status, row.LoginSnapshot, row.DSIDSnapshot, row.LoginID)
		}

	case "apple_family_invitations":
		if row.OrganizerAccountID < 1 || row.TargetAccountID < 1 || row.OwnerAdminID < 0 || strings.TrimSpace(row.TargetEmailHash) == "" {
			return ErrKeyRotationInput
		}
		q = `UPDATE apple_family_invitations SET encrypted_invite_code=?
			 WHERE id=? AND organizer_account_id=? AND target_account_id=? AND owner_admin_id=? AND target_email_hash=? AND encrypted_invite_code=?`
		args = []any{replacement, row.RowID, row.OrganizerAccountID, row.TargetAccountID, row.OwnerAdminID, row.TargetEmailHash, row.Ciphertext}

	default:
		return ErrKeyRotationInput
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

	var encrypt func() (string, error)
	switch row.Table {
	case "apple_native_devices":
		if row.AccountID < 1 || row.LoginID == "" {
			return "", ErrKeyRotationInput
		}
		value, readErr := cipher.DecryptNativeDevice(row.AccountID, row.Ciphertext, row.LoginID)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptNativeDevice(row.AccountID, value, row.LoginID)
		}

	case "apple_native_sessions":
		if row.AccountID < 1 || row.LoginID == "" {
			return "", ErrKeyRotationInput
		}
		if row.Status != "delegate_failed" {
			value, readErr := cipher.DecryptNativeSession(row.AccountID, row.Ciphertext, row.LoginID)
			if readErr == nil {
				encrypt = func() (string, error) {
					return cipher.EncryptNativeSession(row.AccountID, value, row.LoginID)
				}
				break
			}
			if row.Status != "expired" {
				return "", readErr
			}
		}
		// Expiry can change the status without replacing a checkpoint envelope.
		checkpoint, readErr := cipher.DecryptNativeCheckpoint(row.AccountID, row.Ciphertext, row.LoginID)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptNativeRootCheckpoint(row.AccountID, checkpoint, row.LoginID)
		}

	case "apple_aps_devices":
		if row.AccountID < 1 {
			return "", ErrKeyRotationInput
		}
		value, readErr := cipher.DecryptAppleAPS(row.AccountID, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptAppleAPS(row.AccountID, value)
		}

	case "apple_store_sessions:framework":
		if row.AccountID < 1 || row.LoginID == "" || strings.ToLower(strings.TrimSpace(row.LoginSnapshot)) != row.LoginID {
			return "", ErrKeyRotationInput
		}
		// Framework state has its own channel and may use the old auto-login fallback.
		codec := Store{rowCipher: cipher}
		plain, readErr := codec.decryptStoreFrameworkState(row.AccountID, row.LoginSnapshot, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return codec.encryptStoreFrameworkState(row.AccountID, row.LoginSnapshot, plain)
		}

	case "apple_store_sessions":
		if row.AccountID < 1 || row.LoginID == "" {
			return "", ErrKeyRotationInput
		}
		value, readErr := cipher.DecryptAppleStoreSession(row.AccountID, row.Ciphertext, row.LoginID)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptAppleStoreSession(row.AccountID, value, row.LoginID)
		}

	case "device_generations":
		if row.AccountID < 1 || row.Generation < 1 || row.LoginID == "" {
			return "", ErrKeyRotationInput
		}
		value, readErr := cipher.DecryptDeviceGeneration(row.AccountID, row.Generation, row.Ciphertext, row.LoginID)
		if readErr != nil {
			return "", readErr
		}
		defer clear(value)
		encrypt = func() (string, error) {
			return cipher.EncryptDeviceGeneration(row.AccountID, row.Generation, value, row.LoginID)
		}

	case "accounts":
		accountID, idErr := resolvePositiveRowIntID(row.AccountID, row.EntityID, row.RowID)
		if idErr != nil {
			return "", idErr
		}
		plain, readErr := cipher.DecryptAccountPassword(accountID, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptAccountPassword(accountID, plain)
		}

	case "mail_receivers":
		receiverID, idErr := resolvePositiveRowIntID(row.EntityID, 0, row.RowID)
		if idErr != nil {
			return "", idErr
		}
		plain, readErr := cipher.DecryptReceiverPassword(receiverID, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptReceiverPassword(receiverID, plain)
		}

	case "account_proxy_configs:endpoint", "account_proxy_configs:upstream":
		accountID, idErr := resolvePositiveRowIntID(row.AccountID, row.EntityID, row.RowID)
		if idErr != nil {
			return "", idErr
		}
		field := "endpoint"
		if row.Table == "account_proxy_configs:upstream" {
			field = "upstream"
		}
		plain, readErr := cipher.DecryptAccountProxyValue(accountID, field, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptAccountProxyValue(accountID, field, plain)
		}

	case "system_default_proxy_config:endpoint", "system_default_proxy_config:upstream":
		id, idErr := resolvePositiveRowIntID(0, row.EntityID, row.RowID)
		if idErr != nil || id != 1 {
			return "", ErrKeyRotationInput
		}
		field := "endpoint"
		if row.Table == "system_default_proxy_config:upstream" {
			field = "upstream"
		}
		plain, readErr := cipher.DecryptSystemProxyValue(field, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptSystemProxyValue(field, plain)
		}

	case "pool_clients:token":
		plain, readErr := cipher.DecryptPoolClientToken(row.RowID, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptPoolClientToken(row.RowID, plain)
		}

	case "pool_clients":
		plain, readErr := cipher.DecryptWebhookSecret(row.RowID, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptWebhookSecret(row.RowID, plain)
		}

	case "pending_alias_api_keys":
		aliasID, idErr := resolvePositiveRowIntID(row.EntityID, 0, row.RowID)
		if idErr != nil {
			return "", idErr
		}
		plain, readErr := cipher.DecryptPendingAliasAPIKeyV2(aliasID, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptPendingAliasAPIKeyV2(aliasID, plain)
		}

	case "hme_creation_intents":
		if row.AccountID < 1 {
			return "", ErrKeyRotationInput
		}
		plain, readErr := cipher.DecryptHMEIntentAPIKey(row.AccountID, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptHMEIntentAPIKey(row.AccountID, plain)
		}

	case "device_app_passwords", "apple_app_passwords":
		if row.AccountID < 1 {
			return "", ErrKeyRotationInput
		}
		if _, err := resolvePositiveRowIntID(row.EntityID, 0, row.RowID); err != nil {
			return "", err
		}
		if row.Table == "apple_app_passwords" && row.LoginSnapshot != "" {
			plain, readErr := decryptAppleAppPasswordSnapshot(cipher, row.AccountID, row.LoginSnapshot, row.DSIDSnapshot, row.Ciphertext)
			if readErr != nil {
				return "", readErr
			}
			encrypt = func() (string, error) {
				return cipher.EncryptAppleSessionForAccount(row.AccountID, row.LoginSnapshot, appleAppPasswordChannel(row.DSIDSnapshot), plain)
			}
			break
		}
		// A legacy row with no attributable login stays hidden and account-bound.
		if row.Table == "apple_app_passwords" {
			if row.DSIDSnapshot != "" {
				return "", ErrKeyRotationInput
			}
			expectedVersion = spec.legacyVersion
		}
		plain, readErr := cipher.DecryptAppPassword(row.AccountID, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptAppPassword(row.AccountID, plain)
		}

	case "aliases":
		aliasID, idErr := resolvePositiveRowIntID(row.EntityID, 0, row.RowID)
		if idErr != nil {
			return "", idErr
		}
		creds, readErr := cipher.DecryptAliasCredentials(aliasID, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptAliasCredentials(aliasID, creds)
		}

	case "apple_web_sessions", "apple_account_sessions":
		if row.AccountID < 1 || row.LoginID == "" {
			return "", ErrKeyRotationInput
		}
		channel := "icloud_web"
		if row.Table == "apple_account_sessions" {
			channel = "account_web"
		}
		plain, readErr := cipher.DecryptAppleSessionForAccount(row.AccountID, row.LoginID, channel, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptAppleSessionForAccount(row.AccountID, row.LoginID, channel, plain)
		}

	case "account_auto_login_configs":
		if row.AccountID < 1 || row.LoginID == "" {
			return "", ErrKeyRotationInput
		}
		payload, readErr := cipher.DecryptAutoLoginCredentialsV2(row.AccountID, row.LoginID, row.Ciphertext)
		if readErr != nil {
			return "", readErr
		}
		defer clear(payload)
		encrypt = func() (string, error) {
			return cipher.EncryptAutoLoginCredentialsV2(row.AccountID, row.LoginID, payload)
		}

	case "apple_family_invitations":
		if row.OrganizerAccountID < 1 || row.TargetAccountID < 1 || row.OwnerAdminID < 0 || strings.TrimSpace(row.TargetEmailHash) == "" {
			return "", ErrKeyRotationInput
		}
		code, readErr := cipher.DecryptFamilyInviteCodeV2(
			row.RowID, row.OrganizerAccountID, row.TargetAccountID, row.OwnerAdminID, row.TargetEmailHash, row.Ciphertext,
		)
		if readErr != nil {
			return "", readErr
		}
		encrypt = func() (string, error) {
			return cipher.EncryptFamilyInviteCodeV2(
				row.RowID, row.OrganizerAccountID, row.TargetAccountID, row.OwnerAdminID, row.TargetEmailHash, code,
			)
		}

	default:
		return "", ErrKeyRotationInput
	}

	if info.Keyed && info.KeyID == cipher.ActiveKeyID() && info.Version == expectedVersion {
		return "", nil
	}

	replacement, err := encrypt()
	if err != nil {
		return "", err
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
