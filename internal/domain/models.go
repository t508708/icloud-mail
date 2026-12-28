package domain

import (
	"context"
	"errors"
	"strings"
	"time"
)

const (
	SyncStatusPending = "pending"
	SyncStatusOK      = "ok"
	SyncStatusError   = "error"

	AppleAliasConfirmationPending = "APPLE_ALIAS_CONFIRMATION_PENDING"
	AppleAliasConfirmationTimeout = "APPLE_ALIAS_CONFIRMATION_TIMEOUT"

	// Alias credential modes identify which public contract an alias uses.
	// Legacy aliases retain their original API key and v1 mailbox state, while
	// v2 aliases use the versioned credential bundle and archive APIs.
	AliasCredentialModeLegacy = "legacy"
	AliasCredentialModeV2     = "v2"

	MaxEnabledAliasesPerAccount = 1000

	// MailboxType identifies which primary-mailbox contract an account uses.
	// Existing rows intentionally default to iCloud so the historical Apple
	// Hide My Email workflow remains unchanged.
	MailboxTypeICloud = "icloud"
	MailboxTypeCustom = "custom"

	ReceiveModeNone    = "none"
	ReceiveModeIMAP    = "imap"
	ReceiveModeWebmail = "webmail"
	ReceiveModeNative  = "apple_native"

	AccountRolePrimary = "primary"
	AccountRoleMember  = "member"
)

func NormalizeAccountRole(role string) string {
	switch role {
	case "", AccountRolePrimary:
		return AccountRolePrimary
	case AccountRoleMember:
		return AccountRoleMember
	default:
		return ""
	}
}

func ValidAccountRole(role string) bool {
	return NormalizeAccountRole(role) != ""
}

var ErrReceiveModeUnconfigured = errors.New("receive mode is unconfigured")
var ErrNativeMailUnavailable = errors.New("native mail is unavailable")
var ErrNativeAuthRequired = errors.New("NATIVE_AUTH_REQUIRED")

// NormalizeReceiveMode keeps legacy in-memory accounts on IMAP.
func NormalizeReceiveMode(mode string) string {
	switch mode {
	case "", ReceiveModeIMAP:
		return ReceiveModeIMAP
	case ReceiveModeNone, ReceiveModeWebmail, ReceiveModeNative:
		return mode
	default:
		return ""
	}
}

func ValidReceiveMode(mode string) bool {
	return mode != "" && NormalizeReceiveMode(mode) != ""
}

type Admin struct {
	RoleTemplate    string
	Disabled        bool
	PoolClientID    string
	ID              int64
	Username        string
	PasswordHash    string
	PasswordVersion int64
	CreatedAt       time.Time
}

type Session struct {
	AdminID         int64
	Username        string
	PasswordVersion int64
	CSRF            string
	ExpiresAt       time.Time
}

type Account struct {
	ID               int64
	ReceiverID       *int64 `json:"receiver_id"`
	ReceiverMigrated bool   `json:"receiver_migrated"`
	Name             string
	Email            string
	AccountRole      string `json:"account_role"`
	// AppleLoginID is the optional native Apple authentication identity.
	// An empty value uses Email.
	AppleLoginID string `json:"-"`
	// DirectDeliveryEmails holds Apple-verified iCloud mailbox addresses
	// belonging to this account (for example, a native @icloud.com mailbox
	// created under a third-party Apple ID). Used only by direct iCloud
	// recipient classification.
	DirectDeliveryEmails []string `json:"-"`
	ReceiveMode          string
	IMAPHost             string
	IMAPPort             int
	IMAPUsername         string
	PasswordCiphertext   string
	Enabled              bool
	LastSyncStatus       string
	LastSyncError        string
	LastSyncedAt         *time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
	AliasCount           int `json:"alias_count"`
	DisabledAliasCount   int `json:"disabled_alias_count,omitempty"`
	// MailboxType is the account's mailbox integration mode. Empty values on
	// in-memory legacy records are treated as MailboxTypeICloud by stores and
	// API boundaries.
	MailboxType string
	// EmailSuffix is used by the local random-alias generator for custom
	// mailboxes. It is deliberately separate from Email, which remains the
	// legacy iCloud identity used by Apple sessions and external API lookups.
	EmailSuffix string
	// Configuration revisions exclude alias mutations and sync health writes.
	MailboxConfigVersion int64                   `json:"-"`
	MailTransportVersion int64                   `json:"-"`
	AutoLogin            *AccountAutoLoginConfig `json:"-"`
	Proxy                *AccountProxyConfig     `json:"-"`

	// Directory freshness is projected separately from mail consumption.
	HMEDirectorySynced   bool
	HMEDirectorySyncedAt *time.Time
}

// MailReceiver owns the encrypted connection settings projected onto accounts.
type MailReceiver struct {
	Shared             bool      `json:"shared"`
	ID                 int64     `json:"id"`
	Name               string    `json:"name"`
	Email              string    `json:"email"`
	ReceiverType       string    `json:"receiver_type"`
	ReceiveMode        string    `json:"-"`
	SourceVersion      int64     `json:"source_version"`
	OwnerAccountID     *int64    `json:"owner_account_id"`
	HealthStatus       string    `json:"health_status"`
	LastErrorMessage   string    `json:"last_error_message"`
	BoundAccountCount  int       `json:"bound_account_count"`
	IMAPHost           string    `json:"imap_host"`
	IMAPPort           int       `json:"imap_port"`
	IMAPUsername       string    `json:"imap_username"`
	PasswordCiphertext string    `json:"-"`
	Enabled            bool      `json:"enabled"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// ForwardRoute selects one receiver for an account; only one route is active.
type ForwardRoute struct {
	ID                  int64      `json:"id"`
	AccountID           int64      `json:"account_id"`
	TargetEmail         string     `json:"target_email"`
	State               string     `json:"state"`
	PreviousTargetEmail string     `json:"previous_target_email"`
	ReceiverID          *int64     `json:"receiver_id"`
	VerifiedAt          *time.Time `json:"verified_at"`
	ActivatedAt         *time.Time `json:"activated_at"`
	DrainUntil          *time.Time `json:"drain_until"`
	LastError           string     `json:"last_error_message"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
}

func (a Account) LoginID() string {
	if login := strings.TrimSpace(a.AppleLoginID); login != "" {
		return NormalizeEmail(login)
	}
	return NormalizeEmail(a.Email)
}

// AccountProxyConfig contains encrypted proxy endpoints for one primary account.
// An empty endpoint may be retained while the feature is disabled.
type AccountProxyConfig struct {
	AccountID          int64 `json:"-"`
	Enabled            bool
	EndpointCiphertext string
	UpstreamCiphertext string
	Revision           int64
}

// AppleWebSession stores the encrypted Apple web session associated with an
// account. Ciphertext is opaque to the persistence layer.
type AppleWebSession struct {
	AccountID                 int64
	Ciphertext                string
	AppleID                   string
	Region                    string
	Authenticated             bool
	LastValidatedAt           *time.Time
	CreatedAt                 time.Time
	UpdatedAt                 time.Time
	NextRefreshAt             *time.Time
	RefreshState              string
	ProjectionSourceUpdatedAt time.Time
}

// AliasCreationSchedule is the persisted per-account plan used by the
// Hide My Email auto-creation worker. PlannedAt contains only future attempts
// and is stored as absolute UTC times so process restarts do not reshuffle a
// live cycle.
type AliasCreationSchedule struct {
	AccountID        int64
	Enabled          bool
	PlannedAt        []time.Time
	NextRunAt        *time.Time
	LastAttemptedAt  *time.Time
	LastCreatedAt    *time.Time
	LastAliasAddress string
	LastError        string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// PendingAliasAPIKey is an automatically created alias whose one-time raw
// API key is still waiting for an administrator to retrieve and acknowledge.
// APIKeyCiphertext remains encrypted and is only handled by trusted service
// code.
type PendingAliasAPIKey struct {
	// Alias is embedded so both the original pending.Alias.Address shape and
	// callers that treated the pending value as an Alias (pending.Address) keep
	// compiling during the credential transition.
	Alias
	APIKeyCiphertext string
	CreatedAt        time.Time
}

type Alias struct {
	// Internal creation provenance; persisted with pending candidates, never credentials.
	CreationChannel  string `json:"-"`
	CreationRemoteID string `json:"-"`
	ID               int64
	AccountID        int64
	AccountEmail     string
	// AccountDisabled is a read-time parent gate; Enabled keeps the alias's
	// own setting so re-enabling the parent does not revive manually paused aliases.
	AccountDisabled bool
	Address         string
	Label           string
	// GroupID and GroupName describe the optional administrator-defined
	// mailbox group. A nil GroupID means that the alias is currently
	// ungrouped; GroupName is populated by list/detail queries for display.
	GroupID              *int64
	GroupName            string
	APIKeyHash           []byte
	APIKeyPrefix         string
	CredentialMode       string
	CredentialCiphertext string
	IMAPPasswordHash     []byte
	OAuthClientID        string
	RefreshTokenHash     []byte
	CredentialVersion    int64
	MailboxUIDValidity   uint32
	MailboxUIDNext       uint32
	Enabled              bool
	LastSyncStatus       string
	LastSyncError        string
	LastSyncedAt         *time.Time
	LastAccessedAt       *time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
	LatestReceivedAt     *time.Time
	ReceiveRevision      int64 `json:"-"`

	AccountReceiveMode string
	AccountReceiverID  *int64
}

// MailGroup is an administrator-defined collection of privacy mailboxes.
// Groups are global to the installation so one category can contain aliases
// belonging to different primary accounts.
type MailGroup struct {
	ID         int64
	Name       string
	AliasCount int
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// AliasCredentials is the complete administrator-visible credential bundle
// issued for one privacy address. It is encrypted as one versioned record at
// rest; the individual hashes on Alias are used only for authentication.
type AliasCredentials struct {
	APIKey       string `json:"api_key"`
	IMAPPassword string `json:"imap_password"`
	ClientID     string `json:"client_id"`
	RefreshToken string `json:"refresh_token"`
}

// AliasCredentialMaterial contains the encrypted bundle and its lookup hashes.
// Plaintext credentials never enter SQL arguments through this type.
type AliasCredentialMaterial struct {
	Ciphertext string
	APIKeyHash []byte
	// APIKeyPrefix is the administrator-visible non-secret prefix of the
	// API key. It is persisted alongside the lookup hash so list/detail DTOs
	// remain useful after the plaintext bundle is discarded from memory.
	APIKeyPrefix     string
	IMAPPasswordHash []byte
	OAuthClientID    string
	RefreshTokenHash []byte
	Version          int64
}

// AliasImportCandidate is a remotely discovered alias. APIKeyHash and
// APIKeyPrefix remain part of the original import contract: legacy callers
// generate the key before calling ImportAliases and expect those values to be
// persisted unchanged. The richer v2 import path may leave them empty because
// the store issues and returns its credential bundle transactionally.
type AliasImportCandidate struct {
	Address      string
	Label        string
	APIKeyHash   []byte
	APIKeyPrefix string
	Active       bool
}

type AliasImportConflict struct {
	Address              string
	ExistingAliasID      int64
	ExistingAccountID    int64
	ExistingAccountEmail string
}

type AliasImportResult struct {
	Created               []Alias
	Existing              []Alias
	Conflicts             []AliasImportConflict
	ImportedDisabledCount int
}

// AliasImportCredential is transient metadata for the trusted service that
// initiated an import. It preserves the existing one-time API-key response
// without introducing another plaintext database field.
type AliasImportCredential struct {
	Alias  Alias
	APIKey string
}

type MailAddress struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email"`
	// DisplayEmail is presentation metadata; sender rules use Email.
	DisplayEmail string `json:"display_email,omitempty"`
}

type Attachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	Inline      bool   `json:"-"`
}

type ArchivedMessage struct {
	ReceiverID    int64 `json:"-"`
	SourceVersion int64 `json:"-"`
	AccountID     int64
	UIDValidity   uint32
	UID           uint32
	MessageID     string
	InternalDate  time.Time
	HeaderDate    *time.Time
	From          []MailAddress
	To            []MailAddress
	CC            []MailAddress
	Subject       string
	TextBody      string
	HTMLBody      string
	Attachments   []Attachment
	// RawMIME is retained for small in-process fixtures. Production sync writes
	// the literal to RawMIMEPath and never buffers a large message in memory.
	RawMIME       []byte
	RawMIMEPath   string
	RawSize       int64
	RawSHA256     string
	ContentState  string
	OTP           string
	AliasIDs      []int64
	SyncedAt      time.Time
	BodyTruncated bool
	ParseError    string
	// UpstreamSeen is an in-process observation from the IMAP FETCH FLAGS
	// response. It is deliberately not persisted: v2 retains every archived
	// message, while the legacy latest-message projection only accepts messages
	// that were unread upstream when they were discovered.
	UpstreamSeen bool
}

const (
	ArchiveContentAvailable = "available"
	ArchiveContentEvicted   = "evicted"
	ArchiveContentMetadata  = "metadata_only"
	ArchiveContentOversized = "oversized"
	ArchiveContentMissing   = "missing"
)

type ArchivedMailboxMessage struct {
	ID            int64
	AliasID       int64
	MailboxUID    uint32
	UIDValidity   uint32
	MessageID     string
	InternalDate  time.Time
	HeaderDate    *time.Time
	From          []MailAddress
	To            []MailAddress
	CC            []MailAddress
	Subject       string
	ContentPath   string
	ContentBytes  int64
	ContentSHA256 string
	ContentState  string
	OTP           string
	BodyTruncated bool
	ParseError    string `json:"parse_error,omitempty"`
	ArchivedAt    time.Time
}

type OTPRecord struct {
	OTP       string
	Time      time.Time
	MessageID int64 `json:"-"`
}

// IsSixDigitOTP reports whether value is exactly six ASCII digits.
func IsSixDigitOTP(value string) bool {
	if len(value) != 6 {
		return false
	}
	for index := range value {
		if value[index] < '0' || value[index] > '9' {
			return false
		}
	}
	return true
}

// SnapshotState describes the confidence of a legacy latest-mail snapshot.
// The v1 API only exposes snapshots that are found; the other states are kept
// for callers that need to distinguish an authoritative empty mailbox from an
// unavailable one.
type SnapshotState string

const (
	SnapshotFound   SnapshotState = "found"
	SnapshotEmpty   SnapshotState = "empty"
	SnapshotUnknown SnapshotState = "unknown"
)

// LatestMessage is the compact, one-row mailbox view retained for the legacy
// mail endpoints. It intentionally mirrors the fields needed by the old
// response contract; the archive tables remain the source of truth for v2.
type LatestMessage struct {
	AliasID       int64
	UIDValidity   uint32
	UID           uint32
	MessageID     string
	InternalDate  time.Time
	HeaderDate    *time.Time
	From          []MailAddress
	To            []MailAddress
	CC            []MailAddress
	Subject       string
	TextBody      string
	HTMLBody      string
	Attachments   []Attachment
	BodyTruncated bool
	SyncedAt      time.Time
	SnapshotState SnapshotState `json:"-"`
}

// IMAPSyncState is the account-level cursor for one selected mailbox
// generation. LastUID is the examined high-water mark. A reset establishes the
// no-backfill boundary at the current upstream UID; subsequent runs archive
// every new UID regardless of its Seen flag. UpdatedAt is when this mailbox
// position was observed, not when it committed.
type IMAPSyncState struct {
	AccountID   int64
	UIDValidity uint32
	LastUID     uint32
	UpdatedAt   time.Time
	// ActiveWindowSince pins the body cutoff across pending shared-receive
	// batches, including service restarts. Zero means no pending window.
	ActiveWindowSince time.Time
}

// SeenTask is a durable request to mark one message as seen in its account's
// selected mailbox. UIDVALIDITY scopes UID to one mailbox generation.
type SeenTask struct {
	AccountID   int64
	UIDValidity uint32
	UID         uint32
	CreatedAt   time.Time
}

// MailboxSnapshotPosition identifies one persisted v1 latest-mail projection.
// Sync validates these positions in one shared IMAP command so an expunged
// message cannot remain visible through the compatibility endpoints.
type MailboxSnapshotPosition struct {
	AliasID     int64
	UIDValidity uint32
	UID         uint32
}

// MailboxSyncResult contains the newly archived messages and committed cursor
// for one bounded account-level sync batch.
type MailboxSyncResult struct {
	// AfterPublish advances an upstream cursor only after archive persistence.
	AfterPublish func(context.Context) error `json:"-"`
	// Transient timing evidence; never persisted as mailbox data or credentials.
	ConnectionReused        bool
	ConnectionSetupDuration time.Duration
	MailboxReadDuration     time.Duration
	// RecoveryBoundaryUID records an explicit bounded-history recovery boundary.
	RecoveryBoundaryUID   uint32
	ArchivedMessages      []ArchivedMessage
	LegacySnapshotUpdates map[int64]LatestMessage
	State                 IMAPSyncState
	Reset                 bool
	// HasMore means mailbox UIDs beyond State.LastUID still need inspection. It
	// can be true even when all remaining messages are already read, and for the
	// first Reset batch; later batches continue as ordinary increments.
	HasMore bool
	// TargetUID is the selected mailbox upper bound observed for this batch.
	// It is transient progress metadata and is not persisted with the cursor.
	TargetUID uint32
}

type MailboxBinding struct {
	Alias   Alias
	Account Account
	Message *LatestMessage
}

type AuditLog struct {
	ID           int64
	AdminID      *int64
	Username     string
	Action       string
	ResourceType string
	ResourceID   string
	Result       string
	IP           string
	RequestID    string
	Detail       string
	CreatedAt    time.Time
}
