package store

import (
	"context"
	"database/sql"
	"strings"

	"icloud-api/internal/domain"
)

// APSCertificateRotation carries the exact records read before provisioning.
type APSCertificateRotation struct {
	Lease                    AccountRuntimeLease
	LoginID                  string
	ProxyRevision            int64
	PreviousGeneration       DeviceGeneration
	Candidate                DeviceGeneration
	PreviousAPSCiphertext    string
	PreviousNativeCiphertext string
	APS                      AppleAPSDevice
	Native                   domain.NativeDevice
}

func certificateRotationTyped(value string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(value, prefix+".") && len(value) > len(prefix)+1 {
			return true
		}
	}
	return false
}

func (s *Store) fenceCertificateRotationTx(ctx context.Context, tx *sql.Tx, change APSCertificateRotation) error {
	if err := s.fenceAccountLeaseTx(ctx, tx, change.Lease); err != nil {
		return err
	}
	g := change.PreviousGeneration
	var valid bool
	err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM device_generations
		WHERE account_id=? AND id=? AND generation_no=? AND profile_revision=? AND status='active' AND encrypted_bundle=?)`,
		change.Lease.AccountID, g.ID, g.GenerationNo, g.ProfileRevision, g.EncryptedBundle).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return ErrDeviceFirstConflict
	}
	err = s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM apple_aps_devices a
		JOIN apple_native_devices n ON n.account_id=a.account_id
		WHERE a.account_id=? AND a.encrypted_payload=? AND n.device_ciphertext=?)`,
		change.Lease.AccountID, change.PreviousAPSCiphertext, change.PreviousNativeCiphertext).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return ErrDeviceFirstConflict
	}
	return nil
}

func validCertificateRotationPrevious(change APSCertificateRotation) bool {
	g := change.PreviousGeneration
	return change.Lease.AccountID > 0 && change.Lease.OwnerEpoch > 0 && change.Lease.OwnerID != "" &&
		g.AccountID == change.Lease.AccountID && g.ID != "" && g.GenerationNo > 0 && g.ProfileRevision > 0 &&
		g.Status == "active" && g.EncryptedBundle != "" && change.LoginID != "" &&
		change.PreviousAPSCiphertext != "" && change.PreviousNativeCiphertext != ""
}

// CommitAPSCertificateRotation replaces all credential records in one transaction.
func (s *Store) CommitAPSCertificateRotation(ctx context.Context, change APSCertificateRotation) error {
	candidate, aps, native := change.Candidate, change.APS, change.Native
	id := change.Lease.AccountID
	if !validCertificateRotationPrevious(change) || candidate.AccountID != id || candidate.ID == "" ||
		candidate.GenerationNo <= change.PreviousGeneration.GenerationNo || candidate.ProfileRevision < 1 ||
		candidate.KeyID == "" || candidate.ProfileSHA256 == "" || candidate.Provider != "sidecar_adi" ||
		candidate.DeviceIDHash != native.DeviceIDHash || native.DeviceIDHash != change.PreviousGeneration.DeviceIDHash ||
		!certificateRotationTyped(candidate.EncryptedBundle, "dg1", "dg2") ||
		aps.AccountID != id || !aps.Enabled || !aps.CertNotAfter.After(s.now()) || aps.Fingerprint == "" ||
		!certificateRotationTyped(aps.Ciphertext, "aap1", "aap2") || native.AccountID != id || native.Provider != "sidecar_adi" ||
		!native.Provisioned || !native.HasAPSCredential || !certificateRotationTyped(native.DeviceCiphertext, "an1", "an2") {
		return ErrDeviceFirstInput
	}
	var challengesExpired int64
	if err := s.nativeWriteTx(ctx, id, change.LoginID, &change.ProxyRevision, func(tx *sql.Tx) error {
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, aps.Ciphertext, native.DeviceCiphertext, candidate.EncryptedBundle); err != nil {
			return err
		}
		challengesExpired = 0
		if err := s.fenceCertificateRotationTx(ctx, tx, change); err != nil {
			return err
		}
		var valid bool
		if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM device_generations
			WHERE account_id=? AND id=? AND generation_no=? AND profile_revision=? AND status='candidate')
			AND NOT EXISTS(SELECT 1 FROM device_generations WHERE account_id=? AND generation_no>?)`,
			id, candidate.ID, candidate.GenerationNo, candidate.ProfileRevision, id, candidate.GenerationNo).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return ErrDeviceFirstConflict
		}
		now := timestamp(s.now())
		result, err := s.txExecContext(ctx, tx, `UPDATE apple_aps_devices SET enabled=TRUE,
			cert_subject=?,cert_not_after=?,push_token_fingerprint=?,encrypted_payload=?,connection_state='disconnected',
			last_connected_at=NULL,last_error_message='',device_registered=FALSE,last_registered_at=NULL,
			rotation_reregister_pending=(device_registered OR rotation_reregister_pending),updated_at=?
			WHERE account_id=? AND encrypted_payload=?`, aps.CertSubject, timestamp(aps.CertNotAfter), aps.Fingerprint,
			aps.Ciphertext, now, id, change.PreviousAPSCiphertext)
		if err := deviceFirstAffected(result, err, ErrDeviceFirstConflict); err != nil {
			return err
		}
		result, err = s.txExecContext(ctx, tx, `UPDATE apple_native_devices SET provider='sidecar_adi',provisioned=TRUE,
			has_aps_credential=TRUE,device_ciphertext=?,updated_at=? WHERE account_id=? AND device_ciphertext=?`,
			native.DeviceCiphertext, now, id, change.PreviousNativeCiphertext)
		if err := deviceFirstAffected(result, err, ErrDeviceFirstConflict); err != nil {
			return err
		}
		result, err = s.txExecContext(ctx, tx, `UPDATE device_generations SET status='retired',updated_at=?
			WHERE account_id=? AND id=? AND status='active' AND profile_revision=? AND encrypted_bundle=?`,
			deviceFirstMillis(s.now()), id, change.PreviousGeneration.ID, change.PreviousGeneration.ProfileRevision, change.PreviousGeneration.EncryptedBundle)
		if err := deviceFirstAffected(result, err, ErrDeviceFirstConflict); err != nil {
			return err
		}
		result, err = s.txExecContext(ctx, tx, `UPDATE device_generations SET status='active',profile_revision=profile_revision+1,
			provider=?,device_id_hash=?,key_id=?,profile_sha256=?,encrypted_bundle=?,activated_at=?,updated_at=?
			WHERE account_id=? AND id=? AND generation_no=? AND profile_revision=? AND status='candidate'`,
			candidate.Provider, candidate.DeviceIDHash, candidate.KeyID, candidate.ProfileSHA256, candidate.EncryptedBundle,
			deviceFirstMillis(s.now()), deviceFirstMillis(s.now()), id, candidate.ID, candidate.GenerationNo, candidate.ProfileRevision)
		if err := deviceFirstAffected(result, err, ErrDeviceFirstConflict); err != nil {
			return err
		}
		if _, err := s.txExecContext(ctx, tx, `UPDATE capability_sessions SET status='revoked',updated_at=?
			WHERE account_id=? AND device_generation<>?`, deviceFirstMillis(s.now()), id, candidate.GenerationNo); err != nil {
			return err
		}
		res, err := s.txExecContext(ctx, tx, `UPDATE auth_challenges SET status='expired',resolved_at=?
			WHERE account_id=? AND status='pending' AND device_generation<>?`, deviceFirstMillis(s.now()), id, candidate.GenerationNo)
		if err != nil {
			return err
		}
		challengesExpired, _ = res.RowsAffected()
		return nil
	}); err != nil {
		return err
	}
	if challengesExpired > 0 {
		s.PublishOperationalEvent("auth_challenge", "info", id, s.now())
	}
	return nil
}

// MarkAPSCertificateRecoveryRequired retains old encrypted material for repair.
func (s *Store) MarkAPSCertificateRecoveryRequired(ctx context.Context, change APSCertificateRotation) error {
	if !validCertificateRotationPrevious(change) {
		return ErrDeviceFirstInput
	}
	return s.nativeWriteTx(ctx, change.Lease.AccountID, change.LoginID, &change.ProxyRevision, func(tx *sql.Tx) error {
		if err := s.fenceAccountLeaseTx(ctx, tx, change.Lease); err != nil {
			return err
		}
		now := deviceFirstMillis(s.now())
		// Key rewrapping can change ciphertext without replacing this generation.
		// Mark only the captured active revision, preserving every encrypted value.
		result, err := s.txExecContext(ctx, tx, `UPDATE device_generations SET status='recovery_required',updated_at=?
			WHERE account_id=? AND id=? AND generation_no=? AND profile_revision=? AND status='active'`,
			now, change.Lease.AccountID, change.PreviousGeneration.ID, change.PreviousGeneration.GenerationNo, change.PreviousGeneration.ProfileRevision)
		if err := deviceFirstAffected(result, err, ErrDeviceFirstConflict); err != nil {
			return err
		}
		if change.Candidate.ID != "" {
			_, err = s.txExecContext(ctx, tx, `UPDATE device_generations SET status='recovery_required',updated_at=?
				WHERE account_id=? AND id=? AND status='candidate'`, now, change.Lease.AccountID, change.Candidate.ID)
			if err != nil {
				return err
			}
		}
		_, err = s.txExecContext(ctx, tx, `UPDATE apple_aps_devices SET connection_state='disconnected',
			last_error_message='APS_CERTIFICATE_RECOVERY_REQUIRED',updated_at=? WHERE account_id=?`,
			timestamp(s.now()), change.Lease.AccountID)
		return err
	})
}
