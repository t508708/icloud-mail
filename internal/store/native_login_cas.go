package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"icloud-api/internal/domain"
)

// CompareAndSwapNativeLoginSession publishes only against the login's source account and session.
func (s *Store) CompareAndSwapNativeLoginSession(ctx context.Context, expected string, expectedMissing bool, accountConfigVersion int64, row domain.NativeSession, proxyRevision int64) error {
	return s.CompareAndSwapNativeLoginSessionForDevice(ctx, expected, expectedMissing, accountConfigVersion, "", -1, row, proxyRevision)
}

func (s *Store) CompareAndSwapNativeLoginSessionForDevice(ctx context.Context, expected string, expectedMissing bool, accountConfigVersion int64, expectedDevice string, expectedGeneration int, row domain.NativeSession, proxyRevision int64) error {
	if row.AccountID < 1 || row.AppleID == "" || accountConfigVersion < 0 ||
		row.Status != "authenticated" && row.Status != "delegate_failed" ||
		!strings.HasPrefix(row.SessionCiphertext, "ans1.") && !strings.HasPrefix(row.SessionCiphertext, "ans2.") ||
		!validNativeErrorCode(row.LastErrorCode) || expectedMissing && expected != "" {
		return ErrNativeAccountChanged
	}
	return s.nativeWriteTx(ctx, row.AccountID, row.AppleID, &proxyRevision, func(tx *sql.Tx) error {
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, row.SessionCiphertext); err != nil {
			return err
		}
		if expectedDevice != "" {
			var device string
			if err := s.txQueryRowContext(ctx, tx, `SELECT device_ciphertext FROM apple_native_devices WHERE account_id=?`, row.AccountID).Scan(&device); err != nil {
				if errors.Is(err, ErrNotFound) {
					return ErrNativeAccountChanged
				}
				return err
			}
			if device != expectedDevice {
				return ErrNativeAccountChanged
			}
		}
		if expectedGeneration >= 0 {
			var generation int
			if err := s.txQueryRowContext(ctx, tx, `SELECT COALESCE((SELECT generation_no FROM device_generations WHERE account_id=? AND status='active'),0)`, row.AccountID).Scan(&generation); err != nil {
				return err
			}
			if generation != expectedGeneration {
				return ErrNativeAccountChanged
			}
		}
		var configVersion int64
		if err := s.txQueryRowContext(ctx, tx, `SELECT COALESCE(ams.updated_at,0) FROM accounts a LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id WHERE a.id=?`, row.AccountID).Scan(&configVersion); err != nil {
			return err
		}
		if configVersion != accountConfigVersion {
			return ErrNativeAccountChanged
		}
		var current string
		err := s.txQueryRowContext(ctx, tx, `SELECT session_ciphertext FROM apple_native_sessions WHERE account_id=?`, row.AccountID).Scan(&current)
		if expectedMissing {
			if err == nil {
				return ErrNativeAccountChanged
			}
			if !errors.Is(err, ErrNotFound) {
				return err
			}
		} else {
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					return ErrNativeAccountChanged
				}
				return err
			}
			if current != expected {
				return ErrNativeAccountChanged
			}
		}
		now := timestamp(s.now())
		_, err = s.txExecContext(ctx, tx, `INSERT INTO apple_native_sessions
			(account_id,apple_id,status,has_mme_token,has_family_token,delegate_profile,last_error_code,session_ciphertext,authenticated_at,last_validated_at,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(account_id) DO UPDATE SET apple_id=excluded.apple_id,status=excluded.status,
			has_mme_token=excluded.has_mme_token,has_family_token=excluded.has_family_token,delegate_profile=excluded.delegate_profile,last_error_code=excluded.last_error_code,
			session_ciphertext=excluded.session_ciphertext,authenticated_at=excluded.authenticated_at,last_validated_at=excluded.last_validated_at,updated_at=excluded.updated_at`,
			row.AccountID, domain.NormalizeEmail(row.AppleID), row.Status, row.HasMMEToken, row.HasFamilyToken, row.DelegateProfile, row.LastErrorCode, row.SessionCiphertext,
			nullableTimestamp(row.AuthenticatedAt), nullableTimestamp(row.LastValidatedAt), now, now)
		return err
	}, row.AccountEmail)
}
