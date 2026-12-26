package applefamily

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func (s *Service) apsAvailability(ctx context.Context, account domain.Account) (string, string, error) {
	if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return "UNSUPPORTED_MAILBOX_TYPE", "该邮箱类型不支持 Apple 推送监听", nil
	}
	if repo, ok := s.repo.(interface {
		GetLatestDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	}); ok {
		generation, err := repo.GetLatestDeviceGeneration(ctx, account.ID)
		if err != nil && !readinessMissing(err) {
			return "", "", err
		}
		if err == nil && generation.Status == "recovery_required" {
			return "CERT_RECOVERY_REQUIRED", "设备资料需要恢复，请重新签发或导入推送证书", nil
		}
	}
	device, err := s.repo.GetAppleAPSDevice(ctx, account.ID)
	if readinessMissing(err) {
		return "APS_NOT_CONFIGURED", "该账号尚未签发推送证书，请先点击下方「一键准备推送证书」", nil
	}
	if err != nil {
		return "", "", err
	}
	valid := device.CertNotAfter.After(s.now()) && s.cipher != nil
	if valid {
		value, err := s.cipher.DecryptAppleAPS(account.ID, device.Ciphertext)
		valid = err == nil
		if valid {
			key := []byte(value.PrivateKeyPEM)
			_, err = applenative.ParseAPSCredentials([]byte(value.CertificatePEM), key, s.now())
			clear(key)
			valid = err == nil
			token, tokenErr := apsTokenFromHex(value.PushTokenHex)
			clear(token)
			valid = valid && tokenErr == nil
		}
	}
	if !valid {
		return "APS_CERT_EXPIRED", "推送证书已过期或凭据不可读取，请重新签发推送证书", nil
	}
	if s.cipher == nil && account.Proxy != nil && account.Proxy.Enabled {
		return "INVALID_PROXY_CONFIG", "账号独立代理配置有误，请先修正代理地址", nil
	}
	proxy, _, err := s.resolveAccountEgress(ctx, account)
	if err != nil && !errors.Is(err, ErrDedicatedProxyRequired) {
		return "INVALID_PROXY_CONFIG", "账号独立代理配置有误，请先修正代理地址", nil
	}
	if err == nil && proxy.Endpoint != "" && proxy.Validate() != nil {
		return "INVALID_PROXY_CONFIG", "账号独立代理配置有误，请先修正代理地址", nil
	}
	if s.IsPanicStopActive(ctx) {
		return "ANTIBAN_PANIC_STOP", "全局防封急停已开启，暂停新建推送连接", nil
	}
	if errors.Is(err, ErrDedicatedProxyRequired) {
		return "DEDICATED_PROXY_REQUIRED", "已开启严格独立代理模式，请先配置账号独立代理", nil
	}
	return "", "", nil
}

func (s *Service) checkAPSConnect(ctx context.Context, account domain.Account) error {
	code, _, err := s.apsAvailability(ctx, account)
	if err != nil {
		return err
	}
	switch code {
	case "":
		return nil
	case "APS_NOT_CONFIGURED":
		return ErrAPSNotConfigured
	case "APS_CERT_EXPIRED":
		return applenative.ErrAPSCredential
	case "CERT_RECOVERY_REQUIRED":
		return ErrAPSCertificateRecoveryRequired
	default:
		return ErrAccountUnavailable
	}
}

func (s *Service) populateAPSAvailability(ctx context.Context, account domain.Account, status *APSStatus) error {
	code, message, err := s.apsAvailability(ctx, account)
	if err != nil {
		return err
	}
	if code == "" {
		waiting, err := s.apsAwaitingHandover(ctx, account.ID)
		if err != nil {
			return err
		}
		if waiting {
			code, message = "RUNTIME_HANDOVER_IN_PROGRESS", "服务实例正在完成连接交接（约需数秒），请稍候自动恢复"
		} else if status.ConnectionState == "connected" {
			code, message = "ALREADY_CONNECTED", "当前已处于实时接收状态"
		}
	}
	status.CanEnablePush, status.DisabledReasonCode, status.DisabledReason = code == "", code, message
	return nil
}

func (s *Service) apsAwaitingHandover(ctx context.Context, accountID int64) (bool, error) {
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r == nil {
		return false, nil
	}
	r.mu.Lock()
	localDraining := r.evicting[accountID] > 0
	if a := r.accounts[accountID]; a != nil && a.draining {
		select {
		case <-a.done:
		default:
			localDraining = true
		}
	}
	r.mu.Unlock()
	lease, err := r.repo.GetAccountLease(ctx, accountID)
	if readinessMissing(err) {
		return localDraining, nil
	}
	if err != nil {
		return false, err
	}
	return localDraining || lease.OwnerID != "" && lease.ClosedAckAt.IsZero() &&
		(lease.OwnerID != r.ownerID || lease.Draining) && r.now().Before(lease.LeaseUntil.Add(store.AccountLeaseHandoverGrace)), nil
}

// Explicit connect may claim a configured device even when automatic APS is off.
// Acquisition stays outside the account lock because draining needs that lock.
func (s *Service) ensureAPSRuntimeOwner(ctx context.Context, accountID int64) error {
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return err
	}
	if err := s.checkAPSConnect(ctx, account); err != nil {
		return err
	}
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r == nil {
		return s.EnsureRuntimeOwner(ctx, accountID)
	}
	if err := r.acquireForAPS(ctx, accountID, true); err != nil {
		return err
	}
	return r.fence(ctx, accountID)
}

func (r *runtimeState) recoverAPSRuntimeAccount(ctx context.Context, id int64, previous *runtimeAccount, explicit bool) error {
	if previous.done == nil {
		return store.ErrAwaitingHandover
	}
	select {
	case <-previous.done:
	case <-ctx.Done():
		return ctx.Err()
	case <-r.ctx.Done():
		return ErrRuntimeDraining
	}
	r.mu.Lock()
	if r.accounts[id] == previous {
		delete(r.accounts, id)
	}
	r.mu.Unlock()
	return r.acquireForAPS(ctx, id, explicit)
}

func (s *Service) seedAPSConnectionJobs(ctx context.Context, accountID int64) error {
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r == nil {
		return nil
	}
	r.mu.Lock()
	a := r.accounts[accountID]
	if a == nil || a.draining || a.ctx.Err() != nil {
		r.mu.Unlock()
		return ErrRuntimeNotOwner
	}
	lease, group, accountEnabled := a.lease, a.group, a.account.Enabled
	r.mu.Unlock()
	if s.repo != nil {
		current, err := s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		accountEnabled = current.Enabled
	}
	// The first plan may have been seeded while APS was disabled. Publish these
	// recurring jobs separately so enabling it does not leave keepalive unscheduled.
	for _, plan := range runtimeJobPlans {
		if !accountEnabled {
			if plan.kind != RuntimeJobAPSHeartbeat {
				continue
			}
		} else if plan.kind != RuntimeJobAPSHeartbeat && plan.kind != RuntimeJobDeviceRegistration && plan.kind != RuntimeJobAPSCertificate {
			continue
		}
		_, err := r.repo.SeedRuntimeJob(ctx, lease, store.AccountJob{AccountID: accountID, JobType: plan.kind,
			DedupeKey: fmt.Sprintf("runtime:%d:%s", accountID, plan.kind), OwnerEpoch: lease.OwnerEpoch,
			Priority: plan.priority, EgressGroup: group, PayloadJSON: "{}", MaxAttempts: 8, NextRunAt: r.now().Add(runtimeTakeoverDelay())})
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) approvalGeneration(ctx context.Context, accountID int64) (int, error) {
	if repo, ok := s.repo.(interface {
		GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	}); ok {
		generation, err := repo.GetActiveDeviceGeneration(ctx, accountID)
		if err == nil {
			return generation.GenerationNo, nil
		}
		if !errors.Is(err, store.ErrNotFound) && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}
	if repo, ok := s.repo.(interface {
		GetLatestDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	}); ok {
		generation, err := repo.GetLatestDeviceGeneration(ctx, accountID)
		if err == nil && generation.Status == "candidate" {
			return generation.GenerationNo, nil
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}
	return 0, nil
}

func (s *Service) bindApprovalWorker(ctx context.Context, worker *apsWorker) error {
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r != nil {
		r.mu.Lock()
		a := r.accounts[worker.account.ID]
		if a != nil {
			worker.ownerEpoch = a.lease.OwnerEpoch
		}
		r.mu.Unlock()
		if worker.ownerEpoch <= 0 {
			return ErrRuntimeNotOwner
		}
	}
	generation, err := s.approvalGeneration(ctx, worker.account.ID)
	if err != nil {
		return err
	}
	worker.generation = generation
	return s.approvalWorkerFence(ctx, worker)
}

func (s *Service) approvalWorkerFence(ctx context.Context, worker *apsWorker) error {
	if worker == nil || worker.ctx.Err() != nil {
		return ErrAPSEventUnavailable
	}
	if err := s.runtimeLeaseFence(ctx, worker.account.ID); err != nil {
		return err
	}
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r != nil {
		r.mu.Lock()
		a := r.accounts[worker.account.ID]
		valid := a != nil && worker.ownerEpoch > 0 && a.lease.OwnerEpoch == worker.ownerEpoch
		r.mu.Unlock()
		if !valid {
			return ErrRuntimeNotOwner
		}
	} else if worker.ownerEpoch != 0 {
		return ErrRuntimeNotOwner
	}
	generation, err := s.approvalGeneration(ctx, worker.account.ID)
	if err != nil {
		return err
	}
	if generation != worker.generation {
		return ErrAPSEventUnavailable
	}
	return nil
}

func (s *Service) GetAPSStatus(ctx context.Context, accountID, adminID int64) (status APSStatus, resultErr error) {
	status = APSStatus{SidecarConfigured: s.sidecar != nil, ConnectionState: "disconnected", Events: []APSEvent{}, Devices: []applenative.AccountDevice{}}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return APSStatus{}, err
	}
	defer func() {
		status.ReplaceRequiresConfirm = status.Configured || status.DeviceRegistered
		if resultErr == nil {
			resultErr = s.populateAPSAvailability(ctx, account, &status)
		}
	}()
	snapshot, err := s.repo.GetAppleDeviceListSnapshot(ctx, accountID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return APSStatus{}, err
	}
	if err == nil {
		status.Devices = cachedAccountDevices(snapshot.Devices)
		status.CurrentDeviceVisible = snapshot.CurrentDeviceVisible
		status.DevicesSyncedAt = &snapshot.SyncedAt
	}
	native, err := s.repo.GetNativeDevice(ctx, accountID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return APSStatus{}, err
	}
	if err == nil && s.cipher != nil {
		if identity, err := s.cipher.DecryptNativeDevice(accountID, native.DeviceCiphertext, accountAppleLoginID(account)); err == nil {
			status.HasNativeDevice = identity.IdentifierB64 != ""
			status.DeviceName = identity.PreferredDeviceName
			status.DeviceSerialSuffix = serialSuffix(identity.SerialNumber)
			status.DeviceIDHash, _ = deviceIdentityHash(identity.IdentifierB64)
			profile := applenative.ResolveDeviceHardwareProfile(identity)
			status.DevicePresetID = identity.DevicePresetID
			if status.DevicePresetID == "" {
				status.DevicePresetID = profile.PresetID
			}
			if preset, ok := applenative.GetDevicePreset(status.DevicePresetID); ok {
				status.DeviceDisplayName = preset.DisplayName
				status.APSVerified, status.GSAInitVerified = preset.APSVerified, preset.GSAInitVerified
			}
			status.DeviceModel = profile.ModelIdentifier
			status.DeviceOSVersion = profile.OSVersion
		}
	}
	device, err := s.repo.GetAppleAPSDevice(ctx, accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return status, nil
	}
	if err != nil {
		return APSStatus{}, err
	}
	status.Configured = true
	status.Enabled = device.Enabled && device.CertNotAfter.After(s.now())
	status.CertSubject = device.CertSubject
	status.CertNotAfter = &device.CertNotAfter
	status.CertExpiringSoon = !device.CertNotAfter.After(s.now().Add(30 * 24 * time.Hour))
	status.CertRotationDue = !device.CertNotAfter.After(s.now().Add(7 * 24 * time.Hour))
	status.Fingerprint = device.Fingerprint
	status.DeviceRegistered = device.DeviceRegistered
	if device.DeviceName != "" {
		status.DeviceName = device.DeviceName
	}
	status.LastRegisteredAt = device.LastRegisteredAt
	status.LastConnectedAt = device.LastConnectedAt
	status.LastErrorMessage = device.LastError
	if device.State == "error" {
		status.ConnectionState = device.State
	}
	s.apsMu.Lock()
	defer s.apsMu.Unlock()
	worker := s.apsWorkers[accountID]
	if worker == nil || !sameNativeAccount(worker.account, account) {
		return status, nil
	}
	live := worker.ctx.Err() == nil
	if live {
		status.ConnectionState = device.State
	}
	if worker.keepaliveError != "" {
		status.LastErrorMessage = worker.keepaliveError
	}
	now := s.now()
	for _, event := range worker.events {
		if !live || !apsPendingApproval(event, now) {
			continue
		}
		item := event.public
		status.Events = append(status.Events, item)
	}
	return status, nil
}

func (s *Service) ConnectAPS(ctx context.Context, accountID, adminID int64) (APSStatus, error) {
	var result APSStatus
	err := s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		if err := s.ensureAPSRuntimeOwner(ctx, accountID); err != nil {
			return err
		}
		var err error
		result, err = s.connectAPSWithCodePermit(ctx, accountID, adminID)
		return err
	})
	if err != nil && ctx.Err() == nil {
		s.challengeMu.Lock()
		closed := s.closed
		s.challengeMu.Unlock()
		if closed || errors.Is(err, ErrChallengeExpired) {
			return APSStatus{}, ErrAccountUnavailable
		}
	}
	return result, err
}

func (s *Service) connectAPSWithCodePermit(ctx context.Context, accountID, adminID int64) (APSStatus, error) {
	var result APSStatus
	err := s.withAccountLock(ctx, accountID, func() error {
		if repo, ok := s.repo.(interface {
			GetLatestDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
		}); ok {
			latest, err := repo.GetLatestDeviceGeneration(ctx, accountID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if err == nil && latest.Status == "recovery_required" {
				return ErrAPSCertificateRecoveryRequired
			}
		}
		if err := s.runtimeLeaseFence(ctx, accountID); err != nil {
			return err
		}
		account, err := s.apsAccount(ctx, accountID)
		if err != nil {
			return err
		}
		device, err := s.repo.GetAppleAPSDevice(ctx, accountID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAPSNotConfigured
		}
		if err != nil {
			return err
		}
		s.apsMu.Lock()
		previous := s.apsWorkers[accountID]
		s.apsMu.Unlock()
		if previous != nil && previous.ctx.Err() == nil {
			result, err = s.GetAPSStatus(ctx, accountID, adminID)
			return err
		}
		if previous != nil {
			<-previous.done
			device, err = s.repo.GetAppleAPSDevice(ctx, accountID)
			if err != nil {
				return err
			}
		}
		s.apsMu.Lock()
		if s.apsStartSeq == nil {
			s.apsStartSeq = make(map[int64]uint64)
		}
		s.apsStartSeq[accountID]++
		startSeq, lifecycleGeneration := s.apsStartSeq[accountID], s.apsLifecycleGeneration
		s.apsMu.Unlock()
		if err := s.CheckAntiBanGuard(ctx, account, true); err != nil {
			return err
		}
		proxy, err := s.accountProxy(account)
		if err != nil {
			return err
		}
		if account.Proxy != nil && account.Proxy.Enabled && proxy.Endpoint == "" {
			return ErrAccountUnavailable
		}
		dial := (&net.Dialer{}).DialContext
		if proxy.Endpoint != "" {
			if proxy.Validate() != nil {
				return ErrAccountUnavailable
			}
			dial = proxy.DialContext
		}
		value, err := s.cipher.DecryptAppleAPS(accountID, device.Ciphertext)
		if err != nil {
			return applenative.ErrAPSCredential
		}
		key := []byte(value.PrivateKeyPEM)
		defer clear(key)
		credentials, err := applenative.ParseAPSCredentials([]byte(value.CertificatePEM), key, s.now())
		if err != nil {
			return err
		}
		token, err := apsTokenFromHex(value.PushTokenHex)
		if err != nil {
			return err
		}
		workerCtx, cancel := context.WithDeadline(context.Background(), credentials.NotAfter())
		worker := &apsWorker{account: account, adminID: adminID, ctx: workerCtx, cancel: cancel, done: make(chan struct{})}
		if err := s.bindApprovalWorker(ctx, worker); err != nil {
			cancel()
			clear(token)
			return err
		}
		device.Enabled, device.State, device.LastError = true, "connecting", ""
		err = s.repo.UpdateAppleAPSConnection(ctx, device, device.Ciphertext, accountAppleLoginID(account), proxyRevision(account))
		generation := worker.generation
		if err == nil {
			generation, err = s.approvalGeneration(ctx, accountID)
		}
		if err == nil {
			err = s.seedAPSConnectionJobs(ctx, accountID)
		}
		if err != nil {
			cancel()
			clear(token)
			return err
		}
		s.apsMu.Lock()
		current := s.apsStartSeq[accountID] == startSeq && s.apsLifecycleGeneration == lifecycleGeneration &&
			generation == worker.generation && ctx.Err() == nil && (s.apsWorkers[accountID] == previous || s.apsWorkers[accountID] == nil)
		if current {
			s.apsWorkers[accountID] = worker
		}
		s.apsMu.Unlock()
		if !current {
			cancel()
			clear(token)
			close(worker.done)
			return ErrAccountUnavailable
		}
		go s.listenAPS(worker, dial, credentials, token, device)
		result, err = s.GetAPSStatus(ctx, accountID, adminID)
		return err
	})
	return result, err
}
