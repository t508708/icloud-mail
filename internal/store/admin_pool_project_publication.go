package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"icloud-api/internal/domain"
)

type AdminPoolProjectAliasPublication struct {
	Alias           domain.Alias
	BindingRevision int64
	UsedLeaseID     string
}

type AdminPoolProjectPublication struct {
	TokenDigest   string
	ClientEnabled bool
	Aliases       map[int64]AdminPoolProjectAliasPublication
}

// ReadAdminPoolProjectPublication includes disabled clients so their saved
// mailboxes remain visible to administrators.
func (s *Store) ReadAdminPoolProjectPublication(ctx context.Context, clientID string, aliasIDs []int64) (AdminPoolProjectPublication, error) {
	result := AdminPoolProjectPublication{Aliases: make(map[int64]AdminPoolProjectAliasPublication)}
	if err := s.queryRowContext(ctx, `SELECT token_hash,enabled FROM pool_clients WHERE id=?`, clientID).Scan(&result.TokenDigest, &result.ClientEnabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return result, ErrNotFound
		}
		return result, err
	}
	if len(aliasIDs) == 0 {
		return result, nil
	}
	args := make([]any, 0, len(aliasIDs)+2)
	args = append(args, clientID, clientID)
	for _, id := range aliasIDs {
		args = append(args, id)
	}
	rows, err := s.queryContext(ctx, `SELECT al.id,al.account_id,al.address,al.api_key_hash,al.credential_version,
		COALESCE(shared.binding_revision,0),COALESCE((SELECT used.id FROM pool_leases used
		WHERE used.client_id=? AND used.alias_id=al.id AND used.state='used' ORDER BY used.id LIMIT 1),'')
		FROM aliases al JOIN accounts a ON a.id=al.account_id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id
		LEFT JOIN pool_project_aliases shared ON shared.client_id=? AND shared.alias_id=al.id
		WHERE al.id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(aliasIDs)), ",")+`)
		AND a.enabled=TRUE AND al.enabled=TRUE AND al.credential_mode='v2'
		AND al.credential_version>0 AND al.credential_ciphertext<>''
		AND COALESCE(al.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING'
		AND COALESCE(ms.mailbox_type,'icloud')='icloud'
		AND NOT EXISTS (SELECT 1 FROM pool_leases retiring WHERE retiring.alias_id=al.id AND retiring.state='retiring')`, args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var item AdminPoolProjectAliasPublication
		if err := rows.Scan(&item.Alias.ID, &item.Alias.AccountID, &item.Alias.Address, &item.Alias.APIKeyHash,
			&item.Alias.CredentialVersion, &item.BindingRevision, &item.UsedLeaseID); err != nil {
			return result, err
		}
		if item.BindingRevision == 0 && item.UsedLeaseID == "" {
			continue
		}
		item.Alias.Enabled = true
		item.Alias.CredentialMode = domain.AliasCredentialModeV2
		result.Aliases[item.Alias.ID] = item
	}
	return result, rows.Err()
}
