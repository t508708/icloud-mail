package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// StartupVerification describes the existing database without preparing it for
// normal service operation. Missing tables and an unbound key remain untouched.
type StartupVerification struct {
	SchemaVersion       int
	AdminCount          int
	MasterKeyBound      bool
	RejectUnkeyedTokens bool
	BoundKeyID          string
}

// VerifyStartupContext reads only startup metadata from PostgreSQL. The caller
// supplies the deadline for connecting and reading; migrations and initial key
// binding belong to normal startup.
func VerifyStartupContext(ctx context.Context, postgresURL string, masterKey []byte) (StartupVerification, error) {
	var result StartupVerification
	dataSource, err := normalizePostgresURL(postgresURL)
	if err != nil {
		return result, err
	}
	if len(masterKey) != masterKeySize {
		return result, fmt.Errorf("master key length is %d bytes; want %d", len(masterKey), masterKeySize)
	}
	db, err := sql.Open("pgx", dataSource)
	if err != nil {
		return result, fmt.Errorf("open startup verification database: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		return result, fmt.Errorf("connect startup verification database: %w", err)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return result, fmt.Errorf("begin startup verification: %w", err)
	}
	defer tx.Rollback()
	result, err = readStartupVerification(ctx, masterKey, func(ctx context.Context, query string, args ...any) rowScanner {
		return tx.QueryRowContext(ctx, query, args...)
	})
	if err != nil {
		return result, err
	}
	if err := populateStartupTokenRejectionTx(ctx, tx, &result); err != nil {
		return result, err
	}
	var hasRevisions bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('schema_migration_revisions') IS NOT NULL`).Scan(&hasRevisions); err != nil {
		return result, fmt.Errorf("inspect schema revisions: %w", err)
	}
	if hasRevisions {
		var first, last, count int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MIN(revision),0),COALESCE(MAX(revision),0),COUNT(*) FROM schema_migration_revisions`).Scan(&first, &last, &count); err != nil {
			return result, fmt.Errorf("read schema revisions: %w", err)
		}
		if first != 1 || last != ExpectedUnifiedSchemaRevision() || count != ExpectedUnifiedSchemaRevision() {
			return result, fmt.Errorf("incomplete schema revisions: first=%d applied=%d count=%d expected=%d", first, last, count, ExpectedUnifiedSchemaRevision())
		}
	}
	if err := tx.Commit(); err != nil {
		return result, fmt.Errorf("finish startup verification: %w", err)
	}
	return result, nil
}

type startupVerificationQuery func(context.Context, string, ...any) rowScanner

func readStartupVerification(ctx context.Context, masterKey []byte, query startupVerificationQuery) (StartupVerification, error) {
	var result StartupVerification
	if len(masterKey) != masterKeySize {
		return result, fmt.Errorf("master key length is %d bytes; want %d", len(masterKey), masterKeySize)
	}
	var hasSchema, hasMetadata, hasAdmins bool
	if err := query(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL,
		to_regclass('app_metadata') IS NOT NULL, to_regclass('admins') IS NOT NULL`).Scan(
		&hasSchema, &hasMetadata, &hasAdmins); err != nil {
		return result, fmt.Errorf("inspect startup metadata tables: %w", err)
	}
	if hasSchema {
		err := query(ctx, `SELECT version FROM schema_migrations WHERE id = 1`).Scan(&result.SchemaVersion)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return result, fmt.Errorf("read startup schema version: %w", err)
		}
	}
	if result.SchemaVersion > schemaVersion {
		return result, fmt.Errorf("database schema version %d is newer than supported version %d", result.SchemaVersion, schemaVersion)
	}
	switch result.SchemaVersion {
	case 0, 3, 4, 5, 6, 7, schemaVersion:
	default:
		return result, fmt.Errorf("postgres schema version %d has no migration path to version %d", result.SchemaVersion, schemaVersion)
	}
	if hasMetadata {
		var stored []byte
		err := query(ctx, `SELECT value FROM app_metadata WHERE name = $1`, masterKeyFingerprintName).Scan(&stored)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return result, fmt.Errorf("read startup master key fingerprint: %w", err)
		}
		if err == nil {
			if err := compareMasterKeyFingerprint(stored, fingerprintMasterKey(masterKey)); err != nil {
				return result, err
			}
			result.MasterKeyBound = true
		}
	}
	if hasAdmins {
		if err := query(ctx, `SELECT COUNT(*) FROM admins`).Scan(&result.AdminCount); err != nil {
			return result, fmt.Errorf("read startup administrator count: %w", err)
		}
	}
	return result, nil
}
