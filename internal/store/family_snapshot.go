package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"icloud-api/internal/domain"
)

const (
	FamilyStorageSourceShared   = "family_shared"
	FamilyStorageSourcePersonal = "personal_free"
)

func (s *Store) migrateFamilyStorageSource(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS account_family_storage_preferences (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		storage_source TEXT NOT NULL DEFAULT 'personal_free' CHECK(storage_source IN ('family_shared','personal_free')),
		updated_at BIGINT NOT NULL
	)`)
	return err
}

func validFamilyStorageSource(source string) bool {
	return source == FamilyStorageSourceShared || source == FamilyStorageSourcePersonal
}

func (s *Store) GetFamilyStorageSource(ctx context.Context, accountID int64) (string, error) {
	var source string
	err := s.queryRowContext(ctx, `SELECT storage_source FROM account_family_storage_preferences WHERE account_id=?`, accountID).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return source, err
}

func (s *Store) SetFamilyStorageSource(ctx context.Context, accountID int64, source string) error {
	if accountID < 1 || !validFamilyStorageSource(source) {
		return fmt.Errorf("invalid family storage source")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = s.lockAccountVersionForUpdate(ctx, tx, accountID); err != nil {
		return err
	}
	if _, err = s.txExecContext(ctx, tx, `INSERT INTO account_family_storage_preferences(account_id,storage_source,updated_at)
		VALUES(?,?,?) ON CONFLICT(account_id) DO UPDATE SET storage_source=excluded.storage_source,updated_at=excluded.updated_at`,
		accountID, source, timestamp(s.now())); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) migrateFamilySnapshotMembers(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `ALTER TABLE apple_family_snapshots ADD COLUMN IF NOT EXISTS members_json TEXT NOT NULL DEFAULT '[]'`)
	return err
}

func decodeFamilyMembers(data string, snapshot *domain.FamilySnapshot) error {
	if len(data) >= 4096 {
		return errors.New("family member summary is too large")
	}
	if err := json.Unmarshal([]byte(data), &snapshot.Members); err != nil {
		return err
	}
	snapshot.Members = domain.NormalizeFamilyMembers(snapshot.Members)
	return nil
}

func (s *Store) SaveFamilySnapshotForGeneration(ctx context.Context, snapshot domain.FamilySnapshot, appleID string, generation int64) error {
	if appleID == "" || generation < 0 {
		return errors.New("family snapshot identity and generation are required")
	}
	return s.saveFamilySnapshot(ctx, snapshot, appleID, generation)
}

// ResolveFamilyMembers links only an unambiguous local login identity.
func (s *Store) ResolveFamilyMembers(ctx context.Context, members []domain.FamilyMember) ([]domain.FamilyMember, error) {
	members = domain.NormalizeFamilyMembers(members)
	if len(members) == 0 {
		return members, nil
	}
	marks := make([]string, 0, len(members))
	args := make([]any, 0, len(members))
	for i := range members {
		members[i].LocalAccountID, members[i].LocalRole = 0, ""
		marks, args = append(marks, "?"), append(args, members[i].AppleID)
	}
	rows, err := s.queryContext(ctx, `SELECT a.id,LOWER(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email)),a.account_role FROM accounts a
		LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
		LEFT JOIN apple_native_sessions ans ON ans.account_id=a.id
		WHERE COALESCE(ams.mailbox_type,'icloud')='icloud'
		AND LOWER(COALESCE(NULLIF(a.apple_login_id,''),NULLIF(ans.apple_id,''),a.email)) IN (`+strings.Join(marks, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	local := map[string]domain.FamilyMember{}
	counts := map[string]int{}
	for rows.Next() {
		var id int64
		var login, role string
		if err := rows.Scan(&id, &login, &role); err != nil {
			return nil, err
		}
		counts[login]++
		local[login] = domain.FamilyMember{LocalAccountID: id, LocalRole: domain.NormalizeAccountRole(role)}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range members {
		if match, ok := local[members[i].AppleID]; ok && counts[members[i].AppleID] == 1 {
			members[i].LocalAccountID, members[i].LocalRole = match.LocalAccountID, match.LocalRole
		}
	}
	return domain.NormalizeFamilyMembers(members), nil
}

func (s *Store) InvalidateFamilyRelatedState(ctx context.Context, accountIDs ...int64) error {
	if len(accountIDs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.invalidateFamilyRelatedStateTx(ctx, tx, accountIDs...); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) invalidateFamilyRelatedStateTx(ctx context.Context, tx *sql.Tx, accountIDs ...int64) error {
	accountIDs = append([]int64(nil), accountIDs...)
	sort.Slice(accountIDs, func(i, j int) bool { return accountIDs[i] < accountIDs[j] })
	seen := map[int64]bool{}
	var locked []int64
	for _, id := range accountIDs {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		if err := s.lockAccountForUpdate(ctx, tx, id); errors.Is(err, ErrNotFound) {
			continue
		} else if err != nil {
			return err
		}
		locked = append(locked, id)
	}
	for _, id := range locked {
		if _, err := s.txExecContext(ctx, tx, `INSERT INTO apple_plus_snapshots(account_id,apple_id,proxy_revision,native_version,store_version,snapshot_json,observed_at,generation)
			SELECT id,'',0,'','','',0,1 FROM accounts WHERE id=?
			ON CONFLICT(account_id) DO UPDATE SET apple_id='',proxy_revision=0,native_version='',store_version='',snapshot_json='',observed_at=0,generation=apple_plus_snapshots.generation+1`, id); err != nil {
			return err
		}
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM capability_sessions WHERE account_id=? AND capability IN ('family','icloud_plus')`, id); err != nil {
			return err
		}
	}
	return nil
}

// Purchase outcomes lock the current local roster in account order before
// changing the ledger, so organizer and member refreshes retire together.
func (s *Store) beginFamilyPurchaseTx(ctx context.Context, accountID int64) (*sql.Tx, []int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	fail := func(err error) (*sql.Tx, []int64, error) {
		_ = tx.Rollback()
		return nil, nil, err
	}
	ids, err := s.familyPurchaseAccountIDsTx(ctx, tx, accountID)
	if err != nil {
		return fail(err)
	}
	for _, id := range ids {
		if err := s.lockAccountForUpdate(ctx, tx, id); err != nil {
			return fail(err)
		}
	}
	current, err := s.familyPurchaseAccountIDsTx(ctx, tx, accountID)
	if err != nil {
		return fail(err)
	}
	if len(ids) != len(current) {
		return fail(ErrNativeAccountChanged)
	}
	for i := range ids {
		if ids[i] != current[i] {
			return fail(ErrNativeAccountChanged)
		}
	}
	return tx, ids, nil
}

func (s *Store) familyPurchaseAccountIDsTx(ctx context.Context, tx *sql.Tx, accountID int64) ([]int64, error) {
	ids := []int64{accountID}
	var roster string
	err := s.txQueryRowContext(ctx, tx, `SELECT members_json FROM apple_family_snapshots WHERE account_id=?`, accountID).Scan(&roster)
	if errors.Is(err, sql.ErrNoRows) {
		return ids, nil
	}
	if err != nil {
		return nil, err
	}
	var snapshot domain.FamilySnapshot
	if err := decodeFamilyMembers(roster, &snapshot); err != nil {
		return nil, err
	}
	if len(snapshot.Members) == 0 {
		return ids, nil
	}
	marks := make([]string, 0, len(snapshot.Members))
	args := make([]any, 0, len(snapshot.Members))
	for _, member := range snapshot.Members {
		marks, args = append(marks, "?"), append(args, member.AppleID)
	}
	rows, err := s.txQueryContext(ctx, tx, `SELECT a.id,LOWER(COALESCE(NULLIF(a.apple_login_id,''),a.email)) FROM accounts a
		LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id WHERE COALESCE(ams.mailbox_type,'icloud')='icloud'
		AND LOWER(COALESCE(NULLIF(a.apple_login_id,''),a.email)) IN (`+strings.Join(marks, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byLogin := map[string]int64{}
	counts := map[string]int{}
	for rows.Next() {
		var id int64
		var login string
		if err := rows.Scan(&id, &login); err != nil {
			return nil, err
		}
		byLogin[login], counts[login] = id, counts[login]+1
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for login, id := range byLogin {
		if id != accountID && counts[login] == 1 {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, nil
}
