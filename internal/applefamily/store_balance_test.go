package applefamily

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"howett.net/plist"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type balanceTestRepo struct {
	*w2aStoreTestRepo
	fwSaveCalls     atomic.Int32
	fwSaveErr       error
	onBeforeFWWrite func(accountID int64)
	giftPrepared    map[string]store.AppleGiftCardAttempt
	giftConsumed    map[string]store.AppleGiftCardAttempt
	giftFinished    map[string]store.AppleGiftCardAttempt
	giftCardMu      sync.Mutex
	onStoreRead     func(accountID int64)
	onStoreReadCtx  func(ctx context.Context, accountID int64)
}

func newBalanceTestRepo() *balanceTestRepo {
	return &balanceTestRepo{
		w2aStoreTestRepo: newW2AStoreTestRepo(),
		giftPrepared:     make(map[string]store.AppleGiftCardAttempt),
		giftConsumed:     make(map[string]store.AppleGiftCardAttempt),
		giftFinished:     make(map[string]store.AppleGiftCardAttempt),
	}
}

func (r *balanceTestRepo) GetAppleStoreSession(ctx context.Context, accountID int64) (store.AppleStoreSession, error) {
	if r.onStoreReadCtx != nil {
		r.onStoreReadCtx(ctx, accountID)
	}
	if r.onStoreRead != nil {
		r.onStoreRead(accountID)
	}
	return r.w2aStoreTestRepo.GetAppleStoreSession(ctx, accountID)
}

func (r *balanceTestRepo) ExpireAppleStoreSession(_ context.Context, row store.AppleStoreSession) error {
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	row.Status = "expired"
	row.Ciphertext = ""
	r.storeSessions[row.AccountID] = row
	return nil
}

func (r *balanceTestRepo) ListApplePurchases(_ context.Context, _, _ int64, _ string) ([]store.ApplePurchaseAttempt, error) {
	return nil, nil
}

func (r *balanceTestRepo) GetUnresolvedApplePurchase(_ context.Context, _ int64, _ string) (store.ApplePurchaseAttempt, error) {
	return store.ApplePurchaseAttempt{}, store.ErrNotFound
}

func (r *balanceTestRepo) GetNativeSession(_ context.Context, _ int64) (domain.NativeSession, error) {
	return domain.NativeSession{}, store.ErrNotFound
}

func (r *balanceTestRepo) GetFamilySnapshot(_ context.Context, _ int64) (domain.FamilySnapshot, error) {
	return domain.FamilySnapshot{}, store.ErrNotFound
}

func (r *balanceTestRepo) ListFamilyOverview(_ context.Context, _, _ string, _, _ int) ([]store.FamilyOverviewRow, int, error) {
	return nil, 0, nil
}

func (r *balanceTestRepo) FamilyOverviewCounts(_ context.Context, _ time.Time) (store.FamilyOverviewCounts, error) {
	return store.FamilyOverviewCounts{}, nil
}

func (r *balanceTestRepo) ListPendingFamilyInvitations(_ context.Context, _, _ int64, _ time.Time) ([]store.FamilyInvitation, error) {
	return nil, nil
}

func (r *balanceTestRepo) GetAppleAPSDevice(_ context.Context, _ int64) (store.AppleAPSDevice, error) {
	return store.AppleAPSDevice{}, store.ErrNotFound
}

func (r *balanceTestRepo) GetAppleDeviceListSnapshot(_ context.Context, _ int64) (domain.AppleDeviceListSnapshot, error) {
	return domain.AppleDeviceListSnapshot{}, store.ErrNotFound
}

func (r *balanceTestRepo) SaveAppleStoreFrameworkState(_ context.Context, accountID int64, appleID, email, frameworkState string, _ int64) error {
	r.fwSaveCalls.Add(1)
	if r.fwSaveErr != nil {
		return r.fwSaveErr
	}
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	row, ok := r.storeSessions[accountID]
	if !ok {
		return store.ErrNotFound
	}
	row.AppleID = appleID
	row.AccountEmail = email
	row.FrameworkState = frameworkState
	r.storeSessions[accountID] = row
	return nil
}

func (r *balanceTestRepo) SaveAppleStoreFrameworkStateIfMatch(_ context.Context, accountID int64, appleID, email, expectedGUID, expectedCiphertext, frameworkState string, _ int64) error {
	if r.onBeforeFWWrite != nil {
		r.onBeforeFWWrite(accountID)
	}
	r.fwSaveCalls.Add(1)
	if r.fwSaveErr != nil {
		return r.fwSaveErr
	}
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	row, ok := r.storeSessions[accountID]
	if !ok || row.Status != "authenticated" || !strings.EqualFold(row.AppleID, appleID) ||
		row.GUID != expectedGUID || row.Ciphertext != expectedCiphertext {
		return store.ErrNotFound
	}
	row.AppleID = appleID
	row.AccountEmail = email
	row.FrameworkState = frameworkState
	r.storeSessions[accountID] = row
	return nil
}

func (r *balanceTestRepo) PrepareAppleGiftCard(_ context.Context, attempt store.AppleGiftCardAttempt, _ int64) (store.AppleGiftCardAttempt, error) {
	r.giftCardMu.Lock()
	defer r.giftCardMu.Unlock()
	attempt.State = "prepared"
	r.giftPrepared[attempt.Key] = attempt
	return attempt, nil
}

func (r *balanceTestRepo) ConsumeAppleGiftCard(_ context.Context, attempt store.AppleGiftCardAttempt, _ int64) (store.AppleGiftCardAttempt, error) {
	r.giftCardMu.Lock()
	defer r.giftCardMu.Unlock()
	attempt.State = "pending"
	r.giftConsumed[attempt.Key] = attempt
	return attempt, nil
}

func (r *balanceTestRepo) FinishAppleGiftCard(_ context.Context, attempt store.AppleGiftCardAttempt) (store.AppleGiftCardAttempt, error) {
	r.giftCardMu.Lock()
	defer r.giftCardMu.Unlock()
	r.giftFinished[attempt.Key] = attempt
	return attempt, nil
}

func mustNewBalanceTestService(t *testing.T, repo *balanceTestRepo, now time.Time) (*Service, *secure.Cipher, domain.Account) {
	t.Helper()
	key := bytes.Repeat([]byte{0x42}, 32)
	cipher, err := secure.NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	svc := New(repo, cipher, config.Config{
		NativeTimeout: 5 * time.Second,
	}, nil)
	svc.now = func() time.Time { return now }

	acct := domain.Account{
		ID:          42,
		Email:       "user@example.com",
		MailboxType: domain.MailboxTypeICloud,
		AccountRole: domain.AccountRolePrimary,
	}
	repo.accounts[acct.ID] = acct
	return svc, cipher, acct
}

func seedAuthenticatedStoreSession(t *testing.T, repo *balanceTestRepo, cipher *secure.Cipher, acct domain.Account, fw *applenative.StoreFrameworkState) store.AppleStoreSession {
	t.Helper()
	ct, err := cipher.EncryptAppleStoreSession(acct.ID, domain.AppleStoreSecrets{
		DSID:          "100200300",
		PasswordToken: "tok-store-secret",
	}, accountAppleLoginID(acct))
	if err != nil {
		t.Fatalf("EncryptAppleStoreSession: %v", err)
	}
	var fwJSON string
	if fw != nil {
		raw, err := json.Marshal(fw)
		if err != nil {
			t.Fatalf("marshal framework state: %v", err)
		}
		fwJSON = string(raw)
	}
	row := store.AppleStoreSession{
		AccountID:      acct.ID,
		AccountEmail:   acct.Email,
		AppleID:        accountAppleLoginID(acct),
		GUID:           "001122334455",
		StoreFront:     "143441-1,29",
		Currency:       "USD",
		Pod:            "25",
		Status:         "authenticated",
		Ciphertext:     ct,
		FrameworkState: fwJSON,
		UpdatedAt:      time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC),
	}
	repo.storeMu.Lock()
	repo.storeSessions[acct.ID] = row
	repo.storeMu.Unlock()
	return row
}

func TestStoreBalanceSessionDTO(t *testing.T) {
	ts := time.Date(2026, 12, 27, 18, 30, 0, 0, time.FixedZone("CST", 8*3600))
	mustFW := func(fw applenative.StoreFrameworkState) string {
		raw, err := json.Marshal(fw)
		if err != nil {
			t.Fatalf("marshal fw: %v", err)
		}
		return string(raw)
	}

	t.Run("authenticated_positive_balance", func(t *testing.T) {
		dto := storeSessionDTO(store.AppleStoreSession{
			Status:     "authenticated",
			GUID:       "001122334455",
			StoreFront: "143441-1,29",
			Currency:   "USD",
			FrameworkState: mustFW(applenative.StoreFrameworkState{
				GUID:              "001122334455",
				BalanceDisplay:    "  $18.50  ",
				BalanceKnown:      true,
				BalanceObservedAt: ts,
			}),
		})
		if !dto.BalanceKnown || dto.BalanceDisplay != "$18.50" {
			t.Fatalf("got known=%v display=%q, want true / $18.50", dto.BalanceKnown, dto.BalanceDisplay)
		}
		if dto.BalanceObservedAt == nil || !dto.BalanceObservedAt.Equal(ts.UTC()) || dto.BalanceObservedAt.Location() != time.UTC {
			t.Fatalf("BalanceObservedAt = %v, want UTC %v", dto.BalanceObservedAt, ts.UTC())
		}
	})

	t.Run("authenticated_zero_balance", func(t *testing.T) {
		dto := storeSessionDTO(store.AppleStoreSession{
			Status: "authenticated",
			FrameworkState: mustFW(applenative.StoreFrameworkState{
				BalanceDisplay:    "¥0.00",
				BalanceKnown:      true,
				BalanceObservedAt: ts,
			}),
		})
		if !dto.BalanceKnown || dto.BalanceDisplay != "¥0.00" {
			t.Fatalf("got known=%v display=%q, want true / ¥0.00", dto.BalanceKnown, dto.BalanceDisplay)
		}
	})

	t.Run("authenticated_legacy_session_without_balance_is_pending", func(t *testing.T) {
		dto := storeSessionDTO(store.AppleStoreSession{
			Status: "authenticated",
			FrameworkState: mustFW(applenative.StoreFrameworkState{
				GUID: "001122334455",
			}),
		})
		if dto.BalanceKnown || dto.BalanceDisplay != "" || dto.BalanceObservedAt != nil {
			t.Fatalf("legacy session should keep balance unknown, got %+v", dto)
		}
	})

	t.Run("rejects_control_chars_and_overlong_display", func(t *testing.T) {
		for _, bad := range []string{"$1.00\n", strings.Repeat("9", 65)} {
			dto := storeSessionDTO(store.AppleStoreSession{
				Status: "authenticated",
				FrameworkState: mustFW(applenative.StoreFrameworkState{
					BalanceDisplay:    bad,
					BalanceKnown:      true,
					BalanceObservedAt: ts,
				}),
			})
			if dto.BalanceKnown || dto.BalanceDisplay != "" || dto.BalanceObservedAt != nil {
				t.Fatalf("invalid display %q must be rejected, got %+v", bad, dto)
			}
		}
	})

	t.Run("expired_or_not_configured_clears_balance", func(t *testing.T) {
		fw := mustFW(applenative.StoreFrameworkState{
			BalanceDisplay:    "$50.00",
			BalanceKnown:      true,
			BalanceObservedAt: ts,
		})
		for _, status := range []string{"expired", "", "failed"} {
			dto := storeSessionDTO(store.AppleStoreSession{
				Status:         status,
				FrameworkState: fw,
			})
			if dto.BalanceKnown || dto.BalanceDisplay != "" || dto.BalanceObservedAt != nil {
				t.Fatalf("status=%q must not expose balance, got %+v", status, dto)
			}
		}
	})
}

func TestStoreBalancePersistMergesNewerAndRespectsLogout(t *testing.T) {
	t1 := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	t2 := t1.Add(2 * time.Minute)
	repo := newBalanceTestRepo()
	svc, cipher, acct := mustNewBalanceTestService(t, repo, t2)

	t.Run("newer_db_balance_survives_stale_client_persist", func(t *testing.T) {
		row := seedAuthenticatedStoreSession(t, repo, cipher, acct, &applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$25.00",
			BalanceKnown:      true,
			BalanceObservedAt: t2,
		})
		staleClient := applenative.NewStoreClient(nil, 5*time.Second)
		staleClient.RestoreFrameworkState(applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BagAuthEndpoint:   "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate/",
			BalanceDisplay:    "$10.00",
			BalanceKnown:      true,
			BalanceObservedAt: t1,
		})
		// Trigger a non-balance change so MarshalFrameworkState != beforeRow.FrameworkState.
		beforeRow := row
		beforeRow.FrameworkState = `{"guid":"001122334455","balance_display":"$10.00","balance_known":true}`
		svc.persistStoreFrameworkState(context.Background(), acct, staleClient, beforeRow, "001122334455")

		saved, err := repo.GetAppleStoreSession(context.Background(), acct.ID)
		if err != nil {
			t.Fatalf("GetAppleStoreSession: %v", err)
		}
		dto := storeSessionDTO(saved)
		if !dto.BalanceKnown || dto.BalanceDisplay != "$25.00" || dto.BalanceObservedAt == nil || !dto.BalanceObservedAt.Equal(t2) {
			t.Fatalf("expected newer DB balance $25.00@%v to survive, got %+v", t2, dto)
		}
	})

	t.Run("skips_persist_when_logged_out_or_expired", func(t *testing.T) {
		client := applenative.NewStoreClient(nil, 5*time.Second)
		client.SetBalanceSnapshot("$9.99", true, t2)

		// 1) Logged out (row deleted)
		repo.fwSaveCalls.Store(0)
		_ = repo.DeleteAppleStoreSession(context.Background(), acct.ID)
		svc.persistStoreFrameworkState(context.Background(), acct, client, store.AppleStoreSession{}, "001122334455")
		if got := repo.fwSaveCalls.Load(); got != 0 {
			t.Fatalf("logged-out session must not be persisted, got %d calls", got)
		}

		// 2) Expired row
		row := seedAuthenticatedStoreSession(t, repo, cipher, acct, nil)
		row.Status = "expired"
		repo.storeMu.Lock()
		repo.storeSessions[acct.ID] = row
		repo.storeMu.Unlock()
		svc.persistStoreFrameworkState(context.Background(), acct, client, row, "001122334455")
		if got := repo.fwSaveCalls.Load(); got != 0 {
			t.Fatalf("expired session must not be persisted, got %d calls", got)
		}
	})

	t.Run("skips_persist_when_relogged_in_with_new_guid_or_ciphertext", func(t *testing.T) {
		oldRow := seedAuthenticatedStoreSession(t, repo, cipher, acct, &applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$10.00",
			BalanceKnown:      true,
			BalanceObservedAt: t1,
		})
		staleClient := applenative.NewStoreClient(nil, 5*time.Second)
		staleClient.SetBalanceSnapshot("$99.00", true, t2)

		// Case 1: Concurrent logout + re-login rotated Ciphertext while keeping same GUID.
		newCT, err := cipher.EncryptAppleStoreSession(acct.ID, domain.AppleStoreSecrets{
			DSID:          "100200300",
			PasswordToken: "tok-relogin-new",
		}, accountAppleLoginID(acct))
		if err != nil {
			t.Fatalf("EncryptAppleStoreSession: %v", err)
		}
		reloginRow := oldRow
		reloginRow.Ciphertext = newCT
		rawNewFW, _ := json.Marshal(applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$0.00",
			BalanceKnown:      true,
			BalanceObservedAt: t1,
		})
		reloginRow.FrameworkState = string(rawNewFW)
		repo.storeMu.Lock()
		repo.storeSessions[acct.ID] = reloginRow
		repo.storeMu.Unlock()

		repo.fwSaveCalls.Store(0)
		svc.persistStoreFrameworkState(context.Background(), acct, staleClient, oldRow, "001122334455")
		if got := repo.fwSaveCalls.Load(); got != 0 {
			t.Fatalf("stale client must not overwrite re-logged-in session with rotated ciphertext, got %d saves", got)
		}

		// Case 2: Concurrent re-login rotated GUID.
		reloginGUIDRow := oldRow
		reloginGUIDRow.GUID = "AABBCCDDEEFF"
		repo.storeMu.Lock()
		repo.storeSessions[acct.ID] = reloginGUIDRow
		repo.storeMu.Unlock()

		repo.fwSaveCalls.Store(0)
		svc.persistStoreFrameworkState(context.Background(), acct, staleClient, oldRow, "001122334455")
		if got := repo.fwSaveCalls.Load(); got != 0 {
			t.Fatalf("stale client must not overwrite re-logged-in session with rotated GUID, got %d saves", got)
		}

		// Case 3: Concurrent re-login happens in the DB right between reading latest and executing UPDATE (atomic CAS blocks overwrite).
		repo.storeMu.Lock()
		repo.storeSessions[acct.ID] = oldRow
		repo.storeMu.Unlock()
		repo.onBeforeFWWrite = func(accountID int64) {
			repo.storeMu.Lock()
			repo.storeSessions[accountID] = reloginRow
			repo.storeMu.Unlock()
		}
		defer func() { repo.onBeforeFWWrite = nil }()

		svc.persistStoreFrameworkState(context.Background(), acct, staleClient, oldRow, "001122334455")
		saved, err := repo.GetAppleStoreSession(context.Background(), acct.ID)
		if err != nil {
			t.Fatalf("GetAppleStoreSession: %v", err)
		}
		if saved.Ciphertext != reloginRow.Ciphertext || storeSessionDTO(saved).BalanceDisplay != "$0.00" {
			t.Fatalf("CAS must protect concurrent re-login from stale overwrite, got %+v", storeSessionDTO(saved))
		}
	})

	t.Run("no_deadlock_during_service_close_with_lifecycle_permit", func(t *testing.T) {
		row := seedAuthenticatedStoreSession(t, repo, cipher, acct, &applenative.StoreFrameworkState{
			GUID: "001122334455",
		})
		ctx, release, err := svc.enterLifecycleContext(context.Background())
		if err != nil {
			t.Fatalf("enterLifecycleContext: %v", err)
		}
		closeDone := make(chan struct{})
		go func() {
			svc.Close()
			close(closeDone)
		}()
		// Wait briefly so Close() is waiting on writer-preferring lifecycle.Lock().
		time.Sleep(25 * time.Millisecond)

		client := applenative.NewStoreClient(nil, 5*time.Second)
		client.SetBalanceSnapshot("$30.00", true, t2)

		persistDone := make(chan struct{})
		go func() {
			svc.persistStoreFrameworkState(ctx, acct, client, row, "001122334455")
			close(persistDone)
		}()

		select {
		case <-persistDone:
		case <-time.After(1500 * time.Millisecond):
			release()
			t.Fatal("persistStoreFrameworkState deadlocked during Service.Close()")
		}
		release()
		select {
		case <-closeDone:
		case <-time.After(1500 * time.Millisecond):
			t.Fatal("Service.Close() did not complete after releasing lifecycle")
		}
	})
}

func TestStoreBalanceLoadPlusOverviewExpiredAndRefresh(t *testing.T) {
	now := time.Date(2026, 12, 27, 19, 0, 0, 0, time.UTC)

	t.Run("expired_store_clears_overview_and_session_balance", func(t *testing.T) {
		repo := newBalanceTestRepo()
		svc, cipher, acct := mustNewBalanceTestService(t, repo, now)
		seedAuthenticatedStoreSession(t, repo, cipher, acct, &applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$44.00",
			BalanceKnown:      true,
			BalanceObservedAt: now,
		})

		origFn := newStoreClientFn
		newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
			rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusUnauthorized,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"status":401}`)),
					Request:    r,
				}, nil
			})
			return applenative.NewStoreClient(rt, 5*time.Second), nil
		}
		t.Cleanup(func() { newStoreClientFn = origFn })

		overview, err := svc.loadPlusOverviewOnce(context.Background(), acct.ID, 1, true)
		if err != nil {
			t.Fatalf("loadPlusOverviewOnce: %v", err)
		}
		if overview.StoreSession.Status != "expired" {
			t.Fatalf("StoreSession.Status = %q, want expired", overview.StoreSession.Status)
		}
		if overview.BalanceKnown || overview.BalanceDisplay != "" || overview.BalanceObservedAt != nil ||
			overview.StoreSession.BalanceKnown || overview.StoreSession.BalanceDisplay != "" || overview.StoreSession.BalanceObservedAt != nil {
			t.Fatalf("expired session must clear all balance fields, got overview=%+v session=%+v", overview, overview.StoreSession)
		}
	})

	t.Run("singleflight_refresh_projects_latest_balance_written_concurrently", func(t *testing.T) {
		repo := newBalanceTestRepo()
		svc, cipher, acct := mustNewBalanceTestService(t, repo, now)
		seedAuthenticatedStoreSession(t, repo, cipher, acct, &applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$1.00",
			BalanceKnown:      true,
			BalanceObservedAt: now.Add(-10 * time.Minute),
		})

		origFn := newStoreClientFn
		newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
			rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				// Simulate a concurrent gift-card redeem updating DB framework_state balance while overview refresh is in flight.
				rawFW, _ := json.Marshal(applenative.StoreFrameworkState{
					GUID:              "001122334455",
					BalanceDisplay:    "$51.00",
					BalanceKnown:      true,
					BalanceObservedAt: now,
				})
				_ = repo.SaveAppleStoreFrameworkState(context.Background(), acct.ID, accountAppleLoginID(acct), acct.Email, string(rawFW), proxyRevision(acct))
				body := `{"status":0,"data":{"subscriptions":[]}}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    r,
				}, nil
			})
			return applenative.NewStoreClient(rt, 5*time.Second), nil
		}
		t.Cleanup(func() { newStoreClientFn = origFn })

		overview, err := svc.LoadPlusOverview(context.Background(), acct.ID, 1, true)
		if err != nil {
			t.Fatalf("LoadPlusOverview: %v", err)
		}
		if !overview.BalanceKnown || overview.BalanceDisplay != "$51.00" {
			t.Fatalf("top-level balance = (%v, %q), want (true, $51.00)", overview.BalanceKnown, overview.BalanceDisplay)
		}
		if !overview.StoreSession.BalanceKnown || overview.StoreSession.BalanceDisplay != "$51.00" {
			t.Fatalf("StoreSession balance = (%v, %q), want (true, $51.00)", overview.StoreSession.BalanceKnown, overview.StoreSession.BalanceDisplay)
		}
	})

	t.Run("cached_overview_projects_zero_balance_and_clears_after_logout", func(t *testing.T) {
		repo := newBalanceTestRepo()
		svc, cipher, acct := mustNewBalanceTestService(t, repo, now)
		seedAuthenticatedStoreSession(t, repo, cipher, acct, &applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$0.00",
			BalanceKnown:      true,
			BalanceObservedAt: now,
		})

		overview, err := svc.LoadPlusOverview(context.Background(), acct.ID, 1, false)
		if err != nil {
			t.Fatalf("LoadPlusOverview(cached): %v", err)
		}
		if !overview.BalanceKnown || overview.BalanceDisplay != "$0.00" {
			t.Fatalf("cached zero balance = (%v, %q), want (true, $0.00)", overview.BalanceKnown, overview.BalanceDisplay)
		}

		_ = repo.DeleteAppleStoreSession(context.Background(), acct.ID)
		afterLogout, err := svc.LoadPlusOverview(context.Background(), acct.ID, 1, false)
		if err != nil {
			t.Fatalf("LoadPlusOverview(after logout): %v", err)
		}
		if afterLogout.BalanceKnown || afterLogout.BalanceDisplay != "" || afterLogout.StoreSession.Status != "not_configured" {
			t.Fatalf("after logout balance must be cleared, got %+v", afterLogout)
		}
	})

	t.Run("refresh_latest_store_session_clears_on_apple_id_mismatch", func(t *testing.T) {
		repo := newBalanceTestRepo()
		svc, cipher, acct := mustNewBalanceTestService(t, repo, now)
		row := seedAuthenticatedStoreSession(t, repo, cipher, acct, &applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$88.00",
			BalanceKnown:      true,
			BalanceObservedAt: now,
		})
		// Database store session now belongs to a different Apple ID (account email changed or rebound).
		row.AppleID = "other-user@example.com"
		repo.storeMu.Lock()
		repo.storeSessions[acct.ID] = row
		repo.storeMu.Unlock()

		obs := now
		overview := PlusOverview{
			AccountRole:       domain.AccountRolePrimary,
			StoreSession:      StoreSession{Status: "authenticated", BalanceDisplay: "$88.00", BalanceKnown: true, BalanceObservedAt: &obs},
			BalanceDisplay:    "$88.00",
			BalanceKnown:      true,
			BalanceObservedAt: &obs,
			AvailableActions:  []string{"subscribe_50gb"},
			sourceStore:       row,
		}
		svc.refreshLatestStoreSession(context.Background(), acct.ID, &overview)

		if overview.StoreSession.Status != "not_configured" {
			t.Fatalf("StoreSession.Status = %q, want not_configured", overview.StoreSession.Status)
		}
		if overview.BalanceKnown || overview.BalanceDisplay != "" || overview.BalanceObservedAt != nil ||
			overview.StoreSession.BalanceKnown || overview.StoreSession.BalanceDisplay != "" || overview.StoreSession.BalanceObservedAt != nil {
			t.Fatalf("mismatched AppleID must clear balance fields, got %+v", overview)
		}
		if len(overview.AvailableActions) != 0 {
			t.Fatalf("mismatched AppleID must clear available actions, got %v", overview.AvailableActions)
		}
	})

	t.Run("refresh_latest_store_session_clears_expired_status_after_logout", func(t *testing.T) {
		repo := newBalanceTestRepo()
		svc, _, acct := mustNewBalanceTestService(t, repo, now)
		// Session has been logged out (deleted -> ErrNotFound), while in-flight overview previously saw expired.
		overview := PlusOverview{
			AccountRole: domain.AccountRolePrimary,
			StoreSession: StoreSession{
				Status:           "expired",
				LastErrorCode:    "STORE_SESSION_EXPIRED",
				LastErrorMessage: "old expiry message",
			},
			StorefrontRegion:   "US",
			StorefrontCurrency: "USD",
		}
		svc.refreshLatestStoreSession(context.Background(), acct.ID, &overview)
		if overview.StoreSession.Status != "not_configured" {
			t.Fatalf("expired session deleted in DB must reset to not_configured, got %+v", overview.StoreSession)
		}
		if overview.StoreSession.LastErrorCode != "" || overview.StoreSession.LastErrorMessage != "" {
			t.Fatalf("expired session error details must be cleared on logout, got %+v", overview.StoreSession)
		}
		if overview.BalanceKnown || overview.BalanceDisplay != "" {
			t.Fatalf("balance must remain cleared after logout, got %+v", overview)
		}
	})
}

func TestStoreBalanceGiftCardPrepareAndRedeemPersistOnce(t *testing.T) {
	now := time.Date(2026, 12, 27, 19, 15, 0, 0, time.UTC)
	repo := newBalanceTestRepo()
	svc, cipher, acct := mustNewBalanceTestService(t, repo, now)
	seedAuthenticatedStoreSession(t, repo, cipher, acct, &applenative.StoreFrameworkState{
		GUID:              "001122334455",
		BalanceDisplay:    "$0.00",
		BalanceKnown:      true,
		BalanceObservedAt: now.Add(-time.Hour),
	})

	bagPlist, err := plist.Marshal(map[string]any{
		"authenticateAccount": "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
		"sign-sap-setup":      "https://buy.itunes.apple.com/setup",
		"sign-sap-setup-cert": "https://buy.itunes.apple.com/cert",
		"sign-sap-version":    "200",
		"redeemLandingPage":   "https://finance-app.itunes.apple.com/redeem/landing",
	}, plist.XMLFormat)
	if err != nil {
		t.Fatalf("marshal bag plist: %v", err)
	}
	landingHTML := `<!doctype html><html><body>
		<form id="redeemForm" action="https://finance-app.itunes.apple.com/redeem/submit" method="post"><input id="codeField" name="code" /></form>
		<script>window.__DATA__={"accountEmail":"user@example.com","balanceDisplay":"$5.00"};</script>
	</body></html>`
	redeemPlist, err := plist.Marshal(map[string]any{
		"status":         0,
		"currency":       "USD",
		"creditDisplay":  "$25.00",
		"balanceDisplay": "$30.00",
		"appleId":        "user@example.com",
	}, plist.XMLFormat)
	if err != nil {
		t.Fatalf("marshal redeem plist: %v", err)
	}

	origFn := newStoreClientFn
	newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(r.URL.Host, "init.itunes.apple.com"):
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/xml"}},
					Body:       io.NopCloser(bytes.NewReader(bagPlist)),
					Request:    r,
				}, nil
			case strings.HasSuffix(r.URL.Path, "/redeem/landing"):
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/html; charset=utf-8"}},
					Body:       io.NopCloser(strings.NewReader(landingHTML)),
					Request:    r,
				}, nil
			case strings.HasSuffix(r.URL.Path, "/redeem/submit"):
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/x-apple-plist"}},
					Body:       io.NopCloser(bytes.NewReader(redeemPlist)),
					Request:    r,
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader("not found")),
					Request:    r,
				}, nil
			}
		})
		c := applenative.NewStoreClient(rt, 5*time.Second)
		c.SAPSigner = func(context.Context, string, applenative.StoreSAPBag, []byte) (string, error) {
			return base64.StdEncoding.EncodeToString([]byte("sap-redeem-ok")), nil
		}
		return c, nil
	}
	t.Cleanup(func() { newStoreClientFn = origFn })

	// 1) PrepareGiftCardRedeem persists balance exactly once (no duplicate SaveAppleStoreFrameworkState).
	repo.fwSaveCalls.Store(0)
	prep, err := svc.PrepareGiftCardRedeem(context.Background(), acct.ID, 1, GiftCardPrepareInput{
		Key:  "gift-prep-001",
		Code: "XABCD1234EFGH567",
	})
	if err != nil {
		t.Fatalf("PrepareGiftCardRedeem: %v", err)
	}
	if prep.BalanceDisplay != "$5.00" {
		t.Fatalf("prep.BalanceDisplay = %q, want $5.00", prep.BalanceDisplay)
	}
	if got := repo.fwSaveCalls.Load(); got != 1 {
		t.Fatalf("PrepareGiftCardRedeem SaveAppleStoreFrameworkState calls = %d, want 1", got)
	}
	rowAfterPrep, _ := repo.GetAppleStoreSession(context.Background(), acct.ID)
	dtoAfterPrep := storeSessionDTO(rowAfterPrep)
	if !dtoAfterPrep.BalanceKnown || dtoAfterPrep.BalanceDisplay != "$5.00" {
		t.Fatalf("persisted balance after prepare = %+v, want $5.00", dtoAfterPrep)
	}

	// 2) RedeemGiftCard persists updated balance once, and still succeeds even if framework-state persistence fails.
	repo.fwSaveCalls.Store(0)
	svc.now = func() time.Time { return now.Add(time.Minute) }
	redeem, err := svc.RedeemGiftCard(context.Background(), acct.ID, 1, GiftCardRedeemInput{
		Key:           "gift-prep-001",
		Code:          "XABCD1234EFGH567",
		SubmitURL:     prep.SubmitURL,
		ConfirmRedeem: true,
	})
	if err != nil {
		t.Fatalf("RedeemGiftCard: %v", err)
	}
	if redeem.State != "completed" || redeem.BalanceDisplay != "$30.00" {
		t.Fatalf("RedeemGiftCard = %+v, want completed / $30.00", redeem)
	}
	if got := repo.fwSaveCalls.Load(); got != 1 {
		t.Fatalf("RedeemGiftCard SaveAppleStoreFrameworkState calls = %d, want 1", got)
	}
	rowAfterRedeem, _ := repo.GetAppleStoreSession(context.Background(), acct.ID)
	dtoAfterRedeem := storeSessionDTO(rowAfterRedeem)
	if !dtoAfterRedeem.BalanceKnown || dtoAfterRedeem.BalanceDisplay != "$30.00" {
		t.Fatalf("persisted balance after redeem = %+v, want $30.00", dtoAfterRedeem)
	}

	// 3) Framework state persist error must NOT turn a completed redeem into a failure.
	repo.fwSaveErr = errors.New("db hiccup")
	svc.now = func() time.Time { return now.Add(2 * time.Minute) }
	redeemWithPersistErr, err := svc.RedeemGiftCard(context.Background(), acct.ID, 1, GiftCardRedeemInput{
		Key:           "gift-prep-002",
		Code:          "XABCD1234EFGH568",
		SubmitURL:     prep.SubmitURL,
		ConfirmRedeem: true,
	})
	if err != nil {
		t.Fatalf("RedeemGiftCard should succeed despite framework state persist error, got: %v", err)
	}
	if redeemWithPersistErr.State != "completed" {
		t.Fatalf("redeem state = %q, want completed", redeemWithPersistErr.State)
	}
}

type unchangedCASBalanceTestRepo struct {
	*balanceTestRepo
	unchangedCASCalls atomic.Int32
	onBeforeUnchanged func(call int32, accountID int64)
}

func (r *unchangedCASBalanceTestRepo) SaveAppleStoreFrameworkStateIfUnchanged(_ context.Context, accountID int64, appleID, email, expectedGUID, expectedCiphertext, expectedFrameworkState, frameworkState string, _ int64) error {
	call := r.unchangedCASCalls.Add(1)
	if r.onBeforeUnchanged != nil {
		r.onBeforeUnchanged(call, accountID)
	}
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	row, ok := r.storeSessions[accountID]
	if !ok || row.Status != "authenticated" || !strings.EqualFold(row.AppleID, appleID) ||
		row.GUID != expectedGUID || row.Ciphertext != expectedCiphertext ||
		row.FrameworkState != expectedFrameworkState {
		return store.ErrNotFound
	}
	row.AppleID = appleID
	row.AccountEmail = email
	row.FrameworkState = frameworkState
	r.storeSessions[accountID] = row
	return nil
}

type purchaseBalanceTestRepo struct {
	*balanceTestRepo
	nativeSessions map[int64]domain.NativeSession
	purchasesMu    sync.Mutex
	reserved       map[string]store.ApplePurchaseAttempt
	finished       map[string]store.ApplePurchaseAttempt
}

func newPurchaseBalanceTestRepo() *purchaseBalanceTestRepo {
	return &purchaseBalanceTestRepo{
		balanceTestRepo: newBalanceTestRepo(),
		nativeSessions:  make(map[int64]domain.NativeSession),
		reserved:        make(map[string]store.ApplePurchaseAttempt),
		finished:        make(map[string]store.ApplePurchaseAttempt),
	}
}

func (r *purchaseBalanceTestRepo) GetNativeSession(_ context.Context, accountID int64) (domain.NativeSession, error) {
	if s, ok := r.nativeSessions[accountID]; ok {
		return s, nil
	}
	return domain.NativeSession{}, store.ErrNotFound
}

func (r *purchaseBalanceTestRepo) ReserveApplePurchase(_ context.Context, input store.ApplePurchaseAttempt, _ int64) (store.ApplePurchaseAttempt, bool, error) {
	r.purchasesMu.Lock()
	defer r.purchasesMu.Unlock()
	input.State = "pending"
	r.reserved[input.Key] = input
	return input, true, nil
}

func (r *purchaseBalanceTestRepo) FinishApplePurchase(_ context.Context, attempt store.ApplePurchaseAttempt) (store.ApplePurchaseAttempt, error) {
	r.purchasesMu.Lock()
	defer r.purchasesMu.Unlock()
	r.finished[attempt.Key] = attempt
	return attempt, nil
}

func TestStoreBalanceLiveRefreshAndGracefulDegradation(t *testing.T) {
	now := time.Date(2026, 12, 27, 20, 0, 0, 0, time.UTC)

	summaryHTML := `<!doctype html><html><body><section class="account-summary"><div id="account-info-section">
		<div class="row"><div class="label"><label>Apple Account:</label></div><div class="info"><span>user@example.com</span></div></div>
		<div class="row"><div class="label"><label aria-label="Balance:">Balance:</label></div><div class="info"><span>$19.02</span></div><div class="action"><a href="/wa/add-funds">Add Money</a></div></div>
	</div></section></body></html>`

	t.Run("refresh_true_fetches_live_balance_updates_overview_and_persists", func(t *testing.T) {
		repo := newBalanceTestRepo()
		svc, cipher, acct := mustNewBalanceTestService(t, repo, now)
		seedAuthenticatedStoreSession(t, repo, cipher, acct, &applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$1.00",
			BalanceKnown:      true,
			BalanceObservedAt: now.Add(-time.Hour),
		})

		subListJSON := `{"status":0,"result":{"active":[{"subscriptionId":"90001","salableAdamId":"6449562876"}]}}`
		subDetailJSON := `{"status":0,"result":{"subscriptionId":"90001","isAutoRenewEnabled":true,"storageAmount":"50 GB","latestPlan":{"displayName":"iCloud+ 50GB"}}}`

		var balanceHits atomic.Int32
		var balanceUA string
		origFn := newStoreClientFn
		newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
			rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case strings.Contains(r.URL.Path, "accountSummary"):
					balanceHits.Add(1)
					balanceUA = r.Header.Get("User-Agent")
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/html; charset=utf-8"}},
						Body:       io.NopCloser(strings.NewReader(summaryHTML)),
						Request:    r,
					}, nil
				case r.URL.Host == "init.itunes.apple.com":
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     http.Header{},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				case strings.HasSuffix(r.URL.Path, "/list"):
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(subListJSON)),
						Request:    r,
					}, nil
				case strings.HasSuffix(r.URL.Path, "/detail"):
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(subDetailJSON)),
						Request:    r,
					}, nil
				default:
					return &http.Response{
						StatusCode: http.StatusNotFound,
						Header:     http.Header{},
						Body:       io.NopCloser(strings.NewReader("not found")),
						Request:    r,
					}, nil
				}
			})
			return applenative.NewStoreClient(rt, 5*time.Second), nil
		}
		t.Cleanup(func() { newStoreClientFn = origFn })

		overview, err := svc.LoadPlusOverview(context.Background(), acct.ID, 1, true)
		if err != nil {
			t.Fatalf("LoadPlusOverview(refresh=true): %v", err)
		}
		if balanceHits.Load() != 1 {
			t.Fatalf("accountSummary hits = %d, want 1", balanceHits.Load())
		}
		if !strings.HasPrefix(balanceUA, "AppStore/3.0 ") {
			t.Fatalf("accountSummary User-Agent = %q, want AppStore/3.0", balanceUA)
		}
		if !overview.BalanceKnown || overview.BalanceDisplay != "$19.02" ||
			!overview.StoreSession.BalanceKnown || overview.StoreSession.BalanceDisplay != "$19.02" {
			t.Fatalf("overview balance not refreshed: top=(%v,%q) session=(%v,%q)",
				overview.BalanceKnown, overview.BalanceDisplay, overview.StoreSession.BalanceKnown, overview.StoreSession.BalanceDisplay)
		}
		saved, _ := repo.GetAppleStoreSession(context.Background(), acct.ID)
		if dto := storeSessionDTO(saved); !dto.BalanceKnown || dto.BalanceDisplay != "$19.02" {
			t.Fatalf("persisted balance = %+v, want $19.02", dto)
		}
	})

	t.Run("refresh_false_never_triggers_live_balance_request", func(t *testing.T) {
		repo := newBalanceTestRepo()
		svc, cipher, acct := mustNewBalanceTestService(t, repo, now)
		seedAuthenticatedStoreSession(t, repo, cipher, acct, &applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$9.50",
			BalanceKnown:      true,
			BalanceObservedAt: now.Add(-time.Minute),
		})

		origFn := newStoreClientFn
		newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
			t.Fatal("cached LoadPlusOverview(refresh=false) must not create StoreClient or fetch balance")
			return nil, errors.New("unexpected")
		}
		t.Cleanup(func() { newStoreClientFn = origFn })

		overview, err := svc.LoadPlusOverview(context.Background(), acct.ID, 1, false)
		if err != nil {
			t.Fatalf("LoadPlusOverview(refresh=false): %v", err)
		}
		if !overview.BalanceKnown || overview.BalanceDisplay != "$9.50" {
			t.Fatalf("cached balance = (%v, %q), want (true, $9.50)", overview.BalanceKnown, overview.BalanceDisplay)
		}
	})

	t.Run("balance_5008_network_or_unknown_degrades_gracefully_without_expiring_session", func(t *testing.T) {
		cases := []struct {
			name string
			resp func(*http.Request) (*http.Response, error)
		}{
			{
				name: "standalone_mzfinance_5008",
				resp: func(r *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/xml"}},
						Body:       io.NopCloser(strings.NewReader(`<?xml version="1.0"?><plist version="1.0"><dict><key>failureType</key><string>5008</string></dict></plist>`)),
						Request:    r,
					}, nil
				},
			},
			{
				name: "network_error",
				resp: func(*http.Request) (*http.Response, error) {
					return nil, errors.New("dial tcp timeout")
				},
			},
			{
				name: "unknown_html",
				resp: func(r *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/html"}},
						Body:       io.NopCloser(strings.NewReader(`<html><body>temporary page</body></html>`)),
						Request:    r,
					}, nil
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				repo := newBalanceTestRepo()
				svc, cipher, acct := mustNewBalanceTestService(t, repo, now)
				seedAuthenticatedStoreSession(t, repo, cipher, acct, &applenative.StoreFrameworkState{
					GUID:              "001122334455",
					BalanceDisplay:    "$40.00",
					BalanceKnown:      true,
					BalanceObservedAt: now.Add(-time.Hour),
				})
				subListJSON := `{"status":0,"result":{"active":[{"subscriptionId":"90001","salableAdamId":"6449562876"}]}}`
				subDetailJSON := `{"status":0,"result":{"subscriptionId":"90001","isAutoRenewEnabled":true,"storageAmount":"50 GB","latestPlan":{"displayName":"iCloud+ 50GB"}}}`
				var balanceHits atomic.Int32
				origFn := newStoreClientFn
				newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
					rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
						switch {
						case strings.Contains(r.URL.Path, "accountSummary"):
							balanceHits.Add(1)
							return tc.resp(r)
						case r.URL.Host == "init.itunes.apple.com":
							return &http.Response{StatusCode: http.StatusInternalServerError, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
						case strings.HasSuffix(r.URL.Path, "/list"):
							return &http.Response{
								StatusCode: http.StatusOK,
								Header:     http.Header{"Content-Type": {"application/json"}},
								Body:       io.NopCloser(strings.NewReader(subListJSON)),
								Request:    r,
							}, nil
						case strings.HasSuffix(r.URL.Path, "/detail"):
							return &http.Response{
								StatusCode: http.StatusOK,
								Header:     http.Header{"Content-Type": {"application/json"}},
								Body:       io.NopCloser(strings.NewReader(subDetailJSON)),
								Request:    r,
							}, nil
						default:
							return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
						}
					})
					return applenative.NewStoreClient(rt, 5*time.Second), nil
				}
				t.Cleanup(func() { newStoreClientFn = origFn })

				overview, err := svc.LoadPlusOverview(context.Background(), acct.ID, 1, true)
				if err != nil {
					t.Fatalf("LoadPlusOverview err = %v", err)
				}
				if balanceHits.Load() != 1 {
					t.Fatalf("case %s expected accountSummary hit once, got %d", tc.name, balanceHits.Load())
				}
				if overview.StoreSession.Status != "authenticated" {
					t.Fatalf("StoreSession.Status = %q, want authenticated", overview.StoreSession.Status)
				}
				if !overview.BalanceKnown || overview.BalanceDisplay != "$40.00" {
					t.Fatalf("degraded refresh must keep cached $40.00, got (%v, %q)", overview.BalanceKnown, overview.BalanceDisplay)
				}
			})
		}
	})
}

func TestStoreBalancePersistUnchangedCASAndSameSecondRace(t *testing.T) {
	t0 := time.Date(2026, 12, 27, 20, 30, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)

	t.Run("unchanged_cas_allows_fixed_clock_update_and_retries_once_on_conflict", func(t *testing.T) {
		base := newBalanceTestRepo()
		repo := &unchangedCASBalanceTestRepo{balanceTestRepo: base}
		svc, cipher, acct := mustNewBalanceTestService(t, base, t0)
		svc.repo = repo

		// 1) Fixed clock T0 == T0 with DB unchanged updates balance via SaveAppleStoreFrameworkStateIfUnchanged.
		row := seedAuthenticatedStoreSession(t, base, cipher, acct, &applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$10.00",
			BalanceKnown:      true,
			BalanceObservedAt: t0,
		})
		client := applenative.NewStoreClient(nil, 5*time.Second)
		client.SetBalanceSnapshot("$19.02", true, t0)
		svc.persistStoreFrameworkState(context.Background(), acct, client, row, "001122334455")

		if repo.unchangedCASCalls.Load() != 1 || base.fwSaveCalls.Load() != 0 {
			t.Fatalf("expected SaveAppleStoreFrameworkStateIfUnchanged=1 legacy=0, got %d / %d", repo.unchangedCASCalls.Load(), base.fwSaveCalls.Load())
		}
		saved, _ := base.GetAppleStoreSession(context.Background(), acct.ID)
		if dto := storeSessionDTO(saved); dto.BalanceDisplay != "$19.02" {
			t.Fatalf("fixed-clock unchanged DB update = %+v, want $19.02", dto)
		}

		// 2) Cross-instance CAS conflict on attempt 1 retries once and merges newer DB balance $88.00@t1.
		row2 := seedAuthenticatedStoreSession(t, base, cipher, acct, &applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$10.00",
			BalanceKnown:      true,
			BalanceObservedAt: t0,
		})
		repo.unchangedCASCalls.Store(0)
		repo.onBeforeUnchanged = func(call int32, accountID int64) {
			if call == 1 {
				// Simulate another instance writing $88.00@t1 before our CAS UPDATE commits.
				rawFW, _ := json.Marshal(applenative.StoreFrameworkState{
					GUID:              "001122334455",
					BalanceDisplay:    "$88.00",
					BalanceKnown:      true,
					BalanceObservedAt: t1,
				})
				base.storeMu.Lock()
				r := base.storeSessions[accountID]
				r.FrameworkState = string(rawFW)
				base.storeSessions[accountID] = r
				base.storeMu.Unlock()
			}
		}
		defer func() { repo.onBeforeUnchanged = nil }()

		client2 := applenative.NewStoreClient(nil, 5*time.Second)
		client2.RestoreFrameworkState(applenative.StoreFrameworkState{
			GUID:              "001122334455",
			LastAuthHost:      "p25-buy.itunes.apple.com",
			BalanceDisplay:    "$15.00",
			BalanceKnown:      true,
			BalanceObservedAt: t0,
		})
		svc.persistStoreFrameworkState(context.Background(), acct, client2, row2, "001122334455")

		if repo.unchangedCASCalls.Load() != 2 {
			t.Fatalf("expected 1 CAS retry (2 calls total), got %d", repo.unchangedCASCalls.Load())
		}
		saved2, _ := base.GetAppleStoreSession(context.Background(), acct.ID)
		dto2 := storeSessionDTO(saved2)
		if !dto2.BalanceKnown || dto2.BalanceDisplay != "$88.00" {
			t.Fatalf("retry merge must preserve newer cross-instance balance $88.00, got %+v", dto2)
		}
		if disp, known, _ := client2.BalanceSnapshot(); !known || disp != "$88.00" {
			t.Fatalf("client snapshot should be updated to merged $88.00, got (%q, %v)", disp, known)
		}
	})

	t.Run("same_second_concurrent_redeem_is_not_overwritten_by_older_refresh", func(t *testing.T) {
		repo := newBalanceTestRepo()
		svc, cipher, acct := mustNewBalanceTestService(t, repo, t0)
		beforeRow := seedAuthenticatedStoreSession(t, repo, cipher, acct, &applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$10.00",
			BalanceKnown:      true,
			BalanceObservedAt: t0.Add(-5 * time.Minute),
		})
		// Concurrent gift-card redeem writes $60.00 at exact same timestamp t0 as refresh's balObservedAt.
		rawConcurrent, _ := json.Marshal(applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$60.00",
			BalanceKnown:      true,
			BalanceObservedAt: t0,
		})
		_ = repo.SaveAppleStoreFrameworkState(context.Background(), acct.ID, accountAppleLoginID(acct), acct.Email, string(rawConcurrent), proxyRevision(acct))

		refreshClient := applenative.NewStoreClient(nil, 5*time.Second)
		refreshClient.SetBalanceSnapshot("$10.00", true, t0)
		svc.persistStoreFrameworkState(context.Background(), acct, refreshClient, beforeRow, "001122334455")

		saved, _ := repo.GetAppleStoreSession(context.Background(), acct.ID)
		if dto := storeSessionDTO(saved); dto.BalanceDisplay != "$60.00" {
			t.Fatalf("same-second concurrent redeem $60.00 was overwritten: %+v", dto)
		}
	})
}

func TestStoreBalanceDualHooksGiftCardAndPurchase(t *testing.T) {
	now := time.Date(2026, 12, 27, 21, 0, 0, 0, time.UTC)
	bagPlist, _ := plist.Marshal(map[string]any{
		"authenticateAccount": "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
		"sign-sap-setup":      "https://buy.itunes.apple.com/setup",
		"sign-sap-setup-cert": "https://buy.itunes.apple.com/cert",
		"sign-sap-version":    "200",
	}, plist.XMLFormat)

	t.Run("giftcard_sap_or_anisette_failure_never_consumes_idempotency_record", func(t *testing.T) {
		for _, mode := range []string{"sap_fail", "anisette_fail"} {
			t.Run(mode, func(t *testing.T) {
				repo := newBalanceTestRepo()
				svc, cipher, acct := mustNewBalanceTestService(t, repo, now)
				seedAuthenticatedStoreSession(t, repo, cipher, acct, &applenative.StoreFrameworkState{
					GUID: "001122334455",
				})
				var submitHTTP atomic.Int32
				origFn := newStoreClientFn
				newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
					rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
						if r.URL.Host == "init.itunes.apple.com" {
							return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(bytes.NewReader(bagPlist)), Request: r}, nil
						}
						submitHTTP.Add(1)
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
					})
					c := applenative.NewStoreClient(rt, 5*time.Second)
					if mode == "sap_fail" {
						c.SAPSigner = func(context.Context, string, applenative.StoreSAPBag, []byte) (string, error) {
							return "", errors.New("sap_failed")
						}
					} else {
						c.SAPSigner = func(context.Context, string, applenative.StoreSAPBag, []byte) (string, error) {
							return base64.StdEncoding.EncodeToString([]byte("sig")), nil
						}
						c.AnisetteHeaders = func(context.Context) (map[string]string, error) {
							return nil, errors.New("anisette_failed")
						}
					}
					return c, nil
				}
				t.Cleanup(func() { newStoreClientFn = origFn })

				_, err := svc.RedeemGiftCard(context.Background(), acct.ID, 1, GiftCardRedeemInput{
					Key:           "gift-fail-" + mode,
					Code:          "XABCD1234EFGH567",
					SubmitURL:     "https://finance-app.itunes.apple.com/redeem/submit",
					ConfirmRedeem: true,
				})
				if !errors.Is(err, applenative.ErrStoreRedeemUnavailable) {
					t.Fatalf("%s RedeemGiftCard err = %v, want ErrStoreRedeemUnavailable", mode, err)
				}
				repo.giftCardMu.Lock()
				consumedCount := len(repo.giftConsumed)
				repo.giftCardMu.Unlock()
				if consumedCount != 0 || submitHTTP.Load() != 0 {
					t.Fatalf("%s must not consume gift card or send HTTP: consumed=%d http=%d", mode, consumedCount, submitHTTP.Load())
				}
			})
		}
	})

	t.Run("purchase_sap_failure_keeps_writeStarted_false_and_success_persists_creditDisplay", func(t *testing.T) {
		repo := newPurchaseBalanceTestRepo()
		svc, cipher, acct := mustNewBalanceTestService(t, repo.balanceTestRepo, now)
		svc.repo = repo
		seedAuthenticatedStoreSession(t, repo.balanceTestRepo, cipher, acct, &applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$20.00",
			BalanceKnown:      true,
			BalanceObservedAt: now.Add(-time.Hour),
		})
		nativeCT, err := cipher.EncryptNativeSession(acct.ID, domain.NativeSessionSecrets{
			AppleID:      accountAppleLoginID(acct),
			ADSID:        "001002-03-4455",
			DSID:         "100200300",
			MMEAuthToken: "mme-auth-token-test",
		}, accountAppleLoginID(acct))
		if err != nil {
			t.Fatalf("EncryptNativeSession: %v", err)
		}
		repo.nativeSessions[acct.ID] = domain.NativeSession{
			AccountID:         acct.ID,
			AppleID:           accountAppleLoginID(acct),
			Status:            "authenticated",
			SessionCiphertext: nativeCT,
		}

		subListJSON := `{"status":0,"result":{"active":[{"subscriptionId":"90001","salableAdamId":"6449562876"}]}}`
		subDetailActive := `{"status":0,"result":{"subscriptionId":"90001","isAutoRenewEnabled":true,"storageAmount":"50 GB","latestPlan":{"displayName":"iCloud+ 50GB"}}}`
		subDetailCanceled := `{"status":0,"result":{"subscriptionId":"90001","isAutoRenewEnabled":false,"storageAmount":"50 GB","latestPlan":{"displayName":"iCloud+ 50GB"}}}`
		cancelOKPlist, _ := plist.Marshal(map[string]any{
			"status":        0,
			"jingleDocType": "purchaseSuccess",
			"creditDisplay": "$12.50",
		}, plist.XMLFormat)

		// Case 1: SAP failure keeps WriteStarted=false.
		origFn := newStoreClientFn
		newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
			rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Host == "init.itunes.apple.com":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(bytes.NewReader(bagPlist)), Request: r}, nil
				case strings.HasSuffix(r.URL.Path, "/list"):
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(subListJSON)), Request: r}, nil
				case strings.HasSuffix(r.URL.Path, "/detail"):
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(subDetailActive)), Request: r}, nil
				default:
					return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
				}
			})
			c := applenative.NewStoreClient(rt, 5*time.Second)
			c.SAPSigner = func(context.Context, string, applenative.StoreSAPBag, []byte) (string, error) {
				return "", errors.New("sap_err")
			}
			return c, nil
		}
		t.Cleanup(func() { newStoreClientFn = origFn })

		_, err = svc.CancelPlusAutoRenew(context.Background(), acct.ID, 1, CancelRenewInput{
			Key:           "cancel-sap-fail-01",
			ConfirmCancel: true,
		})
		if err == nil {
			t.Fatal("expected SAP error")
		}
		if fin := repo.finished["cancel-sap-fail-01"]; fin.WriteStarted {
			t.Fatalf("SAP failure must keep WriteStarted=false, got %+v", fin)
		}

		// Case 2: Cancel succeeds with creditDisplay="$12.50" -> persists new balance to Store framework_state.
		var canceled atomic.Bool
		newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
			rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Host == "init.itunes.apple.com":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(bytes.NewReader(bagPlist)), Request: r}, nil
				case strings.HasSuffix(r.URL.Path, "/list"):
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(subListJSON)), Request: r}, nil
				case strings.HasSuffix(r.URL.Path, "/detail"):
					body := subDetailActive
					if canceled.Load() {
						body = subDetailCanceled
					}
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
				case strings.HasSuffix(r.URL.Path, "/buyProduct"):
					canceled.Store(true)
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/x-apple-plist"}}, Body: io.NopCloser(bytes.NewReader(cancelOKPlist)), Request: r}, nil
				default:
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
				}
			})
			c := applenative.NewStoreClient(rt, 5*time.Second)
			c.SAPSigner = func(context.Context, string, applenative.StoreSAPBag, []byte) (string, error) {
				return base64.StdEncoding.EncodeToString([]byte("sig")), nil
			}
			return c, nil
		}

		outcome, err := svc.CancelPlusAutoRenew(context.Background(), acct.ID, 1, CancelRenewInput{
			Key:           "cancel-bal-ok-01",
			ConfirmCancel: true,
		})
		if err != nil {
			t.Fatalf("CancelPlusAutoRenew err = %v", err)
		}
		if outcome.State != "completed" || !outcome.WriteStarted {
			t.Fatalf("outcome = %+v, want completed + WriteStarted=true", outcome)
		}
		saved, _ := repo.GetAppleStoreSession(context.Background(), acct.ID)
		if dto := storeSessionDTO(saved); !dto.BalanceKnown || dto.BalanceDisplay != "$12.50" {
			t.Fatalf("buyProduct creditDisplay $12.50 was not persisted: %+v", dto)
		}
	})

	t.Run("post_transmit_429_enters_verification_pending_instead_of_failed", func(t *testing.T) {
		repo := newPurchaseBalanceTestRepo()
		svc, cipher, acct := mustNewBalanceTestService(t, repo.balanceTestRepo, now)
		svc.repo = repo
		seedAuthenticatedStoreSession(t, repo.balanceTestRepo, cipher, acct, &applenative.StoreFrameworkState{
			GUID:              "001122334455",
			BalanceDisplay:    "$20.00",
			BalanceKnown:      true,
			BalanceObservedAt: now.Add(-time.Hour),
		})
		nativeCT, err := cipher.EncryptNativeSession(acct.ID, domain.NativeSessionSecrets{
			AppleID:      accountAppleLoginID(acct),
			ADSID:        "001002-03-4455",
			DSID:         "100200300",
			MMEAuthToken: "mme-auth-token-test",
		}, accountAppleLoginID(acct))
		if err != nil {
			t.Fatalf("EncryptNativeSession: %v", err)
		}
		repo.nativeSessions[acct.ID] = domain.NativeSession{
			AccountID:         acct.ID,
			AppleID:           accountAppleLoginID(acct),
			Status:            "authenticated",
			SessionCiphertext: nativeCT,
		}

		subListJSON := `{"status":0,"result":{"active":[{"subscriptionId":"90001","salableAdamId":"6449562876"}]}}`
		subDetailActive := `{"status":0,"result":{"subscriptionId":"90001","isAutoRenewEnabled":true,"storageAmount":"50 GB","latestPlan":{"displayName":"iCloud+ 50GB"}}}`

		origFn := newStoreClientFn
		newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
			rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Host == "init.itunes.apple.com":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/xml"}}, Body: io.NopCloser(bytes.NewReader(bagPlist)), Request: r}, nil
				case strings.HasSuffix(r.URL.Path, "/list"):
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(subListJSON)), Request: r}, nil
				case strings.HasSuffix(r.URL.Path, "/detail"):
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(subDetailActive)), Request: r}, nil
				case strings.HasSuffix(r.URL.Path, "/buyProduct"):
					return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"60"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
				default:
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
				}
			})
			c := applenative.NewStoreClient(rt, 5*time.Second)
			c.SAPSigner = func(context.Context, string, applenative.StoreSAPBag, []byte) (string, error) {
				return base64.StdEncoding.EncodeToString([]byte("sig")), nil
			}
			return c, nil
		}
		t.Cleanup(func() { newStoreClientFn = origFn })

		outcome, err := svc.CancelPlusAutoRenew(context.Background(), acct.ID, 1, CancelRenewInput{
			Key:           "cancel-post-429-01",
			ConfirmCancel: true,
		})
		if err != nil {
			t.Fatalf("post-transmit 429 should return verification_pending outcome without fatal err, got %v", err)
		}
		if outcome.State != "verification_pending" || !outcome.WriteStarted {
			t.Fatalf("post-transmit 429 outcome = %+v, want state=verification_pending + WriteStarted=true", outcome)
		}
		if fin := repo.finished["cancel-post-429-01"]; fin.State != "verification_pending" || !fin.WriteStarted {
			t.Fatalf("persisted attempt must stay verification_pending (never failed), got %+v", fin)
		}
	})
}

func TestStoreJITBackgroundGoroutineLifecycleTracked(t *testing.T) {
	now := time.Date(2026, 12, 27, 21, 30, 0, 0, time.UTC)
	repo := newBalanceTestRepo()
	svc, _, acct := mustNewBalanceTestService(t, repo, now)

	// Verify Service.Close() cancels needsStoreJIT's background context immediately
	// so shutdown is not blocked for 105s, while still waiting for lifecycle release.
	started := make(chan struct{})
	ctxCanceled := make(chan struct{})
	var once sync.Once
	repo.onStoreReadCtx = func(ctx context.Context, _ int64) {
		if _, hasDeadline := ctx.Deadline(); hasDeadline {
			once.Do(func() { close(started) })
			<-ctx.Done()
			select {
			case <-ctxCanceled:
			default:
				close(ctxCanceled)
			}
		}
	}

	callerCtx, callerCancel := context.WithCancel(context.Background())
	go func() {
		<-started
		callerCancel()
	}()

	_, _ = svc.refreshPlusOverview(callerCtx, acct.ID, 1, true)

	closeDone := make(chan struct{})
	go func() {
		svc.Close()
		close(closeDone)
	}()

	select {
	case <-ctxCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("Service.Close() did not cancel needsStoreJIT background context")
	}
	select {
	case <-closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Service.Close() did not complete promptly after cancelling needsStoreJIT background context")
	}
}
