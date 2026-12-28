package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

// CountEnabledAliasesByAccount returns the number of active aliases for an
// account. The auto-creation service uses it before making a remote request;
// CreateAliasWithPendingAPIKey repeats the check inside its write transaction.
func (s *Store) CountEnabledAliasesByAccount(ctx context.Context, accountID int64) (int, error) {
	var count int
	if err := s.queryRowContext(ctx,
		`SELECT COUNT(*) FROM aliases WHERE account_id = ? AND enabled = TRUE`, accountID,
	).Scan(&count); err != nil {
		return 0, fmt.Errorf("count enabled aliases: %w", err)
	}
	return count, nil
}

// CreateAliasWithPendingAPIKey atomically stores a newly reserved Apple alias,
// a v2 bundle that reuses its already-issued API key, the legacy encrypted
// pending key, and the rotated Apple session.
func (s *Store) CreateAliasWithPendingAPIKey(
	ctx context.Context,
	session domain.AppleWebSession,
	alias domain.Alias,
	apiKeyCiphertext string,
) (domain.Alias, domain.AppleWebSession, error) {
	if len(alias.APIKeyHash) == 0 || strings.TrimSpace(alias.APIKeyPrefix) == "" {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("create automatic alias: API key metadata is incomplete")
	}
	if strings.TrimSpace(apiKeyCiphertext) == "" {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("create automatic alias: API key ciphertext is empty")
	}
	return s.createAutoAliasCandidate(ctx, "", appleWebSessionTable, session, alias, apiKeyCiphertext, nil)
}

// CreateAliasWithPendingAPIKeyForChannel persists a provisional alias and its
// rotated Apple session in the session table owned by the specified channel.
func (s *Store) CreateAliasWithPendingAPIKeyForChannel(
	ctx context.Context,
	channel string,
	session domain.AppleWebSession,
	alias domain.Alias,
	apiKeyCiphertext string,
) (domain.Alias, domain.AppleWebSession, error) {
	if _, ok := appleCreationChannelLimit(channel); !ok {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("invalid automatic alias creation channel")
	}
	if alias.CreationChannel != "" && alias.CreationChannel != channel {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("automatic alias channel does not match provenance")
	}
	alias.CreationChannel = channel
	if len(alias.APIKeyHash) == 0 || strings.TrimSpace(alias.APIKeyPrefix) == "" {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("create automatic alias: API key metadata is incomplete")
	}
	if strings.TrimSpace(apiKeyCiphertext) == "" {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("create automatic alias: API key ciphertext is empty")
	}
	return s.createAutoAliasCandidate(ctx, channel, appleSessionTableForCreationChannel(channel), session, alias, apiKeyCiphertext, nil)
}

// SupportsV2AutoAliasCredentials identifies the richer implementation without
// changing the original AutoCreateRepository method set.
func (s *Store) SupportsV2AutoAliasCredentials() bool { return true }

// CreateAutoAlias preserves the concise compatibility spelling exposed by the
// original store implementation.
func (s *Store) CreateAutoAlias(
	ctx context.Context,
	session domain.AppleWebSession,
	alias domain.Alias,
	apiKeyCiphertext string,
) (domain.Alias, domain.AppleWebSession, error) {
	return s.CreateAliasWithPendingAPIKey(ctx, session, alias, apiKeyCiphertext)
}

func (s *Store) createAutoAliasCandidate(
	ctx context.Context,
	channel string,
	sessionTable string,
	session domain.AppleWebSession,
	alias domain.Alias,
	apiKeyCiphertext string,
	native *domain.Account,
) (domain.Alias, domain.AppleWebSession, error) {
	if channel != "" {
		if !validAliasCreationChannel(channel) || alias.CreationChannel != channel {
			return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("invalid automatic alias channel provenance")
		}
	}
	if native != nil {
		if native.ID != alias.AccountID {
			return domain.Alias{}, domain.AppleWebSession{}, ErrNativeAccountChanged
		}
		session.AccountID, session.AppleID = native.ID, native.LoginID()
	}
	if alias.AccountID < 1 || session.AccountID != alias.AccountID {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("create automatic alias: account identity is invalid")
	}
	alias.Address = domain.NormalizeEmail(sanitizePostgresText(alias.Address))
	if alias.Address == "" {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("create automatic alias: address is empty")
	}
	if native == nil && (strings.TrimSpace(session.Ciphertext) == "" || strings.TrimSpace(session.AppleID) == "") {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("create automatic alias: Apple session is incomplete")
	}

	now := s.now().UTC()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("begin automatic alias creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	accountVersion, err := s.lockAccountVersionForUpdate(ctx, tx, alias.AccountID)
	if err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("lock account for automatic alias creation: %w", err)
	}
	if err := s.requireAppleSessionIdentityTx(ctx, tx, alias.AccountID, session.AppleID); err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, err
	}
	state, err := s.readAccountMailboxStateTx(ctx, tx, alias.AccountID)
	if err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("read account before automatic alias creation: %w", err)
	}
	if !state.Enabled {
		return domain.Alias{}, domain.AppleWebSession{}, ErrAccountDisabled
	}
	if state.MailboxType != domain.MailboxTypeICloud {
		return domain.Alias{}, domain.AppleWebSession{}, ErrICloudMailboxRequired
	}
	if native != nil {
		if err := s.requireNativeCandidateIdentityTx(ctx, tx, *native); err != nil {
			return domain.Alias{}, domain.AppleWebSession{}, err
		}
	}
	// aliases.address is CITEXT. Equality uses its case-insensitive unique index.
	var aliasID, ownerID int64
	findExisting := func() error {
		return s.txQueryRowContext(ctx, tx, `SELECT id, account_id FROM aliases WHERE address = ? FOR UPDATE`, alias.Address).Scan(&aliasID, &ownerID)
	}
	foundErr := findExisting()
	if foundErr != nil && foundErr != sql.ErrNoRows {
		return domain.Alias{}, domain.AppleWebSession{}, foundErr
	}
	existing := foundErr == nil
	latestIntentCiphertext, err := s.consumeHMECreationIntentTx(ctx, tx, alias, existing)
	if err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, err
	}
	if latestIntentCiphertext != "" {
		apiKeyCiphertext = latestIntentCiphertext
	}
	if !existing {
		if err := s.requireEnabledAliasCapacity(ctx, tx, alias.AccountID); err != nil {
			return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("create automatic alias: %w", err)
		}
		initialHash := alias.APIKeyHash
		if len(initialHash) == 0 {
			initialHash, err = provisionalAliasHash(nil)
			if err != nil {
				return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("create automatic alias provisional credential: %w", err)
			}
		}

		status := strings.TrimSpace(sanitizePostgresText(alias.LastSyncStatus))
		if status == "" {
			status = domain.SyncStatusPending
		}
		syncError := strings.TrimSpace(sanitizePostgresText(alias.LastSyncError))
		if !alias.Enabled {
			status = domain.SyncStatusPending
			syncError = domain.AppleAliasConfirmationPending
		}
		err = s.txQueryRowContext(ctx, tx, `
		INSERT INTO aliases(
			account_id, address, label, api_key_hash, api_key_prefix, credential_mode, enabled,
			last_sync_status, last_sync_error, last_synced_at,
			last_accessed_at, created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (address) DO NOTHING
		RETURNING id`,
			alias.AccountID,
			alias.Address,
			strings.TrimSpace(sanitizePostgresText(alias.Label)), initialHash,
			strings.TrimSpace(sanitizePostgresText(alias.APIKeyPrefix)),
			func() string {
				if apiKeyCiphertext != "" && s.credentialReuseFactory != nil {
					return domain.AliasCredentialModeV2
				}
				return domain.AliasCredentialModeLegacy
			}(), alias.Enabled, status,
			syncError, nullableTimestamp(alias.LastSyncedAt),
			nullableTimestamp(alias.LastAccessedAt), timestamp(now), timestamp(now),
		).Scan(&aliasID)
		if err == sql.ErrNoRows {
			// Another account may have published the address since the first lookup.
			err = findExisting()
			existing = true
		}
		if err != nil {
			return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("insert automatic alias: %w", err)
		}
	}
	if existing && ownerID != alias.AccountID {
		// Commit only the matching intent deletion, never touch the other owner.
		if err := tx.Commit(); err != nil {
			return domain.Alias{}, domain.AppleWebSession{}, err
		}
		return domain.Alias{}, domain.AppleWebSession{}, ErrAliasOwnershipConflict
	}
	if native == nil {
		if err := s.saveAppleSessionTx(ctx, tx, sessionTable, session, now); err != nil {
			return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("save rotated Apple session: %w", err)
		}
	}
	if alias.CreationChannel != "" {
		if !validAliasCreationChannel(alias.CreationChannel) || len(alias.CreationRemoteID) > 1024 {
			return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("invalid automatic alias provenance")
		}
		if _, err := s.txExecContext(ctx, tx, `INSERT INTO apple_alias_creation_candidates(alias_id, channel, remote_id) VALUES (?, ?, ?) ON CONFLICT(alias_id) DO NOTHING`,
			aliasID, alias.CreationChannel, alias.CreationRemoteID); err != nil {
			return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("save automatic alias provenance: %w", err)
		}
	}
	if !existing {
		rawPendingInput := apiKeyCiphertext
		if apiKeyCiphertext != "" {
			rewrappedPending, rewrapErr := s.rewrapIntentToPendingAliasAPIKey(alias.AccountID, aliasID, apiKeyCiphertext)
			if rewrapErr != nil {
				return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("rewrap pending automatic alias key: %w", rewrapErr)
			}
			apiKeyCiphertext = rewrappedPending
		}
		if apiKeyCiphertext != "" && s.credentialReuseFactory != nil {
			err = s.installAliasCredentialMaterialTx(
				ctx, tx, aliasID, 1, true, s.credentialReuseFactory,
				apiKeyCiphertext, alias.APIKeyHash,
			)
			if err != nil && rawPendingInput != apiKeyCiphertext && strings.HasPrefix(rawPendingInput, "ak1.") {
				err = s.installAliasCredentialMaterialTx(
					ctx, tx, aliasID, 1, true, s.credentialReuseFactory,
					rawPendingInput, alias.APIKeyHash,
				)
			}
			if err != nil {
				return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("create automatic alias credentials: %w", err)
			}
			if _, err := s.txExecContext(ctx, tx, `
			INSERT INTO pending_alias_api_keys(alias_id, api_key_ciphertext, created_at)
			VALUES(?, ?, ?)`, aliasID, apiKeyCiphertext, timestamp(now)); err != nil {
				return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("save pending automatic alias key: %w", err)
			}
		} else if apiKeyCiphertext != "" {
			// Legacy deployments have no v2 issuer. Preserve their original
			// pending-key record and API-key hash exactly.
			if _, err := s.txExecContext(ctx, tx, `
			INSERT INTO pending_alias_api_keys(alias_id, api_key_ciphertext, created_at)
			VALUES(?, ?, ?)`, aliasID, apiKeyCiphertext, timestamp(now)); err != nil {
				return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("save pending automatic alias key: %w", err)
			}
		} else if s.credentialFactory != nil {
			if _, err := s.installGeneratedAliasCredentialsTx(ctx, tx, aliasID, 1, true); err != nil {
				return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("create automatic alias credentials: %w", err)
			}
		}
		if alias.Enabled {
			if _, err := s.bumpAccountVersionTx(ctx, tx, alias.AccountID, accountVersion); err != nil {
				return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("advance account version after automatic alias creation: %w", err)
			}
			if err := s.autoEnrollAliasTx(ctx, tx, alias.AccountID, aliasID, false); err != nil {
				return domain.Alias{}, domain.AppleWebSession{}, err
			}
		}
	}
	// Read the committed-shaped values while the transaction is still open.
	// Once Commit succeeds the caller's context may be canceled, so a second
	// query on the original context could report a false failure even though
	// the alias, credential bundle, and rotated session were already published.
	createdAlias, err := scanAlias(s.txQueryRowContext(ctx, tx,
		`SELECT `+aliasColumns+aliasJoins+` WHERE al.id = ?`, aliasID,
	))
	if err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("read automatic alias after insert: %w", err)
	}
	if createdAlias.Enabled && !existing {
		if err := s.recordAliasCreationEventTx(ctx, tx, createdAlias); err != nil {
			return domain.Alias{}, domain.AppleWebSession{}, err
		}
	}
	var savedSession domain.AppleWebSession
	if native == nil {
		savedSession, err = scanAppleSessionProjection(s.txQueryRowContext(ctx, tx,
			`SELECT `+appleSessionProjectionColumns+` FROM `+sessionTable+` WHERE account_id = ?`, alias.AccountID,
		))
		if err != nil {
			return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("read rotated Apple session after insert: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("commit automatic alias creation: %w", err)
	}
	s.markPoolEnrollDirty()
	if createdAlias.Enabled && !existing {
		s.PublishOperationalEvent("alias_create", "info", alias.AccountID, now)
	}
	return createdAlias, savedSession, nil
}

func (s *Store) GetPendingAutoAliasConfirmation(ctx context.Context, accountID int64) (domain.PendingAliasAPIKey, error) {
	return s.getPendingAutoAliasConfirmation(ctx, accountID, "")
}

// Unknown historical provenance gates both channels; known candidates gate only their own.
func (s *Store) GetPendingAutoAliasConfirmationForChannel(ctx context.Context, accountID int64, channel string) (domain.PendingAliasAPIKey, error) {
	if !validAliasCreationChannel(channel) {
		return domain.PendingAliasAPIKey{}, fmt.Errorf("invalid pending creation channel")
	}
	return s.getPendingAutoAliasConfirmation(ctx, accountID, channel)
}

func (s *Store) getPendingAutoAliasConfirmation(ctx context.Context, accountID int64, channel string) (domain.PendingAliasAPIKey, error) {
	if accountID < 1 {
		return domain.PendingAliasAPIKey{}, fmt.Errorf("get pending automatic alias confirmation: account ID must be positive")
	}
	pending, err := scanPendingAliasAPIKey(s.queryRowContext(ctx, `
		SELECT `+aliasColumns+`, p.api_key_ciphertext, p.created_at`+aliasJoins+`
		JOIN pending_alias_api_keys p ON p.alias_id = al.id
		LEFT JOIN apple_alias_creation_candidates c ON c.alias_id = al.id
		WHERE al.account_id = ?
		  AND al.enabled = FALSE
		  AND al.last_sync_error = ?
		  AND NOT EXISTS (SELECT 1 FROM apple_alias_candidate_reviews r WHERE r.alias_id = al.id)
		  AND (? = '' OR c.channel IS NULL OR c.channel = ?)
		ORDER BY p.created_at, al.id
		LIMIT 1`, accountID, domain.AppleAliasConfirmationPending, channel, channel))
	if err != nil {
		return domain.PendingAliasAPIKey{}, fmt.Errorf("get pending automatic alias confirmation: %w", err)
	}
	err = s.queryRowContext(ctx, `SELECT channel, remote_id FROM apple_alias_creation_candidates WHERE alias_id = ?`, pending.ID).
		Scan(&pending.CreationChannel, &pending.CreationRemoteID)
	if err != nil && err != sql.ErrNoRows {
		return domain.PendingAliasAPIKey{}, fmt.Errorf("read pending creation provenance: %w", err)
	}
	return pending, nil
}

// SaveAliasCreationCandidateDetail checkpoints an exact completed candidate before detail reads.
func (s *Store) SaveAliasCreationCandidateDetail(ctx context.Context, accountID, aliasID int64, channel, remoteID string) error {
	if !validAliasCreationChannel(channel) || remoteID == "" || len(remoteID) > 1024 {
		return fmt.Errorf("invalid candidate detail checkpoint")
	}
	result, err := s.execContext(ctx, `INSERT INTO apple_alias_creation_candidates(alias_id, channel, remote_id)
		SELECT id, ?, ? FROM aliases WHERE id = ? AND account_id = ? AND enabled = FALSE AND last_sync_error = ?
		AND NOT EXISTS (SELECT 1 FROM apple_alias_candidate_reviews r WHERE r.alias_id = aliases.id)
		ON CONFLICT(alias_id) DO UPDATE SET remote_id = excluded.remote_id
		WHERE apple_alias_creation_candidates.channel = excluded.channel
		AND (apple_alias_creation_candidates.remote_id = '' OR apple_alias_creation_candidates.remote_id = excluded.remote_id)`,
		channel, remoteID, aliasID, accountID, domain.AppleAliasConfirmationPending)
	if err != nil {
		return fmt.Errorf("checkpoint pending candidate detail: %w", err)
	}
	return requireAffected(result, "pending candidate provenance")
}

// DiscardStalePendingAutoAlias releases a local reserve marker only after its
// age has crossed the caller's confirmation deadline. It intentionally does
// not call Apple: the caller has already received a successful full directory
// response that omitted this address.
func (s *Store) DiscardStalePendingAutoAlias(
	ctx context.Context,
	accountID, aliasID int64,
	notNewerThan time.Time,
) error {
	if accountID < 1 || aliasID < 1 || notNewerThan.IsZero() {
		return fmt.Errorf("discard stale pending automatic alias: identity and deadline are required")
	}

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin stale pending automatic alias discard: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, accountID); err != nil {
		return fmt.Errorf("lock account before stale pending automatic alias discard: %w", err)
	}

	var enabled bool
	var marker string
	var createdAt int64
	if err := s.txQueryRowContext(ctx, tx, `
		SELECT enabled, last_sync_error, created_at
		FROM aliases
		WHERE id = ? AND account_id = ?`, aliasID, accountID,
	).Scan(&enabled, &marker, &createdAt); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		return fmt.Errorf("read pending automatic alias before discard: %w", err)
	}
	if enabled || marker != domain.AppleAliasConfirmationPending || createdAt > timestamp(notNewerThan.UTC()) {
		return ErrAliasConfirmationPending
	}
	result, err := s.txExecContext(ctx, tx,
		`DELETE FROM aliases WHERE id = ? AND account_id = ?`, aliasID, accountID,
	)
	if err != nil {
		return fmt.Errorf("discard stale pending automatic alias: %w", err)
	}
	if err := requireAffected(result, "pending alias"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit stale pending automatic alias discard: %w", err)
	}
	return nil
}

// ConfirmPendingAutoAlias atomically publishes an alias whose Apple directory
// visibility was delayed after reserve. Its credential bundle was already
// persisted with the provisional alias and becomes usable when enabled.
func (s *Store) ConfirmPendingAutoAlias(
	ctx context.Context,
	session domain.AppleWebSession,
	aliasID int64,
) (domain.Alias, domain.AppleWebSession, error) {
	return s.confirmPendingAutoAlias(ctx, "", appleWebSessionTable, session, aliasID, nil)
}

// ConfirmPendingAutoAliasForChannel confirms a provisional alias and rotates
// the Apple session in the table owned by channel.
func (s *Store) ConfirmPendingAutoAliasForChannel(
	ctx context.Context,
	channel string,
	session domain.AppleWebSession,
	aliasID int64,
) (domain.Alias, domain.AppleWebSession, error) {
	if _, ok := appleCreationChannelLimit(channel); !ok {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("invalid pending creation channel")
	}
	return s.confirmPendingAutoAlias(ctx, channel, appleSessionTableForCreationChannel(channel), session, aliasID, nil)
}

func (s *Store) confirmPendingAutoAlias(
	ctx context.Context,
	channel string,
	sessionTable string,
	session domain.AppleWebSession,
	aliasID int64,
	native *domain.Account,
) (domain.Alias, domain.AppleWebSession, error) {
	if native != nil {
		session.AccountID, session.AppleID = native.ID, native.LoginID()
	}
	if aliasID < 1 || session.AccountID < 1 {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("confirm pending automatic alias: identity is invalid")
	}
	if native == nil && (strings.TrimSpace(session.Ciphertext) == "" || strings.TrimSpace(session.AppleID) == "") {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("confirm pending automatic alias: Apple session is incomplete")
	}

	now := s.now().UTC()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("begin pending automatic alias confirmation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	accountVersion, err := s.lockAccountVersionForUpdate(ctx, tx, session.AccountID)
	if err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("lock account for pending automatic alias confirmation: %w", err)
	}
	if err := s.requireAppleSessionIdentityTx(ctx, tx, session.AccountID, session.AppleID); err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, err
	}
	state, err := s.readAccountMailboxStateTx(ctx, tx, session.AccountID)
	if err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("read account before pending automatic alias confirmation: %w", err)
	}
	if !state.Enabled {
		return domain.Alias{}, domain.AppleWebSession{}, ErrAccountDisabled
	}
	if state.MailboxType != domain.MailboxTypeICloud {
		return domain.Alias{}, domain.AppleWebSession{}, ErrICloudMailboxRequired
	}

	var enabled bool
	var marker string
	var candidateChannel sql.NullString
	var hasPendingKey bool
	var credMode string
	var credCiphertext string
	if err := s.txQueryRowContext(ctx, tx, `
		SELECT al.enabled, al.last_sync_error, c.channel, p.alias_id IS NOT NULL, al.credential_mode, COALESCE(al.credential_ciphertext, '')
		FROM aliases al
		LEFT JOIN pending_alias_api_keys p ON p.alias_id = al.id
		LEFT JOIN apple_alias_creation_candidates c ON c.alias_id = al.id
		WHERE al.id = ? AND al.account_id = ?
		FOR UPDATE OF al`, aliasID, session.AccountID,
	).Scan(&enabled, &marker, &candidateChannel, &hasPendingKey, &credMode, &credCiphertext); err != nil {
		if err == sql.ErrNoRows {
			return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("confirm pending automatic alias: %w", ErrNotFound)
		}
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("read pending automatic alias confirmation: %w", err)
	}
	if channel != "" && candidateChannel.Valid && candidateChannel.String != channel {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("confirm pending automatic alias: channel does not match provenance")
	}
	if native != nil {
		if err := s.requireNativeCandidateIdentityTx(ctx, tx, *native); err != nil {
			return domain.Alias{}, domain.AppleWebSession{}, err
		}
	}
	if enabled {
		if strings.TrimSpace(marker) == "" && (hasPendingKey || (credMode == domain.AliasCredentialModeV2 && strings.TrimSpace(credCiphertext) != "")) {
			if native == nil {
				if err := s.saveAppleSessionTx(ctx, tx, sessionTable, session, now); err != nil {
					return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("save rotated Apple session: %w", err)
				}
			}
			confirmedAlias, err := scanAlias(s.txQueryRowContext(ctx, tx,
				`SELECT `+aliasColumns+aliasJoins+` WHERE al.id = ?`, aliasID,
			))
			if err != nil {
				return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("read confirmed automatic alias: %w", err)
			}
			var savedSession domain.AppleWebSession
			if native == nil {
				savedSession, err = scanAppleSessionProjection(s.txQueryRowContext(ctx, tx,
					`SELECT `+appleSessionProjectionColumns+` FROM `+sessionTable+` WHERE account_id = ?`, session.AccountID,
				))
				if err != nil {
					return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("read rotated Apple session after confirmation: %w", err)
				}
			}
			if err := tx.Commit(); err != nil {
				return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("commit pending automatic alias confirmation: %w", err)
			}
			return confirmedAlias, savedSession, nil
		}
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("confirm pending automatic alias: state marker is invalid")
	}
	if marker != domain.AppleAliasConfirmationPending || !hasPendingKey {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("confirm pending automatic alias: state marker is invalid")
	}
	if err := s.requirePendingAutoAliasConfirmationCapacity(ctx, tx, session.AccountID); err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("confirm pending automatic alias: %w", err)
	}
	if native == nil {
		if err := s.saveAppleSessionTx(ctx, tx, sessionTable, session, now); err != nil {
			return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("save rotated Apple session: %w", err)
		}
	}
	result, err := s.txExecContext(ctx, tx, `
		UPDATE aliases
		SET enabled = TRUE,
			last_sync_status = ?, last_sync_error = '', last_synced_at = NULL,
			updated_at = ?
		WHERE id = ? AND account_id = ?
		  AND enabled = FALSE AND last_sync_error = ?`,
		domain.SyncStatusPending, timestamp(now), aliasID, session.AccountID,
		domain.AppleAliasConfirmationPending,
	)
	if err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("enable confirmed automatic alias: %w", err)
	}
	if err := requireAffected(result, "pending automatic alias"); err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, err
	}
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM apple_alias_candidate_reviews WHERE alias_id = ?`, aliasID); err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("clear confirmed alias review: %w", err)
	}
	if _, err := s.bumpAccountVersionTx(ctx, tx, session.AccountID, accountVersion); err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("advance account version after automatic alias confirmation: %w", err)
	}
	if err := s.autoEnrollAliasTx(ctx, tx, session.AccountID, aliasID, true); err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, err
	}

	confirmedAlias, err := scanAlias(s.txQueryRowContext(ctx, tx,
		`SELECT `+aliasColumns+aliasJoins+` WHERE al.id = ?`, aliasID,
	))
	if err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("read confirmed automatic alias: %w", err)
	}
	if err := s.recordAliasCreationEventTx(ctx, tx, confirmedAlias); err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, err
	}
	var savedSession domain.AppleWebSession
	if native == nil {
		savedSession, err = scanAppleSessionProjection(s.txQueryRowContext(ctx, tx,
			`SELECT `+appleSessionProjectionColumns+` FROM `+sessionTable+` WHERE account_id = ?`, session.AccountID,
		))
		if err != nil {
			return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("read rotated Apple session after confirmation: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return domain.Alias{}, domain.AppleWebSession{}, fmt.Errorf("commit pending automatic alias confirmation: %w", err)
	}
	s.markPoolEnrollDirty()
	s.PublishOperationalEvent("alias_create", "info", session.AccountID, now)
	return confirmedAlias, savedSession, nil
}

func (s *Store) requirePendingAutoAliasConfirmationCapacity(
	ctx context.Context,
	tx *sql.Tx,
	accountID int64,
) error {
	count, err := s.countAliasCreationOccupancyTx(ctx, tx, accountID)
	if err != nil {
		return fmt.Errorf("count enabled aliases: %w", err)
	}
	// The candidate being confirmed already occupies one pending slot.
	if count > domain.MaxEnabledAliasesPerAccount {
		return ErrAliasLimit
	}
	return nil
}

func appleSessionTableForCreationChannel(channel string) string {
	switch channel {
	case appleAccountCreationChannel:
		return appleAccountSessionTable
	case icloudWebCreationChannel:
		return appleWebSessionTable
	default:
		return ""
	}
}

func (s *Store) requireAppleSessionIdentityTx(ctx context.Context, tx *sql.Tx, accountID int64, appleID string) error {
	var email string
	var loginID sql.NullString
	if err := s.txQueryRowContext(ctx, tx, `SELECT email, apple_login_id FROM accounts WHERE id = ?`, accountID).Scan(&email, &loginID); err != nil {
		return fmt.Errorf("read account identity for automatic alias: %w", err)
	}
	identity := domain.Account{Email: email}
	if loginID.Valid {
		identity.AppleLoginID = loginID.String
	}
	if domain.NormalizeEmail(appleID) != identity.LoginID() {
		return fmt.Errorf("automatic alias Apple session identity does not match account: %w", ErrNativeAccountChanged)
	}
	return nil
}

func (s *Store) saveAppleSessionTx(
	ctx context.Context,
	tx *sql.Tx,
	table string,
	session domain.AppleWebSession,
	now time.Time,
) error {
	if table != appleWebSessionTable && table != appleAccountSessionTable {
		return fmt.Errorf("save Apple session: invalid session table")
	}
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, session.Ciphertext); err != nil {
		return err
	}
	validatedAt := session.LastValidatedAt
	if validatedAt == nil || validatedAt.IsZero() {
		validatedAt = &now
	}
	q := fmt.Sprintf(`
		INSERT INTO %s(
			account_id, session_ciphertext, apple_id, region, authenticated,
			last_validated_at, created_at, updated_at,
			next_refresh_at, refresh_state, projection_source_updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET
			session_ciphertext = excluded.session_ciphertext,
			apple_id = excluded.apple_id,
			region = excluded.region,
			authenticated = excluded.authenticated,
			last_validated_at = excluded.last_validated_at,
			updated_at = excluded.updated_at,
			next_refresh_at = excluded.next_refresh_at,
			refresh_state = excluded.refresh_state,
			projection_source_updated_at = excluded.projection_source_updated_at`, table)
	_, err := s.txExecContext(ctx, tx, q,
		session.AccountID,
		session.Ciphertext,
		strings.TrimSpace(sanitizePostgresText(session.AppleID)),
		strings.TrimSpace(sanitizePostgresText(session.Region)),
		session.Authenticated,
		timestamp(*validatedAt), timestamp(now), timestamp(now),
		nullableTimestamp(session.NextRefreshAt), sanitizePostgresText(session.RefreshState), timestamp(now),
	)
	return err
}
