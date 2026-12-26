package applefamily

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"strings"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
)

func (s *Service) withRecoverableNativeHME(ctx context.Context, id int64, operation func(*applenative.HMEClient) error) error {
	return s.withRecoverableNativeHMEMode(ctx, id, true, operation)
}

func (s *Service) withRecoverableNativeHMERead(ctx context.Context, id int64, operation func(*applenative.HMEClient) error) error {
	return s.withRecoverableNativeHMEMode(ctx, id, false, operation)
}

func (s *Service) withRecoverableNativeHMEMode(ctx context.Context, id int64, writeOp bool, operation func(*applenative.HMEClient) error) error {
	var nonReplayable error
	err := s.WithNativeSessionRecovery(ctx, id, func() error {
		canRetry := true
		err := s.withNativeHMEOnceMode(ctx, id, writeOp, func(client *applenative.HMEClient) error {
			err := operation(client)
			// Accept wrapped ErrNativeSessionExpired (e.g., HME HTTP 401/403) while
			// honoring stop-loss errors; WithNativeSessionRecovery replays at most once.
			canRetry = errors.Is(err, applenative.ErrNativeSessionExpired) && !isNativeRecoveryStopLossError(err)
			return err
		})
		if !canRetry && errors.Is(err, applenative.ErrNativeSessionExpired) {
			nonReplayable = err
			return nil
		}
		return err
	})
	if nonReplayable != nil {
		return nonReplayable
	}
	return err
}

func (s *Service) withNativeHMEOnce(ctx context.Context, accountID int64, operation func(*applenative.HMEClient) error) error {
	return s.withNativeHMEOnceMode(ctx, accountID, true, operation)
}

func (s *Service) withNativeHMEReadOnce(ctx context.Context, accountID int64, operation func(*applenative.HMEClient) error) error {
	return s.withNativeHMEOnceMode(ctx, accountID, false, operation)
}

func (s *Service) withNativeHMEOnceMode(ctx context.Context, accountID int64, writeOp bool, operation func(*applenative.HMEClient) error) (upstreamErr error) {
	local, err := s.nativeCapabilitySession(ctx, accountID)
	if err != nil {
		return err
	}
	defer clearNativeCapabilitySession(local)
	if unavailable, err := s.nativeHMEUnavailableStillValid(ctx, accountID, local.secrets.ServiceDataURLs); err != nil {
		return err
	} else if unavailable {
		return s.withAccountLock(ctx, accountID, func() error {
			if err := s.checkNativeConnectionSource(ctx, local); err != nil {
				return err
			}
			return applenative.ErrNativeHMEUnavailable
		})
	}
	ctx = withEgressObservation(ctx)
	var finish func(error)
	if writeOp {
		ctx, finish, err = s.guardAccountEgress(ctx, accountID)
	} else {
		ctx, finish, err = s.guardAccountReadOnlyEgress(ctx, accountID)
	}
	if err != nil {
		return err
	}
	defer func() { finish(upstreamErr) }()
	conn, err := s.openFamily(ctx, accountID)
	if err != nil {
		return err
	}
	defer conn.close()
	if conn.session.Status == "expired" {
		return applenative.ErrNativeSessionExpired
	}
	client := applenative.NewHMEClient(s.familyHTTPTransport(conn.transport), s.cfg.NativeTimeout, conn.secrets, conn.creds.AnisetteHeaders)
	defer client.Close()
	operationErr := operation(client)
	if errors.Is(operationErr, applenative.ErrNativeSessionExpired) {
		return operationErr
	}
	urls := client.ServiceDataURLs()
	if operationErr != nil && !(operationErr == applenative.ErrNativeHMEUnavailable && client.ServiceUnavailable()) {
		return operationErr
	}
	if operationErr != nil {
		urls["nativeHMEUnavailable"] = "1"
		urls["nativeHMEUnavailableAt"] = strconv.FormatInt(s.now().Unix(), 10)
		if scope, scopeErr := s.nativeHMECapabilityScope(ctx, accountID); scopeErr == nil {
			urls["nativeHMEUnavailableScope"] = scope
		}
	} else if strings.TrimSpace(urls["premiumMailSettingsURL"]) != "" {
		delete(urls, "nativeHMEUnavailable")
		delete(urls, "nativeHMEUnavailableAt")
		delete(urls, "nativeHMEUnavailableScope")
	}
	return s.withAccountLock(ctx, accountID, func() error {
		if err := s.checkNativeConnectionSource(ctx, conn); err != nil {
			return err
		}
		if !maps.Equal(urls, conn.secrets.ServiceDataURLs) {
			conn.secrets.ServiceDataURLs = maps.Clone(urls)
			if err := s.persistNativeConnection(ctx, conn); err != nil {
				return err
			}
		}
		return operationErr
	})
}

func (s *Service) DiscoverNativeHME(ctx context.Context, id int64) (bool, error) {
	ready, err := s.NativeHMEDirectReady(ctx, id)
	if err != nil || ready {
		return ready, err
	}
	available, err := s.NativeHMEAvailable(ctx, id)
	if err != nil || !available {
		return false, err
	}
	err = s.withRecoverableNativeHMERead(ctx, id, func(client *applenative.HMEClient) error {
		return client.Discover(ctx)
	})
	if errors.Is(err, applenative.ErrNativeHMEUnavailable) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// RefreshNativeHMEOnDemand clears stale native HME unavailability markers and
// performs a live native discovery check when an authenticated native session exists.
func (s *Service) RefreshNativeHMEOnDemand(ctx context.Context, id int64) (bool, error) {
	ready, err := s.NativeHMEDirectReady(ctx, id)
	if err != nil || ready {
		return ready, err
	}
	s.clearNativeHMEUnavailableFlag(ctx, id)
	ready, err = s.DiscoverNativeHME(ctx, id)
	if ready || err != nil {
		return ready, err
	}
	account, err := s.checkICloudMailAccount(ctx, id)
	if err != nil {
		return false, err
	}
	if !s.isFamilySharedStorageActive(ctx, account) {
		plus, err := s.savedCapabilityPlus(ctx, account)
		if err != nil || plus.Storage.PaidBytes < 50<<30 {
			return false, nil
		}
	}
	// A recently enabled subscription can precede the settings update.
	// Retry discovery once on the existing session and verify the directory.
	s.clearNativeHMEUnavailableFlag(ctx, id)
	termsPending := false
	err = s.withNativeHMEReadOnce(ctx, id, func(client *applenative.HMEClient) error {
		err := client.Discover(ctx)
		if errors.Is(err, applenative.ErrNativeHMEUnavailable) {
			urls := client.ServiceDataURLs()
			if urls["nativeTermsUpdateNeeded"] == "true" || urls["nativeTermsNeeded"] == "true" {
				termsPending = true
				return apple.ErrTermsRequired
			}
		}
		if err != nil {
			return err
		}
		_, err = client.ListAliases(ctx)
		return err
	})
	if termsPending {
		if repaired, repErr := s.repairNativeAccountTermsForSession(ctx, id, ""); repaired {
			s.clearNativeHMEUnavailableFlag(ctx, id)
			err = s.withNativeHMEReadOnce(ctx, id, func(client *applenative.HMEClient) error {
				if dErr := client.Discover(ctx); dErr != nil {
					return dErr
				}
				_, lErr := client.ListAliases(ctx)
				return lErr
			})
		} else if stopDelegateActivation(repErr) || isFatalSetupAccountIdentityError(repErr) {
			return false, repErr
		}
	}
	if errors.Is(err, applenative.ErrNativeHMEUnavailable) {
		return false, nil
	}
	return err == nil, err
}

func (s *Service) NativeHMEList(ctx context.Context, id int64) (result apple.ListResult, err error) {
	err = s.WithNativeSessionRecovery(ctx, id, func() error {
		return s.withNativeHMEReadOnce(ctx, id, func(client *applenative.HMEClient) error {
			var err error
			result, err = client.ListAliases(ctx)
			return err
		})
	})
	return result, err
}

// NativeHMEGenerate 与 NativeHMEReserve 属于非幂等写操作：仅允许在发出写请求前预检并恢复会话，
// 严禁在远端写请求发出后经由 withRecoverableNativeHME 自动盲目重放。
func (s *Service) NativeHMEGenerate(ctx context.Context, id int64) (result apple.Alias, err error) {
	if err := s.EnsureNativeSession(ctx, id); err != nil {
		return apple.Alias{}, err
	}
	err = s.withNativeHMEOnce(ctx, id, func(client *applenative.HMEClient) error {
		var callErr error
		result, callErr = client.GenerateAlias(ctx)
		return callErr
	})
	return result, err
}

func (s *Service) NativeHMEReserve(ctx context.Context, id int64, hme, label, note string) (result apple.Alias, err error) {
	if err := s.EnsureNativeSession(ctx, id); err != nil {
		return apple.Alias{}, err
	}
	err = s.withNativeHMEOnce(ctx, id, func(client *applenative.HMEClient) error {
		var callErr error
		result, callErr = client.ReserveAlias(ctx, hme, label, note)
		return callErr
	})
	return result, err
}

func (s *Service) NativeHMEUpdateMetadata(ctx context.Context, id int64, remoteID, label, note string) error {
	return s.withRecoverableNativeHME(ctx, id, func(client *applenative.HMEClient) error {
		return client.UpdateMetadata(ctx, remoteID, label, note)
	})
}

func (s *Service) NativeHMEDeactivate(ctx context.Context, id int64, remoteID string) error {
	return s.withRecoverableNativeHME(ctx, id, func(client *applenative.HMEClient) error { return client.DeactivateAlias(ctx, remoteID) })
}

func (s *Service) NativeHMEReactivate(ctx context.Context, id int64, remoteID string) error {
	return s.withRecoverableNativeHME(ctx, id, func(client *applenative.HMEClient) error { return client.ReactivateAlias(ctx, remoteID) })
}

func (s *Service) NativeHMEDelete(ctx context.Context, id int64, remoteID string) error {
	return s.withRecoverableNativeHME(ctx, id, func(client *applenative.HMEClient) error { return client.DeleteAlias(ctx, remoteID) })
}

func (s *Service) NativeHMEUpdateForwardTo(ctx context.Context, id int64, target string) error {
	return s.withRecoverableNativeHME(ctx, id, func(client *applenative.HMEClient) error { return client.UpdateForwardTo(ctx, target) })
}
