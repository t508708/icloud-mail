package applefamily

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

var (
	ErrMemberPurchaseForbidden = errors.New("MEMBER_PURCHASE_FORBIDDEN")
	ErrPurchaseInput           = errors.New("APPLE_PURCHASE_INVALID_INPUT")
	ErrStoreAuthRequired       = errors.New("STORE_SESSION_REQUIRED")
	ErrPurchaseIdentity        = errors.New("APPLE_STORE_ACCOUNT_MISMATCH")
	ErrAlreadySubscribed       = errors.New("SUBSCRIPTION_ALREADY_ACTIVE")
	ErrPriceChanged            = errors.New("APPLE_PURCHASE_PRICE_CHANGED")
	ErrCancelNotActive         = errors.New("APPLE_AUTO_RENEW_NOT_ACTIVE")
	purchaseKeyPattern         = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	termsVersionPattern        = regexp.MustCompile(`^[0-9]{1,16}$`)
)

const (
	purchaseExecutionTimeout    = 90 * time.Second
	purchaseReconciliationGrace = 2 * time.Minute
)

type skipStoreJITKey struct{}

type PlusOverview struct {
	GiftCardHistory        []store.AppleGiftCardSummary       `json:"gift_card_history,omitempty"`
	AccountRole            string                             `json:"account_role,omitempty"`
	Capabilities           *FamilyCapabilities                `json:"capabilities,omitempty"`
	NativeAuthenticated    bool                               `json:"native_authenticated"`
	Storage                applenative.StorageInfo            `json:"storage"`
	Plans                  applenative.StoragePlans           `json:"plans"`
	StoreSession           StoreSession                       `json:"store_session"`
	Subscription           applenative.ICloudSubscriptionInfo `json:"subscription"`
	RecentAttempts         []store.ApplePurchaseAttempt       `json:"recent_attempts"`
	EffectiveTier          string                             `json:"effective_tier"`
	EffectiveSource        string                             `json:"effective_source"`
	BillingStatus          string                             `json:"billing_status"`
	BillingStatusEN        string                             `json:"billing_status_en"`
	NextBillingAt          string                             `json:"next_billing_at,omitempty"`
	BillingDayLabel        string                             `json:"billing_day_label"`
	BillingDayLabelEN      string                             `json:"billing_day_label_en"`
	PoolQuotaRelation      string                             `json:"pool_quota_relation"`
	PoolQuotaRelationEN    string                             `json:"pool_quota_relation_en"`
	StorageSource          string                             `json:"storage_source,omitempty"`
	StorageSourceLabel     string                             `json:"storage_source_label,omitempty"`
	StorageSourceLabelEN   string                             `json:"storage_source_label_en,omitempty"`
	CanSwitchStorageSource bool                               `json:"can_switch_storage_source"`
	Note                   string                             `json:"note,omitempty"`
	FamilySnapshot         *domain.FamilySnapshot             `json:"family_snapshot,omitempty"`
	AvailableActions       []string                           `json:"available_actions"`
	StorefrontRegion       string                             `json:"storefront_region,omitempty"`
	StorefrontCurrency     string                             `json:"storefront_currency,omitempty"`
	BalanceDisplay         string                             `json:"balance_display,omitempty"`
	BalanceKnown           bool                               `json:"balance_known"`
	BalanceObservedAt      *time.Time                         `json:"balance_observed_at,omitempty"`
	Cached                 bool                               `json:"cached"`
	ObservedAt             *time.Time                         `json:"observed_at,omitempty"`
	sourceNative           domain.NativeSession
	sourceStore            store.AppleStoreSession
	purchaseReconciled     bool
}

func (s *Service) refreshPlusOverview(ctx context.Context, accountID, adminID int64, refresh bool) (PlusOverview, error) {
	read := func() (PlusOverview, error) {
		readCtx, releaseLifecycle, err := s.enterLifecycleContext(ctx)
		if err != nil {
			return PlusOverview{}, err
		}
		defer releaseLifecycle()
		s.challengeMu.Lock()
		closed := s.closed
		s.challengeMu.Unlock()
		if closed {
			return PlusOverview{}, ErrAccountUnavailable
		}
		return s.loadPlusOverviewOnce(readCtx, accountID, adminID, refresh)
	}
	result, err := read()
	if errors.Is(err, applenative.ErrNativeSessionExpired) {
		if current, readErr := s.repo.GetNativeSession(ctx, accountID); readErr == nil {
			if healErr := s.recoverNativeSession(ctx, accountID, current.SessionCiphertext); healErr == nil {
				result, err = read()
			}
		}
	}
	needsStoreJIT := ctx.Value(skipStoreJITKey{}) != accountID &&
		((err != nil && storeMaintenanceTransient(err)) ||
			(err == nil && result.AccountRole != domain.AccountRoleMember && result.StoreSession.Status != "authenticated"))
	if needsStoreJIT && !s.storeAutoCircuitOpen(ctx, accountID) {
		interactive := adminID > 0 && ctx.Value(storeMaintenanceKey{}) != accountID
		if !interactive {
			if s.ensureStoreSessionAuto(ctx, accountID, adminID, true) {
				return read()
			}
			return result, err
		}
		lifecycleCtx, releaseLifecycle, lcErr := s.enterLifecycleContext(s.backgroundContext())
		if lcErr != nil {
			return result, err
		}
		s.challengeMu.Lock()
		closed := s.closed
		s.challengeMu.Unlock()
		if closed {
			releaseLifecycle()
			return result, err
		}
		// When live storage quota has already been fetched, never block the interactive
		// refresh for 15s waiting on Store JIT sign-in (which previously exceeded the
		// interactive wait timeout and discarded live storage back to an empty cache).
		alreadyHasLiveStorage := err == nil && result.Storage.Available
		done := make(chan bool, 1)
		go func() {
			defer releaseLifecycle()
			jitCtx, jitCancel := context.WithTimeout(lifecycleCtx, 105*time.Second)
			ok := s.ensureStoreSessionAuto(jitCtx, accountID, adminID, true)
			if ok {
				readyCtx, readyCancel := context.WithTimeout(jitCtx, 5*time.Second)
				_, _ = s.GetAccountReadiness(readyCtx, accountID)
				readyCancel()
			}
			jitCancel()
			done <- ok
			// Keep the follow-up LoadPlusOverview inside releaseLifecycle(), wait for
			// the originating refresh flight to exit first, and only then derive an
			// independent 45s timeout from lifecycleCtx (which holds the re-entrant
			// lifecyclePermit and cancels only on Service.Close) so slow auto-login or
			// flight wait time never starves the follow-up refresh budget.
			if ok && alreadyHasLiveStorage && lifecycleCtx.Err() == nil {
				waitCtx, waitCancel := context.WithTimeout(lifecycleCtx, 60*time.Second)
				s.plusRefresh.waitCurrentFlight(waitCtx, accountID)
				waitCancel()
				if lifecycleCtx.Err() == nil {
					followCtx, followCancel := context.WithTimeout(
						context.WithValue(context.WithValue(lifecycleCtx, storeMaintenanceKey{}, accountID), skipStoreJITKey{}, accountID),
						45*time.Second,
					)
					_, _ = s.LoadPlusOverview(followCtx, accountID, 0, true)
					followCancel()
				}
			}
		}()
		if alreadyHasLiveStorage {
			return result, nil
		}
		waitForJIT := 12 * time.Second
		if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
			remaining := time.Until(deadline) - 3*time.Second
			if remaining <= 0 {
				return result, err
			}
			if remaining < waitForJIT {
				waitForJIT = remaining
			}
		}
		timer := time.NewTimer(waitForJIT)
		defer timer.Stop()
		select {
		case ok := <-done:
			if ok {
				return read()
			}
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	return result, err
}

func (s *Service) loadPlusOverviewOnce(ctx context.Context, accountID, adminID int64, refresh bool) (PlusOverview, error) {
	result := PlusOverview{StoreSession: storeSessionDTO(store.AppleStoreSession{}),
		Plans: applenative.StoragePlans{Items: []applenative.StoragePlan{}}}
	var original domain.Account
	err := func() error {
		account, err := s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		original = account
		result.AccountRole = savedFamilyRole(account.AccountRole)
		result.RecentAttempts, err = s.repo.ListApplePurchases(ctx, account.ID, adminID, accountAppleLoginID(account))
		if err != nil {
			return err
		}
		if !sameNativeAccount(account, account) {
			return nil
		}
		var unresolved store.ApplePurchaseAttempt
		if refresh {
			unresolved, err = s.repo.GetUnresolvedApplePurchase(ctx, account.ID, accountAppleLoginID(account))
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		row, err := s.repo.GetAppleStoreSession(ctx, accountID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err == nil && strings.EqualFold(row.AppleID, accountAppleLoginID(account)) {
			result.StoreSession = storeSessionDTO(row)
		}
		result.sourceStore = row
		native, nativeErr := s.repo.GetNativeSession(ctx, accountID)
		result.sourceNative = native
		if nativeErr != nil && !errors.Is(nativeErr, store.ErrNotFound) {
			return nativeErr
		}
		var storeDSID string
		var observedAt time.Time
		if result.StoreSession.Status == "authenticated" {
			client, identity, err := s.openStoreCommerce(ctx, account, row, true)
			if err == nil {
				defer client.Close()
				defer func() { identity = applenative.StoreIdentity{} }()
				if err := s.addNativeStoreBridge(account, native, &identity); err != nil {
					return err
				}
				observedAt = s.now()
				result.Subscription, err = callAccountEgress(ctx, s, account, func(ctx context.Context) (applenative.ICloudSubscriptionInfo, error) {
					return client.ReadICloudSubscription(ctx, identity)
				})
				if err == nil {
					storeDSID = identity.Secrets.DSID
				}
				if refresh && (err == nil || errors.Is(err, applenative.ErrSubscriptionUnavailable)) {
					// 竞态保护：在发起 ReadAccountBalance 前记录观测时间，避免同秒或并发核销被旧快照覆写。
					balObservedAt := s.now().UTC()
					balTimeout := 10 * time.Second
					canFetchBalance := ctx.Err() == nil
					if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
						remaining := time.Until(deadline)
						if remaining < 4*time.Second {
							canFetchBalance = false
						} else if remaining < balTimeout {
							balTimeout = remaining
						}
					}
					if canFetchBalance {
						balCtx, balCancel := context.WithTimeout(ctx, balTimeout)
						bal, balErr := callAccountEgress(balCtx, s, account, func(ctx context.Context) (applenative.AccountBalanceResult, error) {
							return client.ReadAccountBalance(ctx, identity)
						})
						balCancel()
						if balErr == nil && bal.Known && bal.Display != "" {
							client.SetBalanceSnapshot(bal.Display, true, balObservedAt)
						} else if balErr != nil {
							slog.WarnContext(ctx, "refresh Apple Store account balance failed; keeping cached snapshot",
								"account_id", account.ID,
								"error_code", plusPurchaseCode(balErr))
						} else {
							slog.DebugContext(ctx, "refresh Apple Store account balance unknown; keeping cached snapshot",
								"account_id", account.ID)
						}
					}
				}
				if !errors.Is(err, applenative.ErrStoreExpired) {
					s.persistStoreFrameworkState(ctx, account, client, row, identity.GUID)
					if balDisp, balKnown, balObs := client.BalanceSnapshot(); balKnown && balDisp != "" {
						result.StoreSession.BalanceDisplay = balDisp
						result.StoreSession.BalanceKnown = true
						if !balObs.IsZero() {
							obs := balObs.UTC()
							result.StoreSession.BalanceObservedAt = &obs
						} else {
							result.StoreSession.BalanceObservedAt = nil
						}
					}
				}
			}
			if err != nil {
				result.Subscription.Error = plusReadMessage(err)
				if errors.Is(err, applenative.ErrStoreExpired) {
					if err := s.repo.ExpireAppleStoreSession(ctx, row); err != nil {
						return err
					}
					result.StoreSession.Status = "expired"
					result.StoreSession.LastErrorCode = applenative.ErrStoreExpired.Error()
					clearPlusBalance(&result)
					result.sourceStore.Status = "expired"
					result.sourceStore.Ciphertext = ""
				}
				if storeMaintenanceTransient(err) {
					return err
				}
			}
		}
		if errors.Is(nativeErr, store.ErrNotFound) {
			return nil
		}
		result.NativeAuthenticated = native.Status == "authenticated" && strings.EqualFold(native.AppleID, accountAppleLoginID(account))
		if !result.NativeAuthenticated {
			return nil
		}
		connection, err := callAccountEgress(ctx, s, account, func(ctx context.Context) (*familyConnection, error) {
			return s.openFamily(ctx, accountID)
		})
		if err != nil {
			result.Storage.Error = plusReadMessage(err)
			if errors.Is(err, applenative.ErrNativeSessionExpired) {
				return err
			}
			return nil
		}
		defer connection.close()
		result.sourceNative = connection.session
		storage := s.plusStorage(connection)
		defer func() { storage.Close() }()
		result.Storage, err = callAccountEgress(ctx, s, account, func(ctx context.Context) (applenative.StorageInfo, error) {
			return storage.FetchStorageInfo(ctx)
		})
		previousState := unresolved.State
		unresolved.AccountEmail = account.Email
		if err == nil && result.Storage.Available && unresolved.Key != "" &&
			storeDSID != "" && storeDSID == connection.secrets.DSID &&
			reconcilePlusPurchase(&unresolved, result.Subscription, result.Storage, observedAt) {
			if err := s.repo.ReconcileApplePurchase(ctx, unresolved, previousState, proxyRevision(account)); err != nil {
				return err
			}
			result.purchaseReconciled = true
			result.RecentAttempts, err = s.repo.ListApplePurchases(ctx, account.ID, adminID, accountAppleLoginID(account))
			if err != nil {
				return err
			}
		}
		if err != nil {
			result.Storage.Error = plusReadMessage(err)
			if errors.Is(err, applenative.ErrNativeSessionExpired) {
				return err
			}
			if isPlusRateLimitedError(err) {
				return nil
			}
		}
		plans, err := callAccountEgress(ctx, s, account, func(ctx context.Context) (applenative.StoragePlans, error) {
			return storage.FetchPlanInfo(ctx)
		})
		if err != nil {
			result.Plans.Error = plusReadMessage(err)
			if errors.Is(err, applenative.ErrNativeSessionExpired) {
				return err
			}
		} else {
			result.Plans = plans
			result.Plans.Items = []applenative.StoragePlan{}
			for _, plan := range plans.Items {
				if plan.Bytes > 0 && plan.Bytes == applenative.StorageOfferBytes(plan.ID) {
					result.Plans.Items = append(result.Plans.Items, plan)
				}
			}
		}
		return nil
	}()
	if err == nil {
		if account, readErr := s.repo.GetAccount(ctx, accountID); readErr != nil {
			err = readErr
		} else if !sameNativeAccount(original, account) {
			err = ErrAccountUnavailable
		} else {
			err = s.plusFamilyResponse(ctx, &result, account)
		}
	}
	result.deriveEffectiveStorage()
	s.fillPlusMarket(&result)
	if err == nil {
		err = s.applyPlusCapabilities(ctx, accountID, &result)
	}
	return result, err
}

// Native credentials are request-local and never become part of the Store row.
func (s *Service) addNativeStoreBridge(account domain.Account, native domain.NativeSession, identity *applenative.StoreIdentity) error {
	if native.Status != "authenticated" || !strings.EqualFold(native.AppleID, accountAppleLoginID(account)) {
		return nil
	}
	secrets, err := s.cipher.DecryptNativeSession(account.ID, native.SessionCiphertext, accountAppleLoginID(account))
	defer func() {
		clear(secrets.GSTokens)
		if secrets.GSAAppSession != nil {
			secrets.GSAAppSession.Clear()
		}
		secrets = domain.NativeSessionSecrets{}
	}()
	if err != nil {
		return err
	}
	bridgeNativeStoreIdentity(account, native, secrets, identity)
	return nil
}

func bridgeNativeStoreIdentity(account domain.Account, native domain.NativeSession, secrets domain.NativeSessionSecrets, identity *applenative.StoreIdentity) bool {
	if native.AccountID != account.ID || native.Status != "authenticated" ||
		!strings.EqualFold(native.AppleID, accountAppleLoginID(account)) ||
		!strings.EqualFold(secrets.AppleID, accountAppleLoginID(account)) ||
		!strings.EqualFold(identity.AppleID, accountAppleLoginID(account)) ||
		secrets.DSID != "" && identity.Secrets.DSID != "" && secrets.DSID != identity.Secrets.DSID {
		return false
	}
	identity.MMEAuthToken, identity.ADSID, identity.StorageBuyToken = secrets.MMEAuthToken, secrets.ADSID, secrets.GSTokens[applenative.TokenStorageBuy]
	return true
}

func (result *PlusOverview) deriveEffectiveStorage() {
	result.EffectiveTier, result.EffectiveSource = "unknown", "unknown"
	if result.Storage.Available {
		result.EffectiveTier, result.EffectiveSource = "free_5gb", "free"
	}
	capacity := max(result.Storage.TotalBytes, result.Storage.PaidBytes)
	family := result.FamilySnapshot
	if family != nil {
		result.StorageSource = family.StorageSource
		result.StorageSourceLabel = family.StorageSourceLabel
		result.StorageSourceLabelEN = family.StorageSourceLabelEN
		result.CanSwitchStorageSource = family.CanSwitchStorageSource
	}
	if family != nil && family.StorageParticipating && family.StorageEnabled && family.StorageAvailable && family.StorageBytes > 0 {
		capacity = max(capacity, uint64(family.StorageBytes))
	}
	if capacity >= applenative.Bytes50GB || result.Subscription.Present {
		result.EffectiveTier = "plus_50gb"
		if capacity > applenative.Bytes50GB || result.Subscription.Present && subscriptionHigherTier(result.Subscription.StorageAmount) {
			result.EffectiveTier = "plus_higher"
		}
		switch {
		case result.Subscription.Present && result.Subscription.IsBundle:
			result.EffectiveSource = "apple_one"
		case result.Subscription.Present:
			result.EffectiveSource = "direct_subscription"
		case family != nil && family.Member && !family.Organizer && family.StorageParticipating && family.StorageEnabled && family.StorageAvailable:
			result.EffectiveSource = "family_shared"
		default:
			result.EffectiveSource = "quota_entitlement"
		}
	}
	result.BillingStatus, result.BillingStatusEN = "未订阅", "Not Subscribed"
	switch {
	case result.EffectiveSource == "family_shared":
		result.BillingStatus, result.BillingStatusEN = "家庭共享生效", "Shared via Family"
	case result.Subscription.Present && result.Subscription.AutoRenewEnabled:
		result.BillingStatus, result.BillingStatusEN = "正常有效", "Active"
	case result.Subscription.Present && renewalKnown(result.Subscription):
		result.BillingStatus, result.BillingStatusEN = "当前有效，已停自动续费", "Active until expiry"
	case result.Subscription.Present:
		result.BillingStatus, result.BillingStatusEN = "续费状态待确认", "Renewal status unknown"
	case result.EffectiveSource == "quota_entitlement" && !result.Subscription.Checked:
		result.BillingStatus, result.BillingStatusEN = "配额已生效，续费待同步", "Active quota (billing sync pending)"
	}
	result.NextBillingAt = strings.TrimSpace(result.Subscription.ExpirationDate)
	if result.Subscription.Present && !result.Subscription.AutoRenewEnabled {
		result.NextBillingAt = ""
		result.BillingDayLabel, result.BillingDayLabelEN = "暂无续费日期", "No renewal date"
	} else if result.NextBillingAt != "" {
		result.BillingDayLabel, result.BillingDayLabelEN = "已提供续费日期", "Renewal date provided"
	} else {
		result.BillingDayLabel, result.BillingDayLabelEN = "Apple 托管自动续费（上游未公开具体扣款日）", "Managed by Apple (billing date not exposed upstream)"
	}
	result.PoolQuotaRelation = "个人套餐和家庭共享的容量不叠加"
	result.PoolQuotaRelationEN = "Personal and shared storage capacities do not stack"
}

func subscriptionHigherTier(amount string) bool {
	amount = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(amount), " ", ""))
	return strings.Contains(amount, "TB") || strings.Contains(amount, "200GB")
}

func renewalKnown(sub applenative.ICloudSubscriptionInfo) bool {
	return sub.AutoRenewKnown || sub.Protocol == "ncsub" && (sub.NextRenewalTier == "free_5gb" || sub.NextRenewalTier == "50gb")
}

func cancellationConfirmed(id string, sub applenative.ICloudSubscriptionInfo) bool {
	return sub.Checked && sub.Present && !sub.IsBundle && id != "" && id == sub.SubscriptionID &&
		renewalKnown(sub) && !sub.AutoRenewEnabled
}

func subscriptionMatchesOrder(a store.ApplePurchaseAttempt, sub applenative.ICloudSubscriptionInfo) bool {
	size := applenative.StorageOfferBytes(a.OfferName)
	idMatches := a.SubscriptionID == "" || a.SubscriptionID == sub.SubscriptionID ||
		(sub.Protocol == "speedysub" && strings.HasPrefix(a.SubscriptionID, "ncsub-"))
	if sub.SubscriptionID == "" || !idMatches ||
		sub.IsBundle || !sub.AutoRenewEnabled || sub.StorageBytes() != size ||
		!applenative.SupportedStorageOffer(a.OfferName, a.Currency, size, a.PriceMinor) {
		return false
	}
	switch sub.Protocol {
	case "speedysub":
		return sub.AutoRenewKnown && sub.PriceKnown && sub.PriceMinor == a.PriceMinor && sub.Currency == a.Currency
	case "ncsub":
		return sub.Present && (!sub.AutoRenewKnown || sub.AutoRenewEnabled) && (!sub.PriceKnown || (sub.PriceMinor == a.PriceMinor && sub.Currency == a.Currency))
	default:
		return false
	}
}

func reconcilePlusPurchase(attempt *store.ApplePurchaseAttempt, sub applenative.ICloudSubscriptionInfo, quota applenative.StorageInfo, observedAt time.Time) bool {
	pastGrace := observedAt.Sub(attempt.UpdatedAt) >= purchaseReconciliationGrace
	// A pending row may still be owned by a request in another API process.
	if !sub.Checked || (attempt.State == "pending" && !pastGrace) {
		return false
	}
	switch attempt.Action {
	case "subscribe":
		if subscriptionMatchesOrder(*attempt, sub) {
			if !paidStorageConfirmed(quota, sub.StorageBytes()) {
				return false
			}
			attempt.State, attempt.SubscriptionID = "completed", sub.SubscriptionID
			attempt.QuotaVerified = true
		} else if !pastGrace {
			return false
		}
	case "cancel_auto_renew":
		if cancellationConfirmed(attempt.SubscriptionID, sub) {
			attempt.State = "completed"
		} else if !pastGrace {
			return false
		}
	case "resume_auto_renew":
		if sub.Matches50GB(attempt.Currency) && sub.AutoRenewEnabled && !sub.IsBundle {
			attempt.State, attempt.SubscriptionID = "completed", sub.SubscriptionID
		} else if !pastGrace {
			return false
		}
	default:
		return false
	}
	if attempt.State == "unknown" {
		return false
	}
	attempt.ErrorCode, attempt.ErrorMessage = "", ""
	if attempt.State != "completed" {
		attempt.State, attempt.ErrorCode = "unknown", "VERIFICATION_NOT_CONFIRMED"
		attempt.ErrorMessage = "刷新后未读到交易生效的结果"
		attempt.QuotaVerified = false
	}
	return true
}

func paidStorageConfirmed(info applenative.StorageInfo, size uint64) bool {
	return info.Available && size > 0 && info.PaidBytes >= size
}

func plusReadMessage(err error) string {
	switch {
	case errors.Is(err, ErrEgressOpen):
		return "当前出口暂时暂停请求，请稍后再试"
	case errors.Is(err, applenative.ErrRateLimited):
		return "Apple 请求过于频繁，请稍后再试"
	case errors.Is(err, applenative.ErrStoreExpired):
		return "Store 会话已失效，请重新登录"
	case errors.Is(err, applenative.ErrNativeSessionExpired):
		return "Apple 原生会话已失效，请重新登录"
	default:
		var storageError *applenative.StorageUpstreamError
		if errors.As(err, &storageError) {
			switch storageError.Stage {
			case "plan-decode":
				return "Apple 套餐页面未返回完整、同一地区的报价"
			case "configuration", "endpoint":
				return "Apple 套餐入口缺失或格式异常"
			}
			if storageError.HTTPStatus != 0 {
				return fmt.Sprintf("Apple 套餐请求返回 HTTP %d", storageError.HTTPStatus)
			}
			return "Apple 套餐请求未完成，请稍后再试"
		}
		return "暂未读到 Apple 返回的数据"
	}
}

func (s *Service) plusStorage(connection *familyConnection) *applenative.StorageClient {
	return applenative.NewStorageClient(observeEgressTransport(s.familyHTTPTransport(connection.transport)), s.cfg.NativeTimeout,
		connection.secrets, connection.creds.AnisetteHeaders)
}

func (s *Service) openStoreCommerce(ctx context.Context, account domain.Account, row store.AppleStoreSession, observeReads ...bool) (*applenative.StoreClient, applenative.StoreIdentity, error) {
	if row.Status != "authenticated" || !strings.EqualFold(row.AppleID, accountAppleLoginID(account)) {
		return nil, applenative.StoreIdentity{}, ErrStoreAuthRequired
	}
	secrets, err := s.cipher.DecryptAppleStoreSession(account.ID, row.Ciphertext, accountAppleLoginID(account))
	if err != nil {
		return nil, applenative.StoreIdentity{}, applenative.ErrStoreExpired
	}
	// Purchase submission relies on the standard transport's write tracing.
	storeCtx := context.WithValue(ctx, storeSessionHintContextKey{}, row)
	_ = observeReads
	client, err := s.newStoreClient(storeCtx, account)
	if err != nil {
		return nil, applenative.StoreIdentity{}, err
	}
	client.RestoreCookies(secrets.Cookies)
	if row.FrameworkState != "" {
		_ = client.RestoreFrameworkStateJSON(row.FrameworkState)
	}
	persona := s.resolveAccountStorePersona(storeCtx, account)
	return client, applenative.StoreIdentity{Persona: persona, AppleID: accountAppleLoginID(account), GUID: row.GUID, StoreFront: row.StoreFront, Pod: row.Pod, Currency: row.Currency, Secrets: secrets}, nil
}

func isPlusRateLimitedError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, applenative.ErrRateLimited) || errors.Is(err, apple.ErrRateLimited) {
		return true
	}
	var appleErr *apple.Error
	if errors.As(err, &appleErr) && appleErr != nil && appleErr.StatusCode == 429 {
		return true
	}
	var storageErr *applenative.StorageUpstreamError
	return errors.As(err, &storageErr) && storageErr != nil && storageErr.HTTPStatus == 429
}

func (s *Service) persistStoreFrameworkState(ctx context.Context, account domain.Account, client *applenative.StoreClient, beforeRow store.AppleStoreSession, guid string) {
	if client == nil || strings.TrimSpace(guid) == "" {
		return
	}
	unchangedCASRepo, hasUnchangedCAS := s.repo.(storeFrameworkStateUnchangedCASRepository)
	casRepo, hasCAS := s.repo.(storeFrameworkStateCASRepository)
	fwRepo, hasLegacy := s.repo.(storeFrameworkStateRepository)
	if !hasUnchangedCAS && !hasCAS && !hasLegacy {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var beforeFW applenative.StoreFrameworkState
	if strings.TrimSpace(beforeRow.FrameworkState) != "" {
		_ = json.Unmarshal([]byte(beforeRow.FrameworkState), &beforeFW)
	}
	var saveErr error
	lockErr := s.withAccountLock(saveCtx, account.ID, func() error {
		maxAttempts := 1
		if hasUnchangedCAS {
			maxAttempts = 2
		}
		for attempt := 0; attempt < maxAttempts; attempt++ {
			latest, err := s.repo.GetAppleStoreSession(saveCtx, account.ID)
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if latest.Status != "authenticated" ||
				latest.GUID != guid ||
				strings.TrimSpace(latest.Ciphertext) == "" ||
				(beforeRow.Ciphertext != "" && latest.Ciphertext != beforeRow.Ciphertext) ||
				!strings.EqualFold(latest.AppleID, accountAppleLoginID(account)) {
				return nil
			}
			current, err := client.MarshalFrameworkState(guid)
			if err != nil || current == "" || (attempt == 0 && current == beforeRow.FrameworkState) {
				return err
			}
			if latest.FrameworkState != "" {
				var latestFW applenative.StoreFrameworkState
				if json.Unmarshal([]byte(latest.FrameworkState), &latestFW) == nil && latestFW.BalanceKnown && latestFW.BalanceDisplay != "" {
					currentFW := client.ExportFrameworkState(guid)
					currentObserved := currentFW.BalanceObservedAt
					latestIsNewer := !latestFW.BalanceObservedAt.IsZero() &&
						(currentObserved.IsZero() || latestFW.BalanceObservedAt.After(currentObserved))
					dbUnchanged := latest.FrameworkState == beforeRow.FrameworkState
					sameInstantConcurrentBalanceChange := !dbUnchanged &&
						!latestFW.BalanceObservedAt.IsZero() &&
						latestFW.BalanceObservedAt.Equal(currentObserved) &&
						(latestFW.BalanceDisplay != beforeFW.BalanceDisplay || !latestFW.BalanceObservedAt.Equal(beforeFW.BalanceObservedAt))
					if latestIsNewer || sameInstantConcurrentBalanceChange || !currentFW.BalanceKnown {
						client.SetBalanceSnapshot(latestFW.BalanceDisplay, true, latestFW.BalanceObservedAt)
						current, err = client.MarshalFrameworkState(guid)
						if err != nil {
							return err
						}
					}
				}
			}
			if current == latest.FrameworkState {
				return nil
			}
			if hasUnchangedCAS {
				err = unchangedCASRepo.SaveAppleStoreFrameworkStateIfUnchanged(
					saveCtx, account.ID, accountAppleLoginID(account), account.Email,
					latest.GUID, latest.Ciphertext, latest.FrameworkState, current, proxyRevision(account),
				)
				if errors.Is(err, store.ErrNotFound) {
					if attempt == 0 {
						// 跨实例并发冲突，重读合并 1 次再试。
						continue
					}
					return nil
				}
				saveErr = err
				return saveErr
			}
			if hasCAS {
				err = casRepo.SaveAppleStoreFrameworkStateIfMatch(saveCtx, account.ID, accountAppleLoginID(account), account.Email, latest.GUID, latest.Ciphertext, current, proxyRevision(account))
				if errors.Is(err, store.ErrNotFound) {
					// Concurrent logout, expiry, or re-login replaced the session; skip cleanly.
					return nil
				}
				saveErr = err
				return saveErr
			}
			saveErr = fwRepo.SaveAppleStoreFrameworkState(saveCtx, account.ID, accountAppleLoginID(account), account.Email, current, proxyRevision(account))
			return saveErr
		}
		return nil
	})
	if lockErr != nil {
		saveErr = lockErr
	}
	if saveErr != nil {
		slog.WarnContext(ctx, "persisting Apple Store framework state failed", "account_id", account.ID, "error", saveErr)
	}
}

func giftCardStoreRetryable(err error) bool {
	return errors.Is(err, applenative.ErrStoreExpired) || errors.Is(err, ErrStoreAuthRequired) || storeMaintenanceTransient(err)
}

// withGiftCardStoreCommerce performs at most one recovery before any caller's
// irreversible write. Redeem callers deliberately disable operation retries;
// their BeforeWrite hook runs read-only preflight checks and BeforeTransmit
// remains the single claim point immediately before network transmission.
func (s *Service) withGiftCardStoreCommerce(ctx context.Context, account domain.Account, adminID int64, retryOperation bool, operation func(store.AppleStoreSession, *applenative.StoreClient, applenative.StoreIdentity) error) (store.AppleStoreSession, error) {
	var row store.AppleStoreSession
	for attempt := 0; attempt < 2; attempt++ {
		var err error
		row, err = s.repo.GetAppleStoreSession(ctx, account.ID)
		if errors.Is(err, store.ErrNotFound) {
			err = ErrStoreAuthRequired
		}
		if err != nil {
			if attempt == 0 && giftCardStoreRetryable(err) && s.ensureStoreSessionAuto(ctx, account.ID, adminID, true) {
				continue
			}
			return row, err
		}
		commerce, identity, err := s.openStoreCommerce(ctx, account, row)
		if err != nil {
			if attempt == 0 && giftCardStoreRetryable(err) && s.ensureStoreSessionAuto(ctx, account.ID, adminID, true) {
				continue
			}
			return row, s.purchaseStoreError(ctx, row, err)
		}
		opErr := operation(row, commerce, identity)
		if opErr == nil {
			s.persistStoreFrameworkState(ctx, account, commerce, row, identity.GUID)
		}
		commerce.Close()
		identity = applenative.StoreIdentity{}
		if retryOperation && attempt == 0 && giftCardStoreRetryable(opErr) && s.ensureStoreSessionAuto(ctx, account.ID, adminID, true) {
			continue
		}
		return row, opErr
	}
	return row, ErrStoreAuthRequired
}

type SubscribeInput struct {
	Key                  string `json:"idempotency_key"`
	OfferName            string `json:"offer_name"`
	Currency             string `json:"currency"`
	PriceMinor           int64  `json:"price_minor"`
	ConfirmRecurring     bool   `json:"confirm_recurring"`
	ExpectedTermsVersion string `json:"expected_terms_version"`
	AcceptLatestTerms    bool   `json:"accept_latest_terms"`
}

type CancelRenewInput struct {
	Key           string `json:"idempotency_key"`
	ConfirmCancel bool   `json:"confirm_cancel"`
}

type PurchaseOutcome struct {
	store.ApplePurchaseAttempt
	Cancelled         bool                                `json:"cancelled"`
	Subscription      *applenative.ICloudSubscriptionInfo `json:"subscription"`
	writeStarted      bool
	acceptLatestTerms bool
	ExistingPaidBytes uint64 `json:"-"`
}

func (s *Service) SubscribePlus(ctx context.Context, accountID, adminID int64, input SubscribeInput) (PurchaseOutcome, error) {
	if !input.ConfirmRecurring || !applenative.SupportedStorageOffer(input.OfferName, input.Currency, applenative.StorageOfferBytes(input.OfferName), input.PriceMinor) ||
		(input.ExpectedTermsVersion != "" && !termsVersionPattern.MatchString(input.ExpectedTermsVersion)) {
		return PurchaseOutcome{}, ErrPurchaseInput
	}
	return s.runPlusPurchaseWithOptions(ctx, store.ApplePurchaseAttempt{AccountID: accountID, AdminID: adminID, Key: input.Key,
		Action: "subscribe", OfferName: input.OfferName, Currency: input.Currency, PriceMinor: input.PriceMinor, TermsVersion: input.ExpectedTermsVersion}, input.AcceptLatestTerms)
}

type ResumeRenewInput struct {
	Key              string `json:"idempotency_key"`
	ConfirmRecurring bool   `json:"confirm_recurring"`
}

func (s *Service) ResumePlusAutoRenew(ctx context.Context, accountID, adminID int64, input ResumeRenewInput) (PurchaseOutcome, error) {
	if !input.ConfirmRecurring {
		return PurchaseOutcome{}, ErrPurchaseInput
	}
	return s.runPlusPurchase(ctx, store.ApplePurchaseAttempt{AccountID: accountID, AdminID: adminID, Key: input.Key, Action: "resume_auto_renew"})
}

func (s *Service) CancelPlusAutoRenew(ctx context.Context, accountID, adminID int64, input CancelRenewInput) (PurchaseOutcome, error) {
	if !input.ConfirmCancel {
		return PurchaseOutcome{}, ErrPurchaseInput
	}
	return s.runPlusPurchase(ctx, store.ApplePurchaseAttempt{AccountID: accountID, AdminID: adminID, Key: input.Key, Action: "cancel_auto_renew"})
}

func (s *Service) runPlusPurchase(ctx context.Context, input store.ApplePurchaseAttempt) (PurchaseOutcome, error) {
	return s.runPlusPurchaseWithOptions(ctx, input, false)
}

func (s *Service) runPlusPurchaseWithOptions(ctx context.Context, input store.ApplePurchaseAttempt, acceptLatestTerms bool) (PurchaseOutcome, error) {
	if !purchaseKeyPattern.MatchString(input.Key) {
		return PurchaseOutcome{}, ErrPurchaseInput
	}
	ctx, releaseLifecycle, err := s.enterLifecycleContext(ctx)
	if err != nil {
		return PurchaseOutcome{}, err
	}
	defer releaseLifecycle()
	s.challengeMu.Lock()
	closed := s.closed
	s.challengeMu.Unlock()
	if closed {
		return PurchaseOutcome{}, ErrAccountUnavailable
	}
	result := PurchaseOutcome{acceptLatestTerms: acceptLatestTerms}
	ctx, stop := context.WithTimeout(ctx, purchaseExecutionTimeout)
	defer stop()
	var bound domain.Account
	var operationErr error
	reserved, finishOnly, allowHeal, allowNativeHeal := false, false, true, true
	for {
		needsHeal := false
		needsNativeHeal := false
		err := func() error {
			account, err := s.repo.GetAccount(ctx, input.AccountID)
			if err != nil {
				return err
			}
			if savedFamilyRole(account.AccountRole) == domain.AccountRoleMember {
				return ErrMemberPurchaseForbidden
			}
			if !sameNativeAccount(account, account) {
				return ErrAccountUnavailable
			}
			input.AppleID, input.AccountEmail = accountAppleLoginID(account), account.Email
			if !reserved {
				attempt, created, err := s.repo.ReserveApplePurchase(ctx, input, proxyRevision(account))
				if err != nil {
					return err
				}
				result.ApplePurchaseAttempt = attempt
				if !created {
					if attempt.State == "pending" {
						return errors.Join(store.ErrApplePurchaseConflict, store.ErrApplePurchasePending)
					}
					result.Cancelled = attempt.Action == "cancel_auto_renew" && attempt.State == "completed"
					if attempt.SubscriptionID != "" && result.Cancelled {
						result.Subscription = &applenative.ICloudSubscriptionInfo{Checked: true, Present: true, SubscriptionID: attempt.SubscriptionID}
					}
					return nil
				}
				reserved, bound = true, account
			}
			if !finishOnly {
				operationErr = s.checkFamilyAccount(ctx, bound)
				if operationErr == nil {
					operationErr = s.executePlusPurchase(ctx, account, &result)
				}
			}
			if allowNativeHeal && !result.writeStarted && errors.Is(operationErr, applenative.ErrNativeSessionExpired) && !isNativeRecoveryStopLossError(operationErr) {
				needsNativeHeal = true
				return nil
			}
			if allowHeal && !result.writeStarted && (errors.Is(operationErr, applenative.ErrStoreExpired) || errors.Is(operationErr, ErrStoreAuthRequired) || storeMaintenanceTransient(operationErr)) {
				needsHeal = true
				return nil
			}
			return operationErr
		}()
		if needsNativeHeal {
			allowNativeHeal = false
			if recErr := s.EnsureNativeSession(ctx, input.AccountID); recErr != nil {
				operationErr = &applenative.NativeSessionRecoveryError{Cause: recErr}
				finishOnly = true
			}
			continue
		}
		if !needsHeal {
			if reserved {
				return s.finishPlusPurchase(ctx, result, err)
			}
			return result, err
		}
		allowHeal = false
		finishOnly = !s.ensureStoreSessionAuto(ctx, input.AccountID, input.AdminID, true)
	}
}

func (s *Service) finishPlusPurchase(ctx context.Context, result PurchaseOutcome, operationErr error) (PurchaseOutcome, error) {
	if result.State == "pending" {
		result.State = "failed"
	}
	result.ErrorCode = plusPurchaseCode(operationErr)
	if result.State == "verification_pending" {
		result.ErrorMessage = "Apple 尚未确认交易结果，请查看当前订阅和配额"
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	result.ApplePurchaseAttempt.WriteStarted = result.writeStarted
	saved, err := s.repo.FinishApplePurchase(finishCtx, result.ApplePurchaseAttempt)
	if err != nil {
		return result, err
	}
	result.ApplePurchaseAttempt = saved
	if result.State == "verification_pending" {
		return result, nil
	}
	return result, operationErr
}

func plusPurchaseCode(err error) string {
	if err == nil {
		return ""
	}
	for _, known := range []error{ErrAccountUnavailable, ErrAuthRequired, ErrAnisetteNotConfigured, ErrStoreAuthRequired, ErrPurchaseIdentity, ErrFamilyRiskObserveCooldown,
		store.ErrApplePurchaseConflict, store.ErrApplePurchasePending,
		ErrAlreadySubscribed, ErrPriceChanged, ErrCancelNotActive, applenative.ErrStoreExpired, applenative.ErrNativeSessionExpired,
		applenative.ErrSubscriptionUnavailable, applenative.ErrPurchaseTerms, applenative.ErrPurchaseConfirmation,
		applenative.ErrPurchaseRejected, applenative.ErrStoreRejected, applenative.ErrPlansUnavailable,
		applenative.ErrInsufficientBalance, applenative.ErrPaymentRequired, applenative.ErrFamilyBillingRestricted,
		applenative.ErrPurchaseUnconfirmed, applenative.ErrRateLimited, applenative.ErrUpstreamService} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "APPLE_PURCHASE_FAILED"
}

func (s *Service) purchaseStoreError(ctx context.Context, row store.AppleStoreSession, err error) error {
	if errors.Is(err, applenative.ErrStoreExpired) {
		finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if expireErr := s.repo.ExpireAppleStoreSession(finish, row); expireErr != nil {
			return errors.Join(err, expireErr)
		}
	}
	return err
}

func (s *Service) executePlusPurchase(ctx context.Context, account domain.Account, result *PurchaseOutcome) error {
	if err := s.CheckFamilyObserveGuard(ctx, account.ID); err != nil {
		return err
	}
	if err := s.requirePrimaryPurchaseRole(ctx, account.ID); err != nil {
		return err
	}
	row, err := s.repo.GetAppleStoreSession(ctx, account.ID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrStoreAuthRequired
	}
	if err != nil {
		return err
	}
	commerce, identity, err := s.openStoreCommerce(ctx, account, row)
	if err != nil {
		return s.purchaseStoreError(ctx, row, err)
	}
	defer commerce.Close()
	defer func() { identity = applenative.StoreIdentity{} }()
	native, err := s.repo.GetNativeSession(ctx, account.ID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrAuthRequired
	}
	if err == nil && native.Status == "expired" {
		return applenative.ErrNativeSessionExpired
	}
	if err == nil && native.Status != "authenticated" {
		return ErrAuthRequired
	}
	if err != nil {
		return err
	}
	secrets, err := s.cipher.DecryptNativeSession(account.ID, native.SessionCiphertext, accountAppleLoginID(account))
	defer func() {
		clear(secrets.GSTokens)
		if secrets.GSAAppSession != nil {
			secrets.GSAAppSession.Clear()
		}
		secrets = domain.NativeSessionSecrets{}
	}()
	if err != nil || !bridgeNativeStoreIdentity(account, native, secrets, &identity) {
		return ErrPurchaseIdentity
	}
	sub, err := callAccountEgress(ctx, s, account, func(ctx context.Context) (applenative.ICloudSubscriptionInfo, error) {
		return commerce.ReadICloudSubscription(ctx, identity)
	})
	if err != nil {
		return s.purchaseStoreError(ctx, row, err)
	}
	s.persistStoreFrameworkState(ctx, account, commerce, row, identity.GUID)
	result.Subscription = &sub
	var plan applenative.StoragePlan
	var storage *applenative.StorageClient
	if result.Action == "subscribe" {
		if sub.Present {
			result.ExistingPaidBytes = sub.StorageBytes()
			return ErrAlreadySubscribed
		}
		if !sub.Checked {
			return applenative.ErrSubscriptionUnavailable
		}
		connection, err := callAccountEgress(ctx, s, account, func(ctx context.Context) (*familyConnection, error) {
			return s.openFamily(ctx, account.ID)
		})
		if err != nil {
			return err
		}
		defer connection.close()
		if connection.secrets.DSID != identity.Secrets.DSID {
			return ErrPurchaseIdentity
		}
		storage = s.plusStorage(connection)
		defer storage.Close()
		quota, err := callAccountEgress(ctx, s, account, storage.FetchStorageInfo)
		if err != nil {
			return err
		}
		if !quota.Available {
			return applenative.ErrSubscriptionUnavailable
		}
		if quota.PaidBytes > 0 {
			result.ExistingPaidBytes = quota.PaidBytes
			return ErrAlreadySubscribed
		}
		quotes, err := callAccountEgress(ctx, s, account, func(ctx context.Context) (applenative.StoragePlans, error) {
			return storage.FetchPlanInfo(ctx)
		})
		if err != nil {
			return err
		}
		for _, quote := range quotes.Items {
			if quote.ID == result.OfferName && quote.SupportedForPurchase && quote.Currency == result.Currency &&
				quote.PriceMinor == result.PriceMinor && quote.Bytes == applenative.StorageOfferBytes(result.OfferName) {
				plan = quote
			}
		}
		if !plan.SupportedForPurchase || identity.Currency != result.Currency {
			return ErrPriceChanged
		}
	} else if result.Action == "resume_auto_renew" {
		if !sub.Present || sub.AutoRenewEnabled || !sub.Resumable50GB || sub.IsBundle {
			return ErrCancelNotActive
		}
	} else if sub.StorageBytes() == 0 || sub.SubscriptionID == "" || !sub.AutoRenewEnabled || sub.IsBundle {
		return ErrCancelNotActive
	}

	if err := s.checkFamilyAccount(ctx, account); err != nil {
		return err
	}
	eventRecorded := false
	checkPurchaseGuard := func(ctx context.Context) error {
		if err := s.requirePrimaryPurchaseRole(ctx, account.ID); err != nil {
			return err
		}
		if err := s.checkFamilyAccount(ctx, account); err != nil {
			return err
		}
		currentNative, err := s.repo.GetNativeSession(ctx, account.ID)
		if err != nil {
			return err
		}
		currentStore, err := s.repo.GetAppleStoreSession(ctx, account.ID)
		if err != nil {
			return err
		}
		if currentNative.SessionCiphertext != native.SessionCiphertext || currentNative.Status != "authenticated" ||
			currentStore.Ciphertext != row.Ciphertext || currentStore.Status != "authenticated" {
			return store.ErrNativeAccountChanged
		}
		if err := s.CheckFamilyObserveGuard(ctx, account.ID); err != nil {
			return err
		}
		return nil
	}
	commerce.BeforeWrite = checkPurchaseGuard
	commerce.BeforeTransmit = func(ctx context.Context) error {
		if err := checkPurchaseGuard(ctx); err != nil {
			return err
		}
		if !eventRecorded {
			eventRecorded = true
			s.RecordSensitiveBusinessEvent(ctx, account.ID, domain.AntiBanEventKindICloudPlusSub, result.Action)
		}
		// 仅在所有前置准备（含 SAP/Anisette）完成且会话重检通过、真正发包紧前标记 writeStarted。
		result.writeStarted = true
		return nil
	}
	if result.Action == "cancel_auto_renew" {
		result.SubscriptionID = sub.SubscriptionID
	}
	beforeBalDisp, beforeBalKnown, beforeBalObs := commerce.BalanceSnapshot()
	submitOnce := func() error {
		_, err := callAccountEgress(ctx, s, account, func(ctx context.Context) (struct{}, error) {
			if result.Action == "subscribe" {
				return struct{}{}, commerce.SubmitICloudPurchase(ctx, identity, plan, result.TermsVersion)
			}
			if result.Action == "resume_auto_renew" {
				return struct{}{}, commerce.ResumeICloudAutoRenew(ctx, identity, sub)
			}
			return struct{}{}, commerce.CancelICloudAutoRenew(ctx, identity, sub)
		})
		return err
	}
	submitErr := submitOnce()
	if submitErr != nil && result.Action == "subscribe" && result.acceptLatestTerms {
		var termsErr *applenative.PurchaseTermsError
		if errors.As(submitErr, &termsErr) && termsErr != nil {
			latestVersion := strings.TrimSpace(termsErr.Version)
			if latestVersion != "" && termsVersionPattern.MatchString(latestVersion) && latestVersion != result.TermsVersion {
				result.TermsVersion = latestVersion
				submitErr = submitOnce()
			}
		}
	}
	if !errors.Is(submitErr, applenative.ErrStoreExpired) {
		afterBalDisp, afterBalKnown, afterBalObs := commerce.BalanceSnapshot()
		if afterBalKnown && afterBalDisp != "" && (!beforeBalKnown || afterBalDisp != beforeBalDisp || !afterBalObs.Equal(beforeBalObs)) {
			commerce.SetBalanceSnapshot(afterBalDisp, true, s.now().UTC())
			s.persistStoreFrameworkState(ctx, account, commerce, row, identity.GUID)
		}
	}
	if submitErr != nil && !errors.Is(submitErr, applenative.ErrPurchaseUnconfirmed) && !(result.writeStarted && errors.Is(submitErr, applenative.ErrRateLimited)) {
		return s.purchaseStoreError(ctx, row, submitErr)
	}
	result.State = "verification_pending"
	verifyCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer stop()
	if err := s.checkFamilyAccount(verifyCtx, account); err != nil {
		return err
	}
	for read := 0; read < 5; read++ {
		current, err := callAccountEgress(verifyCtx, s, account, func(ctx context.Context) (applenative.ICloudSubscriptionInfo, error) {
			return commerce.ReadICloudSubscription(ctx, identity)
		})
		if err == nil {
			result.Subscription = &current
			if result.Action == "resume_auto_renew" && current.Matches50GB("") && current.AutoRenewEnabled && !current.IsBundle {
				result.State, result.SubscriptionID = "completed", current.SubscriptionID
				return nil
			}
			if result.Action == "cancel_auto_renew" && cancellationConfirmed(sub.SubscriptionID, current) {
				result.State, result.Cancelled, result.SubscriptionID = "completed", true, sub.SubscriptionID
				return nil
			}
			if result.Action == "subscribe" && subscriptionMatchesOrder(result.ApplePurchaseAttempt, current) {
				if current.Protocol != "ncsub" {
					result.SubscriptionID = current.SubscriptionID
				}
				info, err := callAccountEgress(verifyCtx, s, account, func(ctx context.Context) (applenative.StorageInfo, error) {
					return storage.FetchStorageInfo(ctx)
				})
				if err == nil && paidStorageConfirmed(info, plan.Bytes) {
					result.SubscriptionID = current.SubscriptionID
					result.State, result.QuotaVerified = "completed", true
					return nil
				}
				if errors.Is(err, ErrEgressOpen) || errors.Is(err, applenative.ErrRateLimited) || errors.Is(err, applenative.ErrNativeSessionExpired) {
					break
				}
			}
		} else if errors.Is(err, applenative.ErrStoreExpired) {
			_ = s.purchaseStoreError(verifyCtx, row, err)
			break
		} else if errors.Is(err, ErrEgressOpen) || errors.Is(err, applenative.ErrRateLimited) {
			break
		}
		if read < 4 {
			timer := time.NewTimer(2 * time.Second)
			select {
			case <-verifyCtx.Done():
				timer.Stop()
				return verifyCtx.Err()
			case <-timer.C:
			}
		}
	}
	return applenative.ErrPurchaseUnconfirmed
}

func (s *Service) requirePrimaryPurchaseRole(ctx context.Context, accountID int64) error {
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return err
	}
	if savedFamilyRole(account.AccountRole) == domain.AccountRoleMember {
		return ErrMemberPurchaseForbidden
	}
	return nil
}

type giftCardRepository interface {
	PrepareAppleGiftCard(context.Context, store.AppleGiftCardAttempt, int64) (store.AppleGiftCardAttempt, error)
	ConsumeAppleGiftCard(context.Context, store.AppleGiftCardAttempt, int64) (store.AppleGiftCardAttempt, error)
	FinishAppleGiftCard(context.Context, store.AppleGiftCardAttempt) (store.AppleGiftCardAttempt, error)
}

type storeFrameworkStateRepository interface {
	SaveAppleStoreFrameworkState(context.Context, int64, string, string, string, int64) error
}

type storeFrameworkStateCASRepository interface {
	SaveAppleStoreFrameworkStateIfMatch(context.Context, int64, string, string, string, string, string, int64) error
}

type storeFrameworkStateUnchangedCASRepository interface {
	SaveAppleStoreFrameworkStateIfUnchanged(ctx context.Context, accountID int64, appleID, email, guid, ciphertext, expectedFrameworkState, frameworkState string, proxyRevision int64) error
}

type GiftCardPrepareInput struct {
	Key  string `json:"idempotency_key"`
	Code string `json:"code"`
}

type GiftCardPrepareOutcome struct {
	Key            string    `json:"idempotency_key"`
	CodeHint       string    `json:"code_hint"`
	State          string    `json:"state"`
	SubmitURL      string    `json:"submit_url"`
	AccountEmail   string    `json:"account_email,omitempty"`
	BalanceDisplay string    `json:"balance_display,omitempty"`
	Currency       string    `json:"currency,omitempty"`
	ExpiresAt      time.Time `json:"expires_at"`
}

type GiftCardRedeemInput struct {
	Key           string `json:"idempotency_key"`
	Code          string `json:"code"`
	SubmitURL     string `json:"submit_url"`
	ConfirmRedeem bool   `json:"confirm_redeem"`
}

type GiftCardRedeemOutcome struct {
	Key            string     `json:"idempotency_key"`
	CodeHint       string     `json:"code_hint"`
	State          string     `json:"state"`
	ErrorCode      string     `json:"error_code,omitempty"`
	CreditDisplay  string     `json:"credit_display,omitempty"`
	BalanceDisplay string     `json:"balance_display,omitempty"`
	Currency       string     `json:"currency,omitempty"`
	ConsumedAt     *time.Time `json:"consumed_at,omitempty"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

func (s *Service) giftCardHMACKey() ([]byte, error) {
	if s.cipher == nil {
		return nil, ErrAccountUnavailable
	}
	keyID := secure.PrimaryKeyID
	if !s.cipher.HasKey(keyID) {
		keyID = s.cipher.ActiveKeyID()
	}
	fp, err := s.cipher.KeyBindingFingerprint(keyID)
	if err != nil {
		return nil, err
	}
	defer clear(fp[:])
	h := sha256.New()
	_, _ = h.Write([]byte("icloud-api/apple-gift-card-hmac-key/v1\x00"))
	_, _ = h.Write(fp[:])
	return h.Sum(nil), nil
}

func (s *Service) PrepareGiftCardRedeem(ctx context.Context, accountID, adminID int64, input GiftCardPrepareInput) (GiftCardPrepareOutcome, error) {
	codeBytes := []byte(input.Code)
	input.Code = ""
	defer clear(codeBytes)

	if adminID <= 0 || !purchaseKeyPattern.MatchString(input.Key) {
		return GiftCardPrepareOutcome{}, store.ErrAppleGiftCardInput
	}
	if _, err := applenative.NormalizeGiftCardCode(codeBytes); err != nil {
		return GiftCardPrepareOutcome{}, store.ErrAppleGiftCardInput
	}
	repo, ok := s.repo.(giftCardRepository)
	if !ok {
		return GiftCardPrepareOutcome{}, ErrAccountUnavailable
	}
	ctx, releaseLifecycle, err := s.enterLifecycleContext(ctx)
	if err != nil {
		return GiftCardPrepareOutcome{}, err
	}
	defer releaseLifecycle()
	if err := s.requirePrimaryPurchaseRole(ctx, accountID); err != nil {
		return GiftCardPrepareOutcome{}, err
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return GiftCardPrepareOutcome{}, err
	}
	if !sameNativeAccount(account, account) {
		return GiftCardPrepareOutcome{}, ErrAccountUnavailable
	}
	hmacKey, err := s.giftCardHMACKey()
	if err != nil {
		return GiftCardPrepareOutcome{}, err
	}
	defer clear(hmacKey)

	attempt := store.AppleGiftCardAttempt{
		Key:          input.Key,
		AccountID:    account.ID,
		AppleID:      accountAppleLoginID(account),
		AccountEmail: account.Email,
		AdminID:      adminID,
	}
	if err := attempt.BindCode(hmacKey, codeBytes); err != nil {
		return GiftCardPrepareOutcome{}, err
	}
	var prep applenative.GiftCardPrepareResult
	var identity applenative.StoreIdentity
	row, err := s.withGiftCardStoreCommerce(ctx, account, adminID, true, func(_ store.AppleStoreSession, commerce *applenative.StoreClient, current applenative.StoreIdentity) error {
		identity = current
		var callErr error
		prep, callErr = callAccountEgress(ctx, s, account, func(ctx context.Context) (applenative.GiftCardPrepareResult, error) {
			return commerce.PrepareGiftCardRedeem(ctx, current)
		})
		if callErr == nil && prep.BalanceDisplay != "" {
			commerce.SetBalanceSnapshot(prep.BalanceDisplay, true, s.now().UTC())
		}
		return callErr
	})
	if err != nil {
		return GiftCardPrepareOutcome{}, s.purchaseStoreError(ctx, row, err)
	}
	saved, err := repo.PrepareAppleGiftCard(ctx, attempt, proxyRevision(account))
	if err != nil {
		return GiftCardPrepareOutcome{}, err
	}
	currency := prep.Currency
	if currency == "" {
		currency = identity.Currency
	}
	return GiftCardPrepareOutcome{
		Key:            saved.Key,
		CodeHint:       saved.CodeHint,
		State:          saved.State,
		SubmitURL:      prep.SubmitURL,
		AccountEmail:   prep.AccountEmail,
		BalanceDisplay: prep.BalanceDisplay,
		Currency:       currency,
		ExpiresAt:      saved.ExpiresAt,
	}, nil
}

func (s *Service) RedeemGiftCard(ctx context.Context, accountID, adminID int64, input GiftCardRedeemInput) (GiftCardRedeemOutcome, error) {
	codeBytes := []byte(input.Code)
	input.Code = ""
	defer clear(codeBytes)

	if adminID <= 0 || !input.ConfirmRedeem || !purchaseKeyPattern.MatchString(input.Key) || !applenative.ValidGiftCardSubmitURL(input.SubmitURL) {
		return GiftCardRedeemOutcome{}, store.ErrAppleGiftCardInput
	}
	normalizedCode, err := applenative.NormalizeGiftCardCode(codeBytes)
	if err != nil {
		return GiftCardRedeemOutcome{}, store.ErrAppleGiftCardInput
	}
	if err := s.CheckFamilyObserveGuard(ctx, accountID); err != nil {
		return GiftCardRedeemOutcome{}, err
	}
	repo, ok := s.repo.(giftCardRepository)
	if !ok {
		return GiftCardRedeemOutcome{}, ErrAccountUnavailable
	}
	ctx, releaseLifecycle, err := s.enterLifecycleContext(ctx)
	if err != nil {
		return GiftCardRedeemOutcome{}, err
	}
	defer releaseLifecycle()
	if err := s.requirePrimaryPurchaseRole(ctx, accountID); err != nil {
		return GiftCardRedeemOutcome{}, err
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return GiftCardRedeemOutcome{}, err
	}
	if !sameNativeAccount(account, account) {
		return GiftCardRedeemOutcome{}, ErrAccountUnavailable
	}
	hmacKey, err := s.giftCardHMACKey()
	if err != nil {
		return GiftCardRedeemOutcome{}, err
	}
	defer clear(hmacKey)

	attempt := store.AppleGiftCardAttempt{
		Key:          input.Key,
		AccountID:    account.ID,
		AppleID:      accountAppleLoginID(account),
		AccountEmail: account.Email,
		AdminID:      adminID,
	}
	if err := attempt.BindCode(hmacKey, codeBytes); err != nil {
		return GiftCardRedeemOutcome{}, err
	}

	var consumed *store.AppleGiftCardAttempt
	var res applenative.GiftCardRedeemResult
	var identity applenative.StoreIdentity
	row, submitErr := s.withGiftCardStoreCommerce(ctx, account, adminID, false, func(currentRow store.AppleStoreSession, commerce *applenative.StoreClient, current applenative.StoreIdentity) error {
		identity = current
		checkRedeemGuard := func(ctx context.Context) error {
			if err := s.requirePrimaryPurchaseRole(ctx, account.ID); err != nil {
				return err
			}
			if err := s.checkFamilyAccount(ctx, account); err != nil {
				return err
			}
			currentStore, err := s.repo.GetAppleStoreSession(ctx, account.ID)
			if err != nil {
				return err
			}
			if currentStore.Ciphertext != currentRow.Ciphertext || currentStore.Status != "authenticated" ||
				!strings.EqualFold(currentStore.AppleID, attempt.AppleID) {
				return store.ErrNativeAccountChanged
			}
			if err := s.CheckFamilyObserveGuard(ctx, account.ID); err != nil {
				return err
			}
			return nil
		}
		commerce.BeforeWrite = checkRedeemGuard
		commerce.BeforeTransmit = func(ctx context.Context) error {
			if err := checkRedeemGuard(ctx); err != nil {
				return err
			}
			pending, err := repo.ConsumeAppleGiftCard(ctx, attempt, proxyRevision(account))
			if err != nil {
				return err
			}
			consumed = &pending
			s.RecordSensitiveBusinessEvent(ctx, account.ID, domain.AntiBanEventKindGiftCardRedeem, "redeem")
			return nil
		}
		var callErr error
		res, callErr = callAccountEgress(ctx, s, account, func(ctx context.Context) (applenative.GiftCardRedeemResult, error) {
			return commerce.SubmitGiftCardRedeem(ctx, current, input.SubmitURL, normalizedCode)
		})
		if callErr == nil && res.Outcome == "completed" && res.BalanceDisplay != "" {
			commerce.SetBalanceSnapshot(res.BalanceDisplay, true, s.now().UTC())
		}
		return callErr
	})

	if consumed == nil {
		if submitErr == nil {
			submitErr = applenative.ErrStoreRedeemUnconfirmed
		}
		return GiftCardRedeemOutcome{}, s.purchaseStoreError(ctx, row, submitErr)
	}
	finish := *consumed
	switch {
	case submitErr == nil && res.Outcome == "completed":
		finish.State = "completed"
		finish.ErrorCode = ""
	case errors.Is(submitErr, applenative.ErrStoreRedeemConfirmationRequired):
		finish.State = "confirmation_required"
		finish.ErrorCode = "APPLE_GIFT_CARD_CONFIRMATION_REQUIRED"
	case errors.Is(submitErr, applenative.ErrStoreRedeemRejected):
		finish.State = "rejected"
		finish.ErrorCode = "APPLE_GIFT_CARD_REJECTED"
	case errors.Is(submitErr, applenative.ErrStoreExpired):
		_ = s.purchaseStoreError(ctx, row, submitErr)
		finish.State = "failed"
		finish.ErrorCode = "STORE_SESSION_EXPIRED"
	case errors.Is(submitErr, applenative.ErrRateLimited):
		finish.State = "unknown"
		finish.ErrorCode = "APPLE_RATE_LIMITED"
	case errors.Is(submitErr, applenative.ErrStoreRedeemUnavailable):
		finish.State = "failed"
		finish.ErrorCode = "APPLE_GIFT_CARD_FAILED"
	default:
		finish.State = "unknown"
		finish.ErrorCode = "APPLE_GIFT_CARD_RESULT_UNCONFIRMED"
	}

	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	saved, finishErr := repo.FinishAppleGiftCard(finishCtx, finish)
	if finishErr != nil {
		return GiftCardRedeemOutcome{}, finishErr
	}
	currency := res.Currency
	if currency == "" {
		currency = identity.Currency
	}
	return GiftCardRedeemOutcome{
		Key:            saved.Key,
		CodeHint:       saved.CodeHint,
		State:          saved.State,
		ErrorCode:      saved.ErrorCode,
		CreditDisplay:  res.CreditDisplay,
		BalanceDisplay: res.BalanceDisplay,
		Currency:       currency,
		ConsumedAt:     saved.ConsumedAt,
		UpdatedAt:      saved.UpdatedAt,
	}, nil
}
