package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"icloud-api/internal/domain"
)

const (
	AppleAppPasswordStatusActive            = "active"
	AppleAppPasswordStatusCreationUncertain = "creation_uncertain"
	AppleAppPasswordStatusRevoked           = "revoked"

	maxAppleAppPasswordLabelRunes = 64
	// A crashed creator leaves a barrier. Only a fresh remote list can
	// reconcile it after the in-flight request window has elapsed.
	appleAppPasswordReservationWindow = 15 * time.Minute
)

var (
	// ErrAppleAppPasswordUncertainPending blocks creating a new app-specific
	// password until existing creation_uncertain rows are reconciled via a
	// read-only ListAppPasswords call.
	ErrAppleAppPasswordUncertainPending = errors.New("apple app password creation_uncertain requires reconciliation")
	// ErrAppleAppPasswordRowCipherRequired reports that row-bound encryption is
	// not configured on Store.
	ErrAppleAppPasswordRowCipherRequired = errors.New("row cipher is required for apple app passwords")
	ErrAppleAppPasswordIdentityChanged   = errors.New("apple app password account identity changed")
)

// AppleAppPassword represents one managed Apple app-specific password record.
// Plaintext and ciphertext are intentionally omitted from this model.
type AppleAppPassword struct {
	ID            int64
	AccountID     int64
	Label         string
	RemoteTokenID string
	MaskedHint    string
	Status        string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// AppleAppPasswordRemoteItem carries read-only metadata returned by Apple's
// ListAppPasswords endpoint for reconciling creation_uncertain rows.
type AppleAppPasswordRemoteItem struct {
	ID        string
	Label     string
	CreatedAt time.Time
}

// AppleAppPasswordReconcileResult summarizes how many creation_uncertain rows
// were reconciled against Apple's read-only list.
type AppleAppPasswordReconcileResult struct {
	ResolvedActive  int
	ResolvedRevoked int
}

func (s *Store) migrateAppleAppPasswords(ctx context.Context, tx *sql.Tx) error {
	tableExists, err := s.pgTableExists(ctx, tx, "apple_app_passwords")
	if err != nil {
		return err
	}
	if !tableExists {
		pk := "BIGSERIAL PRIMARY KEY"
		if _, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS apple_app_passwords (
			id `+pk+`,
			account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			login_id_snapshot TEXT NOT NULL DEFAULT '',
			dsid_snapshot TEXT NOT NULL DEFAULT '',
			reserved_until BIGINT NOT NULL DEFAULT 0,
			label TEXT NOT NULL,
			remote_token_id TEXT NOT NULL DEFAULT '',
			password_enc TEXT NOT NULL DEFAULT '',
			masked_hint TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL CHECK(status IN ('active','creation_uncertain','revoked')),
			created_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL
		)`); err != nil {
			return err
		}
	}
	idxExists, err := s.pgIndexExists(ctx, tx, "apple_app_passwords", "apple_app_passwords_account_status_idx")
	if err != nil {
		return err
	}
	if !idxExists {
		if _, err := s.txExecContext(ctx, tx, `CREATE INDEX IF NOT EXISTS apple_app_passwords_account_status_idx ON apple_app_passwords(account_id, status, id)`); err != nil {
			return err
		}
	}
	hasLoginIDSnapshot, err := s.pgColumnExists(ctx, tx, "apple_app_passwords", "login_id_snapshot")
	if err != nil {
		return err
	}
	if !hasLoginIDSnapshot {
		if _, err := s.txExecContext(ctx, tx, `DO $$ BEGIN
			IF NOT EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_schema = current_schema()
				  AND table_name = 'apple_app_passwords'
				  AND column_name = 'login_id_snapshot'
			) THEN
				ALTER TABLE apple_app_passwords ADD COLUMN login_id_snapshot TEXT NOT NULL DEFAULT '';
				UPDATE apple_app_passwords SET login_id_snapshot = COALESCE((
					SELECT `+accountLoginSQLExpr+` FROM accounts a WHERE a.id=apple_app_passwords.account_id
					AND a.updated_at <= apple_app_passwords.created_at), '');
			END IF;
		END $$`); err != nil {
			return err
		}
	}
	for _, col := range []struct {
		name string
		ddl  string
	}{
		{"dsid_snapshot", `ALTER TABLE apple_app_passwords ADD COLUMN IF NOT EXISTS dsid_snapshot TEXT NOT NULL DEFAULT ''`},
		{"reserved_until", `ALTER TABLE apple_app_passwords ADD COLUMN IF NOT EXISTS reserved_until BIGINT NOT NULL DEFAULT 0`},
	} {
		exists, err := s.pgColumnExists(ctx, tx, "apple_app_passwords", col.name)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if _, err := s.txExecContext(ctx, tx, col.ddl); err != nil {
			return err
		}
	}
	return nil
}

func normalizeAppleAppPasswordLabel(raw string) (string, error) {
	label := strings.TrimSpace(raw)
	if label == "" || !utf8.ValidString(label) {
		return "", ErrAppPasswordInput
	}
	n := utf8.RuneCountInString(label)
	if n < 1 || n > maxAppleAppPasswordLabelRunes {
		return "", ErrAppPasswordInput
	}
	for _, r := range label {
		if unicode.IsControl(r) {
			return "", ErrAppPasswordInput
		}
	}
	return label, nil
}

func maskAppleAppPassword(secret string) string {
	chars := []rune(strings.TrimSpace(secret))
	if len(chars) <= 4 {
		return "****"
	}
	return "****" + string(chars[len(chars)-4:])
}

const appleAppPasswordSelectColumns = `id, account_id, label, remote_token_id, masked_hint, status, created_at, updated_at`

type appPasswordIdentity struct {
	login string
	dsid  string
}

const (
	appleAppPasswordVisible        = `login_id_snapshot=? AND dsid_snapshot=?`
	appleAppPasswordUncertainMatch = `((login_id_snapshot=? AND (dsid_snapshot=? OR dsid_snapshot='' OR ?='')) OR (login_id_snapshot='' AND dsid_snapshot=''))`
)

// Only authenticated, account-bound sessions can supply a DSID. An absent
// DSID is a distinct snapshot, never a wildcard for a known Apple identity.
func (s *Store) appleAppPasswordIdentity(ctx context.Context, tx *sql.Tx, accountID int64) (appPasswordIdentity, error) {
	var identity appPasswordIdentity
	var mailbox, native, web string
	err := s.txQueryRowContext(ctx, tx, `SELECT `+accountLoginSQLExpr+`, COALESCE(m.mailbox_type,'icloud'),
		COALESCE(n.session_ciphertext,''), COALESCE(w.session_ciphertext,'')
		FROM accounts a LEFT JOIN account_mailbox_settings m ON m.account_id=a.id
		LEFT JOIN apple_native_sessions n ON n.account_id=a.id AND n.status='authenticated'
		LEFT JOIN apple_web_sessions w ON w.account_id=a.id AND w.authenticated=TRUE
		WHERE a.id=?`, accountID).Scan(&identity.login, &mailbox, &native, &web)
	if errors.Is(err, sql.ErrNoRows) {
		return identity, ErrNotFound
	}
	if err != nil {
		return identity, err
	}
	if mailbox != domain.MailboxTypeICloud || identity.login == "" {
		return identity, ErrICloudMailboxRequired
	}
	if native != "" {
		c, ok := s.rowCipher.(interface {
			DecryptNativeSession(int64, string, ...string) (domain.NativeSessionSecrets, error)
		})
		if !ok {
			return identity, ErrAppleAppPasswordRowCipherRequired
		}
		session, err := c.DecryptNativeSession(accountID, native, identity.login)
		if err != nil {
			return identity, ErrAppleAppPasswordIdentityChanged
		}
		identity.dsid = strings.TrimSpace(session.DSID)
	}
	if web != "" {
		c, ok := s.rowCipher.(appleStoreFrameworkRowCipher)
		if !ok {
			return identity, ErrAppleAppPasswordRowCipherRequired
		}
		plain, err := c.DecryptAppleSessionForAccount(accountID, identity.login, "icloud_web", web)
		var session struct {
			DSID string `json:"dsid"`
		}
		if err != nil || json.Unmarshal([]byte(plain), &session) != nil {
			return identity, ErrAppleAppPasswordIdentityChanged
		}
		if dsid := strings.TrimSpace(session.DSID); dsid != "" {
			if identity.dsid != "" && identity.dsid != dsid {
				return identity, ErrAppleAppPasswordIdentityChanged
			}
			identity.dsid = dsid
		}
	}
	return identity, nil
}

func (s *Store) lockAppleAppPasswordLogin(ctx context.Context, tx *sql.Tx, accountID int64) (appPasswordIdentity, error) {
	if err := s.lockAccountForUpdate(ctx, tx, accountID); err != nil {
		return appPasswordIdentity{}, err
	}
	return s.appleAppPasswordIdentity(ctx, tx, accountID)
}

func (s *Store) appleAppPasswordRead(ctx context.Context, accountID int64) (*sql.Tx, appPasswordIdentity, error) {
	opts := &sql.TxOptions{ReadOnly: true}
	opts.Isolation = sql.LevelRepeatableRead
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return nil, appPasswordIdentity{}, err
	}
	identity, err := s.appleAppPasswordIdentity(ctx, tx, accountID)
	if err != nil {
		tx.Rollback()
		return nil, identity, err
	}
	return tx, identity, nil
}

func scanAppleAppPassword(row rowScanner) (AppleAppPassword, error) {
	var item AppleAppPassword
	var created, updated int64
	if err := row.Scan(
		&item.ID,
		&item.AccountID,
		&item.Label,
		&item.RemoteTokenID,
		&item.MaskedHint,
		&item.Status,
		&created,
		&updated,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AppleAppPassword{}, ErrNotFound
		}
		return AppleAppPassword{}, err
	}
	item.CreatedAt = timeFromTimestamp(created)
	item.UpdatedAt = timeFromTimestamp(updated)
	return item, nil
}

// ListAppleAppPasswords returns metadata and masked hints only (never plaintext or ciphertext).
func (s *Store) ListAppleAppPasswords(ctx context.Context, accountID int64) ([]AppleAppPassword, error) {
	if accountID < 1 {
		return nil, ErrAppPasswordInput
	}
	tx, identity, err := s.appleAppPasswordRead(ctx, accountID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := s.txQueryContext(
		ctx, tx,
		`SELECT `+appleAppPasswordSelectColumns+` FROM apple_app_passwords WHERE account_id = ? AND (`+appleAppPasswordVisible+` OR (status='creation_uncertain' AND `+appleAppPasswordUncertainMatch+`)) ORDER BY id ASC`,
		accountID, identity.login, identity.dsid, identity.login, identity.dsid, identity.dsid,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]AppleAppPassword, 0)
	for rows.Next() {
		item, scanErr := scanAppleAppPassword(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// HasUncertainAppleAppPassword reports whether accountID has any unresolved
// creation_uncertain records blocking new creation attempts.
func (s *Store) HasUncertainAppleAppPassword(ctx context.Context, accountID int64) (bool, error) {
	if accountID < 1 {
		return false, ErrAppPasswordInput
	}
	tx, identity, err := s.appleAppPasswordRead(ctx, accountID)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var count int
	if err := s.txQueryRowContext(
		ctx, tx,
		`SELECT COUNT(1) FROM apple_app_passwords WHERE account_id = ? AND status = ? AND `+appleAppPasswordUncertainMatch,
		accountID,
		AppleAppPasswordStatusCreationUncertain, identity.login, identity.dsid, identity.dsid,
	).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

func appleAppPasswordChannel(dsid string) string {
	return "apple_app_password:" + dsid
}

func decryptAppleAppPasswordSnapshot(cipher RowCipher, accountID int64, login, dsid, enc string) (string, error) {
	if strings.HasPrefix(enc, "app2.") && dsid == "" {
		return cipher.DecryptAppPassword(accountID, enc)
	}
	c, ok := cipher.(appleStoreFrameworkRowCipher)
	if !ok || !strings.HasPrefix(enc, "as2.") || login == "" {
		return "", ErrAppPasswordInput
	}
	return c.DecryptAppleSessionForAccount(accountID, login, appleAppPasswordChannel(dsid), enc)
}

func (s *Store) encryptAppleAppPassword(accountID int64, identity appPasswordIdentity, secret string) (string, string, error) {
	if s.rowCipher == nil {
		return "", "", ErrAppleAppPasswordRowCipherRequired
	}
	secret = strings.TrimSpace(secret)
	if accountID < 1 || secret == "" || !utf8.ValidString(secret) || strings.ContainsRune(secret, 0) {
		return "", "", ErrAppPasswordInput
	}
	c, ok := s.rowCipher.(appleStoreFrameworkRowCipher)
	if !ok || identity.login == "" {
		return "", "", ErrAppleAppPasswordRowCipherRequired
	}
	enc, err := c.EncryptAppleSessionForAccount(accountID, identity.login, appleAppPasswordChannel(identity.dsid), secret)
	if err != nil {
		return "", "", err
	}
	return enc, maskAppleAppPassword(secret), nil
}

func (s *Store) CreateAppleAppPassword(ctx context.Context, accountID int64, label, remoteTokenID, plaintextPassword string) (AppleAppPassword, error) {
	return s.insertAppleAppPassword(ctx, AppleAppPassword{
		AccountID: accountID, Label: label, RemoteTokenID: strings.TrimSpace(sanitizePostgresText(remoteTokenID)),
		Status: AppleAppPasswordStatusActive,
	}, plaintextPassword, "")
}

// RecordUncertainAppleAppPassword records an already attempted creation.
func (s *Store) RecordUncertainAppleAppPassword(ctx context.Context, accountID int64, label string) (AppleAppPassword, error) {
	return s.insertAppleAppPassword(ctx, AppleAppPassword{
		AccountID: accountID, Label: label, MaskedHint: "****", Status: AppleAppPasswordStatusCreationUncertain,
	}, "", "")
}

// ReserveAppleAppPassword commits the barrier before the caller contacts Apple.
func (s *Store) ReserveAppleAppPassword(ctx context.Context, account domain.Account, label string) (AppleAppPassword, error) {
	if account.LoginID() == "" {
		return AppleAppPassword{}, ErrAppPasswordInput
	}
	if s.rowCipher == nil {
		return AppleAppPassword{}, ErrAppleAppPasswordRowCipherRequired
	}
	return s.insertAppleAppPassword(ctx, AppleAppPassword{
		AccountID: account.ID, Label: label, MaskedHint: "****", Status: AppleAppPasswordStatusCreationUncertain,
	}, "", account.LoginID())
}

func (s *Store) insertAppleAppPassword(ctx context.Context, item AppleAppPassword, secret, expectedLogin string) (AppleAppPassword, error) {
	if item.AccountID < 1 {
		return AppleAppPassword{}, ErrAppPasswordInput
	}
	label, err := normalizeAppleAppPasswordLabel(item.Label)
	if err != nil {
		return AppleAppPassword{}, err
	}
	unlock := s.lockMailArchiveAccount(item.AccountID)
	defer unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AppleAppPassword{}, err
	}
	defer tx.Rollback()
	identity, err := s.lockAppleAppPasswordLogin(ctx, tx, item.AccountID)
	if err != nil {
		return AppleAppPassword{}, err
	}
	if expectedLogin != "" && expectedLogin != identity.login {
		return AppleAppPassword{}, ErrAppleAppPasswordIdentityChanged
	}
	var enc string
	if item.Status == AppleAppPasswordStatusActive {
		enc, item.MaskedHint, err = s.encryptAppleAppPassword(item.AccountID, identity, secret)
		if err != nil {
			return AppleAppPassword{}, err
		}
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, enc); err != nil {
			return AppleAppPassword{}, err
		}
	}
	// The account write lock serializes the check and insert across processes.
	if expectedLogin != "" || item.Status == AppleAppPasswordStatusActive {
		var pending bool
		if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM apple_app_passwords
			WHERE account_id=? AND `+appleAppPasswordUncertainMatch+` AND status='creation_uncertain')`, item.AccountID, identity.login, identity.dsid, identity.dsid).Scan(&pending); err != nil {
			return AppleAppPassword{}, err
		}
		if pending {
			return AppleAppPassword{}, ErrAppleAppPasswordUncertainPending
		}
	}
	now := s.now().UTC()
	var reservedUntil int64
	if expectedLogin != "" {
		reservedUntil = timestamp(now.Add(appleAppPasswordReservationWindow))
	}
	item.Label, item.CreatedAt, item.UpdatedAt = label, now, now
	if err := s.txQueryRowContext(ctx, tx, `INSERT INTO apple_app_passwords
		(account_id, login_id_snapshot, dsid_snapshot, label, remote_token_id, password_enc, masked_hint, status, created_at, updated_at, reserved_until)
		VALUES(?,?,?,?,?,?,?,?,?,?,?) RETURNING id`, item.AccountID, identity.login, identity.dsid, label, item.RemoteTokenID, enc, item.MaskedHint,
		item.Status, timestamp(now), timestamp(now), reservedUntil).Scan(&item.ID); err != nil {
		return AppleAppPassword{}, err
	}
	if err := tx.Commit(); err != nil {
		return AppleAppPassword{}, err
	}
	return item, nil
}

const appleAppPasswordReservationWhere = ` WHERE account_id=? AND id=? AND login_id_snapshot=? AND dsid_snapshot=?
	AND status='creation_uncertain' AND reserved_until>0 AND password_enc=''`

// CompleteAppleAppPassword replaces just the caller's reservation, preserving its ID and label.
func (s *Store) CompleteAppleAppPassword(ctx context.Context, accountID, reservationID int64, remoteTokenID, plaintextPassword string) (AppleAppPassword, error) {
	return s.finishAppleAppPasswordReservation(ctx, accountID, reservationID, AppleAppPasswordStatusActive,
		strings.TrimSpace(sanitizePostgresText(remoteTokenID)), plaintextPassword)
}

func (s *Store) MarkAppleAppPasswordUncertain(ctx context.Context, accountID, reservationID int64) error {
	_, err := s.finishAppleAppPasswordReservation(ctx, accountID, reservationID, AppleAppPasswordStatusCreationUncertain, "", "")
	return err
}

// CancelAppleAppPasswordReservation is for a confirmed non-creation only.
func (s *Store) CancelAppleAppPasswordReservation(ctx context.Context, accountID, reservationID int64) error {
	_, err := s.finishAppleAppPasswordReservation(ctx, accountID, reservationID, AppleAppPasswordStatusRevoked, "", "")
	return err
}

func (s *Store) finishAppleAppPasswordReservation(ctx context.Context, accountID, reservationID int64, status, remoteID, secret string) (AppleAppPassword, error) {
	if accountID < 1 || reservationID < 1 {
		return AppleAppPassword{}, ErrAppPasswordInput
	}
	unlock := s.lockMailArchiveAccount(accountID)
	defer unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AppleAppPassword{}, err
	}
	defer tx.Rollback()
	identity, err := s.lockAppleAppPasswordLogin(ctx, tx, accountID)
	if err != nil {
		return AppleAppPassword{}, err
	}
	var item AppleAppPassword
	switch status {
	case AppleAppPasswordStatusActive:
		enc, hint, encryptErr := s.encryptAppleAppPassword(accountID, identity, secret)
		if encryptErr != nil {
			return AppleAppPassword{}, encryptErr
		}
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, enc); err != nil {
			return AppleAppPassword{}, err
		}
		item, err = scanAppleAppPassword(s.txQueryRowContext(ctx, tx, `UPDATE apple_app_passwords SET
			remote_token_id=?, password_enc=?, masked_hint=?, status='active', reserved_until=0, updated_at=?`+
			appleAppPasswordReservationWhere+` RETURNING `+appleAppPasswordSelectColumns,
			remoteID, enc, hint, timestamp(s.now()), accountID, reservationID, identity.login, identity.dsid))
	case AppleAppPasswordStatusCreationUncertain, AppleAppPasswordStatusRevoked:
		query := `DELETE FROM apple_app_passwords`
		var args []any
		if status == AppleAppPasswordStatusCreationUncertain {
			query = `UPDATE apple_app_passwords SET reserved_until=0, updated_at=?`
			args = append(args, timestamp(s.now()))
		}
		result, execErr := s.txExecContext(ctx, tx, query+appleAppPasswordReservationWhere, append(args, accountID, reservationID, identity.login, identity.dsid)...)
		if execErr != nil {
			return AppleAppPassword{}, execErr
		}
		err = requireAffected(result, "apple app password reservation")
	default:
		return AppleAppPassword{}, ErrAppPasswordInput
	}
	if err != nil {
		return AppleAppPassword{}, err
	}
	if err := tx.Commit(); err != nil {
		return AppleAppPassword{}, err
	}
	return item, nil
}

// ReconcileUncertainAppleAppPasswords reconciles the current login's pending rows.
func (s *Store) ReconcileUncertainAppleAppPasswords(
	ctx context.Context,
	accountID int64,
	remoteItems []AppleAppPasswordRemoteItem,
) (AppleAppPasswordReconcileResult, error) {
	return s.reconcileAppleAppPasswords(ctx, accountID, "", remoteItems, s.now())
}

// ReconcileUncertainAppleAppPasswordsForAccount fences a remote response by
// the requesting identity and the instant immediately before the list call.
func (s *Store) ReconcileUncertainAppleAppPasswordsForAccount(ctx context.Context, account domain.Account, remoteItems []AppleAppPasswordRemoteItem, started time.Time) (AppleAppPasswordReconcileResult, error) {
	if account.LoginID() == "" || started.IsZero() {
		return AppleAppPasswordReconcileResult{}, ErrAppPasswordInput
	}
	return s.reconcileAppleAppPasswords(ctx, account.ID, account.LoginID(), remoteItems, started)
}

func (s *Store) reconcileAppleAppPasswords(ctx context.Context, accountID int64, expectedLogin string, remoteItems []AppleAppPasswordRemoteItem, started time.Time) (AppleAppPasswordReconcileResult, error) {
	if accountID < 1 {
		return AppleAppPasswordReconcileResult{}, ErrAppPasswordInput
	}

	unlock := s.lockMailArchiveAccount(accountID)
	defer unlock()

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return AppleAppPasswordReconcileResult{}, err
	}
	defer func() { _ = tx.Rollback() }()

	identity, err := s.lockAppleAppPasswordLogin(ctx, tx, accountID)
	if err != nil {
		return AppleAppPasswordReconcileResult{}, err
	}
	if expectedLogin != "" && expectedLogin != identity.login {
		return AppleAppPasswordReconcileResult{}, ErrAppleAppPasswordIdentityChanged
	}

	usedRemoteIDs := make(map[string]struct{})
	existingRows, err := s.txQueryContext(
		ctx,
		tx,
		`SELECT remote_token_id FROM apple_app_passwords WHERE account_id = ? AND `+appleAppPasswordUncertainMatch+` AND remote_token_id <> ''`,
		accountID, identity.login, identity.dsid, identity.dsid,
	)
	if err != nil {
		return AppleAppPasswordReconcileResult{}, err
	}
	for existingRows.Next() {
		var rid string
		if scanErr := existingRows.Scan(&rid); scanErr != nil {
			existingRows.Close()
			return AppleAppPasswordReconcileResult{}, scanErr
		}
		usedRemoteIDs[strings.TrimSpace(rid)] = struct{}{}
	}
	if err := existingRows.Err(); err != nil {
		existingRows.Close()
		return AppleAppPasswordReconcileResult{}, err
	}
	existingRows.Close()

	type uncertainRow struct {
		id    int64
		label string
	}
	uncertainRows, err := s.txQueryContext(
		ctx,
		tx,
		`SELECT id, label FROM apple_app_passwords WHERE account_id=? AND `+appleAppPasswordUncertainMatch+` AND status=?
		 AND reserved_until<=? AND updated_at<=? ORDER BY id ASC`,
		accountID, identity.login, identity.dsid, identity.dsid, AppleAppPasswordStatusCreationUncertain, timestamp(started), timestamp(started),
	)
	if err != nil {
		return AppleAppPasswordReconcileResult{}, err
	}
	var pending []uncertainRow
	for uncertainRows.Next() {
		var row uncertainRow
		if scanErr := uncertainRows.Scan(&row.id, &row.label); scanErr != nil {
			uncertainRows.Close()
			return AppleAppPasswordReconcileResult{}, scanErr
		}
		pending = append(pending, row)
	}
	if err := uncertainRows.Err(); err != nil {
		uncertainRows.Close()
		return AppleAppPasswordReconcileResult{}, err
	}
	uncertainRows.Close()

	if len(pending) == 0 {
		return AppleAppPasswordReconcileResult{}, tx.Commit()
	}

	consumedRemoteIdx := make(map[int]struct{}, len(remoteItems))
	nowTS := timestamp(s.now().UTC())
	var result AppleAppPasswordReconcileResult

	for _, row := range pending {
		matchedIdx := -1
		for i, remote := range remoteItems {
			if _, taken := consumedRemoteIdx[i]; taken {
				continue
			}
			rid := strings.TrimSpace(remote.ID)
			if rid != "" {
				if _, used := usedRemoteIDs[rid]; used {
					continue
				}
			}
			if strings.EqualFold(strings.TrimSpace(remote.Label), strings.TrimSpace(row.label)) {
				matchedIdx = i
				break
			}
		}

		if matchedIdx >= 0 {
			consumedRemoteIdx[matchedIdx] = struct{}{}
			rid := strings.TrimSpace(sanitizePostgresText(remoteItems[matchedIdx].ID))
			if rid != "" {
				usedRemoteIDs[rid] = struct{}{}
			}
			if _, err := s.txExecContext(
				ctx,
				tx,
				`UPDATE apple_app_passwords SET remote_token_id=?, status=?, login_id_snapshot=CASE WHEN login_id_snapshot='' THEN ? ELSE login_id_snapshot END, dsid_snapshot=CASE WHEN dsid_snapshot='' THEN ? ELSE dsid_snapshot END, updated_at=?, reserved_until=0
				 WHERE id=? AND account_id=? AND `+appleAppPasswordUncertainMatch+` AND status='creation_uncertain'`,
				rid,
				AppleAppPasswordStatusActive,
				identity.login,
				identity.dsid,
				nowTS,
				row.id,
				accountID,
				identity.login, identity.dsid, identity.dsid,
			); err != nil {
				return AppleAppPasswordReconcileResult{}, err
			}
			result.ResolvedActive++
		} else {
			if _, err := s.txExecContext(
				ctx,
				tx,
				`UPDATE apple_app_passwords SET status=?, login_id_snapshot=CASE WHEN login_id_snapshot='' THEN ? ELSE login_id_snapshot END, dsid_snapshot=CASE WHEN dsid_snapshot='' THEN ? ELSE dsid_snapshot END, updated_at=?, reserved_until=0
				 WHERE id=? AND account_id=? AND `+appleAppPasswordUncertainMatch+` AND status='creation_uncertain'`,
				AppleAppPasswordStatusRevoked,
				identity.login,
				identity.dsid,
				nowTS,
				row.id,
				accountID,
				identity.login, identity.dsid, identity.dsid,
			); err != nil {
				return AppleAppPasswordReconcileResult{}, err
			}
			result.ResolvedRevoked++
		}
	}

	if err := tx.Commit(); err != nil {
		return AppleAppPasswordReconcileResult{}, err
	}
	return result, nil
}

// DecryptAppleAppPassword decrypts one stored password_enc using the account-bound
// row_cipher AAD. Decryption fails if the ciphertext is moved across accounts.
func (s *Store) DecryptAppleAppPassword(ctx context.Context, accountID, recordID int64) (string, error) {
	if accountID < 1 || recordID < 1 {
		return "", ErrAppPasswordInput
	}
	if s.rowCipher == nil {
		return "", ErrAppleAppPasswordRowCipherRequired
	}
	tx, identity, err := s.appleAppPasswordRead(ctx, accountID)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var enc string
	if err := s.txQueryRowContext(
		ctx, tx,
		`SELECT password_enc FROM apple_app_passwords WHERE id=? AND account_id=? AND status='active' AND `+appleAppPasswordVisible,
		recordID,
		accountID, identity.login, identity.dsid,
	).Scan(&enc); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", err
	}
	if strings.TrimSpace(enc) == "" {
		return "", ErrNotFound
	}
	return decryptAppleAppPasswordSnapshot(s.rowCipher, accountID, identity.login, identity.dsid, enc)
}
