package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

type ApplePlusSnapshot struct {
	AccountID     int64
	AppleID       string
	ProxyRevision int64
	NativeVersion string
	StoreVersion  string
	Generation    int64
	JSON          string
	ObservedAt    time.Time
}

func (s *Store) migratePlusSnapshots(ctx context.Context, tx *sql.Tx) error {
	if _, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS apple_plus_snapshots (account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,apple_id TEXT NOT NULL,proxy_revision BIGINT NOT NULL,native_version TEXT NOT NULL,store_version TEXT NOT NULL,snapshot_json TEXT NOT NULL CHECK(length(snapshot_json)<4096),observed_at BIGINT NOT NULL,generation BIGINT NOT NULL DEFAULT 0)`); err != nil {
		return err
	}
	_, err := s.txExecContext(ctx, tx, `ALTER TABLE apple_plus_snapshots ADD COLUMN IF NOT EXISTS generation BIGINT NOT NULL DEFAULT 0`)
	return err
}

func (s *Store) GetApplePlusSnapshot(ctx context.Context, id int64) (ApplePlusSnapshot, error) {
	var row ApplePlusSnapshot
	var at int64
	err := s.queryRowContext(ctx, `SELECT account_id,apple_id,proxy_revision,native_version,store_version,snapshot_json,observed_at,generation FROM apple_plus_snapshots WHERE account_id=?`, id).Scan(&row.AccountID, &row.AppleID, &row.ProxyRevision, &row.NativeVersion, &row.StoreVersion, &row.JSON, &at, &row.Generation)
	if err == nil && row.JSON == "" {
		return ApplePlusSnapshot{}, ErrNotFound
	}
	row.ObservedAt = timeFromTimestamp(at)
	return row, err
}

func (s *Store) GetApplePlusSnapshotGeneration(ctx context.Context, id int64) (int64, error) {
	var generation int64
	err := s.queryRowContext(ctx, `SELECT generation FROM apple_plus_snapshots WHERE account_id=?`, id).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return generation, err
}

func plusSnapshotVersion(cipher, status string) string {
	sum := sha256.Sum256([]byte(status + "\x00" + cipher))
	return hex.EncodeToString(sum[:])
}

type plusSnapshotEnvelope struct {
	Storage struct {
		Available      bool   `json:"available"`
		OverQuota      bool   `json:"over_quota"`
		TotalBytes     uint64 `json:"total_bytes"`
		UsedBytes      uint64 `json:"used_bytes"`
		AvailableBytes uint64 `json:"available_bytes"`
	} `json:"storage"`
	StorageObservedAt int64 `json:"storage_observed_at,omitempty"`
	Plans             struct {
		Items []json.RawMessage `json:"items"`
	} `json:"plans"`
	Subscription struct {
		Checked bool `json:"checked"`
		Present bool `json:"present"`
	} `json:"subscription"`
}

func (s *Store) SaveApplePlusSnapshot(ctx context.Context, row ApplePlusSnapshot, nativeCipher, storeCipher string) error {
	if len(row.JSON) >= 4096 || !json.Valid([]byte(row.JSON)) {
		return errors.New("invalid compact subscription snapshot")
	}
	if row.StoreVersion == "" {
		var env plusSnapshotEnvelope
		if err := json.Unmarshal([]byte(row.JSON), &env); err != nil {
			return errors.New("invalid compact subscription snapshot")
		}
		if env.Subscription.Checked || env.Subscription.Present {
			return errors.New("unversioned plus snapshot must not contain subscription state")
		}
	}
	return s.nativeWriteTx(ctx, row.AccountID, row.AppleID, &row.ProxyRevision, func(tx *sql.Tx) error {
		var generation int64
		var existingAppleID, existingNativeVersion, existingJSON, existingStoreVersion string
		var existingProxyRevision, existingObservedTS int64
		err := s.txQueryRowContext(ctx, tx, `SELECT generation,apple_id,proxy_revision,native_version,snapshot_json,store_version,observed_at FROM apple_plus_snapshots WHERE account_id=?`, row.AccountID).Scan(&generation, &existingAppleID, &existingProxyRevision, &existingNativeVersion, &existingJSON, &existingStoreVersion, &existingObservedTS)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if generation != row.Generation {
			return ErrNativeAccountChanged
		}
		var gotNative string
		if err := s.txQueryRowContext(ctx, tx, `SELECT session_ciphertext FROM apple_native_sessions WHERE account_id=?`, row.AccountID).Scan(&gotNative); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if gotNative != nativeCipher {
			return ErrNativeAccountChanged
		}
		var curStoreCipher, curStoreStatus string
		if err := s.txQueryRowContext(ctx, tx, `SELECT encrypted_payload,status FROM apple_store_sessions WHERE account_id=?`, row.AccountID).Scan(&curStoreCipher, &curStoreStatus); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var incomingEnv plusSnapshotEnvelope
		if json.Unmarshal([]byte(row.JSON), &incomingEnv) != nil {
			return errors.New("invalid compact subscription snapshot")
		}
		curStoreVer := plusSnapshotVersion(curStoreCipher, curStoreStatus)
		if row.StoreVersion != "" {
			if curStoreCipher != storeCipher || row.StoreVersion != curStoreVer {
				// Concurrent Store auto-renewal or status transition rotated the Store
				// session while this refresh was in flight. Never discard fresh live
				// storage quota because of a stale Store subscription version: strip the
				// stale subscription from the incoming JSON and fall through to merge.
				if !incomingEnv.Storage.Available {
					return ErrNativeAccountChanged
				}
				var incomingMap map[string]json.RawMessage
				if json.Unmarshal([]byte(row.JSON), &incomingMap) != nil {
					return ErrNativeAccountChanged
				}
				delete(incomingMap, "subscription")
				stripped, marshalErr := json.Marshal(incomingMap)
				if marshalErr != nil || len(stripped) >= 4096 {
					return ErrNativeAccountChanged
				}
				row.JSON = string(stripped)
				row.StoreVersion = ""
			}
		}
		sameNativeScope := existingJSON != "" &&
			strings.EqualFold(existingAppleID, row.AppleID) &&
			existingProxyRevision == row.ProxyRevision &&
			existingNativeVersion == row.NativeVersion
		var incomingMap map[string]json.RawMessage
		if json.Unmarshal([]byte(row.JSON), &incomingMap) == nil {
			mutated := false
			copiedSubscription := false
			if incomingEnv.Storage.Available {
				// Record the storage-specific observation timestamp independently from
				// row.ObservedAt so later subscription-only refreshes never advance a
				// carried-over storage timestamp past a fresher family organizer reading.
				if ts := timestamp(row.ObservedAt); ts > 0 {
					incomingMap["storage_observed_at"] = json.RawMessage(strconv.AppendInt(nil, ts, 10))
					mutated = true
				}
			}
			if existingJSON != "" {
				var existingMap map[string]json.RawMessage
				if json.Unmarshal([]byte(existingJSON), &existingMap) == nil {
					if row.StoreVersion == "" && existingStoreVersion != "" && existingStoreVersion == curStoreVer {
						// Preserve an already-current subscription snapshot written concurrently
						// by another refresh instead of overwriting it with an empty subscription.
						if subRaw, ok := existingMap["subscription"]; ok && len(subRaw) > 0 {
							incomingMap["subscription"] = subRaw
							copiedSubscription = true
							mutated = true
						}
					}
					if sameNativeScope {
						var existingEnv plusSnapshotEnvelope
						if json.Unmarshal([]byte(existingJSON), &existingEnv) == nil {
							if !incomingEnv.Storage.Available && existingEnv.Storage.Available {
								// Preserve an already-current live storage quota snapshot for the same
								// account, proxy revision, and native session when a follow-up refresh
								// succeeds on Store subscription but encounters a transient quota error.
								if storageRaw, ok := existingMap["storage"]; ok && len(storageRaw) > 0 {
									incomingMap["storage"] = storageRaw
									origStorageTS := existingEnv.StorageObservedAt
									if origStorageTS <= 0 {
										origStorageTS = existingObservedTS
									}
									if origStorageTS > 0 {
										incomingMap["storage_observed_at"] = json.RawMessage(strconv.AppendInt(nil, origStorageTS, 10))
									}
									mutated = true
								}
							}
							if len(incomingEnv.Plans.Items) == 0 && len(existingEnv.Plans.Items) > 0 {
								// Preserve existing non-empty storage plans when FetchPlanInfo transiently
								// fails or returns empty items (even when FetchStorageInfo succeeded).
								if plansRaw, ok := existingMap["plans"]; ok && len(plansRaw) > 0 {
									incomingMap["plans"] = plansRaw
									mutated = true
								}
							}
						}
					}
				}
			}
			if mutated {
				if merged, marshalErr := json.Marshal(incomingMap); marshalErr == nil && len(merged) < 4096 {
					row.JSON = string(merged)
					if copiedSubscription {
						row.StoreVersion = existingStoreVersion
					}
				}
			}
		}
		result, err := s.txExecContext(ctx, tx, `INSERT INTO apple_plus_snapshots(account_id,apple_id,proxy_revision,native_version,store_version,snapshot_json,observed_at,generation) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(account_id) DO UPDATE SET apple_id=excluded.apple_id,proxy_revision=excluded.proxy_revision,native_version=excluded.native_version,store_version=excluded.store_version,snapshot_json=excluded.snapshot_json,observed_at=excluded.observed_at WHERE apple_plus_snapshots.generation=excluded.generation`, row.AccountID, row.AppleID, row.ProxyRevision, row.NativeVersion, row.StoreVersion, row.JSON, timestamp(row.ObservedAt), row.Generation)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			return ErrNativeAccountChanged
		}
		return nil
	})
}

// AccountStorageHealth summarizes an account's locally cached iCloud storage
// quota health without making any upstream Apple network requests.
type AccountStorageHealth struct {
	Known          bool
	Full           bool
	OverQuota      bool
	SharedPool     bool
	TotalBytes     uint64
	UsedBytes      uint64
	AvailableBytes uint64
	ObservedAt     time.Time
}

func storageHealthFromSnapshot(compact string, observedAt time.Time) (AccountStorageHealth, bool) {
	if len(compact) == 0 || len(compact) >= 16384 {
		return AccountStorageHealth{}, false
	}
	var env plusSnapshotEnvelope
	if err := json.Unmarshal([]byte(compact), &env); err != nil || !env.Storage.Available {
		return AccountStorageHealth{}, false
	}
	full := env.Storage.OverQuota || (env.Storage.TotalBytes > 0 && env.Storage.UsedBytes >= env.Storage.TotalBytes)
	effectiveObservedAt := observedAt
	if env.StorageObservedAt > 0 {
		effectiveObservedAt = timeFromTimestamp(env.StorageObservedAt)
	}
	return AccountStorageHealth{
		Known:          true,
		Full:           full,
		OverQuota:      env.Storage.OverQuota,
		TotalBytes:     env.Storage.TotalBytes,
		UsedBytes:      env.Storage.UsedBytes,
		AvailableBytes: env.Storage.AvailableBytes,
		ObservedAt:     effectiveObservedAt,
	}, true
}

// GetAccountStorageHealth reads local identity-bound iCloud storage quota health
// for accountID, falling back to or reconciling with the local family organizer's
// shared pool snapshot when the account actively uses family shared storage.
func (s *Store) GetAccountStorageHealth(ctx context.Context, accountID int64) (AccountStorageHealth, error) {
	if accountID <= 0 {
		return AccountStorageHealth{}, nil
	}
	var quota familyQuotaState
	var observedTS int64
	dest := make([]any, 0, 10)
	dest = append(dest, quota.dest()...)
	dest = append(dest, &observedTS)
	err := s.queryRowContext(ctx, `SELECT `+familyQuotaColumns+`,COALESCE(ps.observed_at,0) FROM accounts a
		LEFT JOIN account_proxy_configs ap ON ap.account_id=a.id
		LEFT JOIN apple_native_sessions ans ON ans.account_id=a.id
		LEFT JOIN apple_store_sessions aqs ON aqs.account_id=a.id
		LEFT JOIN apple_plus_snapshots ps ON ps.account_id=a.id AND lower(ps.apple_id)=lower(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email))
		WHERE a.id=?`, accountID).Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return AccountStorageHealth{}, nil
	}
	if err != nil {
		return AccountStorageHealth{}, err
	}
	var own AccountStorageHealth
	if quota.isCurrent() {
		if parsed, ok := storageHealthFromSnapshot(quota.compact, timeFromTimestamp(observedTS)); ok {
			own = parsed
		}
	}

	var member, organizer, storageKnown, storageParticipating, storageEnabled bool
	var membersJSON string
	famErr := s.queryRowContext(ctx, `SELECT member,organizer,storage_known,storage_participating,storage_enabled,members_json FROM apple_family_snapshots WHERE account_id=?`, accountID).Scan(
		&member, &organizer, &storageKnown, &storageParticipating, &storageEnabled, &membersJSON,
	)
	if famErr != nil && !errors.Is(famErr, sql.ErrNoRows) {
		return own, famErr
	}
	if famErr == nil {
		f := domain.FamilySnapshot{
			Member:               member,
			Organizer:            organizer,
			StorageKnown:         storageKnown,
			StorageParticipating: storageParticipating,
			StorageEnabled:       storageEnabled,
		}
		if storedSource, srcErr := s.GetFamilyStorageSource(ctx, accountID); srcErr == nil {
			normalizeLoadedFamilyStorageSource(&f, storedSource)
		}
		usesSharedPool := f.Member && f.StorageParticipating && f.StorageEnabled
		if usesSharedPool {
			own.SharedPool = true
		}
		if usesSharedPool && !f.Organizer && decodeFamilyMembers(membersJSON, &f) == nil {
			const sharedPoolFloorBytes uint64 = 5 << 30
			var organizerEmails []string
			seen := make(map[string]struct{}, 2)
			for _, m := range f.Members {
				if !m.Organizer {
					continue
				}
				email := domain.NormalizeEmail(m.AppleID)
				if email == "" || strings.Contains(email, "*") {
					continue
				}
				if _, dup := seen[email]; !dup {
					seen[email] = struct{}{}
					organizerEmails = append(organizerEmails, email)
				}
			}
			if len(organizerEmails) > 0 {
				placeholders := make([]string, len(organizerEmails))
				args := make([]any, len(organizerEmails))
				for i, email := range organizerEmails {
					placeholders[i] = "?"
					args[i] = email
				}
				rows, qErr := s.queryContext(ctx, `SELECT `+familyQuotaColumns+`,COALESCE(ps.observed_at,0)
					FROM accounts a
					LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
					LEFT JOIN account_proxy_configs ap ON ap.account_id=a.id
					LEFT JOIN apple_native_sessions ans ON ans.account_id=a.id
					LEFT JOIN apple_store_sessions aqs ON aqs.account_id=a.id
					JOIN apple_family_snapshots afs ON afs.account_id=a.id
					JOIN apple_plus_snapshots ps ON ps.account_id=a.id AND lower(ps.apple_id)=lower(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email))
					WHERE a.enabled=TRUE AND COALESCE(ams.mailbox_type,'icloud')='icloud'
					AND afs.organizer=TRUE AND (afs.storage_enabled=TRUE OR afs.storage_shared_service=TRUE OR afs.storage_bytes>=53687091200)
					AND LOWER(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email)) IN (`+strings.Join(placeholders, ",")+`)`, args...)
				if qErr == nil {
					defer rows.Close()
					var bestOrg AccountStorageHealth
					for rows.Next() {
						var orgQuota familyQuotaState
						var orgObs int64
						orgDest := make([]any, 0, 10)
						orgDest = append(orgDest, orgQuota.dest()...)
						orgDest = append(orgDest, &orgObs)
						if scanErr := rows.Scan(orgDest...); scanErr != nil || !orgQuota.isCurrent() {
							continue
						}
						parsed, ok := storageHealthFromSnapshot(orgQuota.compact, timeFromTimestamp(orgObs))
						if !ok {
							continue
						}
						parsed.SharedPool = true
						if !bestOrg.Known || parsed.ObservedAt.After(bestOrg.ObservedAt) {
							bestOrg = parsed
						}
					}
					if bestOrg.Known {
						ownIsLegacyPersonal := own.Known && own.TotalBytes > 0 && own.TotalBytes <= sharedPoolFloorBytes && bestOrg.TotalBytes > sharedPoolFloorBytes
						if !own.Known || ownIsLegacyPersonal || bestOrg.ObservedAt.After(own.ObservedAt) {
							return bestOrg, nil
						}
					}
				}
			}
		}
	}
	return own, nil
}
