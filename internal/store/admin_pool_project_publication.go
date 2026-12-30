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
	UsedLeaseMode   string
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
	const chunkSize = 1000
	for start := 0; start < len(aliasIDs); start += chunkSize {
		chunk := aliasIDs[start:min(start+chunkSize, len(aliasIDs))]
		args := make([]any, 0, len(chunk)+2)
		args = append(args, clientID, clientID)
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := s.queryContext(ctx, `SELECT al.id,al.account_id,al.address,al.api_key_hash,al.credential_version,
			COALESCE(shared.binding_revision,0),
			COALESCE(used_lease.id,''),
			COALESCE(used_lease.lease_mode,'')
			FROM aliases al JOIN accounts a ON a.id=al.account_id
			LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id
			LEFT JOIN pool_project_aliases shared ON shared.client_id=? AND shared.alias_id=al.id
			LEFT JOIN LATERAL (
				SELECT used.id, used.lease_mode FROM pool_leases used
				WHERE used.client_id=? AND used.alias_id=al.id AND used.state='used'
				ORDER BY used.id LIMIT 1
			) used_lease ON TRUE
			WHERE al.id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")+`)
			AND a.enabled=TRUE AND al.enabled=TRUE AND al.credential_mode='v2'
			AND al.credential_version>0 AND al.credential_ciphertext<>''
			AND COALESCE(al.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING'
			AND COALESCE(ms.mailbox_type,'icloud')='icloud'
			AND NOT EXISTS (SELECT 1 FROM pool_leases retiring WHERE retiring.alias_id=al.id AND retiring.state='retiring')`, args...)
		if err != nil {
			return result, err
		}
		for rows.Next() {
			var item AdminPoolProjectAliasPublication
			if err := rows.Scan(&item.Alias.ID, &item.Alias.AccountID, &item.Alias.Address, &item.Alias.APIKeyHash,
				&item.Alias.CredentialVersion, &item.BindingRevision, &item.UsedLeaseID, &item.UsedLeaseMode); err != nil {
				rows.Close()
				return result, err
			}
			if item.BindingRevision == 0 && item.UsedLeaseID == "" {
				continue
			}
			item.Alias.Enabled = true
			item.Alias.CredentialMode = domain.AliasCredentialModeV2
			result.Aliases[item.Alias.ID] = item
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return result, err
		}
		rows.Close()
	}
	return result, nil
}
