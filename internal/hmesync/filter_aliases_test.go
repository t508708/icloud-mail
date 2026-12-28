package hmesync

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func TestFilterAliasesVerifiedForwardingTargetsAndSafetyGuards(t *testing.T) {
	t.Run("third_party_apple_id_with_icloud_selected_forward_to_allowed", func(t *testing.T) {
		list := apple.ListResult{
			SelectedForwardTo: "Mailbox@iCloud.com",
			ForwardToEmails:   []string{"mailbox@icloud.com"},
			Aliases: []apple.Alias{
				{HME: "Alpha@icloud.com", AnonymousID: "a1", ForwardToEmail: "MAILBOX@icloud.com", IsActive: true},
				{HME: "Beta@icloud.com", AnonymousID: "a2", ForwardToEmail: "mailbox@icloud.com", IsActive: false},
			},
		}
		filtered, inactive, err := filterAliases(list, "owner@gmail.com")
		if err != nil {
			t.Fatalf("filterAliases third-party Apple ID err = %v", err)
		}
		if len(filtered) != 2 || inactive != 1 {
			t.Fatalf("got len=%d inactive=%d, want 2, 1", len(filtered), inactive)
		}
		if filtered[0].ForwardToEmail != "mailbox@icloud.com" || filtered[1].ForwardToEmail != "mailbox@icloud.com" {
			t.Fatalf("forward addresses not normalized: %+v", filtered)
		}
	})

	t.Run("switched_forward_target_allows_verified_and_skips_legacy_unknown_without_failing_batch", func(t *testing.T) {
		list := apple.ListResult{
			SelectedForwardTo: "hub@custom.org",
			ForwardToEmails:   []string{"owner@icloud.com", "hub@custom.org"},
			Aliases: []apple.Alias{
				{HME: "hub-alias@icloud.com", AnonymousID: "id1", ForwardToEmail: "hub@custom.org", IsActive: true},
				{HME: "primary-alias@icloud.com", AnonymousID: "id2", ForwardToEmail: "owner@icloud.com", IsActive: true},
				{HME: "stale-removed@icloud.com", AnonymousID: "id3", ForwardToEmail: "removed-old@gmail.com", IsActive: false},
				{HME: "empty-forward@icloud.com", AnonymousID: "id4", ForwardToEmail: "", IsActive: false},
			},
		}
		filtered, inactive, err := filterAliases(list, "owner@icloud.com")
		if err != nil {
			t.Fatalf("filterAliases switched forward target err = %v", err)
		}
		if len(filtered) != 2 || inactive != 0 {
			t.Fatalf("got len=%d inactive=%d, want 2, 0", len(filtered), inactive)
		}
		if len(list.Aliases)-len(filtered) != 2 {
			t.Fatalf("expected 2 filtered-out legacy aliases, got %d", len(list.Aliases)-len(filtered))
		}
	})

	t.Run("account_channel_single_forward_target_without_account_email_allowed", func(t *testing.T) {
		list := apple.ListResult{
			SelectedForwardTo: "hub@custom.org",
			ForwardToEmails:   []string{"hub@custom.org"},
			Aliases: []apple.Alias{
				{HME: "acct-only@icloud.com", AnonymousID: "acc-1", ForwardToEmail: "hub@custom.org", IsActive: true},
			},
		}
		filtered, inactive, err := filterAliases(list, "owner@icloud.com")
		if err != nil || len(filtered) != 1 || inactive != 0 {
			t.Fatalf("got len=%d inactive=%d err=%v", len(filtered), inactive, err)
		}
	})

	t.Run("empty_uninitialized_directory_returns_empty_without_mismatch", func(t *testing.T) {
		filtered, inactive, err := filterAliases(apple.ListResult{}, "owner@gmail.com")
		if err != nil || len(filtered) != 0 || inactive != 0 {
			t.Fatalf("empty directory got len=%d inactive=%d err=%v", len(filtered), inactive, err)
		}
	})

	t.Run("rejects_invalid_or_inconsistent_forwarding_targets_and_unanchored_foreign_aliases", func(t *testing.T) {
		if _, _, err := filterAliases(apple.ListResult{
			ForwardToEmails: []string{"not-an-email"},
		}, "owner@icloud.com"); !errors.Is(err, ErrUpstream) || Code(err) != CodeUpstreamError {
			t.Fatalf("invalid ForwardToEmails err = %v, want CodeUpstreamError", err)
		}
		if _, _, err := filterAliases(apple.ListResult{
			SelectedForwardTo: "other@icloud.com",
			ForwardToEmails:   []string{"owner@icloud.com"},
		}, "owner@icloud.com"); !errors.Is(err, ErrAccountMismatch) || Code(err) != CodeAccountMismatch {
			t.Fatalf("selected outside ForwardToEmails err = %v, want CodeAccountMismatch", err)
		}
		if _, _, err := filterAliases(apple.ListResult{
			Aliases: []apple.Alias{{HME: "stranger@icloud.com", ForwardToEmail: "stranger@other.com", IsActive: true}},
		}, "owner@icloud.com"); !errors.Is(err, ErrAccountMismatch) || Code(err) != CodeAccountMismatch {
			t.Fatalf("unanchored foreign aliases err = %v, want CodeAccountMismatch", err)
		}
	})
}

func TestSyncAliasesAndConfirmationWithCustomForwardingAndSessionIdentityGuards(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	makeWebSession := func(appleID, dsid string) domain.AppleWebSession {
		raw, err := json.Marshal(apple.Session{
			AppleID: appleID,
			DSID:    dsid,
			Region:  apple.RegionGlobal,
		})
		if err != nil {
			t.Fatal(err)
		}
		return domain.AppleWebSession{
			AccountID:     1,
			AppleID:       appleID,
			Region:        string(apple.RegionGlobal),
			Authenticated: true,
			Ciphertext:    string(raw),
		}
	}

	t.Run("web_sync_imports_and_confirms_pending_for_switched_forward_target_and_third_party_apple_id", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			accountEmail string
			selected     string
			candidates   []string
		}{
			{
				name:         "third_party_apple_id",
				accountEmail: "owner@gmail.com",
				selected:     "mailbox@icloud.com",
				candidates:   []string{"mailbox@icloud.com"},
			},
			{
				name:         "switched_aggregate_forward_target",
				accountEmail: "owner@icloud.com",
				selected:     "hub@custom.org",
				candidates:   []string{"owner@icloud.com", "hub@custom.org"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pendingMatch := domain.Alias{ID: 20, AccountID: 1, Address: "pending-fwd@icloud.com", LastSyncError: domain.AppleAliasConfirmationPending}
				pendingWrong := domain.Alias{ID: 21, AccountID: 1, Address: "wrong-fwd@icloud.com", LastSyncError: domain.AppleAliasConfirmationPending}
				r := &confirmationRepo{
					fakeForwardingRepo: &fakeForwardingRepo{
						account: domain.Account{ID: 1, Email: tc.accountEmail, Enabled: true, MailboxType: domain.MailboxTypeICloud},
						session: makeWebSession(tc.accountEmail, "dsid-1"),
					},
					intent: &store.HMECreationIntent{ID: "i-fwd", AccountID: 1, Address: "intent-fwd@icloud.com", Label: "l1"},
					pending: []domain.PendingAliasAPIKey{
						{Alias: pendingMatch},
						{Alias: pendingWrong},
					},
					known: map[string]domain.Alias{
						pendingMatch.Address: pendingMatch,
						pendingWrong.Address: pendingWrong,
					},
				}
				webClient := &fakeForwardingWebClient{
					validateFn: func(_ context.Context, s apple.Session) (apple.Session, error) { return s, nil },
					listFn: func(_ context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
						return apple.ListResult{
							SelectedForwardTo: tc.selected,
							ForwardToEmails:   tc.candidates,
							Aliases: []apple.Alias{
								{HME: "intent-fwd@icloud.com", AnonymousID: "an-1", ForwardToEmail: tc.selected, IsActive: true, Label: "l1"},
								{HME: "pending-fwd@icloud.com", AnonymousID: "an-2", ForwardToEmail: tc.selected, IsActive: true},
								{HME: "wrong-fwd@icloud.com", AnonymousID: "an-3", ForwardToEmail: "other-old@icloud.com", IsActive: true},
								{HME: "imported-fwd@icloud.com", AnonymousID: "an-4", ForwardToEmail: tc.selected, IsActive: true},
							},
						}, s, nil
					},
				}
				svc, err := New(r, plainSessionCipher{}, webClient, r)
				if err != nil {
					t.Fatal(err)
				}
				svc.now = func() time.Time { return now }
				res, err := svc.SyncAliases(context.Background(), 1)
				if err != nil {
					t.Fatalf("SyncAliases err = %v", err)
				}
				if res.Summary.ReviewedCount != 2 {
					t.Fatalf("ReviewedCount = %d, want 2 (intent + matching pending)", res.Summary.ReviewedCount)
				}
				if res.Summary.Total != 3 || res.Summary.FilteredOutCount != 1 {
					t.Fatalf("Total=%d FilteredOutCount=%d, want 3, 1", res.Summary.Total, res.Summary.FilteredOutCount)
				}
				wantEvents := []string{
					"intent:i-fwd:intent-fwd@icloud.com:l1",
					"pending:pending-fwd@icloud.com",
					"import:intent-fwd@icloud.com",
					"import:pending-fwd@icloud.com",
					"import:imported-fwd@icloud.com",
					"directory",
				}
				if !slices.Equal(r.events, wantEvents) {
					t.Fatalf("events=%v, want %v", r.events, wantEvents)
				}
			})
		}
	})

	t.Run("readSyncDirectory_rejects_mismatched_apple_id_or_dsid_on_validate_and_list", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			validate func(apple.Session) apple.Session
			list     func(apple.Session) apple.Session
		}{
			{
				name:     "validate_apple_id_mismatch",
				validate: func(s apple.Session) apple.Session { s.AppleID = "stranger@icloud.com"; return s },
				list:     func(s apple.Session) apple.Session { return s },
			},
			{
				name:     "validate_dsid_mismatch",
				validate: func(s apple.Session) apple.Session { s.DSID = "dsid-other"; return s },
				list:     func(s apple.Session) apple.Session { return s },
			},
			{
				name:     "list_apple_id_mismatch",
				validate: func(s apple.Session) apple.Session { return s },
				list:     func(s apple.Session) apple.Session { s.AppleID = "stranger@icloud.com"; return s },
			},
			{
				name:     "list_dsid_mismatch",
				validate: func(s apple.Session) apple.Session { return s },
				list:     func(s apple.Session) apple.Session { s.DSID = "dsid-other"; return s },
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := &confirmationRepo{
					fakeForwardingRepo: &fakeForwardingRepo{
						account: domain.Account{ID: 1, Email: "owner@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
						session: makeWebSession("owner@icloud.com", "dsid-1"),
					},
					known: make(map[string]domain.Alias),
				}
				webClient := &fakeForwardingWebClient{
					validateFn: func(_ context.Context, s apple.Session) (apple.Session, error) { return tc.validate(s), nil },
					listFn: func(_ context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
						return apple.ListResult{SelectedForwardTo: "owner@icloud.com", ForwardToEmails: []string{"owner@icloud.com"}}, tc.list(s), nil
					},
				}
				svc, err := New(r, plainSessionCipher{}, webClient, r)
				if err != nil {
					t.Fatal(err)
				}
				svc.now = func() time.Time { return now }
				if _, err := svc.SyncAliases(context.Background(), 1); !errors.Is(err, ErrAccountMismatch) || Code(err) != CodeAccountMismatch {
					t.Fatalf("got err = %v, want CodeAccountMismatch", err)
				}
			})
		}
	})
}

func TestAliasDeletionBatchAndRetirementAllowVerifiedForwardTargets(t *testing.T) {
	list := apple.ListResult{
		SelectedForwardTo: "hub@custom.org",
		ForwardToEmails:   []string{"owner@icloud.com", "hub@custom.org"},
		Aliases: []apple.Alias{
			{HME: "ok-hub@icloud.com", AnonymousID: "id-hub", ForwardToEmail: "hub@custom.org", IsActive: true},
			{HME: "foreign@icloud.com", AnonymousID: "id-foreign", ForwardToEmail: "stranger@other.com", IsActive: true},
		},
	}
	filtered, _, err := filterAliases(list, "owner@icloud.com")
	if err != nil {
		t.Fatalf("filterAliases: %v", err)
	}
	batch := &aliasDeletionBatch{
		account: domain.Account{ID: 1, Email: "owner@icloud.com"},
	}
	batch.setDirectory(list.Aliases, filtered)

	remote, found, err := batch.find("ok-hub@icloud.com")
	if err != nil || !found || remote.AnonymousID != "id-hub" {
		t.Fatalf("find verified hub alias got remote=%+v found=%v err=%v", remote, found, err)
	}
	if _, _, err := batch.find("foreign@icloud.com"); !errors.Is(err, ErrAccountMismatch) || Code(err) != CodeAccountMismatch {
		t.Fatalf("find foreign alias err = %v, want CodeAccountMismatch", err)
	}
	if _, found, err := batch.find("absent@icloud.com"); err != nil || found {
		t.Fatalf("find absent alias got found=%v err=%v, want false, nil", found, err)
	}
}

type accountReconcileRepo struct {
	*confirmationRepo
	localAliases   []domain.Alias
	accountSession domain.AppleWebSession
	savedWebCount  int
}

func (r *accountReconcileRepo) ListAliasesByAccount(context.Context, int64) ([]domain.Alias, error) {
	return r.localAliases, nil
}

func (r *accountReconcileRepo) UpsertAppleWebSession(_ context.Context, session domain.AppleWebSession) (domain.AppleWebSession, error) {
	r.savedWebCount++
	r.session = session
	return session, nil
}

func (r *accountReconcileRepo) GetAppleAccountSession(context.Context, int64) (domain.AppleWebSession, error) {
	if r.accountSession.Ciphertext == "" {
		return domain.AppleWebSession{}, store.ErrNotFound
	}
	return r.accountSession, nil
}

func (r *accountReconcileRepo) UpsertAppleAccountSession(_ context.Context, session domain.AppleWebSession) (domain.AppleWebSession, error) {
	r.accountSession = session
	return session, nil
}

func (r *accountReconcileRepo) DeleteAppleAccountSession(context.Context, int64) error {
	r.accountSession = domain.AppleWebSession{}
	return nil
}

type accountDirectoryWebClient struct {
	*fakeForwardingWebClient
	listAccountFn func(context.Context, apple.AccountSession) (apple.ListResult, apple.AccountSession, error)
}

func (c *accountDirectoryWebClient) ListAccountAliases(ctx context.Context, session apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
	return c.listAccountFn(ctx, session)
}

func TestAliasDeletionBatchRejectsDSIDDriftWithoutSaving(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	initial := apple.Session{AppleID: "owner@icloud.com", DSID: "dsid-1", Region: apple.RegionGlobal}
	raw, err := json.Marshal(initial)
	if err != nil {
		t.Fatal(err)
	}
	repo := &accountReconcileRepo{
		confirmationRepo: &confirmationRepo{
			fakeForwardingRepo: &fakeForwardingRepo{
				account: domain.Account{ID: 1, Email: "owner@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
				session: domain.AppleWebSession{
					AccountID:     1,
					AppleID:       "owner@icloud.com",
					Region:        string(apple.RegionGlobal),
					Authenticated: true,
					Ciphertext:    string(raw),
				},
			},
			known: make(map[string]domain.Alias),
		},
	}
	svc, err := New(repo, plainSessionCipher{}, &fakeForwardingWebClient{}, repo)
	if err != nil {
		t.Fatal(err)
	}
	svc.now = func() time.Time { return now }

	batch := &aliasDeletionBatch{
		s:         svc,
		accountID: 1,
		account:   repo.account,
		record:    repo.session,
		session:   initial,
	}
	drifted := apple.Session{AppleID: "owner@icloud.com", DSID: "dsid-other", Region: apple.RegionGlobal}
	err, stop := batch.acceptResponse(context.Background(), drifted, nil)
	if !errors.Is(err, ErrAccountMismatch) || Code(err) != CodeAccountMismatch || !stop {
		t.Fatalf("acceptResponse DSID drift got err=%v stop=%v, want CodeAccountMismatch, true", err, stop)
	}
	if batch.stopped == nil || batch.session.DSID != "dsid-1" || repo.savedWebCount != 0 {
		t.Fatalf("DSID drift must stop batch without mutating/saving session: stopped=%v dsid=%q saves=%d", batch.stopped, batch.session.DSID, repo.savedWebCount)
	}
}

func TestDirectoryReconciliationCrossChannelForwardingAndSafetyGuards(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	makeAccountSession := func(appleID string) domain.AppleWebSession {
		raw, err := json.Marshal(apple.Session{
			AppleID: appleID,
			Region:  apple.RegionGlobal,
			Account: &apple.AccountSession{
				AppleID:         appleID,
				Region:          apple.RegionGlobal,
				APIKey:          "api-key",
				SCNT:            "scnt-1",
				AuthenticatedAt: now.Add(-time.Minute),
				UpdatedAt:       now.Add(-time.Minute),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return domain.AppleWebSession{
			AccountID:     1,
			AppleID:       appleID,
			Region:        string(apple.RegionGlobal),
			Authenticated: true,
			Ciphertext:    string(raw),
		}
	}

	makeWebSession := func(appleID string) domain.AppleWebSession {
		raw, err := json.Marshal(apple.Session{
			AppleID: appleID,
			DSID:    "dsid-1",
			Region:  apple.RegionGlobal,
		})
		if err != nil {
			t.Fatal(err)
		}
		return domain.AppleWebSession{
			AccountID:     1,
			AppleID:       appleID,
			Region:        string(apple.RegionGlobal),
			Authenticated: true,
			Ciphertext:    string(raw),
		}
	}

	t.Run("merges_account_third_party_forward_target_when_web_empty", func(t *testing.T) {
		repo := &accountReconcileRepo{
			confirmationRepo: &confirmationRepo{
				fakeForwardingRepo: &fakeForwardingRepo{
					account: domain.Account{ID: 1, Email: "owner@gmail.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
					session: makeWebSession("owner@gmail.com"),
				},
				known: make(map[string]domain.Alias),
			},
			localAliases: []domain.Alias{
				{ID: 1, AccountID: 1, Address: "kept@icloud.com", Enabled: true, CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)},
			},
			accountSession: makeAccountSession("owner@gmail.com"),
		}
		client := &accountDirectoryWebClient{
			fakeForwardingWebClient: &fakeForwardingWebClient{
				validateFn: func(_ context.Context, s apple.Session) (apple.Session, error) { return s, nil },
				listFn: func(_ context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
					return apple.ListResult{}, s, nil
				},
			},
			listAccountFn: func(_ context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
				return apple.ListResult{
					SelectedForwardTo: "mailbox@icloud.com",
					ForwardToEmails:   []string{"mailbox@icloud.com"},
					Aliases: []apple.Alias{
						{HME: "kept@icloud.com", AnonymousID: "an-1", ForwardToEmail: "mailbox@icloud.com", IsActive: true},
					},
				}, s, nil
			},
		}
		svc, err := New(repo, plainSessionCipher{}, client, repo)
		if err != nil {
			t.Fatal(err)
		}
		svc.now = func() time.Time { return now }

		merged, ready, err := svc.directoryForReconciliation(context.Background(), repo.account, now, syncDirectory{})
		if err != nil || !ready {
			t.Fatalf("directoryForReconciliation got ready=%v err=%v, want true, nil", ready, err)
		}
		if merged.list.SelectedForwardTo != "mailbox@icloud.com" || len(merged.list.Aliases) != 1 {
			t.Fatalf("merged directory lost account target/alias: %+v", merged.list)
		}
		filtered, _, err := filterAliases(merged.list, repo.account.Email)
		if err != nil || len(filtered) != 1 || filtered[0].HME != "kept@icloud.com" {
			t.Fatalf("filterAliases(merged) got len=%d err=%v", len(filtered), err)
		}
	})

	t.Run("merges_different_web_and_account_forward_targets", func(t *testing.T) {
		repo := &accountReconcileRepo{
			confirmationRepo: &confirmationRepo{
				fakeForwardingRepo: &fakeForwardingRepo{
					account: domain.Account{ID: 1, Email: "owner@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
					session: makeWebSession("owner@icloud.com"),
				},
				known: make(map[string]domain.Alias),
			},
			localAliases: []domain.Alias{
				{ID: 1, AccountID: 1, Address: "web-a@icloud.com", Enabled: true, CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)},
				{ID: 2, AccountID: 1, Address: "acc-b@icloud.com", Enabled: true, CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)},
			},
			accountSession: makeAccountSession("owner@icloud.com"),
		}
		client := &accountDirectoryWebClient{
			fakeForwardingWebClient: &fakeForwardingWebClient{},
			listAccountFn: func(_ context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
				return apple.ListResult{
					SelectedForwardTo: "hub@custom.org",
					ForwardToEmails:   []string{"hub@custom.org"},
					Aliases: []apple.Alias{
						{HME: "acc-b@icloud.com", AnonymousID: "an-b", ForwardToEmail: "hub@custom.org", IsActive: true},
					},
				}, s, nil
			},
		}
		svc, err := New(repo, plainSessionCipher{}, client, repo)
		if err != nil {
			t.Fatal(err)
		}
		svc.now = func() time.Time { return now }

		primary := syncDirectory{
			list: apple.ListResult{
				SelectedForwardTo: "owner@icloud.com",
				ForwardToEmails:   []string{"owner@icloud.com"},
				Aliases: []apple.Alias{
					{HME: "web-a@icloud.com", AnonymousID: "an-a", ForwardToEmail: "owner@icloud.com", IsActive: true},
				},
			},
		}
		merged, ready, err := svc.directoryForReconciliation(context.Background(), repo.account, now, primary)
		if err != nil || !ready {
			t.Fatalf("directoryForReconciliation got ready=%v err=%v, want true, nil", ready, err)
		}
		filtered, _, err := filterAliases(merged.list, repo.account.Email)
		if err != nil || len(filtered) != 2 {
			t.Fatalf("filterAliases(merged) got len=%d err=%v, want 2, nil", len(filtered), err)
		}
	})

	t.Run("aged_pending_absent_from_web_triggers_account_crosscheck", func(t *testing.T) {
		var accountConsulted bool
		aged := now.Add(-30 * time.Hour)
		repo := &accountReconcileRepo{
			confirmationRepo: &confirmationRepo{
				fakeForwardingRepo: &fakeForwardingRepo{
					account: domain.Account{ID: 1, Email: "owner@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
					session: makeWebSession("owner@icloud.com"),
				},
				pending: []domain.PendingAliasAPIKey{
					{
						Alias: domain.Alias{
							ID:            55,
							AccountID:     1,
							Address:       "aged-pending@icloud.com",
							Enabled:       false,
							LastSyncError: domain.AppleAliasConfirmationPending,
							CreatedAt:     aged,
							UpdatedAt:     aged,
						},
						CreatedAt: aged,
					},
				},
				known: make(map[string]domain.Alias),
			},
			// ListAliasesByAccount omits APPLE_ALIAS_CONFIRMATION_PENDING rows.
			localAliases:   nil,
			accountSession: makeAccountSession("owner@icloud.com"),
		}
		client := &accountDirectoryWebClient{
			fakeForwardingWebClient: &fakeForwardingWebClient{},
			listAccountFn: func(_ context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
				accountConsulted = true
				return apple.ListResult{
					SelectedForwardTo: "owner@icloud.com",
					ForwardToEmails:   []string{"owner@icloud.com"},
					Aliases: []apple.Alias{
						{HME: "aged-pending@icloud.com", AnonymousID: "an-55", ForwardToEmail: "owner@icloud.com", IsActive: true},
					},
				}, s, nil
			},
		}
		svc, err := New(repo, plainSessionCipher{}, client, repo)
		if err != nil {
			t.Fatal(err)
		}
		svc.now = func() time.Time { return now }

		primary := syncDirectory{
			list: apple.ListResult{
				SelectedForwardTo: "owner@icloud.com",
				ForwardToEmails:   []string{"owner@icloud.com"},
			},
		}
		merged, ready, err := svc.directoryForReconciliation(context.Background(), repo.account, now, primary)
		if err != nil || !ready || !accountConsulted {
			t.Fatalf("got ready=%v consulted=%v err=%v, want true, true, nil", ready, accountConsulted, err)
		}
		if len(merged.list.Aliases) != 1 || merged.list.Aliases[0].HME != "aged-pending@icloud.com" {
			t.Fatalf("expected aged pending alias preserved by crosscheck: %+v", merged.list.Aliases)
		}
	})

	t.Run("account_fallback_sync_never_deletes_orphan_intent_or_timed_out_drafts", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			aliases []apple.Alias
		}{
			{
				name:    "non_empty_account_directory_preserves_unanchored_web_intent",
				aliases: []apple.Alias{{HME: "other@icloud.com", AnonymousID: "an-1", ForwardToEmail: "owner@icloud.com", IsActive: true}},
			},
			{
				name:    "empty_account_directory_preserves_intent_and_timed_out_drafts",
				aliases: nil,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				repo := &accountReconcileRepo{
					confirmationRepo: &confirmationRepo{
						fakeForwardingRepo: &fakeForwardingRepo{
							account: domain.Account{ID: 1, Email: "owner@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
							session: makeWebSession("owner@icloud.com"),
						},
						intent: &store.HMECreationIntent{
							ID:         "web-intent-1",
							AccountID:  1,
							Channel:    "icloud_web",
							Label:      "web-lbl",
							LeaseUntil: now.Add(-15 * time.Minute),
							CreatedAt:  now.Add(-20 * time.Minute),
						},
						known: make(map[string]domain.Alias),
					},
					accountSession: makeAccountSession("owner@icloud.com"),
				}
				client := &accountDirectoryWebClient{
					fakeForwardingWebClient: &fakeForwardingWebClient{
						validateFn: func(_ context.Context, s apple.Session) (apple.Session, error) {
							return s, apple.ErrInvalidSession
						},
					},
					listAccountFn: func(_ context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
						return apple.ListResult{
							SelectedForwardTo: "owner@icloud.com",
							ForwardToEmails:   []string{"owner@icloud.com"},
							Aliases:           tc.aliases,
						}, s, nil
					},
				}
				svc, err := New(repo, plainSessionCipher{}, client, repo)
				if err != nil {
					t.Fatal(err)
				}
				svc.now = func() time.Time { return now }

				res, err := svc.SyncAliases(context.Background(), 1)
				if err != nil {
					t.Fatalf("SyncAliases fallback err = %v", err)
				}
				if res.DirectorySource != "apple_account" {
					t.Fatalf("DirectorySource = %q, want apple_account", res.DirectorySource)
				}
				if repo.intent == nil {
					t.Fatalf("account fallback must never delete orphan web creation intent, events=%v", repo.events)
				}
				if slices.Contains(repo.events, "delete") || slices.Contains(repo.events, "timeout") {
					t.Fatalf("account fallback must not run delete/timeout pruning: events=%v", repo.events)
				}
			})
		}
	})

	t.Run("sync_aliases_merged_directory_confirms_account_sourced_pending_and_preserves_web_snapshot", func(t *testing.T) {
		aged := now.Add(-30 * time.Hour)
		agedPending := domain.Alias{
			ID:            77,
			AccountID:     1,
			Address:       "aged-b@icloud.com",
			Enabled:       false,
			LastSyncError: domain.AppleAliasConfirmationPending,
			CreatedAt:     aged,
			UpdatedAt:     aged,
		}
		repo := &accountReconcileRepo{
			confirmationRepo: &confirmationRepo{
				fakeForwardingRepo: &fakeForwardingRepo{
					account: domain.Account{ID: 1, Email: "owner@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
					session: makeWebSession("owner@icloud.com"),
				},
				pending: []domain.PendingAliasAPIKey{
					{Alias: agedPending, CreatedAt: aged},
				},
				known: map[string]domain.Alias{
					agedPending.Address: agedPending,
				},
			},
			accountSession: makeAccountSession("owner@icloud.com"),
		}
		client := &accountDirectoryWebClient{
			fakeForwardingWebClient: &fakeForwardingWebClient{
				validateFn: func(_ context.Context, s apple.Session) (apple.Session, error) { return s, nil },
				listFn: func(_ context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
					return apple.ListResult{
						SelectedForwardTo: "owner@icloud.com",
						ForwardToEmails:   []string{"owner@icloud.com"},
						Aliases: []apple.Alias{
							{HME: "web-a@icloud.com", AnonymousID: "an-a", ForwardToEmail: "owner@icloud.com", IsActive: true},
						},
					}, s, nil
				},
			},
			listAccountFn: func(_ context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
				return apple.ListResult{
					SelectedForwardTo: "hub@custom.org",
					ForwardToEmails:   []string{"hub@custom.org"},
					Aliases: []apple.Alias{
						{HME: "aged-b@icloud.com", AnonymousID: "an-b", ForwardToEmail: "hub@custom.org", IsActive: true},
					},
				}, s, nil
			},
		}
		svc, err := New(repo, plainSessionCipher{}, client, repo)
		if err != nil {
			t.Fatal(err)
		}
		svc.now = func() time.Time { return now }

		res, err := svc.SyncAliases(context.Background(), 1)
		if err != nil {
			t.Fatalf("SyncAliases merged confirm err = %v", err)
		}
		if res.Summary.ReviewedCount != 1 || !slices.Contains(repo.events, "pending:aged-b@icloud.com") {
			t.Fatalf("account-sourced aged pending should confirm via account selected target: reviewed=%d events=%v", res.Summary.ReviewedCount, repo.events)
		}
		if !repo.hasSnap || repo.snapshot.Source != "icloud_web" || !repo.snapshot.Complete ||
			repo.snapshot.SelectedForwardTo != "owner@icloud.com" || !slices.Equal(repo.snapshot.ForwardToEmails, []string{"owner@icloud.com"}) {
			t.Fatalf("web forwarding snapshot polluted by account merge: %+v", repo.snapshot)
		}
	})

	t.Run("sync_aliases_web_empty_merged_account_snapshot_marked_account_incomplete", func(t *testing.T) {
		repo := &accountReconcileRepo{
			confirmationRepo: &confirmationRepo{
				fakeForwardingRepo: &fakeForwardingRepo{
					account: domain.Account{ID: 1, Email: "owner@gmail.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
					session: makeWebSession("owner@gmail.com"),
				},
				known: make(map[string]domain.Alias),
			},
			localAliases: []domain.Alias{
				{ID: 1, AccountID: 1, Address: "kept@icloud.com", Enabled: true, CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)},
			},
			accountSession: makeAccountSession("owner@gmail.com"),
		}
		client := &accountDirectoryWebClient{
			fakeForwardingWebClient: &fakeForwardingWebClient{
				validateFn: func(_ context.Context, s apple.Session) (apple.Session, error) { return s, nil },
				listFn: func(_ context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
					return apple.ListResult{}, s, nil
				},
			},
			listAccountFn: func(_ context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
				return apple.ListResult{
					SelectedForwardTo: "mailbox@icloud.com",
					ForwardToEmails:   []string{"mailbox@icloud.com"},
					Aliases: []apple.Alias{
						{HME: "kept@icloud.com", AnonymousID: "an-1", ForwardToEmail: "mailbox@icloud.com", IsActive: true},
					},
				}, s, nil
			},
		}
		svc, err := New(repo, plainSessionCipher{}, client, repo)
		if err != nil {
			t.Fatal(err)
		}
		svc.now = func() time.Time { return now }

		res, err := svc.SyncAliases(context.Background(), 1)
		if err != nil {
			t.Fatalf("SyncAliases web-empty account-merge err = %v", err)
		}
		if res.Summary.Total != 1 {
			t.Fatalf("Summary.Total = %d, want 1", res.Summary.Total)
		}
		if !repo.hasSnap || repo.snapshot.Source != "apple_account" || repo.snapshot.Complete ||
			repo.snapshot.SelectedForwardTo != "mailbox@icloud.com" || !slices.Equal(repo.snapshot.ForwardToEmails, []string{"mailbox@icloud.com"}) {
			t.Fatalf("account-supplied snapshot must record source=apple_account complete=false: %+v", repo.snapshot)
		}
	})
}
