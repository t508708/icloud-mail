package applefamily

import (
	"context"
	"time"

	"icloud-api/internal/store"
)

// runtimeRepository 仅扩展运行入口所需的方法，不扩大旧 Repository。
type runtimeRepository interface {
	CleanupStaleAccountLeases(context.Context, string) error
	AcquireAccountLease(context.Context, int64, string, time.Duration) (store.AccountRuntimeLease, error)
	RenewAccountLease(context.Context, store.AccountRuntimeLease, time.Duration) (store.AccountRuntimeLease, error)
	GetAccountLease(context.Context, int64) (store.AccountRuntimeLease, error)
	BeginDrainAccountLease(context.Context, store.AccountRuntimeLease) error
	AcknowledgeAccountLease(context.Context, store.AccountRuntimeLease) error
	ReleaseAccountLease(context.Context, store.AccountRuntimeLease) error
	GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	EnqueueAccountJob(context.Context, store.AccountJob) (store.AccountJob, error)
	SeedRuntimeJob(context.Context, store.AccountRuntimeLease, store.AccountJob) (store.AccountJob, error)
	ClaimAccountJob(context.Context, store.AccountRuntimeLease, string, time.Duration) (store.AccountJob, error)
	FinishAccountJob(context.Context, store.AccountRuntimeLease, store.AccountJob, string, string) error
	RetryAccountJob(context.Context, store.AccountRuntimeLease, store.AccountJob, time.Time, string, string) error
	RescheduleRuntimeJob(context.Context, store.AccountRuntimeLease, store.AccountJob, time.Time, string, string) error
}

var _ runtimeRepository = (*store.Store)(nil)
