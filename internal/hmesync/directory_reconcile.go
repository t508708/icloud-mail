package hmesync

import (
	"context"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type directoryReconcileRepository interface {
	ListAliasesByAccount(context.Context, int64) ([]domain.Alias, error)
	ReconcileAppleDirectory(context.Context, domain.Account, time.Time, []string) (int, error)
}

// Consult the other complete directory only when a deletion would be needed.
// A positive entry in either channel wins over absence in the other. Failure of
// the cross-check disables cleanup for this sync, never becoming an empty list.
func (s *Service) directoryForReconciliation(ctx context.Context, account domain.Account, startedAt time.Time, directory syncDirectory) (syncDirectory, bool, error) {
	if directory.fromNative {
		return directory, true, nil
	}
	repo, ok := s.repo.(directoryReconcileRepository)
	if !ok {
		return directory, false, nil
	}
	local, err := repo.ListAliasesByAccount(ctx, account.ID)
	if err != nil {
		return directory, false, err
	}
	addresses := make(map[string]bool, len(directory.list.Aliases))
	for _, alias := range directory.list.Aliases {
		addresses[domain.NormalizeEmail(alias.HME)] = true
	}
	missing := false
	for _, alias := range local {
		if alias.CreatedAt.After(startedAt) || alias.UpdatedAt.After(startedAt) ||
			(!alias.Enabled && alias.LastSyncError == domain.AppleAliasConfirmationPending && alias.CreatedAt.After(startedAt.Add(-24*time.Hour))) {
			continue
		}
		if !addresses[domain.NormalizeEmail(alias.Address)] {
			missing = true
			break
		}
	}
	// ListAliasesByAccount excludes APPLE_ALIAS_CONFIRMATION_PENDING rows, so
	// also inspect aged (>24h) pending drafts that ReconcileAppleDirectory
	// could otherwise prune without consulting the secondary channel.
	if !missing {
		if pendingRepo, ok := s.repo.(directoryPendingConfirmRepository); ok {
			pending, pendingErr := pendingRepo.ListDirectoryConfirmablePendingAliases(ctx, account.ID)
			if pendingErr != nil {
				return directory, false, pendingErr
			}
			for _, item := range pending {
				if item.Alias.Enabled || item.Alias.LastSyncError != domain.AppleAliasConfirmationPending {
					continue
				}
				if item.Alias.CreatedAt.After(startedAt) || item.Alias.UpdatedAt.After(startedAt) || item.Alias.CreatedAt.After(startedAt.Add(-24*time.Hour)) {
					continue
				}
				if !addresses[domain.NormalizeEmail(item.Alias.Address)] {
					missing = true
					break
				}
			}
		}
	}
	if !missing {
		return directory, true, nil
	}
	// A fallback means Web validation failed. Account absence alone must not
	// erase an address which may still be positive in the unavailable channel.
	if directory.fromAccount {
		return directory, false, ErrSessionExpired
	}
	if _, ok := s.client.(accountDirectoryLister); !ok {
		return directory, true, nil
	}
	if _, ok := s.repo.(accountSessionRepository); !ok {
		return directory, true, nil
	}
	managed, err := s.readAccountManagementSession(ctx, account.ID)
	if errors.Is(err, store.ErrNotFound) || Code(err) == CodeAccountSessionExpired || err == nil && (managed == nil || managed.RefreshRejected) {
		return directory, true, nil
	}
	if err != nil {
		return directory, false, err
	}
	secondary, err := s.readAccountDirectoryForSync(ctx, account, ErrLoginRequired)
	if err != nil {
		return directory, false, err
	}
	if _, _, err := filterAliases(secondary.list, account.Email); err != nil {
		return directory, false, err
	}
	merged := mergeReconciliationDirectories(directory, secondary, addresses)
	if _, _, err := filterAliases(merged.list, account.Email); err != nil {
		return directory, false, err
	}
	return merged, true, nil
}

func mergeReconciliationDirectories(primary, secondary syncDirectory, primaryAddresses map[string]bool) syncDirectory {
	merged := primary
	merged.list.Aliases = append([]apple.Alias(nil), primary.list.Aliases...)
	merged.accountSelectedForwardTo = domain.NormalizeEmail(secondary.list.SelectedForwardTo)
	merged.accountAliasAddresses = make(map[string]bool, len(secondary.list.Aliases))
	for _, alias := range secondary.list.Aliases {
		address := domain.NormalizeEmail(alias.HME)
		if !primaryAddresses[address] {
			merged.list.Aliases = append(merged.list.Aliases, alias)
			merged.accountAliasAddresses[address] = true
			primaryAddresses[address] = true
		}
	}

	primaryHasForwarding := strings.TrimSpace(primary.list.SelectedForwardTo) != "" || len(primary.list.ForwardToEmails) > 0
	secondaryHasForwarding := strings.TrimSpace(secondary.list.SelectedForwardTo) != "" || len(secondary.list.ForwardToEmails) > 0
	if !primaryHasForwarding && secondaryHasForwarding {
		snapshot := secondary
		snapshot.fromAccount = true
		merged.snapshotDirectory = &snapshot
	} else {
		snapshot := primary
		merged.snapshotDirectory = &snapshot
	}

	targets := make([]string, 0, len(primary.list.ForwardToEmails)+len(secondary.list.ForwardToEmails)+2)
	seen := make(map[string]struct{}, len(primary.list.ForwardToEmails)+len(secondary.list.ForwardToEmails)+2)
	addTarget := func(raw string) {
		norm := domain.NormalizeEmail(raw)
		if norm == "" {
			return
		}
		if _, exists := seen[norm]; exists {
			return
		}
		seen[norm] = struct{}{}
		targets = append(targets, norm)
	}
	for _, target := range primary.list.ForwardToEmails {
		addTarget(target)
	}
	primarySelected := domain.NormalizeEmail(primary.list.SelectedForwardTo)
	secondarySelected := domain.NormalizeEmail(secondary.list.SelectedForwardTo)
	if len(secondary.list.ForwardToEmails) > 0 || secondarySelected != "" {
		// Preserve primarySelected in ForwardToEmails when merging secondary
		// forwarding targets makes ForwardToEmails non-empty.
		addTarget(primarySelected)
	}
	for _, target := range secondary.list.ForwardToEmails {
		addTarget(target)
	}
	addTarget(secondarySelected)
	if len(targets) > 0 {
		merged.list.ForwardToEmails = targets
	}
	if strings.TrimSpace(merged.list.SelectedForwardTo) == "" && secondarySelected != "" {
		merged.list.SelectedForwardTo = secondarySelected
	}
	return merged
}
