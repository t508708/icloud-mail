package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

const accountLeaseColumns = `account_id, owner_id, owner_epoch, lease_until, draining, closed_ack_at, created_at, updated_at`

// AccountLeaseHandoverGrace exceeds the runtime's 30-second drain deadline.
const AccountLeaseHandoverGrace = 35 * time.Second

type deviceFirstScanner interface{ Scan(...any) error }

func deviceFirstMillis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().UnixMilli()
}

func deviceFirstTime(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.UnixMilli(n).UTC()
}

func deviceFirstNullable(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return deviceFirstMillis(t)
}

func deviceFirstNullTime(n sql.NullInt64) time.Time {
	if !n.Valid {
		return time.Time{}
	}
	return deviceFirstTime(n.Int64)
}

func scanAccountLease(row deviceFirstScanner) (AccountRuntimeLease, error) {
	var lease AccountRuntimeLease
	var until, created, updated int64
	var ack sql.NullInt64
	err := row.Scan(&lease.AccountID, &lease.OwnerID, &lease.OwnerEpoch, &until, &lease.Draining, &ack, &created, &updated)
	lease.LeaseUntil, lease.ClosedAckAt = deviceFirstTime(until), deviceFirstNullTime(ack)
	lease.CreatedAt, lease.UpdatedAt = deviceFirstTime(created), deviceFirstTime(updated)
	return lease, err
}

func deviceFirstAffected(result sql.Result, err error, conflict error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return conflict
	}
	return nil
}

// Lock accounts before their runtime rows, also serializing generation allocation.
func (s *Store) beginDeviceFirstTx(ctx context.Context, accountID int64) (*sql.Tx, error) {
	if accountID <= 0 {
		return nil, ErrDeviceFirstInput
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := s.lockAccountForUpdate(ctx, tx, accountID); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (s *Store) accountLeaseTx(ctx context.Context, tx *sql.Tx, accountID int64) (AccountRuntimeLease, error) {
	return scanAccountLease(s.txQueryRowContext(ctx, tx, `SELECT `+accountLeaseColumns+` FROM account_runtime_leases WHERE account_id = ?`, accountID))
}

func (s *Store) fenceAccountLeaseTx(ctx context.Context, tx *sql.Tx, lease AccountRuntimeLease) error {
	current, err := s.accountLeaseTx(ctx, tx, lease.AccountID)
	if errors.Is(err, ErrNotFound) {
		return ErrAccountLeaseLost
	}
	if err != nil {
		return err
	}
	if current.OwnerID == "" || current.OwnerID != lease.OwnerID || current.OwnerEpoch != lease.OwnerEpoch ||
		current.Draining || !current.ClosedAckAt.IsZero() || !current.LeaseUntil.After(s.now()) {
		return ErrAccountLeaseLost
	}
	return nil
}

func (s *Store) GetAccountLease(ctx context.Context, accountID int64) (AccountRuntimeLease, error) {
	return scanAccountLease(s.queryRowContext(ctx, `SELECT `+accountLeaseColumns+` FROM account_runtime_leases WHERE account_id = ?`, accountID))
}

func (s *Store) AcquireAccountLease(ctx context.Context, accountID int64, owner string, ttl time.Duration) (AccountRuntimeLease, error) {
	if strings.TrimSpace(owner) == "" || ttl < time.Millisecond {
		return AccountRuntimeLease{}, ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, accountID)
	if err != nil {
		return AccountRuntimeLease{}, err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now().UTC()
	lease, err := s.accountLeaseTx(ctx, tx, accountID)
	if errors.Is(err, ErrNotFound) {
		_, err = s.txExecContext(ctx, tx, `INSERT INTO account_runtime_leases
			(account_id,owner_id,owner_epoch,lease_until,draining,closed_ack_at,created_at,updated_at)
			VALUES(?,?,1,?,FALSE,NULL,?,?)`, accountID, owner, deviceFirstMillis(now.Add(ttl)), deviceFirstMillis(now), deviceFirstMillis(now))
	} else if err == nil {
		if lease.OwnerID == owner && !lease.Draining && lease.ClosedAckAt.IsZero() {
			_, err = s.txExecContext(ctx, tx, `UPDATE account_runtime_leases SET lease_until=?,updated_at=? WHERE account_id=?`,
				deviceFirstMillis(now.Add(ttl)), deviceFirstMillis(now), accountID)
			if err != nil {
				return AccountRuntimeLease{}, err
			}
			lease.LeaseUntil, lease.UpdatedAt = deviceFirstTime(deviceFirstMillis(now.Add(ttl))), deviceFirstTime(deviceFirstMillis(now))
			return lease, tx.Commit()
		}
		if lease.OwnerID != "" && lease.ClosedAckAt.IsZero() {
			if lease.LeaseUntil.After(now) && !lease.Draining {
				return AccountRuntimeLease{}, ErrAccountLeaseHeld
			}
			if now.Before(lease.LeaseUntil.Add(AccountLeaseHandoverGrace)) {
				return AccountRuntimeLease{}, ErrAwaitingHandover
			}
		}
		if lease.OwnerEpoch == math.MaxInt64 {
			return AccountRuntimeLease{}, ErrDeviceFirstConflict
		}
		if lease.OwnerID != "" || !lease.ClosedAckAt.IsZero() {
			prefix := fmt.Sprintf("runtime:%d:", accountID)
			bootstrap := fmt.Sprintf("runtime-restore:%d", accountID)
			bootstrapPrefix := bootstrap + ":%"
			nowMs := deviceFirstMillis(now)
			_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET status='cancelled',locked_by='',locked_until=NULL,
				last_error_code='runtime_handover',updated_at=?
				WHERE account_id=? AND owner_epoch>0 AND owner_epoch<=? AND status IN ('pending','running')
				AND ((job_type='aps_heartbeat' AND dedupe_key=?)
				OR (job_type='device_registration' AND dedupe_key=?)
				OR (job_type='session_restore' AND (dedupe_key=? OR dedupe_key=? OR dedupe_key LIKE ?))
				OR (job_type='business_snapshot' AND dedupe_key=?)
				OR (job_type='aps_certificate_rotation' AND dedupe_key=?)
				OR (job_type='native_session_renewal' AND dedupe_key=?)
				OR (job_type='commerce_maintenance' AND dedupe_key=?)
				OR (job_type='plus_snapshot' AND dedupe_key=?))
				AND (status='running'
				OR dedupe_key=? OR dedupe_key LIKE ?
				OR job_type IN ('commerce_maintenance','plus_snapshot')
				OR next_run_at<=?
				OR (job_type='aps_heartbeat' AND EXISTS (SELECT 1 FROM accounts a WHERE a.id=account_jobs.account_id AND a.enabled=FALSE)))`,
				nowMs, accountID, lease.OwnerEpoch,
				prefix+"aps_heartbeat", prefix+"device_registration", prefix+"session_restore", bootstrap,
				bootstrapPrefix, prefix+"business_snapshot",
				prefix+"aps_certificate_rotation", prefix+"native_session_renewal", prefix+"commerce_maintenance", prefix+"plus_snapshot",
				bootstrap, bootstrapPrefix, nowMs)
			if err != nil {
				return AccountRuntimeLease{}, err
			}
		}
		_, err = s.txExecContext(ctx, tx, `UPDATE account_runtime_leases SET owner_id=?,owner_epoch=owner_epoch+1,
			lease_until=?,draining=FALSE,closed_ack_at=NULL,updated_at=? WHERE account_id=?`,
			owner, deviceFirstMillis(now.Add(ttl)), deviceFirstMillis(now), accountID)
	}
	if err != nil {
		return AccountRuntimeLease{}, err
	}
	lease, err = s.accountLeaseTx(ctx, tx, accountID)
	if err != nil {
		return AccountRuntimeLease{}, err
	}
	if err := tx.Commit(); err != nil {
		return AccountRuntimeLease{}, err
	}
	return lease, nil
}

type AccountLeaseRenewal struct {
	ID                int64  `json:"id"`
	Epoch             int64  `json:"epoch"`
	Updated           int64  `json:"updated"`
	Enabled           bool   `json:"enabled"`
	LoginRevision     int64  `json:"login_revision"`
	LoginEnabled      bool   `json:"login_enabled"`
	ProxyRevision     int64  `json:"proxy_revision"`
	MailboxRevision   int64  `json:"mailbox_revision"`
	TransportRevision int64  `json:"transport_revision"`
	ReceiveMode       string `json:"receive_mode"`
	Email             string `json:"email"`
	AppleLoginID      string `json:"apple_login_id"`
}

// Health and alias writes also advance accounts.updated_at. On a version
// change compare the source identity before stopping a healthy connection.
func (s *Store) RenewAccountLeasesBatch(ctx context.Context, owner string, batch []AccountLeaseRenewal, ttl time.Duration) (map[int64]time.Time, error) {
	if owner == "" || ttl < time.Millisecond {
		return nil, ErrDeviceFirstInput
	}
	renewed := make(map[int64]time.Time, len(batch))
	if len(batch) == 0 {
		return renewed, nil
	}
	batch = slices.Clone(batch)
	sort.SliceStable(batch, func(i, j int) bool { return batch[i].ID < batch[j].ID })
	batch = slices.CompactFunc(batch, func(a, b AccountLeaseRenewal) bool { return a.ID == b.ID })
	now := s.now()
	const maxBatch = 50
	for chunk := range slices.Chunk(batch, maxBatch) {
		if err := s.renewAccountLeaseChunk(ctx, owner, chunk, now, ttl, renewed); err != nil {
			return nil, err
		}
	}
	return renewed, nil
}

func (s *Store) renewAccountLeaseChunk(ctx context.Context, owner string, batch []AccountLeaseRenewal, now time.Time, ttl time.Duration, renewed map[int64]time.Time) error {
	ids := make([]int64, len(batch))
	for i, lease := range batch {
		ids[i] = lease.ID
	}
	data, err := json.Marshal(batch)
	if err != nil {
		return err
	}
	// The UPDATE join plan alone cannot guarantee a stable lock order.
	rows, err := s.queryContext(WithScopedMailboxInvalidation(ctx), `WITH locked AS (
		SELECT l.account_id FROM account_runtime_leases l
		WHERE l.account_id = ANY($6::bigint[]) AND l.owner_id = $4
		ORDER BY l.account_id FOR UPDATE OF l
	)
	UPDATE account_runtime_leases l SET lease_until=$1, updated_at=$2
		FROM jsonb_to_recordset($3::jsonb) AS b(id bigint,epoch bigint,updated bigint,enabled boolean,
		 login_revision bigint,login_enabled boolean,proxy_revision bigint,mailbox_revision bigint,transport_revision bigint,
		 receive_mode text,email text,apple_login_id text)
		JOIN locked ON locked.account_id=b.id
		JOIN accounts a ON a.id=b.id AND a.enabled=b.enabled
		LEFT JOIN account_auto_login_configs c ON c.account_id=a.id
		LEFT JOIN account_proxy_configs p ON p.account_id=a.id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id
		LEFT JOIN account_mail_transports mt ON mt.account_id=a.id
		WHERE l.account_id=b.id AND l.owner_id=$4 AND l.owner_epoch=b.epoch
		AND l.lease_until>$2 AND NOT l.draining AND l.closed_ack_at IS NULL
		AND COALESCE(c.revision,0)=b.login_revision AND COALESCE(c.enabled,FALSE)=b.login_enabled
		AND COALESCE(p.revision,0)=b.proxy_revision
		AND (a.updated_at=b.updated OR (a.email=b.email AND a.apple_login_id=b.apple_login_id AND a.receive_mode=b.receive_mode
		 AND COALESCE(ms.updated_at,0)=b.mailbox_revision
		 AND COALESCE(mt.updated_at,0)=b.transport_revision))
		AND (a.enabled OR (`+runtimeAPSAccountSQL+` AND d.cert_not_after>$5)))
		RETURNING l.account_id,l.lease_until`, deviceFirstMillis(now.Add(ttl)), deviceFirstMillis(now), string(data), owner, timestamp(now), ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, until int64
		if err := rows.Scan(&id, &until); err != nil {
			return err
		}
		renewed[id] = deviceFirstTime(until)
	}
	return rows.Err()
}

func (s *Store) RenewAccountLease(ctx context.Context, lease AccountRuntimeLease, ttl time.Duration) (AccountRuntimeLease, error) {
	if ttl < time.Millisecond {
		return AccountRuntimeLease{}, ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, lease.AccountID)
	if err != nil {
		return AccountRuntimeLease{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.fenceAccountLeaseTx(ctx, tx, lease); err != nil {
		return AccountRuntimeLease{}, err
	}
	now := s.now()
	_, err = s.txExecContext(ctx, tx, `UPDATE account_runtime_leases SET lease_until=?,updated_at=? WHERE account_id=? AND owner_id=? AND owner_epoch=?`,
		deviceFirstMillis(now.Add(ttl)), deviceFirstMillis(now), lease.AccountID, lease.OwnerID, lease.OwnerEpoch)
	if err != nil {
		return AccountRuntimeLease{}, err
	}
	current, err := s.accountLeaseTx(ctx, tx, lease.AccountID)
	if err != nil {
		return AccountRuntimeLease{}, err
	}
	if err := tx.Commit(); err != nil {
		return AccountRuntimeLease{}, err
	}
	return current, nil
}

func (s *Store) changeAccountLease(ctx context.Context, lease AccountRuntimeLease, action string) error {
	tx, err := s.beginDeviceFirstTx(ctx, lease.AccountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := s.accountLeaseTx(ctx, tx, lease.AccountID)
	if errors.Is(err, ErrNotFound) {
		return ErrAccountLeaseLost
	}
	if err != nil {
		return err
	}
	if current.OwnerID == "" || current.OwnerID != lease.OwnerID || current.OwnerEpoch != lease.OwnerEpoch {
		return ErrAccountLeaseLost
	}
	now := s.now()
	var result sql.Result
	switch action {
	case "drain":
		result, err = s.txExecContext(ctx, tx, `UPDATE account_runtime_leases SET draining=TRUE,updated_at=? WHERE account_id=? AND owner_id=? AND owner_epoch=?`,
			deviceFirstMillis(now), lease.AccountID, lease.OwnerID, lease.OwnerEpoch)
	case "ack":
		if !current.Draining && current.LeaseUntil.After(now) {
			return ErrAwaitingHandover
		}
		result, err = s.txExecContext(ctx, tx, `UPDATE account_runtime_leases SET draining=TRUE,
			closed_ack_at=COALESCE(closed_ack_at,?),updated_at=? WHERE account_id=? AND owner_id=? AND owner_epoch=?`,
			deviceFirstMillis(now), deviceFirstMillis(now), lease.AccountID, lease.OwnerID, lease.OwnerEpoch)
	case "release":
		if current.ClosedAckAt.IsZero() {
			return ErrAwaitingHandover
		}
		result, err = s.txExecContext(ctx, tx, `UPDATE account_runtime_leases SET owner_id='',lease_until=0,draining=FALSE,updated_at=?
			WHERE account_id=? AND owner_id=? AND owner_epoch=? AND closed_ack_at IS NOT NULL`, deviceFirstMillis(now), lease.AccountID, lease.OwnerID, lease.OwnerEpoch)
	default:
		return ErrDeviceFirstInput
	}
	if err := deviceFirstAffected(result, err, ErrAccountLeaseLost); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) BeginDrainAccountLease(ctx context.Context, lease AccountRuntimeLease) error {
	return s.changeAccountLease(ctx, lease, "drain")
}

// Call only after the old runtime has closed its connections and child workers.
func (s *Store) AcknowledgeAccountLease(ctx context.Context, lease AccountRuntimeLease) error {
	return s.changeAccountLease(ctx, lease, "ack")
}

// Keep the row so the next owner never reuses an earlier fencing epoch.
func (s *Store) ReleaseAccountLease(ctx context.Context, lease AccountRuntimeLease) error {
	return s.changeAccountLease(ctx, lease, "release")
}

// The caller supplies the nanosecond certificate deadline and closes EXISTS.
const runtimeAPSAccountSQL = `EXISTS (SELECT 1 FROM apple_native_sessions ns
	JOIN apple_aps_devices d ON d.account_id=ns.account_id AND d.enabled
	WHERE ns.account_id=a.id AND ns.status='authenticated' AND ns.session_ciphertext<>''`

const disabledNativeLoggedInSQL = `EXISTS (
	SELECT 1 FROM apple_native_sessions ns
	WHERE ns.account_id = a.id
	  AND ns.session_ciphertext <> ''
	  AND (ns.status = 'authenticated' OR (ns.status = 'expired' AND COALESCE(ns.authenticated_at, 0) > 0))
)`

// ListRuntimeDeviceAccountIDs returns all iCloud account IDs that should be
// managed by the native device runtime: enabled accounts plus disabled accounts
// whose native device sign-in has succeeded so trusted-device sign-in approvals
// and 2FA codes stay online while disabled.
func (s *Store) ListRuntimeDeviceAccountIDs(ctx context.Context, limit, offset int) ([]int64, error) {
	if limit <= 0 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.queryContext(ctx, `SELECT a.id
		FROM accounts a
		LEFT JOIN account_mailbox_settings ams ON ams.account_id = a.id
		WHERE COALESCE(ams.mailbox_type, 'icloud') = 'icloud'
		  AND (a.enabled = TRUE OR `+disabledNativeLoggedInSQL+`)
		ORDER BY a.id ASC
		LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := make([]int64, 0, limit)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// CleanupStaleAccountLeases releases expired/draining leases and retires
// disabled accounts whose native device sign-in never succeeded, while keeping
// logged-in native devices, APS, and pending approval challenges online.
func (s *Store) CleanupStaleAccountLeases(ctx context.Context, owner string) error {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return ErrDeviceFirstInput
	}
	now := s.now().UTC()
	nowMs := deviceFirstMillis(now)
	disabledUnauthenticatedAccount := `EXISTS (SELECT 1 FROM accounts a WHERE a.id = %s.account_id AND a.enabled = FALSE AND NOT ` + disabledNativeLoggedInSQL + `)`
	if _, err := s.execContext(ctx, `UPDATE account_runtime_leases SET closed_ack_at=COALESCE(closed_ack_at,?), owner_id='', lease_until=0, draining=FALSE, updated_at=?
		WHERE (owner_id=? AND (draining=TRUE OR lease_until<=?))
		   OR (owner_id<>'' AND closed_ack_at IS NULL AND lease_until<=?)
		   OR (owner_id<>'' AND closed_ack_at IS NULL AND `+fmt.Sprintf(disabledUnauthenticatedAccount, "account_runtime_leases")+`)`,
		nowMs, nowMs, owner, nowMs, nowMs); err != nil {
		return err
	}
	if _, err := s.execContext(ctx, `UPDATE apple_aps_devices SET connection_state='disconnected', updated_at=?
		WHERE connection_state<>'disconnected'
		  AND `+fmt.Sprintf(disabledUnauthenticatedAccount, "apple_aps_devices"), timestamp(now)); err != nil {
		return err
	}
	if _, err := s.execContext(ctx, `UPDATE auth_challenges SET status='expired', resolved_at=?
		WHERE status='pending'
		  AND `+fmt.Sprintf(disabledUnauthenticatedAccount, "auth_challenges"), nowMs); err != nil {
		return err
	}
	_, err := s.execContext(ctx, `UPDATE account_jobs SET status='cancelled', locked_by='', locked_until=NULL, last_error_code='', last_error_message='', updated_at=?
		WHERE status IN ('pending','running')
		  AND (
		    job_type IN ('commerce_maintenance','plus_snapshot')
		    OR (job_type<>'aps_heartbeat' AND EXISTS (SELECT 1 FROM accounts a WHERE a.id=account_jobs.account_id AND a.enabled=FALSE))
		    OR `+fmt.Sprintf(disabledUnauthenticatedAccount, "account_jobs")+`
		  )`, nowMs)
	return err
}
