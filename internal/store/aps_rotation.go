package store

import (
	"context"
	"database/sql"
	"strings"

	"icloud-api/internal/domain"
)

// APSTokenRotation publishes a Courier ACK together with the device binding.
type APSTokenRotation struct {
	LoginID                  string
	ProxyRevision            int64
	OwnerEpoch               int64
	PreviousAPSCiphertext    string
	PreviousNativeCiphertext string
	PreviousGenerationBundle string
	APS                      AppleAPSDevice
	Native                   domain.NativeDevice
	Generation               DeviceGeneration
}

func (s *Store) RotateAppleAPSToken(ctx context.Context, change APSTokenRotation) error {
	if change.APS.AccountID < 1 || !hasAPSCiphertextPrefix(change.APS.Ciphertext) || change.Native.AccountID != 0 && (change.Native.AccountID != change.APS.AccountID || !strings.HasPrefix(change.Native.DeviceCiphertext, "an1.") && !strings.HasPrefix(change.Native.DeviceCiphertext, "an2.")) {
		return ErrNativeAccountChanged
	}
	return s.nativeWriteTx(ctx, change.APS.AccountID, change.LoginID, &change.ProxyRevision, func(tx *sql.Tx) error {
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, change.APS.Ciphertext, change.Native.DeviceCiphertext, change.Generation.EncryptedBundle); err != nil {
			return err
		}
		if change.OwnerEpoch > 0 {
			lease, err := s.accountLeaseTx(ctx, tx, change.APS.AccountID)
			if err != nil {
				return err
			}
			if lease.OwnerEpoch != change.OwnerEpoch || lease.Draining || !s.now().Before(lease.LeaseUntil) {
				return ErrAccountLeaseLost
			}
		}
		var result sql.Result
		var err error
		if change.Native.AccountID > 0 {
			result, err = s.txExecContext(ctx, tx, `UPDATE apple_native_devices SET device_ciphertext=?,has_aps_credential=TRUE,updated_at=? WHERE account_id=? AND device_ciphertext=?`, change.Native.DeviceCiphertext, timestamp(s.now()), change.APS.AccountID, change.PreviousNativeCiphertext)
			if err != nil {
				return err
			}
			if count, err := result.RowsAffected(); err != nil {
				return err
			} else if count != 1 {
				return ErrNativeAccountChanged
			}
		} else {
			var exists bool
			if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM apple_native_devices WHERE account_id=?)`, change.APS.AccountID).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return ErrNativeAccountChanged
			}
		}
		if change.Generation.GenerationNo > 0 {
			if change.Generation.AccountID != change.APS.AccountID || change.Generation.Status != "active" || change.Generation.EncryptedBundle == "" {
				return ErrNativeAccountChanged
			}
			result, err = s.txExecContext(ctx, tx, `UPDATE device_generations SET encrypted_bundle=?,profile_sha256=?,updated_at=? WHERE account_id=? AND generation_no=? AND status='active' AND encrypted_bundle=?`, change.Generation.EncryptedBundle, change.Generation.ProfileSHA256, deviceFirstMillis(s.now()), change.APS.AccountID, change.Generation.GenerationNo, change.PreviousGenerationBundle)
			if err != nil {
				return err
			}
			if count, err := result.RowsAffected(); err != nil {
				return err
			} else if count != 1 {
				return ErrNativeAccountChanged
			}
		} else {
			var active bool
			if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM device_generations WHERE account_id=? AND status='active')`, change.APS.AccountID).Scan(&active); err != nil {
				return err
			}
			if active {
				return ErrNativeAccountChanged
			}
		}
		result, err = s.txExecContext(ctx, tx, `UPDATE apple_aps_devices SET push_token_fingerprint=?,encrypted_payload=?,connection_state=?,last_connected_at=?,last_error_message=?,updated_at=? WHERE account_id=? AND encrypted_payload=? AND enabled=TRUE`, change.APS.Fingerprint, change.APS.Ciphertext, change.APS.State, nullableTimestamp(change.APS.LastConnectedAt), change.APS.LastError, timestamp(s.now()), change.APS.AccountID, change.PreviousAPSCiphertext)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil {
			return err
		} else if count != 1 {
			return ErrNativeAccountChanged
		}
		return nil
	})
}
