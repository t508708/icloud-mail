package applefamily

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

var (
	ErrAPSNotConfigured        = errors.New("APS_NOT_CONFIGURED")
	ErrAPSEventUnavailable     = errors.New("APS_EVENT_UNAVAILABLE")
	ErrAPSAction               = errors.New("APS_INVALID_ACTION")
	ErrAPSHeartbeat            = errors.New("APS_HEARTBEAT_REQUIRED")
	ErrAPSReconnectBreakerOpen = errors.New("APS_RECONNECT_BREAKER_OPEN")
)

const (
	apsQueueSize                  = 20
	apsApprovalTTL                = 5 * time.Minute
	apsReconnectInitialBackoff    = 2 * time.Second
	apsReconnectNormalMaxBackoff  = 48 * time.Second
	apsReconnectBreakerThreshold  = 8
	apsReconnectBreakerMaxBackoff = 15 * time.Minute
	apsReconnectMaxConsecutive    = 16
	apsAutoApproveRetryBase       = 800 * time.Millisecond
	apsAutoApproveRetryMaxBase    = 4 * time.Second
)

func apsEventTTL(event apsEvent) time.Duration {
	if event.notice.Command == 700 && event.notice.CircleStep == 1 {
		return circleSessionTTL
	}
	return apsApprovalTTL
}

func apsPendingApproval(event apsEvent, now time.Time) bool {
	command := event.notice.Command == 100 || event.notice.Command == 700 && event.notice.CircleStep == 1
	return command && !event.consumed && event.public.RespondedAction == "" &&
		event.public.Transaction != "" && now.Before(event.public.ReceivedAt.Add(apsEventTTL(event)))
}

type apsListener func(context.Context, applenative.APSDial, *applenative.APSCredentials, []byte, func([]byte) error, func(applenative.APSNotice)) error

type APSStatus struct {
	CanEnablePush          bool                        `json:"can_enable_push"`
	DisabledReasonCode     string                      `json:"disabled_reason_code,omitempty"`
	DisabledReason         string                      `json:"disabled_reason,omitempty"`
	Configured             bool                        `json:"configured"`
	SidecarConfigured      bool                        `json:"sidecar_configured"`
	Enabled                bool                        `json:"enabled"`
	ConnectionState        string                      `json:"connection_state"`
	CertSubject            string                      `json:"cert_subject"`
	CertNotAfter           *time.Time                  `json:"cert_not_after"`
	CertExpiringSoon       bool                        `json:"cert_expiring_soon"`
	CertRotationDue        bool                        `json:"cert_rotation_due"`
	Fingerprint            string                      `json:"push_token_fingerprint"`
	DeviceRegistered       bool                        `json:"device_registered"`
	DeviceName             string                      `json:"device_name"`
	HasNativeDevice        bool                        `json:"has_native_device"`
	DeviceSerialSuffix     string                      `json:"device_serial_suffix"`
	DeviceIDHash           string                      `json:"device_id_hash"`
	APSVerified            bool                        `json:"aps_verified"`
	GSAInitVerified        bool                        `json:"gsa_init_verified"`
	ReplaceRequiresConfirm bool                        `json:"replace_requires_confirm"`
	DevicePresetID         string                      `json:"device_preset_id"`
	DeviceDisplayName      string                      `json:"device_display_name"`
	DeviceModel            string                      `json:"device_model"`
	DeviceOSVersion        string                      `json:"device_os_version"`
	LastRegisteredAt       *time.Time                  `json:"last_registered_at"`
	LastConnectedAt        *time.Time                  `json:"last_connected_at"`
	LastErrorMessage       string                      `json:"last_error_message"`
	Events                 []APSEvent                  `json:"pending_events"`
	Devices                []applenative.AccountDevice `json:"devices"`
	CurrentDeviceVisible   bool                        `json:"current_device_visible"`
	DevicesSyncedAt        *time.Time                  `json:"devices_synced_at"`
}

type APSEvent struct {
	Transaction       string    `json:"txnid"`
	Command           int       `json:"command"`
	CircleStep        int       `json:"circle_step,omitempty"`
	AccountMasked     string    `json:"account_id_masked"`
	Title             string    `json:"title"`
	Body              string    `json:"body"`
	ReceivedAt        time.Time `json:"received_at"`
	RespondedAction   string    `json:"responded_action"`
	SelfInitiated     bool      `json:"self_initiated,omitempty"`
	localChallengeIDs []string
}

type apsEvent struct {
	public     APSEvent
	notice     applenative.APSNotice
	consumed   bool
	processing bool
	deciding   bool
}

type apsWorker struct {
	account domain.Account
	// The initiating administrator is audit metadata; account administrators share the worker.
	adminID        int64
	ownerEpoch     int64
	generation     int
	ctx            context.Context
	cancel         context.CancelFunc
	done           chan struct{}
	keepaliveError string
	events         []apsEvent
	publications   []APSEvent
	published      chan struct{}
}

func apsTokenFromHex(raw string) ([]byte, error) {
	if raw == "" {
		return nil, nil
	}
	if len(raw) != 64 {
		return nil, applenative.ErrAPSCredential
	}
	token, err := hex.DecodeString(raw)
	if err != nil {
		return nil, applenative.ErrAPSCredential
	}
	return token, nil
}

func apsFingerprint(token string) string {
	if len(token) != 64 {
		return ""
	}
	return token[:6] + "..." + token[60:]
}

func (s *Service) apsPushToken(ctx context.Context, accountID int64, fallback string) ([]byte, error) {
	row, err := s.repo.GetAppleAPSDevice(ctx, accountID)
	if readinessMissing(err) || err == nil && (!row.Enabled || !row.CertNotAfter.After(s.now())) {
		token, err := base64.StdEncoding.DecodeString(fallback)
		if err == nil && len(token) == 32 {
			return token, nil
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	secrets, err := s.cipher.DecryptAppleAPS(accountID, row.Ciphertext)
	if err != nil {
		return nil, applenative.ErrAPSCredential
	}
	return apsTokenFromHex(secrets.PushTokenHex)
}

func (s *Service) ImportAPS(ctx context.Context, accountID, adminID int64, value secure.AppleAPSSecrets) (APSStatus, error) {
	var stoppedWorker *apsWorker
	err := s.withAccountLock(ctx, accountID, func() error {
		if len(value.CertificatePEM) > 24<<10 || len(value.PrivateKeyPEM) > 24<<10 {
			return applenative.ErrAPSCredential
		}
		account, err := s.apsAccount(ctx, accountID)
		if err != nil {
			return err
		}
		key := []byte(value.PrivateKeyPEM)
		defer clear(key)
		credential, err := applenative.ParseAPSCredentials([]byte(value.CertificatePEM), key, s.now())
		if err != nil {
			return err
		}
		value.PushTokenHex = strings.ToLower(value.PushTokenHex)
		token, err := apsTokenFromHex(value.PushTokenHex)
		if err != nil {
			return err
		}
		clear(token)
		ciphertext, err := s.cipher.EncryptAppleAPS(accountID, value)
		if err != nil {
			return err
		}
		sourceAPS, err := s.repo.GetAppleAPSDevice(ctx, accountID)
		if err != nil && !readinessMissing(err) {
			return err
		}
		allowUnowned := sourceAPS.AccountID == 0 || !sourceAPS.Enabled || !sourceAPS.CertNotAfter.After(s.now())
		if err := s.runtimeProvisionFence(ctx, accountID, allowUnowned); err != nil {
			return err
		}
		if err := s.repo.SaveAppleAPSDevice(ctx, store.AppleAPSDevice{
			AccountID: accountID, Enabled: true, CertSubject: apsSafeSubject(credential.Subject()),
			CertNotAfter: credential.NotAfter(), Ciphertext: ciphertext, Fingerprint: apsFingerprint(value.PushTokenHex),
		}, accountAppleLoginID(account), proxyRevision(account)); err != nil {
			return err
		}
		stoppedWorker = s.detachAPSWorker(accountID, true)
		// A parked GSA flow must not retain a replaced APS token.
		s.removeChallenge(accountID)
		s.cancelMemberAdds(accountID)
		return nil
	})
	s.waitAPSWorkerStopped(stoppedWorker)
	if err != nil {
		return APSStatus{}, err
	}
	s.notifyRuntimePlanChanged(accountID)
	if s.runtimeManaged() {
		_ = s.EnsureRuntimeOwner(ctx, accountID)
	}
	return s.GetAPSStatus(ctx, accountID, adminID)
}

func apsSafeSubject(subject string) string {
	runes := []rune(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, subject))
	return string(runes[:min(256, len(runes))])
}

func (s *Service) apsAccount(ctx context.Context, id int64) (domain.Account, error) {
	a, err := s.repo.GetAccount(ctx, id)
	if err == nil && !sameNativeAccount(a, a) {
		err = ErrAccountUnavailable
	}
	return a, err
}

func (s *Service) listenAPS(w *apsWorker, dial applenative.APSDial, credentials *applenative.APSCredentials, token []byte, device store.AppleAPSDevice) {
	defer close(w.done)
	defer clear(token)
	stopReason := "worker_stopped"
	defer func() {
		s.clearAccountCircles(w.account.ID, stopReason)
		s.expireWorkerApprovals(w, stopReason)
	}()

	expectedToken := append([]byte(nil), token...)
	defer func() { clear(expectedToken) }()

	heartbeatStop := make(chan struct{})
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		s.apsDeviceKeepaliveLoop(w, heartbeatStop)
	}()
	defer func() {
		w.cancel()
		close(heartbeatStop)
		<-heartbeatDone
	}()

	backoff := apsReconnectInitialBackoff
	consecutiveFailures := 0
	var lastErr error
	var routeKey string
	for {
		if s.IsPanicStopActive(w.ctx) {
			lastErr, stopReason = ErrAntiBanPanicStop, "panic_stop"
			break
		}
		if consecutiveFailures > 0 {
			if err := s.accountRiskPause(w.ctx, w.account.ID); err != nil {
				lastErr = err
				break
			}
			if routeKey == "" {
				proxy, err := s.accountProxy(w.account)
				if err == nil {
					routeKey, err = netproxy.EgressRouteKey(proxy)
				}
				if err != nil {
					lastErr = err
					break
				}
			}
			if release, retry := netproxy.BackgroundEgress.TryStart(w.ctx, routeKey, time.Now(), time.Second, false); release == nil {
				timer := time.NewTimer(retry)
				select {
				case <-w.ctx.Done():
					timer.Stop()
				case <-timer.C:
					continue
				}
				break
			}
		}
		err := s.apsListen(w.ctx, dial, credentials, expectedToken, func(received []byte) error {
			if len(received) != 32 {
				return applenative.ErrAPSConnection
			}
			next := device
			changed := !bytes.Equal(expectedToken, received)
			if changed {
				value, err := s.cipher.DecryptAppleAPS(device.AccountID, device.Ciphertext)
				if err != nil {
					return applenative.ErrAPSCredential
				}
				value.PushTokenHex = hex.EncodeToString(received)
				next.Ciphertext, err = s.cipher.EncryptAppleAPS(device.AccountID, value)
				if err != nil {
					return err
				}
				next.Fingerprint = apsFingerprint(value.PushTokenHex)
			}
			next.State, next.LastError, next.LastConnectedAt = "connected", "", timePointer(s.now())
			ctx, cancel := context.WithTimeout(w.ctx, 5*time.Second)
			defer cancel()
			var err error
			if changed {
				err = s.persistAPSToken(ctx, w, next, device.Ciphertext, received)
			} else {
				err = s.repo.UpdateAppleAPSConnection(ctx, next, device.Ciphertext, accountAppleLoginID(w.account), proxyRevision(w.account))
			}
			if err != nil {
				return err
			}
			if changed {
				clear(expectedToken)
				expectedToken = append([]byte(nil), received...)
			}
			device = next
			backoff = apsReconnectInitialBackoff
			consecutiveFailures = 0
			return nil
		}, func(notice applenative.APSNotice) {
			s.pushAPSEvent(w, notice)
		})
		lastErr = err
		if w.ctx.Err() != nil || err == nil || errors.Is(err, applenative.ErrAPSTokenChanged) || errors.Is(err, applenative.ErrAPSCredential) || !errors.Is(err, applenative.ErrAPSConnection) {
			if errors.Is(err, applenative.ErrAPSTokenChanged) {
				stopReason = "device_rotated"
			}
			break
		}
		// Initial failures and interrupted connections share the same cancellable retry path.
		if fenceErr := s.approvalWorkerFence(w.ctx, w); fenceErr != nil {
			lastErr, stopReason = fenceErr, "lease_lost"
			break
		}
		consecutiveFailures++
		nextBackoff, tripped := apsNextReconnectBackoff(consecutiveFailures, backoff)
		if tripped {
			lastErr, stopReason = ErrAPSReconnectBreakerOpen, "reconnect_breaker_open"
			slog.Warn("APS_RECONNECT_BREAKER_TRIPPED",
				"account_id", w.account.ID,
				"consecutive_failures", consecutiveFailures)
			break
		}
		s.circleMu.Lock()
		s.pruneCircleSessionsLocked()
		s.circleMu.Unlock()
		device.State, device.LastError = "connecting", "Apple 推送连接中断，正在自动重连"
		updCtx, updCancel := context.WithTimeout(w.ctx, 5*time.Second)
		_ = s.repo.UpdateAppleAPSConnection(updCtx, device, device.Ciphertext, accountAppleLoginID(w.account), proxyRevision(w.account))
		updCancel()
		timer := time.NewTimer(apsRetryDelay(backoff))
		select {
		case <-w.ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		if w.ctx.Err() != nil {
			break
		}
		if s.IsPanicStopActive(w.ctx) {
			lastErr, stopReason = ErrAntiBanPanicStop, "panic_stop"
			break
		}
		backoff = nextBackoff
	}

	device.State, device.LastError = "disconnected", ""
	if w.ctx.Err() == nil && lastErr != nil {
		device.State, device.LastError = "error", "Apple 推送连接已中断，请重新连接"
		if errors.Is(lastErr, applenative.ErrAPSTokenChanged) {
			device.LastError = "Apple 返回的 PushToken 与已保存的值不同，推送连接已断开"
		} else if errors.Is(lastErr, ErrAPSReconnectBreakerOpen) {
			device.LastError = "Apple 推送连续重连失败已触发退避熔断，请检查网络或代理后重新连接"
		}
	}
	w.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.repo.UpdateAppleAPSConnection(ctx, device, device.Ciphertext, accountAppleLoginID(w.account), proxyRevision(w.account))
}

func apsNextReconnectBackoff(consecutiveFailures int, currentBackoff time.Duration) (time.Duration, bool) {
	if consecutiveFailures >= apsReconnectMaxConsecutive {
		return 0, true
	}
	if currentBackoff <= 0 {
		currentBackoff = apsReconnectInitialBackoff
	}
	if consecutiveFailures >= apsReconnectBreakerThreshold {
		next := currentBackoff * 2
		if next < apsReconnectNormalMaxBackoff*2 {
			next = apsReconnectNormalMaxBackoff * 2
		}
		return min(next, apsReconnectBreakerMaxBackoff), false
	}
	return min(currentBackoff*2, apsReconnectNormalMaxBackoff), false
}

func apsRetryDelay(backoff time.Duration) time.Duration {
	return time.Duration(float64(backoff) * (0.75 + rand.Float64()*0.5))
}

func apsAutoApproveRetryDelay(attempt int, randFloat func() float64) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if randFloat == nil {
		randFloat = rand.Float64
	}
	r := randFloat()
	if r < 0 {
		r = 0
	} else if r > 1 {
		r = 1
	}
	shift := min(attempt-1, 3)
	base := min(apsAutoApproveRetryBase<<shift, apsAutoApproveRetryMaxBase)
	factor := 0.75 + r*0.60
	return time.Duration(float64(base) * factor)
}

func (s *Service) DisconnectAPS(ctx context.Context, accountID, adminID int64) (APSStatus, error) {
	var stoppedWorker *apsWorker
	if err := s.withAccountLock(ctx, accountID, func() error {
		stoppedWorker = s.detachAPSWorker(accountID, false)
		return nil
	}); err != nil {
		return APSStatus{}, err
	}
	s.waitAPSWorkerStopped(stoppedWorker)
	return s.GetAPSStatus(ctx, accountID, adminID)
}

func (s *Service) DeleteAPS(ctx context.Context, accountID int64) error {
	return s.withFamilyOperationContext(ctx, accountID, 0, func(ctx context.Context) error {
		var account domain.Account
		var rawID []byte
		var expectedDevice string
		var stoppedWorker *apsWorker
		defer func() { clear(rawID) }()
		// 先在锁外停止在途 APS worker，防止与 worker 内部 RegisterTrustedDevice 抢占 accountLock 死锁。
		s.stopAPS(accountID, true)
		err := s.withFamilySourceLocks(ctx, accountID, 0, func() error {
			stoppedWorker = s.detachAPSWorker(accountID, true)
			s.removeChallenge(accountID)
			s.cancelMemberAdds(accountID)
			s.clearAccountCircles(accountID)
			if s.sidecar != nil {
				if current, err := s.repo.GetAccount(ctx, accountID); err == nil {
					if device, err := s.repo.GetNativeDevice(ctx, accountID); err == nil {
						if identity, err := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(current)); err == nil {
							decoded, err := base64.StdEncoding.DecodeString(identity.IdentifierB64)
							if err == nil && len(decoded) == 16 {
								account, rawID = current, decoded
							} else {
								clear(decoded)
							}
						}
					}
				}
			}
			if err := s.clearNativeAPSToken(ctx, accountID); err != nil {
				return err
			}
			if len(rawID) == 16 {
				device, err := s.repo.GetNativeDevice(ctx, accountID)
				if err != nil {
					return err
				}
				expectedDevice = device.DeviceCiphertext
			}
			return s.repo.DeleteAppleAPSDevice(ctx, accountID)
		})
		s.waitAPSWorkerStopped(stoppedWorker)
		if err != nil || len(rawID) != 16 {
			return err
		}
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.withFamilySourceLocks(cleanCtx, accountID, 0, func() error {
			current, err := s.repo.GetAccount(cleanCtx, accountID)
			if err != nil {
				return err
			}
			device, err := s.repo.GetNativeDevice(cleanCtx, accountID)
			if err != nil {
				return err
			}
			if !strings.EqualFold(current.Email, account.Email) || accountAppleLoginID(current) != accountAppleLoginID(account) ||
				current.MailboxConfigVersion != account.MailboxConfigVersion || proxyRevision(current) != proxyRevision(account) ||
				device.DeviceCiphertext != expectedDevice {
				return store.ErrNativeAccountChanged
			}
			return nil
		}); err != nil {
			return err
		}
		if client, err := s.selectedSidecar(cleanCtx, account); err == nil {
			_ = client.DeleteProfile(cleanCtx, rawID)
		}
		return nil
	})
}

// detachAPSWorker 在 apsMu 下递增启动序号、取消 worker，并按需摘除映射，绝不阻塞等待 worker.done。
// 调用方必须在释放 accountLock 之后再调用 waitAPSWorkerStopped，以根治 AB-BA 死锁。
func (s *Service) detachAPSWorker(id int64, clearEvents bool) *apsWorker {
	s.apsMu.Lock()
	if s.apsStartSeq == nil {
		s.apsStartSeq = make(map[int64]uint64)
	}
	s.apsStartSeq[id]++
	worker := s.apsWorkers[id]
	if worker != nil {
		worker.cancel()
		if clearEvents {
			delete(s.apsWorkers, id)
		}
	}
	s.apsMu.Unlock()
	return worker
}

func (s *Service) waitAPSWorkerStopped(worker *apsWorker) {
	if worker == nil {
		return
	}
	<-worker.done
	s.expireWorkerApprovals(worker, "worker_stopped")
}

func (s *Service) waitAPSWorkerStoppedContext(ctx context.Context, worker *apsWorker) error {
	if worker == nil {
		return nil
	}
	select {
	case <-worker.done:
		s.expireWorkerApprovals(worker, "worker_stopped")
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) stopAPS(id int64, clearEvents bool) {
	s.waitAPSWorkerStopped(s.detachAPSWorker(id, clearEvents))
}

// CancelAllAPSWorkers 幂等取消所有在途 APS 推送连接与重连循环（用于急停与停机）。
func (s *Service) CancelAllAPSWorkers() {
	if s == nil {
		return
	}
	s.cancelAllAPSWorkers()
}

func (s *Service) cancelAllAPSWorkers() {
	s.apsMu.Lock()
	s.apsLifecycleGeneration++
	for _, worker := range s.apsWorkers {
		worker.cancel()
	}
	s.apsMu.Unlock()
}

func (s *Service) evictAPS(id int64, account domain.Account, err error) {
	s.apsMu.Lock()
	if errors.Is(err, store.ErrNotFound) || err == nil {
		if s.apsStartSeq == nil {
			s.apsStartSeq = make(map[int64]uint64)
		}
		s.apsStartSeq[id]++
	}
	worker := s.apsWorkers[id]
	if worker != nil && (errors.Is(err, store.ErrNotFound) || err == nil && !sameNativeAccount(worker.account, account)) {
		worker.cancel()
	} else {
		worker = nil
	}
	s.apsMu.Unlock()
	if worker != nil {
		<-worker.done
		s.expireWorkerApprovals(worker, "worker_stopped")
		s.apsMu.Lock()
		if s.apsWorkers[id] == worker {
			delete(s.apsWorkers, id)
		}
		s.apsMu.Unlock()
	}
}

func (s *Service) closeAPS() {
	s.apsMu.Lock()
	s.apsLifecycleGeneration++
	workers := s.apsWorkers
	s.apsWorkers = make(map[int64]*apsWorker)
	for _, worker := range workers {
		worker.cancel()
	}
	s.apsMu.Unlock()
	for _, worker := range workers {
		<-worker.done
		s.expireWorkerApprovals(worker, "worker_stopped")
	}
}

// Serialize publication per worker. A burst retains at most one event queue.
func (s *Service) enqueueApproval(w *apsWorker, event APSEvent) {
	s.apsMu.Lock()
	defer s.apsMu.Unlock()
	if w.ctx.Err() != nil || s.apsWorkers[w.account.ID] != w {
		return
	}
	if len(w.publications) == apsQueueSize {
		// The event ring already evicted an older transaction. Preserve live entries.
		for i, queued := range w.publications {
			live := false
			for _, current := range w.events {
				if queued.Transaction == current.public.Transaction && !current.consumed {
					live = true
					break
				}
			}
			if !live {
				w.publications = append(w.publications[:i], w.publications[i+1:]...)
				break
			}
		}
		if len(w.publications) == apsQueueSize {
			slog.Warn("APS_APPROVAL_QUEUE_FULL", "account_id", w.account.ID)
			return
		}
	}
	w.publications = append(w.publications, event)
	if w.published == nil {
		w.published = make(chan struct{})
		go s.publishApprovals(w)
	}
}

func (s *Service) publishApprovals(w *apsWorker) {
	for {
		s.apsMu.Lock()
		if len(w.publications) == 0 || w.ctx.Err() != nil || s.apsWorkers[w.account.ID] != w {
			w.publications = nil
			close(w.published)
			w.published = nil
			s.apsMu.Unlock()
			return
		}
		event := w.publications[0]
		w.publications[0] = APSEvent{}
		w.publications = w.publications[1:]
		s.apsMu.Unlock()
		s.recordApprovalChallenge(w, event)
	}
}

func (s *Service) publishAPSChange(accountID int64) {
	if publisher, ok := s.repo.(interface {
		PublishOperationalEvent(string, string, int64, time.Time)
	}); ok {
		publisher.PublishOperationalEvent("aps_push", "info", accountID, s.now())
	}
}

func (s *Service) pushAPSEvent(w *apsWorker, notice applenative.APSNotice) {
	s.apsMu.Lock()
	var registered *APSEvent
	withdrawn := make(map[string]string)
	defer func() {
		s.apsMu.Unlock()
		for id, reason := range withdrawn {
			s.expireApproval(w.account.ID, id, reason)
		}
		if registered != nil {
			if registered.SelfInitiated && registered.Command == 100 {
				eventSnap := *registered
				s.startGuardTask(func() {
					if !s.autoApproveLocalSignInAPSWithSource(w, eventSnap.Transaction, "local_signin_window") {
						s.enqueueApproval(w, eventSnap)
					}
				})
			} else if registered.Command == 100 {
				s.enqueueApproval(w, *registered)
			} else {
				s.recordApprovalChallenge(w, *registered)
			}
		}
	}()
	if s.apsWorkers[w.account.ID] != w || w.ctx.Err() != nil {
		return
	}
	row := APSEvent{Command: notice.Command, ReceivedAt: s.now()}
	if notice.ADSID != "" {
		row.AccountMasked = "***"
		if strings.Trim(notice.ADSID, "0123456789") == "" && len(notice.ADSID) > 4 {
			row.AccountMasked += notice.ADSID[len(notice.ADSID)-2:]
		}
	}
	switch notice.Command {
	case 100:
		notice.Transaction = strings.TrimSpace(notice.Transaction)
		if notice.Transaction == "" {
			return
		}
		for _, event := range w.events {
			if event.notice.Transaction == notice.Transaction || event.notice.Previous == notice.Transaction {
				return
			}
		}
		row.Transaction = uuid.NewString()
		row.Title = "Apple 登录审批"
	case 200, 400:
		previous := notice.Previous
		if previous == "" {
			previous = notice.Transaction
		}
		for i := range w.events {
			if previous != "" && (w.events[i].notice.Transaction == previous || w.events[i].notice.CircleTransaction == previous) {
				w.events[i].consumed = true
				withdrawn[w.events[i].public.Transaction] = "apple_dismissed"
			}
		}
		row.Title = "Apple 已取消登录请求"
	case 700:
		s.logCircle(w, notice, circleNoticeID(notice.CircleTransaction), "unknown", "dispatch", "received", "aps_notice", time.Now(), nil)
		row.CircleStep = notice.CircleStep
		row.Title = "Apple Circle 设备配对"
		if notice.CircleErrorCode != nil && *notice.CircleErrorCode != 0 {
			for i := range w.events {
				if notice.CircleTransaction != "" && w.events[i].notice.CircleTransaction == notice.CircleTransaction {
					w.events[i].consumed = true
					withdrawn[w.events[i].public.Transaction] = "circle_error"
				}
			}
		} else if notice.CircleStep == 1 {
			row.Transaction = uuid.NewString()
			row.Body = "收到新设备配对请求，可在 2 分钟内批准并生成配对码"
		}
		go s.handleCircleAPSNotice(w, notice)
	case 1200:
		row.Title = "Apple 设备状态通知"
	default:
		return
	}
	oldest := -1
	if len(w.events) == apsQueueSize {
		oldest = len(w.events) - 1
		for oldest >= 0 && (w.events[oldest].processing || w.events[oldest].deciding) {
			oldest--
		}
		if oldest < 0 {
			return
		}
	}
	if notice.Command == 100 {
		id, duplicate := s.claimLocalSignInApprovalForNotice(w.account.ID, notice)
		if duplicate {
			return
		}
		if id != "" {
			row.SelfInitiated = true
			row.localChallengeIDs = filterPersistedLocalChallengeIDs([]string{id})
			row.Body = "当前存在本机登录流程，请确认本次登录来源后选择批准或拒绝"
		}
	}
	if oldest >= 0 {
		if id := w.events[oldest].public.Transaction; withdrawn[id] == "" {
			withdrawn[id] = "queue_evicted"
		}
		copy(w.events[oldest:], w.events[oldest+1:])
		w.events = w.events[:len(w.events)-1]
	}
	w.events = append(w.events, apsEvent{})
	copy(w.events[1:], w.events[:len(w.events)-1])
	w.events[0] = apsEvent{public: row, notice: notice}
	s.publishAPSChange(w.account.ID)
	if row.Transaction != "" && (notice.Command == 100 || notice.Command == 700 && notice.CircleStep == 1) {
		registered = &row
	}
}

func (s *Service) apsApproval(accountID, adminID int64, handle string) (*apsWorker, applenative.APSNotice) {
	return s.apsApprovalWithMode(accountID, adminID, handle, false)
}

func (s *Service) apsApprovalWithMode(accountID, adminID int64, handle string, allowDeciding bool) (*apsWorker, applenative.APSNotice) {
	s.apsMu.Lock()
	defer s.apsMu.Unlock()
	w := s.apsWorkers[accountID]
	if w != nil && w.ctx.Err() == nil {
		for _, event := range w.events {
			if event.public.Transaction == handle && !event.processing && (allowDeciding || !event.deciding) && apsPendingApproval(event, s.now()) {
				return w, event.notice
			}
		}
	}
	return nil, applenative.APSNotice{}
}

func (s *Service) withAPSRespondOperation(ctx context.Context, accountID int64, operation func(context.Context) error) error {
	ctx, releaseLifecycle, err := s.enterLifecycleContext(ctx)
	if err != nil {
		return err
	}
	defer releaseLifecycle()
	s.challengeMu.Lock()
	closed := s.closed
	s.challengeMu.Unlock()
	if closed {
		return ErrAccountUnavailable
	}
	for {
		s.apsRespondMu.Lock()
		if s.apsResponding == nil {
			s.apsResponding = make(map[int64]chan struct{})
		}
		waitCh := s.apsResponding[accountID]
		if waitCh == nil {
			ch := make(chan struct{})
			s.apsResponding[accountID] = ch
			s.apsRespondMu.Unlock()
			defer func() {
				s.apsRespondMu.Lock()
				if s.apsResponding[accountID] == ch {
					delete(s.apsResponding, accountID)
				}
				close(ch)
				s.apsRespondMu.Unlock()
			}()
			return operation(ctx)
		}
		s.apsRespondMu.Unlock()
		select {
		case <-waitCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Service) RespondAPS(ctx context.Context, accountID, adminID int64, handle, action string) error {
	return s.respondAPS(ctx, accountID, adminID, handle, action, false)
}

// A successful upstream decision must never be retried after a local write failure.
type apsCommittedError struct{ error }

func (e apsCommittedError) Unwrap() error { return e.error }

func apsCommitted(err error) bool {
	var committed apsCommittedError
	return err == nil || errors.As(err, &committed)
}

func (s *Service) respondAPS(ctx context.Context, accountID, adminID int64, handle, action string, holdingDeciding bool) error {
	return s.respondAPSWithChallenge(ctx, accountID, adminID, handle, action, holdingDeciding, nil)
}

func apsResponseAccountMatches(worker, current domain.Account, challenge *challengeSummary) bool {
	if worker.ID != current.ID || !sameNativeAccount(worker, current) {
		return false
	}
	if challenge == nil {
		return worker.MailboxConfigVersion == current.MailboxConfigVersion
	}
	// The push connection can predate a mailbox edit. Bind manual decisions
	// to the account snapshot recorded when the notification arrived.
	return challenge.LoginID == accountAppleLoginID(current) &&
		challenge.ProxyRevision == proxyRevision(current) &&
		challenge.AccountRevision == current.MailboxConfigVersion
}

func (s *Service) checkAPSRespondConnection(ctx context.Context, conn *familyConnection) error {
	if !conn.rootCheckpoint {
		return s.checkFamilyConnection(ctx, conn)
	}
	if err := s.checkFamilyAccount(ctx, conn.account); err != nil {
		return err
	}
	current, err := s.repo.GetAccount(ctx, conn.account.ID)
	if err != nil {
		return err
	}
	if current.MailboxConfigVersion != conn.account.MailboxConfigVersion {
		return store.ErrNativeAccountChanged
	}
	if conn.deviceCiphertext != "" {
		curDevice, err := s.repo.GetNativeDevice(ctx, conn.account.ID)
		if err != nil {
			if readinessMissing(err) {
				return store.ErrNativeAccountChanged
			}
			return err
		}
		if curDevice.DeviceCiphertext != conn.deviceCiphertext {
			return store.ErrNativeAccountChanged
		}
	}
	currentSession, err := s.repo.GetNativeSession(ctx, conn.account.ID)
	if err != nil {
		if readinessMissing(err) {
			return store.ErrNativeAccountChanged
		}
		return err
	}
	sameCheckpoint := currentSession.Status == "delegate_failed" &&
		currentSession.LastErrorCode == "ROOT_CHECKPOINT_PENDING" &&
		currentSession.SessionCiphertext == conn.session.SessionCiphertext
	upgradedAuthenticated := currentSession.Status == "authenticated" &&
		strings.EqualFold(currentSession.AppleID, conn.session.AppleID)
	if !sameCheckpoint && !upgradedAuthenticated {
		return store.ErrNativeAccountChanged
	}
	return nil
}

func (s *Service) respondAPSWithChallenge(ctx context.Context, accountID, adminID int64, handle, action string, holdingDeciding bool, challenge *challengeSummary) error {
	if _, err := uuid.Parse(handle); err != nil || (action != "approve" && action != "deny") {
		return ErrAPSAction
	}
	return s.withAPSRespondOperation(ctx, accountID, func(ctx context.Context) error {
		var worker *apsWorker
		var notice applenative.APSNotice
		if err := s.withFamilySourceLocks(ctx, accountID, 0, func() error {
			worker, notice = s.apsApprovalWithMode(accountID, adminID, handle, holdingDeciding)
			if worker == nil || notice.Command != 100 {
				return ErrAPSEventUnavailable
			}
			return s.approvalWorkerFence(ctx, worker)
		}); err != nil {
			return err
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(worker.ctx, cancel)
		defer stop()
		conn, err := s.openFamilyWithOptions(ctx, accountID, true)
		if err != nil {
			return err
		}
		defer conn.close()
		if notice.ADSID != conn.secrets.ADSID || !apsResponseAccountMatches(worker.account, conn.account, challenge) {
			return ErrAPSEventUnavailable
		}
		if conn.rootCheckpoint {
			if strings.TrimSpace(conn.secrets.GSTokens[applenative.TokenHeartbeat]) == "" {
				return ErrAPSHeartbeat
			}
		} else if !hasRefreshableHeartbeat(conn.secrets) {
			return ErrAPSHeartbeat
		}
		if err := s.withFamilySourceLocks(ctx, accountID, 0, func() error {
			if err := s.checkAPSRespondConnection(ctx, conn); err != nil {
				return err
			}
			if err := s.approvalWorkerFence(ctx, worker); err != nil {
				return err
			}
			s.apsMu.Lock()
			claimed := false
			if s.apsWorkers[accountID] == worker && worker.ctx.Err() == nil {
				for i := range worker.events {
					event := &worker.events[i]
					decidingOK := !event.deciding
					if holdingDeciding {
						decidingOK = event.deciding
					}
					if event.public.Transaction == handle && event.notice.Command == 100 && !event.processing && decidingOK && apsPendingApproval(*event, s.now()) {
						event.processing = true
						claimed = true
						break
					}
				}
			}
			s.apsMu.Unlock()
			if !claimed {
				return ErrAPSEventUnavailable
			}
			return nil
		}); err != nil {
			return err
		}
		defer s.finishApprovalProcessing(worker, handle)
		client := s.deviceGSAClient(conn)
		defer client.Close()
		if err := s.approvalWorkerFence(ctx, worker); err != nil {
			return err
		}
		if conn.rootCheckpoint {
			hb := strings.TrimSpace(conn.secrets.GSTokens[applenative.TokenHeartbeat])
			if hb == "" {
				err = ErrAPSHeartbeat
			} else {
				err = client.RespondToSignIn(ctx, notice.ADSID, hb, notice.Transaction, action == "approve")
			}
		} else {
			beforeRetry := func() error {
				return s.withFamilySourceLocks(ctx, accountID, 0, func() error {
					if err := s.checkAPSRespondConnection(ctx, conn); err != nil {
						return err
					}
					return s.approvalWorkerFence(ctx, worker)
				})
			}
			shouldRefresh := func(err error) bool {
				return errors.Is(err, applenative.ErrNativeSessionExpired) || errors.Is(err, applenative.ErrDeviceIdentityRequired)
			}
			err = s.withHeartbeatTokenUnlocked(ctx, conn, client, beforeRetry, shouldRefresh, func(token string) error {
				return client.RespondToSignIn(ctx, notice.ADSID, token, notice.Transaction, action == "approve")
			})
		}
		operationErr := err
		if operationErr == nil {
			s.apsMu.Lock()
			for i := range worker.events {
				if worker.events[i].public.Transaction == handle {
					worker.events[i].consumed = true
					break
				}
			}
			s.apsMu.Unlock()
			finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer stop()
			ctx = finish
		}
		if err := s.withFamilySourceLocks(ctx, accountID, 0, func() error {
			if err := s.checkAPSRespondConnection(ctx, conn); err != nil {
				return err
			}
			if err := s.approvalWorkerFence(ctx, worker); err != nil {
				return err
			}
			s.apsMu.Lock()
			defer s.apsMu.Unlock()
			if s.apsWorkers[accountID] != worker || worker.ctx.Err() != nil {
				return ErrAPSEventUnavailable
			}
			for i := range worker.events {
				event := &worker.events[i]
				if event.public.Transaction == handle {
					if operationErr == nil {
						event.public.RespondedAction = action
					} else {
						event.public.Body = "本次审批结果未确认"
					}
					break
				}
			}
			return nil
		}); err != nil {
			if operationErr == nil {
				return apsCommittedError{err}
			}
			return err
		}
		return operationErr
	})
}

func (s *Service) recordInternalDeviceAudit(ctx context.Context, accountID, adminID int64, action, outcome, detail string) {
	auditor, ok := s.repo.(interface {
		AppendAuditLog(context.Context, domain.AuditLog) error
	})
	if !ok || accountID < 1 {
		return
	}
	if adminID > 0 {
		if detail != "" {
			detail += " "
		}
		detail += "actor_admin_id=" + strconv.FormatInt(adminID, 10)
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_ = auditor.AppendAuditLog(auditCtx, domain.AuditLog{
		Username:     "device-runtime",
		Action:       action,
		ResourceType: "account",
		ResourceID:   strconv.FormatInt(accountID, 10),
		Result:       outcome,
		Detail:       detail,
		CreatedAt:    s.now(),
	})
}

func (s *Service) autoApproveLocalSignInAPSWithSource(w *apsWorker, handle, source string) bool {
	if s == nil || w == nil || handle == "" || w.ctx.Err() != nil {
		return false
	}
	if source == "" {
		source = "local_signin_window"
	}
	ctx, cancel := context.WithTimeout(w.ctx, 20*time.Second)
	defer cancel()
	loginID := accountAppleLoginID(w.account)
	nativeRow, err := s.repo.GetNativeSession(ctx, w.account.ID)
	isAuthenticated := err == nil && nativeRow.Status == "authenticated"
	isRootCheckpoint := err == nil &&
		nativeRow.Status == "delegate_failed" &&
		nativeRow.LastErrorCode == "ROOT_CHECKPOINT_PENDING" &&
		strings.EqualFold(nativeRow.AppleID, loginID) &&
		nativeRow.SessionCiphertext != ""
	if err != nil || (!isAuthenticated && !isRootCheckpoint) || s.cipher == nil {
		slog.Warn("APS_AUTO_APPROVE_FAILED", "account_id", w.account.ID, "handle", handle, "source", source, "reason", "native_session_unavailable", "error", err)
		s.recordInternalDeviceAudit(ctx, w.account.ID, 0, "apple_aps_respond", "failed", "source="+source+" reason=native_session_unavailable")
		return false
	}
	var secrets domain.NativeSessionSecrets
	if isRootCheckpoint {
		secrets, err = s.cipher.DecryptNativeCheckpoint(w.account.ID, nativeRow.SessionCiphertext, loginID)
		if err == nil && !strings.EqualFold(secrets.AppleID, loginID) {
			err = ErrAuthRequired
		}
	} else {
		secrets, err = s.cipher.DecryptNativeSession(w.account.ID, nativeRow.SessionCiphertext, loginID)
	}
	if err != nil {
		slog.Warn("APS_AUTO_APPROVE_FAILED", "account_id", w.account.ID, "handle", handle, "source", source, "reason", "native_session_decrypt_failed", "error", err)
		s.recordInternalDeviceAudit(ctx, w.account.ID, 0, "apple_aps_respond", "failed", "source="+source+" reason=native_session_decrypt_failed")
		return false
	}
	var hasHeartbeat bool
	if isRootCheckpoint {
		hasHeartbeat = strings.TrimSpace(secrets.GSTokens[applenative.TokenHeartbeat]) != ""
	} else {
		hasHeartbeat = hasRefreshableHeartbeat(secrets)
	}
	if secrets.GSAAppSession != nil {
		secrets.GSAAppSession.Clear()
	}
	clear(secrets.GSTokens)
	if !hasHeartbeat {
		slog.Warn("APS_AUTO_APPROVE_FAILED", "account_id", w.account.ID, "handle", handle, "source", source, "reason", "heartbeat_missing")
		s.recordInternalDeviceAudit(ctx, w.account.ID, 0, "apple_aps_respond", "failed", "source="+source+" reason=heartbeat_missing")
		return false
	}
	const maxAttempts = 3
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := s.RespondAPS(ctx, w.account.ID, 0, handle, "approve"); apsCommitted(err) {
			s.publishAPSChange(w.account.ID)
			s.recordInternalDeviceAudit(ctx, w.account.ID, 0, "apple_aps_respond", "approve", "source="+source)
			return true
		} else {
			lastErr = err
			slog.Warn("APS_AUTO_APPROVE_FAILED", "account_id", w.account.ID, "handle", handle, "source", source, "attempt", attempt, "max_attempts", maxAttempts, "error", err)
			if errors.Is(err, ErrAPSEventUnavailable) || errors.Is(err, ErrAPSAction) || errors.Is(err, ErrAPSHeartbeat) ||
				errors.Is(err, ErrAuthRequired) || errors.Is(err, store.ErrNativeAccountChanged) || errors.Is(err, context.Canceled) {
				break
			}
			if attempt < maxAttempts {
				timer := time.NewTimer(apsAutoApproveRetryDelay(attempt, nil))
				select {
				case <-ctx.Done():
					timer.Stop()
					lastErr = ctx.Err()
					attempt = maxAttempts
				case <-timer.C:
				}
			}
		}
	}
	detail := "source=" + source
	if lastErr != nil {
		detail += " error=" + lastErr.Error()
	}
	s.recordInternalDeviceAudit(ctx, w.account.ID, 0, "apple_aps_respond", "failed", detail)
	return false
}
