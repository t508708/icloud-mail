package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
)

const (
	hmeCreationIntentLease       = 5 * time.Minute
	hmeCreationIntentOrphanGrace = 10 * time.Minute
)

// HMECreationIntent occupies capacity before any remote creation. Credentials
// stay encrypted here until the same transaction moves them to a real alias.
type HMECreationIntent struct {
	OwnerID                                                 string
	ID, LeaseToken, Channel, Address, RemoteID, Label, Note string
	AccountID                                               int64
	APIKeyHash                                              []byte
	APIKeyPrefix, APIKeyCiphertext                          string
	RemoteStarted                                           bool
	LeaseUntil, CreatedAt                                   time.Time
}

type hmeCreationIntentContextKey struct{}
type hmeCreationIntentReference struct{ id, token string }

func WithHMECreationIntent(ctx context.Context, id, token string) context.Context {
	return context.WithValue(ctx, hmeCreationIntentContextKey{}, hmeCreationIntentReference{id, token})
}

func (s *Store) migrateHMECreationIntents(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS hme_creation_intents (
		id TEXT PRIMARY KEY, account_id BIGINT NOT NULL UNIQUE REFERENCES accounts(id) ON DELETE CASCADE,
		identity_key TEXT NOT NULL, channel TEXT NOT NULL, address TEXT NOT NULL DEFAULT '',
		remote_id TEXT NOT NULL DEFAULT '', label TEXT NOT NULL, note TEXT NOT NULL,
		api_key_hash BYTEA NOT NULL, api_key_prefix TEXT NOT NULL, api_key_ciphertext TEXT NOT NULL,
		remote_started BOOLEAN NOT NULL DEFAULT FALSE, lease_token TEXT NOT NULL,
		lease_until BIGINT NOT NULL, created_at BIGINT NOT NULL)`)
	if err != nil {
		return err
	}
	_, err = s.txExecContext(ctx, tx, `ALTER TABLE hme_creation_intents ADD COLUMN IF NOT EXISTS owner_id TEXT NOT NULL DEFAULT ''`)
	if err != nil {
		return err
	}
	_, err = s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS runtime_instances (
		instance_id TEXT PRIMARY KEY, started_at TIMESTAMPTZ NOT NULL,
		heartbeat_at TIMESTAMPTZ NOT NULL, stopped_at TIMESTAMPTZ)`)
	return err
}

const hmeCreationIntentColumns = `id,account_id,channel,address,remote_id,label,note,api_key_hash,api_key_prefix,api_key_ciphertext,remote_started,lease_token,lease_until,created_at,owner_id`

func scanHMECreationIntent(row rowScanner) (HMECreationIntent, error) {
	var intent HMECreationIntent
	var until, created int64
	if err := row.Scan(&intent.ID, &intent.AccountID, &intent.Channel, &intent.Address, &intent.RemoteID,
		&intent.Label, &intent.Note, &intent.APIKeyHash, &intent.APIKeyPrefix, &intent.APIKeyCiphertext,
		&intent.RemoteStarted, &intent.LeaseToken, &until, &created, &intent.OwnerID); err != nil {
		if err == sql.ErrNoRows {
			return HMECreationIntent{}, ErrNotFound
		}
		return HMECreationIntent{}, err
	}
	intent.LeaseUntil, intent.CreatedAt = timeFromTimestamp(until), timeFromTimestamp(created)
	return intent, nil
}

func (s *Store) GetHMECreationIntent(ctx context.Context, accountID int64) (HMECreationIntent, error) {
	return scanHMECreationIntent(s.queryRowContext(ctx, `SELECT `+hmeCreationIntentColumns+` FROM hme_creation_intents WHERE account_id=?`, accountID))
}

func hmeIntentIdentity(account domain.Account) string {
	return strings.Join([]string{domain.NormalizeEmail(account.Email), account.LoginID(), account.IMAPUsername,
		domain.NormalizeMailboxType(account.MailboxType)}, "\n")
}

func newHMECreationIntentToken() (string, error) {
	var value [24]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func (s *Store) ReserveHMECreationIntent(ctx context.Context, account domain.Account, proposed HMECreationIntent) (HMECreationIntent, bool, error) {
	if proposed.AccountID != account.ID || account.ID < 1 || proposed.Label == "" || proposed.APIKeyCiphertext == "" ||
		len(proposed.APIKeyHash) == 0 || proposed.APIKeyPrefix == "" || (proposed.Channel != "auto" && !validAliasCreationChannel(proposed.Channel)) {
		return HMECreationIntent{}, false, fmt.Errorf("incomplete HME creation intent")
	}
	token, err := newHMECreationIntentToken()
	if err != nil {
		return HMECreationIntent{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return HMECreationIntent{}, false, err
	}
	defer tx.Rollback()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, account.ID); err != nil {
		return HMECreationIntent{}, false, err
	}
	current, err := scanAccount(s.txQueryRowContext(ctx, tx, `SELECT `+accountColumns+accountJoins+` WHERE a.id=?`, account.ID))
	if err != nil {
		return HMECreationIntent{}, false, err
	}
	if !current.Enabled {
		return HMECreationIntent{}, false, ErrAccountDisabled
	}
	if domain.NormalizeMailboxType(current.MailboxType) != domain.MailboxTypeICloud {
		return HMECreationIntent{}, false, ErrICloudMailboxRequired
	}
	if hmeIntentIdentity(current) != hmeIntentIdentity(account) {
		return HMECreationIntent{}, false, ErrNativeAccountChanged
	}
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, proposed.APIKeyCiphertext); err != nil {
		return HMECreationIntent{}, false, err
	}
	// Another writer may have filled the account since the scheduler claimed it.
	if domain.ScheduledCreationChannel(ctx) != "" {
		if err := s.requireAutoCreationCapacity(ctx, tx, account.ID); err != nil {
			return HMECreationIntent{}, false, err
		}
	}
	now := s.now().UTC()
	intent, readErr := scanHMECreationIntent(s.txQueryRowContext(ctx, tx, `SELECT `+hmeCreationIntentColumns+` FROM hme_creation_intents WHERE account_id=? FOR UPDATE`, account.ID))
	resumed := readErr == nil
	if resumed {
		var identity string
		if err := s.txQueryRowContext(ctx, tx, `SELECT identity_key FROM hme_creation_intents WHERE id=?`, intent.ID).Scan(&identity); err != nil {
			return HMECreationIntent{}, false, err
		}
		if identity != hmeIntentIdentity(current) {
			return HMECreationIntent{}, false, ErrNativeAccountChanged
		}
		unstarted := !intent.RemoteStarted && strings.TrimSpace(intent.Address) == "" && strings.TrimSpace(intent.RemoteID) == ""
		if intent.LeaseUntil.After(now) {
			if intent.OwnerID == "" || intent.OwnerID == s.runtimeInstanceID {
				return intent, false, ErrAliasConfirmationPending
			}
			var stopped, stale bool
			err := s.txQueryRowContext(ctx, tx, `SELECT stopped_at IS NOT NULL, heartbeat_at < statement_timestamp() - interval '45 seconds'
				FROM runtime_instances WHERE instance_id = ?`, intent.OwnerID).Scan(&stopped, &stale)
			if err == sql.ErrNoRows {
				stale = intent.CreatedAt.Before(now.Add(-45 * time.Second))
			} else if err != nil {
				return intent, false, fmt.Errorf("read HME intent owner: %w", err)
			}
			// A database outage can interrupt heartbeats while Apple is still processing a request.
			if !stopped && !(unstarted && stale) {
				return intent, false, ErrAliasConfirmationPending
			}
		}
		if unstarted {
			if _, err := s.txExecContext(ctx, tx, `DELETE FROM hme_creation_intents WHERE id=? AND account_id=?`, intent.ID, account.ID); err != nil {
				return HMECreationIntent{}, false, err
			}
			resumed = false
			readErr = ErrNotFound
		}
	}
	if resumed {
		intent.OwnerID = s.runtimeInstanceID
		intent.LeaseToken, intent.LeaseUntil = token, now.Add(hmeCreationIntentLease)
		if _, err := s.txExecContext(ctx, tx, `UPDATE hme_creation_intents SET owner_id=?,lease_token=?,lease_until=? WHERE id=?`, intent.OwnerID, token, timestamp(intent.LeaseUntil), intent.ID); err != nil {
			return HMECreationIntent{}, false, err
		}
	} else {
		if readErr != ErrNotFound {
			return HMECreationIntent{}, false, readErr
		}
		if err := s.requireEnabledAliasCapacity(ctx, tx, account.ID); err != nil {
			return HMECreationIntent{}, false, err
		}
		intent = proposed
		intent.OwnerID = s.runtimeInstanceID
		intent.ID, intent.LeaseToken, intent.LeaseUntil, intent.CreatedAt = token, token, now.Add(hmeCreationIntentLease), now
		if _, err := s.txExecContext(ctx, tx, `INSERT INTO hme_creation_intents (`+hmeCreationIntentColumns+`,identity_key) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			intent.ID, account.ID, intent.Channel, intent.Address, intent.RemoteID, intent.Label, intent.Note, intent.APIKeyHash,
			intent.APIKeyPrefix, intent.APIKeyCiphertext, intent.RemoteStarted, intent.LeaseToken, timestamp(intent.LeaseUntil), timestamp(now), intent.OwnerID, hmeIntentIdentity(account)); err != nil {
			return HMECreationIntent{}, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return HMECreationIntent{}, false, err
	}
	return intent, resumed, nil
}

func (s *Store) SetHMECreationIntentChannel(ctx context.Context, intent HMECreationIntent, channel string) error {
	if !validAliasCreationChannel(channel) || (intent.Channel == domain.ReceiveModeNative) != (channel == domain.ReceiveModeNative) {
		return ErrAliasConfirmationPending
	}
	result, err := s.execContext(ctx, `UPDATE hme_creation_intents SET channel=? WHERE id=? AND account_id=? AND lease_token=? AND lease_until>?`,
		channel, intent.ID, intent.AccountID, intent.LeaseToken, timestamp(s.now()))
	if err != nil {
		return err
	}
	if err := requireAffected(result, "HME creation intent channel"); err != nil {
		return ErrAliasConfirmationPending
	}
	return nil
}

func (s *Store) CheckpointHMECreationIntent(ctx context.Context, intent HMECreationIntent, address, remoteID string, started bool) error {
	address = domain.NormalizeEmail(address)
	if address == "" {
		result, err := s.execContext(ctx, `UPDATE hme_creation_intents SET address=?,remote_id=?,remote_started=?
			WHERE id=? AND account_id=? AND lease_token=? AND lease_until>? AND (address='' OR address=?)`,
			address, remoteID, started, intent.ID, intent.AccountID, intent.LeaseToken, timestamp(s.now()), address)
		if err != nil {
			return err
		}
		if err := requireAffected(result, "HME creation intent"); err != nil {
			return ErrAliasConfirmationPending
		}
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, intent.AccountID); err != nil {
		return err
	}
	result, err := s.txExecContext(ctx, tx, `UPDATE hme_creation_intents SET address=?,remote_id=?,remote_started=?
		WHERE id=? AND account_id=? AND lease_token=? AND lease_until>? AND (address='' OR address=?)
		  AND NOT EXISTS (
			SELECT 1 FROM aliases al
			WHERE al.account_id = hme_creation_intents.account_id
			  AND al.address = ?
			  AND al.api_key_hash <> hme_creation_intents.api_key_hash
		  )`,
		address, remoteID, started, intent.ID, intent.AccountID, intent.LeaseToken, timestamp(s.now()), address, address)
	if err != nil {
		return err
	}
	if err := requireAffected(result, "HME creation intent"); err != nil {
		if len(intent.APIKeyHash) > 0 {
			var enabled bool
			var existingHash []byte
			scanErr := s.txQueryRowContext(ctx, tx,
				`SELECT enabled, api_key_hash FROM aliases WHERE account_id = ? AND address = ?`,
				intent.AccountID, address,
			).Scan(&enabled, &existingHash)
			if scanErr == nil && enabled && bytes.Equal(existingHash, intent.APIKeyHash) {
				return nil
			}
		}
		return ErrAliasConfirmationPending
	}
	return tx.Commit()
}

// ConfirmHMECreationIntentFromDirectory materializes or confirms an HME
// creation intent after a verified Apple directory reports the exact active
// address and forwarding target.
func (s *Store) ConfirmHMECreationIntentFromDirectory(ctx context.Context, account domain.Account, intentID, address, label string) (domain.Alias, error) {
	intentID = strings.TrimSpace(intentID)
	address = domain.NormalizeEmail(address)
	if account.ID < 1 || intentID == "" {
		return domain.Alias{}, fmt.Errorf("confirm HME creation intent from directory: account ID and intent ID are required")
	}
	parsed, parseErr := mail.ParseAddress(address)
	if address == "" || parseErr != nil || parsed.Name != "" || domain.NormalizeEmail(parsed.Address) != address {
		return domain.Alias{}, fmt.Errorf("confirm HME creation intent from directory: invalid address")
	}

	now := s.now().UTC()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return domain.Alias{}, fmt.Errorf("begin HME creation intent directory confirmation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	accountVersion, err := s.lockAccountVersionForUpdate(ctx, tx, account.ID)
	if err != nil {
		return domain.Alias{}, err
	}
	current, err := scanAccount(s.txQueryRowContext(ctx, tx, `SELECT `+accountColumns+accountJoins+` WHERE a.id=?`, account.ID))
	if err != nil {
		return domain.Alias{}, err
	}
	if !current.Enabled {
		return domain.Alias{}, ErrAccountDisabled
	}
	if domain.NormalizeMailboxType(current.MailboxType) != domain.MailboxTypeICloud {
		return domain.Alias{}, ErrICloudMailboxRequired
	}
	if hmeIntentIdentity(current) != hmeIntentIdentity(account) {
		return domain.Alias{}, ErrNativeAccountChanged
	}

	var intent HMECreationIntent
	var until, created int64
	var identity string
	if err := s.txQueryRowContext(ctx, tx,
		`SELECT `+hmeCreationIntentColumns+`, identity_key FROM hme_creation_intents WHERE id = ? AND account_id = ? FOR UPDATE`,
		intentID, account.ID,
	).Scan(
		&intent.ID, &intent.AccountID, &intent.Channel, &intent.Address, &intent.RemoteID,
		&intent.Label, &intent.Note, &intent.APIKeyHash, &intent.APIKeyPrefix, &intent.APIKeyCiphertext,
		&intent.RemoteStarted, &intent.LeaseToken, &until, &created, &intent.OwnerID,
		&identity,
	); err != nil {
		if err == sql.ErrNoRows {
			return domain.Alias{}, ErrNotFound
		}
		return domain.Alias{}, err
	}
	intent.LeaseUntil, intent.CreatedAt = timeFromTimestamp(until), timeFromTimestamp(created)
	if identity != hmeIntentIdentity(current) {
		return domain.Alias{}, ErrNativeAccountChanged
	}
	if strings.TrimSpace(intent.Address) != "" && domain.NormalizeEmail(intent.Address) != address {
		return domain.Alias{}, ErrAliasConfirmationPending
	}
	unstarted := !intent.RemoteStarted && strings.TrimSpace(intent.Address) == "" && strings.TrimSpace(intent.RemoteID) == ""
	if intent.LeaseUntil.After(now) && intent.OwnerID != "" && intent.OwnerID != s.runtimeInstanceID {
		var stopped, stale bool
		ownerErr := s.txQueryRowContext(ctx, tx,
			`SELECT stopped_at IS NOT NULL, heartbeat_at < statement_timestamp() - interval '45 seconds' FROM runtime_instances WHERE instance_id = ?`,
			intent.OwnerID,
		).Scan(&stopped, &stale)
		if ownerErr == sql.ErrNoRows {
			stale = intent.CreatedAt.Before(now.Add(-45 * time.Second))
		} else if ownerErr != nil {
			return domain.Alias{}, fmt.Errorf("read HME intent owner: %w", ownerErr)
		}
		if !stopped && !(unstarted && stale) {
			return domain.Alias{}, ErrAliasConfirmationPending
		}
	}
	if len(intent.APIKeyHash) == 0 || intent.APIKeyPrefix == "" || strings.TrimSpace(intent.APIKeyCiphertext) == "" {
		return domain.Alias{}, ErrAliasConfirmationPending
	}
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, intent.APIKeyCiphertext); err != nil {
		return domain.Alias{}, err
	}
	if s.rowCipher != nil {
		plain, decErr := s.rowCipher.DecryptHMEIntentAPIKey(account.ID, intent.APIKeyCiphertext)
		if decErr != nil || !bytes.Equal(secure.HashToken(plain), intent.APIKeyHash) {
			return domain.Alias{}, ErrAliasConfirmationPending
		}
	}

	var existingID, ownerID int64
	var existingEnabled bool
	var existingMarker string
	var existingHash []byte
	findErr := s.txQueryRowContext(ctx, tx,
		`SELECT id, account_id, enabled, last_sync_error, api_key_hash FROM aliases WHERE address = ? FOR UPDATE`,
		address,
	).Scan(&existingID, &ownerID, &existingEnabled, &existingMarker, &existingHash)
	if findErr != nil && findErr != sql.ErrNoRows {
		return domain.Alias{}, findErr
	}

	if findErr == nil {
		// Branch 1: address belongs to another account.
		if ownerID != account.ID {
			return domain.Alias{}, ErrAliasOwnershipConflict
		}
		// Branch 2: already owned and enabled by this account.
		if existingEnabled {
			if !bytes.Equal(existingHash, intent.APIKeyHash) {
				return domain.Alias{}, ErrAliasConfirmationPending
			}
			if _, err := s.txExecContext(ctx, tx, `DELETE FROM hme_creation_intents WHERE id = ? AND account_id = ?`, intent.ID, account.ID); err != nil {
				return domain.Alias{}, err
			}
			alias, err := scanAlias(s.txQueryRowContext(ctx, tx, `SELECT `+aliasColumns+aliasJoins+` WHERE al.id = ?`, existingID))
			if err != nil {
				return domain.Alias{}, err
			}
			if err := tx.Commit(); err != nil {
				return domain.Alias{}, err
			}
			return alias, nil
		}
		// Branch 3: disabled provisional draft in PENDING or TIMEOUT state.
		if existingMarker == domain.AppleAliasConfirmationPending || existingMarker == domain.AppleAliasConfirmationTimeout {
			if !bytes.Equal(existingHash, intent.APIKeyHash) {
				return domain.Alias{}, ErrAliasConfirmationPending
			}
			var otherOccupancy int
			if err := s.txQueryRowContext(ctx, tx, `SELECT
				(SELECT COUNT(*) FROM aliases WHERE account_id=? AND id<>? AND (enabled=TRUE OR (enabled=FALSE AND last_sync_error=?))) +
				(SELECT COUNT(*) FROM hme_creation_intents WHERE account_id=? AND id<>?)`,
				account.ID, existingID, domain.AppleAliasConfirmationPending, account.ID, intent.ID,
			).Scan(&otherOccupancy); err != nil {
				return domain.Alias{}, fmt.Errorf("count alias occupancy excluding confirmed intent: %w", err)
			}
			if otherOccupancy >= domain.MaxEnabledAliasesPerAccount {
				return domain.Alias{}, ErrAliasLimit
			}
			result, err := s.txExecContext(ctx, tx, `UPDATE aliases SET enabled = TRUE,
				last_sync_status = ?, last_sync_error = '', last_synced_at = NULL, updated_at = ?
				WHERE id = ? AND account_id = ? AND enabled = FALSE AND last_sync_error = ?`,
				domain.SyncStatusPending, timestamp(now), existingID, account.ID, existingMarker)
			if err != nil {
				return domain.Alias{}, fmt.Errorf("enable alias from HME creation intent: %w", err)
			}
			if err := requireAffected(result, "pending alias"); err != nil {
				return domain.Alias{}, err
			}
			if _, err := s.txExecContext(ctx, tx, `DELETE FROM apple_alias_candidate_reviews WHERE alias_id = ?`, existingID); err != nil {
				return domain.Alias{}, err
			}
			if _, err := s.txExecContext(ctx, tx, `DELETE FROM hme_creation_intents WHERE id = ? AND account_id = ?`, intent.ID, account.ID); err != nil {
				return domain.Alias{}, err
			}
			if _, err := s.bumpAccountVersionTx(ctx, tx, account.ID, accountVersion); err != nil {
				return domain.Alias{}, err
			}
			if err := s.autoEnrollAliasTx(ctx, tx, account.ID, existingID, true); err != nil {
				return domain.Alias{}, err
			}
			alias, err := scanAlias(s.txQueryRowContext(ctx, tx, `SELECT `+aliasColumns+aliasJoins+` WHERE al.id = ?`, existingID))
			if err != nil {
				return domain.Alias{}, err
			}
			if err := s.recordAliasCreationEventTx(ctx, tx, alias); err != nil {
				return domain.Alias{}, err
			}
			if err := tx.Commit(); err != nil {
				return domain.Alias{}, err
			}
			s.markPoolEnrollDirty()
			s.PublishOperationalEvent("alias_create", "info", account.ID, now)
			return alias, nil
		}
		// Branch 4: manually disabled or other non-provisional state; never auto-enable or drop intent.
		return domain.Alias{}, ErrAliasConfirmationPending
	}

	// Branch 5: address does not yet exist locally; insert and materialize credentials.
	var otherOccupancy int
	if err := s.txQueryRowContext(ctx, tx, `SELECT
		(SELECT COUNT(*) FROM aliases WHERE account_id=? AND (enabled=TRUE OR (enabled=FALSE AND last_sync_error=?))) +
		(SELECT COUNT(*) FROM hme_creation_intents WHERE account_id=? AND id<>?)`,
		account.ID, domain.AppleAliasConfirmationPending, account.ID, intent.ID,
	).Scan(&otherOccupancy); err != nil {
		return domain.Alias{}, fmt.Errorf("count alias occupancy excluding intent: %w", err)
	}
	if otherOccupancy >= domain.MaxEnabledAliasesPerAccount {
		return domain.Alias{}, ErrAliasLimit
	}
	resolvedLabel := strings.TrimSpace(sanitizePostgresText(label))
	if resolvedLabel == "" {
		resolvedLabel = strings.TrimSpace(sanitizePostgresText(intent.Label))
	}
	if resolvedLabel == "" {
		if at := strings.IndexByte(address, '@'); at > 0 {
			resolvedLabel = address[:at]
		} else {
			resolvedLabel = address
		}
	}
	credentialMode := domain.AliasCredentialModeLegacy
	if s.credentialReuseFactory != nil {
		credentialMode = domain.AliasCredentialModeV2
	}
	var aliasID int64
	err = s.txQueryRowContext(ctx, tx, `
		INSERT INTO aliases(
			account_id, address, label, api_key_hash, api_key_prefix, credential_mode, enabled,
			last_sync_status, last_sync_error, last_synced_at,
			last_accessed_at, created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, TRUE, ?, '', NULL, NULL, ?, ?)
		ON CONFLICT (address) DO NOTHING
		RETURNING id`,
		account.ID,
		address,
		resolvedLabel,
		intent.APIKeyHash,
		strings.TrimSpace(sanitizePostgresText(intent.APIKeyPrefix)),
		credentialMode,
		domain.SyncStatusPending,
		timestamp(now),
		timestamp(now),
	).Scan(&aliasID)
	if err == sql.ErrNoRows {
		return domain.Alias{}, ErrAliasOwnershipConflict
	}
	if err != nil {
		return domain.Alias{}, fmt.Errorf("insert alias from HME creation intent: %w", err)
	}
	if validAliasCreationChannel(intent.Channel) {
		remoteID := intent.RemoteID
		if len(remoteID) > 1024 {
			remoteID = remoteID[:1024]
		}
		if _, err := s.txExecContext(ctx, tx,
			`INSERT INTO apple_alias_creation_candidates(alias_id, channel, remote_id) VALUES (?, ?, ?) ON CONFLICT(alias_id) DO NOTHING`,
			aliasID, intent.Channel, remoteID,
		); err != nil {
			return domain.Alias{}, fmt.Errorf("save alias provenance from HME creation intent: %w", err)
		}
	}
	rawPendingInput := intent.APIKeyCiphertext
	apiKeyCiphertext, rewrapErr := s.rewrapIntentToPendingAliasAPIKey(account.ID, aliasID, rawPendingInput)
	if rewrapErr != nil {
		return domain.Alias{}, fmt.Errorf("rewrap pending automatic alias key: %w", rewrapErr)
	}
	if s.credentialReuseFactory != nil {
		err = s.installAliasCredentialMaterialTx(
			ctx, tx, aliasID, 1, true, s.credentialReuseFactory,
			apiKeyCiphertext, intent.APIKeyHash,
		)
		if err != nil && rawPendingInput != apiKeyCiphertext && strings.HasPrefix(rawPendingInput, "ak1.") {
			err = s.installAliasCredentialMaterialTx(
				ctx, tx, aliasID, 1, true, s.credentialReuseFactory,
				rawPendingInput, intent.APIKeyHash,
			)
		}
		if err != nil {
			return domain.Alias{}, fmt.Errorf("create automatic alias credentials: %w", err)
		}
	}
	if _, err := s.txExecContext(ctx, tx, `
		INSERT INTO pending_alias_api_keys(alias_id, api_key_ciphertext, created_at)
		VALUES(?, ?, ?)`, aliasID, apiKeyCiphertext, timestamp(now)); err != nil {
		return domain.Alias{}, fmt.Errorf("save pending automatic alias key: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM hme_creation_intents WHERE id = ? AND account_id = ?`, intent.ID, account.ID); err != nil {
		return domain.Alias{}, err
	}
	if _, err := s.bumpAccountVersionTx(ctx, tx, account.ID, accountVersion); err != nil {
		return domain.Alias{}, err
	}
	if err := s.autoEnrollAliasTx(ctx, tx, account.ID, aliasID, false); err != nil {
		return domain.Alias{}, err
	}
	alias, err := scanAlias(s.txQueryRowContext(ctx, tx, `SELECT `+aliasColumns+aliasJoins+` WHERE al.id = ?`, aliasID))
	if err != nil {
		return domain.Alias{}, err
	}
	if err := s.recordAliasCreationEventTx(ctx, tx, alias); err != nil {
		return domain.Alias{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Alias{}, err
	}
	s.markPoolEnrollDirty()
	s.PublishOperationalEvent("alias_create", "info", account.ID, now)
	return alias, nil
}

// ReleaseHMECreationIntent is used only when the caller has a definite remote
// rejection or has not started the remote request.
func (s *Store) ReleaseHMECreationIntent(ctx context.Context, intent HMECreationIntent) error {
	result, err := s.execContext(ctx, `DELETE FROM hme_creation_intents WHERE id=? AND account_id=? AND lease_token=? AND lease_until>?`,
		intent.ID, intent.AccountID, intent.LeaseToken, timestamp(s.now()))
	if err != nil {
		return err
	}
	if err := requireAffected(result, "HME creation intent"); err != nil {
		return ErrAliasConfirmationPending
	}
	return nil
}

// DeleteHMECreationIntent deletes an unaddressed orphan creation intent once
// authoritative directory verification confirms no remote alias was created.
func (s *Store) DeleteHMECreationIntent(ctx context.Context, intent HMECreationIntent) error {
	now := s.now()
	result, err := s.execContext(ctx, `DELETE FROM hme_creation_intents WHERE id=? AND account_id=? AND lease_token=?
		AND (owner_id=? OR lease_until<=?) AND btrim(address)='' AND (btrim(remote_id)='' OR created_at<=?)`,
		intent.ID, intent.AccountID, intent.LeaseToken, s.runtimeInstanceID, timestamp(now), timestamp(now.Add(-hmeCreationIntentOrphanGrace)))
	if err != nil {
		return err
	}
	if requireAffected(result, "orphan creation intent") != nil {
		return ErrAliasConfirmationPending
	}
	return nil
}

func (s *Store) consumeHMECreationIntentTx(ctx context.Context, tx *sql.Tx, alias domain.Alias, existing bool) (string, error) {
	ref, ok := ctx.Value(hmeCreationIntentContextKey{}).(hmeCreationIntentReference)
	if !ok {
		return "", nil
	}
	intent, err := scanHMECreationIntent(s.txQueryRowContext(ctx, tx, `SELECT `+hmeCreationIntentColumns+` FROM hme_creation_intents WHERE id=? AND account_id=? FOR UPDATE`, ref.id, alias.AccountID))
	if err == ErrNotFound && existing {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if intent.LeaseToken != ref.token || !intent.LeaseUntil.After(s.now()) ||
		(domain.NormalizeEmail(intent.Address) != alias.Address && !(existing && strings.TrimSpace(intent.Address) == "")) ||
		!bytes.Equal(intent.APIKeyHash, alias.APIKeyHash) || intent.APIKeyPrefix != alias.APIKeyPrefix || strings.TrimSpace(intent.APIKeyCiphertext) == "" {
		return "", ErrAliasConfirmationPending
	}
	if s.rowCipher != nil {
		plain, decErr := s.rowCipher.DecryptHMEIntentAPIKey(alias.AccountID, intent.APIKeyCiphertext)
		if decErr != nil || !bytes.Equal(secure.HashToken(plain), alias.APIKeyHash) {
			return "", ErrAliasConfirmationPending
		}
	}
	var identity string
	if err := s.txQueryRowContext(ctx, tx, `SELECT identity_key FROM hme_creation_intents WHERE id=?`, intent.ID).Scan(&identity); err != nil {
		return "", err
	}
	current, err := scanAccount(s.txQueryRowContext(ctx, tx, `SELECT `+accountColumns+accountJoins+` WHERE a.id=?`, alias.AccountID))
	if err != nil {
		return "", err
	}
	if identity != hmeIntentIdentity(current) {
		return "", ErrNativeAccountChanged
	}
	result, err := s.txExecContext(ctx, tx, `DELETE FROM hme_creation_intents WHERE id=? AND lease_token=?`, ref.id, ref.token)
	if err != nil {
		return "", err
	}
	if requireAffected(result, "consume creation intent") != nil {
		return "", ErrAliasConfirmationPending
	}
	return intent.APIKeyCiphertext, nil
}

func (s *Store) countAliasCreationOccupancyTx(ctx context.Context, tx *sql.Tx, accountID int64) (int, error) {
	var count int
	err := s.txQueryRowContext(ctx, tx, `SELECT
		(SELECT COUNT(*) FROM aliases WHERE account_id=? AND (enabled=TRUE OR (enabled=FALSE AND last_sync_error=?))) +
		(SELECT COUNT(*) FROM hme_creation_intents WHERE account_id=?)`, accountID, domain.AppleAliasConfirmationPending, accountID).Scan(&count)
	return count, err
}
