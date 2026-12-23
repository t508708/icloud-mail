package domain

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestMailArchivePolicyDefaultAndClamp(t *testing.T) {
	p := DefaultMailArchivePolicy(512<<20, 30)
	if !p.AutoCleanupEnabled || p.DiskLimitBytes != 512<<20 || p.DiskRetentionDays != 30 ||
		p.MetadataRetentionDays != 0 || p.KeepLatestPerAlias != DefaultMailArchiveKeepLatest ||
		!p.ClearEvictedSearchBody || p.BatchJobRetentionDays != DefaultMailArchiveBatchRetention ||
		p.UnattributedRetentionDays != DefaultMailArchiveUnattributedAge || !p.OrphanFileGCEnabled {
		t.Fatalf("unexpected default policy: %+v", p)
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("default policy must validate: %v", err)
	}

	clampedNeg := DefaultMailArchivePolicy(-100, -5)
	if clampedNeg.DiskLimitBytes != 0 || clampedNeg.DiskRetentionDays != 0 {
		t.Fatalf("expected negative defaults to clamp to 0, got %+v", clampedNeg)
	}
	clampedHigh := DefaultMailArchivePolicy(MinMailArchiveDiskLimit, 9999)
	if clampedHigh.DiskRetentionDays != 3650 {
		t.Fatalf("expected retention > 3650 to clamp to 3650, got %d", clampedHigh.DiskRetentionDays)
	}
}

func TestMailArchivePolicyApplyExplicitZeroAndFalse(t *testing.T) {
	base := DefaultMailArchivePolicy(256<<20, 45)
	base.MetadataRetentionDays = 180
	base.KeepLatestPerAlias = 12
	base.BatchJobRetentionDays = 120
	base.UnattributedRetentionDays = 60

	raw := `{
		"auto_cleanup_enabled": false,
		"disk_limit_bytes": 0,
		"disk_retention_days": 0,
		"metadata_retention_days": 0,
		"clear_evicted_search_body": false,
		"orphan_file_gc_enabled": false
	}`
	var input MailArchivePolicyInput
	if err := json.Unmarshal([]byte(raw), &input); err != nil {
		t.Fatalf("unmarshal input: %v", err)
	}

	got := base.Apply(input)
	if got.AutoCleanupEnabled {
		t.Fatalf("explicit false must override AutoCleanupEnabled")
	}
	if got.DiskLimitBytes != 0 {
		t.Fatalf("explicit 0 must override DiskLimitBytes, got %d", got.DiskLimitBytes)
	}
	if got.DiskRetentionDays != 0 {
		t.Fatalf("explicit 0 must override DiskRetentionDays, got %d", got.DiskRetentionDays)
	}
	if got.MetadataRetentionDays != 0 {
		t.Fatalf("explicit 0 must override MetadataRetentionDays, got %d", got.MetadataRetentionDays)
	}
	if got.ClearEvictedSearchBody {
		t.Fatalf("explicit false must override ClearEvictedSearchBody")
	}
	if got.OrphanFileGCEnabled {
		t.Fatalf("explicit false must override OrphanFileGCEnabled")
	}
	// Omitted fields must keep their previous values.
	if got.KeepLatestPerAlias != 12 || got.BatchJobRetentionDays != 120 || got.UnattributedRetentionDays != 60 {
		t.Fatalf("omitted fields should remain unchanged, got %+v", got)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("applied policy must validate: %v", err)
	}
}

func TestMailArchivePolicyValidateBounds(t *testing.T) {
	validBase := DefaultMailArchivePolicy(MinMailArchiveDiskLimit, 30)
	validCases := []struct {
		name   string
		mutate func(*MailArchivePolicy)
	}{
		{"disk_limit_zero", func(p *MailArchivePolicy) { p.DiskLimitBytes = 0 }},
		{"disk_limit_min", func(p *MailArchivePolicy) { p.DiskLimitBytes = MinMailArchiveDiskLimit }},
		{"disk_limit_max", func(p *MailArchivePolicy) { p.DiskLimitBytes = MaxMailArchiveDiskLimit }},
		{"disk_retention_zero", func(p *MailArchivePolicy) { p.DiskRetentionDays = 0 }},
		{"disk_retention_max", func(p *MailArchivePolicy) { p.DiskRetentionDays = 3650 }},
		{"metadata_retention_zero", func(p *MailArchivePolicy) { p.MetadataRetentionDays = 0 }},
		{"metadata_retention_min", func(p *MailArchivePolicy) { p.MetadataRetentionDays = 7 }},
		{"metadata_retention_max", func(p *MailArchivePolicy) { p.MetadataRetentionDays = 3650 }},
		{"keep_latest_min", func(p *MailArchivePolicy) { p.KeepLatestPerAlias = 1 }},
		{"keep_latest_max", func(p *MailArchivePolicy) { p.KeepLatestPerAlias = 100 }},
		{"batch_job_min", func(p *MailArchivePolicy) { p.BatchJobRetentionDays = 7 }},
		{"batch_job_max", func(p *MailArchivePolicy) { p.BatchJobRetentionDays = 3650 }},
		{"unattributed_min", func(p *MailArchivePolicy) { p.UnattributedRetentionDays = 7 }},
		{"unattributed_max", func(p *MailArchivePolicy) { p.UnattributedRetentionDays = 3650 }},
	}
	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			p := validBase
			tc.mutate(&p)
			if err := p.Validate(); err != nil {
				t.Fatalf("expected valid policy for %s, got %v", tc.name, err)
			}
		})
	}

	invalidCases := []struct {
		name   string
		mutate func(*MailArchivePolicy)
	}{
		{"disk_limit_negative", func(p *MailArchivePolicy) { p.DiskLimitBytes = -1 }},
		{"disk_limit_below_min", func(p *MailArchivePolicy) { p.DiskLimitBytes = MinMailArchiveDiskLimit - 1 }},
		{"disk_limit_above_max", func(p *MailArchivePolicy) { p.DiskLimitBytes = MaxMailArchiveDiskLimit + 1 }},
		{"disk_retention_negative", func(p *MailArchivePolicy) { p.DiskRetentionDays = -1 }},
		{"disk_retention_above_max", func(p *MailArchivePolicy) { p.DiskRetentionDays = 3651 }},
		{"metadata_retention_negative", func(p *MailArchivePolicy) { p.MetadataRetentionDays = -1 }},
		{"metadata_retention_below_min", func(p *MailArchivePolicy) { p.MetadataRetentionDays = 6 }},
		{"metadata_retention_above_max", func(p *MailArchivePolicy) { p.MetadataRetentionDays = 3651 }},
		{"keep_latest_zero", func(p *MailArchivePolicy) { p.KeepLatestPerAlias = 0 }},
		{"keep_latest_above_max", func(p *MailArchivePolicy) { p.KeepLatestPerAlias = 101 }},
		{"batch_job_below_min", func(p *MailArchivePolicy) { p.BatchJobRetentionDays = 6 }},
		{"batch_job_above_max", func(p *MailArchivePolicy) { p.BatchJobRetentionDays = 3651 }},
		{"unattributed_below_min", func(p *MailArchivePolicy) { p.UnattributedRetentionDays = 6 }},
		{"unattributed_above_max", func(p *MailArchivePolicy) { p.UnattributedRetentionDays = 3651 }},
	}
	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			p := validBase
			tc.mutate(&p)
			err := p.Validate()
			if err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
			if !errors.Is(err, ErrInvalidMailArchivePolicy) {
				t.Fatalf("expected ErrInvalidMailArchivePolicy for %s, got %v", tc.name, err)
			}
		})
	}
}
