package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

type AppleAPSDevice struct {
	AccountID                 int64
	Enabled                   bool
	CertSubject               string
	CertNotAfter              time.Time
	Fingerprint               string
	Ciphertext                string
	State                     string
	LastConnectedAt           *time.Time
	LastError                 string
	DeviceName                string
	DeviceRegistered          bool
	LastRegisteredAt          *time.Time
	RotationReregisterPending bool
}

func (s *Store) GetAppleAPSDevice(ctx context.Context, accountID int64) (AppleAPSDevice, error) {
	var device AppleAPSDevice
	var expiry int64
	var connected, registered sql.NullInt64
	err := s.queryRowContext(ctx, `SELECT account_id,enabled,cert_subject,cert_not_after,push_token_fingerprint,
		encrypted_payload,connection_state,last_connected_at,last_error_message,
		device_name,device_registered,last_registered_at,rotation_reregister_pending FROM apple_aps_devices WHERE account_id=?`, accountID).
		Scan(&device.AccountID, &device.Enabled, &device.CertSubject, &expiry, &device.Fingerprint,
			&device.Ciphertext, &device.State, &connected, &device.LastError,
			&device.DeviceName, &device.DeviceRegistered, &registered, &device.RotationReregisterPending)
	device.CertNotAfter = timeFromTimestamp(expiry)
	if connected.Valid {
		value := timeFromTimestamp(connected.Int64)
		device.LastConnectedAt = &value
	}
	if registered.Valid {
		value := timeFromTimestamp(registered.Int64)
		device.LastRegisteredAt = &value
	}
	return device, err
}

func (s *Store) SaveAppleAPSDevice(ctx context.Context, d AppleAPSDevice, email string, revision int64) error {
	if !hasAPSCiphertextPrefix(d.Ciphertext) || d.CertNotAfter.IsZero() {
		return ErrNativeAccountChanged
	}
	return s.nativeWriteTx(ctx, d.AccountID, email, &revision, func(tx *sql.Tx) error {
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, d.Ciphertext); err != nil {
			return err
		}
		_, err := s.txExecContext(ctx, tx, `INSERT INTO apple_aps_devices
			(account_id,enabled,cert_subject,cert_not_after,push_token_fingerprint,encrypted_payload,updated_at)
			VALUES(?,?,?,?,?,?,?) ON CONFLICT(account_id) DO UPDATE SET
			enabled=excluded.enabled,cert_subject=excluded.cert_subject,cert_not_after=excluded.cert_not_after,
			push_token_fingerprint=excluded.push_token_fingerprint,encrypted_payload=excluded.encrypted_payload,
			connection_state='disconnected',last_connected_at=NULL,last_error_message='',rotation_reregister_pending=FALSE,updated_at=excluded.updated_at`,
			d.AccountID, d.Enabled, d.CertSubject, timestamp(d.CertNotAfter), d.Fingerprint, d.Ciphertext, timestamp(s.now()))
		return err
	})
}

func (s *Store) UpdateAppleAPSConnection(ctx context.Context, d AppleAPSDevice, previous, email string, revision int64) error {
	return s.nativeWriteTx(ctx, d.AccountID, email, &revision, func(tx *sql.Tx) error {
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, d.Ciphertext); err != nil {
			return err
		}
		var connected any
		if d.LastConnectedAt != nil {
			connected = timestamp(*d.LastConnectedAt)
		}
		res, err := s.txExecContext(ctx, tx, `UPDATE apple_aps_devices SET push_token_fingerprint=?,
			encrypted_payload=?,connection_state=?,last_connected_at=?,last_error_message=?,updated_at=?
   WHERE account_id=? AND enabled=TRUE AND encrypted_payload=?
   AND NOT EXISTS (SELECT 1 FROM account_risk_states rs WHERE rs.account_id=apple_aps_devices.account_id AND rs.state='frozen_locked')`,
			d.Fingerprint, d.Ciphertext, d.State, connected, d.LastError, timestamp(s.now()), d.AccountID, previous)
		if err != nil {
			return err
		}
		count, err := res.RowsAffected()
		if err == nil && count != 1 {
			return ErrNativeAccountChanged
		}
		return err
	})
}

func (s *Store) UpdateAppleAPSRegistration(ctx context.Context, accountID int64, deviceName string, registeredAt time.Time, expectedCiphertext string, requireRegisteredIntent bool, email string, revision int64) error {
	if strings.TrimSpace(expectedCiphertext) == "" {
		return ErrNativeAccountChanged
	}
	return s.nativeWriteTx(ctx, accountID, email, &revision, func(tx *sql.Tx) error {
		query := `UPDATE apple_aps_devices SET device_name=?,device_registered=TRUE,last_registered_at=?,rotation_reregister_pending=FALSE,updated_at=?
			WHERE account_id=? AND enabled=TRUE AND encrypted_payload=?`
		if requireRegisteredIntent {
			query += ` AND (device_registered=TRUE OR rotation_reregister_pending=TRUE)`
		}
		query += ` AND NOT EXISTS (SELECT 1 FROM account_risk_states rs WHERE rs.account_id=apple_aps_devices.account_id AND rs.state='frozen_locked')`
		res, err := s.txExecContext(ctx, tx, query,
			strings.TrimSpace(deviceName), timestamp(registeredAt), timestamp(s.now()), accountID, expectedCiphertext)
		if err != nil {
			return err
		}
		count, err := res.RowsAffected()
		if err == nil && count != 1 {
			return ErrNativeAccountChanged
		}
		return err
	})
}

const (
	apsRegistrationFailureMessage         = "Apple 设备注册失败，请重新注册设备"
	apsPeriodicRegistrationFailureMessage = "Apple 设备定期注册失败，请重新注册设备"
)

func (s *Store) ClearAppleAPSRegistration(ctx context.Context, accountID int64, email string, revision int64) error {
	return s.nativeWriteTx(ctx, accountID, email, &revision, func(tx *sql.Tx) error {
		_, err := s.txExecContext(ctx, tx,
			`UPDATE apple_aps_devices
			SET device_registered=FALSE,
				rotation_reregister_pending=FALSE,
				last_error_message=CASE WHEN last_error_message IN (?,?) THEN '' ELSE last_error_message END,
				updated_at=?
			WHERE account_id=?`,
			apsRegistrationFailureMessage, apsPeriodicRegistrationFailureMessage, timestamp(s.now()), accountID)
		return err
	})
}

func (s *Store) DeleteAppleAPSDevice(ctx context.Context, accountID int64) error {
	tx, err := s.poolTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, accountID); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM apple_device_list_snapshots WHERE account_id=?`, accountID); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM apple_aps_devices WHERE account_id=?`, accountID); err != nil {
		return err
	}
	return tx.Commit()
}
