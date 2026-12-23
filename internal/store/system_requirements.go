package store

import (
	"context"

	"icloud-api/internal/domain"
)

type SystemRequirements struct {
	RuntimeAccounts int            `json:"runtime_accounts"`
	Capabilities    map[string]int `json:"capabilities"`
}

func (s *Store) SystemRequirements(ctx context.Context) (SystemRequirements, error) {
	result := SystemRequirements{Capabilities: map[string]int{}}
	rows, err := s.queryContext(ctx, `SELECT a.receive_mode,a.account_role FROM accounts a
		LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
		LEFT JOIN mail_receivers mr ON mr.id=a.receiver_id
		WHERE a.enabled=TRUE AND COALESCE(ams.mailbox_type,'icloud')='icloud'
		AND (a.receiver_id IS NULL OR (mr.owner_account_id=a.id AND mr.enabled=TRUE))`)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var mode, role string
		if err := rows.Scan(&mode, &role); err != nil {
			return result, err
		}
		mode = domain.NormalizeReceiveMode(mode)
		if mode != domain.ReceiveModeNone && mode != "" {
			result.Capabilities["mail_receiver"]++
		}
		switch mode {
		case domain.ReceiveModeNative:
			result.RuntimeAccounts++
			result.Capabilities["device_aps"]++
			result.Capabilities["gsa_native"]++
		case domain.ReceiveModeWebmail:
			result.Capabilities["icloud_web"]++
		}
	}
	return result, rows.Err()
}

func (s *Store) ExpireSystemChallenges(ctx context.Context) error {
	nowTime := s.now()
	now := deviceFirstMillis(nowTime)
	affectedAccounts, err := s.collectDistinctChallengeAccounts(ctx, ` WHERE status='pending' AND expires_at<=?`, now)
	if err != nil {
		return err
	}
	res, err := s.execContext(ctx, `UPDATE auth_challenges SET status='expired',resolved_at=? WHERE status='pending' AND expires_at<=?`, now, now)
	if err != nil {
		return err
	}
	if n, raErr := res.RowsAffected(); raErr == nil && n > 0 {
		for _, accID := range affectedAccounts {
			s.PublishOperationalEvent("auth_challenge", "info", accID, nowTime)
		}
		if len(affectedAccounts) == 0 {
			s.PublishOperationalEvent("auth_challenge", "info", 0, nowTime)
		}
	}
	return nil
}

// CleanupAccountAuthChallenges retains recent completed flows and every live challenge.
func (s *Store) CleanupAccountAuthChallenges(ctx context.Context, accountID int64) error {
	tx, err := s.beginDeviceFirstTx(ctx, accountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	expiredCount, err := s.cleanupAccountAuthChallengesTx(ctx, tx, accountID)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if expiredCount > 0 {
		s.PublishOperationalEvent("auth_challenge", "info", accountID, s.now())
	}
	return nil
}

// RequiredCapabilityStates excludes accounts whose current receive role does not use the capability.
func (s *Store) RequiredCapabilityStates(ctx context.Context) (map[string]map[string]int64, error) {
	rows, err := s.queryContext(ctx, `SELECT cs.capability,cs.status,COUNT(*) FROM capability_sessions cs
		JOIN accounts a ON a.id=cs.account_id LEFT JOIN account_mailbox_settings ams ON ams.account_id=a.id
		LEFT JOIN mail_receivers mr ON mr.id=a.receiver_id
		WHERE a.enabled=TRUE AND (a.receiver_id IS NULL OR (mr.owner_account_id=a.id AND mr.enabled=TRUE)) AND COALESCE(ams.mailbox_type,'icloud')='icloud'
		AND ((cs.capability IN ('device_aps','gsa_native') AND a.receive_mode='apple_native')
		OR (cs.capability='icloud_web' AND a.receive_mode='webmail')
		OR (cs.capability='mail_receiver' AND a.receive_mode<>'none')) GROUP BY cs.capability,cs.status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]map[string]int64{}
	for rows.Next() {
		var capability, status string
		var count int64
		if err := rows.Scan(&capability, &status, &count); err != nil {
			return nil, err
		}
		if result[capability] == nil {
			result[capability] = map[string]int64{}
		}
		result[capability][status] = count
	}
	return result, rows.Err()
}
