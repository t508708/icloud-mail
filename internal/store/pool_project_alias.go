package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"icloud-api/internal/domain"
)

// PoolProjectAlias records active shared mailbox usage by a project backed by
// the unified pool_leases(lease_mode='shared') ledger without rotating root
// alias credentials or interfering with other shared projects.
type PoolProjectAlias struct {
	LeaseID      string `json:"lease_id,omitempty"`
	AliasID      int64  `json:"alias_id"`
	AccountID    int64  `json:"account_id"`
	AccountEmail string `json:"account_email,omitempty"`
	Address      string `json:"address"`
	Source       string `json:"source"`
	APIKeyHash   []byte `json:"-"`
}

// ClaimPoolProjectResult describes one batch claim-and-export operation for a project.
type ClaimPoolProjectResult struct {
	Requested int                `json:"requested"`
	Added     int                `json:"added"`
	Linked    int                `json:"linked"`
	Available int                `json:"available"`
	Items     []PoolProjectAlias `json:"items"`
}

func (s *Store) lockEnabledSharedProjectForShareTx(ctx context.Context, tx *sql.Tx, clientID string) (string, error) {
	var (
		project string
		mode    string
		enabled bool
	)
	if err := s.txQueryRowContext(ctx, tx, `SELECT project,mode,enabled FROM pool_clients WHERE id=? AND deleted_at=0 FOR SHARE`, clientID).
		Scan(&project, &mode, &enabled); errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	} else if err != nil {
		return "", err
	}
	if !enabled {
		return "", ErrPoolClosed
	}
	if mode != PoolClientModeShared {
		return "", ErrPoolConflict
	}
	return project, nil
}

// LinkPoolProjectAccountAliases claims all unclaimed/shared-eligible iCloud
// aliases in one account for a shared project using the unified shared ledger.
func (s *Store) LinkPoolProjectAccountAliases(ctx context.Context, clientID string, accountID int64) (linked, added int, err error) {
	if clientID == "" || accountID <= 0 {
		return 0, 0, ErrPoolInput
	}
	res, err := s.ClaimPoolProjectAliases(ctx, clientID, accountID, 0)
	if err != nil {
		return 0, 0, err
	}
	return res.Linked, res.Added, nil
}

// ClaimPoolProjectAliases selects eligible aliases that have never been claimed
// by clientID, balances selection round-robin across accounts (preferring
// aliases with fewer active shared leases), records permanent shared leases on
// the unified pool_leases ledger, and returns the newly claimed batch for export.
// count == 0 claims all eligible.
func (s *Store) ClaimPoolProjectAliases(ctx context.Context, clientID string, accountID int64, count int) (ClaimPoolProjectResult, error) {
	out := ClaimPoolProjectResult{Requested: count, Items: []PoolProjectAlias{}}
	if clientID == "" || accountID < 0 || count < 0 {
		return out, ErrPoolInput
	}
	scopedCtx := WithScopedMailboxInvalidation(ctx)
	tx, err := s.poolTx(scopedCtx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()

	project, err := s.lockEnabledSharedProjectForShareTx(scopedCtx, tx, clientID)
	if err != nil {
		return out, err
	}
	if accountID > 0 {
		var accountEnabled bool
		var mailboxType string
		if err := s.txQueryRowContext(scopedCtx, tx, `SELECT a.enabled,COALESCE(ms.mailbox_type,'icloud')
			FROM accounts a LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id WHERE a.id=?`, accountID).
			Scan(&accountEnabled, &mailboxType); err != nil {
			return out, err
		}
		if !accountEnabled || domain.NormalizeMailboxType(mailboxType) != domain.MailboxTypeICloud {
			return out, ErrPoolConflict
		}
	}

	if err := s.txQueryRowContext(scopedCtx, tx, `SELECT COUNT(*)
		FROM aliases al
		JOIN accounts a ON a.id = al.account_id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id = a.id
		WHERE a.enabled = TRUE AND al.enabled = TRUE
		  AND al.credential_mode = 'v2' AND al.credential_version > 0 AND al.credential_ciphertext <> ''
		  AND COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'
		  AND COALESCE(ms.mailbox_type, 'icloud') = 'icloud'
		  AND al.pool_track IN ('unclaimed', 'shared')
		  AND NOT EXISTS (SELECT 1 FROM account_self_heal sh WHERE sh.account_id = a.id AND sh.state <> 'healthy')
		  AND (CAST(? AS BIGINT) = 0 OR al.account_id = ?)
		  AND `+poolUnconsumedAliasSQL+`
		  AND NOT EXISTS (SELECT 1 FROM pool_leases ret WHERE ret.alias_id = al.id AND ret.state = 'retiring')
		  AND NOT EXISTS (SELECT 1 FROM pool_leases own WHERE own.client_id = ? AND own.alias_id = al.id AND own.lease_mode = 'shared')`,
		accountID, accountID, clientID).Scan(&out.Available); err != nil {
		return out, err
	}

	now := s.now().UTC()
	nowTS := timestamp(now)
	if out.Available > 0 {
		candidates, err := s.selectSharedClaimCandidatesTx(scopedCtx, tx, clientID, accountID, 0, "", count)
		if err != nil {
			return out, err
		}
		if len(candidates) > 0 {
			claimed, _, err := s.lockAndTransitionSharedCandidatesTx(scopedCtx, tx, candidates, nowTS)
			if err != nil {
				return out, err
			}
			if len(claimed) > 0 {
				reqSuffix, err := poolID()
				if err != nil {
					return out, err
				}
				requestID := "adm_" + reqSuffix[:24]
				fpBytes, _ := json.Marshal(struct {
					Source    string `json:"source"`
					AccountID int64  `json:"account_id"`
					Count     int    `json:"count"`
				}{Source: "admin_shared_claim", AccountID: accountID, Count: count})
				leases, err := s.insertSharedPoolLeasesTx(scopedCtx, tx, clientID, project, requestID, string(fpBytes), claimed, now)
				if err != nil {
					return out, err
				}
				out.Added = len(leases)
				for i, c := range claimed {
					out.Items = append(out.Items, PoolProjectAlias{
						LeaseID:      leases[i].ID,
						AliasID:      c.aliasID,
						AccountID:    c.accountID,
						AccountEmail: c.accountEmail,
						Address:      c.address,
						Source:       "shared",
						APIKeyHash:   c.apiKeyHash,
					})
				}
			}
		}
	}

	if err := s.txQueryRowContext(scopedCtx, tx, `SELECT COUNT(DISTINCT l.alias_id)
		FROM pool_leases l
		JOIN aliases al ON al.id = l.alias_id
		JOIN accounts a ON a.id = al.account_id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id = a.id
		WHERE l.client_id = ? AND l.lease_mode = 'shared' AND l.state = 'used'
		  AND a.enabled = TRUE AND al.enabled = TRUE
		  AND al.credential_mode = 'v2' AND al.credential_version > 0 AND al.credential_ciphertext <> ''
		  AND COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'
		  AND COALESCE(ms.mailbox_type, 'icloud') = 'icloud'
		  AND (CAST(? AS BIGINT) = 0 OR al.account_id = ?)
		  AND NOT EXISTS (SELECT 1 FROM pool_leases retiring WHERE retiring.alias_id = al.id AND retiring.state = 'retiring')`,
		clientID, accountID, accountID).Scan(&out.Linked); err != nil {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, err
	}
	s.NotifyPoolMaintenance()
	return out, nil
}

// ListPoolProjectAliases lists active mailboxes currently held by clientID.
func (s *Store) ListPoolProjectAliases(ctx context.Context, clientID string, accountID int64, limit, offset int) (PoolPage[PoolProjectAlias], error) {
	page := PoolPage[PoolProjectAlias]{Items: []PoolProjectAlias{}}
	if clientID == "" || accountID < 0 || limit < 1 || limit > 1000 || offset < 0 || offset > 1000000 {
		return page, ErrPoolInput
	}
	var projectID string
	if err := s.queryRowContext(ctx, `SELECT id FROM pool_clients WHERE id=? AND deleted_at=0`, clientID).Scan(&projectID); errors.Is(err, sql.ErrNoRows) {
		return page, ErrNotFound
	} else if err != nil {
		return page, err
	}
	const where = ` FROM pool_leases l
		JOIN aliases al ON al.id = l.alias_id
		JOIN accounts a ON a.id = al.account_id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id = a.id
		WHERE l.client_id = ? AND l.state = 'used'
		  AND a.enabled = TRUE AND al.enabled = TRUE
		  AND al.credential_mode = 'v2' AND al.credential_version > 0 AND al.credential_ciphertext <> ''
		  AND COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'
		  AND COALESCE(ms.mailbox_type, 'icloud') = 'icloud'
		  AND (CAST(? AS BIGINT) = 0 OR a.id = ?)
		  AND NOT EXISTS (SELECT 1 FROM pool_leases retiring WHERE retiring.alias_id = al.id AND retiring.state = 'retiring')`
	args := []any{clientID, accountID, accountID}
	if err := s.queryRowContext(ctx, `SELECT COUNT(*)`+where, args...).Scan(&page.Total); err != nil {
		return page, err
	}
	rows, err := s.queryContext(ctx, `SELECT l.id, al.id, al.account_id, a.email, al.address,
		CASE WHEN l.lease_mode = 'exclusive' THEN 'claimed' ELSE 'shared' END, al.api_key_hash`+
		where+` ORDER BY `+listOrderBy(ctx, "pool/mailboxes", "al.account_id,al.id")+` LIMIT ? OFFSET ?`,
		append(args, limit, offset)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var alias PoolProjectAlias
		if err := rows.Scan(&alias.LeaseID, &alias.AliasID, &alias.AccountID, &alias.AccountEmail, &alias.Address, &alias.Source, &alias.APIKeyHash); err != nil {
			return page, err
		}
		page.Items = append(page.Items, alias)
	}
	return page, rows.Err()
}

// UnlinkPoolProjectAlias actively releases a shared project's hold on aliasID.
// The lease transitions to 'released' (keeping alias_id so the project cannot
// re-claim the same mailbox), root alias credentials are untouched, and other
// projects sharing this mailbox continue uninterrupted.
func (s *Store) UnlinkPoolProjectAlias(ctx context.Context, clientID string, aliasID int64) error {
	if clientID == "" || aliasID <= 0 {
		return ErrPoolInput
	}
	scopedCtx := WithScopedMailboxInvalidation(ctx)
	tx, err := s.poolTx(scopedCtx)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	nowTS := timestamp(s.now())
	var releasedLeaseID string
	err = s.txQueryRowContext(scopedCtx, tx, `UPDATE pool_leases
		SET state='released', updated_at=?
		WHERE client_id=? AND alias_id=? AND lease_mode='shared' AND state IN ('used','leased')
		RETURNING id`, nowTS, clientID, aliasID).Scan(&releasedLeaseID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	delRes, delErr := s.txExecContext(scopedCtx, tx, `DELETE FROM pool_project_aliases WHERE client_id=? AND alias_id=?`, clientID, aliasID)
	if delErr != nil {
		return delErr
	}
	delCount, _ := delRes.RowsAffected()
	if releasedLeaseID == "" && delCount == 0 {
		return ErrNotFound
	}
	if releasedLeaseID != "" {
		s.InvalidatePoolLeaseScope(releasedLeaseID, aliasID)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if releasedLeaseID != "" {
		s.InvalidatePoolLeaseScope(releasedLeaseID, aliasID)
	}
	s.NotifyPoolMaintenance()
	return nil
}

func (s *Store) poolAliasHasOtherProjectUsers(ctx context.Context, aliasID int64, clientID string) (bool, error) {
	var exists bool
	err := s.queryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pool_project_aliases WHERE alias_id=? AND client_id<>?)
		OR EXISTS(SELECT 1 FROM pool_leases WHERE alias_id=? AND lease_mode='shared' AND client_id<>? AND state IN ('used','leased'))`,
		aliasID, clientID, aliasID, clientID).Scan(&exists)
	return exists, err
}

func (s *Store) poolAliasHasOtherProjectUsersTx(ctx context.Context, tx *sql.Tx, aliasID int64, clientID string) (bool, error) {
	var exists bool
	err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM pool_project_aliases WHERE alias_id=? AND client_id<>?)
		OR EXISTS(SELECT 1 FROM pool_leases WHERE alias_id=? AND lease_mode='shared' AND client_id<>? AND state IN ('used','leased'))`,
		aliasID, clientID, aliasID, clientID).Scan(&exists)
	return exists, err
}
