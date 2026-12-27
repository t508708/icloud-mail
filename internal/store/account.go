package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

func (s *Store) CreateAccount(ctx context.Context, account domain.Account) (domain.Account, error) {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return domain.Account{}, fmt.Errorf("begin account creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	id, err := s.createAccountTx(ctx, tx, account)
	if err != nil {
		return domain.Account{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Account{}, fmt.Errorf("commit account creation: %w", err)
	}
	s.markPoolEnrollDirty()
	s.invalidateAccountCache(id)
	return s.getAccountAfterWrite(id)
}

// CreateAccountsAtomic creates a batch of accounts inside a single address-namespace
// transaction. If any item fails validation or hits a duplicate/alias conflict, the
// entire transaction rolls back and returns the failing index alongside the error.
func (s *Store) CreateAccountsAtomic(ctx context.Context, accounts []domain.Account) ([]domain.Account, int, error) {
	if len(accounts) == 0 {
		return nil, -1, nil
	}
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return nil, -1, fmt.Errorf("begin atomic batch account creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	created := make([]domain.Account, 0, len(accounts))
	for idx, acc := range accounts {
		id, createErr := s.createAccountTx(ctx, tx, acc)
		if createErr != nil {
			return nil, idx, createErr
		}
		loaded, loadErr := scanAccount(s.txQueryRowContext(ctx, tx,
			`SELECT `+accountColumns+accountJoins+` WHERE a.id = ?`, id,
		))
		if loadErr != nil {
			return nil, idx, loadErr
		}
		created = append(created, loaded)
	}
	if err := tx.Commit(); err != nil {
		return nil, -1, fmt.Errorf("commit atomic batch account creation: %w", err)
	}
	s.markPoolEnrollDirty()
	for _, acc := range created {
		s.invalidateAccountCache(acc.ID)
	}
	return created, -1, nil
}

func (s *Store) createAccountTx(ctx context.Context, tx *sql.Tx, account domain.Account) (int64, error) {
	accountRole := domain.NormalizeAccountRole(account.AccountRole)
	if accountRole == "" {
		return 0, ErrInvalidAccountRole
	}
	receiveMode := domain.NormalizeReceiveMode(account.ReceiveMode)
	if receiveMode == "" {
		return 0, ErrInvalidReceiveMode
	}
	if receiveMode != domain.ReceiveModeIMAP && account.IMAPPort == 0 {
		account.IMAPPort = domain.DefaultIMAPPort
	}
	mailboxType, mailboxSuffix, mailboxErr := normalizeAccountMailboxSettings(account.MailboxType, account.EmailSuffix)
	if mailboxErr != nil {
		return 0, fmt.Errorf("create account mailbox settings: %w", mailboxErr)
	}
	normalizedEmail := domain.NormalizeEmail(sanitizePostgresText(account.Email))
	if (receiveMode == domain.ReceiveModeWebmail || receiveMode == domain.ReceiveModeNative) && (mailboxType != domain.MailboxTypeICloud || domain.UsesForwardedICloudIMAP(account)) {
		return 0, ErrICloudMailboxRequired
	}
	identityConflict, err := s.aliasAddressIdentityConflictTx(ctx, tx, normalizedEmail)
	if err != nil {
		return 0, fmt.Errorf("check alias address before account creation: %w", err)
	}
	if identityConflict {
		return 0, ErrAliasIdentityConflict
	}

	now := s.now()
	status := strings.TrimSpace(sanitizePostgresText(account.LastSyncStatus))
	if status == "" {
		status = domain.SyncStatusPending
	}
	var id int64
	err = s.txQueryRowContext(ctx, tx, `
		INSERT INTO accounts(
			name, email, account_role, apple_login_id, receive_mode, imap_host, imap_port, imap_username, password_ciphertext,
			enabled, last_sync_status, last_sync_error, last_synced_at, created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		RETURNING id`,
		strings.TrimSpace(sanitizePostgresText(account.Name)), normalizedEmail, accountRole,
		domain.NormalizeEmail(sanitizePostgresText(account.AppleLoginID)), receiveMode,
		strings.TrimSpace(sanitizePostgresText(account.IMAPHost)), account.IMAPPort,
		strings.TrimSpace(sanitizePostgresText(account.IMAPUsername)),
		account.PasswordCiphertext, account.Enabled, status, sanitizePostgresText(account.LastSyncError),
		nullableTimestamp(account.LastSyncedAt), timestamp(now), timestamp(now),
	).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("create account: %w", err)
	}
	if upgradedPwd, upgraded, upgradeErr := s.upgradeAccountPasswordV1(id, account.PasswordCiphertext); upgradeErr != nil {
		return 0, fmt.Errorf("create account password upgrade: %w", upgradeErr)
	} else if upgraded {
		if _, err := s.txExecContext(ctx, tx, `UPDATE accounts SET password_ciphertext = ? WHERE id = ?`, upgradedPwd, id); err != nil {
			return 0, fmt.Errorf("store v2 account password: %w", err)
		}
		account.PasswordCiphertext = upgradedPwd
	}
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, account.PasswordCiphertext); err != nil {
		return 0, err
	}
	if err := s.upsertAccountMailboxSettingsTx(ctx, tx, id, mailboxType, mailboxSuffix, timestamp(now)); err != nil {
		return 0, fmt.Errorf("create account mailbox settings: %w", err)
	}
	if err := s.saveAccountReceiveModeTx(ctx, tx, id, receiveMode, timestamp(now)); err != nil {
		return 0, err
	}
	if account.AutoLogin != nil {
		if err := s.saveAccountAutoLoginConfigTx(ctx, tx, id, *account.AutoLogin, mailboxType); err != nil {
			return 0, err
		}
	}
	if account.Proxy != nil {
		if err := s.saveAccountProxyConfigTx(ctx, tx, id, *account.Proxy); err != nil {
			return 0, err
		}
	}
	if receiveMode == domain.ReceiveModeNative {
		if _, err := s.txExecContext(ctx, tx, `UPDATE accounts SET receiver_migrated=TRUE WHERE id=?`, id); err != nil {
			return 0, err
		}
	} else if account.ReceiverID != nil {
		if err := s.bindReceiverTx(ctx, tx, id, *account.ReceiverID); err != nil {
			return 0, err
		}
	} else if receiveMode != domain.ReceiveModeNone && receiveMode != domain.ReceiveModeNative {
		r, err := s.createMailReceiverTx(ctx, tx, MailReceiver{Name: account.Name, Email: normalizedEmail,
			ReceiverType: receiveMode, IMAPHost: account.IMAPHost, IMAPPort: account.IMAPPort,
			IMAPUsername: account.IMAPUsername, PasswordCiphertext: account.PasswordCiphertext,
			Enabled: account.Enabled, OwnerAccountID: &id})
		if err != nil {
			return 0, err
		}
		if _, err := s.txExecContext(ctx, tx, `UPDATE accounts SET receiver_id=?,receiver_migrated=TRUE WHERE id=?`, r.ID, id); err != nil {
			return 0, err
		}
	} else {
		if _, err := s.txExecContext(ctx, tx, `UPDATE accounts SET receiver_migrated=TRUE WHERE id=?`, id); err != nil {
			return 0, err
		}
	}
	if mailboxType == domain.MailboxTypeICloud {
		if _, err := s.txExecContext(ctx, tx, `INSERT INTO pool_accounts(account_id,auto_enroll,target,enroll_after) VALUES(?,TRUE,0,0) ON CONFLICT(account_id) DO NOTHING`, id); err != nil {
			return 0, fmt.Errorf("init pool auto-enroll for account: %w", err)
		}
	}
	return id, nil
}

// UpdateAccount updates administrator-editable IMAP settings. Rotating the
// credential or re-enabling an account atomically withdraws every alias from
// serving until the next confirmed sync. Changing the mailbox source (the
// endpoint or username) also discards mailbox identity state because UIDs are
// meaningful only to that source.
func (s *Store) UpdateAccount(ctx context.Context, account domain.Account) (domain.Account, error) {
	return s.updateAccountWithReceiver(ctx, account, nil)
}

func (s *Store) updateAccountWithReceiver(ctx context.Context, account domain.Account, receiver *MailReceiver) (domain.Account, error) {
	ctx = WithScopedMailboxInvalidation(ctx)
	unlockArchive := s.lockMailArchiveAccount(account.ID)
	defer unlockArchive()

	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return domain.Account{}, fmt.Errorf("begin account update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Pool writers acquire this lock before account rows. Keep that ordering
	// while account enable/disable atomically snapshots or restores membership.
	if err := s.lockPoolTx(ctx, tx); err != nil {
		return domain.Account{}, fmt.Errorf("lock pool before account update: %w", err)
	}
	accountVersion, err := s.lockAccountVersionForUpdate(ctx, tx, account.ID)
	if err != nil {
		return domain.Account{}, fmt.Errorf("lock account for update: %w", err)
	}

	var currentPassword string
	var currentEnabled bool
	var currentEmail, currentHost, currentUsername, currentAppleLoginID, currentReceiveMode, currentAccountRole string
	var currentMailboxType, currentEmailSuffix string
	var currentMailboxVersion int64
	var currentPort int
	var hasAliases bool
	if err := s.txQueryRowContext(ctx, tx, `
		SELECT password_ciphertext, enabled, email, imap_host, imap_port, imap_username, apple_login_id, receive_mode, account_role,
		       EXISTS(SELECT 1 FROM aliases WHERE account_id = accounts.id),
		       COALESCE((SELECT mailbox_type FROM account_mailbox_settings
			WHERE account_id = accounts.id), 'icloud'),
		       COALESCE((SELECT email_suffix FROM account_mailbox_settings
			WHERE account_id = accounts.id), ''),
		       COALESCE((SELECT updated_at FROM account_mailbox_settings
			WHERE account_id = accounts.id), 0)
		FROM accounts WHERE id = ?`, account.ID,
	).Scan(&currentPassword, &currentEnabled, &currentEmail, &currentHost, &currentPort, &currentUsername, &currentAppleLoginID, &currentReceiveMode, &currentAccountRole, &hasAliases, &currentMailboxType, &currentEmailSuffix, &currentMailboxVersion); err != nil {
		if err == sql.ErrNoRows {
			return domain.Account{}, ErrNotFound
		}
		return domain.Account{}, fmt.Errorf("read account before update: %w", err)
	}
	requestedEmail := domain.NormalizeEmail(sanitizePostgresText(account.Email))
	requestedAccountRole := account.AccountRole
	if requestedAccountRole == "" {
		requestedAccountRole = currentAccountRole
	}
	requestedAccountRole = domain.NormalizeAccountRole(requestedAccountRole)
	if requestedAccountRole == "" {
		return domain.Account{}, ErrInvalidAccountRole
	}
	requestedAppleLoginID := domain.NormalizeEmail(sanitizePostgresText(account.AppleLoginID))
	requestedReceiveMode := account.ReceiveMode
	if requestedReceiveMode == "" {
		requestedReceiveMode = currentReceiveMode
	}
	requestedReceiveMode = domain.NormalizeReceiveMode(requestedReceiveMode)
	if requestedReceiveMode == "" {
		return domain.Account{}, ErrInvalidReceiveMode
	}
	requestedHost := strings.TrimSpace(sanitizePostgresText(account.IMAPHost))
	requestedUsername := strings.TrimSpace(sanitizePostgresText(account.IMAPUsername))
	requestedMailboxType := domain.NormalizeMailboxType(account.MailboxType)
	if requestedMailboxType == "" {
		requestedMailboxType = domain.NormalizeMailboxType(currentMailboxType)
	}
	requestedEmailSuffix := strings.TrimSpace(account.EmailSuffix)
	if requestedEmailSuffix == "" && requestedMailboxType == domain.MailboxTypeCustom {
		requestedEmailSuffix = currentEmailSuffix
	}
	if requestedMailboxType == domain.MailboxTypeCustom {
		var suffixErr error
		requestedEmailSuffix, suffixErr = domain.NormalizeEmailSuffix(requestedEmailSuffix)
		if suffixErr != nil {
			return domain.Account{}, fmt.Errorf("invalid custom email suffix: %w", suffixErr)
		}
	} else {
		requestedEmailSuffix = ""
	}
	emailChanged := requestedEmail != domain.NormalizeEmail(currentEmail)
	appleIdentityChanged := requestedMailboxType != domain.NormalizeMailboxType(currentMailboxType) ||
		(domain.Account{Email: requestedEmail, AppleLoginID: requestedAppleLoginID}).LoginID() !=
			(domain.Account{Email: currentEmail, AppleLoginID: currentAppleLoginID}).LoginID()
	receiveModeChanged := requestedReceiveMode != currentReceiveMode
	usernameChanged := requestedUsername != strings.TrimSpace(currentUsername)
	mailboxSettingsChanged := requestedMailboxType != domain.NormalizeMailboxType(currentMailboxType) || requestedEmailSuffix != currentEmailSuffix
	if (requestedReceiveMode == domain.ReceiveModeWebmail || requestedReceiveMode == domain.ReceiveModeNative) && (requestedMailboxType != domain.MailboxTypeICloud || domain.UsesForwardedICloudIMAP(account)) {
		return domain.Account{}, ErrICloudMailboxRequired
	}
	if hasAliases && (emailChanged || mailboxSettingsChanged) {
		return domain.Account{}, ErrAccountIdentityLocked
	}
	if emailChanged {
		identityConflict, conflictErr := s.aliasAddressIdentityConflictTx(ctx, tx, requestedEmail)
		if conflictErr != nil {
			return domain.Account{}, fmt.Errorf("check alias address before account update: %w", conflictErr)
		}
		if identityConflict {
			return domain.Account{}, ErrAliasIdentityConflict
		}
	}
	if account.PasswordCiphertext != "" && s.rowCipher != nil {
		if receiver != nil && receiver.ID > 0 && strings.HasPrefix(account.PasswordCiphertext, "mrp2.") {
			rewrappedPwd, rewrapErr := s.rewrapReceiverToAccountPassword(receiver.ID, account.ID, account.PasswordCiphertext, currentPassword)
			if rewrapErr != nil {
				return domain.Account{}, fmt.Errorf("rewrap receiver password for account update: %w", rewrapErr)
			}
			account.PasswordCiphertext = rewrappedPwd
		} else {
			upgradedPwd, _, upgradeErr := s.upgradeAccountPasswordV1(account.ID, account.PasswordCiphertext)
			if upgradeErr != nil {
				return domain.Account{}, fmt.Errorf("upgrade account password for update: %w", upgradeErr)
			}
			account.PasswordCiphertext = upgradedPwd
		}
	}
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, account.PasswordCiphertext); err != nil {
		return domain.Account{}, err
	}

	now := s.now()
	nextAccountVersion, err := s.nextAccountVersion(accountVersion)
	if err != nil {
		return domain.Account{}, fmt.Errorf("advance account version: %w", err)
	}
	result, err := s.txExecContext(ctx, tx, `
		UPDATE accounts SET
			name = ?,
			email = CASE WHEN EXISTS(SELECT 1 FROM aliases WHERE account_id = ?) THEN email ELSE ? END,
			apple_login_id = ?, receive_mode = ?, account_role = ?,
			imap_host = ?,
			imap_port = ?,
			imap_username = ?,
			password_ciphertext = CASE WHEN ? = '' THEN password_ciphertext ELSE ? END,
			enabled = ?, updated_at = ?
		WHERE id = ? AND updated_at = ?`,
		strings.TrimSpace(sanitizePostgresText(account.Name)), account.ID, requestedEmail,
		requestedAppleLoginID, requestedReceiveMode, requestedAccountRole,
		requestedHost, account.IMAPPort, requestedUsername,
		account.PasswordCiphertext, account.PasswordCiphertext, account.Enabled,
		nextAccountVersion, account.ID, accountVersion,
	)
	if err != nil {
		return domain.Account{}, fmt.Errorf("update account: %w", err)
	}
	if err := requireAffected(result, "account"); err != nil {
		return domain.Account{}, err
	}
	mailboxVersion := currentMailboxVersion
	if emailChanged || usernameChanged || mailboxSettingsChanged || receiveModeChanged || currentEnabled != account.Enabled ||
		requestedHost != strings.TrimSpace(currentHost) || account.IMAPPort != currentPort ||
		account.PasswordCiphertext != "" && account.PasswordCiphertext != currentPassword {
		mailboxVersion = nextAccountVersion
	}
	if err := s.upsertAccountMailboxSettingsTx(ctx, tx, account.ID, requestedMailboxType, requestedEmailSuffix, mailboxVersion); err != nil {
		return domain.Account{}, fmt.Errorf("update account mailbox settings: %w", err)
	}
	if err := s.saveAccountReceiveModeTx(ctx, tx, account.ID, requestedReceiveMode, nextAccountVersion); err != nil {
		return domain.Account{}, err
	}
	if account.AutoLogin != nil {
		if err := s.saveAccountAutoLoginConfigTx(ctx, tx, account.ID, *account.AutoLogin, requestedMailboxType); err != nil {
			return domain.Account{}, err
		}
	} else if appleIdentityChanged {
		if err := s.invalidateAccountAutoLoginIdentityTx(ctx, tx, account.ID); err != nil {
			return domain.Account{}, err
		}
	}
	if account.Proxy != nil {
		if err := s.saveAccountProxyConfigTx(ctx, tx, account.ID, *account.Proxy); err != nil {
			return domain.Account{}, err
		}
	}
	if !account.Enabled {
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM account_auto_login_states WHERE account_id = ?`, account.ID); err != nil {
			return domain.Account{}, err
		}
	}
	reenabled := !currentEnabled && account.Enabled
	if !account.Enabled {
		if _, err := s.txExecContext(ctx, tx, `INSERT INTO pool_suspended_members(alias_id,state,updated_at,paused_reason,paused_reason_updated_at)
			SELECT m.alias_id,`+poolSnapshotMemberStateSQL+`,m.updated_at,m.paused_reason,m.paused_reason_updated_at FROM pool_members m
			JOIN aliases al ON al.id=m.alias_id WHERE al.account_id=?
			ON CONFLICT(alias_id) DO NOTHING`, account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("snapshot pool members after account disable: %w", err)
		}
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM pool_members WHERE alias_id IN (
			SELECT al.id FROM aliases al WHERE al.account_id=?)`, account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("remove pool members after account disable: %w", err)
		}
		// A disabled primary account must not retain a live background creation
		// plan. Clearing future slots in this transaction prevents the worker
		// from making another remote request after the account update commits.
		if _, err := s.txExecContext(ctx, tx, `
			UPDATE alias_creation_schedules
			SET enabled = FALSE, planned_at_json = '[]', next_run_at = NULL, updated_at = ?
			WHERE account_id = ?`, timestamp(now), account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("disable alias creation after account update: %w", err)
		}
		if _, err := s.txExecContext(ctx, tx, `UPDATE alias_creation_jobs
			SET status='stopped', next_run_at=NULL, updated_at=?
			WHERE account_id=? AND status IN ('running','waiting')`, timestamp(now), account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("stop alias creation jobs after account disable: %w", err)
		}
	}
	if reenabled {
		if _, err := s.txExecContext(ctx, tx, `INSERT INTO pool_members(alias_id,state,updated_at,paused_reason,paused_reason_updated_at)
			SELECT m.alias_id,`+poolSnapshotMemberStateSQL+`,m.updated_at,m.paused_reason,m.paused_reason_updated_at
			FROM pool_suspended_members m JOIN aliases al ON al.id=m.alias_id
			WHERE al.account_id=? ON CONFLICT(alias_id) DO NOTHING`, account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("restore pool members after account re-enable: %w", err)
		}
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM pool_suspended_members WHERE alias_id IN (
			SELECT al.id FROM aliases al WHERE al.account_id=?)`, account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("clear pool member snapshot after account re-enable: %w", err)
		}
		if requestedMailboxType == domain.MailboxTypeICloud {
			var autoEnroll bool
			if err := s.txQueryRowContext(ctx, tx, `SELECT COALESCE((SELECT auto_enroll FROM pool_accounts WHERE account_id=?), FALSE)`, account.ID).Scan(&autoEnroll); err != nil {
				return domain.Account{}, fmt.Errorf("check auto-enroll after account re-enable: %w", err)
			}
			if autoEnroll {
				if _, err := s.enrollAccountPoolCandidatesTx(ctx, tx, account.ID, false); err != nil {
					return domain.Account{}, fmt.Errorf("auto-enroll missing aliases after account re-enable: %w", err)
				}
			}
		}
	}
	if requestedMailboxType == domain.MailboxTypeCustom {
		// A custom mailbox has no Apple Hide My Email session. If an existing
		// iCloud account is switched to custom mode, withdraw any persisted
		// Apple schedule before the update becomes visible to the worker.
		if _, err := s.txExecContext(ctx, tx, `
			UPDATE alias_creation_schedules
			SET enabled = FALSE, planned_at_json = '[]', next_run_at = NULL, updated_at = ?
			WHERE account_id = ?`, timestamp(now), account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("disable Apple alias creation after custom mailbox switch: %w", err)
		}
	}

	passwordChanged := account.PasswordCiphertext != "" && account.PasswordCiphertext != currentPassword
	endpointChanged := requestedHost != strings.TrimSpace(currentHost) || account.IMAPPort != currentPort
	if account.Enabled && (receiveModeChanged || passwordChanged || endpointChanged || usernameChanged || reenabled || requestedReceiveMode == domain.ReceiveModeNone) {
		if receiveModeChanged || passwordChanged || requestedReceiveMode == domain.ReceiveModeNone {
			if _, err := s.txExecContext(ctx, tx, `
				UPDATE accounts
				SET last_sync_status = CASE WHEN last_sync_status = 'error' THEN 'pending' ELSE last_sync_status END,
				    last_sync_error = ''
				WHERE id = ? AND (last_sync_status = 'error' OR last_sync_error <> '')`, account.ID); err != nil {
				return domain.Account{}, fmt.Errorf("clear stale sync error after account update: %w", err)
			}
		}
		if err := s.resetSelfHealTx(ctx, tx, account.ID, "account_updated", now.UTC()); err != nil {
			return domain.Account{}, fmt.Errorf("reset self-heal after account update: %w", err)
		}
	}
	mailboxSourceChanged := endpointChanged || usernameChanged
	if appleIdentityChanged {
		if _, err := s.txExecContext(ctx, tx, `UPDATE device_generations
			SET status='retired', encrypted_bundle='', updated_at=? WHERE account_id=?`, deviceFirstMillis(now), account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("retire device generations after Apple identity change: %w", err)
		}
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM apple_family_invitations WHERE organizer_account_id=? OR target_account_id=?`, account.ID, account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("invalidate family invitations: %w", err)
		}
		for _, table := range []string{"apple_family_snapshots", "apple_native_sessions", "apple_native_devices", "apple_store_sessions", "apple_aps_devices", "apple_device_list_snapshots"} {
			if _, err := s.txExecContext(ctx, tx, "DELETE FROM "+table+" WHERE account_id = ?", account.ID); err != nil {
				return domain.Account{}, fmt.Errorf("invalidate native Apple identity: %w", err)
			}
		}
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM apple_web_sessions WHERE account_id = ?`, account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("delete apple web session after mailbox identity change: %w", err)
		}
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM apple_account_sessions WHERE account_id = ?`, account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("delete Apple Account session after mailbox identity change: %w", err)
		}
	}
	var challengesExpired int64
	if appleIdentityChanged || !account.Enabled {
		if _, err := s.txExecContext(ctx, tx, `UPDATE capability_sessions
			SET status='revoked', next_retry_at=NULL, updated_at=? WHERE account_id=?`, deviceFirstMillis(now), account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("revoke account capabilities: %w", err)
		}
		res, err := s.txExecContext(ctx, tx, `UPDATE auth_challenges
			SET status='expired', resolved_at=? WHERE account_id=? AND status='pending'`, deviceFirstMillis(now), account.ID)
		if err != nil {
			return domain.Account{}, fmt.Errorf("expire account challenges: %w", err)
		}
		challengesExpired, _ = res.RowsAffected()
		if _, err := s.txExecContext(ctx, tx, `UPDATE account_jobs
			SET status='cancelled', locked_by='', locked_until=NULL, updated_at=?
			WHERE account_id=? AND status IN ('pending','running')`, deviceFirstMillis(now), account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("cancel account jobs: %w", err)
		}
	}
	if passwordChanged || reenabled || mailboxSourceChanged || emailChanged || receiveModeChanged {
		// The next sync establishes a new no-backfill boundary. Password rotation
		// and re-enabling preserve stored mail; changing the mailbox source clears
		// every UID-scoped projection below.
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM imap_sync_states WHERE account_id = ?`, account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("delete account IMAP sync state: %w", err)
		}
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM alias_imap_sync_states WHERE alias_id IN (SELECT id FROM aliases WHERE account_id = ?)`, account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("delete alias IMAP sync states: %w", err)
		}
		if mailboxSourceChanged {
			// UIDVALIDITY and UID are scoped to one mailbox source. Retaining
			// snapshots or consumption history across an endpoint or username
			// change could expose old mail or suppress unrelated mail with
			// matching UIDs.
			if _, err := s.txExecContext(ctx, tx, `
				DELETE FROM latest_messages
				WHERE alias_id IN (SELECT id FROM aliases WHERE account_id = ?)`, account.ID); err != nil {
				return domain.Account{}, fmt.Errorf("delete account mailbox snapshots: %w", err)
			}
			if _, err := s.txExecContext(ctx, tx, `
				DELETE FROM consumed_messages
				WHERE alias_id IN (SELECT id FROM aliases WHERE account_id = ?)`, account.ID); err != nil {
				return domain.Account{}, fmt.Errorf("delete account message consumption history: %w", err)
			}
			// Seen tasks contain UIDs from the old mailbox source and must not be
			// replayed against the newly configured mailbox.
			if _, err := s.txExecContext(ctx, tx, `DELETE FROM imap_seen_tasks WHERE account_id = ?`, account.ID); err != nil {
				return domain.Account{}, fmt.Errorf("delete account IMAP seen tasks: %w", err)
			}
			// The normalized v2 archive uses the upstream UID identity as an
			// account-scoped key. A different source may reuse the same values, so
			// remove the old generation and invalidate every public IMAPS mailbox.
			if _, err := s.txExecContext(ctx, tx, `DELETE FROM archived_messages WHERE account_id = ?`, account.ID); err != nil {
				return domain.Account{}, fmt.Errorf("delete account archived messages: %w", err)
			}
			if _, err := s.txExecContext(ctx, tx, `
				UPDATE aliases
				SET mailbox_uid_validity = CASE
						WHEN mailbox_uid_validity >= 4294967295 THEN 1
						ELSE mailbox_uid_validity + 1
					END,
					mailbox_uid_next = 1,
					updated_at = ?
				WHERE account_id = ?`, timestamp(now), account.ID); err != nil {
				return domain.Account{}, fmt.Errorf("reset alias mailbox generation: %w", err)
			}
		}
		if _, err := s.txExecContext(ctx, tx, `
			UPDATE aliases
			SET last_sync_status = ?, last_sync_error = '', last_synced_at = NULL, updated_at = ?
			WHERE account_id = ?
			  AND NOT (enabled = FALSE AND last_sync_error = ?)`,
			domain.SyncStatusPending, timestamp(now), account.ID,
			domain.AppleAliasConfirmationPending); err != nil {
			return domain.Account{}, fmt.Errorf("reset account alias statuses: %w", err)
		}
		if _, err := s.txExecContext(ctx, tx, `
			UPDATE accounts
			SET last_sync_status = ?, last_sync_error = '', last_synced_at = NULL, updated_at = ?
			WHERE id = ?`, domain.SyncStatusPending, nextAccountVersion, account.ID); err != nil {
			return domain.Account{}, fmt.Errorf("reset account sync status: %w", err)
		}
	}

	if err := s.syncAccountReceiverTx(ctx, tx, account.ID, requestedReceiveMode, requestedHost, account.IMAPPort, requestedUsername, account.PasswordCiphertext, receiver); err != nil {
		return domain.Account{}, err
	}
	quarantine := mailArchiveQuarantine{}
	var sourceAliases []int64
	if mailboxSourceChanged {
		sourceAliases, err = s.accountDeletionIDs(ctx, tx, `SELECT id FROM aliases WHERE account_id = ? ORDER BY id`, account.ID)
		if err != nil {
			return domain.Account{}, fmt.Errorf("read aliases for mailbox reset: %w", err)
		}
		quarantine, err = s.quarantineMailArchiveAccount(account.ID)
		if err != nil {
			return domain.Account{}, err
		}
	}
	if err := s.commitMailboxScopes(tx, sourceAliases, account.ID, nil); err != nil {
		_ = tx.Rollback()
		if restoreErr := quarantine.restore(); restoreErr != nil {
			return domain.Account{}, fmt.Errorf("commit account update: %w", errors.Join(err, restoreErr))
		}
		return domain.Account{}, fmt.Errorf("commit account update: %w", err)
	}
	s.markPoolEnrollDirty()
	if account.Enabled && !currentEnabled {
		s.NotifyAliasCreationSchedules()
	}
	quarantine.discard()
	if challengesExpired > 0 {
		s.PublishOperationalEvent("auth_challenge", "info", account.ID, s.now())
	}
	return s.getAccountAfterWrite(account.ID)
}

func (s *Store) upsertAccountMailboxSettingsTx(ctx context.Context, tx *sql.Tx, accountID int64, mailboxType, suffix string, updatedAt int64) error {
	mailboxType, suffix, err := normalizeAccountMailboxSettings(mailboxType, suffix)
	if err != nil {
		return err
	}
	_, err = s.txExecContext(ctx, tx, `
		INSERT INTO account_mailbox_settings(account_id, mailbox_type, email_suffix, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET
			mailbox_type = excluded.mailbox_type,
			email_suffix = excluded.email_suffix,
			updated_at = excluded.updated_at`,
		accountID, mailboxType, suffix, updatedAt, updatedAt,
	)
	return err
}

func (s *Store) aliasAddressIdentityConflictTx(ctx context.Context, tx *sql.Tx, address string) (bool, error) {
	var conflict bool
	err := s.txQueryRowContext(ctx, tx, `
		SELECT EXISTS(
			SELECT 1 FROM aliases WHERE address = ?
		)`, address,
	).Scan(&conflict)
	return conflict, err
}

func (s *Store) readAccountMailboxStateTx(ctx context.Context, tx *sql.Tx, accountID int64) (accountMailboxState, error) {
	var state accountMailboxState
	if err := s.txQueryRowContext(ctx, tx, `
		SELECT a.enabled,
		       COALESCE((SELECT mailbox_type FROM account_mailbox_settings
		           WHERE account_id = a.id), 'icloud'),
		       COALESCE((SELECT email_suffix FROM account_mailbox_settings
		           WHERE account_id = a.id), ''),
		       a.email, a.imap_username
		FROM accounts a WHERE a.id = ?`, accountID,
	).Scan(&state.Enabled, &state.MailboxType, &state.EmailSuffix, &state.Email, &state.IMAPUsername); err != nil {
		if err == sql.ErrNoRows {
			return accountMailboxState{}, ErrNotFound
		}
		return accountMailboxState{}, err
	}
	state.MailboxType = domain.NormalizeMailboxType(state.MailboxType)
	if state.MailboxType == domain.MailboxTypeCustom {
		suffix, err := domain.NormalizeEmailSuffix(state.EmailSuffix)
		if err != nil {
			return accountMailboxState{}, err
		}
		state.EmailSuffix = suffix
	} else {
		state.EmailSuffix = ""
	}
	return state, nil
}

func normalizeAccountMailboxSettings(mailboxType, suffix string) (string, string, error) {
	if strings.TrimSpace(mailboxType) == "" && strings.TrimSpace(suffix) != "" {
		mailboxType = domain.MailboxTypeCustom
	}
	mailboxType = domain.NormalizeMailboxType(mailboxType)
	if mailboxType == "" {
		return "", "", errors.New("invalid mailbox type")
	}
	if mailboxType == domain.MailboxTypeCustom {
		normalized, err := domain.NormalizeEmailSuffix(suffix)
		if err != nil {
			return "", "", err
		}
		suffix = normalized
	} else {
		suffix = ""
	}
	return mailboxType, suffix, nil
}

func (s *Store) FindExistingAccountAndAliasEmails(ctx context.Context, emails []string) (map[string]string, error) {
	found := make(map[string]string)
	seen := make(map[string]bool, len(emails))
	keys := make([]string, 0, len(emails))
	for _, email := range emails {
		key := domain.NormalizeEmail(sanitizePostgresText(email))
		if key != "" && !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return found, nil
	}
	rows, err := s.queryContext(ctx, `SELECT email, 'account' FROM accounts WHERE email=ANY(?::text[])
		UNION ALL SELECT address, 'alias' FROM aliases WHERE address=ANY(?::text[])`, keys, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var email, kind string
		if err := rows.Scan(&email, &kind); err != nil {
			return nil, err
		}
		email = domain.NormalizeEmail(email)
		if found[email] != "account" {
			found[email] = kind
		}
	}
	return found, rows.Err()
}

func (s *Store) CountAliasesByAccountIDs(ctx context.Context, accountIDs []int64) (map[int64]int, error) {
	counts := make(map[int64]int)
	ids := make([]int64, 0, len(accountIDs))
	for _, id := range accountIDs {
		if _, seen := counts[id]; id > 0 && !seen {
			counts[id] = 0
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return counts, nil
	}
	rows, err := s.queryContext(ctx, `SELECT account_id, COUNT(*) FROM aliases
		WHERE account_id=ANY(?::bigint[]) GROUP BY account_id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return nil, err
		}
		counts[id] = count
	}
	return counts, rows.Err()
}

// Close the row stream before issuing any writes on the transaction's connection.
func (s *Store) accountDeletionIDs(ctx context.Context, tx *sql.Tx, query string, accountID int64) ([]int64, error) {
	rows, err := s.txQueryContext(ctx, tx, query, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) DeleteAccount(ctx context.Context, id int64) (err error) {
	ctx = WithScopedMailboxInvalidation(ctx)
	unlockArchive := s.lockMailArchiveAccount(id)
	defer unlockArchive()
	quarantine, err := s.quarantineMailArchiveAccount(id)
	if err != nil {
		return err
	}
	committed := false
	var tx *sql.Tx
	defer func() {
		if committed {
			return
		}
		if tx != nil {
			_ = tx.Rollback()
		}
		if restoreErr := quarantine.restore(); restoreErr != nil {
			err = errors.Join(err, restoreErr)
		}
	}()
	tx, err = s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := s.lockPoolTx(ctx, tx); err != nil {
		return err
	}
	var lockedID int64
	if err := s.txQueryRowContext(ctx, tx, `SELECT id FROM accounts WHERE id = ? FOR UPDATE`, id).Scan(&lockedID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	aliases, err := s.accountDeletionIDs(ctx, tx, `SELECT id FROM aliases WHERE account_id = ? ORDER BY id`, id)
	if err != nil {
		return err
	}
	for _, aliasID := range aliases {
		if err := s.closeDeletedAliasPoolLeasesTx(ctx, tx, aliasID); err != nil {
			return err
		}
	}
	jobs, err := s.accountDeletionIDs(ctx, tx, `SELECT DISTINCT job_id FROM batch_job_items
		WHERE account_id = ? AND status IN ('pending','retry_wait') ORDER BY job_id`, id)
	if err != nil {
		return err
	}
	for _, jobID := range jobs {
		if err := s.txQueryRowContext(ctx, tx, `SELECT id FROM batch_jobs WHERE id = ? FOR UPDATE`, jobID).Scan(&lockedID); err != nil {
			return err
		}
		if _, err := s.txExecContext(ctx, tx, `UPDATE batch_job_items SET status='cancelled', locked_until=NULL,
			error_code='ACCOUNT_DELETED', error_message='关联账号已删除', updated_at=?
			WHERE job_id = ? AND account_id = ? AND status IN ('pending','retry_wait')`, timestamp(s.now()), jobID, id); err != nil {
			return err
		}
		if err := s.refreshBatchJob(ctx, tx, jobID); err != nil {
			return err
		}
	}
	if id >= 1 {
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM account_grants WHERE account_id = ?`, id); err != nil {
			return err
		}
	}
	result, err := s.txExecContext(ctx, tx, `DELETE FROM accounts WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete account: %w", err)
	}
	if err := requireAffected(result, "account"); err != nil {
		return err
	}
	if err := s.commitMailboxScopes(tx, aliases, id, nil); err != nil {
		return err
	}
	committed = true
	quarantine.discard()
	return nil
}

func (s *Store) SetAccountSyncStatus(
	ctx context.Context,
	id int64,
	status string,
	syncError string,
	syncedAt *time.Time,
) error {
	ctx = WithScopedMailboxInvalidation(ctx)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin account sync status update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	accountVersion, err := s.lockAccountVersionForUpdate(ctx, tx, id)
	if err != nil {
		return fmt.Errorf("lock account for sync status update: %w", err)
	}
	nextAccountVersion, err := s.nextAccountVersion(accountVersion)
	if err != nil {
		return fmt.Errorf("advance account version for sync status update: %w", err)
	}
	result, err := s.txExecContext(ctx, tx, `
		UPDATE accounts
		SET last_sync_status = ?, last_sync_error = ?, last_synced_at = ?, updated_at = ?
		WHERE id = ? AND updated_at = ?`,
		sanitizePostgresText(status), sanitizePostgresText(syncError),
		nullableTimestamp(syncedAt), nextAccountVersion, id, accountVersion,
	)
	if err != nil {
		return fmt.Errorf("set account sync status: %w", err)
	}
	if err := requireAffected(result, "account"); err != nil {
		return err
	}
	s.InvalidateAccountScope(id)
	defer s.InvalidateAccountScope(id)
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit account sync status update: %w", err)
	}
	return nil
}

func (s *Store) UpdateAccountSyncStatus(
	ctx context.Context,
	id int64,
	status string,
	syncError string,
	syncedAt *time.Time,
) error {
	return s.SetAccountSyncStatus(ctx, id, status, syncError, syncedAt)
}

// UpdateAccountRoleIfChanged updates accounts.account_role only when it differs
// from the normalized target role, advancing updated_at and invalidating caches.
func (s *Store) UpdateAccountRoleIfChanged(ctx context.Context, id int64, role string) (bool, error) {
	ctx = WithScopedMailboxInvalidation(ctx)
	if id < 1 {
		return false, ErrNotFound
	}
	targetRole := domain.NormalizeAccountRole(role)
	if targetRole == "" {
		return false, ErrInvalidAccountRole
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return false, fmt.Errorf("begin account role update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	accountVersion, err := s.lockAccountVersionForUpdate(ctx, tx, id)
	if err != nil {
		return false, fmt.Errorf("lock account for role update: %w", err)
	}
	var currentRole string
	if err := s.txQueryRowContext(ctx, tx, `SELECT account_role FROM accounts WHERE id = ?`, id).Scan(&currentRole); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrNotFound
		}
		return false, fmt.Errorf("read account role: %w", err)
	}
	if domain.NormalizeAccountRole(currentRole) == targetRole {
		return false, nil
	}
	nextAccountVersion, err := s.nextAccountVersion(accountVersion)
	if err != nil {
		return false, fmt.Errorf("advance account version for role update: %w", err)
	}
	result, err := s.txExecContext(ctx, tx, `
		UPDATE accounts SET account_role = ?, updated_at = ?
		WHERE id = ? AND updated_at = ?`,
		targetRole, nextAccountVersion, id, accountVersion,
	)
	if err != nil {
		return false, fmt.Errorf("update account role: %w", err)
	}
	if err := requireAffected(result, "account"); err != nil {
		return false, err
	}
	if err := s.commitMailboxScopes(tx, nil, id, nil); err != nil {
		return false, fmt.Errorf("commit account role update: %w", err)
	}
	return true, nil
}
