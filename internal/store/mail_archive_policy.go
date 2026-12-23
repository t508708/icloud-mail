package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"icloud-api/internal/domain"
)

type persistedMailArchivePolicy struct {
	domain.MailArchivePolicyInput
	UpdatedAt *int64 `json:"updated_at,omitempty"`
}

func (s *Store) LoadMailArchivePolicy(ctx context.Context, fallback domain.MailArchivePolicy) (domain.MailArchivePolicy, error) {
	s.mailArchivePolicyMu.Lock()
	defer s.mailArchivePolicyMu.Unlock()
	return s.loadMailArchivePolicyLocked(ctx, fallback)
}

func (s *Store) readMailArchivePolicyLocked(ctx context.Context, fallback domain.MailArchivePolicy) (domain.MailArchivePolicy, error) {
	prev := s.mailArchivePolicySnapshot()
	var raw string
	err := s.queryRowContext(ctx, `SELECT value_json FROM system_settings WHERE setting_key = ?`, domain.SystemSettingKeyMailArchivePolicy).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		if fallback.UpdatedAt.IsZero() {
			if !prev.UpdatedAt.IsZero() {
				fallback.UpdatedAt = prev.UpdatedAt
			} else {
				fallback.UpdatedAt = s.now().UTC()
			}
		}
		return fallback, nil
	}
	if err != nil {
		return fallback, err
	}
	var stored persistedMailArchivePolicy
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return fallback, err
	}
	policy := fallback.Apply(stored.MailArchivePolicyInput)
	if err := policy.Validate(); err != nil {
		return fallback, err
	}
	if stored.UpdatedAt != nil && *stored.UpdatedAt != 0 {
		policy.UpdatedAt = timeFromTimestamp(*stored.UpdatedAt)
	} else if !prev.UpdatedAt.IsZero() {
		policy.UpdatedAt = prev.UpdatedAt
	} else {
		policy.UpdatedAt = s.now().UTC()
	}
	return policy, nil
}

func (s *Store) loadMailArchivePolicyLocked(ctx context.Context, fallback domain.MailArchivePolicy) (domain.MailArchivePolicy, error) {
	s.setMailArchiveDefaults(fallback)
	prev := s.mailArchivePolicySnapshot()
	policy, err := s.readMailArchivePolicyLocked(ctx, fallback)
	if err != nil {
		return policy, err
	}
	s.applyLoadedMailArchivePolicy(prev, policy)
	return policy, nil
}

func (s *Store) applyLoadedMailArchivePolicy(prev, next domain.MailArchivePolicy) {
	s.setMailArchivePolicy(next)
	if prev.DiskLimitBytes != next.DiskLimitBytes || prev.DiskRetentionDays != next.DiskRetentionDays {
		s.InvalidateArchiveGovernance()
	}
}

func (s *Store) GetMailArchivePolicy(ctx context.Context) (domain.MailArchivePolicy, error) {
	if s == nil || s.db == nil {
		return s.mailArchivePolicySnapshot(), nil
	}
	s.mailArchivePolicyMu.Lock()
	defer s.mailArchivePolicyMu.Unlock()
	return s.loadMailArchivePolicyLocked(ctx, s.mailArchiveDefaultSnapshot())
}

func (s *Store) SaveMailArchivePolicy(ctx context.Context, input domain.MailArchivePolicyInput, adminID int64) (domain.MailArchivePolicy, error) {
	s.mailArchivePolicyMu.Lock()
	defer s.mailArchivePolicyMu.Unlock()
	var (
		current domain.MailArchivePolicy
		err     error
	)
	if s.db == nil {
		current = s.mailArchivePolicySnapshot()
	} else {
		current, err = s.readMailArchivePolicyLocked(ctx, s.mailArchiveDefaultSnapshot())
		if err != nil {
			return current, err
		}
	}
	policy := current.Apply(input)
	if err := policy.Validate(); err != nil {
		return policy, err
	}
	policy.UpdatedAt = s.now().UTC()
	updatedTS := timestamp(policy.UpdatedAt)
	stored := persistedMailArchivePolicy{MailArchivePolicyInput: domain.MailArchivePolicyInput{
		AutoCleanupEnabled:        &policy.AutoCleanupEnabled,
		DiskLimitBytes:            &policy.DiskLimitBytes,
		DiskRetentionDays:         &policy.DiskRetentionDays,
		MetadataRetentionDays:     &policy.MetadataRetentionDays,
		KeepLatestPerAlias:        &policy.KeepLatestPerAlias,
		ClearEvictedSearchBody:    &policy.ClearEvictedSearchBody,
		BatchJobRetentionDays:     &policy.BatchJobRetentionDays,
		UnattributedRetentionDays: &policy.UnattributedRetentionDays,
		OrphanFileGCEnabled:       &policy.OrphanFileGCEnabled,
	}, UpdatedAt: &updatedTS}
	raw, err := json.Marshal(stored)
	if err != nil {
		return policy, err
	}
	if _, err := s.execContext(ctx, `INSERT INTO system_settings(setting_key,value_json,updated_by,updated_at)
		VALUES(?,?,?,?) ON CONFLICT(setting_key) DO UPDATE SET value_json=excluded.value_json,
		updated_by=excluded.updated_by,updated_at=excluded.updated_at`,
		domain.SystemSettingKeyMailArchivePolicy, string(raw), adminID, policy.UpdatedAt); err != nil {
		return policy, err
	}
	s.setMailArchivePolicy(policy)
	s.InvalidateArchiveGovernance()
	return policy, nil
}

func (s *Store) SetMailArchiveRetentionDays(days int) {
	days = max(days, 0)
	if days > 3650 {
		days = 3650
	}
	s.mailArchivePolicyMu.Lock()
	defer s.mailArchivePolicyMu.Unlock()
	defaults := s.mailArchiveDefaultSnapshot()
	defaults.DiskRetentionDays = days
	s.setMailArchiveDefaults(defaults)
	policy := s.mailArchivePolicySnapshot()
	policy.DiskRetentionDays = days
	s.setMailArchivePolicy(policy)
	s.InvalidateArchiveGovernance()
}
