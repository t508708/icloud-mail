package applefamily

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

const familyInvitationTTL = 15 * time.Minute

var (
	ErrFamilyTargetInvalid = errors.New("FAMILY_TARGET_INVALID")
	ErrInvitationExpired   = errors.New("FAMILY_INVITATION_EXPIRED")
)

type familyChange func(*applenative.FamilyClient, context.Context, applenative.FamilyCredentials) (domain.FamilySnapshot, error)

func (s *Service) clearFamilyAvailability(ctx context.Context, accountID int64) {
	// The remote operation may have exhausted its deadline. Give local cleanup
	// its own budget, after releasing the snapshot source locks.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	s.clearNativeHMEUnavailableFlag(cleanup, accountID)
}

func (s *Service) runFamilyChange(ctx context.Context, connection *familyConnection, change familyChange) (FamilyStatus, error) {
	return s.runFamilyChangeReplayable(ctx, connection, nil, change)
}

func (s *Service) runFamilyChangeReplayable(ctx context.Context, connection *familyConnection, canReplay func() bool, change familyChange) (FamilyStatus, error) {
	return s.runFamilyChangeTracked(ctx, connection, canReplay, "", false, change)
}

func isFamilyAuthRejectedBeforeWrite(err error) bool {
	if err == nil || isNativeRecoveryStopLossError(err) || errors.Is(err, applenative.ErrFamilyWriteUnconfirmed) {
		return false
	}
	var upErr *applenative.FamilyUpstreamError
	if !errors.As(err, &upErr) || upErr == nil {
		return false
	}
	return upErr.IsAuthRejectedBeforeWrite() && (upErr.HTTPStatus == http.StatusUnauthorized || upErr.HTTPStatus == http.StatusMisdirectedRequest)
}

func isJoinFamilyStorageFatalError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, applenative.ErrRateLimited) || errors.Is(err, applenative.ErrCodeCooldown) ||
		errors.Is(err, ErrEgressOpen) ||
		errors.Is(err, applenative.ErrNativeSessionExpired) ||
		errors.Is(err, applenative.ErrDeviceIdentityRequired) ||
		errors.Is(err, applenative.ErrAnisetteFailed) ||
		errors.Is(err, applenative.ErrUpstreamService) ||
		errors.Is(err, applenative.ErrFamilyWriteUnconfirmed) ||
		errors.Is(err, applenative.ErrAccountLocked) ||
		errors.Is(err, applenative.ErrSignInRestricted) ||
		errors.Is(err, ErrAuthRequired) ||
		isNativeRecoveryStopLossError(err) {
		return true
	}
	var retryErr *applenative.RetryError
	if errors.As(err, &retryErr) && retryErr != nil {
		return true
	}
	var recErr *applenative.NativeSessionRecoveryError
	if errors.As(err, &recErr) && recErr != nil {
		return true
	}
	var upErr *applenative.FamilyUpstreamError
	if errors.As(err, &upErr) && upErr != nil {
		if upErr.HTTPStatus == http.StatusUnauthorized ||
			upErr.HTTPStatus == http.StatusForbidden ||
			upErr.HTTPStatus == http.StatusMisdirectedRequest ||
			upErr.HTTPStatus == http.StatusTooManyRequests ||
			upErr.HTTPStatus >= 500 ||
			upErr.HTTPStatus == 0 {
			return true
		}
	}
	return false
}

func (s *Service) runFamilyChangeTracked(ctx context.Context, connection *familyConnection, canReplay func() bool, reason string, observeGuard bool, change familyChange) (FamilyStatus, error) {
	if err := s.familyWriteGuard(connection, nil)(ctx); err != nil {
		return FamilyStatus{}, err
	}
	generation, err := s.familySnapshotGeneration(ctx, connection.account.ID)
	if err != nil {
		return FamilyStatus{}, err
	}
	var snapshot domain.FamilySnapshot
	previous, _ := s.repo.GetFamilySnapshot(ctx, connection.account.ID)
	externalGuard := connection.client.BeforeWrite
	writeAttempted := false
	eventRecorded := false
	attachGuard := func() {
		baseGuard := s.familyWriteGuard(connection, externalGuard)
		connection.client.BeforeWrite = func(callCtx context.Context) error {
			if err := baseGuard(callCtx); err != nil {
				return err
			}
			if observeGuard {
				if err := s.checkFamilyAddObserveGuard(callCtx, connection.account.ID, connection.peerAccountID); err != nil {
					return err
				}
			}
			if !eventRecorded && reason != "" {
				s.RecordSensitiveBusinessEvent(callCtx, connection.account.ID, domain.AntiBanEventKindFamilyChange, reason)
				eventRecorded = true
			}
			writeAttempted = true
			return nil
		}
	}
	attachGuard()
	defer func() { connection.client.BeforeWrite = externalGuard }()
	snapshot, err = change(connection.client, ctx, connection.creds)
	replayEligible := err != nil &&
		(canReplay == nil || canReplay()) &&
		!isNativeRecoveryStopLossError(err) &&
		!errors.Is(err, applenative.ErrFamilyWriteUnconfirmed) &&
		((!writeAttempted && errors.Is(err, applenative.ErrNativeSessionExpired)) || isFamilyAuthRejectedBeforeWrite(err))
	if replayEligible {
		if recErr := s.refreshNativeDelegateSession(ctx, connection); recErr == nil {
			attachGuard()
			snapshot, err = change(connection.client, ctx, connection.creds)
		} else {
			err = &applenative.NativeSessionRecoveryError{Cause: recErr}
		}
	}
	s.invalidateDirectAddCache(connection.account.ID)
	if connection.peerAccountID > 0 {
		s.invalidateDirectAddCache(connection.peerAccountID)
	}
	if err != nil {
		if errors.Is(err, applenative.ErrFamilyWriteUnconfirmed) {
			// 写后确认超时时，主动做一次短超时状态回读，避免远端实际已生效但本地仍停留旧快照。
			syncCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
			_, _ = s.refreshConnectedFamily(syncCtx, connection)
			stop()
		}
		return FamilyStatus{}, s.familyConnectionError(ctx, connection, err)
	}
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer stop()
	var result FamilyStatus
	err = s.withFamilySourceLocks(saveCtx, connection.account.ID, connection.peerAccountID, func() error {
		if err := s.checkFamilyConnection(saveCtx, connection); err != nil {
			return err
		}
		if externalGuard != nil {
			if err := externalGuard(saveCtx); err != nil {
				return err
			}
		}
		snapshot.AccountID = connection.account.ID
		snapshot = s.enrichFamilyMembers(saveCtx, snapshot)
		related := snapshot
		related.Members = append(append([]domain.FamilyMember{}, snapshot.Members...), previous.Members...)
		if err := s.invalidateFamilyRelatedState(saveCtx, related, connection.account.ID); err != nil {
			return err
		}
		var err error
		result, err = s.saveFamilySnapshot(saveCtx, connection.account, snapshot, generation+1)
		return err
	})
	if err == nil && (previous.Member != snapshot.Member || previous.StorageParticipating != snapshot.StorageParticipating ||
		previous.StorageAvailable != snapshot.StorageAvailable || previous.StorageEnabled != snapshot.StorageEnabled ||
		previous.StorageSharedService != snapshot.StorageSharedService || previous.StorageBytes != snapshot.StorageBytes ||
		len(previous.Members) != len(snapshot.Members)) {
		cleared := map[int64]bool{connection.account.ID: true}
		s.clearFamilyAvailability(saveCtx, connection.account.ID)
		for _, member := range snapshot.Members {
			if member.LocalAccountID > 0 && !cleared[member.LocalAccountID] {
				cleared[member.LocalAccountID] = true
				s.clearFamilyAvailability(saveCtx, member.LocalAccountID)
			}
		}
		for _, member := range previous.Members {
			if member.LocalAccountID > 0 && !cleared[member.LocalAccountID] {
				cleared[member.LocalAccountID] = true
				s.clearFamilyAvailability(saveCtx, member.LocalAccountID)
			}
		}
	}
	return result, err
}

func (s *Service) checkFamilyAccount(ctx context.Context, before domain.Account) error {
	current, err := s.repo.GetAccount(ctx, before.ID)
	if err != nil {
		return err
	}
	if !sameNativeAccount(before, current) || before.MailboxConfigVersion != current.MailboxConfigVersion {
		return ErrAccountUnavailable
	}
	return nil
}

func (s *Service) changeFamily(ctx context.Context, accountID int64, change familyChange) (FamilyStatus, error) {
	return s.changeFamilyTracked(ctx, accountID, "", false, change)
}

func (s *Service) changeFamilyTracked(ctx context.Context, accountID int64, reason string, observeGuard bool, change familyChange) (FamilyStatus, error) {
	var result FamilyStatus
	err := s.withFamilyOperation(ctx, accountID, 0, func() error {
		if err := s.EnsureNativeSession(ctx, accountID); err != nil {
			return err
		}
		connection, err := s.openFamily(ctx, accountID)
		if err != nil {
			return err
		}
		defer connection.close()
		result, err = s.runFamilyChangeTracked(ctx, connection, nil, reason, observeGuard, change)
		return err
	})
	return result, err
}

func (s *Service) CreateFamily(ctx context.Context, accountID int64) (FamilyStatus, error) {
	result, err := s.changeFamily(ctx, accountID, (*applenative.FamilyClient).CreateFamily)
	if err != nil {
		return result, err
	}
	if result.Snapshot != nil && result.Snapshot.Organizer {
		refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_, _ = s.LoadPlusOverview(refreshCtx, accountID, 0, true)
		if refreshed, statusErr := s.GetFamilyStatus(refreshCtx, accountID); statusErr == nil && refreshed.Snapshot != nil {
			result = refreshed
		}
	}
	return result, nil
}

func (s *Service) ShareICloudStorage(ctx context.Context, accountID int64) (FamilyStatus, error) {
	return s.changeFamily(ctx, accountID, (*applenative.FamilyClient).ShareICloudStorage)
}

func (s *Service) JoinSharedStorage(ctx context.Context, accountID int64) (FamilyStatus, error) {
	var result FamilyStatus
	err := s.withFamilyOperation(ctx, accountID, 0, func() error {
		if err := s.EnsureNativeSession(ctx, accountID); err != nil {
			return err
		}
		connection, err := s.openFamily(ctx, accountID)
		if err != nil {
			return err
		}
		defer connection.close()
		result, err = s.joinConnectedSharedStorage(ctx, connection)
		return err
	})
	return result, err
}

func (s *Service) LeaveSharedStorage(ctx context.Context, accountID int64) (FamilyStatus, error) {
	var result FamilyStatus
	err := s.withFamilyOperation(ctx, accountID, 0, func() error {
		if err := s.EnsureNativeSession(ctx, accountID); err != nil {
			return err
		}
		connection, err := s.openFamily(ctx, accountID)
		if err != nil {
			return err
		}
		defer connection.close()
		result, err = s.leaveConnectedSharedStorage(ctx, connection)
		return err
	})
	return result, err
}

func (s *Service) syncStorageSourcePreference(ctx context.Context, accountID int64, source string) {
	if repo, ok := s.repo.(interface {
		SetFamilyStorageSource(context.Context, int64, string) error
	}); ok {
		_ = repo.SetFamilyStorageSource(ctx, accountID, source)
	}
}

func (s *Service) joinConnectedSharedStorage(ctx context.Context, connection *familyConnection) (FamilyStatus, error) {
	current, err := s.refreshConnectedFamily(ctx, connection)
	if err != nil {
		return current, err
	}
	if current.Snapshot == nil || !current.Snapshot.Member {
		return FamilyStatus{}, ErrFamilyStorageSourceInvalid
	}
	if current.Snapshot.Organizer {
		if current.Snapshot.StorageParticipating && current.Snapshot.StorageEnabled {
			s.syncStorageSourcePreference(ctx, connection.account.ID, store.FamilyStorageSourceShared)
			return current, nil
		}
		return FamilyStatus{}, ErrFamilyStorageOrganizer
	}
	if current.Snapshot.StorageKnown && current.Snapshot.StorageAvailable && current.Snapshot.StorageParticipating && current.Snapshot.StorageEnabled {
		s.syncStorageSourcePreference(ctx, connection.account.ID, store.FamilyStorageSourceShared)
		s.clearFamilyAvailability(ctx, connection.account.ID)
		return current, nil
	}
	updated, err := s.runFamilyChange(ctx, connection, (*applenative.FamilyClient).JoinSharedStorage)
	if err != nil {
		return FamilyStatus{}, err
	}
	s.syncStorageSourcePreference(ctx, connection.account.ID, store.FamilyStorageSourceShared)
	s.clearFamilyAvailability(ctx, connection.account.ID)
	return updated, nil
}

func (s *Service) leaveConnectedSharedStorage(ctx context.Context, connection *familyConnection) (FamilyStatus, error) {
	current, err := s.refreshConnectedFamily(ctx, connection)
	if err != nil {
		return current, err
	}
	if current.Snapshot == nil || !current.Snapshot.Member {
		return FamilyStatus{}, ErrFamilyStorageSourceInvalid
	}
	if current.Snapshot.Organizer {
		return FamilyStatus{}, ErrFamilyStorageOrganizer
	}
	if current.Snapshot.StorageKnown && !current.Snapshot.StorageParticipating {
		s.syncStorageSourcePreference(ctx, connection.account.ID, store.FamilyStorageSourcePersonal)
		return current, nil
	}
	updated, err := s.runFamilyChange(ctx, connection, (*applenative.FamilyClient).LeaveSharedStorage)
	if err != nil {
		return FamilyStatus{}, err
	}
	s.syncStorageSourcePreference(ctx, connection.account.ID, store.FamilyStorageSourcePersonal)
	return updated, nil
}

func (s *Service) EnableFamilyStorageSharing(ctx context.Context, accountID int64) (FamilyStatus, error) {
	var result FamilyStatus
	err := s.withFamilyOperation(ctx, accountID, 0, func() error {
		if err := s.EnsureNativeSession(ctx, accountID); err != nil {
			return err
		}
		connection, err := s.openFamily(ctx, accountID)
		if err != nil {
			return err
		}
		defer connection.close()
		result, err = s.refreshConnectedFamily(ctx, connection)
		if err != nil {
			return err
		}
		if result.Snapshot == nil || !result.Snapshot.Member {
			result, err = s.runFamilyChange(ctx, connection, (*applenative.FamilyClient).CreateFamily)
			if err != nil {
				return err
			}
		}
		if result.Snapshot != nil && result.Snapshot.Organizer && result.Snapshot.StorageParticipating && result.Snapshot.StorageEnabled && result.Snapshot.StorageSharedService {
			return nil
		}
		result, err = s.runFamilyChange(ctx, connection, (*applenative.FamilyClient).ShareICloudStorage)
		return err
	})
	return result, err
}

func familyRawSnapshotContainsTarget(snap domain.FamilySnapshot, targetID int64, targetDSID string, targetCandidates []string) bool {
	if !snap.Member {
		return false
	}
	wantDSIDKey := domain.FamilyUsageDSIDKey(targetDSID)
	if wantDSIDKey != "" {
		for _, member := range snap.Members {
			if member.DSIDKey != "" && strings.EqualFold(member.DSIDKey, wantDSIDKey) {
				return true
			}
		}
	}
	return familySnapshotContainsTarget(&Snapshot{FamilySnapshot: &snap}, targetID, targetCandidates)
}

func (s *Service) JoinFamilyOrganizer(ctx context.Context, targetID, organizerID, adminID int64, password []byte, options MemberAddOptions) (MemberAddResult, error) {
	defer clear(password)
	var result MemberAddResult
	if targetID < 1 || organizerID < 1 || targetID == organizerID || adminID < 1 {
		return result, ErrFamilyTargetInvalid
	}
	if _, err := s.requireEnabledICloudFamilyAccount(ctx, targetID); err != nil {
		return result, err
	}
	if _, err := s.requireEnabledICloudFamilyAccount(ctx, organizerID); err != nil {
		return result, err
	}
	err := s.withFamilyOperationContext(ctx, organizerID, targetID, func(ctx context.Context) error {
		return s.WithCodePermit(ctx, targetID, func(ctx context.Context) error {
			joined := false
			err := s.withFamilyOperation(ctx, organizerID, targetID, func() error {
				targetAccount, err := s.repo.GetAccount(ctx, targetID)
				if err != nil {
					return err
				}
				if !sameNativeAccount(targetAccount, targetAccount) {
					return ErrFamilyTargetInvalid
				}
				alreadyInOrganizerFamily := false
				if orgSnap, snapErr := s.repo.GetFamilySnapshot(ctx, organizerID); snapErr == nil && orgSnap.Member && orgSnap.Organizer {
					localDSID, localCandidates := s.targetFamilyIdentity(ctx, targetAccount, nil)
					alreadyInOrganizerFamily = familyRawSnapshotContainsTarget(orgSnap, targetID, localDSID, localCandidates)
				}
				if !alreadyInOrganizerFamily {
					if err := s.verifyFamilyAccountsRegionCompatible(ctx, organizerID, targetID); err != nil {
						return err
					}
				}
				if err := s.EnsureNativeSession(ctx, organizerID); err != nil {
					return err
				}
				organizer, err := s.openFamily(ctx, organizerID)
				if err != nil {
					return err
				}
				defer organizer.close()
				organizerStatus, err := s.refreshConnectedFamily(ctx, organizer)
				if err != nil {
					return err
				}
				targetDSID, targetCandidates := s.targetFamilyIdentity(ctx, targetAccount, nil)
				contains := false
				if organizerStatus.Snapshot != nil && organizerStatus.Snapshot.FamilySnapshot != nil {
					if !organizerStatus.Snapshot.Member || !organizerStatus.Snapshot.Organizer {
						return applenative.ErrFamilyPrecondition
					}
					// organizerStatus.Snapshot 已经过 familySnapshotForViewer 脱敏，
					// 优先读取刚刚持久化的未脱敏原始快照做权威 DSID/明文匹配，避免掩码导致误判未入组。
					if rawSnap, rawErr := s.repo.GetFamilySnapshot(ctx, organizerID); rawErr == nil && rawSnap.Member && rawSnap.Organizer {
						contains = familyRawSnapshotContainsTarget(rawSnap, targetID, targetDSID, targetCandidates)
					} else {
						contains = familySnapshotContainsTarget(organizerStatus.Snapshot, targetID, targetCandidates)
					}
				} else {
					contains, err = organizer.client.FamilyContainsMemberWithIdentity(ctx, organizer.creds, targetDSID, targetCandidates...)
					if err != nil {
						return s.familyConnectionError(ctx, organizer, err)
					}
				}
				if !contains {
					// 复用本次已刷新的组织者状态预热直加预检缓存，减少后续 StartFamilyMemberAddWithOptions 的重复查询。
					if ts, tsErr := s.repo.GetNativeSession(ctx, targetID); tsErr == nil {
						if preErr := s.checkDirectAddCached(ctx, organizer, targetAccount, ts, targetDSID, targetCandidates); preErr != nil {
							mapped := s.familyConnectionError(ctx, organizer, preErr)
							if ctx.Err() != nil || errors.Is(mapped, applenative.ErrRateLimited) || errors.Is(mapped, applenative.ErrCodeCooldown) || errors.Is(mapped, ErrEgressOpen) {
								return mapped
							}
						}
					}
					return nil
				}
				if err := s.EnsureNativeSession(ctx, targetID); err != nil {
					return err
				}
				target, err := s.openFamily(ctx, targetID)
				if err != nil {
					return err
				}
				defer target.close()
				if !options.AutoJoinStorage {
					current, refreshErr := s.refreshConnectedFamily(ctx, target)
					if refreshErr != nil && isJoinFamilyStorageFatalError(refreshErr) {
						return refreshErr
					}
					s.clearFamilyAvailability(ctx, targetID)
					joined = true
					result = MemberAddResult{
						Status:              "added",
						TargetAccountID:     targetID,
						TargetEmail:         target.account.Email,
						OrganizerFamily:     &organizerStatus,
						TargetStorageJoined: refreshErr == nil && confirmedTargetStorage(current.Snapshot),
					}
					return nil
				}
				current, storageErr := s.joinConnectedSharedStorage(ctx, target)
				if storageErr != nil && isJoinFamilyStorageFatalError(storageErr) {
					return storageErr
				}
				s.clearFamilyAvailability(ctx, targetID)
				joined = true
				result = MemberAddResult{Status: "added", TargetAccountID: targetID, TargetEmail: target.account.Email, OrganizerFamily: &organizerStatus,
					TargetStorageJoined: storageErr == nil && confirmedTargetStorage(current.Snapshot)}
				if !result.TargetStorageJoined {
					result.TargetStorageError = "成员已在家庭组，目标账号的共享存储尚未确认"
				}
				return nil
			})
			if err != nil || joined {
				return err
			}
			result, err = s.StartFamilyMemberAddWithOptions(ctx, organizerID, targetID, adminID, password, options)
			return err
		})
	})
	return result, err
}

func (s *Service) requireEnabledICloudFamilyAccount(ctx context.Context, accountID int64) (domain.Account, error) {
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return domain.Account{}, err
	}
	if !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return domain.Account{}, ErrFamilyTargetInvalid
	}
	return account, nil
}

type FamilyCandidate struct {
	AccountRole          string `json:"account_role"`
	AccountID            int64  `json:"account_id"`
	Name                 string `json:"name,omitempty"`
	Email                string `json:"email"`
	AliasCount           int    `json:"alias_count"`
	DisabledAliasCount   int    `json:"disabled_alias_count,omitempty"`
	NativeStatus         string `json:"native_status"`
	InFamily             bool   `json:"in_family"`
	HasSavedPassword     bool   `json:"has_saved_password"`
	EligibleLocal        bool   `json:"eligible_local"`
	CheckCode            string `json:"check_code,omitempty"`
	IneligibleReason     string `json:"ineligible_reason"`
	StoreCurrency        string `json:"store_currency"`
	StoreFrontPrefix     string `json:"store_front_prefix,omitempty"`
	MarketCode           string `json:"market_code,omitempty"`
	MarketLabel          string `json:"market_label,omitempty"`
	Region               string `json:"region,omitempty"`
	RegionLabel          string `json:"region_label,omitempty"`
	RegionMismatch       bool   `json:"region_mismatch,omitempty"`
	RegionMismatchReason string `json:"region_mismatch_reason,omitempty"`
}

type FamilyLiveCheck struct {
	TargetAccountID      int64  `json:"target_account_id"`
	RegionCompatible     bool   `json:"region_compatible"`
	ValidICloud          bool   `json:"is_valid_icloud_account"`
	TermsAccepted        bool   `json:"terms_accepted"`
	SkipPayment          bool   `json:"skip_payment_verification"`
	PVKEnabled           bool   `json:"pvk_enabled"`
	SendInvitationOnly   bool   `json:"send_invitation_only"`
	CanAddDirect         bool   `json:"can_add_direct"`
	CheckCode            string `json:"check_code"`
	OrganizerMarketLabel string `json:"organizer_market_label,omitempty"`
	TargetMarketLabel    string `json:"target_market_label,omitempty"`
	Reason               string `json:"reason"`
}

type FamilyCandidates struct {
	Candidates []FamilyCandidate `json:"candidates"`
	LiveCheck  *FamilyLiveCheck  `json:"live_check"`
}

func liveCheckPreconditionReason(check, mismatchSummary string) string {
	switch check {
	case "region_mismatch":
		if mismatchSummary != "" {
			return fmt.Sprintf("地区不一致（%s）", mismatchSummary)
		}
		return "地区不一致"
	case "invalid_icloud_account":
		return "未激活 iCloud"
	case "terms_not_accepted":
		return "未同意 iCloud 条款"
	case "organizer_payment_verification_required":
		return "主号需验证付款方式"
	case "send_invitation_only":
		return "仅支持发送邀请"
	case "member_already_in_family":
		return "已在家庭组"
	case "family_full":
		return "家庭已满 6/6"
	default:
		return "Apple 限制（如一年换组达 2 次）"
	}
}

func (s *Service) GetFamilyCandidates(ctx context.Context, organizerID, checkTargetID int64) (FamilyCandidates, error) {
	if err := s.enterLifecycle(ctx); err != nil {
		return FamilyCandidates{}, err
	}
	defer s.lifecycle.RUnlock()
	result := FamilyCandidates{Candidates: []FamilyCandidate{}}
	orgMarket := s.resolveAccountMarket(ctx, organizerID, nil)
	orgFull := false
	if orgSnap, snapErr := s.repo.GetFamilySnapshot(ctx, organizerID); snapErr == nil &&
		orgSnap.Organizer && (orgSnap.MembersCount >= 6 || len(orgSnap.Members) >= 6) {
		orgFull = true
	}
	var targetRowHint *store.FamilyOverviewRow
	const batch = 500
	for offset := 0; ; offset += batch {
		rows, total, err := s.repo.ListFamilyOverview(ctx, "", "", batch, offset)
		if err != nil {
			return FamilyCandidates{}, err
		}
		ids := make([]int64, 0, len(rows))
		for _, row := range rows {
			if row.AccountID != organizerID {
				ids = append(ids, row.AccountID)
			}
		}
		reader, err := s.marketReaderFor(ctx, ids)
		if err != nil {
			return FamilyCandidates{}, err
		}
		var savedConfigs map[int64]domain.AccountAutoLoginConfig
		hasBatchAutoLoginRepo := false
		if s.cipher != nil && len(ids) > 0 {
			if batchRepo, ok := s.repo.(interface {
				ListAccountAutoLoginConfigsByIDs(context.Context, []int64) (map[int64]domain.AccountAutoLoginConfig, error)
			}); ok {
				hasBatchAutoLoginRepo = true
				cfgs, cfgErr := batchRepo.ListAccountAutoLoginConfigsByIDs(ctx, ids)
				if cfgErr == nil {
					savedConfigs = cfgs
				} else {
					slog.WarnContext(ctx, "batch load account auto-login configs degraded for family candidates", "organizer_id", organizerID, "candidate_count", len(ids), "error", cfgErr)
				}
			}
		}
		for _, row := range rows {
			if row.AccountID == organizerID {
				continue
			}
			rowCopy := row
			if checkTargetID > 0 && row.AccountID == checkTargetID {
				targetRowHint = &rowCopy
			}
			candMarket := s.resolveMarketFrom(ctx, row.AccountID, &rowCopy, reader)
			candRegion := verifiedFamilyRegion{Partition: candMarket.Partition}
			compatible, mismatchSummary := CheckAccountMarketCompatibility(orgMarket, candMarket)
			hasSavedPassword := false
			if row.Enabled && s.cipher != nil {
				candAcc := domain.Account{
					ID:           row.AccountID,
					Email:        row.Email,
					AppleLoginID: row.LoginID,
					Enabled:      row.Enabled,
				}
				if hasBatchAutoLoginRepo {
					if cfg, ok := savedConfigs[row.AccountID]; ok && cfg.Revision >= 1 && strings.TrimSpace(cfg.CredentialsCiphertext) != "" {
						pw, valid := s.decryptSavedPasswordForAccount(candAcc, cfg.CredentialsCiphertext)
						clear(pw)
						hasSavedPassword = valid
					}
				} else {
					hasSavedPassword = s.hasInteractiveSavedPassword(ctx, candAcc)
				}
			}
			candidate := FamilyCandidate{
				AccountID:        row.AccountID,
				Name:             row.Name,
				Email:            row.Email,
				NativeStatus:     row.NativeStatus,
				AccountRole:      domain.NormalizeAccountRole(row.AccountRole),
				InFamily:         row.Snapshot != nil && (row.Snapshot.Member || row.Snapshot.Organizer),
				HasSavedPassword: hasSavedPassword,
				StoreCurrency:    candMarket.Currency,
				StoreFrontPrefix: candMarket.StoreFrontPrefix,
				MarketCode:       candMarket.CountryCode,
				MarketLabel:      candMarket.MarketLabel(),
				Region:           candRegion.Partition,
				RegionLabel:      candRegion.ShortLabel(),
			}
			switch {
			case candidate.InFamily:
				candidate.CheckCode = "already_in_family"
				candidate.IneligibleReason = "已在家庭组"
			case row.NativeStatus != "authenticated":
				candidate.CheckCode = "native_login_required"
				candidate.IneligibleReason = "未登录设备"
			case !compatible:
				candidate.CheckCode = "region_mismatch"
				candidate.RegionMismatch = true
				candidate.RegionMismatchReason = mismatchSummary
				candidate.IneligibleReason = "地区不一致"
			case orgFull:
				candidate.CheckCode = "family_full"
				candidate.IneligibleReason = "家庭已满 6/6"
			case row.Snapshot != nil && row.Snapshot.EligibilityKnown && !row.Snapshot.Eligible:
				candidate.CheckCode = "apple_ineligible"
				candidate.IneligibleReason = "资格受限"
			default:
				candidate.EligibleLocal = true
				candidate.CheckCode = "ready"
			}
			result.Candidates = append(result.Candidates, candidate)
		}
		if offset+len(rows) >= total || len(rows) < batch {
			break
		}
	}
	if checkTargetID == 0 {
		return result, nil
	}
	if checkTargetID == organizerID {
		return FamilyCandidates{}, ErrFamilyTargetInvalid
	}
	err := func() error {
		target, err := s.repo.GetAccount(ctx, checkTargetID)
		if err != nil {
			return err
		}
		if !sameNativeAccount(target, target) {
			return ErrFamilyTargetInvalid
		}
		targetMarket := s.resolveAccountMarket(ctx, target.ID, targetRowHint)
		orgLabel := orgMarket.MarketLabel()
		targetLabel := targetMarket.MarketLabel()
		compatible, mismatchSummary := CheckAccountMarketCompatibility(orgMarket, targetMarket)
		if orgFull {
			result.LiveCheck = &FamilyLiveCheck{
				TargetAccountID:      target.ID,
				RegionCompatible:     compatible,
				CanAddDirect:         false,
				CheckCode:            "family_full",
				OrganizerMarketLabel: orgLabel,
				TargetMarketLabel:    targetLabel,
				Reason:               "家庭已满 6/6",
			}
			return nil
		}
		if !compatible {
			result.LiveCheck = &FamilyLiveCheck{
				TargetAccountID:      target.ID,
				RegionCompatible:     false,
				CanAddDirect:         false,
				CheckCode:            "region_mismatch",
				OrganizerMarketLabel: orgLabel,
				TargetMarketLabel:    targetLabel,
				Reason:               liveCheckPreconditionReason("region_mismatch", mismatchSummary),
			}
			return nil
		}
		var checkErr error
		var check applenative.FamilyMemberCheck
		recErr := s.WithNativeSessionRecovery(ctx, organizerID, func() error {
			organizer, err := s.openFamily(ctx, organizerID)
			if err != nil {
				return err
			}
			defer organizer.close()
			check, err = organizer.client.CheckICloudMember(ctx, organizer.creds, accountAppleLoginID(target))
			if err != nil {
				if errors.Is(err, applenative.ErrNativeSessionExpired) && !isNativeRecoveryStopLossError(err) {
					return err
				}
				checkErr = s.familyConnectionError(ctx, organizer, err)
				return nil
			}
			checkErr = nil
			return nil
		})
		if recErr != nil {
			return recErr
		}
		if checkErr != nil {
			var precond *applenative.FamilyPreconditionError
			if errors.As(checkErr, &precond) && precond != nil {
				checkCode := precond.Check
				if checkCode == "" {
					checkCode = "not_eligible_to_invite"
				}
				result.LiveCheck = &FamilyLiveCheck{
					TargetAccountID:      target.ID,
					RegionCompatible:     checkCode != "region_mismatch",
					ValidICloud:          check.ValidICloud,
					TermsAccepted:        check.TermsAccepted,
					SkipPayment:          check.SkipPayment,
					PVKEnabled:           check.PVKEnabled,
					SendInvitationOnly:   check.SendInvitationOnly,
					CanAddDirect:         false,
					CheckCode:            checkCode,
					OrganizerMarketLabel: orgLabel,
					TargetMarketLabel:    targetLabel,
					Reason:               liveCheckPreconditionReason(checkCode, precond.SafeLocalSummary),
				}
				return nil
			}
			return checkErr
		}
		live := &FamilyLiveCheck{
			TargetAccountID:      target.ID,
			RegionCompatible:     true,
			ValidICloud:          check.ValidICloud,
			TermsAccepted:        check.TermsAccepted,
			SkipPayment:          check.SkipPayment,
			PVKEnabled:           check.PVKEnabled,
			SendInvitationOnly:   check.SendInvitationOnly,
			CanAddDirect:         check.CanAddDirect,
			OrganizerMarketLabel: orgLabel,
			TargetMarketLabel:    targetLabel,
		}
		switch {
		case !check.ValidICloud:
			live.CheckCode = "invalid_icloud_account"
			live.Reason = liveCheckPreconditionReason("invalid_icloud_account", "")
		case !check.TermsAccepted:
			live.CheckCode = "terms_not_accepted"
			live.Reason = liveCheckPreconditionReason("terms_not_accepted", "")
		case check.PVKEnabled || !check.SkipPayment:
			live.CheckCode = "organizer_payment_verification_required"
			live.Reason = liveCheckPreconditionReason("organizer_payment_verification_required", "")
		case check.SendInvitationOnly:
			live.CheckCode = "send_invitation_only"
			live.Reason = liveCheckPreconditionReason("send_invitation_only", "")
		case !check.CanAddDirect:
			live.CheckCode = "not_eligible_to_invite"
			live.Reason = liveCheckPreconditionReason("not_eligible_to_invite", "")
		default:
			live.CheckCode = "ready"
			live.Reason = ""
		}
		result.LiveCheck = live
		return nil
	}()
	return result, err
}

func (s *Service) eligibleFamilyTarget(ctx context.Context, id int64) (domain.Account, error) {
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return domain.Account{}, err
	}
	if !sameNativeAccount(account, account) {
		return domain.Account{}, ErrFamilyTargetInvalid
	}
	session, err := s.repo.GetNativeSession(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Account{}, ErrAuthRequired
	}
	if err != nil {
		return domain.Account{}, err
	}
	if session.Status != "authenticated" || !strings.EqualFold(session.AppleID, accountAppleLoginID(account)) {
		return domain.Account{}, ErrAuthRequired
	}
	if snapshot, err := s.repo.GetFamilySnapshot(ctx, id); err == nil {
		if snapshot.Member && s.now().Sub(snapshot.CheckedAt) < 15*time.Minute {
			return domain.Account{}, applenative.ErrFamilyPrecondition
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return domain.Account{}, err
	}
	return account, nil
}

type FamilyInvitation struct {
	ID                 string    `json:"invitation_id"`
	OrganizerAccountID int64     `json:"organizer_account_id"`
	TargetAccountID    int64     `json:"target_account_id"`
	TargetEmail        string    `json:"target_email"`
	OrganizerEmail     string    `json:"organizer_email"`
	Status             string    `json:"status"`
	CreatedAt          time.Time `json:"created_at"`
	ExpiresAt          time.Time `json:"expires_at"`
}

func invitationDTO(row store.FamilyInvitation) FamilyInvitation {
	return FamilyInvitation{ID: row.ID, OrganizerAccountID: row.OrganizerAccountID, TargetAccountID: row.TargetAccountID,
		TargetEmail: row.TargetEmail, OrganizerEmail: row.OrganizerEmail, Status: row.Status, CreatedAt: row.CreatedAt, ExpiresAt: row.ExpiresAt}
}

func familyEmailDigest(email string) string {
	digest := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return hex.EncodeToString(digest[:])
}

func (s *Service) CreateFamilyInvitation(ctx context.Context, organizerID, targetID, adminID int64) (FamilyInvitation, error) {
	if targetID <= 0 || organizerID == targetID || adminID <= 0 {
		return FamilyInvitation{}, ErrFamilyTargetInvalid
	}
	if err := s.checkFamilyAddObserveGuard(ctx, organizerID, targetID); err != nil {
		return FamilyInvitation{}, err
	}
	var result FamilyInvitation
	err := s.withFamilyOperation(ctx, organizerID, targetID, func() error {
		if err := s.repo.ExpireFamilyInvitations(ctx, s.now()); err != nil {
			return err
		}
		target, err := s.eligibleFamilyTarget(ctx, targetID)
		if err != nil {
			return err
		}
		if err := s.verifyFamilyAccountsRegionCompatible(ctx, organizerID, targetID); err != nil {
			return err
		}
		if err := s.EnsureNativeSession(ctx, organizerID); err != nil {
			return err
		}
		organizer, err := s.openFamily(ctx, organizerID)
		if err != nil {
			return err
		}
		defer organizer.close()
		organizer.peerAccountID = targetID
		writeAttempted := false
		eventRecorded := false
		attachInviteGuard := func() {
			baseGuard := s.familyWriteGuard(organizer, func(ctx context.Context) error { return s.checkFamilyAccount(ctx, target) })
			organizer.client.BeforeWrite = func(callCtx context.Context) error {
				if err := baseGuard(callCtx); err != nil {
					return err
				}
				if err := s.checkFamilyAddObserveGuard(callCtx, organizerID, targetID); err != nil {
					return err
				}
				if !eventRecorded {
					s.RecordSensitiveBusinessEvent(callCtx, organizerID, domain.AntiBanEventKindFamilyChange, "invite_member")
					eventRecorded = true
				}
				writeAttempted = true
				return nil
			}
		}
		attachInviteGuard()
		pending, err := s.repo.ListPendingFamilyInvitations(ctx, organizerID, adminID, s.now())
		if err != nil {
			return err
		}
		for _, row := range pending {
			if row.OrganizerAccountID == organizerID && row.TargetAccountID == targetID {
				result = invitationDTO(row)
				return nil
			}
		}
		var nonce [16]byte
		rand.Read(nonce[:])
		id := hex.EncodeToString(nonce[:])
		if err := s.checkFamilyAccount(ctx, organizer.account); err != nil {
			return err
		}
		if err := s.checkFamilyAccount(ctx, target); err != nil {
			return err
		}
		targetLoginID := accountAppleLoginID(target)
		code, err := organizer.client.BuildFamilyInvite(ctx, organizer.creds, targetLoginID)
		if err != nil && !isNativeRecoveryStopLossError(err) && ((!writeAttempted && errors.Is(err, applenative.ErrNativeSessionExpired)) || isFamilyAuthRejectedBeforeWrite(err)) {
			if recErr := s.refreshNativeDelegateSession(ctx, organizer); recErr == nil {
				organizer.peerAccountID = targetID
				attachInviteGuard()
				code, err = organizer.client.BuildFamilyInvite(ctx, organizer.creds, targetLoginID)
			} else {
				err = &applenative.NativeSessionRecoveryError{Cause: recErr}
			}
		}
		if err != nil {
			return s.familyConnectionError(ctx, organizer, err)
		}
		defer clear(code)
		err = organizer.client.RegisterFamilyInviteSent(ctx, organizer.creds, targetLoginID, code)
		if isFamilyAuthRejectedBeforeWrite(err) {
			// buildInvite 已成功拿到 inviteCode，仅刷新并重放第二步 registerInviteSent，严禁重跑 buildInvite。
			if recErr := s.refreshNativeDelegateSession(ctx, organizer); recErr == nil {
				organizer.peerAccountID = targetID
				attachInviteGuard()
				err = organizer.client.RegisterFamilyInviteSent(ctx, organizer.creds, targetLoginID, code)
			} else {
				err = &applenative.NativeSessionRecoveryError{Cause: recErr}
			}
		}
		if err != nil {
			return s.familyConnectionError(ctx, organizer, err)
		}
		now := s.now()
		inv := store.FamilyInvitation{ID: id, OwnerAdminID: adminID, OrganizerAccountID: organizer.account.ID, TargetAccountID: target.ID,
			TargetEmail: target.Email, OrganizerEmail: organizer.account.Email, TargetEmailHash: familyEmailDigest(target.Email),
			Status: "pending", CreatedAt: now, ExpiresAt: now.Add(familyInvitationTTL)}
		ciphertext, err := s.cipher.EncryptFamilyInviteCodeV2(inv.ID, organizer.account.ID, target.ID, adminID, inv.TargetEmailHash, string(code))
		if err != nil {
			return err
		}
		finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer stop()
		if err := s.withFamilySourceLocks(finish, organizerID, targetID, func() error {
			if err := s.checkFamilyConnection(finish, organizer); err != nil {
				return err
			}
			if err := s.checkFamilyAccount(finish, target); err != nil {
				return err
			}
			return s.repo.SaveFamilyInvitation(finish, inv, ciphertext, now)
		}); err != nil {
			return err
		}
		result = invitationDTO(inv)
		// Keep the invitation usable if the Organizer's post-write read fails.
		_, _ = s.refreshConnectedFamily(finish, organizer)
		return nil
	})
	return result, err
}

func (s *Service) ListFamilyInvitations(ctx context.Context, accountID, adminID int64) ([]FamilyInvitation, error) {
	if err := s.repo.ExpireFamilyInvitations(ctx, s.now()); err != nil {
		return nil, err
	}
	rows, err := s.repo.ListPendingFamilyInvitations(ctx, accountID, adminID, s.now())
	if err != nil {
		return nil, err
	}
	result := make([]FamilyInvitation, 0, len(rows))
	for _, row := range rows {
		result = append(result, invitationDTO(row))
	}
	return result, nil
}

func (s *Service) AcceptFamilyInvitation(ctx context.Context, accountID, adminID int64, id string) (FamilyStatus, error) {
	var result FamilyStatus
	rows, err := s.ListFamilyInvitations(ctx, accountID, adminID)
	if err != nil {
		return result, err
	}
	var organizerID int64
	for _, row := range rows {
		if row.ID == id && row.TargetAccountID == accountID {
			organizerID = row.OrganizerAccountID
			break
		}
	}
	if organizerID == 0 {
		return result, ErrInvitationExpired
	}
	if err := s.checkFamilyAddObserveGuard(ctx, organizerID, accountID); err != nil {
		return result, err
	}
	if err := s.verifyFamilyAccountsRegionCompatible(ctx, organizerID, accountID); err != nil {
		return result, err
	}
	err = s.withFamilyOperation(ctx, accountID, organizerID, func() error {
		organizerAccount, err := s.repo.GetAccount(ctx, organizerID)
		if err != nil {
			return err
		}
		if err := s.EnsureNativeSession(ctx, accountID); err != nil {
			return err
		}
		target, err := s.openFamily(ctx, accountID)
		if err != nil {
			return err
		}
		defer target.close()
		target.peerAccountID = organizerID
		target.client.BeforeWrite = func(ctx context.Context) error { return s.checkFamilyAccount(ctx, organizerAccount) }
		inviteConsumed := false
		inviteDecrypted := false
		acceptedCallbackInvoked := false
		var markAcceptedErr error
		consumedInvID := id
		consumedCiphertext := ""
		var cachedCode []byte
		defer func() {
			clear(cachedCode)
			consumedCiphertext = ""
		}()
		result, err = s.runFamilyChangeTracked(ctx, target, func() bool { return !acceptedCallbackInvoked }, "accept_invitation", true, func(client *applenative.FamilyClient, ctx context.Context, creds applenative.FamilyCredentials) (domain.FamilySnapshot, error) {
			return client.AcceptFamilyInvitation(ctx, creds, func() ([]byte, error) {
				if err := s.checkFamilyAccount(ctx, target.account); err != nil {
					return nil, err
				}
				if inviteConsumed && len(cachedCode) > 0 {
					return bytes.Clone(cachedCode), nil
				}
				emailHash := familyEmailDigest(target.account.Email)
				inv, ciphertext, err := s.repo.ConsumeFamilyInvitation(ctx, id, accountID, adminID, emailHash, s.now())
				if errors.Is(err, store.ErrNotFound) {
					return nil, ErrInvitationExpired
				}
				if err != nil {
					return nil, err
				}
				inviteConsumed = true
				if inv.ID != "" {
					consumedInvID = inv.ID
				}
				consumedCiphertext = ciphertext
				plain, err := s.cipher.DecryptFamilyInviteCodeV2(consumedInvID, organizerID, target.account.ID, adminID, emailHash, ciphertext)
				if err != nil {
					return nil, err
				}
				inviteDecrypted = true
				cachedCode = []byte(plain)
				return bytes.Clone(cachedCode), nil
			}, func() error {
				acceptedCallbackInvoked = true
				finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer stop()
				markAcceptedErr = s.repo.MarkFamilyInvitationAccepted(finish, consumedInvID)
				return markAcceptedErr
			})
		})
		if err != nil {
			finalizeConfirmed := func(confirmed FamilyStatus, hadInitialMarkAttempt bool) error {
				finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
				defer stop()
				var markErr error
				if !hadInitialMarkAttempt {
					markErr = s.repo.MarkFamilyInvitationAccepted(finish, consumedInvID)
				} else {
					markErr = markAcceptedErr
				}
				if markErr != nil {
					select {
					case <-finish.Done():
					case <-time.After(100 * time.Millisecond):
						markErr = s.repo.MarkFamilyInvitationAccepted(finish, consumedInvID)
					}
				}
				if markErr != nil {
					slog.ErrorContext(finish, "family_invitation_mark_accepted_failed_after_confirm",
						"invitation_id", consumedInvID, "account_id", accountID, "organizer_id", organizerID, "error", markErr)
					if invErr := s.invalidateFamilyRelatedState(finish, domain.FamilySnapshot{}, organizerID); invErr != nil {
						slog.WarnContext(finish, "family_invitation_invalidate_after_mark_error_failed",
							"organizer_id", organizerID, "error", invErr)
					}
					s.refreshFamilyAccount(finish, organizerID)
					return markErr
				}
				if invErr := s.invalidateFamilyRelatedState(finish, domain.FamilySnapshot{}, organizerID); invErr != nil {
					return invErr
				}
				s.refreshFamilyAccount(finish, organizerID)
				if confirmed.Snapshot != nil {
					result = confirmed
				} else if fallback, fbErr := s.GetFamilyStatus(finish, target.account.ID); fbErr == nil {
					result = fallback
				}
				return nil
			}
			if acceptedCallbackInvoked && markAcceptedErr != nil {
				confirmed, _ := s.confirmAcceptedInvitationMembership(ctx, target, organizerAccount)
				return finalizeConfirmed(confirmed, true)
			}
			if inviteConsumed && !acceptedCallbackInvoked {
				if !inviteDecrypted || shouldReleaseFamilyInviteClaim(err) {
					s.releaseFamilyInvitationClaimBestEffort(ctx, consumedInvID, accountID, adminID, consumedCiphertext)
				} else if confirmed, ok := s.confirmAcceptedInvitationMembership(ctx, target, organizerAccount); ok {
					return finalizeConfirmed(confirmed, false)
				}
			}
			return err
		}
		finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer stop()
		if err := s.invalidateFamilyRelatedState(finish, domain.FamilySnapshot{}, organizerID); err != nil {
			return err
		}
		s.refreshFamilyAccount(finish, organizerID)
		return nil
	})
	return result, err
}

func (s *Service) AcceptExternalFamilyInvitation(ctx context.Context, accountID int64, code []byte) (FamilyStatus, error) {
	defer clear(code)
	if len(code) == 0 || len(code) > 4096 {
		return FamilyStatus{}, ErrInvitationExpired
	}
	if err := s.CheckFamilyObserveGuard(ctx, accountID); err != nil {
		return FamilyStatus{}, err
	}
	result, err := s.changeFamilyTracked(ctx, accountID, "accept_external_invitation", true, func(client *applenative.FamilyClient, ctx context.Context, creds applenative.FamilyCredentials) (domain.FamilySnapshot, error) {
		return client.AcceptFamilyInvitation(ctx, creds, func() ([]byte, error) { return code, nil }, nil)
	})
	if err != nil || result.Snapshot == nil || !result.Snapshot.Member || result.Snapshot.Organizer {
		return result, err
	}
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer stop()
	var organizerID int64
	members := result.Snapshot.Members
	if result.Snapshot.FamilySnapshot != nil {
		enriched := s.enrichFamilyMembers(finish, *result.Snapshot.FamilySnapshot)
		members = enriched.Members
	}
	for _, member := range members {
		if member.Organizer && member.LocalAccountID > 0 && member.LocalAccountID != accountID {
			organizerID = member.LocalAccountID
			break
		}
	}
	if organizerID == 0 {
		if idx, idxErr := s.buildLocalOrganizerIndex(finish, nil); idxErr == nil {
			for _, member := range members {
				if !member.Organizer {
					continue
				}
				if info, ok := idx.matchOrganizerForEmails(member.DSIDKey, member.AppleID); ok && info.accountID > 0 && info.accountID != accountID {
					organizerID = info.accountID
					break
				}
			}
		}
	}
	if organizerID > 0 {
		if invErr := s.invalidateFamilyRelatedState(finish, domain.FamilySnapshot{}, organizerID); invErr != nil {
			slog.WarnContext(finish, "family_external_invite_invalidate_organizer_failed", "organizer_id", organizerID, "error", invErr)
		}
		s.refreshFamilyAccount(finish, organizerID)
	}
	return result, nil
}

func (s *Service) RemoveFamilyMember(ctx context.Context, organizerID, targetID int64, email string, memberKeys ...string) (FamilyStatus, error) {
	var result FamilyStatus
	email = domain.NormalizeEmail(email)
	if targetID < 0 || len(memberKeys) > 1 {
		return result, ErrFamilyTargetInvalid
	}
	if len(memberKeys) == 1 && memberKeys[0] != "" {
		identity, err := s.familyMemberIdentityForKey(ctx, organizerID, strings.TrimSpace(memberKeys[0]))
		if err != nil {
			return result, err
		}
		if email != "" && email != identity {
			return result, ErrFamilyTargetInvalid
		}
		email = identity
	}
	if targetID == 0 && email != "" {
		linked := s.enrichFamilyMembers(ctx, domain.FamilySnapshot{Members: []domain.FamilyMember{{AppleID: email}}})
		if len(linked.Members) == 1 {
			targetID = linked.Members[0].LocalAccountID
		}
	}
	if targetID == organizerID || targetID == 0 && email == "" {
		return result, ErrFamilyTargetInvalid
	}
	err := s.withFamilyOperation(ctx, organizerID, targetID, func() error {
		var targetAccount domain.Account
		var targetDSID string
		var candidateEmails []string
		if targetID != 0 {
			target, err := s.repo.GetAccount(ctx, targetID)
			if err != nil {
				return err
			}
			targetDSID, candidateEmails = s.targetFamilyIdentity(ctx, target, nil)
			if email != "" {
				matched := false
				for _, candidate := range candidateEmails {
					if strings.EqualFold(candidate, email) {
						matched = true
						break
					}
				}
				if !matched {
					return ErrFamilyTargetInvalid
				}
			} else {
				email = accountAppleLoginID(target)
			}
			targetAccount = target
		} else if email != "" {
			candidateEmails = []string{email}
		}
		if err := s.EnsureNativeSession(ctx, organizerID); err != nil {
			return err
		}
		organizer, err := s.openFamily(ctx, organizerID)
		if err != nil {
			return err
		}
		defer organizer.close()
		organizer.peerAccountID = targetID
		organizer.client.BeforeWrite = func(ctx context.Context) error {
			if targetAccount.ID > 0 {
				return s.checkFamilyAccount(ctx, targetAccount)
			}
			return nil
		}
		result, err = s.runFamilyChangeTracked(ctx, organizer, nil, "remove_member", false,
			func(client *applenative.FamilyClient, ctx context.Context, creds applenative.FamilyCredentials) (domain.FamilySnapshot, error) {
				return client.RemoveFamilyMemberWithIdentity(ctx, creds, targetDSID, candidateEmails...)
			})
		if err == nil && targetID != 0 {
			finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			defer stop()
			s.syncStorageSourcePreference(finish, targetID, store.FamilyStorageSourcePersonal)
			if invalidateErr := s.invalidateFamilyRelatedState(finish, domain.FamilySnapshot{}, targetID); invalidateErr != nil {
				slog.WarnContext(finish, "family_remove_member_invalidate_failed", "account_id", targetID, "error", invalidateErr)
			}
			s.ensureRemovedMemberLocalSnapshotCleared(finish, targetID, organizerID)
		}
		return err
	})
	if err == nil && targetID != 0 {
		s.refreshFamilyAccountAsync(ctx, targetID, func(bgCtx context.Context) {
			s.ensureRemovedMemberLocalSnapshotCleared(bgCtx, targetID, organizerID)
		})
	}
	return result, err
}

func (s *Service) LeaveFamily(ctx context.Context, accountID int64) (FamilyStatus, error) {
	if accountID < 1 {
		return FamilyStatus{}, ErrFamilyTargetInvalid
	}
	var organizerID int64
	if prev, err := s.repo.GetFamilySnapshot(ctx, accountID); err == nil {
		if prev.Member && prev.Organizer {
			return FamilyStatus{}, ErrFamilyStorageOrganizer
		}
		if prev.Member && !prev.Organizer {
			prev = s.enrichFamilyMembers(ctx, prev)
			for _, member := range prev.Members {
				if member.Organizer && member.LocalAccountID > 0 && member.LocalAccountID != accountID {
					organizerID = member.LocalAccountID
					break
				}
			}
		}
	}
	if organizerID == 0 {
		if acc, err := s.repo.GetAccount(ctx, accountID); err == nil {
			if idx, idxErr := s.buildLocalOrganizerIndex(ctx, nil); idxErr == nil {
				if info, ok := idx.matchOrganizerForEmails("", acc.Email, accountAppleLoginID(acc)); ok && info.accountID > 0 && info.accountID != accountID {
					organizerID = info.accountID
				}
			}
		}
	}
	var (
		result      FamilyStatus
		leftAccount domain.Account
		leftDSID    string
	)
	err := s.withFamilyOperation(ctx, accountID, organizerID, func() error {
		if err := s.EnsureNativeSession(ctx, accountID); err != nil {
			return err
		}
		connection, err := s.openFamily(ctx, accountID)
		if err != nil {
			return err
		}
		defer connection.close()
		connection.peerAccountID = organizerID
		leftDSID = strings.TrimSpace(connection.creds.DSID)
		leftAccount = connection.account
		result, err = s.runFamilyChangeTracked(ctx, connection, nil, "leave_family", false, (*applenative.FamilyClient).LeaveFamily)
		if err != nil {
			return err
		}
		finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer stop()
		s.syncStorageSourcePreference(finish, accountID, store.FamilyStorageSourcePersonal)
		if invalidateErr := s.invalidateFamilyRelatedState(finish, domain.FamilySnapshot{}, accountID); invalidateErr != nil {
			slog.WarnContext(finish, "family_leave_invalidate_failed", "account_id", accountID, "error", invalidateErr)
		}
		if organizerID > 0 {
			if invalidateErr := s.invalidateFamilyRelatedState(finish, domain.FamilySnapshot{}, organizerID); invalidateErr != nil {
				slog.WarnContext(finish, "family_leave_organizer_invalidate_failed", "account_id", organizerID, "error", invalidateErr)
			}
			s.pruneMemberFromOrganizerSnapshot(finish, organizerID, leftAccount, leftDSID)
		}
		return nil
	})
	if err == nil && organizerID > 0 {
		s.refreshFamilyAccountAsync(ctx, organizerID, func(bgCtx context.Context) {
			s.pruneMemberFromOrganizerSnapshot(bgCtx, organizerID, leftAccount, leftDSID)
		})
	}
	return result, err
}

func (s *Service) pruneMemberFromOrganizerSnapshot(ctx context.Context, organizerID int64, leftAccount domain.Account, leftDSID string) {
	if organizerID <= 0 || leftAccount.ID <= 0 {
		return
	}
	orgAcc, err := s.repo.GetAccount(ctx, organizerID)
	if err != nil {
		return
	}
	orgSnap, err := s.repo.GetFamilySnapshot(ctx, organizerID)
	if err != nil || !orgSnap.Member || !orgSnap.Organizer || len(orgSnap.Members) == 0 {
		return
	}
	wantDSIDKey := domain.FamilyUsageDSIDKey(leftDSID)
	wantEmails := map[string]bool{}
	for _, raw := range []string{leftAccount.Email, accountAppleLoginID(leftAccount)} {
		if norm := domain.NormalizeEmail(raw); norm != "" {
			wantEmails[norm] = true
		}
	}
	filtered := make([]domain.FamilyMember, 0, len(orgSnap.Members))
	removed := false
	for _, member := range orgSnap.Members {
		if !member.Organizer {
			matchID := member.LocalAccountID > 0 && member.LocalAccountID == leftAccount.ID
			matchDSID := wantDSIDKey != "" && member.DSIDKey != "" && strings.EqualFold(member.DSIDKey, wantDSIDKey)
			matchEmail := wantEmails[domain.NormalizeEmail(member.AppleID)]
			if matchID || matchDSID || matchEmail {
				removed = true
				continue
			}
		}
		filtered = append(filtered, member)
	}
	if !removed {
		return
	}
	orgSnap.Members = domain.NormalizeFamilyMembers(filtered)
	orgSnap.MembersCount = len(orgSnap.Members)
	orgCount, childCount := 0, 0
	for _, member := range orgSnap.Members {
		if member.Organizer {
			orgCount++
		}
		if member.Child {
			childCount++
		}
	}
	orgSnap.OrganizersCount = orgCount
	orgSnap.ChildrenCount = childCount
	orgSnap.CheckedAt = s.now().UTC()
	generation, genErr := s.familySnapshotGeneration(ctx, organizerID)
	if genErr != nil {
		slog.WarnContext(ctx, "family_prune_snapshot_generation_failed", "organizer_id", organizerID, "error", genErr)
		return
	}
	if _, saveErr := s.saveFamilySnapshot(ctx, orgAcc, orgSnap, generation); saveErr != nil {
		slog.WarnContext(ctx, "family_prune_snapshot_save_failed", "organizer_id", organizerID, "error", saveErr)
	}
}

func (s *Service) ensureRemovedMemberLocalSnapshotCleared(ctx context.Context, targetID, organizerID int64) {
	if targetID <= 0 {
		return
	}
	targetAcc, err := s.repo.GetAccount(ctx, targetID)
	if err != nil {
		return
	}
	targetSnap, err := s.repo.GetFamilySnapshot(ctx, targetID)
	if err != nil || !targetSnap.Member || targetSnap.Organizer {
		return
	}
	// 确认其本地旧快照仍指向同一组织者后再做兜底清空，避免误伤其他家庭组。
	if organizerID > 0 {
		enriched := s.enrichFamilyMembers(ctx, targetSnap)
		belongsToOrg := false
		for _, m := range enriched.Members {
			if m.Organizer && m.LocalAccountID == organizerID {
				belongsToOrg = true
				break
			}
		}
		if !belongsToOrg {
			return
		}
	}
	cleared := domain.FamilySnapshot{
		AccountID: targetID,
		Member:    false,
		CheckedAt: s.now().UTC(),
	}
	generation, genErr := s.familySnapshotGeneration(ctx, targetID)
	if genErr != nil {
		slog.WarnContext(ctx, "family_removed_snapshot_generation_failed", "target_id", targetID, "error", genErr)
		return
	}
	if _, saveErr := s.saveFamilySnapshot(ctx, targetAcc, cleared, generation); saveErr != nil {
		slog.WarnContext(ctx, "family_removed_snapshot_save_failed", "target_id", targetID, "error", saveErr)
	}
}

func (s *Service) refreshConnectedFamily(ctx context.Context, connection *familyConnection) (FamilyStatus, error) {
	generation, err := s.familySnapshotGeneration(ctx, connection.account.ID)
	if err != nil {
		return FamilyStatus{}, err
	}
	var snapshot domain.FamilySnapshot
	err = s.withNativeFamilyRetry(ctx, connection, func() error {
		var err error
		snapshot, err = connection.client.FetchFamily(ctx, connection.creds)
		return err
	})
	if err != nil {
		return FamilyStatus{}, s.familyConnectionError(ctx, connection, err)
	}
	var result FamilyStatus
	err = s.withFamilySourceLocks(ctx, connection.account.ID, 0, func() error {
		if err := s.checkFamilyConnection(ctx, connection); err != nil {
			return err
		}
		var err error
		result, err = s.saveFamilySnapshot(ctx, connection.account, snapshot, generation)
		return err
	})
	return result, err
}

func (s *Service) refreshFamilyAccount(ctx context.Context, accountID int64) {
	_ = s.WithNativeSessionRecovery(ctx, accountID, func() error {
		connection, err := s.openFamily(ctx, accountID)
		if err != nil {
			return err
		}
		defer connection.close()
		_, err = s.refreshConnectedFamily(ctx, connection)
		return err
	})
}

func (s *Service) refreshFamilyAccountAsync(ctx context.Context, accountID int64, after func(context.Context)) {
	if s == nil || s.repo == nil || accountID <= 0 {
		return
	}
	if !s.lifecycle.TryRLock() {
		return
	}
	s.challengeMu.Lock()
	closed := s.closed
	s.challengeMu.Unlock()
	if closed {
		s.lifecycle.RUnlock()
		return
	}
	var active atomic.Bool
	active.Store(true)
	bgBase := context.WithValue(context.WithoutCancel(ctx), lifecycleContextKey{}, lifecyclePermit{service: s, active: &active})
	go func() {
		defer func() {
			active.Store(false)
			s.lifecycle.RUnlock()
		}()
		release, err := s.familyOperations.admit(accountID, 0)
		if err != nil {
			return
		}
		defer release()
		bgCtx, cancel := context.WithTimeout(bgBase, 15*time.Second)
		defer cancel()
		genBefore, genErr := s.familySnapshotGeneration(bgCtx, accountID)
		s.refreshFamilyAccount(bgCtx, accountID)
		if after != nil && genErr == nil {
			if genAfter, afterErr := s.familySnapshotGeneration(bgCtx, accountID); afterErr == nil && genAfter == genBefore {
				after(bgCtx)
			}
		}
	}()
}

// shouldReleaseFamilyInviteClaim 仅在可明确证明远端未写入或明确在写前/业务校验阶段被拒时返回 true。
// 对于超时、断流、5xx、429、ErrFamilyWriteUnconfirmed 等写入结果不明错误一律返回 false，
// 防止已生效的邀请码被错误释放并重复提交。
func shouldReleaseFamilyInviteClaim(err error) bool {
	if err == nil || errors.Is(err, ErrInvitationExpired) || errors.Is(err, applenative.ErrFamilyWriteUnconfirmed) {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, applenative.ErrRateLimited) {
		return false
	}
	if isFamilyAuthRejectedBeforeWrite(err) {
		return true
	}
	if errors.Is(err, store.ErrNativeAccountChanged) ||
		errors.Is(err, ErrAccountUnavailable) ||
		errors.Is(err, ErrAuthRequired) ||
		errors.Is(err, ErrAntiBanPanicStop) ||
		errors.Is(err, ErrAccountRiskFrozen) ||
		errors.Is(err, ErrFamilyRiskObserveCooldown) ||
		errors.Is(err, ErrEgressOpen) ||
		errors.Is(err, applenative.ErrFamilyPrecondition) ||
		errors.Is(err, applenative.ErrFamilyUnsupportedAuth) {
		return true
	}
	var preErr *applenative.FamilyPreconditionError
	if errors.As(err, &preErr) && preErr != nil {
		return true
	}
	var upErr *applenative.FamilyUpstreamError
	if errors.As(err, &upErr) && upErr != nil {
		if upErr.HTTPStatus >= 400 && upErr.HTTPStatus < 500 && upErr.HTTPStatus != http.StatusTooManyRequests {
			return true
		}
		if upErr.HTTPStatus == http.StatusOK && upErr.StatusCode != 0 {
			return true
		}
	}
	return false
}

// confirmAcceptedInvitationMembership 在接受邀请写入结果不明时实时回读当前账号家庭状态，
// 使用未脱敏的落库快照核对目标组织者，仅当明确匹配到目标组织者家庭时判定接受已生效。
func (s *Service) confirmAcceptedInvitationMembership(ctx context.Context, target *familyConnection, organizer domain.Account) (FamilyStatus, bool) {
	if s == nil || target == nil {
		return FamilyStatus{}, false
	}
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	status, err := s.refreshConnectedFamily(probeCtx, target)
	if err != nil || status.Snapshot == nil || !status.Snapshot.Member || status.Snapshot.Organizer {
		return FamilyStatus{}, false
	}
	members := status.Snapshot.Members
	if rawSnap, rawErr := s.repo.GetFamilySnapshot(probeCtx, target.account.ID); rawErr == nil && rawSnap.Member && !rawSnap.Organizer {
		members = s.enrichFamilyMembers(probeCtx, rawSnap).Members
	}
	organizerEmail := domain.NormalizeEmail(organizer.Email)
	organizerLogin := domain.NormalizeEmail(organizer.AppleLoginID)
	for _, member := range members {
		if !member.Organizer {
			continue
		}
		if member.LocalAccountID > 0 && member.LocalAccountID == organizer.ID {
			return status, true
		}
		memberEmail := domain.NormalizeEmail(member.AppleID)
		if memberEmail != "" && (memberEmail == organizerEmail || (organizerLogin != "" && memberEmail == organizerLogin)) {
			return status, true
		}
	}
	return FamilyStatus{}, false
}

// releaseFamilyInvitationClaimBestEffort 通过局部可选接口释放已消费但未完成接受的家庭邀请租约，
// 保持必填 Repository 接口向后兼容，避免解密失败或远端错误永久烧毁邀请。
func (s *Service) releaseFamilyInvitationClaimBestEffort(ctx context.Context, id string, accountID, adminID int64, ciphertext string) {
	if s == nil || s.repo == nil || strings.TrimSpace(id) == "" {
		return
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	switch releaser := s.repo.(type) {
	case interface {
		ReleaseFamilyInvitationClaim(context.Context, string, int64, int64, string) error
	}:
		_ = releaser.ReleaseFamilyInvitationClaim(releaseCtx, id, accountID, adminID, ciphertext)
	case interface {
		ReleaseFamilyInvitationClaim(context.Context, string, string) error
	}:
		_ = releaser.ReleaseFamilyInvitationClaim(releaseCtx, id, ciphertext)
	case interface {
		ReleaseFamilyInvitationClaim(context.Context, string) error
	}:
		_ = releaser.ReleaseFamilyInvitationClaim(releaseCtx, id)
	}
}
