package applefamily

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

var ErrOverviewBusy = errors.New("APPLE_OVERVIEW_BUSY")

type plusFlight struct {
	done   chan struct{}
	result PlusOverview
	err    error
}
type plusRefreshGroup struct {
	mu      sync.Mutex
	flights map[int64]*plusFlight
}

const (
	plusRefreshMaxFlights          = 12
	plusInteractiveWaitTimeout     = 30 * time.Second
	plusFamilyFreshWindow          = 10 * time.Minute
	plusFamilyMinRemainingDeadline = 8 * time.Second
)

// Work executes on the admitted caller; different-account flights are bounded
// before any network work, and completed entries are removed immediately.
func (g *plusRefreshGroup) do(ctx context.Context, id int64, fn func() (PlusOverview, error)) (PlusOverview, error) {
	g.mu.Lock()
	if f := g.flights[id]; f != nil {
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			return PlusOverview{}, ctx.Err()
		case <-f.done:
			return f.result, f.err
		}
	}
	if len(g.flights) >= plusRefreshMaxFlights {
		g.mu.Unlock()
		return PlusOverview{}, ErrOverviewBusy
	}
	if g.flights == nil {
		g.flights = make(map[int64]*plusFlight)
	}
	f := &plusFlight{done: make(chan struct{})}
	g.flights[id] = f
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.flights, id)
		close(f.done)
		g.mu.Unlock()
	}()
	f.err = ErrAccountUnavailable
	f.result, f.err = fn()
	return f.result, f.err
}

// doBounded launches the single-flight refresh on a background goroutine so an
// interactive caller can fall back to the latest snapshot if the wait window expires
// while letting the in-flight refresh finish persisting in the background.
func (g *plusRefreshGroup) doBounded(waitCtx context.Context, id int64, fn func() (PlusOverview, error)) (PlusOverview, error) {
	g.mu.Lock()
	if f := g.flights[id]; f != nil {
		g.mu.Unlock()
		select {
		case <-waitCtx.Done():
			return PlusOverview{}, waitCtx.Err()
		case <-f.done:
			return f.result, f.err
		}
	}
	if len(g.flights) >= plusRefreshMaxFlights {
		g.mu.Unlock()
		return PlusOverview{}, ErrOverviewBusy
	}
	if g.flights == nil {
		g.flights = make(map[int64]*plusFlight)
	}
	f := &plusFlight{done: make(chan struct{})}
	g.flights[id] = f
	g.mu.Unlock()
	go func() {
		defer func() {
			g.mu.Lock()
			delete(g.flights, id)
			close(f.done)
			g.mu.Unlock()
		}()
		f.err = ErrAccountUnavailable
		f.result, f.err = fn()
	}()
	select {
	case <-waitCtx.Done():
		return PlusOverview{}, waitCtx.Err()
	case <-f.done:
		return f.result, f.err
	}
}

// waitCurrentFlight waits for any currently active refresh flight for id to
// exit and clear its entry before a follow-up refresh starts, so the follow-up
// is not coalesced into the stale flight that spawned it.
func (g *plusRefreshGroup) waitCurrentFlight(ctx context.Context, id int64) {
	g.mu.Lock()
	f := g.flights[id]
	g.mu.Unlock()
	if f == nil {
		return
	}
	select {
	case <-ctx.Done():
	case <-f.done:
	}
}

type plusSnapshotRepository interface {
	GetApplePlusSnapshot(context.Context, int64) (store.ApplePlusSnapshot, error)
	GetApplePlusSnapshotGeneration(context.Context, int64) (int64, error)
	SaveApplePlusSnapshot(context.Context, store.ApplePlusSnapshot, string, string) error
}
type compactPlusSnapshot struct {
	Storage      applenative.StorageInfo            `json:"storage"`
	Plans        applenative.StoragePlans           `json:"plans"`
	Subscription applenative.ICloudSubscriptionInfo `json:"subscription"`
}

func plusVersion(cipher, status string) string {
	sum := sha256.Sum256([]byte(status + "\x00" + cipher))
	return hex.EncodeToString(sum[:])
}

// PlusSessionVersion returns the opaque version hash used to bind cached
// iCloud+ snapshot fields to a specific native or store session revision.
func PlusSessionVersion(cipher, status string) string {
	return plusVersion(cipher, status)
}

func (s *Service) LoadPlusOverview(ctx context.Context, id, adminID int64, refresh bool) (PlusOverview, error) {
	// Admin-specific records must stay outside the account-wide refresh flight.
	result, err := s.loadPlusOverview(ctx, id, adminID, refresh)
	if err != nil {
		return result, err
	}
	s.refreshLatestStoreSession(ctx, id, &result)
	// Run optional family snapshot sync strictly outside s.lifecycle and s.plusRefresh
	// to avoid re-entering writer-preferring lifecycleRWMutex on the same goroutine.
	// Skip for background maintenance/non-interactive refreshes to avoid doubling
	// RuntimeJobBusinessSnapshot upstream family queries.
	if refresh && adminID > 0 && ctx.Value(storeMaintenanceKey{}) != id && !result.Cached {
		s.maybeRefreshPlusFamilySnapshot(ctx, id, &result, refresh)
	}
	repo, ok := s.repo.(interface {
		ListAppleGiftCardHistory(context.Context, int64, int64, string, string) ([]store.AppleGiftCardSummary, error)
	})
	if !ok || adminID <= 0 {
		return result, nil
	}
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return PlusOverview{}, err
	}
	result.GiftCardHistory, err = repo.ListAppleGiftCardHistory(ctx, id, adminID, accountAppleLoginID(account), account.Email)
	return result, err
}

func (s *Service) maybeRefreshPlusFamilySnapshot(ctx context.Context, accountID int64, result *PlusOverview, force bool) {
	if s == nil || s.repo == nil || result == nil || accountID <= 0 || ctx.Err() != nil {
		return
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < plusFamilyMinRemainingDeadline {
		return
	}
	if result.sourceNative.Status != "authenticated" || !s.nativeProviderConfigured() || (s.headers == nil && s.sidecar == nil) {
		return
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil || !sameNativeAccount(account, account) {
		return
	}
	fam, famErr := s.repo.GetFamilySnapshot(ctx, accountID)
	if famErr == nil && !fam.CheckedAt.IsZero() && s.now().Sub(fam.CheckedAt) < plusFamilyFreshWindow {
		return
	}
	needsFamilyRefresh := force ||
		readinessMissing(famErr) ||
		(famErr == nil && s.now().Sub(fam.CheckedAt) >= plusFamilyFreshWindow) ||
		(famErr == nil && fam.Member && !fam.Organizer && !fam.StorageAvailable) ||
		(famErr == nil && !fam.Member && !fam.Organizer && s.isAccountInLocalOrganizerRoster(ctx, account))
	if !needsFamilyRefresh {
		return
	}
	refreshCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, refreshErr := s.RefreshFamilyStatus(refreshCtx, accountID)
	cancel()
	if refreshErr != nil {
		return
	}
	latest, readErr := s.repo.GetAccount(ctx, accountID)
	if readErr != nil || !sameNativeAccount(account, latest) {
		return
	}
	if famRespErr := s.plusFamilyResponse(ctx, result, latest); famRespErr == nil {
		result.deriveEffectiveStorage()
		_ = s.applyPlusCapabilities(ctx, accountID, result)
	}
}

func (s *Service) loadPlusOverview(ctx context.Context, id, adminID int64, refresh bool) (PlusOverview, error) {
	if !refresh {
		return s.cachedPlusOverview(ctx, id, adminID)
	}
	interactive := adminID > 0 && ctx.Value(storeMaintenanceKey{}) != id
	runRefresh := func(workCtx context.Context) (PlusOverview, error) {
		workCtx, cancel := context.WithTimeout(workCtx, 55*time.Second)
		defer cancel()
		account, err := s.repo.GetAccount(workCtx, id)
		if err != nil {
			return PlusOverview{}, err
		}
		if !sameNativeAccount(account, account) {
			return PlusOverview{}, ErrAccountUnavailable
		}
		var generation int64
		if repo, ok := s.repo.(plusSnapshotRepository); ok {
			generation, err = repo.GetApplePlusSnapshotGeneration(workCtx, id)
			if err != nil {
				return PlusOverview{}, err
			}
		}
		var result PlusOverview
		var native domain.NativeSession
		var commerce store.AppleStoreSession
		reconciled := false
		storeVersionValid := true
		for attempt := 0; attempt < 2; attempt++ {
			result, err = s.refreshPlusOverview(workCtx, id, adminID, true)
			if err != nil {
				return result, err
			}
			if result.purchaseReconciled {
				reconciled = true
			}
			if err := s.checkFamilyAccount(workCtx, account); err != nil {
				return PlusOverview{}, err
			}
			var nativeErr error
			native, nativeErr = s.repo.GetNativeSession(workCtx, id)
			if nativeErr != nil && !readinessMissing(nativeErr) {
				return PlusOverview{}, nativeErr
			}
			var storeErr error
			commerce, storeErr = s.repo.GetAppleStoreSession(workCtx, id)
			if storeErr != nil && !readinessMissing(storeErr) {
				return PlusOverview{}, storeErr
			}
			if native.SessionCiphertext != result.sourceNative.SessionCiphertext || native.Status != result.sourceNative.Status {
				return PlusOverview{}, store.ErrNativeAccountChanged
			}
			if commerce.Ciphertext == result.sourceStore.Ciphertext && commerce.Status == result.sourceStore.Status {
				storeVersionValid = true
				break
			}
			if attempt == 0 && !result.Storage.Available && commerce.Status == "authenticated" && strings.EqualFold(commerce.AppleID, accountAppleLoginID(account)) {
				continue
			}
			if result.Storage.Available {
				// Store session changed concurrently (e.g. STORE_AUTO_RENEWAL), while
				// Native session is unchanged and live Storage quota succeeded. Drop the
				// stale Subscription reading and persist live Storage/Plans safely without
				// binding an outdated StoreVersion.
				result.Subscription = applenative.ICloudSubscriptionInfo{}
				result.deriveEffectiveStorage()
				storeVersionValid = false
				break
			}
			return PlusOverview{}, store.ErrNativeAccountChanged
		}
		at := s.now().UTC()
		result.ObservedAt = &at
		if repo, ok := s.repo.(plusSnapshotRepository); ok && (result.Storage.Available || (storeVersionValid && result.Subscription.Checked)) {
			saveGeneration := generation
			shouldSave := true
			if reconciled {
				if !result.Storage.Available {
					shouldSave = false
				} else {
					newGen, genErr := repo.GetApplePlusSnapshotGeneration(workCtx, id)
					if genErr != nil {
						return result, genErr
					}
					if newGen != generation+1 {
						shouldSave = false
					} else {
						saveGeneration = newGen
					}
				}
			}
			if shouldSave {
				compact := compactPlusSnapshot{Storage: result.Storage, Plans: result.Plans}
				saveStoreVersion := ""
				saveStoreCipher := ""
				if storeVersionValid {
					compact.Subscription = result.Subscription
					saveStoreVersion = plusVersion(commerce.Ciphertext, commerce.Status)
					saveStoreCipher = commerce.Ciphertext
				}
				body, err := json.Marshal(compact)
				if err != nil {
					return result, err
				}
				defer clear(body)
				if len(body) >= 4096 {
					return result, errors.New("compact subscription snapshot exceeds limit")
				}
				row := store.ApplePlusSnapshot{AccountID: id, Generation: saveGeneration, AppleID: accountAppleLoginID(account), ProxyRevision: proxyRevision(account), NativeVersion: plusVersion(native.SessionCiphertext, native.Status), StoreVersion: saveStoreVersion, JSON: string(body), ObservedAt: at}
				if err := repo.SaveApplePlusSnapshot(workCtx, row, native.SessionCiphertext, saveStoreCipher); err != nil {
					return result, err
				}
				s.notifyRuntimePlanChanged(id)
			}
		}
		return result, nil
	}
	var (
		result PlusOverview
		err    error
	)
	if interactive {
		waitCtx, waitCancel := context.WithTimeout(ctx, plusInteractiveWaitTimeout)
		defer waitCancel()
		result, err = s.plusRefresh.doBounded(waitCtx, id, func() (PlusOverview, error) {
			return runRefresh(context.WithoutCancel(ctx))
		})
		if errors.Is(err, ErrOverviewBusy) || (errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil) {
			if cached, cacheErr := s.cachedPlusOverview(ctx, id, adminID); cacheErr == nil {
				return cached, nil
			}
		}
	} else {
		result, err = s.plusRefresh.do(ctx, id, func() (PlusOverview, error) {
			return runRefresh(ctx)
		})
	}
	if err == nil {
		result.Cached = false
		s.fillPlusMarket(&result)
		err = s.applyPlusCapabilities(ctx, id, &result)
	}
	return result, err
}

func (s *Service) cachedPlusOverview(ctx context.Context, id, adminID int64) (PlusOverview, error) {
	result := PlusOverview{Cached: true, StoreSession: storeSessionDTO(store.AppleStoreSession{}), Plans: applenative.StoragePlans{Items: []applenative.StoragePlan{}}, AvailableActions: []string{}}
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return result, err
	}
	if !sameNativeAccount(account, account) {
		return result, ErrAccountUnavailable
	}
	native, err := s.repo.GetNativeSession(ctx, id)
	if err != nil && !readinessMissing(err) {
		return result, err
	}
	commerce, err := s.repo.GetAppleStoreSession(ctx, id)
	if err != nil && !readinessMissing(err) {
		return result, err
	}
	if strings.EqualFold(commerce.AppleID, accountAppleLoginID(account)) {
		result.StoreSession = storeSessionDTO(commerce)
		result.sourceStore = commerce
	}
	result.sourceNative = native
	result.NativeAuthenticated = native.Status == "authenticated" && strings.EqualFold(native.AppleID, accountAppleLoginID(account))
	result.RecentAttempts, err = s.repo.ListApplePurchases(ctx, id, adminID, accountAppleLoginID(account))
	if err != nil {
		return result, err
	}
	if repo, ok := s.repo.(plusSnapshotRepository); ok {
		row, err := repo.GetApplePlusSnapshot(ctx, id)
		if err != nil && !readinessMissing(err) {
			return result, err
		}
		if err == nil && strings.EqualFold(row.AppleID, accountAppleLoginID(account)) && row.ProxyRevision == proxyRevision(account) && row.NativeVersion == plusVersion(native.SessionCiphertext, native.Status) && len(row.JSON) < 4096 {
			var compact compactPlusSnapshot
			if json.Unmarshal([]byte(row.JSON), &compact) == nil {
				// Decouple Native quota/plans from Store subscription version so Store
				// auto-renewals never wipe out live storage capacity readings.
				result.Storage, result.Plans = compact.Storage, compact.Plans
				if row.StoreVersion != "" && row.StoreVersion == plusVersion(commerce.Ciphertext, commerce.Status) {
					result.Subscription = compact.Subscription
				}
				if result.Storage.Available || result.Subscription.Checked {
					at := row.ObservedAt
					result.ObservedAt = &at
				}
			}
		}
	}
	if err := s.plusFamilyResponse(ctx, &result, account); err != nil {
		return result, err
	}
	result.deriveEffectiveStorage()
	if err := s.applyPlusCapabilities(ctx, id, &result); err != nil {
		return result, err
	}
	s.fillPlusMarket(&result)
	return result, nil
}

func (s *Service) fillPlusMarket(result *PlusOverview) {
	result.StorefrontRegion, result.StorefrontCurrency = applenative.StorefrontMarket(result.StoreSession.StoreFront)
	if result.StoreSession.Status == "authenticated" && result.StoreSession.BalanceKnown && result.StoreSession.BalanceDisplay != "" {
		result.BalanceDisplay = result.StoreSession.BalanceDisplay
		result.BalanceKnown = true
		if result.StoreSession.BalanceObservedAt != nil {
			observedAt := result.StoreSession.BalanceObservedAt.UTC()
			result.BalanceObservedAt = &observedAt
		} else {
			result.BalanceObservedAt = nil
		}
		return
	}
	clearPlusBalance(result)
}

func clearPlusBalance(result *PlusOverview) {
	if result == nil {
		return
	}
	result.StoreSession.BalanceDisplay = ""
	result.StoreSession.BalanceKnown = false
	result.StoreSession.BalanceObservedAt = nil
	result.BalanceDisplay = ""
	result.BalanceKnown = false
	result.BalanceObservedAt = nil
}

func (s *Service) refreshLatestStoreSession(ctx context.Context, accountID int64, result *PlusOverview) {
	if s == nil || s.repo == nil || result == nil {
		return
	}
	prevStoreVersion := plusVersion(result.sourceStore.Ciphertext, result.sourceStore.Status)
	recompute := func(account domain.Account) {
		s.fillPlusMarket(result)
		if capErr := s.applyPlusCapabilities(ctx, accountID, result); capErr != nil {
			slog.WarnContext(ctx, "recompute plus capabilities after store refresh failed", "account_id", accountID, "error", capErr)
			native := "login_required"
			if result.NativeAuthenticated {
				native = "authenticated"
			}
			result.AccountRole = savedFamilyRole(account.AccountRole)
			result.Capabilities = calculateFamilyCapabilitiesWithCapacity(account, native, result.FamilySnapshot, *result, organizerCapacitySummary{})
			result.updateAvailableActions()
		}
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		slog.WarnContext(ctx, "refresh latest Apple Store session skipped: get account failed", "account_id", accountID, "error", err)
		return
	}
	latest, err := s.repo.GetAppleStoreSession(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		result.StoreSession = storeSessionDTO(store.AppleStoreSession{})
		result.sourceStore = store.AppleStoreSession{}
		result.Subscription = applenative.ICloudSubscriptionInfo{}
		result.deriveEffectiveStorage()
		recompute(account)
		return
	}
	if err != nil {
		slog.WarnContext(ctx, "refresh latest Apple Store session skipped: read store session failed", "account_id", accountID, "error", err)
		return
	}
	if !strings.EqualFold(latest.AppleID, accountAppleLoginID(account)) {
		result.StoreSession = storeSessionDTO(store.AppleStoreSession{})
		result.sourceStore = store.AppleStoreSession{}
		result.Subscription = applenative.ICloudSubscriptionInfo{}
		result.deriveEffectiveStorage()
		recompute(account)
		return
	}
	if plusVersion(latest.Ciphertext, latest.Status) != prevStoreVersion {
		// Store session rotated or changed status after subscription was fetched
		// (e.g. concurrent renewal or expiry stripped stale subscription in DB).
		// Drop the stale in-memory subscription so this response matches DB truth.
		result.Subscription = applenative.ICloudSubscriptionInfo{}
		result.deriveEffectiveStorage()
	}
	prevExpiredCode := ""
	if result.StoreSession.Status == "expired" {
		prevExpiredCode = result.StoreSession.LastErrorCode
	}
	dto := storeSessionDTO(latest)
	if dto.Status == "expired" && dto.LastErrorCode == "" && prevExpiredCode != "" {
		dto.LastErrorCode = prevExpiredCode
	}
	result.StoreSession = dto
	result.sourceStore = latest
	recompute(account)
}

func (result *PlusOverview) updateAvailableActions() {
	result.AvailableActions = []string{}
	if savedFamilyRole(result.AccountRole) == domain.AccountRoleMember {
		return
	}
	if result.StoreSession.Status != "authenticated" {
		return
	}
	sub := result.Subscription
	if sub.StorageBytes() != 0 && !sub.IsBundle {
		if sub.Cancellable && sub.DowngradeBlockedReason == "" {
			result.AvailableActions = append(result.AvailableActions, "downgrade_free")
		}
		if sub.Resumable50GB {
			result.AvailableActions = append(result.AvailableActions, "resume_50gb")
		}
	}
	if sub.Checked && !sub.Present && result.Storage.PaidBytes == 0 {
		seen := make(map[string]bool)
		for _, p := range result.Plans.Items {
			if !p.SupportedForPurchase || seen[p.ID] || p.Bytes == 0 || p.Bytes != applenative.StorageOfferBytes(p.ID) {
				continue
			}
			seen[p.ID] = true
			switch p.Bytes {
			case applenative.Bytes50GB:
				result.AvailableActions = append(result.AvailableActions, "subscribe_50gb")
			case applenative.Bytes200GB:
				result.AvailableActions = append(result.AvailableActions, "subscribe_200gb")
			case applenative.Bytes2TB:
				result.AvailableActions = append(result.AvailableActions, "subscribe_2tb")
			}
		}
	}
}
