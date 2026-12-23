package applenative

import "context"

// FamilyContainsMember reads the organizer roster and requires one matching member.
func (f *FamilyClient) FamilyContainsMember(ctx context.Context, creds FamilyCredentials, appleID string) (bool, error) {
	_, roster, err := f.readRoster(ctx, creds)
	if err != nil {
		return false, err
	}
	if !roster.bound || !roster.selfOrganizer || roster.id == "" {
		return false, ErrFamilyPrecondition
	}
	_, count := roster.matchingMember(appleID)
	if count > 1 {
		return false, ErrFamilyPrecondition
	}
	return count == 1, nil
}
