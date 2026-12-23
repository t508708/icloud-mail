package applefamily

import (
	"context"
	"icloud-api/internal/store"
)

type ResolvePurchaseInput struct {
	State          string `json:"state"`
	ResolutionNote string `json:"resolution_note"`
}

func (s *Service) ResolvePlusPurchase(ctx context.Context, accountID, adminID int64, key string, input ResolvePurchaseInput) (store.ApplePurchaseAttempt, error) {
	if !purchaseKeyPattern.MatchString(key) {
		return store.ApplePurchaseAttempt{}, store.ErrApplePurchaseResolutionInput
	}
	var result store.ApplePurchaseAttempt
	err := s.withAccountLock(ctx, accountID, func() error {
		var err error
		result, err = s.repo.ResolveApplePurchase(ctx, accountID, adminID, key, input.State, input.ResolutionNote)
		return err
	})
	return result, err
}
