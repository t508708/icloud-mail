package applefamily

import "icloud-api/internal/domain"

func accountAppleLoginID(account domain.Account) string {
	if identity := domain.NormalizeEmail(account.AppleLoginID); identity != "" {
		return identity
	}
	return domain.NormalizeEmail(account.Email)
}
