package store

import (
	"errors"
	"time"
)

var (
	ErrAwaitingHandover    = errors.New("account runtime is awaiting closed acknowledgement")
	ErrAccountLeaseHeld    = errors.New("account runtime lease is held")
	ErrAccountLeaseLost    = errors.New("account runtime lease has changed or expired")
	ErrDeviceFirstConflict = errors.New("device-first compare-and-swap conflict")
	ErrDeviceFirstInput    = errors.New("invalid device-first input")
)

type AccountRuntimeLease struct {
	AccountID   int64
	OwnerID     string
	OwnerEpoch  int64
	LeaseUntil  time.Time
	Draining    bool
	ClosedAckAt time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type AccountJob struct {
	ID               string
	AccountID        int64
	JobType          string
	Status           string
	DedupeKey        string
	Priority         int
	EgressGroup      string
	OwnerEpoch       int64
	LockOwner        string
	LockUntil        time.Time
	LockedBy         string
	LockedUntil      time.Time
	Attempts         int
	MaxAttempts      int
	PayloadJSON      string
	ResultJSON       string
	LastErrorCode    string
	LastErrorMessage string
	NextRunAt        time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type DeviceGeneration struct {
	ID              string
	AccountID       int64
	GenerationNo    int
	ProfileRevision int
	Status          string
	Provider        string
	DeviceIDHash    string
	KeyID           string
	ProfileSHA256   string
	EncryptedBundle string
	CreatedAt       time.Time
	ActivatedAt     time.Time
	UpdatedAt       time.Time
}

type CapabilitySession struct {
	AccountID        int64
	Capability       string
	SessionRevision  int64
	DeviceGeneration int
	Status           string
	LastSuccessAt    time.Time
	LastErrorCode    string
	LastErrorMessage string
	NextRetryAt      time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type AuthChallenge struct {
	ChallengeID      string
	AccountID        int64
	Purpose          string
	Channel          string
	Status           string
	SessionRevision  int64
	DeviceGeneration int
	OwnerEpoch       int64
	InitiatorAdminID int64
	ResolverAdminID  int64
	SummaryJSON      string
	ExpiresAt        time.Time
	ResolvedAt       time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type AccountGrant struct {
	AccountID       int64
	AdminID         int64
	PermissionsJSON string
	GrantedBy       int64
	CreatedAt       time.Time
	UpdatedAt       time.Time
}
