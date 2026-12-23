package applefamily

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/store"
)

func isAPSApproval(row store.AuthChallenge) bool {
	return row.Channel == "aps" && (row.Purpose == "aps_approval" || row.Purpose == "circle_pairing")
}

func (s *Service) expireApprovalContext(ctx context.Context, accountID int64, id, reason string) error {
	if id == "" {
		return nil
	}
	if repo, ok := s.repo.(interface {
		ExpireAuthApproval(context.Context, string, int64) (bool, error)
	}); ok {
		changed, err := repo.ExpireAuthApproval(ctx, id, accountID)
		if err != nil {
			slog.Warn("APS_APPROVAL", "account_id", accountID, "result", "error", "reason", "persist_expiry_failed")
			return err
		}
		if changed {
			if reason == "local_auth_completed" {
				s.publishAPSChange(accountID)
			}
			slog.Debug("APS_APPROVAL", "account_id", accountID, "flow_id", id, "result", "expired", "reason", reason)
		}
	}
	return nil
}

func (s *Service) expireApproval(accountID int64, id, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	_ = s.expireApprovalContext(ctx, accountID, id, reason)
}

// Reconcile only approvals whose binding or local event is known to be stale.
// A live lease held by another process does not imply a missing event there.
func (s *Service) reconcileApproval(ctx context.Context, row store.AuthChallenge) (bool, error) {
	if !isAPSApproval(row) || row.Status != "pending" {
		return false, nil
	}
	if err := s.closeCompletedLocalApproval(ctx, row); err != nil {
		return false, err
	}
	_, summary, err := s.registeredChallenge(ctx, row.ChallengeID, 0)
	if err != nil && !errors.Is(err, ErrChallengeExpired) {
		return false, err
	}
	stale := err != nil
	reason := "binding_expired"
	if !stale {
		s.apsMu.Lock()
		w, r := s.apsWorkers[row.AccountID], s.runtime
		live := false
		reason = "event_missing"
		if w == nil {
			reason = "worker_missing"
		} else if w.ctx.Err() != nil {
			reason = "worker_stopped"
		}
		if w != nil && w.ctx.Err() == nil && w.ownerEpoch == row.OwnerEpoch && w.generation == row.DeviceGeneration {
			for _, event := range w.events {
				if event.public.Transaction == summary.Handle {
					live = event.processing || event.deciding || apsPendingApproval(event, s.now())
					if !live {
						reason = "event_consumed"
					}
					break
				}
			}
		}
		s.apsMu.Unlock()
		if live {
			return false, nil
		}
		if row.OwnerEpoch > 0 {
			if repo, ok := s.repo.(interface {
				GetAccountLease(context.Context, int64) (store.AccountRuntimeLease, error)
			}); ok {
				lease, e := repo.GetAccountLease(ctx, row.AccountID)
				if e != nil {
					return false, e
				}
				if lease.OwnerEpoch == row.OwnerEpoch && lease.LeaseUntil.After(s.now()) && !lease.Draining && lease.ClosedAckAt.IsZero() && (r == nil || lease.OwnerID != r.ownerID) {
					return false, nil
				}
			}
		}
		stale = true
	}
	if stale {
		return true, s.expireApprovalContext(ctx, row.AccountID, row.ChallengeID, reason)
	}
	return false, nil
}

func (s *Service) finishApprovalProcessing(w *apsWorker, handle string) {
	s.apsMu.Lock()
	stale := false
	for i := range w.events {
		if w.events[i].public.Transaction == handle {
			w.events[i].processing = false
			stale = w.events[i].consumed && !w.events[i].deciding
		}
	}
	s.apsMu.Unlock()
	if stale {
		s.expireApproval(w.account.ID, handle, "event_consumed")
	}
}

func (s *Service) expireWorkerApprovals(w *apsWorker, reason string) {
	s.apsMu.Lock()
	published := w.published
	s.apsMu.Unlock()
	if published != nil {
		wait, stop := context.WithTimeout(context.Background(), 4*time.Second)
		select {
		case <-published:
		case <-wait.Done():
		}
		stop()
	}
	s.apsMu.Lock()
	ids := make([]string, 0, len(w.events))
	for _, event := range w.events {
		if event.public.Transaction != "" {
			ids = append(ids, event.public.Transaction)
		}
	}
	s.apsMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	for _, id := range ids {
		_ = s.expireApprovalContext(ctx, w.account.ID, id, reason)
	}
}

func localAuthPurpose(purpose string) bool {
	switch purpose {
	case "account_web", "icloud_web", "native_login", "device_onboard", "store_login", "family_member_add":
		return true
	default:
		return false
	}
}

func filterPersistedLocalChallengeIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || strings.HasPrefix(id, "local-signin-") {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isSystemInitiatedLocalAuth(row store.AuthChallenge) bool {
	if !localAuthPurpose(row.Purpose) || (row.Channel != "device" && row.Channel != applenative.MethodTrustedDevice) {
		return false
	}
	var details challengeSummary
	return json.Unmarshal([]byte(row.SummaryJSON), &details) == nil && details.SystemInitiated
}

func localAuthResolvedTime(row store.AuthChallenge) time.Time {
	if !row.ResolvedAt.IsZero() {
		return row.ResolvedAt
	}
	return row.UpdatedAt
}

func (s *Service) closeLocalAuthApprovals(ctx context.Context, local store.AuthChallenge) error {
	if local.Status != "consumed" || !isSystemInitiatedLocalAuth(local) {
		return nil
	}
	repo, ok := s.repo.(challengeRepository)
	if !ok {
		return nil
	}
	rows, err := repo.ListAuthChallenges(ctx, "pending", local.AccountID, "aps_approval", 1000)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := s.closeCompletedLocalApprovalFor(ctx, row, &local); err != nil {
			return err
		}
	}
	return nil
}

// A legacy self-initiated event can be published after local verification.
func approvalMatchesLocalWindow(row store.AuthChallenge, local store.AuthChallenge, now time.Time) bool {
	if row.AccountID != local.AccountID || local.Status != "consumed" || !isSystemInitiatedLocalAuth(local) {
		return false
	}
	resolved := localAuthResolvedTime(local)
	if row.CreatedAt.IsZero() || local.CreatedAt.IsZero() || resolved.Before(local.CreatedAt) ||
		resolved.After(now) || now.Sub(resolved) > 30*time.Second {
		return false
	}
	if row.OwnerEpoch != local.OwnerEpoch || row.DeviceGeneration != local.DeviceGeneration {
		return false
	}
	return !row.CreatedAt.Before(local.CreatedAt) && !row.CreatedAt.After(resolved)
}

func (s *Service) completedLocalID(ctx context.Context, repo challengeRepository, row store.AuthChallenge, ids []string, hint *store.AuthChallenge) (string, error) {
	for _, id := range ids {
		if hint != nil {
			if hint.ChallengeID == id && hint.AccountID == row.AccountID && hint.Status == "consumed" && isSystemInitiatedLocalAuth(*hint) {
				return id, nil
			}
			continue
		}
		local, err := repo.GetAuthChallenge(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", err
		}
		if local.ChallengeID == id && local.AccountID == row.AccountID && local.Status == "consumed" && isSystemInitiatedLocalAuth(local) {
			return id, nil
		}
	}
	if len(ids) != 0 {
		return "", nil
	}
	now := s.now()
	if hint != nil {
		if approvalMatchesLocalWindow(row, *hint, now) {
			return hint.ChallengeID, nil
		}
		return "", nil
	}
	return recentConsumedSystemLocalAuth(ctx, repo, row, now)
}

func recentConsumedSystemLocalAuth(ctx context.Context, repo challengeRepository, row store.AuthChallenge, now time.Time) (string, error) {
	recent, err := repo.ListAuthChallenges(ctx, "consumed", row.AccountID, "", 20)
	if err != nil {
		return "", err
	}
	var match string
	for _, local := range recent {
		if approvalMatchesLocalWindow(row, local, now) {
			if match != "" && match != local.ChallengeID {
				return "", nil
			}
			match = local.ChallengeID
		}
	}
	return match, nil
}

func (s *Service) canAttemptRemoteAPSApprove(ctx context.Context, accountID int64, worker *apsWorker) bool {
	if s == nil || worker == nil || s.cipher == nil {
		return false
	}
	nativeRow, err := s.repo.GetNativeSession(ctx, accountID)
	if err != nil || nativeRow.Status != "authenticated" {
		return false
	}
	secrets, err := s.cipher.DecryptNativeSession(accountID, nativeRow.SessionCiphertext, accountAppleLoginID(worker.account))
	if err != nil {
		return false
	}
	hasHeartbeat := secrets.GSTokens[applenative.TokenHeartbeat] != ""
	if secrets.GSAAppSession != nil {
		secrets.GSAAppSession.Clear()
	}
	clear(secrets.GSTokens)
	return hasHeartbeat
}

func (s *Service) dispatchCompensatingAPSApprove(w *apsWorker, accountID int64, challengeID, handle, localChallengeID string) {
	if s == nil || w == nil || handle == "" || w.ctx.Err() != nil {
		return
	}
	go func() {
		approveCtx, cancel := context.WithTimeout(w.ctx, 10*time.Second)
		defer cancel()
		err := s.respondAPS(approveCtx, accountID, 0, handle, "approve", true)
		s.apsMu.Lock()
		if s.apsWorkers[accountID] == w {
			for i := range w.events {
				if w.events[i].public.Transaction == handle {
					if apsCommitted(err) {
						w.events[i].consumed = true
					}
					w.events[i].deciding = false
					break
				}
			}
		}
		s.apsMu.Unlock()
		if !apsCommitted(err) {
			s.releaseLocalAuthCompensation(localChallengeID, handle)
			if !errors.Is(err, ErrAPSEventUnavailable) {
				slog.Warn("APS_APPROVAL_COMPENSATE_FAILED", "account_id", accountID, "handle", handle, "error", err)
			}
			return
		}
		s.recordInternalDeviceAudit(approveCtx, accountID, 0, "apple_aps_respond", "approve", "source=local_auth_completed")
		expireCtx, expireCancel := context.WithTimeout(context.WithoutCancel(approveCtx), 4*time.Second)
		defer expireCancel()
		if repo, ok := s.repo.(challengeRepository); ok {
			if current, readErr := repo.GetAuthChallenge(expireCtx, challengeID); readErr == nil && current.Status != "pending" {
				return
			}
		}
		_ = s.expireApprovalContext(expireCtx, accountID, challengeID, "local_auth_completed")
	}()
}

func (s *Service) closeCompletedLocalApproval(ctx context.Context, row store.AuthChallenge) error {
	return s.closeCompletedLocalApprovalFor(ctx, row, nil)
}

func (s *Service) closeCompletedLocalApprovalFor(ctx context.Context, row store.AuthChallenge, localHint *store.AuthChallenge) error {
	var summary challengeSummary
	if !isAPSApproval(row) || row.Purpose != "aps_approval" || row.Status != "pending" ||
		json.Unmarshal([]byte(row.SummaryJSON), &summary) != nil || !summary.SelfInitiated ||
		summary.Handle == "" || summary.Handle != row.ChallengeID {
		return nil
	}
	repo, ok := s.repo.(challengeRepository)
	if !ok {
		return nil
	}
	ids := filterPersistedLocalChallengeIDs(summary.LocalChallengeIDs)
	matchedLocalID, err := s.completedLocalID(ctx, repo, row, ids, localHint)
	if err != nil || matchedLocalID == "" {
		return err
	}
	// Only a single persisted binding can authorize compensation. A legacy
	// window match may retire a local task, never submit a remote decision.
	exact := len(ids) == 1 && ids[0] == matchedLocalID
	var compensateWorker *apsWorker
	s.apsMu.Lock()
	if w := s.apsWorkers[row.AccountID]; w != nil {
		for i := range w.events {
			event := &w.events[i]
			if event.public.Transaction != summary.Handle {
				continue
			}
			if event.processing || event.deciding || event.notice.Command != 100 {
				s.apsMu.Unlock()
				return nil
			}
			if exact && w.ctx.Err() == nil && w.ownerEpoch == row.OwnerEpoch &&
				w.generation == row.DeviceGeneration && apsPendingApproval(*event, s.now()) {
				// Claim decision ownership before releasing apsMu.
				event.deciding = true
				compensateWorker = w
			} else {
				event.consumed = true
			}
			break
		}
	}
	s.apsMu.Unlock()

	if compensateWorker != nil {
		// Another instance can close the row while this worker still has the event.
		current, readErr := repo.GetAuthChallenge(ctx, row.ChallengeID)
		pending := readErr == nil && current.Status == "pending" && current.AccountID == row.AccountID &&
			current.SummaryJSON == row.SummaryJSON && current.OwnerEpoch == row.OwnerEpoch &&
			current.DeviceGeneration == row.DeviceGeneration && s.now().Before(current.ExpiresAt)
		claimed := pending && s.claimLocalAuthCompensation(matchedLocalID, summary.Handle)
		if claimed && s.canAttemptRemoteAPSApprove(ctx, row.AccountID, compensateWorker) {
			s.dispatchCompensatingAPSApprove(compensateWorker, row.AccountID, row.ChallengeID, summary.Handle, matchedLocalID)
			return nil
		}
		s.apsMu.Lock()
		if s.apsWorkers[row.AccountID] == compensateWorker {
			for i := range compensateWorker.events {
				if compensateWorker.events[i].public.Transaction == summary.Handle {
					if claimed || readErr == nil && !pending {
						compensateWorker.events[i].consumed = true
					}
					compensateWorker.events[i].deciding = false
					break
				}
			}
		}
		s.apsMu.Unlock()
		if !claimed {
			return readErr
		}
	}

	// Another instance may still own the lease. Expiry only updates pending
	// rows and the store publishes auth_challenge after the change.
	return s.expireApprovalContext(ctx, row.AccountID, row.ChallengeID, "local_auth_completed")
}
