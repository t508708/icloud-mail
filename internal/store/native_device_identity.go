package store

import (
	"context"
	"database/sql"
	"errors"

	"icloud-api/internal/domain"
)

var ErrDeviceIdentityConflict = errors.New("DEVICE_IDENTITY_CONFLICT")
var ErrDeviceReplaceConfirmRequired = errors.New("DEVICE_REPLACE_CONFIRM_REQUIRED")

// NativeIdentityPeer contains encrypted identity material for an in-process
// comparison. It must never be returned by an HTTP handler or logged.
type NativeIdentityPeer struct {
	AccountID                                     int64
	AppleID, Ciphertext, DeviceName, DeviceIDHash string
}

func (s *Store) ListNativeIdentityPeers(ctx context.Context, except int64) ([]NativeIdentityPeer, error) {
	return s.nativeIdentityPeers(ctx, nil, except)
}

func (s *Store) nativeIdentityPeers(ctx context.Context, tx *sql.Tx, except int64) ([]NativeIdentityPeer, error) {
	query := `SELECT a.id,COALESCE(NULLIF(a.apple_login_id,''),a.email),COALESCE(n.device_ciphertext,''),
		COALESCE(p.device_name,''),COALESCE(n.device_id_hash,'') FROM accounts a
		LEFT JOIN apple_native_devices n ON n.account_id=a.id LEFT JOIN apple_aps_devices p ON p.account_id=a.id
		WHERE a.id<>? AND (n.account_id IS NOT NULL OR p.account_id IS NOT NULL)`
	var rows *sql.Rows
	var err error
	if tx == nil {
		rows, err = s.queryContext(ctx, query, except)
	} else {
		rows, err = s.txQueryContext(ctx, tx, query, except)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var peers []NativeIdentityPeer
	for rows.Next() {
		var p NativeIdentityPeer
		if err := rows.Scan(&p.AccountID, &p.AppleID, &p.Ciphertext, &p.DeviceName, &p.DeviceIDHash); err != nil {
			return nil, err
		}
		peers = append(peers, p)
	}
	return peers, rows.Err()
}

// Serialize comparisons and publication across processes, keeping plaintext out
// of SQL. The callback only decrypts supplied rows and must not access the DB.
func (s *Store) PublishUniqueNativeDevice(ctx context.Context, expected string, device domain.NativeDevice, appleID string, revision int64, replace, confirmed bool, check func([]NativeIdentityPeer) error) error {
	if !validNativeDevicePublication(device) || check == nil {
		return ErrDeviceFirstInput
	}
	var challengesExpired int64
	if err := s.nativeWriteTx(ctx, device.AccountID, appleID, &revision, func(tx *sql.Tx) error {
		challengesExpired = 0
		if _, err := s.txExecContext(ctx, tx, `SELECT pg_advisory_xact_lock(7301944810)`); err != nil {
			return err
		}
		peers, err := s.nativeIdentityPeers(ctx, tx, device.AccountID)
		if err != nil {
			return err
		}
		if err := check(peers); err != nil {
			return err
		}
		if replace {
			var protected bool
			if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM apple_aps_devices WHERE account_id=?)
				OR EXISTS(SELECT 1 FROM apple_native_devices WHERE account_id=? AND has_aps_credential=TRUE)`, device.AccountID, device.AccountID).Scan(&protected); err != nil {
				return err
			}
			if protected && !confirmed {
				return ErrDeviceReplaceConfirmRequired
			}
		}
		if err := s.compareAndSwapNativeDeviceTx(ctx, tx, expected, device); err != nil {
			return err
		}
		if !replace {
			return nil
		}
		for _, table := range []string{"apple_aps_devices", "apple_device_list_snapshots", "apple_native_sessions", "apple_store_sessions", "apple_family_snapshots"} {
			if _, err := s.txExecContext(ctx, tx, `DELETE FROM `+table+` WHERE account_id=?`, device.AccountID); err != nil {
				return err
			}
		}
		now := deviceFirstMillis(s.now())
		for _, statement := range []string{
			`UPDATE device_generations SET status='retired',encrypted_bundle='',updated_at=? WHERE account_id=?`,
			`UPDATE capability_sessions SET status='revoked',next_retry_at=NULL,updated_at=? WHERE account_id=?`,
			`UPDATE account_jobs SET status='cancelled',locked_by='',locked_until=NULL,updated_at=? WHERE account_id=? AND status IN ('pending','running')`,
		} {
			if _, err := s.txExecContext(ctx, tx, statement, now, device.AccountID); err != nil {
				return err
			}
		}
		challengeRes, err := s.txExecContext(ctx, tx, `UPDATE auth_challenges SET status='expired',resolved_at=? WHERE account_id=? AND status='pending'`, now, device.AccountID)
		if err != nil {
			return err
		}
		challengesExpired, _ = challengeRes.RowsAffected()
		_, err = s.insertDeviceCandidateTx(ctx, tx, DeviceGeneration{AccountID: device.AccountID, Provider: device.Provider, DeviceIDHash: device.DeviceIDHash})
		return err
	}); err != nil {
		return err
	}
	if challengesExpired > 0 {
		s.PublishOperationalEvent("auth_challenge", "info", device.AccountID, s.now())
	}
	return nil
}
