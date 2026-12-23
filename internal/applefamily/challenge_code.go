package applefamily

import "context"

func (s *Service) RequestChallengeCode(ctx context.Context, id string, adminID int64, method string, phoneID int) (any, error) {
	row, _, err := s.registeredChallenge(ctx, id, adminID)
	if err != nil {
		return nil, err
	}
	switch row.Purpose {
	case "native_login", "device_onboard":
		return s.RequestNativeCode(ctx, row.AccountID, row.InitiatorAdminID, id, method, phoneID)
	case "store_login":
		return s.RequestStoreCode(ctx, row.AccountID, row.InitiatorAdminID, id, method, phoneID)
	case "family_member_add":
		organizerID := s.memberAddOrganizer(row.AccountID, adminID, id)
		if organizerID == 0 {
			return nil, ErrChallengeExpired
		}
		return s.RequestFamilyMemberAddCode(ctx, organizerID, adminID, id, method, phoneID)
	case "account_web", "icloud_web":
		s.coordinator.mu.Lock()
		request := s.coordinator.webCode
		s.coordinator.mu.Unlock()
		if request == nil {
			return nil, ErrChallengeExpired
		}
		return request(ctx, row.InitiatorAdminID, row.AccountID, row.Purpose, id, method, phoneID)
	default:
		return nil, ErrVerificationMethod
	}
}
