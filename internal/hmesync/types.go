package hmesync

import (
	"context"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

const (
	StatusLoginRequired        = "login_required"
	StatusVerificationRequired = "verification_required"
	StatusAuthenticated        = "authenticated"
	StatusExpired              = "expired"

	RegionGlobal = "global"
	RegionChina  = "cn"
)

// Repository is the persistence surface needed by the Apple directory sync.
// Apple credentials and verification codes are deliberately absent.
type Repository interface {
	GetAccount(context.Context, int64) (domain.Account, error)
	GetAppleWebSession(context.Context, int64) (domain.AppleWebSession, error)
	UpsertAppleWebSession(context.Context, domain.AppleWebSession) (domain.AppleWebSession, error)
	DeleteAppleWebSession(context.Context, int64) error
	ImportAliases(context.Context, int64, []domain.AliasImportCandidate) (domain.AliasImportResult, error)
}

// CredentialImportRepository is an optional richer import surface used when
// callers need the newly issued raw API keys in the sync response.
type CredentialImportRepository interface {
	ImportAliasesWithCredentials(context.Context, int64, []domain.AliasImportCandidate) (domain.AliasImportResult, []domain.AliasImportCredential, error)
}

// AutoCreateRepository is the original automatic-creation persistence
// contract. Keep this interface source-compatible for existing embedders.
type AutoCreateRepository interface {
	Repository
	CountEnabledAliasesByAccount(context.Context, int64) (int, error)
	CreateAliasWithPendingAPIKey(context.Context, domain.AppleWebSession, domain.Alias, string) (domain.Alias, domain.AppleWebSession, error)
	GetPendingAutoAliasConfirmation(context.Context, int64) (domain.PendingAliasAPIKey, error)
	ConfirmPendingAutoAlias(context.Context, domain.AppleWebSession, int64) (domain.Alias, domain.AppleWebSession, error)
}

// StalePendingAutoAliasRepository lets the creation flow discard a candidate
// which Apple's complete, current directory has omitted beyond the bounded
// confirmation window. The candidate never became an assignable mailbox.
type StalePendingAutoAliasRepository interface {
	DiscardStalePendingAutoAlias(context.Context, int64, int64, time.Time) error
}

// ModernAutoCreateRepository is the transitional richer shape used by older
// PR2 adapters. The service accepts both shapes so changing an adapter does not
// turn automatic creation into a runtime-unavailable operation.
type ModernAutoCreateRepository interface {
	Repository
	CountEnabledAliasesByAccount(context.Context, int64) (int, error)
	CreateAutoAliasCandidate(context.Context, domain.AppleWebSession, domain.Alias) (domain.Alias, domain.AppleWebSession, error)
	GetPendingAutoAliasConfirmation(context.Context, int64) (domain.Alias, error)
	ConfirmPendingAutoAlias(context.Context, domain.AppleWebSession, int64) (domain.Alias, domain.AppleWebSession, error)
}

// AliasDeletionRepository is the additional persistence surface used by
// synchronized Apple and local alias deletion.
type AliasDeletionRepository interface {
	GetAlias(context.Context, int64) (domain.Alias, error)
	DeleteAlias(context.Context, int64) error
}

// AliasDeletionOutcome records one item in a batch deletion. Err is kept as a
// typed error for the management API to classify without exposing upstream
// details to the caller.
type AliasDeletionOutcome struct {
	AliasID int64
	Err     error
}

// AliasDeletionFinalizer atomically publishes an Apple-confirmed deletion.
// The default finalizer removes the local alias. Callers that have coupled
// state, such as a mailbox-pool retirement, may install their own finalizer.
// It must be short and must not make another Apple request.
type AliasDeletionFinalizer func(context.Context, int64) error

type SessionCipher interface {
	EncryptAppleSession(string) (string, error)
	DecryptAppleSession(string) (string, error)
}

// AccountBoundSessionCipher binds session ciphertext to its current login owner
// and channel. A binding failure must never retry through the legacy cipher.
type AccountBoundSessionCipher interface {
	EncryptAppleSessionForAccount(int64, string, string, string) (string, error)
	DecryptAppleSessionForAccount(int64, string, string, string) (string, error)
}

type PendingAPIKeyCipher interface {
	EncryptPendingAliasAPIKey(string) (string, error)
}

type HMEIntentAPIKeyCipher interface {
	EncryptHMEIntentAPIKey(int64, string) (string, error)
}

type AppleClient interface {
	SignIn(context.Context, string, string, apple.Region, *apple.Session) (apple.Session, bool, error)
	VerifyCode(context.Context, apple.Session, string) (apple.Session, error)
	Validate(context.Context, apple.Session) (apple.Session, error)
	ListAliases(context.Context, apple.Session) (apple.ListResult, apple.Session, error)
}

type AutoAliasClient interface {
	CreateAlias(context.Context, apple.Session, string, string) (apple.Alias, apple.Session, error)
}

// ForwardingTargetUpdater is optional so existing AppleClient implementations
// can still create aliases when Apple already exposes selectedForwardTo.
type ForwardingTargetUpdater interface {
	UpdateForwardTo(context.Context, apple.Session, string) (apple.Session, error)
}

// AliasDeletionClient exposes Apple's two-step permanent deletion flow.
// Active aliases must be deactivated before they can be deleted.
type AliasDeletionClient interface {
	DeactivateAlias(context.Context, apple.Session, string) (apple.Session, error)
	DeleteAlias(context.Context, apple.Session, string) (apple.Session, error)
}

// AccountLocker is shared with IMAP synchronization. Interactive Apple flows
// do their network work before acquiring this publication lock.
type AccountLocker interface {
	WithAccountLock(context.Context, int64, func() error) error
}

// AccountLockAcquirer is an optional stronger boundary used by operations that
// have an irreversible remote side effect followed by local publication. The
// production sync manager implements it; keeping it separate preserves source
// compatibility for embedders that only provide AccountLocker.
type AccountLockAcquirer interface {
	AcquireAccountLock(context.Context, int64) (func(), error)
}

type SessionInfo struct {
	Status          string
	AppleID         string
	Region          string
	AuthenticatedAt *time.Time
	ExpiresAt       *time.Time
	Health          string
	LastRefreshedAt *time.Time
	NextRefreshAt   *time.Time
	NextRetryAt     *time.Time
	RefreshFailures int
}

type AuthResult struct {
	Status       string
	ChallengeID  string
	Session      SessionInfo
	Verification *WebVerificationInfo
}

// WebVerificationInfo exposes only public delivery metadata. Web trusted-device
// flows use "device"; the coordinator also accepts the "trusted_device" alias.
type WebVerificationInfo struct {
	Method             string                 `json:"method"`
	Sent               bool                   `json:"sent"`
	PhoneID            int64                  `json:"phone_id"`
	SelectedPhoneID    int64                  `json:"selected_phone_id"`
	Phones             []WebVerificationPhone `json:"phones"`
	TrustedPhones      []WebVerificationPhone `json:"trusted_phones"`
	LocalCodeEligible  bool                   `json:"local_code_eligible"`
	RequestAfter       *time.Time             `json:"request_after"`
	DiscoveryStatus    int                    `json:"discovery_status,omitempty"`
	DeliveryStatus     int                    `json:"delivery_status,omitempty"`
	DeliveryWarning    string                 `json:"delivery_warning,omitempty"`
	OptionsSource      string                 `json:"options_source,omitempty"`
	PhoneListPresent   bool                   `json:"phone_list_present"`
	RawPhoneCount      int                    `json:"raw_phone_count"`
	InvalidPhoneCount  int                    `json:"invalid_phone_count"`
	SMSHidden          bool                   `json:"sms_hidden"`
	AutomaticSMS       bool                   `json:"automatic_sms"`
	TrustedDeviceCount int                    `json:"trusted_device_count"`
	NoTrustedDevices   bool                   `json:"no_trusted_devices"`
	TrustedDeviceNames []string               `json:"trusted_device_names"`
	VerificationOwner  string                 `json:"verification_owner"`
}

type WebVerificationPhone struct {
	ID            int64  `json:"id"`
	Label         string `json:"label"`
	Number        string `json:"number"`
	LastTwoDigits string `json:"last_two_digits"`
}

type SyncSummary struct {
	DirectorySource       string
	Total                 int
	CreatedCount          int
	ExistingCount         int
	InactiveCount         int
	ImportedDisabledCount int
	ConflictCount         int
	FilteredOutCount      int
	DirectoryWarning      string
	ReviewedCount         int
	RemovedCount          int
}

type CreatedAlias struct {
	Alias  domain.Alias
	APIKey string
}

type SyncResult struct {
	DirectorySource string `json:"directory_source"`
	Summary         SyncSummary
	Created         []CreatedAlias
	Session         SessionInfo
}
