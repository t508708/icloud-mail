package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"

	"icloud-api/internal/secure"
)

const (
	masterKeyBoundKIDName       = "master_key_bound_kid_v1"
	rejectUnkeyedTokensMetaName = "reject_unkeyed_tokens_v1"
)

// ErrPrimaryKeyRetirementBlocked indicates that retiring the original primary
// master key is unsafe because preconditions or residual ciphertexts block it.
var ErrPrimaryKeyRetirementBlocked = errors.New("primary master key retirement blocked")

// StartupInspection aliases StartupVerification for key-ring startup preflight callers.
type StartupInspection = StartupVerification

type ciphertextInventoryTarget struct {
	name        string
	table       string
	column      string
	versionHint string
}

// ciphertextInventoryTargets enumerates all encrypted columns, including device app passwords.
// Defined independently to avoid cross-file coupling during parallel rotation work.
var ciphertextInventoryTargets = [...]ciphertextInventoryTarget{
	{"apple_native_devices", "apple_native_devices", "device_ciphertext", "an2"},
	{"apple_native_sessions", "apple_native_sessions", "session_ciphertext", "ans2"},
	{"apple_aps_devices", "apple_aps_devices", "encrypted_payload", "aap2"},
	{"apple_store_sessions", "apple_store_sessions", "encrypted_payload", "ast2"},
	{"device_generations", "device_generations", "encrypted_bundle", "dg2"},
	{"accounts", "accounts", "password_ciphertext", "ap2"},
	{"mail_receivers", "mail_receivers", "password_ciphertext", "mrp2"},
	{"account_proxy_configs:endpoint", "account_proxy_configs", "endpoint_ciphertext", "apc2"},
	{"account_proxy_configs:upstream", "account_proxy_configs", "upstream_ciphertext", "apc2"},
	{"system_default_proxy_config:endpoint", "system_default_proxy_config", "endpoint_ciphertext", "spc2"},
	{"system_default_proxy_config:upstream", "system_default_proxy_config", "upstream_ciphertext", "spc2"},
	{"pool_clients", "pool_clients", "webhook_secret_ciphertext", "whs2"},
	{"pending_alias_api_keys", "pending_alias_api_keys", "api_key_ciphertext", "ak2"},
	{"hme_creation_intents", "hme_creation_intents", "api_key_ciphertext", "ak2i"},
	{"aliases", "aliases", "credential_ciphertext", "mc2"},
	{"apple_web_sessions", "apple_web_sessions", "session_ciphertext", "as2"},
	{"apple_account_sessions", "apple_account_sessions", "session_ciphertext", "as2"},
	{"account_auto_login_configs", "account_auto_login_configs", "credentials_ciphertext", "al2"},
	{"apple_family_invitations", "apple_family_invitations", "encrypted_invite_code", "afi2"},
	{"device_app_passwords", "device_app_passwords", "password_ciphertext", "app2"},
	{"apple_store_sessions:framework", "apple_store_sessions", "store_framework_state_enc", "as2"},
	{"apple_app_passwords", "apple_app_passwords", "password_enc", "as2"},
	{"pool_clients:token", "pool_clients", "token_ciphertext", "pck2"},
}

// CiphertextKeyInventory summarizes encrypted column key references across the
// database without exposing any ciphertext or secret material.
type CiphertextKeyInventory struct {
	TotalRows            int64                       `json:"total_rows"`
	V2Count              int64                       `json:"v2_count"`
	V2CoveragePct        float64                     `json:"v2_coverage_pct"`
	Targets              []CiphertextTargetSummary   `json:"targets"`
	TotalNonEmpty        int64                       `json:"total_non_empty"`
	ByKeyID              map[string]int64            `json:"by_key_id"`
	V2ByKeyID            map[string]int64            `json:"v2_by_key_id"`
	PrimaryCount         int64                       `json:"primary_count"`
	UnkeyedCount         int64                       `json:"unkeyed_count"`
	LegacyEnvelopeCount  int64                       `json:"legacy_envelope_count"`
	CorruptCount         int64                       `json:"corrupt_count"`
	ByTarget             map[string]map[string]int64 `json:"by_target"`
	BoundKeyID           string                      `json:"bound_key_id"`
	ReadyToRetirePrimary bool                        `json:"ready_to_retire_primary"`
}

type CiphertextTargetSummary struct {
	Name             string           `json:"name"`
	DomainLabel      string           `json:"domain_label"`
	HasRecords       bool             `json:"has_records"`
	Table            string           `json:"table,omitempty"`
	Column           string           `json:"column,omitempty"`
	V2EnvelopePrefix string           `json:"v2_envelope_prefix,omitempty"`
	TotalRows        int64            `json:"total_rows"`
	NonEmptyRows     int64            `json:"non_empty_rows"`
	ActiveRows       int64            `json:"active_rows"`
	InactiveRows     int64            `json:"inactive_rows"`
	V1LegacyCount    int64            `json:"v1_legacy_count"`
	V2Count          int64            `json:"v2_count"`
	UnkeyedCount     int64            `json:"unkeyed_count"`
	PrimaryCount     int64            `json:"primary_count"`
	CorruptCount     int64            `json:"corrupt_count"`
	ByKeyID          map[string]int64 `json:"by_key_id"`
	V2ByKeyID        map[string]int64 `json:"v2_by_key_id"`
	V2CoveragePct    float64          `json:"v2_coverage_pct"`
}

func ciphertextV2Coverage(v2, nonEmpty int64) float64 {
	if nonEmpty <= 0 || v2 >= nonEmpty {
		return 100
	}
	if v2 <= 0 {
		return 0
	}
	return math.Min(99.99, math.Round(float64(v2)/float64(nonEmpty)*10000)/100)
}

// InspectCiphertextKeyInventory scans all encrypted column targets and
// reports key-ID distribution and primary-key retirement readiness.
func (s *Store) InspectCiphertextKeyInventory(ctx context.Context) (CiphertextKeyInventory, error) {
	if s == nil || s.db == nil {
		return CiphertextKeyInventory{}, errors.New("store is unavailable")
	}
	var opts *sql.TxOptions
	opts = &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return CiphertextKeyInventory{}, fmt.Errorf("begin ciphertext key inventory: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	inv, err := s.inspectCiphertextKeyInventoryTx(ctx, tx)
	if err != nil {
		return CiphertextKeyInventory{}, err
	}
	if err := tx.Commit(); err != nil {
		return CiphertextKeyInventory{}, fmt.Errorf("commit ciphertext key inventory: %w", err)
	}
	return inv, nil
}

func (s *Store) inspectCiphertextKeyInventoryTx(ctx context.Context, tx *sql.Tx) (CiphertextKeyInventory, error) {
	inv := CiphertextKeyInventory{
		ByKeyID:   make(map[string]int64),
		V2ByKeyID: make(map[string]int64),
		ByTarget:  make(map[string]map[string]int64),
	}

	existingTables, err := s.loadExistingTablesTx(ctx, tx)
	if err != nil {
		return CiphertextKeyInventory{}, err
	}

	if existingTables["app_metadata"] {
		boundKID, hasFP, err := s.readBoundKeyMetadataTx(ctx, tx)
		if err != nil {
			return CiphertextKeyInventory{}, err
		}
		if boundKID != "" {
			inv.BoundKeyID = boundKID
		} else if hasFP {
			inv.BoundKeyID = secure.PrimaryKeyID
		}
	}

	now := timestamp(s.now())
	for _, target := range ciphertextInventoryTargets {
		summary := CiphertextTargetSummary{
			Name: target.name, Table: target.table, Column: target.column,
			V2EnvelopePrefix: target.versionHint,
			ByKeyID:          make(map[string]int64),
			V2ByKeyID:        make(map[string]int64),
		}
		available := existingTables[target.table]
		if available && target.name == "apple_store_sessions:framework" {
			// Startup inspection also runs before the framework column is migrated.
			available, err = s.tableColumnExistsTx(ctx, tx, target.table, target.column)
			if err != nil {
				return CiphertextKeyInventory{}, err
			}
		}
		if available {
			if err := s.scanCiphertextInventoryTargetTx(ctx, tx, target, &inv, &summary); err != nil {
				return CiphertextKeyInventory{}, err
			}
			if err := s.inspectCiphertextActivityTx(ctx, tx, target, now, &summary); err != nil {
				return CiphertextKeyInventory{}, err
			}
		}
		summary.V2CoveragePct = ciphertextV2Coverage(summary.V2Count, summary.NonEmptyRows)
		_, summary.DomainLabel = CiphertextTargetDomain(target.name)
		summary.HasRecords = summary.NonEmptyRows > 0
		inv.Targets = append(inv.Targets, summary)
	}

	inv.V2CoveragePct = ciphertextV2Coverage(inv.V2Count, inv.TotalNonEmpty)
	inv.ReadyToRetirePrimary = inv.PrimaryCount == 0 && inv.UnkeyedCount == 0 && inv.CorruptCount == 0
	return inv, nil
}

func (s *Store) loadExistingTablesTx(ctx context.Context, tx *sql.Tx) (map[string]bool, error) {

	tables := make(map[string]bool, len(ciphertextInventoryTargets)+1)
	checked := make(map[string]struct{}, len(ciphertextInventoryTargets)+1)
	checkTable := func(table string) error {
		if _, seen := checked[table]; seen {
			return nil
		}
		checked[table] = struct{}{}
		var exists bool
		err := s.txQueryRowContext(ctx, tx, `SELECT to_regclass(?) IS NOT NULL`, table).Scan(&exists)
		if err != nil {
			return fmt.Errorf("inspect table %s existence: %w", table, err)
		}
		if exists {
			tables[table] = true
		}
		return nil
	}
	if err := checkTable("app_metadata"); err != nil {
		return nil, err
	}
	for _, target := range ciphertextInventoryTargets {
		if err := checkTable(target.table); err != nil {
			return nil, err
		}
	}
	return tables, nil
}

func (s *Store) scanCiphertextInventoryTargetTx(
	ctx context.Context,
	tx *sql.Tx,
	target ciphertextInventoryTarget,
	inv *CiphertextKeyInventory,
	summary *CiphertextTargetSummary,
) error {
	query := `SELECT ` + target.column + ` FROM ` + target.table
	rows, err := s.txQueryContext(ctx, tx, query)
	if err != nil {
		return fmt.Errorf("query ciphertext inventory target %s: %w", target.name, err)
	}
	defer rows.Close()

	for rows.Next() {
		var value sql.NullString
		if err := rows.Scan(&value); err != nil {
			return fmt.Errorf("scan ciphertext inventory target %s: %w", target.name, err)
		}
		inv.TotalRows++
		summary.TotalRows++
		if !value.Valid || value.String == "" {
			continue
		}
		inv.TotalNonEmpty++
		summary.NonEmptyRows++
		info, inspectErr := secure.InspectCiphertextEnvelope(value.String)
		if inspectErr != nil {
			inv.CorruptCount++
			summary.CorruptCount++
			addTargetBucketCount(inv.ByTarget, target.name, "corrupt")
			continue
		}
		inv.ByKeyID[info.KeyID]++
		summary.ByKeyID[info.KeyID]++
		addTargetBucketCount(inv.ByTarget, target.name, info.KeyID)
		if info.KeyID == secure.PrimaryKeyID {
			inv.PrimaryCount++
			summary.PrimaryCount++
		}
		if !info.Keyed {
			inv.UnkeyedCount++
			summary.UnkeyedCount++
		}
		if info.LegacyVersion {
			inv.LegacyEnvelopeCount++
			summary.V1LegacyCount++
		} else if info.Keyed {
			inv.V2Count++
			summary.V2Count++
			inv.V2ByKeyID[info.KeyID]++
			summary.V2ByKeyID[info.KeyID]++
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate ciphertext inventory target %s: %w", target.name, err)
	}
	return nil
}

func addTargetBucketCount(byTarget map[string]map[string]int64, targetName, bucket string) {
	buckets, ok := byTarget[targetName]
	if !ok {
		buckets = make(map[string]int64)
		byTarget[targetName] = buckets
	}
	buckets[bucket]++
}

func (s *Store) readBoundKeyMetadataTx(ctx context.Context, tx *sql.Tx) (boundKID string, hasFingerprint bool, err error) {
	boundKID, _, hasFingerprint, err = s.readMasterKeyBindingStateTx(ctx, tx)
	return boundKID, hasFingerprint, err
}

func (s *Store) readMasterKeyBindingStateTx(
	ctx context.Context,
	tx *sql.Tx,
) (boundKID string, storedFingerprint []byte, hasFingerprint bool, err error) {
	var rawKID []byte
	kidErr := s.txQueryRowContext(ctx, tx,
		`SELECT value FROM app_metadata WHERE name = ?`, masterKeyBoundKIDName,
	).Scan(&rawKID)
	if kidErr != nil && !errors.Is(kidErr, sql.ErrNoRows) {
		return "", nil, false, fmt.Errorf("read stored master key bound kid: %w", kidErr)
	}
	if kidErr == nil {
		boundKID = strings.TrimSpace(string(rawKID))
	}

	fpErr := s.txQueryRowContext(ctx, tx,
		`SELECT value FROM app_metadata WHERE name = ?`, masterKeyFingerprintName,
	).Scan(&storedFingerprint)
	if fpErr != nil && !errors.Is(fpErr, sql.ErrNoRows) {
		return "", nil, false, fmt.Errorf("read stored master key fingerprint: %w", fpErr)
	}
	hasFingerprint = fpErr == nil
	return boundKID, storedFingerprint, hasFingerprint, nil
}

func validateStartupKeyRingMaterial(primaryMasterKey []byte, cipher *secure.Cipher) error {
	if len(primaryMasterKey) != 0 && len(primaryMasterKey) != masterKeySize {
		return fmt.Errorf("master key length is %d bytes; want %d", len(primaryMasterKey), masterKeySize)
	}
	if len(primaryMasterKey) == 0 {
		if cipher == nil || cipher.ActiveKeyID() == "" || !cipher.HasKey(cipher.ActiveKeyID()) {
			return errors.New("master key length is 0 bytes; want 32 bytes or an active key-ring cipher")
		}
	}
	return nil
}

func verifyBoundKeyState(
	boundKID string,
	storedFingerprint []byte,
	hasFingerprint bool,
	primaryMasterKey []byte,
	cipher *secure.Cipher,
) (bool, error) {
	if boundKID != "" {
		if !hasFingerprint {
			return false, errors.New("stored master key fingerprint is missing for bound key ID")
		}
		if cipher == nil || !cipher.HasKey(boundKID) {
			return false, fmt.Errorf("%w: bound key %q is not loaded in key ring", ErrMasterKeyMismatch, boundKID)
		}
		expectedFP, err := cipher.KeyBindingFingerprint(boundKID)
		if err != nil {
			return false, fmt.Errorf("derive binding fingerprint for key %q: %w", boundKID, err)
		}
		if err := compareMasterKeyFingerprint(storedFingerprint, expectedFP); err != nil {
			return false, err
		}
		return true, nil
	}

	if hasFingerprint {
		if len(primaryMasterKey) != masterKeySize {
			return false, fmt.Errorf("%w: primary master key length is %d bytes; want %d", ErrMasterKeyMismatch, len(primaryMasterKey), masterKeySize)
		}
		if err := compareMasterKeyFingerprint(storedFingerprint, fingerprintMasterKey(primaryMasterKey)); err != nil {
			return false, err
		}
		return true, nil
	}

	if len(primaryMasterKey) == 0 {
		if cipher == nil || cipher.ActiveKeyID() == "" || cipher.ActiveKeyID() == secure.PrimaryKeyID || !cipher.HasKey(cipher.ActiveKeyID()) {
			return false, errors.New("unbound database without primary master key requires a non-primary active key in key ring")
		}
	}
	return false, nil
}

// VerifyStartupContextWithKeyRing performs read-only PostgreSQL startup
// preflight verification supporting both traditional primary master keys and
// key-ring bound databases where the primary master key has been retired.
func VerifyStartupContextWithKeyRing(
	ctx context.Context,
	databaseURL string,
	primaryMasterKey []byte,
	cipher *secure.Cipher,
) (StartupInspection, error) {
	var result StartupInspection
	dataSource, err := normalizePostgresURL(databaseURL)
	if err != nil {
		return result, err
	}
	if err := validateStartupKeyRingMaterial(primaryMasterKey, cipher); err != nil {
		return result, err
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
	defer func() { _ = tx.Rollback() }()

	result, err = readStartupVerificationWithKeyRing(ctx, primaryMasterKey, cipher, func(ctx context.Context, query string, args ...any) rowScanner {
		return tx.QueryRowContext(ctx, query, args...)
	})
	if err != nil {
		return result, err
	}
	if err := tx.Commit(); err != nil {
		return result, fmt.Errorf("finish startup verification: %w", err)
	}
	return result, nil
}

func readStartupVerificationWithKeyRing(
	ctx context.Context,
	primaryMasterKey []byte,
	cipher *secure.Cipher,
	query startupVerificationQuery,
) (StartupInspection, error) {
	var result StartupInspection
	if err := validateStartupKeyRingMaterial(primaryMasterKey, cipher); err != nil {
		return result, err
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
		var rawKID []byte
		kidErr := query(ctx, `SELECT value FROM app_metadata WHERE name = $1`, masterKeyBoundKIDName).Scan(&rawKID)
		if kidErr != nil && !errors.Is(kidErr, sql.ErrNoRows) {
			return result, fmt.Errorf("read startup master key bound kid: %w", kidErr)
		}
		boundKID := ""
		if kidErr == nil {
			boundKID = strings.TrimSpace(string(rawKID))
		}

		var storedFP []byte
		fpErr := query(ctx, `SELECT value FROM app_metadata WHERE name = $1`, masterKeyFingerprintName).Scan(&storedFP)
		if fpErr != nil && !errors.Is(fpErr, sql.ErrNoRows) {
			return result, fmt.Errorf("read startup master key fingerprint: %w", fpErr)
		}
		hasFP := fpErr == nil

		bound, err := verifyBoundKeyState(boundKID, storedFP, hasFP, primaryMasterKey, cipher)
		if err != nil {
			return result, err
		}
		result.MasterKeyBound = bound
		result.BoundKeyID = boundKID
		if boundKID != "" && boundKID != secure.PrimaryKeyID {
			result.RejectUnkeyedTokens = true
		} else {
			var rawReject []byte
			rejErr := query(ctx, `SELECT value FROM app_metadata WHERE name = $1`, rejectUnkeyedTokensMetaName).Scan(&rawReject)
			if rejErr != nil && !errors.Is(rejErr, sql.ErrNoRows) {
				return result, fmt.Errorf("read startup unkeyed token rejection state: %w", rejErr)
			}
			if rejErr == nil && parseRejectUnkeyedTokensValue(rawReject) {
				result.RejectUnkeyedTokens = true
			}
		}
	} else {
		if _, err := verifyBoundKeyState("", nil, false, primaryMasterKey, cipher); err != nil {
			return result, err
		}
	}

	if hasAdmins {
		if err := query(ctx, `SELECT COUNT(*) FROM admins`).Scan(&result.AdminCount); err != nil {
			return result, fmt.Errorf("read startup administrator count: %w", err)
		}
	}
	return result, nil
}

// VerifyStartupWithKeyRing verifies an existing database key binding or
// atomically creates the initial binding using either primaryMasterKey or a
// non-primary active key in cipher.
func (s *Store) VerifyStartupWithKeyRing(
	ctx context.Context,
	primaryMasterKey []byte,
	cipher *secure.Cipher,
) error {
	if s == nil || s.db == nil {
		return errors.New("store is unavailable")
	}
	if err := validateStartupKeyRingMaterial(primaryMasterKey, cipher); err != nil {
		return err
	}

	tx, snapshot, err := s.beginMasterKeyInspectionTx(ctx)
	if err != nil {
		return fmt.Errorf("begin master key ring verification: %w", err)
	}
	defer tx.Rollback()

	boundKID, storedFP, hasFP, err := s.readMasterKeyBindingStateTx(ctx, tx)
	if err != nil {
		return err
	}
	bound, err := verifyBoundKeyState(boundKID, storedFP, hasFP, primaryMasterKey, cipher)
	if err != nil {
		return err
	}
	if bound {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit master key ring verification: %w", err)
		}
		return nil
	}

	var validator MasterKeyCipherValidator
	if cipher != nil {
		validator = cipher
	}
	if err := s.validateStoredCiphertexts(ctx, tx, validator); err != nil {
		return err
	}
	if len(primaryMasterKey) != masterKeySize {
		inv, err := s.inspectCiphertextKeyInventoryTx(ctx, tx)
		if err != nil {
			return err
		}
		if inv.PrimaryCount > 0 || inv.UnkeyedCount > 0 || inv.CorruptCount > 0 {
			return fmt.Errorf("cannot bind non-primary key %q while primary/unkeyed/corrupt ciphertexts exist", cipher.ActiveKeyID())
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("finish master key binding inspection: %w", err)
	}
	tx, err = s.beginInspectedMasterKeyLifecycleTx(ctx, snapshot)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	boundKID, storedFP, hasFP, err = s.readMasterKeyBindingStateTx(ctx, tx)
	if err != nil {
		return err
	}
	bound, err = verifyBoundKeyState(boundKID, storedFP, hasFP, primaryMasterKey, cipher)
	if err != nil {
		return err
	}
	if bound {
		return tx.Commit()
	}

	updatedAt := timestamp(s.now())
	if len(primaryMasterKey) == masterKeySize {
		if err := s.bindPrimaryMasterKeyFingerprintTx(ctx, tx, fingerprintMasterKey(primaryMasterKey), updatedAt); err != nil {
			return err
		}
	} else {
		activeID := cipher.ActiveKeyID()
		if activeID == "" || activeID == secure.PrimaryKeyID || !cipher.HasKey(activeID) {
			return errors.New("first master key binding without primary key requires a non-primary active key")
		}
		fp, err := cipher.KeyBindingFingerprint(activeID)
		if err != nil {
			return fmt.Errorf("derive binding fingerprint for key %q: %w", activeID, err)
		}
		if err := s.upsertBoundMasterKeyMetadataTx(ctx, tx, activeID, fp, updatedAt); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit master key ring binding: %w", err)
	}
	return nil
}

// RetirePrimaryMasterKey verifies all retirement gates and atomically rebinds
// app_metadata to cipher.ActiveKeyID() so the original primary key can be removed.
func (s *Store) RetirePrimaryMasterKey(
	ctx context.Context,
	cipher *secure.Cipher,
) (CiphertextKeyInventory, error) {
	if s == nil || s.db == nil {
		return CiphertextKeyInventory{}, errors.New("store is unavailable")
	}
	if cipher == nil || cipher.ActiveKeyID() == "" || cipher.ActiveKeyID() == secure.PrimaryKeyID || !cipher.HasKey(cipher.ActiveKeyID()) {
		return CiphertextKeyInventory{}, fmt.Errorf("%w: active key must be a loaded non-primary key", ErrPrimaryKeyRetirementBlocked)
	}
	if !cipher.RejectUnkeyedTokens() {
		return CiphertextKeyInventory{}, fmt.Errorf("%w: unkeyed derived tokens must be rejected before retirement", ErrPrimaryKeyRetirementBlocked)
	}

	activeID := cipher.ActiveKeyID()
	fp, err := cipher.KeyBindingFingerprint(activeID)
	if err != nil {
		return CiphertextKeyInventory{}, fmt.Errorf("%w: %v", ErrPrimaryKeyRetirementBlocked, err)
	}

	tx, snapshot, err := s.beginMasterKeyInspectionTx(ctx)
	if err != nil {
		return CiphertextKeyInventory{}, fmt.Errorf("begin primary master key retirement: %w", err)
	}
	defer tx.Rollback()

	inv, err := s.inspectCiphertextKeyInventoryTx(ctx, tx)
	if err != nil {
		return CiphertextKeyInventory{}, err
	}
	if inv.PrimaryCount > 0 || inv.UnkeyedCount > 0 || inv.CorruptCount > 0 {
		inv.ReadyToRetirePrimary = false
		_ = tx.Rollback()
		return inv, fmt.Errorf(
			"%w: residual primary=%d unkeyed=%d corrupt=%d",
			ErrPrimaryKeyRetirementBlocked,
			inv.PrimaryCount,
			inv.UnkeyedCount,
			inv.CorruptCount,
		)
	}
	if err := tx.Commit(); err != nil {
		return CiphertextKeyInventory{}, fmt.Errorf("finish primary master key retirement inspection: %w", err)
	}
	tx, err = s.beginInspectedMasterKeyLifecycleTx(ctx, snapshot)
	if err != nil {
		return inv, err
	}
	defer tx.Rollback()

	updatedAt := timestamp(s.now())
	if err := s.upsertBoundMasterKeyMetadataTx(ctx, tx, activeID, fp, updatedAt); err != nil {
		return CiphertextKeyInventory{}, err
	}
	if err := s.upsertRejectUnkeyedTokensTx(ctx, tx, true, updatedAt); err != nil {
		return CiphertextKeyInventory{}, err
	}
	if err := tx.Commit(); err != nil {
		return CiphertextKeyInventory{}, fmt.Errorf("commit primary master key retirement: %w", err)
	}

	inv.BoundKeyID = activeID
	inv.ReadyToRetirePrimary = true
	return inv, nil
}

func (s *Store) beginMasterKeyInspectionTx(ctx context.Context) (*sql.Tx, string, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, "", err
	}
	var snapshot string
	if err := s.txQueryRowContext(ctx, tx, `SELECT pg_current_snapshot()::text`).Scan(&snapshot); err != nil {
		_ = tx.Rollback()
		return nil, "", fmt.Errorf("read master key inspection snapshot: %w", err)
	}
	return tx, snapshot, nil
}

func (s *Store) beginInspectedMasterKeyLifecycleTx(ctx context.Context, snapshot string) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*sql.Tx, error) {
		_ = tx.Rollback()
		return nil, err
	}
	if _, err := s.txExecContext(ctx, tx, `SET LOCAL lock_timeout = '2s'`); err != nil {
		return fail(fmt.Errorf("set master key lifecycle lock timeout: %w", err))
	}
	if _, err := s.txExecContext(ctx, tx, `SELECT pg_advisory_xact_lock(?)`, masterKeyLifecycleAdvisoryLock); err != nil {
		return fail(fmt.Errorf("lock inspected master key lifecycle: %w", err))
	}
	// Writers hold the shared lifecycle lock while reading metadata and saving
	// ciphertext. An unchanged snapshot proves none committed since inspection.
	// Be conservative about unrelated writes too: callers can retry the operation.
	var current string
	if err := s.txQueryRowContext(ctx, tx, `SELECT pg_current_snapshot()::text`).Scan(&current); err != nil {
		return fail(fmt.Errorf("read locked master key snapshot: %w", err))
	}
	if current != snapshot {
		return fail(fmt.Errorf("%w: database changed during inspection; retry the operation", ErrPrimaryKeyRetirementBlocked))
	}
	return tx, nil
}
