package hmesync

import (
	"context"
	"errors"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

type sessionProjectionRepository interface {
	ListAppleSessionProjectionCandidates(context.Context, string, int, int64) ([]domain.AppleWebSession, error)
	UpdateAppleSessionProjectionIfCurrent(context.Context, string, domain.AppleWebSession, *time.Time, string) (bool, error)
}

type sessionContentError struct {
	err error
}

func (e *sessionContentError) Error() string { return e.err.Error() }
func (e *sessionContentError) Unwrap() error { return e.err }

func sessionRefreshProjection(session apple.Session) (*time.Time, string) {
	managed := session.Account
	if managed == nil {
		return nil, "no_embedded_account"
	}
	info := accountSessionInfo(managed)
	if info.Status != StatusAuthenticated || managed.RefreshRejected {
		return nil, "login_required"
	}
	return cloneTime(info.NextRefreshAt), info.Health
}

func withSessionRefreshProjection(record domain.AppleWebSession, session apple.Session) domain.AppleWebSession {
	record.NextRefreshAt, record.RefreshState = sessionRefreshProjection(session)
	return record
}

func sameAppleSessionCheckpoint(a, b domain.AppleWebSession) bool {
	return a.AccountID == b.AccountID && a.Ciphertext == b.Ciphertext && a.AppleID == b.AppleID &&
		a.Region == b.Region && a.Authenticated == b.Authenticated && a.CreatedAt.Equal(b.CreatedAt) &&
		a.UpdatedAt.Equal(b.UpdatedAt) && (a.LastValidatedAt == nil && b.LastValidatedAt == nil ||
		a.LastValidatedAt != nil && b.LastValidatedAt != nil && a.LastValidatedAt.Equal(*b.LastValidatedAt))
}

// BackfillAppleSessionProjections derives one local batch from its original
// encrypted envelopes. A replaced envelope discards its earlier derived data.
func (s *Service) BackfillAppleSessionProjections(ctx context.Context, channel string, limit int) (int, error) {
	var cursor int64
	return s.backfillAppleSessionProjections(ctx, channel, limit, &cursor)
}

func (s *Service) backfillAppleSessionProjections(ctx context.Context, channel string, limit int, cursor *int64) (int, error) {
	repo, ok := s.repo.(sessionProjectionRepository)
	if !ok {
		return 0, nil
	}
	if limit <= 0 || limit > 32 {
		limit = 32
	}
	records, err := repo.ListAppleSessionProjectionCandidates(ctx, channel, limit, *cursor)
	if err != nil {
		return 0, err
	}
	if len(records) > limit {
		records = records[:limit]
	}
	if len(records) == 0 {
		*cursor = 0
	}
	updated := 0
	var batchErr error
	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return updated, errors.Join(batchErr, err)
		}
		// Advance even when this row cannot be opened or written this round.
		*cursor = record.AccountID
		session, err := s.decryptSessionForChannel(ctx, record, channel)
		if err != nil {
			batchErr = errors.Join(batchErr, err)
			if ctx.Err() != nil {
				return updated, errors.Join(batchErr, ctx.Err())
			}
			var contentErr *sessionContentError
			if !errors.As(err, &contentErr) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				continue
			}
			changed, writeErr := repo.UpdateAppleSessionProjectionIfCurrent(ctx, channel, record, nil, "decrypt_error")
			batchErr = errors.Join(batchErr, writeErr)
			if changed && writeErr == nil {
				updated++
			}
			continue
		}
		next, state := sessionRefreshProjection(session)
		changed, err := repo.UpdateAppleSessionProjectionIfCurrent(ctx, channel, record, next, state)
		if err != nil {
			batchErr = errors.Join(batchErr, err)
			continue
		}
		if changed {
			updated++
		}
	}
	return updated, batchErr
}
