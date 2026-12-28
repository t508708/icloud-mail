package store

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"icloud-api/internal/domain"
)

type AppleStoreSession struct {
	AccountID                 int64
	AppleID                   string
	AccountEmail              string
	GUID                      string
	StoreFront                string
	Pod                       string
	Currency                  string
	Status                    string
	Ciphertext                string
	FrameworkState            string
	FrameworkStateEnc         string
	LastErrorCode             string
	LastErrorMessage          string
	UpdatedAt                 time.Time
	ExpectedAutoLoginRevision int64
	ExpectedCiphertext        *string
}

const storeFrameworkStateChannel = "store_framework_state"

type appleStoreFrameworkRowCipher interface {
	EncryptAppleSessionForAccount(accountID int64, loginID, channel, plaintext string) (string, error)
	DecryptAppleSessionForAccount(accountID int64, loginID, channel, ciphertext string) (string, error)
}

func validStoreFrameworkCiphertext(ct string) bool {
	return strings.HasPrefix(ct, "as2.") || strings.HasPrefix(ct, "as1.") ||
		strings.HasPrefix(ct, "al2.") || strings.HasPrefix(ct, "al1.")
}

func (s *Store) encryptStoreFrameworkState(accountID int64, appleID, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if s.rowCipher == nil {
		return "", errors.New("row cipher required for store framework state")
	}
	login := strings.ToLower(strings.TrimSpace(appleID))
	if login == "" || accountID <= 0 {
		return "", errors.New("invalid store framework state binding")
	}
	if rc, ok := s.rowCipher.(appleStoreFrameworkRowCipher); ok {
		return rc.EncryptAppleSessionForAccount(accountID, login, storeFrameworkStateChannel, plaintext)
	}
	return s.rowCipher.EncryptAutoLoginCredentialsV2(accountID, storeFrameworkStateChannel+":"+login, []byte(plaintext))
}

func (s *Store) decryptStoreFrameworkState(accountID int64, appleID, ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	if s.rowCipher == nil {
		return "", errors.New("row cipher required for store framework state")
	}
	login := strings.ToLower(strings.TrimSpace(appleID))
	if strings.HasPrefix(ciphertext, "as2.") || strings.HasPrefix(ciphertext, "as1.") {
		if rc, ok := s.rowCipher.(appleStoreFrameworkRowCipher); ok {
			return rc.DecryptAppleSessionForAccount(accountID, login, storeFrameworkStateChannel, ciphertext)
		}
		return "", errors.New("row cipher cannot decrypt store framework state envelope")
	}
	if strings.HasPrefix(ciphertext, "al2.") || strings.HasPrefix(ciphertext, "al1.") {
		plain, err := s.rowCipher.DecryptAutoLoginCredentialsV2(accountID, storeFrameworkStateChannel+":"+login, ciphertext)
		if err != nil {
			return "", err
		}
		defer clear(plain)
		return string(plain), nil
	}
	return "", errors.New("unexpected store framework state envelope")
}

func (s *Store) GetAppleStoreSession(ctx context.Context, accountID int64) (AppleStoreSession, error) {
	var session AppleStoreSession
	var updated int64
	var fwEnc sql.NullString
	err := s.queryRowContext(ctx, `SELECT account_id,apple_id,guid,store_front,pod,currency,status,
		encrypted_payload,store_framework_state_enc,last_error_code,last_error_message,updated_at FROM apple_store_sessions WHERE account_id=?`, accountID).
		Scan(&session.AccountID, &session.AppleID, &session.GUID, &session.StoreFront, &session.Pod, &session.Currency,
			&session.Status, &session.Ciphertext, &fwEnc, &session.LastErrorCode, &session.LastErrorMessage, &updated)
	session.UpdatedAt = timeFromTimestamp(updated)
	if err != nil {
		return session, err
	}
	if fwEnc.Valid && fwEnc.String != "" {
		session.FrameworkStateEnc = fwEnc.String
		if s.rowCipher == nil {
			return session, errors.New("row cipher required for store framework state")
		}
		plain, decErr := s.decryptStoreFrameworkState(session.AccountID, session.AppleID, fwEnc.String)
		if decErr != nil {
			return session, fmt.Errorf("decrypt store framework state: %w", decErr)
		}
		session.FrameworkState = plain
	}
	return session, nil
}

func (s *Store) SaveAppleStoreSession(ctx context.Context, session AppleStoreSession, revision int64) error {
	session.AppleID = strings.ToLower(strings.TrimSpace(session.AppleID))
	if session.AppleID == "" || len(session.GUID) != 12 ||
		(!strings.HasPrefix(session.Ciphertext, "ast1.") && !strings.HasPrefix(session.Ciphertext, "ast2.")) || session.Status != "authenticated" {
		return errors.New("invalid Apple Store session")
	}
	var fwEnc sql.NullString
	if session.FrameworkState != "" {
		enc, err := s.encryptStoreFrameworkState(session.AccountID, session.AppleID, session.FrameworkState)
		if err != nil {
			return err
		}
		fwEnc = sql.NullString{String: enc, Valid: true}
	} else if session.FrameworkStateEnc != "" {
		if !validStoreFrameworkCiphertext(session.FrameworkStateEnc) {
			return errors.New("invalid store framework state ciphertext")
		}
		fwEnc = sql.NullString{String: session.FrameworkStateEnc, Valid: true}
	}
	return s.nativeWriteTx(ctx, session.AccountID, session.AppleID, &revision, func(tx *sql.Tx) error {
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, fwEnc.String); err != nil {
			return err
		}
		if session.ExpectedCiphertext != nil {
			var current string
			err := s.txQueryRowContext(ctx, tx, `SELECT encrypted_payload FROM apple_store_sessions WHERE account_id=?`, session.AccountID).Scan(&current)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if current != *session.ExpectedCiphertext {
				return ErrNativeAccountChanged
			}
		}
		if session.ExpectedAutoLoginRevision > 0 {
			var current int64
			if err := s.txQueryRowContext(ctx, tx, `SELECT revision FROM account_auto_login_configs WHERE account_id=?`, session.AccountID).Scan(&current); err != nil {
				return err
			}
			if current != session.ExpectedAutoLoginRevision {
				return ErrAutoLoginConfigChanged
			}
		}
		_, err := s.txExecContext(ctx, tx, `INSERT INTO apple_store_sessions
			(account_id,apple_id,guid,store_front,pod,currency,status,encrypted_payload,store_framework_state_enc,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(account_id) DO UPDATE SET
			apple_id=excluded.apple_id,guid=excluded.guid,store_front=excluded.store_front,pod=excluded.pod,
			currency=excluded.currency,status=excluded.status,encrypted_payload=excluded.encrypted_payload,
			store_framework_state_enc=CASE WHEN excluded.apple_id<>apple_store_sessions.apple_id THEN excluded.store_framework_state_enc ELSE COALESCE(excluded.store_framework_state_enc,apple_store_sessions.store_framework_state_enc) END,
			last_error_code='',last_error_message='',updated_at=excluded.updated_at`,
			session.AccountID, session.AppleID, session.GUID, session.StoreFront, session.Pod, session.Currency,
			session.Status, session.Ciphertext, fwEnc, timestamp(s.now()))
		return err
	}, session.AccountEmail)
}

func (s *Store) SaveAppleStoreFrameworkState(ctx context.Context, accountID int64, appleID, accountEmail, stateJSON string, revision int64) error {
	appleID = strings.ToLower(strings.TrimSpace(appleID))
	if accountID <= 0 || appleID == "" {
		return errors.New("invalid Apple Store framework state target")
	}
	var fwEnc sql.NullString
	if stateJSON != "" {
		enc, err := s.encryptStoreFrameworkState(accountID, appleID, stateJSON)
		if err != nil {
			return err
		}
		fwEnc = sql.NullString{String: enc, Valid: true}
	}
	return s.nativeWriteTx(ctx, accountID, appleID, &revision, func(tx *sql.Tx) error {
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, fwEnc.String); err != nil {
			return err
		}
		res, err := s.txExecContext(ctx, tx, `UPDATE apple_store_sessions
			SET store_framework_state_enc=? WHERE account_id=? AND apple_id=?`,
			fwEnc, accountID, appleID)
		if err != nil {
			return err
		}
		return requireAffected(res, "apple store framework state")
	}, accountEmail)
}

func (s *Store) SaveAppleStoreFrameworkStateIfMatch(ctx context.Context, accountID int64, appleID, accountEmail, expectedGUID, expectedCiphertext, stateJSON string, revision int64) error {
	appleID = strings.ToLower(strings.TrimSpace(appleID))
	expectedGUID = strings.TrimSpace(expectedGUID)
	expectedCiphertext = strings.TrimSpace(expectedCiphertext)
	if accountID <= 0 || appleID == "" || expectedGUID == "" || expectedCiphertext == "" {
		return errors.New("invalid Apple Store framework state CAS target")
	}
	var fwEnc sql.NullString
	if stateJSON != "" {
		enc, err := s.encryptStoreFrameworkState(accountID, appleID, stateJSON)
		if err != nil {
			return err
		}
		fwEnc = sql.NullString{String: enc, Valid: true}
	}
	return s.nativeWriteTx(ctx, accountID, appleID, &revision, func(tx *sql.Tx) error {
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, fwEnc.String); err != nil {
			return err
		}
		res, err := s.txExecContext(ctx, tx, `UPDATE apple_store_sessions
			SET store_framework_state_enc=?
			WHERE account_id=? AND apple_id=? AND status='authenticated' AND guid=? AND encrypted_payload=?`,
			fwEnc, accountID, appleID, expectedGUID, expectedCiphertext)
		if err != nil {
			return err
		}
		return requireAffected(res, "apple store framework state")
	}, accountEmail)
}

// SaveAppleStoreFrameworkStateIfUnchanged enforces strict CAS on both the
// authenticated store session identity (guid, encrypted_payload) and the
// persisted framework state (supporting empty, raw ciphertext envelope, or
// decrypted plaintext JSON in expectedFrameworkState).
func (s *Store) SaveAppleStoreFrameworkStateIfUnchanged(ctx context.Context, accountID int64, appleID, email, guid, ciphertext, expectedFrameworkState, frameworkState string, proxyRevision int64) error {
	appleID = strings.ToLower(strings.TrimSpace(appleID))
	guid = strings.TrimSpace(guid)
	ciphertext = strings.TrimSpace(ciphertext)
	if accountID <= 0 || appleID == "" || guid == "" || ciphertext == "" {
		return errors.New("invalid Apple Store framework state CAS target")
	}
	var fwEnc sql.NullString
	if frameworkState != "" {
		enc, err := s.encryptStoreFrameworkState(accountID, appleID, frameworkState)
		if err != nil {
			return err
		}
		fwEnc = sql.NullString{String: enc, Valid: true}
	}
	return s.nativeWriteTx(ctx, accountID, appleID, &proxyRevision, func(tx *sql.Tx) error {
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, fwEnc.String); err != nil {
			return err
		}
		expectedEnc := expectedFrameworkState
		if expectedFrameworkState != "" && !validStoreFrameworkCiphertext(expectedFrameworkState) {
			var currentEnc string
			err := s.txQueryRowContext(ctx, tx, `SELECT COALESCE(store_framework_state_enc, '')
				FROM apple_store_sessions
				WHERE account_id=? AND apple_id=? AND status='authenticated' AND guid=? AND encrypted_payload=?
				FOR UPDATE`,
				accountID, appleID, guid, ciphertext).Scan(&currentEnc)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			if currentEnc == "" {
				return ErrNotFound
			}
			if currentEnc != expectedFrameworkState {
				currentPlain, decErr := s.decryptStoreFrameworkState(accountID, appleID, currentEnc)
				if decErr != nil {
					return fmt.Errorf("decrypt store framework state for cas: %w", decErr)
				}
				if currentPlain != expectedFrameworkState {
					return ErrNotFound
				}
			}
			expectedEnc = currentEnc
		}
		res, err := s.txExecContext(ctx, tx, `UPDATE apple_store_sessions
			SET store_framework_state_enc=?
			WHERE account_id=? AND apple_id=? AND status='authenticated' AND guid=? AND encrypted_payload=?
			  AND COALESCE(store_framework_state_enc, '') = ?`,
			fwEnc, accountID, appleID, guid, ciphertext, expectedEnc)
		if err != nil {
			return err
		}
		return requireAffected(res, "apple store framework state")
	}, email)
}

func (s *Store) ExpireAppleStoreSession(ctx context.Context, session AppleStoreSession) error {
	_, err := s.execContext(ctx, `UPDATE apple_store_sessions SET status='expired',encrypted_payload='',
		last_error_code='STORE_SESSION_EXPIRED',updated_at=? WHERE account_id=? AND encrypted_payload=?`,
		timestamp(s.now()), session.AccountID, session.Ciphertext)
	return err
}

func (s *Store) DeleteAppleStoreSession(ctx context.Context, accountID int64) error {
	_, err := s.execContext(ctx, `DELETE FROM apple_store_sessions WHERE account_id=?`, accountID)
	return err
}

var (
	ErrApplePurchaseConflict        = errors.New("APPLE_PURCHASE_KEY_CONFLICT")
	ErrApplePurchasePending         = errors.New("APPLE_PURCHASE_UNRESOLVED")
	ErrApplePurchaseResolution      = errors.New("APPLE_PURCHASE_RESOLUTION_CONFLICT")
	ErrApplePurchaseResolutionInput = errors.New("APPLE_PURCHASE_RESOLUTION_INVALID")
)

type ApplePurchaseAttempt struct {
	Key               string     `json:"idempotency_key"`
	AdminID           int64      `json:"initiator_admin_id"`
	AccountID         int64      `json:"-"`
	AppleID           string     `json:"-"`
	AccountEmail      string     `json:"-"`
	WriteStarted      bool       `json:"-"`
	Action            string     `json:"action"`
	OfferName         string     `json:"offer_name"`
	Currency          string     `json:"currency"`
	PriceMinor        int64      `json:"price_minor"`
	TermsVersion      string     `json:"-"`
	State             string     `json:"state"`
	SubscriptionID    string     `json:"subscription_id"`
	QuotaVerified     bool       `json:"quota_verified"`
	ErrorCode         string     `json:"error_code"`
	ErrorMessage      string     `json:"error_message"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	ResolutionNote    string     `json:"resolution_note,omitempty"`
	ResolvedByAdminID int64      `json:"resolved_by_admin_id,omitempty"`
	ResolvedAt        *time.Time `json:"resolved_at,omitempty"`
}

const applePurchaseColumns = `idempotency_key,owner_admin_id,account_id,apple_id,action,offer_name,
	currency,price_minor,terms_version,state,subscription_id,quota_verified,error_code,error_message,created_at,updated_at,
	resolution_note,resolved_by_admin_id,resolved_at`

// Read the persisted outcome so the event always matches the committed row.
// Automatic reconciliation has no acting administrator.
func (s *Store) appendPurchaseEvent(ctx context.Context, tx *sql.Tx, key, event, previous string, actor int64) error {
	res, err := s.txExecContext(ctx, tx, `INSERT INTO apple_store_events
		(kind,idempotency_key,account_id,owner_admin_id,actor_admin_id,event_type,previous_state,state,error_code,error_message,created_at)
		SELECT 'purchase',idempotency_key,account_id,owner_admin_id,?,?,?,state,error_code,error_message,updated_at
		FROM apple_purchase_attempts WHERE idempotency_key=?`, actor, event, previous, key)
	if err != nil {
		return err
	}
	return requireAffected(res, "purchase event")
}

func scanApplePurchaseAttempt(row rowScanner) (ApplePurchaseAttempt, error) {
	var attempt ApplePurchaseAttempt
	var created, updated int64
	var resolved sql.NullInt64
	err := row.Scan(&attempt.Key, &attempt.AdminID, &attempt.AccountID, &attempt.AppleID, &attempt.Action,
		&attempt.OfferName, &attempt.Currency, &attempt.PriceMinor, &attempt.TermsVersion, &attempt.State,
		&attempt.SubscriptionID, &attempt.QuotaVerified, &attempt.ErrorCode, &attempt.ErrorMessage, &created, &updated,
		&attempt.ResolutionNote, &attempt.ResolvedByAdminID, &resolved)
	attempt.CreatedAt, attempt.UpdatedAt = timeFromTimestamp(created), timeFromTimestamp(updated)
	if resolved.Valid {
		at := timeFromTimestamp(resolved.Int64)
		attempt.ResolvedAt = &at
	}
	return attempt, err
}

func (s *Store) ReserveApplePurchase(ctx context.Context, input ApplePurchaseAttempt, revision int64) (ApplePurchaseAttempt, bool, error) {
	var result ApplePurchaseAttempt
	var created bool
	input.AppleID = domain.NormalizeEmail(input.AppleID)
	if input.AppleID == "" || input.AdminID <= 0 || input.Key == "" {
		return result, false, errors.New("invalid Apple purchase attempt")
	}
	err := s.nativeWriteTx(ctx, input.AccountID, input.AppleID, &revision, func(tx *sql.Tx) error {
		now := timestamp(s.now())
		res, err := s.txExecContext(ctx, tx, `INSERT INTO apple_purchase_attempts
			(idempotency_key,owner_admin_id,account_id,apple_id,action,offer_name,currency,price_minor,terms_version,state,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,'pending',?,?) ON CONFLICT DO NOTHING`, input.Key, input.AdminID,
			input.AccountID, input.AppleID, input.Action, input.OfferName, input.Currency, input.PriceMinor, input.TermsVersion, now, now)
		if err != nil {
			return err
		}
		count, err := res.RowsAffected()
		if err != nil {
			return err
		}
		created = count == 1
		row, err := scanApplePurchaseAttempt(s.txQueryRowContext(ctx, tx,
			`SELECT `+applePurchaseColumns+` FROM apple_purchase_attempts WHERE idempotency_key=?`, input.Key))
		if errors.Is(err, sql.ErrNoRows) && !created {
			return ErrApplePurchasePending
		}
		if err != nil {
			return err
		}
		if row.AccountID != input.AccountID || row.AdminID != input.AdminID || row.AppleID != input.AppleID ||
			row.Action != input.Action || row.OfferName != input.OfferName || row.Currency != input.Currency ||
			row.PriceMinor != input.PriceMinor || row.TermsVersion != input.TermsVersion {
			return ErrApplePurchaseConflict
		}
		result = row
		if created {
			return s.appendPurchaseEvent(ctx, tx, row.Key, "reserve", "", row.AdminID)
		}
		return nil
	}, input.AccountEmail)
	if err != nil {
		return ApplePurchaseAttempt{}, false, err
	}
	return result, created, nil
}

func (s *Store) FinishApplePurchase(ctx context.Context, attempt ApplePurchaseAttempt) (ApplePurchaseAttempt, error) {
	if (attempt.State != "completed" && attempt.State != "verification_pending" && attempt.State != "unknown" && attempt.State != "failed") ||
		!validNativeErrorCode(attempt.ErrorCode) || len(attempt.ErrorMessage) > 256 {
		return ApplePurchaseAttempt{}, errors.New("invalid Apple purchase outcome")
	}
	tx, relatedAccountIDs, err := s.beginFamilyPurchaseTx(ctx, attempt.AccountID)
	if err != nil {
		return ApplePurchaseAttempt{}, err
	}
	defer func() { _ = tx.Rollback() }()
	result, err := scanApplePurchaseAttempt(s.txQueryRowContext(ctx, tx, `UPDATE apple_purchase_attempts
		SET state=?,subscription_id=?,quota_verified=?,error_code=?,error_message=?,updated_at=?
		WHERE idempotency_key=? AND account_id=? AND owner_admin_id=? AND apple_id=? AND state='pending'
		RETURNING `+applePurchaseColumns, attempt.State, attempt.SubscriptionID, attempt.QuotaVerified, attempt.ErrorCode, attempt.ErrorMessage,
		timestamp(s.now()), attempt.Key, attempt.AccountID, attempt.AdminID, strings.ToLower(attempt.AppleID)))
	if err != nil {
		return ApplePurchaseAttempt{}, err
	}
	if err := s.appendPurchaseEvent(ctx, tx, result.Key, "finish", "pending", result.AdminID); err != nil {
		return ApplePurchaseAttempt{}, err
	}
	if attempt.State != "failed" || attempt.WriteStarted {
		if err := s.invalidateFamilyRelatedStateTx(ctx, tx, relatedAccountIDs...); err != nil {
			return ApplePurchaseAttempt{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return ApplePurchaseAttempt{}, err
	}
	return result, nil
}

func (s *Store) GetUnresolvedApplePurchase(ctx context.Context, accountID int64, appleID string) (ApplePurchaseAttempt, error) {
	return scanApplePurchaseAttempt(s.queryRowContext(ctx, `SELECT `+applePurchaseColumns+` FROM apple_purchase_attempts
		WHERE account_id=? AND apple_id=? AND state IN ('pending','verification_pending','unknown')`, accountID, strings.ToLower(appleID)))
}

func (s *Store) ReconcileApplePurchase(ctx context.Context, attempt ApplePurchaseAttempt, previousState string, revision int64) error {
	if (attempt.State != "completed" && attempt.State != "unknown") ||
		(previousState != "pending" && previousState != "verification_pending" && previousState != "unknown") ||
		!validNativeErrorCode(attempt.ErrorCode) || len(attempt.ErrorMessage) > 256 {
		return errors.New("invalid Apple purchase reconciliation")
	}
	appleID := strings.ToLower(attempt.AppleID)
	tx, relatedAccountIDs, err := s.beginFamilyPurchaseTx(ctx, attempt.AccountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.checkNativeAccountTx(ctx, tx, attempt.AccountID, appleID, &revision, attempt.AccountEmail); err != nil {
		return err
	}
	res, err := s.txExecContext(ctx, tx, `UPDATE apple_purchase_attempts
			SET state=?,subscription_id=?,quota_verified=?,error_code=?,error_message=?,updated_at=?
			WHERE idempotency_key=? AND account_id=? AND owner_admin_id=? AND apple_id=? AND state=? AND updated_at=?`,
		attempt.State, attempt.SubscriptionID, attempt.QuotaVerified, attempt.ErrorCode, attempt.ErrorMessage, timestamp(s.now()),
		attempt.Key, attempt.AccountID, attempt.AdminID, appleID, previousState, timestamp(attempt.UpdatedAt))
	if err != nil {
		return err
	}
	count, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrApplePurchaseResolution
	}
	if err := s.appendPurchaseEvent(ctx, tx, attempt.Key, "reconcile", previousState, 0); err != nil {
		return err
	}
	if err := s.invalidateFamilyRelatedStateTx(ctx, tx, relatedAccountIDs...); err != nil {
		return err
	}
	return tx.Commit()
}

// ResolveApplePurchase records a billing decision without contacting Apple.
// Only unknown attempts can be released; an executing request keeps its reservation.
func (s *Store) ResolveApplePurchase(ctx context.Context, accountID, adminID int64, key, state, note string) (ApplePurchaseAttempt, error) {
	note = strings.TrimSpace(note)
	if accountID <= 0 || adminID <= 0 || key == "" || len(key) > 128 ||
		(state != "completed" && state != "failed") || note == "" || len(note) > 2048 || strings.ContainsFunc(note, unicode.IsControl) {
		return ApplePurchaseAttempt{}, ErrApplePurchaseResolutionInput
	}
	tx, relatedAccountIDs, err := s.beginFamilyPurchaseTx(ctx, accountID)
	if err != nil {
		return ApplePurchaseAttempt{}, err
	}
	defer func() { _ = tx.Rollback() }()
	row, err := scanApplePurchaseAttempt(s.txQueryRowContext(ctx, tx, `SELECT `+applePurchaseColumns+
		` FROM apple_purchase_attempts WHERE account_id=? AND idempotency_key=?`, accountID, key))
	if err != nil {
		return ApplePurchaseAttempt{}, err
	}
	if err := s.checkNativeAccountTx(ctx, tx, accountID, row.AppleID, nil); err != nil {
		return ApplePurchaseAttempt{}, err
	}
	if row.State != "unknown" {
		if row.State == state && row.ResolvedByAdminID == adminID && row.ResolutionNote == note && row.ResolvedAt != nil {
			return row, tx.Commit()
		}
		return ApplePurchaseAttempt{}, ErrApplePurchaseResolution
	}
	now := timestamp(s.now())
	result, err := scanApplePurchaseAttempt(s.txQueryRowContext(ctx, tx, `UPDATE apple_purchase_attempts
		SET state=?,resolution_note=?,resolved_by_admin_id=?,resolved_at=?,updated_at=?
		WHERE account_id=? AND idempotency_key=? AND state='unknown' RETURNING `+applePurchaseColumns,
		state, note, adminID, now, now, accountID, key))
	if err != nil {
		return ApplePurchaseAttempt{}, err
	}
	if err := s.appendPurchaseEvent(ctx, tx, key, "resolve", "unknown", adminID); err != nil {
		return ApplePurchaseAttempt{}, err
	}
	if state == "completed" {
		if err := s.invalidateFamilyRelatedStateTx(ctx, tx, relatedAccountIDs...); err != nil {
			return ApplePurchaseAttempt{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return ApplePurchaseAttempt{}, err
	}
	return result, nil
}

func (s *Store) ListApplePurchases(ctx context.Context, accountID, adminID int64, appleID string) ([]ApplePurchaseAttempt, error) {
	rows, err := s.queryContext(ctx, `SELECT `+applePurchaseColumns+` FROM apple_purchase_attempts
		WHERE account_id=? AND apple_id=? ORDER BY CASE WHEN state IN ('pending','verification_pending','unknown') THEN 0 ELSE 1 END,created_at DESC,idempotency_key LIMIT 5`,
		accountID, strings.ToLower(appleID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	attempts := make([]ApplePurchaseAttempt, 0, 5)
	for rows.Next() {
		attempt, err := scanApplePurchaseAttempt(rows)
		if err != nil {
			return nil, err
		}
		attempts = append(attempts, attempt)
	}
	return attempts, rows.Err()
}

const AppleGiftCardPreparationTTL = 5 * time.Minute

// A card number can match the general native error format. Accept exact codes only.
var appleGiftCardErrorCodes = []string{
	"", "APPLE_GIFT_CARD_REJECTED", "APPLE_GIFT_CARD_CONFIRMATION_REQUIRED",
	"APPLE_GIFT_CARD_RESULT_UNCONFIRMED", "APPLE_GIFT_CARD_FAILED", "APPLE_GIFT_CARD_UNKNOWN",
	"STORE_SESSION_REQUIRED", "STORE_SESSION_EXPIRED", "STORE_UPSTREAM_REJECTED",
	"APPLE_RATE_LIMITED", "APPLE_UPSTREAM_ERROR",
}

var (
	ErrAppleGiftCardInput    = errors.New("APPLE_GIFT_CARD_INVALID")
	ErrAppleGiftCardConflict = errors.New("APPLE_GIFT_CARD_CONFLICT")
	ErrAppleGiftCardExpired  = errors.New("APPLE_GIFT_CARD_EXPIRED")
	ErrAppleGiftCardClaimed  = errors.New("APPLE_GIFT_CARD_ALREADY_CLAIMED")
)

type AppleGiftCardSummary struct {
	CodeHint  string    `json:"code_hint"`
	State     string    `json:"state"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (s *Store) ListAppleGiftCardHistory(ctx context.Context, accountID, adminID int64, appleID, email string) ([]AppleGiftCardSummary, error) {
	rows, err := s.queryContext(ctx, `SELECT code_hint,state,updated_at FROM apple_gift_card_attempts
		WHERE account_id=? AND owner_admin_id=? AND apple_id=? AND account_email=? AND consumed_at IS NOT NULL
		ORDER BY updated_at DESC,idempotency_key LIMIT 5`, accountID, adminID, domain.NormalizeEmail(appleID), domain.NormalizeEmail(email))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AppleGiftCardSummary, 0, 5)
	for rows.Next() {
		var item AppleGiftCardSummary
		var updated int64
		if err := rows.Scan(&item.CodeHint, &item.State, &updated); err != nil {
			return nil, err
		}
		item.UpdatedAt = timeFromTimestamp(updated)
		out = append(out, item)
	}
	return out, rows.Err()
}

type AppleGiftCardAttempt struct {
	Key          string     `json:"idempotency_key"`
	AccountID    int64      `json:"-"`
	AppleID      string     `json:"-"`
	AccountEmail string     `json:"-"`
	AdminID      int64      `json:"initiator_admin_id"`
	CodeHMAC     string     `json:"-"`
	CodeHint     string     `json:"code_hint"`
	State        string     `json:"state"`
	ErrorCode    string     `json:"error_code,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	ExpiresAt    time.Time  `json:"expires_at"`
	ConsumedAt   *time.Time `json:"consumed_at,omitempty"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// BindCode uses a dedicated, stable server key across all accounts.
func (a *AppleGiftCardAttempt) BindCode(key, code []byte) error {
	a.CodeHMAC, a.CodeHint = "", ""
	if len(key) < sha256.Size || len(code) > 128 {
		return ErrAppleGiftCardInput
	}
	var normalized [16]byte
	defer clear(normalized[:])
	n := 0
	for _, b := range code {
		if b == ' ' {
			continue
		}
		if b >= 'a' && b <= 'z' {
			b -= 'a' - 'A'
		}
		if n == len(normalized) || !(b >= 'A' && b <= 'Z' || b >= '0' && b <= '9') {
			return ErrAppleGiftCardInput
		}
		normalized[n] = b
		n++
	}
	if n != len(normalized) || normalized[0] != 'X' {
		return ErrAppleGiftCardInput
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(normalized[:])
	a.CodeHMAC = hex.EncodeToString(mac.Sum(nil))
	a.CodeHint = string(normalized[12:])
	return nil
}

// PrepareAppleGiftCard accepts a hex HMAC and the last four characters only.
func (s *Store) PrepareAppleGiftCard(ctx context.Context, input AppleGiftCardAttempt, revision int64) (AppleGiftCardAttempt, error) {
	if len(input.CodeHint) != 4 {
		return AppleGiftCardAttempt{}, ErrAppleGiftCardInput
	}
	for _, c := range input.CodeHint {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return AppleGiftCardAttempt{}, ErrAppleGiftCardInput
		}
	}
	input.CodeHint = "****" + input.CodeHint
	return s.writeGiftCard(ctx, input, &revision, "prepare")
}

// Only a successful consume permits one submission. No outcome releases the claim.
func (s *Store) ConsumeAppleGiftCard(ctx context.Context, input AppleGiftCardAttempt, revision int64) (AppleGiftCardAttempt, error) {
	return s.writeGiftCard(ctx, input, &revision, "consume")
}

func (s *Store) FinishAppleGiftCard(ctx context.Context, input AppleGiftCardAttempt) (AppleGiftCardAttempt, error) {
	switch input.State {
	case "completed", "failed", "unknown", "rejected", "confirmation_required":
	default:
		return AppleGiftCardAttempt{}, ErrAppleGiftCardInput
	}
	if !slices.Contains(appleGiftCardErrorCodes, input.ErrorCode) || (input.State == "completed" && input.ErrorCode != "") {
		return AppleGiftCardAttempt{}, ErrAppleGiftCardInput
	}
	return s.writeGiftCard(ctx, input, nil, "finish")
}

func (s *Store) writeGiftCard(ctx context.Context, input AppleGiftCardAttempt, revision *int64, event string) (AppleGiftCardAttempt, error) {
	input.AppleID = domain.NormalizeEmail(input.AppleID)
	input.AccountEmail = domain.NormalizeEmail(input.AccountEmail)
	if input.AccountID <= 0 || input.AdminID <= 0 || input.AppleID == "" || input.AccountEmail == "" ||
		input.Key == "" || len(input.Key) > 128 || strings.TrimSpace(input.Key) != input.Key ||
		strings.ContainsFunc(input.Key, unicode.IsControl) || len(input.CodeHMAC) != 64 {
		return AppleGiftCardAttempt{}, ErrAppleGiftCardInput
	}
	if _, err := hex.DecodeString(input.CodeHMAC); err != nil {
		return AppleGiftCardAttempt{}, ErrAppleGiftCardInput
	}
	input.CodeHMAC = strings.ToLower(input.CodeHMAC)
	var result AppleGiftCardAttempt
	err := s.nativeWriteTx(ctx, input.AccountID, input.AppleID, revision, func(tx *sql.Tx) error {
		now := s.now()
		at := timestamp(now)
		previous := ""
		var row *sql.Row
		const outcome = ` RETURNING code_hint,state,error_code,created_at,expires_at,consumed_at,updated_at`
		switch event {
		case "prepare":
			row = s.txQueryRowContext(ctx, tx, `INSERT INTO apple_gift_card_attempts
				(idempotency_key,account_id,apple_id,account_email,owner_admin_id,proxy_revision,code_hmac,code_hint,
				state,created_at,expires_at,updated_at) VALUES(?,?,?,?,?,?,?,?,'prepared',?,?,?)
				ON CONFLICT(idempotency_key) DO NOTHING`+outcome, input.Key, input.AccountID, input.AppleID,
				input.AccountEmail, input.AdminID, *revision, input.CodeHMAC, input.CodeHint,
				at, timestamp(now.Add(AppleGiftCardPreparationTTL)), at)
		case "consume":
			previous = "prepared"
			row = s.txQueryRowContext(ctx, tx, `UPDATE apple_gift_card_attempts
				SET state='pending',consumed_at=?,updated_at=?
				WHERE idempotency_key=? AND account_id=? AND apple_id=? AND account_email=? AND owner_admin_id=?
				AND code_hmac=? AND proxy_revision=? AND state='prepared' AND consumed_at IS NULL`+outcome,
				at, at, input.Key, input.AccountID, input.AppleID, input.AccountEmail, input.AdminID, input.CodeHMAC, *revision)
		case "finish":
			previous = "pending"
			row = s.txQueryRowContext(ctx, tx, `UPDATE apple_gift_card_attempts SET state=?,error_code=?,updated_at=?
				WHERE idempotency_key=? AND account_id=? AND apple_id=? AND account_email=? AND owner_admin_id=?
				AND code_hmac=? AND state='pending'`+outcome, input.State, input.ErrorCode, at, input.Key,
				input.AccountID, input.AppleID, input.AccountEmail, input.AdminID, input.CodeHMAC)
		default:
			return ErrAppleGiftCardInput
		}
		result = input
		var created, expires, updated int64
		var consumed sql.NullInt64
		err := row.Scan(&result.CodeHint, &result.State, &result.ErrorCode, &created, &expires, &consumed, &updated)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAppleGiftCardConflict
		}
		if err != nil {
			return err
		}
		result.CreatedAt = timeFromTimestamp(created)
		result.ExpiresAt = timeFromTimestamp(expires)
		result.UpdatedAt = timeFromTimestamp(updated)
		result.ConsumedAt = nil
		if consumed.Valid {
			t := timeFromTimestamp(consumed.Int64)
			result.ConsumedAt = &t
		}
		if event == "consume" {
			// The returned deadline belongs to the locked row. An expired preparation rolls back.
			if at < created || at >= expires {
				return ErrAppleGiftCardExpired
			}
			res, err := s.txExecContext(ctx, tx, `INSERT INTO apple_gift_card_claims(code_hmac,consumed_at)
				VALUES(?,?) ON CONFLICT(code_hmac) DO NOTHING`, input.CodeHMAC, at)
			if err != nil {
				return err
			}
			count, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if count != 1 {
				return ErrAppleGiftCardClaimed
			}
		}
		res, err := s.txExecContext(ctx, tx, `INSERT INTO apple_store_events
			(kind,idempotency_key,account_id,owner_admin_id,actor_admin_id,event_type,previous_state,state,error_code,created_at)
			VALUES('gift_card',?,?,?,?,?,?,?,?,?)`, input.Key, input.AccountID, input.AdminID, input.AdminID,
			event, previous, result.State, result.ErrorCode, at)
		if err != nil {
			return err
		}
		return requireAffected(res, "gift card event")
	}, input.AccountEmail)
	if err != nil {
		return AppleGiftCardAttempt{}, err
	}
	return result, nil
}
