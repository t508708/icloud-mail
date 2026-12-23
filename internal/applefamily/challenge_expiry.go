package applefamily

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"icloud-api/internal/store"
)

func (s *Service) staleChallenge(ctx context.Context, row store.AuthChallenge) error {
	if row.Status != "pending" || isAPSApproval(row) {
		return ErrChallengeExpired
	}
	if repo, ok := s.repo.(interface {
		ExpireStaleChallenge(context.Context, store.AuthChallenge) error
	}); ok {
		if err := repo.ExpireStaleChallenge(ctx, row); err != nil {
			return err
		}
		s.coordinator.mu.Lock()
		delete(s.coordinator.handlers, row.ChallengeID)
		s.coordinator.mu.Unlock()
	}
	return ErrChallengeExpired
}

func (s *Service) expireRemovedChallenge(accountID, adminID int64, id string, purposes ...string) {
	repo, ok := s.repo.(challengeRepository)
	if !ok || id == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	row, err := repo.GetAuthChallenge(ctx, id)
	if err == nil && row.AccountID == accountID && row.InitiatorAdminID == adminID && slices.Contains(purposes, row.Purpose) {
		err = s.staleChallenge(ctx, row)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) && !errors.Is(err, ErrChallengeExpired) {
		slog.Warn("challenge retirement failed", "account_id", accountID)
	}
}

// Skip an in-flight verification. Its memory entry can disappear just before
// the successful result is committed.
func (s *Service) reconcileSystemChallenge(ctx context.Context, row store.AuthChallenge) (stale, live bool, err error) {
	err = s.withChallengePermit(ctx, row.AccountID, true, func(ctx context.Context) error {
		_, _, err := s.registeredChallenge(ctx, row.ChallengeID, 0)
		if errors.Is(err, ErrChallengeExpired) || errors.Is(err, store.ErrNotFound) {
			stale = true
			return nil
		}
		if err != nil {
			return err
		}
		if row.OwnerEpoch > 0 {
			s.apsMu.Lock()
			r := s.runtime
			s.apsMu.Unlock()
			repo, ok := s.repo.(interface {
				GetAccountLease(context.Context, int64) (store.AccountRuntimeLease, error)
			})
			if !ok || r == nil {
				return nil
			}
			lease, err := repo.GetAccountLease(ctx, row.AccountID)
			if err != nil {
				return err
			}
			if lease.OwnerID != r.ownerID || lease.OwnerEpoch != row.OwnerEpoch {
				return nil
			}
		}
		err = s.validateLiveChallenge(ctx, row)
		stale = errors.Is(err, ErrChallengeExpired)
		live = err == nil
		if stale || errors.Is(err, ErrVerificationMethod) || errors.Is(err, ErrLocalCodeUnavailable) || errors.Is(err, ErrPhoneSelection) {
			return nil
		}
		return err
	})
	return stale, live, err
}
