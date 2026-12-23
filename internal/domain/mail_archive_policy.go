package domain

import (
	"errors"
	"fmt"
	"time"
)

const SystemSettingKeyMailArchivePolicy = "mail_archive_policy"

var ErrInvalidMailArchivePolicy = errors.New("invalid mail archive policy")

const (
	DefaultMailArchiveKeepLatest      = 5
	DefaultMailArchiveBatchRetention  = 90
	DefaultMailArchiveUnattributedAge = 30
	MinMailArchiveDiskLimit           = 64 << 20
	MaxMailArchiveDiskLimit           = 1 << 40
)

// MailArchivePolicy is the effective policy used by maintenance. A zero disk
// limit disables capacity eviction; other zero values have their documented
// explicit meanings rather than being treated as missing configuration.
type MailArchivePolicy struct {
	AutoCleanupEnabled        bool      `json:"auto_cleanup_enabled"`
	DiskLimitBytes            int64     `json:"disk_limit_bytes"`
	DiskRetentionDays         int       `json:"disk_retention_days"`
	MetadataRetentionDays     int       `json:"metadata_retention_days"`
	KeepLatestPerAlias        int       `json:"keep_latest_per_alias"`
	ClearEvictedSearchBody    bool      `json:"clear_evicted_search_body"`
	BatchJobRetentionDays     int       `json:"batch_job_retention_days"`
	UnattributedRetentionDays int       `json:"unattributed_retention_days"`
	OrphanFileGCEnabled       bool      `json:"orphan_file_gc_enabled"`
	UpdatedAt                 time.Time `json:"updated_at"`
}

// MailArchivePolicyInput keeps omitted fields distinct from explicit false or
// zero values when a setting is first saved or partially updated.
type MailArchivePolicyInput struct {
	AutoCleanupEnabled        *bool  `json:"auto_cleanup_enabled"`
	DiskLimitBytes            *int64 `json:"disk_limit_bytes"`
	DiskRetentionDays         *int   `json:"disk_retention_days"`
	MetadataRetentionDays     *int   `json:"metadata_retention_days"`
	KeepLatestPerAlias        *int   `json:"keep_latest_per_alias"`
	ClearEvictedSearchBody    *bool  `json:"clear_evicted_search_body"`
	BatchJobRetentionDays     *int   `json:"batch_job_retention_days"`
	UnattributedRetentionDays *int   `json:"unattributed_retention_days"`
	OrphanFileGCEnabled       *bool  `json:"orphan_file_gc_enabled"`
}

func DefaultMailArchivePolicy(limit int64, retention int) MailArchivePolicy {
	if limit < 0 {
		limit = 0
	}
	if retention < 0 {
		retention = 0
	} else if retention > 3650 {
		retention = 3650
	}
	return MailArchivePolicy{
		AutoCleanupEnabled: true, DiskLimitBytes: limit, DiskRetentionDays: retention,
		KeepLatestPerAlias: DefaultMailArchiveKeepLatest, ClearEvictedSearchBody: true,
		BatchJobRetentionDays:     DefaultMailArchiveBatchRetention,
		UnattributedRetentionDays: DefaultMailArchiveUnattributedAge, OrphanFileGCEnabled: true,
	}
}

func (p MailArchivePolicy) Validate() error {
	if p.DiskLimitBytes != 0 && (p.DiskLimitBytes < MinMailArchiveDiskLimit || p.DiskLimitBytes > MaxMailArchiveDiskLimit) {
		return fmt.Errorf("%w: disk_limit_bytes must be 0 or between %d and %d", ErrInvalidMailArchivePolicy, MinMailArchiveDiskLimit, MaxMailArchiveDiskLimit)
	}
	if p.DiskRetentionDays < 0 || p.DiskRetentionDays > 3650 {
		return fmt.Errorf("%w: disk_retention_days must be between 0 and 3650", ErrInvalidMailArchivePolicy)
	}
	if p.MetadataRetentionDays != 0 && (p.MetadataRetentionDays < 7 || p.MetadataRetentionDays > 3650) {
		return fmt.Errorf("%w: metadata_retention_days must be 0 or between 7 and 3650", ErrInvalidMailArchivePolicy)
	}
	if p.KeepLatestPerAlias < 1 || p.KeepLatestPerAlias > 100 {
		return fmt.Errorf("%w: keep_latest_per_alias must be between 1 and 100", ErrInvalidMailArchivePolicy)
	}
	if p.BatchJobRetentionDays < 7 || p.BatchJobRetentionDays > 3650 {
		return fmt.Errorf("%w: batch_job_retention_days must be between 7 and 3650", ErrInvalidMailArchivePolicy)
	}
	if p.UnattributedRetentionDays < 7 || p.UnattributedRetentionDays > 3650 {
		return fmt.Errorf("%w: unattributed_retention_days must be between 7 and 3650", ErrInvalidMailArchivePolicy)
	}
	return nil
}

func (p MailArchivePolicy) Apply(input MailArchivePolicyInput) MailArchivePolicy {
	if input.AutoCleanupEnabled != nil {
		p.AutoCleanupEnabled = *input.AutoCleanupEnabled
	}
	if input.DiskLimitBytes != nil {
		p.DiskLimitBytes = *input.DiskLimitBytes
	}
	if input.DiskRetentionDays != nil {
		p.DiskRetentionDays = *input.DiskRetentionDays
	}
	if input.MetadataRetentionDays != nil {
		p.MetadataRetentionDays = *input.MetadataRetentionDays
	}
	if input.KeepLatestPerAlias != nil {
		p.KeepLatestPerAlias = *input.KeepLatestPerAlias
	}
	if input.ClearEvictedSearchBody != nil {
		p.ClearEvictedSearchBody = *input.ClearEvictedSearchBody
	}
	if input.BatchJobRetentionDays != nil {
		p.BatchJobRetentionDays = *input.BatchJobRetentionDays
	}
	if input.UnattributedRetentionDays != nil {
		p.UnattributedRetentionDays = *input.UnattributedRetentionDays
	}
	if input.OrphanFileGCEnabled != nil {
		p.OrphanFileGCEnabled = *input.OrphanFileGCEnabled
	}
	return p
}
