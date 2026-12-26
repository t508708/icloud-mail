package store

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
)

const (
	masterKeySize                  = 32
	masterKeyFingerprintName       = "master_key_fingerprint_v1"
	masterKeyFingerprintDomain     = "icloud-api/master-key-fingerprint/v1"
	masterKeyLifecycleAdvisoryLock = int64(0x49434c4f55444d47)
)

// ErrMasterKeyMismatch indicates that the supplied key is not the key that was
// previously bound to this PostgreSQL database.
var ErrMasterKeyMismatch = errors.New("master key does not match database fingerprint")

// MasterKeyCipherValidator authenticates encrypted fields before an existing
// PostgreSQL database without a fingerprint is bound to a master key.
type MasterKeyCipherValidator interface {
	Decrypt(string) (string, error)
	DecryptAppleSession(string) (string, error)
}

type accountBoundAppleSessionCipherValidator interface {
	DecryptAppleSessionForAccount(int64, string, string, string) (string, error)
}

type aliasCredentialCipherValidator interface {
	DecryptAliasCredentials(int64, string) (domain.AliasCredentials, error)
}

type pendingAliasAPIKeyCipherValidator interface {
	DecryptPendingAliasAPIKey(string) (string, error)
}

type accountPasswordCipherValidator interface {
	DecryptAccountPassword(int64, string) (string, error)
}

type receiverPasswordCipherValidator interface {
	DecryptReceiverPassword(int64, string) (string, error)
}

type accountProxyCipherValidator interface {
	DecryptAccountProxyValue(int64, string, string) (string, error)
}

type systemProxyCipherValidator interface {
	DecryptSystemProxyValue(string, string) (string, error)
}

type pendingAliasAPIKeyV2CipherValidator interface {
	DecryptPendingAliasAPIKeyV2(int64, string) (string, error)
}

type webhookSecretCipherValidator interface {
	DecryptWebhookSecret(string, string) (string, error)
}

type hmeIntentAPIKeyCipherValidator interface {
	DecryptHMEIntentAPIKey(int64, string) (string, error)
}

type autoLoginCipherValidator interface {
	DecryptAutoLoginCredentialsV2(int64, string, string) ([]byte, error)
}

type familyInviteCipherValidator interface {
	DecryptFamilyInviteCodeV2(string, int64, int64, int64, string, string) (string, error)
}

type nativeDeviceCipherValidator interface {
	DecryptNativeDevice(int64, string, ...string) (domain.NativeDeviceSecrets, error)
}

type nativeSessionCipherValidator interface {
	DecryptNativeSession(int64, string, ...string) (domain.NativeSessionSecrets, error)
	DecryptNativeCheckpoint(int64, string, ...string) (domain.NativeSessionSecrets, error)
}

type appleAPSCipherValidator interface {
	DecryptAppleAPS(int64, string) (secure.AppleAPSSecrets, error)
}

type appleStoreSessionCipherValidator interface {
	DecryptAppleStoreSession(int64, string, ...string) (domain.AppleStoreSecrets, error)
}

type deviceGenerationCipherValidator interface {
	DecryptDeviceGeneration(int64, int64, string, ...string) ([]byte, error)
}

var (
	_ nativeDeviceCipherValidator      = (*secure.Cipher)(nil)
	_ nativeSessionCipherValidator     = (*secure.Cipher)(nil)
	_ appleAPSCipherValidator          = (*secure.Cipher)(nil)
	_ appleStoreSessionCipherValidator = (*secure.Cipher)(nil)
	_ deviceGenerationCipherValidator  = (*secure.Cipher)(nil)
)

// VerifyStoredMasterKey checks an existing database binding without creating
// one. The bool is false only when this database has not yet stored a master
// key fingerprint.
func (s *Store) VerifyStoredMasterKey(ctx context.Context, masterKey []byte) (bool, error) {
	fingerprint, err := s.validatedMasterKeyFingerprint(masterKey)
	if err != nil {
		return false, err
	}

	tx, err := s.beginMasterKeyLifecycleTx(ctx)
	if err != nil {
		return false, fmt.Errorf("begin stored master key verification: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	bound, err := verifyStoredMasterKeyTx(ctx, tx, fingerprint)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit stored master key verification: %w", err)
	}
	return bound, nil
}

// VerifyMasterKey atomically binds a fresh PostgreSQL database to masterKey,
// then verifies that every subsequent startup uses the same key. Only a
// domain-separated fingerprint is persisted; the master key never enters the
// database.
func (s *Store) VerifyMasterKey(ctx context.Context, masterKey []byte) error {
	return s.VerifyMasterKeyWithValidator(ctx, masterKey, nil)
}

// VerifyMasterKeyWithValidator also authenticates every encrypted field before
// creating the first fingerprint in a database that already contains data.
func (s *Store) VerifyMasterKeyWithValidator(
	ctx context.Context,
	masterKey []byte,
	validator MasterKeyCipherValidator,
) error {
	fingerprint, err := s.validatedMasterKeyFingerprint(masterKey)
	if err != nil {
		return err
	}
	tx, err := s.beginMasterKeyLifecycleTx(ctx)
	if err != nil {
		return fmt.Errorf("begin master key verification: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	bound, err := verifyStoredMasterKeyTx(ctx, tx, fingerprint)
	if err != nil {
		return err
	}
	if bound {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit master key verification: %w", err)
		}
		return nil
	}

	if err := s.validateStoredCiphertexts(ctx, tx, validator); err != nil {
		return err
	}
	if err := bindMasterKeyFingerprintTx(ctx, tx, fingerprint, timestamp(s.now())); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit master key verification: %w", err)
	}
	return nil
}

func (s *Store) beginMasterKeyLifecycleTx(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	if _, err := s.txExecContext(ctx, tx,
		`SELECT pg_advisory_xact_lock(?)`, masterKeyLifecycleAdvisoryLock,
	); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("lock master key lifecycle: %w", err)
	}
	return tx, nil
}

func verifyStoredMasterKeyTx(
	ctx context.Context,
	tx *sql.Tx,
	fingerprint [sha256.Size]byte,
) (bool, error) {
	var stored []byte
	if err := tx.QueryRowContext(ctx, `
		SELECT value FROM app_metadata WHERE name = $1
	`, masterKeyFingerprintName).Scan(&stored); errors.Is(err, sql.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("read stored master key fingerprint: %w", err)
	}
	if err := compareMasterKeyFingerprint(stored, fingerprint); err != nil {
		return false, err
	}
	return true, nil
}

func bindMasterKeyFingerprintTx(
	ctx context.Context,
	tx *sql.Tx,
	fingerprint [sha256.Size]byte,
	updatedAt int64,
) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO app_metadata(name, value, updated_at)
		VALUES($1, $2, $3)
		ON CONFLICT(name) DO NOTHING
	`, masterKeyFingerprintName, fingerprint[:], updatedAt); err != nil {
		return fmt.Errorf("initialize master key fingerprint: %w", err)
	}

	var stored []byte
	if err := tx.QueryRowContext(ctx, `
		SELECT value FROM app_metadata WHERE name = $1
	`, masterKeyFingerprintName).Scan(&stored); err != nil {
		return fmt.Errorf("read master key fingerprint: %w", err)
	}
	return compareMasterKeyFingerprint(stored, fingerprint)
}

func (s *Store) validatedMasterKeyFingerprint(masterKey []byte) ([sha256.Size]byte, error) {
	var empty [sha256.Size]byte
	if s == nil || s.db == nil {
		return empty, errors.New("store is unavailable")
	}
	if len(masterKey) != masterKeySize {
		return empty, fmt.Errorf("master key length is %d bytes; want %d", len(masterKey), masterKeySize)
	}
	return fingerprintMasterKey(masterKey), nil
}

func (s *Store) tableExistsTx(ctx context.Context, tx *sql.Tx, table string) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists)
	return exists, err
}

func (s *Store) tableColumnExistsTx(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	exists, err := s.tableExistsTx(ctx, tx, table)
	if err != nil || !exists {
		return false, err
	}
	var hasCol bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM pg_attribute
		WHERE attrelid = to_regclass($1) AND attname = $2 AND NOT attisdropped AND attnum > 0
	)`, table, column).Scan(&hasCol)
	return hasCol, err
}

func (s *Store) resolveExistingColumnTx(ctx context.Context, tx *sql.Tx, table string, candidates ...string) (string, error) {
	for _, col := range candidates {
		exists, err := s.tableColumnExistsTx(ctx, tx, table, col)
		if err != nil {
			return "", err
		}
		if exists {
			return col, nil
		}
	}
	return "", nil
}

func optionalLoginIDArgs(identity domain.Account) []string {
	if loginID := identity.LoginID(); loginID != "" {
		return []string{loginID}
	}
	return nil
}

func (s *Store) validateStoredCiphertexts(ctx context.Context, tx *sql.Tx, validator MasterKeyCipherValidator) error {
	proxyTableExists, err := s.tableExistsTx(ctx, tx, "account_proxy_configs")
	if err != nil {
		return fmt.Errorf("inspect encrypted proxy storage: %w", err)
	}

	var queries []string
	for _, name := range EncryptedRotationTargets {
		spec := encryptedRotationTables[name]
		if spec.startupKind == "" {
			continue
		}
		if strings.HasPrefix(name, "account_proxy_configs:") {
			if !proxyTableExists {
				continue
			}
		} else if name == "device_app_passwords" || name == "apple_app_passwords" || name == "apple_store_sessions:framework" {
			exists, err := s.tableExistsTx(ctx, tx, spec.table)
			if err != nil {
				return err
			}
			if !exists {
				continue
			}
		}
		identity := spec.startupIdentity
		if identity == "" {
			identity = "'', ''"
		}
		from := spec.table + " r"
		if spec.joinsAccount && name != "apple_store_sessions:framework" {
			from += " JOIN accounts a ON a.id=r.account_id"
		}
		queries = append(queries, "SELECT '"+spec.startupKind+"', r."+spec.startupID+
			", r."+spec.cipherColumn+", "+identity+" FROM "+from+
			" WHERE r."+spec.cipherColumn+" <> ''")
	}
	query := strings.Join(queries, " UNION ALL ")
	rows, err := tx.QueryContext(ctx, query+` ORDER BY 1, 2`)
	if err != nil {
		return fmt.Errorf("read encrypted data before binding master key: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var kind string
		var accountID int64
		var ciphertext string
		var identity domain.Account
		if err := rows.Scan(&kind, &accountID, &ciphertext, &identity.Email, &identity.AppleLoginID); err != nil {
			return fmt.Errorf("scan encrypted data before binding master key: %w", err)
		}
		if validator == nil {
			return errors.New("database contains encrypted data; first master key binding requires ciphertext validation")
		}

		var decryptErr error
		switch kind {
		case "apple_app_password":
			if strings.HasPrefix(ciphertext, "app2.") {
				bound, ok := validator.(interface {
					DecryptAppPassword(int64, string) (string, error)
				})
				if !ok {
					return fmt.Errorf("validate stored apple_app_password ciphertext for account %d: validator does not support app2", accountID)
				}
				_, decryptErr = bound.DecryptAppPassword(accountID, ciphertext)
				break
			}
			if strings.HasPrefix(ciphertext, "as1.") || strings.HasPrefix(ciphertext, "as2.") {
				bound, ok := validator.(accountBoundAppleSessionCipherValidator)
				if !ok {
					return fmt.Errorf("validate stored apple_app_password ciphertext for account %d: validator does not support account-bound sessions", accountID)
				}
				_, decryptErr = bound.DecryptAppleSessionForAccount(accountID, identity.Email, appleAppPasswordChannel(identity.AppleLoginID), ciphertext)
				break
			}
			if identity.AppleLoginID == "" {
				bound, ok := validator.(interface {
					DecryptAppPassword(int64, string) (string, error)
				})
				if !ok {
					return fmt.Errorf("validate stored apple_app_password ciphertext for account %d: validator does not support legacy app password", accountID)
				}
				_, decryptErr = bound.DecryptAppPassword(accountID, ciphertext)
				break
			}
			decryptErr = fmt.Errorf("unexpected apple app password envelope")
		case "store_framework":
			switch {
			case strings.HasPrefix(ciphertext, "al1."), strings.HasPrefix(ciphertext, "al2."):
				bound, ok := validator.(autoLoginCipherValidator)
				if !ok {
					return fmt.Errorf("validate stored store framework ciphertext for account %d: validator does not support auto-login credentials", accountID)
				}
				payload, err := bound.DecryptAutoLoginCredentialsV2(accountID, storeFrameworkStateChannel+":"+strings.ToLower(strings.TrimSpace(identity.Email)), ciphertext)
				clear(payload)
				decryptErr = err
			case strings.HasPrefix(ciphertext, "as1."), strings.HasPrefix(ciphertext, "as2."):
				bound, ok := validator.(accountBoundAppleSessionCipherValidator)
				if !ok {
					return fmt.Errorf("validate stored store framework ciphertext for account %d: validator does not support account-bound sessions", accountID)
				}
				_, decryptErr = bound.DecryptAppleSessionForAccount(accountID, strings.ToLower(strings.TrimSpace(identity.Email)), storeFrameworkStateChannel, ciphertext)
			default:
				decryptErr = fmt.Errorf("unexpected store framework envelope")
			}
		case "device_app_password":
			bound, ok := validator.(interface {
				DecryptAppPassword(int64, string) (string, error)
			})
			if !ok {
				return fmt.Errorf("validate stored application password for account %d: validator does not support app2", accountID)
			}
			_, decryptErr = bound.DecryptAppPassword(accountID, ciphertext)
		case "imap":
			if strings.HasPrefix(ciphertext, "ap2.") {
				bound, ok := validator.(accountPasswordCipherValidator)
				if !ok {
					return fmt.Errorf("validate stored imap ciphertext for account %d: validator does not support ap2", accountID)
				}
				_, decryptErr = bound.DecryptAccountPassword(accountID, ciphertext)
			} else {
				_, decryptErr = validator.Decrypt(ciphertext)
			}
		case "proxy_endpoint", "proxy_upstream":
			field := "endpoint"
			if kind == "proxy_upstream" {
				field = "upstream"
			}
			if strings.HasPrefix(ciphertext, "apc2.") {
				bound, ok := validator.(accountProxyCipherValidator)
				if !ok {
					return fmt.Errorf("validate stored %s ciphertext for account %d: validator does not support apc2", kind, accountID)
				}
				_, decryptErr = bound.DecryptAccountProxyValue(accountID, field, ciphertext)
			} else {
				_, decryptErr = validator.Decrypt(ciphertext)
			}
		case "apple", "apple_account":
			channel := "icloud_web"
			if kind == "apple_account" {
				channel = "account_web"
			}
			decryptErr = validateAppleSessionCiphertext(validator, accountID, identity.LoginID(), channel, ciphertext)
		case "alias_credentials":
			credentialValidator, ok := validator.(aliasCredentialCipherValidator)
			if !ok {
				return fmt.Errorf("validate stored alias credentials for alias %d: validator does not support credential bundles", accountID)
			}
			_, decryptErr = credentialValidator.DecryptAliasCredentials(accountID, ciphertext)
		case "pending_alias_api_key":
			if strings.HasPrefix(ciphertext, "ak2.") {
				bound, ok := validator.(pendingAliasAPIKeyV2CipherValidator)
				if !ok {
					return fmt.Errorf("validate stored pending API key for alias %d: validator does not support ak2", accountID)
				}
				_, decryptErr = bound.DecryptPendingAliasAPIKeyV2(accountID, ciphertext)
			} else {
				pendingValidator, ok := validator.(pendingAliasAPIKeyCipherValidator)
				if !ok {
					return fmt.Errorf("validate stored pending API key for alias %d: validator does not support pending alias API keys", accountID)
				}
				_, decryptErr = pendingValidator.DecryptPendingAliasAPIKey(ciphertext)
			}
		default:
			return fmt.Errorf("unknown encrypted data kind %q", kind)
		}
		if decryptErr != nil {
			return fmt.Errorf("validate stored %s ciphertext for account %d before binding master key: %w", kind, accountID, decryptErr)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate encrypted data before binding master key: %w", err)
	}
	return s.validateExtendedStoredCiphertexts(ctx, tx, validator)
}

func (s *Store) validateExtendedStoredCiphertexts(ctx context.Context, tx *sql.Tx, validator MasterKeyCipherValidator) error {
	for _, name := range extendedCiphertextStartupOrder {
		spec := encryptedRotationTables[name]
		candidates := []string{spec.cipherColumn}
		if spec.legacyColumn != "" {
			candidates = append(candidates, spec.legacyColumn)
		}
		col, err := s.resolveExistingColumnTx(ctx, tx, spec.table, candidates...)
		if err != nil {
			if name == "pool_clients:token" {
				return fmt.Errorf("inspect project keys: %w", err)
			}
			return fmt.Errorf("inspect %s storage: %w", spec.table, err)
		}
		if col == "" {
			continue
		}
		query := strings.ReplaceAll(spec.startupSelect, "{cipher}", col)
		order := spec.startupOrder
		if name == "device_generations" {
			generation, err := s.resolveExistingColumnTx(ctx, tx, spec.table, "generation_no", "generation")
			if err != nil {
				return fmt.Errorf("inspect device_generations generation column: %w", err)
			}
			if generation == "" {
				continue
			}
			query = strings.ReplaceAll(query, "{generation}", generation)
			order = strings.ReplaceAll(order, "{generation}", generation)
		}
		query = "SELECT " + query + " FROM " + spec.table + spec.startupFrom +
			" WHERE " + spec.startupWherePrefix + col + " <> ''" + order
		if name == "system_default_proxy_config:endpoint" {
			query = "SELECT " + spec.startupSelect + " FROM " + spec.table +
				" WHERE " + spec.cipherColumn + " <> '' OR upstream_ciphertext <> '' ORDER BY id"
		}
		if err := s.validateCiphertextRows(ctx, tx, query, spec, validator); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) validateCiphertextRows(ctx context.Context, tx *sql.Tx, query string, spec rotationTargetSpec, validator MasterKeyCipherValidator) error {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		if spec.target == "pool_clients:token" {
			return err
		}
		return fmt.Errorf("read encrypted %s before binding master key: %w", spec.table, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := validateExtendedCiphertextRow(spec.target, validator, rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func validateExtendedCiphertextRow(target string, validator MasterKeyCipherValidator, scanner rowScanner) error {
	switch target {
	case "mail_receivers":
		var id int64
		var ct string
		if err := scanner.Scan(&id, &ct); err != nil {
			return err
		}
		if validator == nil {
			return errors.New("database contains encrypted data; first master key binding requires ciphertext validation")
		}
		if bound, ok := validator.(receiverPasswordCipherValidator); ok {
			if _, err := bound.DecryptReceiverPassword(id, ct); err != nil {
				return fmt.Errorf("validate stored mail_receiver ciphertext for receiver %d before binding master key: %w", id, err)
			}
		} else if !strings.HasPrefix(ct, "mrp2.") {
			if _, err := validator.Decrypt(ct); err != nil {
				return fmt.Errorf("validate stored mail_receiver ciphertext for receiver %d before binding master key: %w", id, err)
			}
		}

	case "pool_clients:token":
		bound, ok := validator.(interface {
			DecryptPoolClientToken(string, string) (string, error)
		})
		var id, ct, digest string
		if err := scanner.Scan(&id, &ct, &digest); err != nil {
			return err
		}
		if !ok {
			return errors.New("first master key binding requires project key validation")
		}
		key, err := bound.DecryptPoolClientToken(id, ct)
		if err != nil || poolTokenHash(key) != digest {
			return errors.New("invalid encrypted project key")
		}

	case "pool_clients":
		var id, ct string
		if err := scanner.Scan(&id, &ct); err != nil {
			return err
		}
		if validator == nil {
			return errors.New("database contains encrypted data; first master key binding requires ciphertext validation")
		}
		if bound, ok := validator.(webhookSecretCipherValidator); ok {
			if _, err := bound.DecryptWebhookSecret(id, ct); err != nil {
				return fmt.Errorf("validate stored webhook_secret ciphertext for client %s before binding master key: %w", id, err)
			}
		} else if !strings.HasPrefix(ct, "whs2.") {
			if _, err := validator.Decrypt(ct); err != nil {
				return fmt.Errorf("validate stored webhook_secret ciphertext for client %s before binding master key: %w", id, err)
			}
		}

	case "hme_creation_intents":
		var accountID int64
		var ct string
		if err := scanner.Scan(&accountID, &ct); err != nil {
			return err
		}
		if validator == nil {
			return errors.New("database contains encrypted data; first master key binding requires ciphertext validation")
		}
		if bound, ok := validator.(hmeIntentAPIKeyCipherValidator); ok {
			if _, err := bound.DecryptHMEIntentAPIKey(accountID, ct); err != nil {
				return fmt.Errorf("validate stored hme_creation_intent ciphertext for account %d before binding master key: %w", accountID, err)
			}
		}

	case "account_auto_login_configs":
		var accountID int64
		var identity domain.Account
		var ct string
		if err := scanner.Scan(&accountID, &identity.Email, &identity.AppleLoginID, &ct); err != nil {
			return err
		}
		if validator == nil {
			return errors.New("database contains encrypted data; first master key binding requires ciphertext validation")
		}
		if bound, ok := validator.(autoLoginCipherValidator); ok {
			payload, decErr := bound.DecryptAutoLoginCredentialsV2(accountID, identity.LoginID(), ct)
			clear(payload)
			if decErr != nil {
				return fmt.Errorf("validate stored auto_login ciphertext for account %d before binding master key: %w", accountID, decErr)
			}
		}

	case "apple_family_invitations":
		var id, emailHash, ct string
		var organizerID, targetID, ownerAdminID int64
		if err := scanner.Scan(&id, &organizerID, &targetID, &ownerAdminID, &emailHash, &ct); err != nil {
			return err
		}
		if validator == nil {
			return errors.New("database contains encrypted data; first master key binding requires ciphertext validation")
		}
		if bound, ok := validator.(familyInviteCipherValidator); ok {
			if _, err := bound.DecryptFamilyInviteCodeV2(id, organizerID, targetID, ownerAdminID, emailHash, ct); err != nil {
				return fmt.Errorf("validate stored family_invitation ciphertext for %s before binding master key: %w", id, err)
			}
		}

	case "apple_native_devices":
		var accountID int64
		var identity domain.Account
		var ct string
		if err := scanner.Scan(&accountID, &identity.Email, &identity.AppleLoginID, &ct); err != nil {
			return err
		}
		if validator == nil {
			return errors.New("database contains encrypted data; first master key binding requires ciphertext validation")
		}
		bound, ok := validator.(nativeDeviceCipherValidator)
		if !ok {
			return fmt.Errorf("validate stored apple_native_devices ciphertext for account %d: validator does not support native devices", accountID)
		}
		if _, err := bound.DecryptNativeDevice(accountID, ct, optionalLoginIDArgs(identity)...); err != nil {
			return fmt.Errorf("validate stored apple_native_devices ciphertext for account %d before binding master key: %w", accountID, err)
		}

	case "apple_native_sessions":
		var accountID int64
		var identity domain.Account
		var ct string
		if err := scanner.Scan(&accountID, &identity.Email, &identity.AppleLoginID, &ct); err != nil {
			return err
		}
		if validator == nil {
			return errors.New("database contains encrypted data; first master key binding requires ciphertext validation")
		}
		bound, ok := validator.(nativeSessionCipherValidator)
		if !ok {
			return fmt.Errorf("validate stored apple_native_sessions ciphertext for account %d: validator does not support native sessions", accountID)
		}
		loginArgs := optionalLoginIDArgs(identity)
		if _, sessErr := bound.DecryptNativeSession(accountID, ct, loginArgs...); sessErr != nil {
			if _, cpErr := bound.DecryptNativeCheckpoint(accountID, ct, loginArgs...); cpErr != nil {
				return fmt.Errorf("validate stored apple_native_sessions ciphertext for account %d before binding master key: %w", accountID, sessErr)
			}
		}

	case "apple_aps_devices":
		var accountID int64
		var ct string
		if err := scanner.Scan(&accountID, &ct); err != nil {
			return err
		}
		if validator == nil {
			return errors.New("database contains encrypted data; first master key binding requires ciphertext validation")
		}
		bound, ok := validator.(appleAPSCipherValidator)
		if !ok {
			return fmt.Errorf("validate stored apple_aps_devices ciphertext for account %d: validator does not support Apple APS", accountID)
		}
		if _, err := bound.DecryptAppleAPS(accountID, ct); err != nil {
			return fmt.Errorf("validate stored apple_aps_devices ciphertext for account %d before binding master key: %w", accountID, err)
		}

	case "apple_store_sessions":
		var accountID int64
		var identity domain.Account
		var ct string
		if err := scanner.Scan(&accountID, &identity.Email, &identity.AppleLoginID, &ct); err != nil {
			return err
		}
		if validator == nil {
			return errors.New("database contains encrypted data; first master key binding requires ciphertext validation")
		}
		bound, ok := validator.(appleStoreSessionCipherValidator)
		if !ok {
			return fmt.Errorf("validate stored apple_store_sessions ciphertext for account %d: validator does not support Apple Store sessions", accountID)
		}
		if _, err := bound.DecryptAppleStoreSession(accountID, ct, optionalLoginIDArgs(identity)...); err != nil {
			return fmt.Errorf("validate stored apple_store_sessions ciphertext for account %d before binding master key: %w", accountID, err)
		}

	case "device_generations":
		var accountID, generation int64
		var identity domain.Account
		var ct string
		if err := scanner.Scan(&accountID, &generation, &identity.Email, &identity.AppleLoginID, &ct); err != nil {
			return err
		}
		if validator == nil {
			return errors.New("database contains encrypted data; first master key binding requires ciphertext validation")
		}
		bound, ok := validator.(deviceGenerationCipherValidator)
		if !ok {
			return fmt.Errorf("validate stored device_generations ciphertext for account %d generation %d: validator does not support device generations", accountID, generation)
		}
		payload, err := bound.DecryptDeviceGeneration(accountID, generation, ct, optionalLoginIDArgs(identity)...)
		clear(payload)
		if err != nil {
			return fmt.Errorf("validate stored device_generations ciphertext for account %d generation %d before binding master key: %w", accountID, generation, err)
		}

	case "system_default_proxy_config:endpoint":
		var endpointCT, upstreamCT string
		if err := scanner.Scan(&endpointCT, &upstreamCT); err != nil {
			return err
		}
		if validator == nil {
			return errors.New("database contains encrypted data; first master key binding requires ciphertext validation")
		}
		for _, item := range []struct {
			field string
			ct    string
		}{
			{field: "endpoint", ct: endpointCT},
			{field: "upstream", ct: upstreamCT},
		} {
			if item.ct == "" {
				continue
			}
			if strings.HasPrefix(item.ct, "spc2.") {
				bound, ok := validator.(systemProxyCipherValidator)
				if !ok {
					return fmt.Errorf("validate stored system_default_proxy_config %s ciphertext: validator does not support spc2", item.field)
				}
				if _, err := bound.DecryptSystemProxyValue(item.field, item.ct); err != nil {
					return fmt.Errorf("validate stored system_default_proxy_config %s ciphertext before binding master key: %w", item.field, err)
				}
			} else if _, err := validator.Decrypt(item.ct); err != nil {
				return fmt.Errorf("validate stored system_default_proxy_config %s ciphertext before binding master key: %w", item.field, err)
			}
		}

	}
	return nil
}

func validateAppleSessionCiphertext(validator interface {
	DecryptAppleSession(string) (string, error)
}, accountID int64, loginID, channel, ciphertext string) error {
	if strings.HasPrefix(ciphertext, "as2.") || strings.HasPrefix(ciphertext, "as3.") {
		bound, ok := validator.(accountBoundAppleSessionCipherValidator)
		if !ok {
			return errors.New("account-bound Apple session cipher is unavailable")
		}
		_, err := bound.DecryptAppleSessionForAccount(accountID, loginID, channel, ciphertext)
		return err
	}
	_, err := validator.DecryptAppleSession(ciphertext)
	return err
}

func compareMasterKeyFingerprint(stored []byte, expected [sha256.Size]byte) error {
	if len(stored) != sha256.Size {
		return fmt.Errorf("stored master key fingerprint has invalid length %d", len(stored))
	}
	if subtle.ConstantTimeCompare(stored, expected[:]) != 1 {
		return ErrMasterKeyMismatch
	}
	return nil
}

func fingerprintMasterKey(masterKey []byte) [sha256.Size]byte {
	hasher := sha256.New()
	_, _ = hasher.Write([]byte(masterKeyFingerprintDomain))
	_, _ = hasher.Write([]byte{0})
	_, _ = hasher.Write(masterKey)

	var fingerprint [sha256.Size]byte
	copy(fingerprint[:], hasher.Sum(nil))
	return fingerprint
}
