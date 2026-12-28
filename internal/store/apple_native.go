package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

var ErrNativeAccountChanged = errors.New("native Apple account identity is unavailable")

// AccountPageState contains only fields displayed in the account list.
type AccountPageState struct {
	Family              domain.FamilySnapshot
	Web, Account        domain.AppleWebSession
	NativeAuthenticated bool
	NativeStatus        string
}

func (s *Store) AccountPageStates(ctx context.Context, ids []int64) (map[int64]AccountPageState, error) {
	result := make(map[int64]AccountPageState, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	rows, err := s.queryContext(ctx, `SELECT a.id,COALESCE(f.member,false),COALESCE(f.organizer,false),
		COALESCE(f.storage_known,false),COALESCE(f.storage_participating,false),COALESCE(f.storage_enabled,false),COALESCE(p.storage_source,''),
		COALESCE(n.status='authenticated',false),COALESCE(n.status,''),
		COALESCE(w.account_id,0),COALESCE(w.authenticated,false),COALESCE(w.refresh_state,''),w.last_validated_at,w.next_refresh_at,
		COALESCE(m.account_id,0),COALESCE(m.authenticated,false),COALESCE(m.refresh_state,''),m.last_validated_at,m.next_refresh_at
		FROM accounts a LEFT JOIN apple_family_snapshots f ON f.account_id=a.id
		LEFT JOIN account_family_storage_preferences p ON p.account_id=a.id
		LEFT JOIN apple_native_sessions n ON n.account_id=a.id
		LEFT JOIN apple_web_sessions w ON w.account_id=a.id
		LEFT JOIN apple_account_sessions m ON m.account_id=a.id
		WHERE a.id=ANY($1::bigint[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v AccountPageState
		f, w, m := &v.Family, &v.Web, &v.Account
		var source string
		var wl, wn, ml, mn sql.NullInt64
		if err := rows.Scan(&f.AccountID, &f.Member, &f.Organizer, &f.StorageKnown, &f.StorageParticipating, &f.StorageEnabled, &source,
			&v.NativeAuthenticated, &v.NativeStatus, &w.AccountID, &w.Authenticated, &w.RefreshState, &wl, &wn,
			&m.AccountID, &m.Authenticated, &m.RefreshState, &ml, &mn); err != nil {
			return nil, err
		}
		w.LastValidatedAt, w.NextRefreshAt = timePtr(wl), timePtr(wn)
		m.LastValidatedAt, m.NextRefreshAt = timePtr(ml), timePtr(mn)
		normalizeLoadedFamilyStorageSource(f, source)
		result[f.AccountID] = v
	}
	return result, rows.Err()
}

// AliasCountPairsByAccountIDs returns [enabled, disabled] alias counts for a batch
// of account IDs, serving directly from the in-process aliasCountEpoch cache
// when fresh and falling back to a single partial-index grouped query.
func (s *Store) AliasCountPairsByAccountIDs(ctx context.Context, ids []int64) (map[int64][2]int, error) {
	result := make(map[int64][2]int, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	if counts, _ := s.cachedAccountCounts(); counts != nil {
		for _, id := range ids {
			if pair, ok := counts.byID[id]; ok {
				result[id] = pair
			}
		}
		return result, nil
	}
	rows, err := s.queryContext(ctx, `SELECT account_id,
		COALESCE(SUM(CASE WHEN enabled = TRUE THEN 1 ELSE 0 END), 0) AS alias_count,
		COALESCE(SUM(CASE WHEN enabled = FALSE THEN 1 ELSE 0 END), 0) AS disabled_alias_count
		FROM aliases
		WHERE account_id = ANY(?::bigint[]) AND COALESCE(last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'
		GROUP BY account_id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var enabledCount, disabledCount int
		if err := rows.Scan(&id, &enabledCount, &disabledCount); err != nil {
			return nil, err
		}
		result[id] = [2]int{enabledCount, disabledCount}
	}
	return result, rows.Err()
}

func (s *Store) nativeWriteTx(ctx context.Context, accountID int64, appleID string, proxyRevision *int64, write func(*sql.Tx) error, accountEmail ...string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = s.lockAccountVersionForUpdate(ctx, tx, accountID); err != nil {
		return err
	}
	if err := s.checkNativeAccountTx(ctx, tx, accountID, appleID, proxyRevision, accountEmail...); err != nil {
		return err
	}
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) checkNativeAccountTx(ctx context.Context, tx *sql.Tx, accountID int64, appleID string, proxyRevision *int64, accountEmail ...string) error {
	var account domain.Account
	var mailboxType string
	var revision int64
	if err := s.txQueryRowContext(ctx, tx, `SELECT a.email,a.apple_login_id,COALESCE(ams.mailbox_type,'icloud'),COALESCE(ap.revision,0)
		FROM accounts a LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
  LEFT JOIN account_proxy_configs ap ON ap.account_id=a.id WHERE a.id=?
  AND NOT EXISTS (SELECT 1 FROM account_risk_states rs WHERE rs.account_id=a.id AND rs.state='frozen_locked')`, accountID).
		Scan(&account.Email, &account.AppleLoginID, &mailboxType, &revision); err != nil {
		if err == sql.ErrNoRows {
			return ErrNativeAccountChanged
		}
		return err
	}
	if domain.NormalizeMailboxType(mailboxType) != domain.MailboxTypeICloud ||
		(appleID != "" && domain.NormalizeEmail(appleID) != account.LoginID()) ||
		(len(accountEmail) > 0 && accountEmail[0] != "" && domain.NormalizeEmail(accountEmail[0]) != domain.NormalizeEmail(account.Email)) ||
		(proxyRevision != nil && revision != *proxyRevision) {
		return ErrNativeAccountChanged
	}
	return nil
}

func (s *Store) SaveNativeDevice(ctx context.Context, device domain.NativeDevice) error {
	return s.saveNativeDevice(ctx, device, "", nil)
}

func (s *Store) SaveNativeDeviceForAccount(ctx context.Context, device domain.NativeDevice, appleID string, proxyRevision int64) error {
	return s.saveNativeDevice(ctx, device, appleID, &proxyRevision)
}

func (s *Store) saveNativeDevice(ctx context.Context, device domain.NativeDevice, appleID string, proxyRevision *int64) error {
	if device.AccountID < 1 || (device.Provider != "remote_v3" && device.Provider != "sidecar_adi") ||
		(!strings.HasPrefix(device.DeviceCiphertext, "an1.") && !strings.HasPrefix(device.DeviceCiphertext, "an2.")) || len(device.DeviceIDHash) > 16 {
		return errors.New("invalid native device record")
	}
	now := timestamp(s.now())
	return s.nativeWriteTx(ctx, device.AccountID, appleID, proxyRevision, func(tx *sql.Tx) error {
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, device.DeviceCiphertext); err != nil {
			return err
		}
		_, err := s.txExecContext(ctx, tx, `INSERT INTO apple_native_devices
		(account_id,provider,device_id_hash,provisioned,has_aps_credential,device_ciphertext,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(account_id) DO UPDATE SET
		provider=excluded.provider,device_id_hash=excluded.device_id_hash,
		provisioned=excluded.provisioned,has_aps_credential=excluded.has_aps_credential,
		device_ciphertext=excluded.device_ciphertext,updated_at=excluded.updated_at`,
			device.AccountID, device.Provider, device.DeviceIDHash, device.Provisioned, device.HasAPSCredential,
			device.DeviceCiphertext, now, now)
		if err != nil {
			if isUniqueConstraintError(err) {
				return ErrDeviceIdentityConflict
			}
			return fmt.Errorf("save native device: %w", err)
		}
		return nil
	})
}

func (s *Store) GetNativeDevice(ctx context.Context, accountID int64) (domain.NativeDevice, error) {
	var d domain.NativeDevice
	var createdAt, updatedAt int64
	err := s.queryRowContext(ctx, `SELECT account_id,provider,device_id_hash,provisioned,has_aps_credential,
		device_ciphertext,created_at,updated_at FROM apple_native_devices WHERE account_id=?`, accountID).
		Scan(&d.AccountID, &d.Provider, &d.DeviceIDHash, &d.Provisioned, &d.HasAPSCredential,
			&d.DeviceCiphertext, &createdAt, &updatedAt)
	if err != nil {
		return domain.NativeDevice{}, err
	}
	d.CreatedAt, d.UpdatedAt = timeFromTimestamp(createdAt), timeFromTimestamp(updatedAt)
	return d, nil
}

// Credential removal also applies to disabled accounts; compare the encrypted
// payload so a concurrent replacement cannot be overwritten by stale cleanup.
func (s *Store) ClearNativeDeviceAPS(ctx context.Context, accountID int64, previous, ciphertext string) error {
	if !strings.HasPrefix(ciphertext, "an1.") && !strings.HasPrefix(ciphertext, "an2.") {
		return ErrNativeAccountChanged
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, accountID); err != nil {
		return err
	}
	res, err := s.txExecContext(ctx, tx, `UPDATE apple_native_devices SET device_ciphertext=?,
		has_aps_credential=FALSE,provisioned=CASE WHEN provider='sidecar_adi' THEN FALSE ELSE provisioned END,
		updated_at=? WHERE account_id=? AND device_ciphertext=?`, ciphertext, timestamp(s.now()), accountID, previous)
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
	return tx.Commit()
}

func (s *Store) SaveNativeSession(ctx context.Context, session domain.NativeSession) error {
	return s.saveNativeSession(ctx, session, nil)
}

func (s *Store) SaveNativeSessionForAccount(ctx context.Context, session domain.NativeSession, proxyRevision int64) error {
	return s.saveNativeSession(ctx, session, &proxyRevision)
}

func (s *Store) saveNativeSession(ctx context.Context, session domain.NativeSession, proxyRevision *int64) error {
	if session.AccountID < 1 || session.AppleID == "" ||
		(session.Status != "login_required" && session.Status != "authenticated" && session.Status != "delegate_failed" && session.Status != "expired") ||
		(session.Status == "authenticated" && session.SessionCiphertext == "") ||
		(session.SessionCiphertext != "" && !strings.HasPrefix(session.SessionCiphertext, "ans1.") && !strings.HasPrefix(session.SessionCiphertext, "ans2.")) ||
		!validNativeErrorCode(session.LastErrorCode) {
		return errors.New("invalid native session record")
	}
	now := timestamp(s.now())
	return s.nativeWriteTx(ctx, session.AccountID, session.AppleID, proxyRevision, func(tx *sql.Tx) error {
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, session.SessionCiphertext); err != nil {
			return err
		}
		_, err := s.txExecContext(ctx, tx, `INSERT INTO apple_native_sessions
		(account_id,apple_id,status,has_mme_token,has_family_token,delegate_profile,last_error_code,
		session_ciphertext,authenticated_at,last_validated_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(account_id) DO UPDATE SET
		apple_id=excluded.apple_id,status=excluded.status,has_mme_token=excluded.has_mme_token,
		has_family_token=excluded.has_family_token,delegate_profile=excluded.delegate_profile,
		last_error_code=excluded.last_error_code,session_ciphertext=excluded.session_ciphertext,
		authenticated_at=excluded.authenticated_at,last_validated_at=excluded.last_validated_at,updated_at=excluded.updated_at`,
			session.AccountID, domain.NormalizeEmail(session.AppleID), session.Status, session.HasMMEToken, session.HasFamilyToken,
			session.DelegateProfile, session.LastErrorCode, session.SessionCiphertext,
			nullableTimestamp(session.AuthenticatedAt), nullableTimestamp(session.LastValidatedAt), now, now)
		if err != nil {
			return fmt.Errorf("save native session: %w", err)
		}
		return nil
	}, session.AccountEmail)
}

func (s *Store) GetNativeSession(ctx context.Context, accountID int64) (domain.NativeSession, error) {
	var n domain.NativeSession
	var authenticatedAt, validatedAt sql.NullInt64
	var createdAt, updatedAt int64
	err := s.queryRowContext(ctx, `SELECT account_id,apple_id,status,has_mme_token,has_family_token,
		delegate_profile,last_error_code,session_ciphertext,authenticated_at,last_validated_at,
		created_at,updated_at FROM apple_native_sessions WHERE account_id=?`, accountID).
		Scan(&n.AccountID, &n.AppleID, &n.Status, &n.HasMMEToken, &n.HasFamilyToken,
			&n.DelegateProfile, &n.LastErrorCode, &n.SessionCiphertext, &authenticatedAt, &validatedAt,
			&createdAt, &updatedAt)
	if err != nil {
		return domain.NativeSession{}, err
	}
	n.AuthenticatedAt, n.LastValidatedAt = timePtr(authenticatedAt), timePtr(validatedAt)
	n.CreatedAt, n.UpdatedAt = timeFromTimestamp(createdAt), timeFromTimestamp(updatedAt)
	return n, nil
}

func (s *Store) DeleteNativeSession(ctx context.Context, accountID int64) error {
	_, err := s.execContext(ctx, `DELETE FROM apple_native_sessions WHERE account_id=?`, accountID)
	return err
}

func validNativeErrorCode(code string) bool {
	if len(code) > 64 {
		return false
	}
	for _, ch := range code {
		if ch != '_' && ch != '-' && (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9') {
			return false
		}
	}
	return true
}

func (s *Store) SaveFamilySnapshot(ctx context.Context, snapshot domain.FamilySnapshot) error {
	return s.saveFamilySnapshot(ctx, snapshot, "")
}

// SaveFamilySnapshotForIdentity compares the captured login identity under the
// account row lock, including when it differs from the mailbox address.
func (s *Store) SaveFamilySnapshotForIdentity(ctx context.Context, snapshot domain.FamilySnapshot, appleID string) error {
	if appleID == "" {
		return errors.New("native Apple account identity is required")
	}
	return s.saveFamilySnapshot(ctx, snapshot, appleID)
}

func (s *Store) saveFamilySnapshot(ctx context.Context, snapshot domain.FamilySnapshot, appleID string, expectedGeneration ...int64) error {
	if snapshot.AccountID < 1 || !validNativeErrorCode(snapshot.LastErrorCode) ||
		snapshot.MembersCount < 0 || snapshot.OrganizersCount < 0 || snapshot.SelfCount < 0 ||
		snapshot.ChildrenCount < 0 || snapshot.InvitationsCount < 0 || snapshot.PendingCount < 0 || snapshot.StorageBytes < 0 {
		return errors.New("invalid family snapshot")
	}
	now := timestamp(s.now())
	checked := snapshot.CheckedAt
	if checked.IsZero() {
		checked = s.now()
	}
	return s.nativeWriteTx(ctx, snapshot.AccountID, appleID, nil, func(tx *sql.Tx) error {
		if len(expectedGeneration) > 0 {
			var generation int64
			err := s.txQueryRowContext(ctx, tx, `SELECT generation FROM apple_plus_snapshots WHERE account_id=?`, snapshot.AccountID).Scan(&generation)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if generation != expectedGeneration[0] {
				return ErrNativeAccountChanged
			}
		}
		members, err := json.Marshal(domain.NormalizeFamilyMembers(snapshot.Members))
		if err != nil {
			return err
		}
		_, err = s.txExecContext(ctx, tx, `INSERT INTO apple_family_snapshots
		(account_id,member,organizer,eligible,eligibility_known,members_count,organizers_count,self_count,
		children_count,invitations_count,pending_count,storage_known,storage_participating,storage_available,
		storage_enabled,storage_bytes,storage_shared_service,purchase_sharing_known,purchase_sharing_enabled,
		location_sharing_known,location_sharing_enabled,aps_token_used,last_error_code,checked_at,updated_at,members_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(account_id) DO UPDATE SET
		member=excluded.member,organizer=excluded.organizer,eligible=excluded.eligible,
		eligibility_known=excluded.eligibility_known,members_count=excluded.members_count,
		organizers_count=excluded.organizers_count,self_count=excluded.self_count,children_count=excluded.children_count,
		invitations_count=excluded.invitations_count,pending_count=excluded.pending_count,
		storage_known=excluded.storage_known,storage_participating=excluded.storage_participating,
		storage_available=excluded.storage_available,storage_enabled=excluded.storage_enabled,
		storage_bytes=excluded.storage_bytes,storage_shared_service=excluded.storage_shared_service,
		purchase_sharing_known=excluded.purchase_sharing_known,purchase_sharing_enabled=excluded.purchase_sharing_enabled,
		location_sharing_known=excluded.location_sharing_known,location_sharing_enabled=excluded.location_sharing_enabled,
		aps_token_used=excluded.aps_token_used,last_error_code=excluded.last_error_code,
		checked_at=excluded.checked_at,updated_at=excluded.updated_at,members_json=excluded.members_json`,
			snapshot.AccountID, snapshot.Member, snapshot.Organizer, snapshot.Eligible, snapshot.EligibilityKnown,
			snapshot.MembersCount, snapshot.OrganizersCount, snapshot.SelfCount, snapshot.ChildrenCount,
			snapshot.InvitationsCount, snapshot.PendingCount, snapshot.StorageKnown, snapshot.StorageParticipating,
			snapshot.StorageAvailable, snapshot.StorageEnabled, snapshot.StorageBytes, snapshot.StorageSharedService,
			snapshot.PurchaseSharingKnown, snapshot.PurchaseSharingEnabled, snapshot.LocationSharingKnown,
			snapshot.LocationSharingEnabled, snapshot.APSTokenUsed, snapshot.LastErrorCode, timestamp(checked), now, string(members))
		if err != nil {
			return fmt.Errorf("save family snapshot: %w", err)
		}
		return nil
	})
}

func (s *Store) GetFamilySnapshot(ctx context.Context, accountID int64) (domain.FamilySnapshot, error) {
	var f domain.FamilySnapshot
	var members string
	var checkedAt, updatedAt int64
	err := s.queryRowContext(ctx, `SELECT account_id,member,organizer,eligible,eligibility_known,
		members_count,organizers_count,self_count,children_count,invitations_count,pending_count,
		storage_known,storage_participating,storage_available,storage_enabled,storage_bytes,
		storage_shared_service,purchase_sharing_known,purchase_sharing_enabled,
		location_sharing_known,location_sharing_enabled,aps_token_used,last_error_code,checked_at,updated_at,members_json
		FROM apple_family_snapshots WHERE account_id=?`, accountID).Scan(
		&f.AccountID, &f.Member, &f.Organizer, &f.Eligible, &f.EligibilityKnown,
		&f.MembersCount, &f.OrganizersCount, &f.SelfCount, &f.ChildrenCount, &f.InvitationsCount, &f.PendingCount,
		&f.StorageKnown, &f.StorageParticipating, &f.StorageAvailable, &f.StorageEnabled, &f.StorageBytes,
		&f.StorageSharedService, &f.PurchaseSharingKnown, &f.PurchaseSharingEnabled,
		&f.LocationSharingKnown, &f.LocationSharingEnabled, &f.APSTokenUsed, &f.LastErrorCode, &checkedAt, &updatedAt, &members)
	if err != nil {
		return domain.FamilySnapshot{}, err
	}
	f.CheckedAt, f.UpdatedAt = timeFromTimestamp(checkedAt), timeFromTimestamp(updatedAt)
	if err := decodeFamilyMembers(members, &f); err != nil {
		return domain.FamilySnapshot{}, err
	}
	if source, sourceErr := s.GetFamilyStorageSource(ctx, accountID); sourceErr != nil {
		return domain.FamilySnapshot{}, sourceErr
	} else {
		normalizeLoadedFamilyStorageSource(&f, source)
	}
	var quota familyQuotaState
	if err := s.queryRowContext(ctx, `SELECT `+familyQuotaColumns+` FROM accounts a
		LEFT JOIN account_proxy_configs ap ON ap.account_id=a.id
		LEFT JOIN apple_native_sessions ans ON ans.account_id=a.id
		LEFT JOIN apple_store_sessions aqs ON aqs.account_id=a.id
		LEFT JOIN apple_plus_snapshots ps ON ps.account_id=a.id AND lower(ps.apple_id)=lower(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email))
		WHERE a.id=?`, accountID).Scan(quota.dest()...); err != nil {
		return f, err
	}
	quota.apply(&f)
	s.hydrateFamilySnapshotsUsage(ctx, &f)
	return f, nil
}

func normalizeLoadedFamilyStorageSource(f *domain.FamilySnapshot, storedSource string) {
	if f == nil {
		return
	}
	if f.Organizer {
		f.StorageSource = FamilyStorageSourceShared
		if f.StorageEnabled {
			f.StorageParticipating = true
		}
		return
	}
	if !f.Member {
		f.StorageSource = FamilyStorageSourcePersonal
		f.StorageParticipating = false
		return
	}
	// When Apple's storage endpoint returned authoritative state (StorageKnown == true),
	// never let a stale local preference override the real Apple participation boolean.
	if f.StorageKnown {
		if f.StorageParticipating && f.StorageEnabled {
			f.StorageSource = FamilyStorageSourceShared
		} else {
			f.StorageSource = FamilyStorageSourcePersonal
			f.StorageParticipating = false
		}
		return
	}
	if storedSource != "" {
		f.StorageSource = storedSource
	}
	if f.StorageSource == "" {
		f.StorageSource = FamilyStorageSourcePersonal
		if f.StorageParticipating && f.StorageEnabled {
			f.StorageSource = FamilyStorageSourceShared
		}
	}
	if f.StorageSource == FamilyStorageSourcePersonal {
		f.StorageParticipating = false
	} else if storedSource == FamilyStorageSourceShared && f.StorageEnabled {
		f.StorageParticipating = true
	}
}

const familyQuotaColumns = `COALESCE(ps.snapshot_json,''),COALESCE(ps.native_version,''),COALESCE(ps.store_version,''),COALESCE(ps.proxy_revision,0),COALESCE(ap.revision,0),COALESCE(ans.session_ciphertext,''),COALESCE(ans.status,''),COALESCE(aqs.encrypted_payload,''),COALESCE(aqs.status,'')`

type familyQuotaState struct {
	compact, nativeVersion, storeVersion                 string
	storedRevision, currentRevision                      int64
	nativeCipher, nativeStatus, storeCipher, storeStatus string
}

func (q *familyQuotaState) dest() []any {
	return []any{&q.compact, &q.nativeVersion, &q.storeVersion, &q.storedRevision, &q.currentRevision, &q.nativeCipher, &q.nativeStatus, &q.storeCipher, &q.storeStatus}
}

type compactPlusStorageRow struct {
	Storage struct {
		Available bool                       `json:"available"`
		Total     int64                      `json:"total_bytes"`
		Used      *int64                     `json:"used_bytes"`
		Members   []domain.FamilyMemberUsage `json:"member_usage"`
	} `json:"storage"`
}

func decodeCompactPlusStorage(compact string) (compactPlusStorageRow, bool) {
	var row compactPlusStorageRow
	if len(compact) == 0 || len(compact) >= 16384 || json.Unmarshal([]byte(compact), &row) != nil {
		return compactPlusStorageRow{}, false
	}
	if !row.Storage.Available || row.Storage.Total < 0 || row.Storage.Used == nil || *row.Storage.Used < 0 {
		return compactPlusStorageRow{}, false
	}
	return row, true
}

func (q familyQuotaState) isCurrent() bool {
	version := func(cipher, status string) string {
		return fmt.Sprintf("%x", sha256.Sum256([]byte(status+"\x00"+cipher)))
	}
	// Storage quota and member breakdown originate from Apple's native quota service,
	// so they stay valid across Store session auto-renewals as long as proxy and
	// native session versions match.
	return q.storedRevision == q.currentRevision &&
		q.nativeVersion == version(q.nativeCipher, q.nativeStatus)
}

func (q familyQuotaState) apply(snapshot *domain.FamilySnapshot) {
	if !q.isCurrent() {
		return
	}
	row, ok := decodeCompactPlusStorage(q.compact)
	if !ok {
		return
	}
	if snapshot.StorageSource == FamilyStorageSourcePersonal && !snapshot.Organizer {
		// Never overwrite the shared family pool capacity/usage with a personal_free member's quota,
		// even when snapshot.StorageBytes is 0; hydrateFamilySnapshotsUsage backfills the shared pool from peers.
		if len(row.Storage.Members) > 0 {
			applyMissingFamilyMemberUsage(snapshot, row.Storage.Members)
		}
		isPersonalQuota := (row.Storage.Total > 0 && row.Storage.Total <= 5<<30) ||
			(snapshot.StorageBytes > 5<<30 && row.Storage.Total > 0 && row.Storage.Total < snapshot.StorageBytes)
		if isPersonalQuota && row.Storage.Used != nil {
			for i := range snapshot.Members {
				if snapshot.Members[i].Self {
					if snapshot.Members[i].StorageUsedBytes == nil {
						n := *row.Storage.Used
						snapshot.Members[i].StorageUsedBytes = &n
					}
					break
				}
			}
		}
		return
	}
	domain.ApplyFamilyStorageUsage(snapshot, row.Storage.Total, row.Storage.Used, row.Storage.Members)
}

func applyMissingFamilyMemberUsage(snapshot *domain.FamilySnapshot, usages []domain.FamilyMemberUsage) {
	if snapshot == nil || len(usages) == 0 {
		return
	}
	for i := range snapshot.Members {
		if snapshot.Members[i].StorageUsedBytes != nil {
			continue
		}
		emailKey := domain.FamilyUsageKey(snapshot.Members[i].AppleID)
		dsidKey := strings.TrimSpace(snapshot.Members[i].DSIDKey)
		for _, u := range usages {
			if u.StorageUsedBytes < 0 {
				continue
			}
			if (emailKey != "" && u.IdentityKey != "" && u.IdentityKey == emailKey) ||
				(dsidKey != "" && u.DSIDKey != "" && u.DSIDKey == dsidKey) {
				n := u.StorageUsedBytes
				snapshot.Members[i].StorageUsedBytes = &n
				snapshot.Members[i].PoolOnlyUsage = false
				break
			}
		}
	}
}

func markFamilyPoolOnlyMembers(snapshot *domain.FamilySnapshot) {
	if snapshot == nil || (!snapshot.Member && !snapshot.Organizer) {
		return
	}
	poolUsed := snapshot.StorageUsedBytes != nil && *snapshot.StorageUsedBytes > 0
	for i := range snapshot.Members {
		m := &snapshot.Members[i]
		if m.StorageUsedBytes != nil {
			m.PoolOnlyUsage = false
			continue
		}
		usesShared := m.StorageSource != FamilyStorageSourcePersonal &&
			(m.StorageParticipating == nil || *m.StorageParticipating)
		m.PoolOnlyUsage = poolUsed && usesShared
	}
}

func (s *Store) hydrateFamilySnapshotsUsage(ctx context.Context, snapshots ...*domain.FamilySnapshot) {
	emailSet := make(map[string]struct{})
	active := make([]*domain.FamilySnapshot, 0, len(snapshots))
	for _, snap := range snapshots {
		if snap == nil || (!snap.Member && !snap.Organizer) {
			continue
		}
		active = append(active, snap)
		for _, m := range snap.Members {
			if email := domain.NormalizeEmail(m.AppleID); email != "" && !strings.Contains(email, "*") {
				emailSet[email] = struct{}{}
			}
		}
	}
	if len(active) == 0 {
		return
	}
	type peerQuotaInfo struct {
		loginEmail           string
		source               string
		hasAFS               bool
		organizer            bool
		storageParticipating bool
		storageEnabled       bool
		storageSharedService bool
		storageBytes         int64
		hasPlus              bool
		plus                 compactPlusStorageRow
	}
	peers := make(map[string]peerQuotaInfo, len(emailSet))
	if len(emailSet) > 0 {
		placeholders := make([]string, 0, len(emailSet))
		args := make([]any, 0, len(emailSet))
		for email := range emailSet {
			placeholders = append(placeholders, "?")
			args = append(args, email)
		}
		rows, err := s.queryContext(ctx, `SELECT COALESCE(pref.storage_source,''), LOWER(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email)),
			`+familyQuotaColumns+`,
			afs.account_id IS NOT NULL, COALESCE(afs.organizer,FALSE),
			COALESCE(afs.storage_participating,FALSE), COALESCE(afs.storage_enabled,FALSE),
			COALESCE(afs.storage_shared_service,FALSE),
			COALESCE(afs.storage_bytes,0)
			FROM accounts a
			LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
			LEFT JOIN account_proxy_configs ap ON ap.account_id=a.id
			LEFT JOIN apple_native_sessions ans ON ans.account_id=a.id
			LEFT JOIN apple_store_sessions aqs ON aqs.account_id=a.id
			LEFT JOIN apple_plus_snapshots ps ON ps.account_id=a.id AND lower(ps.apple_id)=lower(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email))
			LEFT JOIN apple_family_snapshots afs ON afs.account_id=a.id
			LEFT JOIN account_family_storage_preferences pref ON pref.account_id=a.id
			WHERE a.enabled=TRUE AND COALESCE(ams.mailbox_type,'icloud')='icloud'
			AND LOWER(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email)) IN (`+strings.Join(placeholders, ",")+`)`, args...)
		if err == nil {
			for rows.Next() {
				var info peerQuotaInfo
				var quota familyQuotaState
				dest := make([]any, 0, 18)
				dest = append(dest, &info.source, &info.loginEmail)
				dest = append(dest, quota.dest()...)
				dest = append(dest, &info.hasAFS, &info.organizer, &info.storageParticipating, &info.storageEnabled,
					&info.storageSharedService, &info.storageBytes)
				if scanErr := rows.Scan(dest...); scanErr == nil {
					if quota.isCurrent() {
						if parsed, ok := decodeCompactPlusStorage(quota.compact); ok {
							info.hasPlus = true
							info.plus = parsed
						}
					}
					peers[info.loginEmail] = info
				}
			}
			_ = rows.Close()
		}
	}
	for _, snap := range active {
		snap.StorageTotalBytes = max(snap.StorageTotalBytes, snap.StorageBytes)
		// Pass 1: backfill member breakdown and shared pool total from same-family peer snapshots (e.g. organizer).
		for _, m := range snap.Members {
			peer, ok := peers[domain.NormalizeEmail(m.AppleID)]
			if !ok {
				continue
			}
			if snap.Member && !snap.Organizer && (m.Organizer || peer.organizer) && peer.hasAFS &&
				(peer.storageEnabled || peer.storageSharedService || peer.storageBytes >= 50<<30) {
				snap.StorageAvailable = true
				snap.StorageEnabled = true
			}
			if !peer.hasPlus {
				continue
			}
			if len(peer.plus.Storage.Members) > 0 {
				applyMissingFamilyMemberUsage(snap, peer.plus.Storage.Members)
			}
			isPersonalPlanQuota := !m.Organizer && !peer.organizer &&
				(peer.source == FamilyStorageSourcePersonal || (peer.source == "" && peer.hasAFS && !peer.storageParticipating)) &&
				(peer.plus.Storage.Total <= 5<<30 || (snap.StorageTotalBytes > 0 && peer.plus.Storage.Total < snap.StorageTotalBytes))
			peerSharesPool := !isPersonalPlanQuota && (m.Organizer || peer.organizer ||
				peer.source == FamilyStorageSourceShared ||
				(peer.source != FamilyStorageSourcePersonal && peer.hasAFS && peer.storageParticipating && peer.storageEnabled) ||
				peer.plus.Storage.Total > 5<<30)
			if peerSharesPool {
				if peer.plus.Storage.Total > 5<<30 || snap.StorageTotalBytes == 0 {
					snap.StorageTotalBytes = max(snap.StorageTotalBytes, max(peer.plus.Storage.Total, peer.storageBytes))
				}
				if snap.StorageBytes == 0 && snap.StorageTotalBytes > 0 {
					snap.StorageBytes = snap.StorageTotalBytes
				}
				if snap.StorageUsedBytes == nil && peer.plus.Storage.Used != nil && *peer.plus.Storage.Used > 0 {
					used := *peer.plus.Storage.Used
					snap.StorageUsedBytes = &used
				}
			}
		}
		// Pass 2: backfill managed member participation state and personal storage usage.
		for i := range snap.Members {
			m := &snap.Members[i]
			peer, ok := peers[domain.NormalizeEmail(m.AppleID)]
			if !ok {
				continue
			}
			if !m.Organizer && !peer.organizer && (peer.source == FamilyStorageSourcePersonal || (peer.source == "" && peer.hasAFS && !peer.storageParticipating && (snap.StorageEnabled || peer.storageEnabled))) {
				part := false
				m.StorageParticipating = &part
				m.StorageSource = FamilyStorageSourcePersonal
			} else if m.Organizer || peer.organizer || peer.source == FamilyStorageSourceShared || (peer.source == "" && peer.hasAFS && peer.storageParticipating && peer.storageEnabled) {
				part := true
				m.StorageParticipating = &part
				m.StorageSource = FamilyStorageSourceShared
			}
			if m.StorageUsedBytes == nil && peer.hasPlus && peer.plus.Storage.Used != nil {
				isPersonalQuota := (peer.plus.Storage.Total > 0 && peer.plus.Storage.Total <= 5<<30) ||
					(snap.StorageTotalBytes > 5<<30 && peer.plus.Storage.Total > 0 && peer.plus.Storage.Total < snap.StorageTotalBytes)
				if isPersonalQuota && (m.StorageSource == FamilyStorageSourcePersonal || (m.StorageParticipating != nil && !*m.StorageParticipating) || *peer.plus.Storage.Used > 0) {
					n := *peer.plus.Storage.Used
					m.StorageUsedBytes = &n
				}
			}
		}
		markFamilyPoolOnlyMembers(snap)
	}
}

type FamilyOverviewRow struct {
	CurrentPlusJSON      string `json:"-"`
	StoreStatus          string
	LoginID              string
	StorageTotalBytes    int64
	AccountRole          string
	AccountID            int64
	Name                 string
	Email                string
	Enabled              bool
	ProxyEnabled         bool
	NativeStatus         string
	StoreCurrency        string
	StoreFront           string
	PlusCurrency         string
	PlusCountryCode      string
	PlusStoreFrontPrefix string
	Snapshot             *domain.FamilySnapshot
}

func extractOverviewPlusMarket(rawJSON string) (currency, countryCode, storeFrontPrefix string) {
	if strings.TrimSpace(rawJSON) == "" {
		return "", "", ""
	}
	var payload struct {
		Currency         string `json:"currency"`
		CountryCode      string `json:"country_code"`
		StoreFrontPrefix string `json:"store_front_prefix"`
		Plans            struct {
			Currency         string `json:"currency"`
			CountryCode      string `json:"country_code"`
			StoreFrontPrefix string `json:"store_front_prefix"`
		} `json:"plans"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &payload); err != nil {
		return "", "", ""
	}
	currency = strings.ToUpper(strings.TrimSpace(payload.Plans.Currency))
	if currency == "" {
		currency = strings.ToUpper(strings.TrimSpace(payload.Currency))
	}
	countryCode = strings.ToUpper(strings.TrimSpace(payload.Plans.CountryCode))
	if countryCode == "" {
		countryCode = strings.ToUpper(strings.TrimSpace(payload.CountryCode))
	}
	if len(countryCode) != 2 || countryCode[0] < 'A' || countryCode[0] > 'Z' || countryCode[1] < 'A' || countryCode[1] > 'Z' {
		countryCode = ""
	}
	rawSF := strings.TrimSpace(payload.Plans.StoreFrontPrefix)
	if rawSF == "" {
		rawSF = strings.TrimSpace(payload.StoreFrontPrefix)
	}
	if len(rawSF) >= 6 {
		prefix := rawSF[:6]
		allDigits := true
		for i := 0; i < 6; i++ {
			if prefix[i] < '0' || prefix[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			storeFrontPrefix = prefix
		}
	}
	return currency, countryCode, storeFrontPrefix
}

// The roster is independent of the search term. A member can appear before
// their own snapshot exists, even if the organizer is outside the page.
const overviewRoster = `WITH roster AS MATERIALIZED (
	SELECT lower(btrim(m->>'apple_id')) AS login, MAX(COALESCE(f.checked_at,0)) AS checked_at
	FROM apple_family_snapshots f
	JOIN accounts o ON o.id=f.account_id AND o.enabled
	LEFT JOIN account_mailbox_settings oms ON oms.account_id=o.id
	LEFT JOIN apple_native_sessions ons ON ons.account_id=o.id
	CROSS JOIN LATERAL jsonb_array_elements(COALESCE(NULLIF(NULLIF(btrim(f.members_json),''),'null'),'[]')::jsonb) m
	WHERE f.organizer AND COALESCE(oms.mailbox_type,'icloud')='icloud'
	AND COALESCE(m->>'organizer','false') <> 'true'
	AND btrim(m->>'apple_id') <> '' AND m->>'apple_id' NOT LIKE '%*%'
	AND lower(btrim(m->>'apple_id')) NOT IN (lower(o.email),lower(COALESCE(NULLIF(o.apple_login_id,''),NULLIF(ons.apple_id,''),o.email)))
	GROUP BY lower(btrim(m->>'apple_id'))
) `

type familyOverviewIncludeDisabledKey struct{}

// WithFamilyOverviewIncludeDisabled enables disabled accounts in family overview queries.
func WithFamilyOverviewIncludeDisabled(ctx context.Context, enabled bool) context.Context {
	return context.WithValue(ctx, familyOverviewIncludeDisabledKey{}, enabled)
}

func familyOverviewIncludesDisabled(ctx context.Context) bool {
	enabled, _ := ctx.Value(familyOverviewIncludeDisabledKey{}).(bool)
	return enabled
}

// ListFamilyOverview reads local summaries with one joined page query.
func (s *Store) ListFamilyOverview(ctx context.Context, query, role string, limit, offset int) ([]FamilyOverviewRow, int, error) {
	if limit < 1 || limit > 1000 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	if len(query) > 200 {
		return nil, 0, errors.New("family search query too long")
	}
	accountEnabledFilter := "a.enabled = TRUE AND "
	if familyOverviewIncludesDisabled(ctx) {
		accountEnabledFilter = ""
	}
	from := ` FROM accounts a
		LEFT JOIN account_mailbox_settings ams ON ams.account_id = a.id
		LEFT JOIN apple_native_sessions ans ON ans.account_id = a.id
		LEFT JOIN apple_family_snapshots afs ON afs.account_id = a.id
		WHERE ` + accountEnabledFilter + `COALESCE(ams.mailbox_type,'icloud') = 'icloud'`
	var args []any
	if query != "" {
		from += ` AND (LOWER(a.email) LIKE ? ESCAPE '!' OR LOWER(a.name) LIKE ? ESCAPE '!')`
		pattern := "%" + escapeLikePattern(strings.ToLower(sanitizePostgresText(query))) + "%"
		args = append(args, pattern, pattern)
	}
	prefix := ""
	switch role {
	case "organizer":
		from += ` AND afs.organizer = TRUE`
	case "member", "none":
		prefix = overviewRoster
		from += ` AND NOT COALESCE(afs.organizer,FALSE) AND `
		if role == "none" {
			from += "NOT "
		}
		from += `(COALESCE(afs.member,FALSE) OR EXISTS (
			SELECT 1 FROM roster r
			WHERE r.login IN (lower(a.email),lower(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email)))
			AND (afs.account_id IS NULL OR COALESCE(afs.checked_at,0)=0 OR r.checked_at > COALESCE(afs.checked_at,0))
		))`
	case "unconnected":
		from += ` AND (ans.account_id IS NULL OR ans.status <> 'authenticated')`
	case "all", "":
	default:
		return nil, 0, errors.New("invalid family role filter")
	}
	var total int
	rows, err := s.queryContext(ctx, prefix+`SELECT COUNT(*) OVER(),a.id,a.name,a.email,a.enabled,a.account_role,
		COALESCE(ap.enabled,FALSE),COALESCE(ans.status,'login_required'),
		COALESCE(NULLIF(ast.currency,''),NULLIF(aqs.currency,''),''),
		COALESCE(NULLIF(ast.store_front,''),NULLIF(aqs.store_front,''),''),
		COALESCE(pref.storage_source,''),aqs.account_id IS NOT NULL,COALESCE(aqs.apple_id,''),COALESCE(ps.apple_id,''),
		afs.account_id,
		COALESCE(afs.member,FALSE),COALESCE(afs.organizer,FALSE),COALESCE(afs.eligible,FALSE),
		COALESCE(afs.eligibility_known,FALSE),COALESCE(afs.members_count,0),COALESCE(afs.organizers_count,0),
		COALESCE(afs.self_count,0),COALESCE(afs.children_count,0),COALESCE(afs.invitations_count,0),
		COALESCE(afs.pending_count,0),COALESCE(afs.storage_known,FALSE),
		COALESCE(afs.storage_participating,FALSE),COALESCE(afs.storage_available,FALSE),
		COALESCE(afs.storage_enabled,FALSE),COALESCE(afs.storage_bytes,0),
		COALESCE(afs.storage_shared_service,FALSE),COALESCE(afs.purchase_sharing_known,FALSE),
		COALESCE(afs.purchase_sharing_enabled,FALSE),COALESCE(afs.location_sharing_known,FALSE),
		COALESCE(afs.location_sharing_enabled,FALSE),COALESCE(afs.aps_token_used,FALSE),
		COALESCE(afs.last_error_code,''),COALESCE(afs.checked_at,0),COALESCE(afs.updated_at,0),COALESCE(afs.members_json,'[]'),
		COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email), `+familyQuotaColumns+
		strings.Replace(from, "LEFT JOIN apple_family_snapshots afs ON afs.account_id = a.id", `LEFT JOIN account_family_storage_preferences pref ON pref.account_id=a.id
			LEFT JOIN account_proxy_configs ap ON ap.account_id=a.id
			LEFT JOIN apple_plus_snapshots ps ON ps.account_id=a.id AND lower(ps.apple_id)=lower(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email))
			LEFT JOIN apple_store_sessions aqs ON aqs.account_id=a.id AND (aqs.apple_id = '' OR lower(aqs.apple_id) = lower(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email)))
			LEFT JOIN apple_store_sessions ast ON ast.account_id=a.id AND ast.status='authenticated' AND (ast.apple_id = '' OR lower(ast.apple_id) = lower(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email)))
			LEFT JOIN apple_family_snapshots afs ON afs.account_id = a.id`, 1)+
		` ORDER BY `+listOrderBy(ctx, "family/overview", "a.email, a.id")+` LIMIT ?::bigint OFFSET ?::bigint`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("query family overview: %w", err)
	}
	defer rows.Close()
	accounts := make([]FamilyOverviewRow, 0, limit)
	snapPtrs := make([]*domain.FamilySnapshot, 0, limit)
	for rows.Next() {
		var account FamilyOverviewRow
		var snapshot domain.FamilySnapshot
		var snapshotID sql.NullInt64
		var checkedAt, updatedAt int64
		var members string
		var source, storeLogin, plusLogin string
		var hasStore bool
		var quota familyQuotaState
		dest := []any{&total, &account.AccountID, &account.Name, &account.Email, &account.Enabled, &account.AccountRole,
			&account.ProxyEnabled, &account.NativeStatus, &account.StoreCurrency, &account.StoreFront, &source, &hasStore, &storeLogin, &plusLogin, &snapshotID,
			&snapshot.Member, &snapshot.Organizer, &snapshot.Eligible, &snapshot.EligibilityKnown,
			&snapshot.MembersCount, &snapshot.OrganizersCount, &snapshot.SelfCount,
			&snapshot.ChildrenCount, &snapshot.InvitationsCount, &snapshot.PendingCount,
			&snapshot.StorageKnown, &snapshot.StorageParticipating, &snapshot.StorageAvailable,
			&snapshot.StorageEnabled, &snapshot.StorageBytes, &snapshot.StorageSharedService,
			&snapshot.PurchaseSharingKnown, &snapshot.PurchaseSharingEnabled,
			&snapshot.LocationSharingKnown, &snapshot.LocationSharingEnabled,
			&snapshot.APSTokenUsed, &snapshot.LastErrorCode, &checkedAt, &updatedAt, &members, &account.LoginID}
		err := rows.Scan(append(dest, quota.dest()...)...)
		if err != nil {
			return nil, 0, err
		}
		account.StoreCurrency = strings.ToUpper(strings.TrimSpace(account.StoreCurrency))
		account.StoreFront = strings.TrimSpace(account.StoreFront)
		account.PlusCurrency, account.PlusCountryCode, account.PlusStoreFrontPrefix = extractOverviewPlusMarket(quota.compact)
		loginID := strings.TrimSpace(account.LoginID)
		if loginID == "" {
			loginID = strings.TrimSpace(account.Email)
		}
		if hasStore && (strings.TrimSpace(storeLogin) == "" || strings.EqualFold(strings.TrimSpace(storeLogin), loginID)) {
			account.StoreStatus = quota.storeStatus
		}
		if strings.EqualFold(strings.TrimSpace(plusLogin), loginID) && len(quota.compact) < 4096 && quota.isCurrent() {
			account.CurrentPlusJSON = quota.compact
		}
		if snapshotID.Valid {
			if err := decodeFamilyMembers(members, &snapshot); err != nil {
				return nil, 0, err
			}
			snapshot.AccountID = account.AccountID
			snapshot.CheckedAt, snapshot.UpdatedAt = timeFromTimestamp(checkedAt), timeFromTimestamp(updatedAt)
			normalizeLoadedFamilyStorageSource(&snapshot, source)
			quota.apply(&snapshot)
			account.Snapshot = &snapshot
			snapPtrs = append(snapPtrs, &snapshot)
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	_ = rows.Close()
	// An offset past the last row yields no window value.
	if len(accounts) == 0 && offset > 0 {
		if err := s.queryRowContext(ctx, prefix+`SELECT COUNT(*)`+from, args...).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("count family overview: %w", err)
		}
	}
	if len(snapPtrs) > 0 {
		s.hydrateFamilySnapshotsUsage(ctx, snapPtrs...)
		for i := range accounts {
			if snap := accounts[i].Snapshot; snap != nil {
				accounts[i].StorageTotalBytes = max(snap.StorageBytes, snap.StorageTotalBytes)
			}
		}
	}
	return accounts, total, nil
}

// ListFamilyTreeRows loads only the requested hints and the organizer rosters.
func (s *Store) ListFamilyTreeRows(ctx context.Context, ids []int64) ([]FamilyOverviewRow, error) {
	rows, err := s.queryContext(ctx, `SELECT a.id,a.email,a.enabled,
		COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email),
		COALESCE(aqs.store_front,''),COALESCE(aqs.currency,''),COALESCE(ps.snapshot_json,''),
		afs.account_id,COALESCE(afs.member,FALSE),COALESCE(afs.organizer,FALSE),
		COALESCE(afs.members_count,0),COALESCE(afs.checked_at,0),COALESCE(afs.members_json,'[]')
		FROM accounts a
		LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
		LEFT JOIN apple_native_sessions ans ON ans.account_id=a.id
		LEFT JOIN apple_family_snapshots afs ON afs.account_id=a.id
		LEFT JOIN apple_store_sessions aqs ON aqs.account_id=a.id AND (aqs.apple_id='' OR lower(aqs.apple_id)=lower(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email)))
		LEFT JOIN apple_plus_snapshots ps ON ps.account_id=a.id AND lower(ps.apple_id)=lower(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email))
		WHERE COALESCE(ams.mailbox_type,'icloud')='icloud'
		AND ((a.enabled AND afs.organizer) OR a.id=ANY(?::bigint[]))
		ORDER BY `+listOrderBy(ctx, "family/overview", "a.email, a.id"), ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []FamilyOverviewRow
	for rows.Next() {
		var r FamilyOverviewRow
		var snap domain.FamilySnapshot
		var id sql.NullInt64
		var checkedAt int64
		var members, plus string
		if err := rows.Scan(&r.AccountID, &r.Email, &r.Enabled, &r.LoginID, &r.StoreFront, &r.StoreCurrency,
			&plus, &id, &snap.Member, &snap.Organizer, &snap.MembersCount, &checkedAt, &members); err != nil {
			return nil, err
		}
		r.PlusCurrency, r.PlusCountryCode, r.PlusStoreFrontPrefix = extractOverviewPlusMarket(plus)
		if id.Valid {
			if err := decodeFamilyMembers(members, &snap); err != nil {
				return nil, err
			}
			snap.AccountID = r.AccountID
			if checkedAt > 0 {
				snap.CheckedAt = timeFromTimestamp(checkedAt)
			}
			r.Snapshot = &snap
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// FamilyMarketInput stays local to a single read of the account list.
type FamilyMarketInput struct {
	Account  domain.Account         `json:"-"`
	Web      domain.AppleWebSession `json:"-"`
	Identity domain.AppleWebSession `json:"-"`
	Native   domain.NativeSession   `json:"-"`
}

func (s *Store) FamilyMarketInputs(ctx context.Context, ids []int64) (map[int64]FamilyMarketInput, error) {
	result := make(map[int64]FamilyMarketInput, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	rows, err := s.queryContext(ctx, `SELECT a.id,a.email,a.apple_login_id,a.enabled,COALESCE(ams.mailbox_type,'icloud'),
		COALESCE(w.apple_id,''),COALESCE(w.authenticated,FALSE),COALESCE(w.region,''),COALESCE(w.session_ciphertext,''),
		COALESCE(i.apple_id,''),COALESCE(i.session_ciphertext,''),
		COALESCE(n.apple_id,''),COALESCE(n.status,''),COALESCE(n.session_ciphertext,'')
		FROM accounts a
		LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
		LEFT JOIN apple_web_sessions w ON w.account_id=a.id
		LEFT JOIN apple_account_sessions i ON i.account_id=a.id
		LEFT JOIN apple_native_sessions n ON n.account_id=a.id
		WHERE a.id=ANY(?::bigint[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r FamilyMarketInput
		if err := rows.Scan(&r.Account.ID, &r.Account.Email, &r.Account.AppleLoginID, &r.Account.Enabled, &r.Account.MailboxType,
			&r.Web.AppleID, &r.Web.Authenticated, &r.Web.Region, &r.Web.Ciphertext, &r.Identity.AppleID, &r.Identity.Ciphertext,
			&r.Native.AppleID, &r.Native.Status, &r.Native.SessionCiphertext); err != nil {
			return nil, err
		}
		result[r.Account.ID] = r
	}
	return result, rows.Err()
}

type ChallengeAccount struct {
	Account domain.Account
	APS     AppleAPSDevice
}

func (s *Store) ChallengeAccounts(ctx context.Context, ids []int64) (map[int64]ChallengeAccount, error) {
	result := make(map[int64]ChallengeAccount, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	rows, err := s.queryContext(ctx, `SELECT a.id,a.name,a.email,a.apple_login_id,a.enabled,
		COALESCE(ams.updated_at,0),COALESCE(ap.revision,0),COALESCE(d.device_registered,FALSE),COALESCE(d.cert_not_after,0)
		FROM accounts a
		LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
		LEFT JOIN account_proxy_configs ap ON ap.account_id=a.id
		LEFT JOIN apple_aps_devices d ON d.account_id=a.id
		WHERE a.id=ANY(?::bigint[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r ChallengeAccount
		var expiry, revision int64
		if err := rows.Scan(&r.Account.ID, &r.Account.Name, &r.Account.Email, &r.Account.AppleLoginID, &r.Account.Enabled,
			&r.Account.MailboxConfigVersion, &revision, &r.APS.DeviceRegistered, &expiry); err != nil {
			return nil, err
		}
		r.Account.Proxy = &domain.AccountProxyConfig{Revision: revision}
		r.APS.CertNotAfter = timeFromTimestamp(expiry)
		result[r.Account.ID] = r
	}
	return result, rows.Err()
}

func (s *Store) FamilyMemberLinks(ctx context.Context, logins []string) (map[string]domain.FamilyMember, error) {
	result := make(map[string]domain.FamilyMember)
	if len(logins) == 0 {
		return result, nil
	}
	normalized := make([]string, 0, len(logins))
	seen := make(map[string]struct{}, len(logins))
	for _, raw := range logins {
		login := domain.NormalizeEmail(raw)
		if login == "" {
			continue
		}
		if _, exists := seen[login]; exists {
			continue
		}
		seen[login] = struct{}{}
		normalized = append(normalized, login)
	}
	if len(normalized) == 0 {
		return result, nil
	}
	rows, err := s.queryContext(ctx, `SELECT LOWER(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email)),
		MIN(a.id),MIN(a.account_role) FROM accounts a
		LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
		LEFT JOIN apple_native_sessions ans ON ans.account_id=a.id
		WHERE COALESCE(ams.mailbox_type,'icloud')='icloud'
		AND LOWER(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email))=ANY(?::text[])
		GROUP BY 1 HAVING COUNT(*)=1`, normalized)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var login string
		var member domain.FamilyMember
		if err := rows.Scan(&login, &member.LocalAccountID, &member.LocalRole); err != nil {
			return nil, err
		}
		member.LocalRole = domain.NormalizeAccountRole(member.LocalRole)
		result[login] = member
	}
	return result, rows.Err()
}

type FamilyOverviewCounts struct {
	TotalICloudAccounts int `json:"total_icloud_accounts"`
	NativeAuthenticated int `json:"native_authenticated"`
	InFamily            int `json:"in_family"`
	Organizers          int `json:"organizers"`
	SharedStorageActive int `json:"shared_storage_active"`
	StaleCount          int `json:"stale_count"`
}

func (s *Store) FamilyOverviewCounts(ctx context.Context, freshAfter time.Time) (FamilyOverviewCounts, error) {
	var counts FamilyOverviewCounts
	accountEnabledFilter := "a.enabled = TRUE AND "
	if familyOverviewIncludesDisabled(ctx) {
		accountEnabledFilter = ""
	}
	err := s.queryRowContext(ctx, `SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN ans.status='authenticated' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN afs.member THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN afs.organizer THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN afs.storage_enabled AND (afs.organizer OR (afs.member AND (COALESCE(afsp.storage_source,'')='family_shared' OR (COALESCE(afsp.storage_source,'')<>'personal_free' AND afs.storage_participating)))) THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN afs.account_id IS NOT NULL AND afs.checked_at < ?::bigint THEN 1 ELSE 0 END),0)
		FROM accounts a
		LEFT JOIN account_mailbox_settings ams ON ams.account_id = a.id
		LEFT JOIN apple_native_sessions ans ON ans.account_id = a.id
		LEFT JOIN apple_family_snapshots afs ON afs.account_id = a.id
		LEFT JOIN account_family_storage_preferences afsp ON afsp.account_id = a.id
		WHERE `+accountEnabledFilter+`COALESCE(ams.mailbox_type,'icloud') = 'icloud'`, timestamp(freshAfter)).Scan(
		&counts.TotalICloudAccounts, &counts.NativeAuthenticated, &counts.InFamily, &counts.Organizers, &counts.SharedStorageActive, &counts.StaleCount)
	return counts, err
}
