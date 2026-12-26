package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"icloud-api/internal/domain"
)

// Device publication fences delayed provisioning against replacement identities.
func (s *Store) CompareAndSwapNativeDeviceForAccount(ctx context.Context, expected string, device domain.NativeDevice, appleID string, revision int64) error {
	if !validNativeDevicePublication(device) {
		return ErrNativeAccountChanged
	}
	return s.nativeWriteTx(ctx, device.AccountID, appleID, &revision, func(tx *sql.Tx) error {
		return s.compareAndSwapNativeDeviceTx(ctx, tx, expected, device)
	})
}

// Publish both credential records only while both captured sources still match.
func (s *Store) CompareAndSwapNativeDeviceAndAPSForAccount(ctx context.Context, expectedDevice, expectedAPS string, device domain.NativeDevice, aps AppleAPSDevice, appleID string, revision int64) error {
	if !validNativeDevicePublication(device) || aps.AccountID != device.AccountID ||
		!hasAPSCiphertextPrefix(aps.Ciphertext) || !aps.CertNotAfter.After(s.now()) {
		return ErrNativeAccountChanged
	}
	return s.nativeWriteTx(ctx, device.AccountID, appleID, &revision, func(tx *sql.Tx) error {
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, aps.Ciphertext); err != nil {
			return err
		}
		var currentAPS string
		err := s.txQueryRowContext(ctx, tx, `SELECT encrypted_payload FROM apple_aps_devices WHERE account_id=?`, device.AccountID).Scan(&currentAPS)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if currentAPS != expectedAPS || errors.Is(err, sql.ErrNoRows) && expectedAPS != "" {
			return ErrNativeAccountChanged
		}
		if err := s.compareAndSwapNativeDeviceTx(ctx, tx, expectedDevice, device); err != nil {
			return err
		}
		_, err = s.txExecContext(ctx, tx, `INSERT INTO apple_aps_devices
		(account_id,enabled,cert_subject,cert_not_after,push_token_fingerprint,encrypted_payload,updated_at)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(account_id) DO UPDATE SET
		enabled=excluded.enabled,cert_subject=excluded.cert_subject,cert_not_after=excluded.cert_not_after,
		push_token_fingerprint=excluded.push_token_fingerprint,encrypted_payload=excluded.encrypted_payload,
		connection_state='disconnected',last_connected_at=NULL,last_error_message='',rotation_reregister_pending=FALSE,updated_at=excluded.updated_at`,
			aps.AccountID, aps.Enabled, aps.CertSubject, timestamp(aps.CertNotAfter), aps.Fingerprint, aps.Ciphertext, timestamp(s.now()))
		return err
	})
}

func validNativeDevicePublication(device domain.NativeDevice) bool {
	return device.AccountID > 0 && (device.Provider == "remote_v3" || device.Provider == "sidecar_adi") &&
		(strings.HasPrefix(device.DeviceCiphertext, "an1.") || strings.HasPrefix(device.DeviceCiphertext, "an2.")) && len(device.DeviceIDHash) <= 16
}

func (s *Store) compareAndSwapNativeDeviceTx(ctx context.Context, tx *sql.Tx, expected string, device domain.NativeDevice) error {
	var current string
	err := s.txQueryRowContext(ctx, tx, `SELECT device_ciphertext FROM apple_native_devices WHERE account_id=?`, device.AccountID).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if current != expected || errors.Is(err, sql.ErrNoRows) && expected != "" {
		return ErrNativeAccountChanged
	}
	now := timestamp(s.now())
	_, err = s.txExecContext(ctx, tx, `INSERT INTO apple_native_devices
		(account_id,provider,device_id_hash,provisioned,has_aps_credential,device_ciphertext,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(account_id) DO UPDATE SET
		provider=excluded.provider,device_id_hash=excluded.device_id_hash,provisioned=excluded.provisioned,
		has_aps_credential=excluded.has_aps_credential,device_ciphertext=excluded.device_ciphertext,updated_at=excluded.updated_at`,
		device.AccountID, device.Provider, device.DeviceIDHash, device.Provisioned, device.HasAPSCredential, device.DeviceCiphertext, now, now)
	if isUniqueConstraintError(err) {
		return ErrDeviceIdentityConflict
	}
	return err
}
