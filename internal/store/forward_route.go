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

const (
	ForwardRouteDraft     = "draft"
	ForwardRouteVerifying = "verifying"
	ForwardRouteVerified  = "verified"
	ForwardRouteSwitching = "switching"
	ForwardRouteActive    = "active"
	ForwardRouteDraining  = "draining"
	ForwardRouteRetired   = "retired"
	ForwardRouteFailed    = "failed"
)

const forwardRouteColumns = `id,account_id,target_email,state,previous_target_email,receiver_id,verified_at,activated_at,drain_until,last_error_message,created_at,updated_at`

func scanForwardRoute(row rowScanner) (ForwardRoute, error) {
	var r ForwardRoute
	var verified, activated, drain sql.NullInt64
	var created, updated int64
	err := row.Scan(&r.ID, &r.AccountID, &r.TargetEmail, &r.State, &r.PreviousTargetEmail, &r.ReceiverID, &verified, &activated, &drain, &r.LastError, &created, &updated)
	r.VerifiedAt = timePtr(verified)
	r.ActivatedAt = timePtr(activated)
	r.DrainUntil = timePtr(drain)
	r.CreatedAt = timeFromTimestamp(created)
	r.UpdatedAt = timeFromTimestamp(updated)
	return r, err
}

func validForwardRouteState(state string) bool {
	switch state {
	case ForwardRouteDraft, ForwardRouteVerifying, ForwardRouteVerified, ForwardRouteSwitching, ForwardRouteActive, ForwardRouteDraining, ForwardRouteRetired, ForwardRouteFailed:
		return true
	}
	return false
}

func (s *Store) GetForwardRoute(ctx context.Context, accountID, routeID int64) (ForwardRoute, error) {
	return scanForwardRoute(s.queryRowContext(ctx, `SELECT `+forwardRouteColumns+` FROM forward_routes WHERE account_id=? AND id=?`, accountID, routeID))
}

func (s *Store) ListForwardRoutes(ctx context.Context, accountID int64) ([]ForwardRoute, error) {
	rows, err := s.queryContext(ctx, `SELECT `+forwardRouteColumns+` FROM forward_routes WHERE account_id=? ORDER BY id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]ForwardRoute, 0)
	for rows.Next() {
		r, err := scanForwardRoute(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, r)
	}
	return items, rows.Err()
}

func (s *Store) checkRouteReceiverTx(ctx context.Context, tx *sql.Tx, r ForwardRoute) error {
	if r.ReceiverID == nil {
		return nil
	}
	receiver, err := scanMailReceiver(s.txQueryRowContext(ctx, tx, `SELECT `+receiverColumns+` FROM mail_receivers WHERE id=?`, *r.ReceiverID))
	if err != nil {
		return err
	}
	if !receiver.Shared && receiver.OwnerAccountID != nil && *receiver.OwnerAccountID != r.AccountID {
		return ErrReceiverInUse
	}
	return s.receiverAvailableTx(ctx, tx, r.AccountID, *r.ReceiverID)
}

func (s *Store) createForwardRouteTx(ctx context.Context, tx *sql.Tx, r ForwardRoute) (ForwardRoute, error) {
	r.TargetEmail = domain.NormalizeEmail(sanitizePostgresText(r.TargetEmail))
	r.PreviousTargetEmail = domain.NormalizeEmail(sanitizePostgresText(r.PreviousTargetEmail))
	if r.TargetEmail == "" {
		return r, fmt.Errorf("forward target is required")
	}
	if r.State == "" {
		r.State = ForwardRouteDraft
	}
	if !validForwardRouteState(r.State) {
		return r, ErrForwardRouteState
	}
	if err := s.checkRouteReceiverTx(ctx, tx, r); err != nil {
		return r, err
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = s.now()
	}
	r.UpdatedAt = r.CreatedAt
	err := s.txQueryRowContext(ctx, tx, `INSERT INTO forward_routes(account_id,target_email,state,previous_target_email,receiver_id,verified_at,activated_at,drain_until,last_error_message,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?) RETURNING id`, r.AccountID, r.TargetEmail, r.State, r.PreviousTargetEmail, r.ReceiverID, nullableTimestamp(r.VerifiedAt), nullableTimestamp(r.ActivatedAt), nullableTimestamp(r.DrainUntil), sanitizePostgresText(r.LastError), timestamp(r.CreatedAt), timestamp(r.UpdatedAt)).Scan(&r.ID)
	return r, err
}

func (s *Store) CreateForwardRoute(ctx context.Context, r ForwardRoute) (ForwardRoute, error) {
	if r.State == ForwardRouteActive || r.State == ForwardRouteDraining {
		return r, ErrForwardRouteState
	}
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	if err = s.lockAccountForUpdate(ctx, tx, r.AccountID); err != nil {
		return r, err
	}
	r, err = s.createForwardRouteTx(ctx, tx, r)
	if err != nil {
		return r, err
	}
	err = tx.Commit()
	return r, err
}

// FailReachableBegin only closes the original unverified route. Its in-memory
// challenge may already have expired while the send request was in flight.
func (s *Store) FailReachableBegin(ctx context.Context, accountID, routeID int64, target string) (ForwardRoute, error) {
	return scanForwardRoute(s.queryRowContext(ctx, `UPDATE forward_routes
		SET state='failed', last_error_message='REACHABLE_BEGIN_FAILED', updated_at=GREATEST(updated_at+1, ?)
		WHERE account_id=? AND id=? AND target_email=? AND state='verifying'
		RETURNING `+forwardRouteColumns, timestamp(s.now()), accountID, routeID, domain.NormalizeEmail(target)))
}

func (s *Store) UpdateForwardRoute(ctx context.Context, r ForwardRoute) (ForwardRoute, error) {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	if err = s.lockAccountForUpdate(ctx, tx, r.AccountID); err != nil {
		return r, err
	}
	old, err := scanForwardRoute(s.txQueryRowContext(ctx, tx, `SELECT `+forwardRouteColumns+` FROM forward_routes WHERE account_id=? AND id=?`, r.AccountID, r.ID))
	if err != nil {
		return r, err
	}
	if r.State == "" {
		r.State = old.State
	}
	if !validForwardRouteState(r.State) {
		return r, ErrForwardRouteState
	}
	// Activation and drain transitions belong to ActivateForwardRoute.
	if (r.State == ForwardRouteActive || r.State == ForwardRouteDraining) && r.State != old.State {
		return r, ErrForwardRouteState
	}
	if old.State == ForwardRouteActive && r.State != old.State {
		return r, ErrForwardRouteState
	}
	r.TargetEmail = domain.NormalizeEmail(sanitizePostgresText(r.TargetEmail))
	if r.TargetEmail == "" {
		return r, fmt.Errorf("forward target is required")
	}
	if r.TargetEmail != old.TargetEmail && (old.State == ForwardRouteActive || old.State == ForwardRouteDraining || old.State == ForwardRouteSwitching) {
		return r, ErrForwardRouteState
	}
	if old.State == ForwardRouteSwitching && r.State != ForwardRouteSwitching {
		return r, ErrForwardRouteState
	}
	if r.State == ForwardRouteSwitching {
		if r.VerifiedAt == nil || old.State != ForwardRouteVerified && old.State != ForwardRouteSwitching {
			return r, ErrForwardRouteState
		}
		var busy bool
		if err = s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM forward_routes WHERE account_id=? AND state='switching' AND id<>?)`, r.AccountID, r.ID).Scan(&busy); err != nil {
			return r, err
		}
		if busy {
			return r, ErrForwardRouteState
		}
	}
	if r.TargetEmail != old.TargetEmail {
		r.VerifiedAt = nil
		r.State = ForwardRouteDraft
	}
	if err = s.checkRouteReceiverTx(ctx, tx, r); err != nil {
		return r, err
	}
	next, err := s.nextAccountVersion(timestamp(old.UpdatedAt))
	if err != nil {
		return r, err
	}
	r.CreatedAt = old.CreatedAt
	r.UpdatedAt = timeFromTimestamp(next)
	_, err = s.txExecContext(ctx, tx, `UPDATE forward_routes SET target_email=?,state=?,previous_target_email=?,receiver_id=?,verified_at=?,activated_at=?,drain_until=?,last_error_message=?,updated_at=? WHERE id=? AND account_id=?`, r.TargetEmail, r.State, r.PreviousTargetEmail, r.ReceiverID, nullableTimestamp(r.VerifiedAt), nullableTimestamp(r.ActivatedAt), nullableTimestamp(r.DrainUntil), sanitizePostgresText(r.LastError), next, r.ID, r.AccountID)
	if err != nil {
		return r, err
	}
	err = tx.Commit()
	return r, err
}

func (s *Store) DeleteForwardRoute(ctx context.Context, accountID, routeID int64) error {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := scanForwardRoute(s.txQueryRowContext(ctx, tx, `SELECT `+forwardRouteColumns+` FROM forward_routes WHERE account_id=? AND id=?`, accountID, routeID))
	if err != nil {
		return err
	}
	if r.State == ForwardRouteActive || r.State == ForwardRouteSwitching || r.State == ForwardRouteDraining {
		return ErrForwardRouteState
	}
	if _, err = s.txExecContext(ctx, tx, `DELETE FROM forward_routes WHERE account_id=? AND id=?`, accountID, routeID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) MarkForwardRouteVerified(ctx context.Context, accountID, routeID int64) (ForwardRoute, error) {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return ForwardRoute{}, err
	}
	defer tx.Rollback()
	r, err := scanForwardRoute(s.txQueryRowContext(ctx, tx, `SELECT `+forwardRouteColumns+` FROM forward_routes WHERE account_id=? AND id=?`, accountID, routeID))
	if err != nil {
		return r, err
	}
	if r.State == ForwardRouteSwitching || r.State == ForwardRouteActive || r.State == ForwardRouteDraining || r.State == ForwardRouteRetired {
		return r, ErrForwardRouteState
	}
	now := s.now()
	next, err := s.nextAccountVersion(timestamp(r.UpdatedAt))
	if err != nil {
		return r, err
	}
	if _, err = s.txExecContext(ctx, tx, `UPDATE forward_routes SET state='verified',verified_at=?,last_error_message='',updated_at=? WHERE account_id=? AND id=?`, timestamp(now), next, accountID, routeID); err != nil {
		return r, err
	}
	if err = tx.Commit(); err != nil {
		return r, err
	}
	return s.GetForwardRoute(ctx, accountID, routeID)
}

func (s *Store) StartForwardRouteSwitch(ctx context.Context, accountID, routeID int64) (ForwardRoute, error) {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return ForwardRoute{}, err
	}
	defer tx.Rollback()
	if err = s.lockAccountForUpdate(ctx, tx, accountID); err != nil {
		return ForwardRoute{}, err
	}
	r, err := scanForwardRoute(s.txQueryRowContext(ctx, tx, `SELECT `+forwardRouteColumns+` FROM forward_routes WHERE account_id=? AND id=?`, accountID, routeID))
	if err != nil {
		return r, err
	}
	if r.State == ForwardRouteSwitching {
		return r, nil
	}
	if r.State != ForwardRouteVerified || r.VerifiedAt == nil {
		return r, ErrForwardRouteState
	}
	var busy bool
	if err = s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM forward_routes WHERE account_id=? AND state='switching' AND id<>?)`, accountID, routeID).Scan(&busy); err != nil {
		return r, err
	}
	if busy {
		return r, ErrForwardRouteState
	}
	var previous string
	err = s.txQueryRowContext(ctx, tx, `SELECT target_email FROM forward_routes WHERE account_id=? AND state='active'`, accountID).Scan(&previous)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return r, err
	}
	if previous == "" {
		previous = r.PreviousTargetEmail
	}
	next, err := s.nextAccountVersion(timestamp(r.UpdatedAt))
	if err != nil {
		return r, err
	}
	if _, err = s.txExecContext(ctx, tx, `UPDATE forward_routes SET state='switching',previous_target_email=?,last_error_message='',updated_at=? WHERE account_id=? AND id=?`, previous, next, accountID, routeID); err != nil {
		return r, err
	}
	if err = tx.Commit(); err != nil {
		return r, err
	}
	return s.GetForwardRoute(ctx, accountID, routeID)
}

// ActivateForwardRoute commits only after the service confirms the remote
// target. The previous source is retained for its independent draining worker.
func (s *Store) ActivateForwardRoute(ctx context.Context, accountID, routeID int64, previousTarget string, receiverID *int64, drainUntil time.Time) (result ForwardRoute, err error) {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return result, err
	}
	defer func() {
		_ = tx.Rollback()
		if err != nil {
			writeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, writeErr := s.execContext(writeCtx, `UPDATE forward_routes SET last_error_message='FORWARD_LOCAL_COMMIT_FAILED' WHERE account_id=? AND id=? AND state='switching'`, accountID, routeID)
			if writeErr != nil {
				err = errors.Join(err, fmt.Errorf("record forward switch error: %w", writeErr))
			}
		}
	}()
	if err = s.lockAccountForUpdate(ctx, tx, accountID); err != nil {
		return result, err
	}
	result, err = scanForwardRoute(s.txQueryRowContext(ctx, tx, `SELECT `+forwardRouteColumns+` FROM forward_routes WHERE account_id=? AND id=?`, accountID, routeID))
	if err != nil {
		return result, err
	}
	if result.State == ForwardRouteActive {
		if receiverID != nil && (result.ReceiverID == nil || *result.ReceiverID != *receiverID) {
			return result, ErrForwardRouteState
		}
		return result, nil
	}
	if result.State != ForwardRouteSwitching || result.VerifiedAt == nil {
		return result, ErrForwardRouteState
	}
	previousTarget = domain.NormalizeEmail(sanitizePostgresText(previousTarget))
	if previousTarget == "" {
		previousTarget = result.PreviousTargetEmail
	}
	if result.PreviousTargetEmail != "" && previousTarget != result.PreviousTargetEmail {
		return result, fmt.Errorf("previous forward target changed")
	}
	if receiverID != nil {
		result.ReceiverID = receiverID
	}
	if err = s.checkRouteReceiverTx(ctx, tx, result); err != nil {
		return result, err
	}
	now := s.now()
	next, err := s.nextAccountVersion(timestamp(result.UpdatedAt))
	if err != nil {
		return result, err
	}
	old, oldErr := scanForwardRoute(s.txQueryRowContext(ctx, tx, `SELECT `+forwardRouteColumns+` FROM forward_routes WHERE account_id=? AND state='active' AND id<>?`, accountID, routeID))
	if oldErr != nil && !errors.Is(oldErr, sql.ErrNoRows) {
		return result, oldErr
	}
	if oldErr == nil {
		if previousTarget != "" && previousTarget != old.TargetEmail {
			return result, fmt.Errorf("previous active target changed")
		}
		previousTarget = old.TargetEmail
		if _, err = s.txExecContext(ctx, tx, `UPDATE forward_routes SET state='draining',drain_until=?,updated_at=? WHERE id=?`, timestamp(drainUntil), next, old.ID); err != nil {
			return result, err
		}
	} else if previousTarget != "" && previousTarget != result.TargetEmail {
		var oldReceiver *int64
		if err = s.txQueryRowContext(ctx, tx, `SELECT receiver_id FROM accounts WHERE id=?`, accountID).Scan(&oldReceiver); err != nil {
			return result, err
		}
		_, err = s.createForwardRouteTx(ctx, tx, ForwardRoute{AccountID: accountID, TargetEmail: previousTarget, State: ForwardRouteDraining, ReceiverID: oldReceiver, DrainUntil: &drainUntil})
		if err != nil {
			return result, err
		}
	}
	if result.ReceiverID != nil {
		if err = s.prepareForwardReceiverSwitchTx(ctx, tx, accountID, *result.ReceiverID); err != nil {
			return result, err
		}
		if err = s.bindReceiverTx(ctx, tx, accountID, *result.ReceiverID); err != nil {
			return result, err
		}
	}
	if _, err = s.txExecContext(ctx, tx, `UPDATE forward_routes SET state='active',previous_target_email=?,receiver_id=?,activated_at=?,drain_until=?,last_error_message='',updated_at=? WHERE account_id=? AND id=?`, previousTarget, result.ReceiverID, timestamp(now), timestamp(drainUntil), next, accountID, routeID); err != nil {
		return result, err
	}
	if err = tx.Commit(); err != nil {
		return result, err
	}
	result.State = ForwardRouteActive
	result.PreviousTargetEmail = previousTarget
	result.ActivatedAt = &now
	result.DrainUntil = &drainUntil
	result.LastError = ""
	result.UpdatedAt = timeFromTimestamp(next)
	return result, nil
}

// prepareForwardReceiverSwitchTx detaches the legacy account cursor from the
// old source. The drain worker reads its saved position by receiver/version.
func (s *Store) prepareForwardReceiverSwitchTx(ctx context.Context, tx *sql.Tx, accountID, receiverID int64) error {
	var oldID *int64
	if err := s.txQueryRowContext(ctx, tx, `SELECT receiver_id FROM accounts WHERE id=?`, accountID).Scan(&oldID); err != nil {
		return err
	}
	if oldID != nil && *oldID == receiverID {
		return nil
	}
	if oldID != nil {
		if _, err := s.txExecContext(ctx, tx, `UPDATE latest_messages SET source_receiver_id=?,source_version=(SELECT source_version FROM mail_receivers WHERE id=?) WHERE source_receiver_id=0 AND alias_id IN (SELECT id FROM aliases WHERE account_id=?)`, *oldID, *oldID, accountID); err != nil {
			return err
		}
		if _, err := s.txExecContext(ctx, tx, `INSERT INTO receiver_seen_tasks(account_id,receiver_id,source_version,uid_validity,uid,created_at)
			SELECT t.account_id,r.id,r.source_version,t.uid_validity,t.uid,t.created_at FROM imap_seen_tasks t JOIN mail_receivers r ON r.id=? WHERE t.account_id=?
			ON CONFLICT(account_id,receiver_id,source_version,uid_validity,uid) DO NOTHING`, *oldID, accountID); err != nil {
			return err
		}
		if _, err := s.txExecContext(ctx, tx, `INSERT INTO receiver_consumed_messages(alias_id,receiver_id,source_version,uid_validity,uid,consumed_at)
			SELECT c.alias_id,r.id,r.source_version,c.uid_validity,c.uid,c.consumed_at FROM consumed_messages c JOIN aliases al ON al.id=c.alias_id JOIN mail_receivers r ON r.id=? WHERE al.account_id=?
			ON CONFLICT(alias_id,receiver_id,source_version,uid_validity,uid) DO NOTHING`, *oldID, accountID); err != nil {
			return err
		}
		if _, err := s.txExecContext(ctx, tx, `INSERT INTO receiver_imap_sync_states(receiver_id,source_version,account_id,uid_validity,last_uid,updated_at,active_window_since)
			SELECT r.id,r.source_version,s.account_id,s.uid_validity,s.last_uid,s.updated_at,COALESCE(w.since_at,0)
			FROM mail_receivers r JOIN imap_sync_states s ON s.account_id=?
			LEFT JOIN imap_active_windows w ON w.account_id=s.account_id AND w.uid_validity=s.uid_validity WHERE r.id=?
			ON CONFLICT(receiver_id,source_version) DO UPDATE SET uid_validity=excluded.uid_validity,last_uid=excluded.last_uid,updated_at=excluded.updated_at,active_window_since=excluded.active_window_since
			WHERE NOT EXISTS(SELECT 1 FROM mail_receivers WHERE id=excluded.receiver_id AND shared=TRUE)`, accountID, *oldID); err != nil {
			return err
		}
	}
	// Source-specific consumption and Seen work must not run on the new source.
	// Archived messages and public mailbox UID generations are retained.
	for _, query := range []string{
		`DELETE FROM imap_sync_states WHERE account_id=?`,
		`DELETE FROM alias_imap_sync_states WHERE alias_id IN (SELECT id FROM aliases WHERE account_id=?)`,
		`DELETE FROM imap_seen_tasks WHERE account_id=?`,
		`DELETE FROM consumed_messages WHERE alias_id IN (SELECT id FROM aliases WHERE account_id=?)`,
	} {
		if _, err := s.txExecContext(ctx, tx, query, accountID); err != nil {
			return err
		}
	}
	return nil
}

// SyncDirectForwardTarget reconciles persisted forward_routes after a direct
// self-mailbox HME forwardTo change so a previously active route does not
// stay falsely marked active (which would also block future SwitchForwardRoute
// transitions back to that route).
func (s *Store) SyncDirectForwardTarget(ctx context.Context, accountID int64, targetEmail string, drainUntil time.Time) error {
	return s.syncDirectForwardTarget(ctx, accountID, targetEmail, drainUntil, nil)
}

// SyncDirectForwardTargetForAccount reconciles persisted forward_routes inside
// the same row-locked transaction only after verifying the account identity
// still matches expected.
func (s *Store) SyncDirectForwardTargetForAccount(ctx context.Context, expected domain.Account, targetEmail string, drainUntil time.Time) error {
	if expected.ID < 1 {
		return ErrNativeAccountChanged
	}
	return s.syncDirectForwardTarget(ctx, expected.ID, targetEmail, drainUntil, &expected)
}

func (s *Store) syncDirectForwardTarget(ctx context.Context, accountID int64, targetEmail string, drainUntil time.Time, expected *domain.Account) error {
	targetEmail = domain.NormalizeEmail(sanitizePostgresText(targetEmail))
	if accountID < 1 || targetEmail == "" {
		return nil
	}
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.lockAccountForUpdate(ctx, tx, accountID); err != nil {
		return err
	}
	if expected != nil {
		rev := expectedAccountProxyRevision(*expected)
		if err := s.checkNativeAccountTx(ctx, tx, accountID, expected.LoginID(), &rev, expected.Email); err != nil {
			return err
		}
	}
	oldActive, oldErr := scanForwardRoute(s.txQueryRowContext(ctx, tx, `SELECT `+forwardRouteColumns+` FROM forward_routes WHERE account_id=? AND state='active'`, accountID))
	if errors.Is(oldErr, sql.ErrNoRows) {
		return nil
	}
	if oldErr != nil {
		return oldErr
	}
	if strings.EqualFold(oldActive.TargetEmail, targetEmail) {
		return nil
	}
	now := s.now()
	next, err := s.nextAccountVersion(timestamp(oldActive.UpdatedAt))
	if err != nil {
		return err
	}
	if oldActive.ReceiverID != nil {
		if _, err = s.createForwardRouteTx(ctx, tx, ForwardRoute{
			AccountID:   accountID,
			TargetEmail: oldActive.TargetEmail,
			State:       ForwardRouteDraining,
			ReceiverID:  oldActive.ReceiverID,
			DrainUntil:  &drainUntil,
		}); err != nil {
			return err
		}
	}
	verifiedTS := timestamp(now)
	if oldActive.VerifiedAt != nil {
		verifiedTS = timestamp(*oldActive.VerifiedAt)
	}
	if _, err = s.txExecContext(ctx, tx, `UPDATE forward_routes
		SET state='verified',
		    previous_target_email=?,
		    verified_at=?,
		    activated_at=NULL,
		    drain_until=NULL,
		    last_error_message='',
		    updated_at=?
		WHERE account_id=? AND id=?`,
		targetEmail, verifiedTS, next, accountID, oldActive.ID); err != nil {
		return err
	}
	return tx.Commit()
}
