package store

import (
	"context"
	"database/sql"
	"strings"

	"icloud-api/internal/domain"
)

func (s *Store) CompareAndSwapNativeSessionForAccount(ctx context.Context, expected string, row domain.NativeSession, revision int64) error {
	return s.CompareAndSwapNativeSessionForDevice(ctx, expected, "", 0, 0, row, revision)
}

func (s *Store) CompareAndSwapNativeSessionForDevice(ctx context.Context, expected, device string, generation int, configRevision int64, row domain.NativeSession, revision int64) error {
	rootCheckpoint := row.Status == "delegate_failed" && row.LastErrorCode != "" &&
		!row.HasMMEToken && device != "" && generation > 0 && configRevision > 0
	if (row.Status != "authenticated" && row.Status != "expired" && !rootCheckpoint) || !validNativeErrorCode(row.LastErrorCode) || row.AccountID < 1 || (!strings.HasPrefix(row.SessionCiphertext, "ans1.") && !strings.HasPrefix(row.SessionCiphertext, "ans2.")) {
		return ErrNativeAccountChanged
	}
	return s.nativeWriteTx(ctx, row.AccountID, row.AppleID, &revision, func(tx *sql.Tx) error {
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, row.SessionCiphertext); err != nil {
			return err
		}
		if device != "" {
			var current string
			if err := s.txQueryRowContext(ctx, tx, `SELECT device_ciphertext FROM apple_native_devices WHERE account_id=?`, row.AccountID).Scan(&current); err != nil {
				return err
			}
			if current != device {
				return ErrNativeAccountChanged
			}
			if generation > 0 {
				var exists bool
				if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM device_generations WHERE account_id=? AND generation_no=? AND status='active')`, row.AccountID, generation).Scan(&exists); err != nil {
					return err
				}
				if !exists {
					return ErrNativeAccountChanged
				}
			}
			if configRevision > 0 {
				var current int64
				var enabled bool
				if err := s.txQueryRowContext(ctx, tx, `SELECT revision,enabled FROM account_auto_login_configs WHERE account_id=?`, row.AccountID).Scan(&current, &enabled); err != nil {
					return err
				}
				if !enabled || current != configRevision {
					return ErrAutoLoginConfigChanged
				}
			}
		}
		res, err := s.txExecContext(ctx, tx, `UPDATE apple_native_sessions SET status=?,has_mme_token=?,has_family_token=?,delegate_profile=?,last_error_code=?,session_ciphertext=?,authenticated_at=?,last_validated_at=?,updated_at=? WHERE account_id=? AND session_ciphertext=? AND apple_id=?`, row.Status, row.HasMMEToken, row.HasFamilyToken, row.DelegateProfile, row.LastErrorCode, row.SessionCiphertext, nullableTimestamp(row.AuthenticatedAt), nullableTimestamp(row.LastValidatedAt), timestamp(s.now()), row.AccountID, expected, domain.NormalizeEmail(row.AppleID))
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrNativeAccountChanged
		}
		return nil
	}, row.AccountEmail)
}
