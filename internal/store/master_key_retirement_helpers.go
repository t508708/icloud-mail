package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"icloud-api/internal/secure"
)

func (s *Store) bindPrimaryMasterKeyFingerprintTx(
	ctx context.Context,
	tx *sql.Tx,
	fingerprint [sha256.Size]byte,
	updatedAt int64,
) error {
	if _, err := s.txExecContext(ctx, tx, `
		INSERT INTO app_metadata(name, value, updated_at)
		VALUES(?, ?, ?)
		ON CONFLICT(name) DO NOTHING
	`, masterKeyFingerprintName, fingerprint[:], updatedAt); err != nil {
		return fmt.Errorf("initialize master key fingerprint: %w", err)
	}

	var stored []byte
	if err := s.txQueryRowContext(ctx, tx, `
		SELECT value FROM app_metadata WHERE name = ?
	`, masterKeyFingerprintName).Scan(&stored); err != nil {
		return fmt.Errorf("read master key fingerprint: %w", err)
	}
	return compareMasterKeyFingerprint(stored, fingerprint)
}

func (s *Store) upsertBoundMasterKeyMetadataTx(
	ctx context.Context,
	tx *sql.Tx,
	boundKID string,
	fingerprint [sha256.Size]byte,
	updatedAt int64,
) error {
	if _, err := s.txExecContext(ctx, tx, `
		INSERT INTO app_metadata(name, value, updated_at)
		VALUES(?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
	`, masterKeyFingerprintName, fingerprint[:], updatedAt); err != nil {
		return fmt.Errorf("upsert master key fingerprint: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `
		INSERT INTO app_metadata(name, value, updated_at)
		VALUES(?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
	`, masterKeyBoundKIDName, []byte(boundKID), updatedAt); err != nil {
		return fmt.Errorf("upsert master key bound kid: %w", err)
	}
	return nil
}

func parseRejectUnkeyedTokensValue(raw []byte) bool {
	value := strings.ToLower(strings.TrimSpace(string(raw)))
	return value == "1" || value == "true"
}

func populateStartupTokenRejectionTx(ctx context.Context, tx *sql.Tx, result *StartupVerification) error {
	var hasMetadata bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('app_metadata') IS NOT NULL`).Scan(&hasMetadata); err != nil {
		return fmt.Errorf("inspect startup app_metadata table: %w", err)
	}
	if !hasMetadata {
		return nil
	}
	var rawKID []byte
	kidErr := tx.QueryRowContext(ctx, `SELECT value FROM app_metadata WHERE name = $1`, masterKeyBoundKIDName).Scan(&rawKID)
	if kidErr != nil && !errors.Is(kidErr, sql.ErrNoRows) {
		return fmt.Errorf("read startup master key bound kid: %w", kidErr)
	}
	if kidErr == nil {
		result.BoundKeyID = strings.TrimSpace(string(rawKID))
	}
	if result.BoundKeyID != "" && result.BoundKeyID != secure.PrimaryKeyID {
		result.RejectUnkeyedTokens = true
		return nil
	}
	var rawReject []byte
	rejErr := tx.QueryRowContext(ctx, `SELECT value FROM app_metadata WHERE name = $1`, rejectUnkeyedTokensMetaName).Scan(&rawReject)
	if rejErr != nil && !errors.Is(rejErr, sql.ErrNoRows) {
		return fmt.Errorf("read startup unkeyed token rejection state: %w", rejErr)
	}
	if rejErr == nil && parseRejectUnkeyedTokensValue(rawReject) {
		result.RejectUnkeyedTokens = true
	}
	return nil
}

func (s *Store) upsertRejectUnkeyedTokensTx(ctx context.Context, tx *sql.Tx, reject bool, updatedAt int64) error {
	encoded := []byte("false")
	if reject {
		encoded = []byte("true")
	}
	if _, err := s.txExecContext(ctx, tx, `
		INSERT INTO app_metadata(name, value, updated_at)
		VALUES(?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
	`, rejectUnkeyedTokensMetaName, encoded, updatedAt); err != nil {
		return fmt.Errorf("upsert reject unkeyed tokens metadata: %w", err)
	}
	return nil
}

// GetRejectUnkeyedTokens reads the persisted unkeyed derived token rejection
// flag from app_metadata. Once a non-primary master key is bound, true is forced.
func (s *Store) GetRejectUnkeyedTokens(ctx context.Context) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("store is unavailable")
	}
	var opts *sql.TxOptions
	opts = &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelReadCommitted}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return false, fmt.Errorf("begin read reject unkeyed tokens: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	hasMetadata, err := s.tableExistsTx(ctx, tx, "app_metadata")
	if err != nil {
		return false, fmt.Errorf("inspect app_metadata for reject unkeyed tokens: %w", err)
	}
	if !hasMetadata {
		if err := tx.Commit(); err != nil {
			return false, fmt.Errorf("commit read reject unkeyed tokens: %w", err)
		}
		return false, nil
	}

	var rawKID []byte
	kidErr := s.txQueryRowContext(ctx, tx, `SELECT value FROM app_metadata WHERE name = ?`, masterKeyBoundKIDName).Scan(&rawKID)
	if kidErr != nil && !errors.Is(kidErr, sql.ErrNoRows) {
		return false, fmt.Errorf("read stored master key bound kid: %w", kidErr)
	}
	if kidErr == nil {
		if boundKID := strings.TrimSpace(string(rawKID)); boundKID != "" && boundKID != secure.PrimaryKeyID {
			if err := tx.Commit(); err != nil {
				return false, fmt.Errorf("commit read reject unkeyed tokens: %w", err)
			}
			return true, nil
		}
	}

	var rawReject []byte
	rejErr := s.txQueryRowContext(ctx, tx, `SELECT value FROM app_metadata WHERE name = ?`, rejectUnkeyedTokensMetaName).Scan(&rawReject)
	if rejErr != nil && !errors.Is(rejErr, sql.ErrNoRows) {
		return false, fmt.Errorf("read reject unkeyed tokens metadata: %w", rejErr)
	}
	reject := rejErr == nil && parseRejectUnkeyedTokensValue(rawReject)
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit read reject unkeyed tokens: %w", err)
	}
	return reject, nil
}

// SetRejectUnkeyedTokens persists the unkeyed derived token rejection flag in
// app_metadata and blocks re-enabling unkeyed tokens after primary retirement.
func (s *Store) SetRejectUnkeyedTokens(ctx context.Context, reject bool) (bool, error) {
	if s == nil || s.db == nil {
		return false, errors.New("store is unavailable")
	}
	tx, err := s.beginMasterKeyLifecycleTx(ctx)
	if err != nil {
		return false, fmt.Errorf("begin set reject unkeyed tokens: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	boundKID, _, _, err := s.readMasterKeyBindingStateTx(ctx, tx)
	if err != nil {
		return false, err
	}
	if boundKID != "" && boundKID != secure.PrimaryKeyID && !reject {
		return false, fmt.Errorf("%w: cannot re-enable unkeyed tokens after primary master key retirement", ErrPrimaryKeyRetirementBlocked)
	}

	if err := s.upsertRejectUnkeyedTokensTx(ctx, tx, reject, timestamp(s.now())); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit set reject unkeyed tokens: %w", err)
	}
	return reject, nil
}

func (s *Store) ensureCiphertextKeyAllowedTx(ctx context.Context, tx *sql.Tx, cts ...string) error {
	hasNonEmpty := false
	for _, ct := range cts {
		if ct != "" {
			hasNonEmpty = true
			break
		}
	}
	if !hasNonEmpty {
		return nil
	}

	if _, err := s.txExecContext(ctx, tx, `SELECT pg_advisory_xact_lock_shared(?)`, masterKeyLifecycleAdvisoryLock); err != nil &&
		!strings.Contains(err.Error(), "no such function: pg_advisory_xact_lock_shared") {
		return fmt.Errorf("acquire shared master key lifecycle lock: %w", err)
	}

	hasMetadata, err := s.tableExistsTx(ctx, tx, "app_metadata")
	if err != nil {
		return fmt.Errorf("inspect app_metadata for ciphertext key gate: %w", err)
	}
	if !hasMetadata {
		return nil
	}

	boundKID, _, _, err := s.readMasterKeyBindingStateTx(ctx, tx)
	if err != nil {
		return err
	}
	if boundKID == "" || boundKID == secure.PrimaryKeyID {
		return nil
	}

	for _, ct := range cts {
		if ct == "" {
			continue
		}
		info, err := secure.InspectCiphertextEnvelope(ct)
		if err != nil || !info.Keyed || info.KeyID == secure.PrimaryKeyID {
			return fmt.Errorf("%w: cannot persist primary or unkeyed ciphertext after primary master key retirement", ErrPrimaryKeyRetirementBlocked)
		}
	}
	return nil
}
