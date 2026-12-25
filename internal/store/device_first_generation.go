package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"math"
)

const deviceGenerationColumns = `id,account_id,generation_no,profile_revision,status,provider,device_id_hash,key_id,profile_sha256,encrypted_bundle,created_at,activated_at,updated_at`

func deviceFirstID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func scanDeviceGeneration(row deviceFirstScanner) (DeviceGeneration, error) {
	var g DeviceGeneration
	var created, updated int64
	var activated sql.NullInt64
	err := row.Scan(&g.ID, &g.AccountID, &g.GenerationNo, &g.ProfileRevision, &g.Status, &g.Provider,
		&g.DeviceIDHash, &g.KeyID, &g.ProfileSHA256, &g.EncryptedBundle, &created, &activated, &updated)
	g.CreatedAt, g.ActivatedAt, g.UpdatedAt = deviceFirstTime(created), deviceFirstNullTime(activated), deviceFirstTime(updated)
	return g, err
}

func (s *Store) CreateDeviceGeneration(ctx context.Context, generation DeviceGeneration) (DeviceGeneration, error) {
	tx, err := s.beginDeviceFirstTx(ctx, generation.AccountID)
	if err != nil {
		return DeviceGeneration{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, generation.EncryptedBundle); err != nil {
		return DeviceGeneration{}, err
	}
	generation, err = s.insertDeviceCandidateTx(ctx, tx, generation)
	if err != nil {
		return DeviceGeneration{}, err
	}
	if err := tx.Commit(); err != nil {
		return DeviceGeneration{}, err
	}
	return generation, nil
}

func (s *Store) GetActiveDeviceGeneration(ctx context.Context, accountID int64) (DeviceGeneration, error) {
	return scanDeviceGeneration(s.queryRowContext(ctx, `SELECT `+deviceGenerationColumns+` FROM device_generations WHERE account_id=? AND status='active'`, accountID))
}

func (s *Store) GetLatestDeviceGeneration(ctx context.Context, accountID int64) (DeviceGeneration, error) {
	return scanDeviceGeneration(s.queryRowContext(ctx, `SELECT `+deviceGenerationColumns+` FROM device_generations WHERE account_id=? ORDER BY generation_no DESC LIMIT 1`, accountID))
}

// The caller performs provisioning outside this transaction, then submits the final bundle.
func (s *Store) ActivateDeviceGeneration(ctx context.Context, generation DeviceGeneration) error {
	if generation.GenerationNo <= 0 || generation.ProfileRevision <= 0 || generation.ID == "" || generation.EncryptedBundle == "" {
		return ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, generation.AccountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stored, err := scanDeviceGeneration(s.txQueryRowContext(ctx, tx, `SELECT `+deviceGenerationColumns+` FROM device_generations
		WHERE account_id=? AND generation_no=? AND id=? AND profile_revision=? AND status='candidate'`,
		generation.AccountID, generation.GenerationNo, generation.ID, generation.ProfileRevision))
	if err != nil {
		return err
	}
	var newer bool
	if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM device_generations WHERE account_id=? AND status='active' AND generation_no>=?)`,
		generation.AccountID, stored.GenerationNo).Scan(&newer); err != nil {
		return err
	}
	if newer {
		return ErrNotFound
	}
	now := deviceFirstMillis(s.now())
	if _, err := s.txExecContext(ctx, tx, `UPDATE device_generations SET status='retired',updated_at=? WHERE account_id=? AND status='active'`, now, generation.AccountID); err != nil {
		return err
	}
	result, err := s.txExecContext(ctx, tx, `UPDATE device_generations SET status='active',profile_revision=profile_revision+1,provider=?,device_id_hash=?,key_id=?,profile_sha256=?,encrypted_bundle=?,activated_at=?,updated_at=?
		WHERE account_id=? AND generation_no=? AND id=? AND profile_revision=? AND status='candidate'`,
		generation.Provider, generation.DeviceIDHash, generation.KeyID, generation.ProfileSHA256, generation.EncryptedBundle,
		now, now, generation.AccountID, generation.GenerationNo, generation.ID, generation.ProfileRevision)
	if err := deviceFirstAffected(result, err, ErrNotFound); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE capability_sessions SET status='revoked',updated_at=? WHERE account_id=? AND device_generation<>?`, now, generation.AccountID, generation.GenerationNo); err != nil {
		return err
	}
	challengeRes, err := s.txExecContext(ctx, tx, `UPDATE auth_challenges SET status='expired',resolved_at=? WHERE account_id=? AND status='pending' AND device_generation<>?`, now, generation.AccountID, generation.GenerationNo)
	if err != nil {
		return err
	}
	challengesExpired, _ := challengeRes.RowsAffected()
	if err := tx.Commit(); err != nil {
		return err
	}
	if challengesExpired > 0 {
		s.PublishOperationalEvent("auth_challenge", "info", generation.AccountID, s.now())
	}
	return nil
}

// MigrateLegacyDeviceGeneration atomically promotes or synchronizes a trusted device
// generation within a single transaction when the account either has zero generation
// rows, has an unactivated candidate row for the exact same provisioned device, or
// needs an in-place bundle refresh for the active generation of the same device.
// Retired or recovery_required generations are never revived.
func (s *Store) MigrateLegacyDeviceGeneration(
	ctx context.Context,
	generation DeviceGeneration,
	encrypt func(generationNo int) (string, error),
) (DeviceGeneration, bool, error) {
	if generation.AccountID <= 0 || generation.Provider == "" || generation.DeviceIDHash == "" || encrypt == nil {
		return DeviceGeneration{}, false, ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, generation.AccountID)
	if err != nil {
		return DeviceGeneration{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	latest, latestErr := scanDeviceGeneration(s.txQueryRowContext(ctx, tx,
		`SELECT `+deviceGenerationColumns+` FROM device_generations WHERE account_id=? ORDER BY generation_no DESC LIMIT 1`,
		generation.AccountID))
	if latestErr != nil && !errors.Is(latestErr, sql.ErrNoRows) {
		return DeviceGeneration{}, false, latestErr
	}

	var target DeviceGeneration
	isInPlaceActiveSync := false
	if errors.Is(latestErr, sql.ErrNoRows) {
		generation.Status = "candidate"
		if generation.ProfileRevision <= 0 {
			generation.ProfileRevision = 1
		}
		created, err := s.insertDeviceCandidateTx(ctx, tx, generation)
		if err != nil {
			return DeviceGeneration{}, false, err
		}
		target = created
	} else {
		switch latest.Status {
		case "candidate":
			if latest.DeviceIDHash != "" && latest.DeviceIDHash != generation.DeviceIDHash {
				return DeviceGeneration{}, false, nil
			}
			var activeCount int
			if err := s.txQueryRowContext(ctx, tx, `SELECT COUNT(*) FROM device_generations WHERE account_id=? AND status='active'`, generation.AccountID).Scan(&activeCount); err != nil {
				return DeviceGeneration{}, false, err
			}
			if activeCount > 0 {
				return DeviceGeneration{}, false, nil
			}
			target = latest
		case "active":
			if latest.DeviceIDHash != generation.DeviceIDHash || generation.ID == "" || latest.ID != generation.ID || latest.ProfileRevision != generation.ProfileRevision {
				return DeviceGeneration{}, false, nil
			}
			target = latest
			isInPlaceActiveSync = true
		default:
			// Never revive retired or recovery_required generations.
			return DeviceGeneration{}, false, nil
		}
	}

	encrypted, err := encrypt(target.GenerationNo)
	if err != nil || encrypted == "" {
		if err == nil {
			err = ErrDeviceFirstInput
		}
		return DeviceGeneration{}, false, err
	}
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, encrypted); err != nil {
		return DeviceGeneration{}, false, err
	}
	now := deviceFirstMillis(s.now())
	if isInPlaceActiveSync {
		result, err := s.txExecContext(ctx, tx, `UPDATE device_generations SET profile_revision=profile_revision+1,provider=?,device_id_hash=?,key_id=?,profile_sha256=?,encrypted_bundle=?,updated_at=?
			WHERE account_id=? AND generation_no=? AND id=? AND profile_revision=? AND status='active'`,
			generation.Provider, generation.DeviceIDHash, generation.KeyID, generation.ProfileSHA256, encrypted,
			now, target.AccountID, target.GenerationNo, target.ID, target.ProfileRevision)
		if err := deviceFirstAffected(result, err, ErrNotFound); err != nil {
			return DeviceGeneration{}, false, err
		}
	} else {
		result, err := s.txExecContext(ctx, tx, `UPDATE device_generations SET status='active',profile_revision=profile_revision+1,provider=?,device_id_hash=?,key_id=?,profile_sha256=?,encrypted_bundle=?,activated_at=?,updated_at=?
			WHERE account_id=? AND generation_no=? AND id=? AND profile_revision=? AND status='candidate'`,
			generation.Provider, generation.DeviceIDHash, generation.KeyID, generation.ProfileSHA256, encrypted,
			now, now, target.AccountID, target.GenerationNo, target.ID, target.ProfileRevision)
		if err := deviceFirstAffected(result, err, ErrNotFound); err != nil {
			return DeviceGeneration{}, false, err
		}
		if _, err := s.txExecContext(ctx, tx, `UPDATE capability_sessions SET device_generation=?,updated_at=? WHERE account_id=? AND device_generation=0`, target.GenerationNo, now, target.AccountID); err != nil {
			return DeviceGeneration{}, false, err
		}
		if _, err := s.txExecContext(ctx, tx, `UPDATE capability_sessions SET status='revoked',updated_at=? WHERE account_id=? AND device_generation<>0 AND device_generation<>?`, now, target.AccountID, target.GenerationNo); err != nil {
			return DeviceGeneration{}, false, err
		}
		if _, err := s.txExecContext(ctx, tx, `UPDATE auth_challenges SET device_generation=? WHERE account_id=? AND status='pending' AND device_generation=0`, target.GenerationNo, target.AccountID); err != nil {
			return DeviceGeneration{}, false, err
		}
		target.ActivatedAt = deviceFirstTime(now)
	}
	if err := tx.Commit(); err != nil {
		return DeviceGeneration{}, false, err
	}
	target.Status = "active"
	target.ProfileRevision++
	target.Provider = generation.Provider
	target.DeviceIDHash = generation.DeviceIDHash
	target.KeyID = generation.KeyID
	target.ProfileSHA256 = generation.ProfileSHA256
	target.EncryptedBundle = encrypted
	target.UpdatedAt = deviceFirstTime(now)
	return target, true, nil
}

// Keep the lease-taking form for runtime callers that already hold a fenced owner.
func (s *Store) InsertDeviceCandidate(ctx context.Context, lease AccountRuntimeLease, generation DeviceGeneration) (DeviceGeneration, error) {
	if generation.AccountID != lease.AccountID {
		return DeviceGeneration{}, ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, lease.AccountID)
	if err != nil {
		return DeviceGeneration{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.fenceAccountLeaseTx(ctx, tx, lease); err != nil {
		return DeviceGeneration{}, err
	}
	generation, err = s.insertDeviceCandidateTx(ctx, tx, generation)
	if err != nil {
		return DeviceGeneration{}, err
	}
	if err := tx.Commit(); err != nil {
		return DeviceGeneration{}, err
	}
	return generation, nil
}

func (s *Store) insertDeviceCandidateTx(ctx context.Context, tx *sql.Tx, g DeviceGeneration) (DeviceGeneration, error) {
	var err error
	if g.ID == "" {
		g.ID, err = deviceFirstID()
		if err != nil {
			return DeviceGeneration{}, err
		}
	}
	if g.ProfileRevision < 0 {
		return DeviceGeneration{}, ErrDeviceFirstInput
	}
	if g.ProfileRevision == 0 {
		g.ProfileRevision = 1
	}
	var latest int64
	if err := s.txQueryRowContext(ctx, tx, `SELECT COALESCE(MAX(generation_no),0) FROM device_generations WHERE account_id=?`, g.AccountID).Scan(&latest); err != nil {
		return DeviceGeneration{}, err
	}
	if latest >= math.MaxInt32 {
		return DeviceGeneration{}, ErrDeviceFirstConflict
	}
	g.GenerationNo, g.Status = int(latest+1), "candidate"
	g.CreatedAt = deviceFirstTime(deviceFirstMillis(s.now()))
	g.UpdatedAt, g.ActivatedAt = g.CreatedAt, deviceFirstTime(0)
	_, err = s.txExecContext(ctx, tx, `INSERT INTO device_generations (`+deviceGenerationColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		g.ID, g.AccountID, g.GenerationNo, g.ProfileRevision, g.Status, g.Provider, g.DeviceIDHash, g.KeyID, g.ProfileSHA256, g.EncryptedBundle, deviceFirstMillis(g.CreatedAt), nil, deviceFirstMillis(g.UpdatedAt))
	if err != nil {
		return DeviceGeneration{}, err
	}
	return g, nil
}
