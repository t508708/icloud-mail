package applefamily

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func timePointer(value time.Time) *time.Time { return &value }

func proxyRevision(account domain.Account) int64 {
	if account.Proxy != nil {
		return account.Proxy.Revision
	}
	return 0
}

func (s *Service) challenge(accountID int64) *nativeChallenge {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	return s.challenges[accountID]
}

func (s *Service) removeChallenge(accountID int64) {
	s.removeNativeChallenge(accountID, "")
}

func (s *Service) removeNativeChallenge(accountID int64, id string) {
	s.retireNativeChallenge(accountID, id, true)
}

func (s *Service) retireNativeChallenge(accountID int64, id string, expire bool) {
	s.challengeMu.Lock()
	old := s.challenges[accountID]
	if old == nil || id != "" && old.id != id {
		s.challengeMu.Unlock()
		return
	}
	delete(s.challenges, accountID)
	old.retired = true
	old.cancel()
	// The last borrower may dispose and zero the challenge after unlock.
	adminID, challengeID := old.adminID, old.id
	dispose := old.users == 0
	s.challengeMu.Unlock()
	if expire {
		s.expireRemovedChallenge(accountID, adminID, challengeID, "native_login", "device_onboard")
	}
	if dispose {
		old.dispose()
	}
}

func (s *Service) borrowNativeChallenge(accountID, adminID int64, id string, initializing bool) (*nativeChallenge, error) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	ch := s.challenges[accountID]
	if ch == nil || ch.id != id || ch.adminID != adminID || ch.retired || ch.initializing && !initializing {
		return nil, ErrChallengeExpired
	}
	ch.users++
	return ch, nil
}

func (s *Service) releaseNativeChallenge(ch *nativeChallenge) {
	s.challengeMu.Lock()
	ch.users--
	dispose := ch.retired && ch.users == 0
	s.challengeMu.Unlock()
	if dispose {
		ch.dispose()
	}
}

func (s *Service) keepChallenge(ch *nativeChallenge, borrow ...bool) (err error) {
	defer func() {
		if err != nil {
			ch.dispose()
		}
	}()
	readCtx, cancelRead := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelRead()
	ch.source, err = s.repo.GetNativeSession(readCtx, ch.account.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	ch.sourceMissing = errors.Is(err, store.ErrNotFound)
	device, deviceErr := s.repo.GetNativeDevice(readCtx, ch.account.ID)
	if deviceErr == nil {
		ch.deviceCipher = device.DeviceCiphertext
		ch.deviceIDHash, ch.deviceProvider, ch.deviceHadAPS = device.DeviceIDHash, device.Provider, device.HasAPSCredential
	} else if !errors.Is(deviceErr, store.ErrNotFound) {
		return deviceErr
	}
	if repo, ok := s.repo.(interface {
		GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	}); ok {
		generation, err := repo.GetActiveDeviceGeneration(readCtx, ch.account.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		ch.activeGeneration, ch.generationKnown = generation.GenerationNo, true
	}
	if ch.state != nil {
		ch.continuation = ch.state.Continuation
	}
	s.challengeMu.Lock()
	if s.closed {
		s.challengeMu.Unlock()
		return ErrAccountUnavailable
	}
	accountID, challengeID := ch.account.ID, ch.id
	if s.challenges[accountID] == nil && !s.challengeCapacityLocked() {
		s.challengeMu.Unlock()
		return ErrNativeAuthBusy
	}
	ch.lifetime, ch.cancel = context.WithTimeout(context.Background(), ch.expiresAt.Sub(s.now()))
	if len(borrow) > 0 && borrow[0] {
		ch.users++
	}
	s.challenges[accountID] = ch
	ch.stopExpiry = context.AfterFunc(ch.lifetime, func() { s.removeNativeChallenge(accountID, challengeID) })
	s.challengeMu.Unlock()
	return nil
}

func (s *Service) Close() {
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	s.stopRuntime()
	s.stopKeyRotation()
	s.closeCodeCoordinator()
	// 在请求 lifecycle 写锁之前先取消所有在途 APS worker，防止 worker 内部任务与 Close 互卡。
	s.cancelAllAPSWorkers()
	s.challengeMu.Lock()
	for _, ch := range s.challenges {
		if ch.stopExpiry != nil {
			ch.stopExpiry()
		}
		ch.cancel()
	}
	for _, ch := range s.addChallenges {
		if ch.stopExpiry != nil {
			ch.stopExpiry()
		}
		ch.cancel()
	}
	for _, ch := range s.storeChallenges {
		if ch.stopExpiry != nil {
			ch.stopExpiry()
		}
		if ch.cancel != nil {
			ch.cancel()
		}
	}
	s.challengeMu.Unlock()
	s.lifecycle.Lock()
	s.challengeMu.Lock()
	s.closed = true
	challenges := s.challenges
	addChallenges := s.addChallenges
	storeChallenges := s.storeChallenges
	forwardFlows := s.forwardFlows
	s.challenges = make(map[int64]*nativeChallenge)
	s.addChallenges = make(map[int64]*memberAddChallenge)
	s.storeChallenges = make(map[int64]*storeChallenge)
	s.forwardFlows = make(map[int64]*forwardingFlow)
	s.challengeMu.Unlock()
	s.lifecycle.Unlock()
	for _, ch := range challenges {
		ch.dispose()
	}
	for _, ch := range addChallenges {
		ch.dispose()
	}
	for _, ch := range storeChallenges {
		ch.dispose()
	}
	for _, flow := range forwardFlows {
		flow.dispose()
	}
	s.closeAPS()
	s.closeCircle()
	s.closeRecoveryMailboxBootstraps()
	if closer, ok := s.headers.(interface{ Close() }); ok {
		closer.Close()
	}
}

func (s *Service) EvictAccountTransport(accountID int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	account, err := s.repo.GetAccount(ctx, accountID)
	s.evictAPS(accountID, account, err)
	s.evictRecoveryMailboxBootstrap(accountID, account, err)
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	if ch := s.challenges[accountID]; ch != nil && (errors.Is(err, store.ErrNotFound) || err == nil && !sameNativeAccount(ch.account, account)) {
		ch.cancel()
	}
	if ch := s.storeChallenges[accountID]; ch != nil && (errors.Is(err, store.ErrNotFound) || err == nil && !sameNativeAccount(ch.account, account)) {
		ch.cancel()
	}
	for _, ch := range s.addChallenges {
		bound := ch.organizer
		if ch.target.ID == accountID {
			bound = ch.target
		}
		if bound.ID == accountID && (errors.Is(err, store.ErrNotFound) || err == nil && !sameNativeAccount(bound, account)) {
			ch.cancel()
		}
	}
}

func sameNativeAccount(before, now domain.Account) bool {
	return domain.NormalizeMailboxType(now.MailboxType) == domain.MailboxTypeICloud &&
		strings.EqualFold(before.Email, now.Email) && accountAppleLoginID(before) == accountAppleLoginID(now) &&
		proxyRevision(before) == proxyRevision(now)
}

func (s *Service) checkedChallenge(ctx context.Context, accountID, adminID int64, id string) (*nativeChallenge, error) {
	if err := s.validatePublishedChallenge(ctx, id, adminID); err != nil {
		return nil, err
	}
	ch, err := s.borrowNativeChallenge(accountID, adminID, id, false)
	if err != nil {
		return nil, err
	}
	if err := s.checkNativeAuthSource(ctx, ch); err != nil {
		if errors.Is(err, ErrChallengeExpired) || errors.Is(err, store.ErrNativeAccountChanged) {
			s.removeNativeChallenge(accountID, id)
			err = errors.Join(ErrChallengeExpired, err)
		}
		s.releaseNativeChallenge(ch)
		return nil, err
	}
	return ch, nil
}

func (s *Service) checkNativeAuthSource(ctx context.Context, ch *nativeChallenge) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ch.lifetime.Err() != nil || !s.now().Before(ch.expiresAt) {
		return ErrChallengeExpired
	}
	account, err := s.repo.GetAccount(ctx, ch.account.ID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrChallengeExpired
	}
	if err != nil {
		return err
	}
	if !sameNativeAccount(ch.account, account) || account.MailboxConfigVersion != ch.account.MailboxConfigVersion {
		return ErrChallengeExpired
	}
	current, err := s.repo.GetNativeSession(ctx, account.ID)
	if errors.Is(err, store.ErrNotFound) && !ch.sourceMissing {
		return store.ErrNativeAccountChanged
	}
	if err != nil && !(ch.sourceMissing && errors.Is(err, store.ErrNotFound)) {
		return err
	}
	if err == nil && (ch.sourceMissing || current.SessionCiphertext != ch.source.SessionCiphertext || current.Status != ch.source.Status) {
		return store.ErrNativeAccountChanged
	}
	if ch.deviceCipher != "" {
		device, err := s.repo.GetNativeDevice(ctx, ch.account.ID)
		if errors.Is(err, store.ErrNotFound) {
			return store.ErrNativeAccountChanged
		}
		if err != nil {
			return err
		}
		if device.DeviceIDHash != ch.deviceIDHash || device.Provider != ch.deviceProvider || ch.deviceHadAPS && !device.HasAPSCredential {
			return store.ErrNativeAccountChanged
		}
		if device.DeviceCiphertext != ch.deviceCipher {
			before, err := s.cipher.DecryptNativeDevice(ch.account.ID, ch.deviceCipher, accountAppleLoginID(ch.account))
			if err != nil {
				return store.ErrNativeAccountChanged
			}
			after, err := s.cipher.DecryptNativeDevice(ch.account.ID, device.DeviceCiphertext, accountAppleLoginID(ch.account))
			if err != nil || !samePersistentDeviceIdentity(before, after) ||
				before.APSTokenB64 != "" && before.APSTokenB64 != after.APSTokenB64 ||
				before.APSCertPEM != "" && after.APSCertPEM == "" || before.APSKeyPEM != "" && after.APSKeyPEM == "" {
				return store.ErrNativeAccountChanged
			}
		}
	}
	if repo, ok := s.repo.(interface {
		GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	}); ok && ch.generationKnown && ch.authCompleted == nil {
		generation, err := repo.GetActiveDeviceGeneration(ctx, ch.account.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if generation.GenerationNo != ch.activeGeneration {
			return store.ErrNativeAccountChanged
		}
	}
	return nil
}

func (s *Service) withNativeAuthOperation(ctx context.Context, accountID int64, operation func(context.Context) error) error {
	return s.WithCodePermit(ctx, accountID, func(ctx context.Context) error {
		if err := s.enterLifecycle(ctx); err != nil {
			return err
		}
		defer s.lifecycle.RUnlock()
		s.challengeMu.Lock()
		closed := s.closed
		s.challengeMu.Unlock()
		if closed {
			return ErrAccountUnavailable
		}
		release, err := s.nativeAuthOperations.admit(accountID, 0)
		if err != nil {
			return ErrNativeAuthBusy
		}
		defer release()
		return operation(ctx)
	})
}

func (s *Service) withNativeAuthSource(ctx context.Context, ch *nativeChallenge, operation func() error) error {
	return s.lockFamilyAccount(ctx, ch.account.ID, func() error {
		if err := s.checkNativeAuthSource(ctx, ch); err != nil {
			return err
		}
		return operation()
	})
}

func (s *Service) publishNativeLoginSession(ctx context.Context, ch *nativeChallenge, row domain.NativeSession) error {
	return s.withNativeAuthSource(ctx, ch, func() error {
		var err error
		if repo, ok := s.repo.(interface {
			CompareAndSwapNativeLoginSessionForDevice(context.Context, string, bool, int64, string, int, domain.NativeSession, int64) error
		}); ok {
			deviceCipher := ch.deviceCipher
			if deviceCipher != "" {
				device, deviceErr := s.repo.GetNativeDevice(ctx, ch.account.ID)
				if deviceErr != nil {
					return deviceErr
				}
				deviceCipher = device.DeviceCiphertext
				if err := s.checkNativeAuthSource(ctx, ch); err != nil {
					return err
				}
			}
			generation := -1
			if ch.generationKnown {
				generation = ch.activeGeneration
			}
			err = repo.CompareAndSwapNativeLoginSessionForDevice(ctx, ch.source.SessionCiphertext, ch.sourceMissing, ch.account.MailboxConfigVersion, deviceCipher, generation, row, proxyRevision(ch.account))
		} else if repo, ok := s.repo.(interface {
			CompareAndSwapNativeLoginSession(context.Context, string, bool, int64, domain.NativeSession, int64) error
		}); ok {
			err = repo.CompareAndSwapNativeLoginSession(ctx, ch.source.SessionCiphertext, ch.sourceMissing, ch.account.MailboxConfigVersion, row, proxyRevision(ch.account))
		} else {
			err = s.repo.SaveNativeSessionForAccount(ctx, row, proxyRevision(ch.account))
		}
		if err == nil {
			ch.source, ch.sourceMissing = row, false
		}
		return err
	})
}

type sidecarBootstrapAction uint8

const (
	sidecarBootstrapNone sidecarBootstrapAction = iota
	sidecarBootstrapSyncIdentity
	sidecarBootstrapProvisionAPS
)

func (s *Service) hasActiveNativeChallenge(accountID int64) bool {
	now := s.now()
	s.challengeMu.Lock()
	ch := s.challenges[accountID]
	active := ch != nil && !ch.retired && now.Before(ch.expiresAt)
	s.challengeMu.Unlock()
	return active
}

func (s *Service) remoteV3AnisetteAvailable(identity domain.NativeDeviceSecrets) bool {
	if s.headers == nil || len(s.cfg.AnisetteServers) == 0 {
		return false
	}
	endpoint := strings.TrimRight(strings.TrimSpace(identity.AnisetteServer), "/")
	if endpoint == "" {
		return true
	}
	return slices.ContainsFunc(s.cfg.AnisetteServers, func(server string) bool {
		return strings.TrimRight(strings.TrimSpace(server), "/") == endpoint
	})
}

func (s *Service) inspectSidecarDeviceBootstrap(ctx context.Context, account domain.Account) (sidecarBootstrapAction, domain.NativeDevice, domain.NativeDeviceSecrets, string, error) {
	var zeroRec domain.NativeDevice
	var zeroIdentity domain.NativeDeviceSecrets
	if s.sidecar == nil {
		return sidecarBootstrapNone, zeroRec, zeroIdentity, "", nil
	}
	if _, ok := s.repo.(interface {
		CompareAndSwapNativeDeviceAndAPSForAccount(context.Context, string, string, domain.NativeDevice, store.AppleAPSDevice, string, int64) error
	}); !ok {
		return sidecarBootstrapNone, zeroRec, zeroIdentity, "", nil
	}
	rec, err := s.repo.GetNativeDevice(ctx, account.ID)
	if err != nil && !readinessMissing(err) {
		return sidecarBootstrapNone, zeroRec, zeroIdentity, "", err
	}
	missingDevice := readinessMissing(err)
	var identity domain.NativeDeviceSecrets
	fallback := ""
	if !missingDevice {
		var decErr error
		identity, decErr = s.cipher.DecryptNativeDevice(account.ID, rec.DeviceCiphertext, accountAppleLoginID(account))
		if decErr != nil {
			return sidecarBootstrapNone, zeroRec, zeroIdentity, "", ErrAuthRequired
		}
		fallback = identity.APSTokenB64
	}
	pushToken, tokErr := s.apsPushToken(ctx, account.ID, fallback)
	hasValidToken := tokErr == nil && len(pushToken) == 32
	tokenB64 := ""
	if hasValidToken {
		tokenB64 = base64.StdEncoding.EncodeToString(pushToken)
	}
	clear(pushToken)
	if tokErr != nil && !errors.Is(tokErr, applenative.ErrAPSCredential) {
		return sidecarBootstrapNone, zeroRec, zeroIdentity, "", tokErr
	}
	if !missingDevice && rec.Provider == "remote_v3" && s.remoteV3AnisetteAvailable(identity) {
		if rec.Provisioned {
			return sidecarBootstrapNone, rec, identity, tokenB64, nil
		}
		sess, sessErr := s.repo.GetNativeSession(ctx, account.ID)
		if sessErr != nil && !readinessMissing(sessErr) {
			return sidecarBootstrapNone, zeroRec, zeroIdentity, "", sessErr
		}
		if sessErr == nil && sess.Status == "authenticated" {
			return sidecarBootstrapNone, rec, identity, tokenB64, nil
		}
	}
	if hasValidToken {
		if missingDevice || rec.Provider != "sidecar_adi" || !rec.Provisioned || !rec.HasAPSCredential || identity.APSTokenB64 != tokenB64 {
			return sidecarBootstrapSyncIdentity, rec, identity, tokenB64, nil
		}
		return sidecarBootstrapNone, rec, identity, tokenB64, nil
	}
	return sidecarBootstrapProvisionAPS, rec, identity, "", nil
}

func (s *Service) syncSidecarDeviceIdentityLocked(ctx context.Context, account domain.Account, rec domain.NativeDevice, identity domain.NativeDeviceSecrets, tokenB64 string) error {
	if rec.DeviceCiphertext == "" {
		initialized, initErr := s.ensureDeviceIdentity(ctx, account, domain.NativeDeviceSecrets{}, "sidecar_adi", true)
		if initErr != nil {
			return initErr
		}
		created, getErr := s.repo.GetNativeDevice(ctx, account.ID)
		if getErr != nil {
			return getErr
		}
		initialized.APSTokenB64 = tokenB64
		_, initErr = s.ensureDeviceIdentity(ctx, account, initialized, "sidecar_adi", true, created.DeviceCiphertext)
		return initErr
	}
	identity.APSTokenB64 = tokenB64
	_, syncErr := s.ensureDeviceIdentity(ctx, account, identity, "sidecar_adi", true, rec.DeviceCiphertext)
	return syncErr
}

func (s *Service) ensureSidecarDeviceProvisioned(ctx context.Context, account domain.Account, adminID int64, connectWorker bool) error {
	action, _, _, _, err := s.inspectSidecarDeviceBootstrap(ctx, account)
	if err != nil || action == sidecarBootstrapNone {
		return err
	}
	needProvisionAPS := action == sidecarBootstrapProvisionAPS
	if action == sidecarBootstrapSyncIdentity {
		err = s.withAccountLock(ctx, account.ID, func() error {
			recheck, rec, identity, tokenB64, inspectErr := s.inspectSidecarDeviceBootstrap(ctx, account)
			if inspectErr != nil || recheck == sidecarBootstrapNone {
				return inspectErr
			}
			if recheck == sidecarBootstrapProvisionAPS {
				needProvisionAPS = true
				return nil
			}
			return s.syncSidecarDeviceIdentityLocked(ctx, account, rec, identity, tokenB64)
		})
		if err != nil {
			return err
		}
	}
	if needProvisionAPS {
		if _, err := s.provisionAPSMode(ctx, account.ID, adminID, true); err != nil {
			return err
		}
	}
	if connectWorker {
		if err := s.ensureAPSRuntimeOwner(ctx, account.ID); err == nil {
			_, _ = s.connectAPSWithCodePermit(ctx, account.ID, adminID)
		}
	}
	return nil
}

func (s *Service) prepareStoreSidecarDevice(ctx context.Context, account domain.Account, adminID int64) error {
	action, rec, _, _, err := s.inspectSidecarDeviceBootstrap(ctx, account)
	if err != nil || action == sidecarBootstrapNone {
		return err
	}
	releaseAuth, admitErr := s.nativeAuthOperations.admit(account.ID, 0)
	if admitErr != nil {
		if rec.Provider == "sidecar_adi" {
			return ErrNativeAuthBusy
		}
		return nil
	}
	defer releaseAuth()
	if action == sidecarBootstrapProvisionAPS && s.hasActiveNativeChallenge(account.ID) {
		if rec.Provider == "sidecar_adi" {
			return ErrNativeAuthBusy
		}
		return nil
	}
	return s.ensureSidecarDeviceProvisioned(ctx, account, adminID, false)
}

func (s *Service) ensureDevice(ctx context.Context, account domain.Account, transport http.RoundTripper) (domain.NativeDeviceSecrets, map[string]string, error) {
	defaultProvider := "remote_v3"
	if s.sidecar != nil {
		defaultProvider = "sidecar_adi"
	}
	var identity domain.NativeDeviceSecrets
	rec, err := s.repo.GetNativeDevice(ctx, account.ID)
	if err == nil {
		identity, err = s.cipher.DecryptNativeDevice(account.ID, rec.DeviceCiphertext, accountAppleLoginID(account))
		if err != nil {
			return identity, nil, ErrAuthRequired
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return identity, nil, err
	} else {
		identity, err = s.ensureDeviceIdentity(ctx, account, identity, defaultProvider, false)
		if err != nil {
			return identity, nil, err
		}
	}
	if identity.IdentifierB64 == "" {
		identity, err = s.ensureDeviceIdentity(ctx, account, identity, defaultProvider, false)
		if err != nil {
			return identity, nil, err
		}
	}
	if s.sidecar != nil && (rec.Provider != "remote_v3" || !s.remoteV3AnisetteAvailable(identity)) {
		pushToken, tokenErr := s.apsPushToken(ctx, account.ID, identity.APSTokenB64)
		defer clear(pushToken)
		if tokenErr != nil {
			return identity, nil, tokenErr
		}
		if len(pushToken) != 32 {
			return identity, nil, applenative.ErrAPSCredential
		}
		identity, err = s.ensureDeviceIdentity(ctx, account, identity, "sidecar_adi", false)
		if err != nil {
			return identity, nil, err
		}
		headers, err := s.resolveAnisetteHeaders(ctx, account.ID, identity, pushToken, transport)
		if err != nil {
			return identity, nil, err
		}
		identity, err = s.ensureDeviceIdentity(ctx, account, identity, "sidecar_adi", true)
		return identity, headers, err
	}
	if rec.Provider == "sidecar_adi" {
		return identity, nil, applenative.ErrSidecarNotConfigured
	}
	manager, ok := s.headers.(deviceInitializer)
	if !ok {
		return domain.NativeDeviceSecrets{}, nil, ErrAnisetteNotConfigured
	}
	s.attachReprovisionPersistence()
	source, err := s.repo.GetNativeDevice(ctx, account.ID)
	if err != nil {
		return identity, nil, err
	}
	return manager.ensure(WithAnisetteAccountID(ctx, account.ID), identity, transport, func(updated domain.NativeDeviceSecrets) error {
		if !samePersistentDeviceIdentity(identity, updated) {
			return store.ErrNativeAccountChanged
		}
		previous, err := s.repo.GetNativeDevice(ctx, account.ID)
		if err != nil {
			return err
		}
		if previous.DeviceCiphertext != source.DeviceCiphertext {
			return store.ErrNativeAccountChanged
		}
		original, err := s.cipher.DecryptNativeDevice(account.ID, previous.DeviceCiphertext, accountAppleLoginID(account))
		if err != nil || !samePersistentDeviceIdentity(original, updated) {
			return store.ErrNativeAccountChanged
		}
		id, err := base64.StdEncoding.DecodeString(updated.IdentifierB64)
		if err != nil || len(id) != 16 {
			return applenative.ErrAnisetteFailed
		}
		digest := sha256.Sum256(id)
		ciphertext, err := s.cipher.EncryptNativeDevice(account.ID, updated, accountAppleLoginID(account))
		if err != nil {
			return err
		}
		defer clear(id)
		provider := strings.TrimSpace(source.Provider)
		if provider == "" {
			provider = "remote_v3"
		}
		err = s.saveNativeDeviceIdentity(ctx, source.DeviceCiphertext, domain.NativeDevice{
			AccountID: account.ID, Provider: provider, DeviceIDHash: hex.EncodeToString(digest[:8]),
			Provisioned: source.Provisioned || updated.AdiPBB64 != "", HasAPSCredential: source.HasAPSCredential || updated.APSTokenB64 != "",
			DeviceCiphertext: ciphertext,
		}, accountAppleLoginID(account), proxyRevision(account))
		if err == nil {
			source.DeviceCiphertext = ciphertext
		}
		return err
	})
}

func (s *Service) restoreNativeCookies(ctx context.Context, account domain.Account, client *applenative.GSAClient) error {
	session, err := s.repo.GetNativeSession(ctx, account.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !strings.EqualFold(session.AppleID, accountAppleLoginID(account)) || session.SessionCiphertext == "" {
		return nil
	}
	var previous domain.NativeSessionSecrets
	switch session.Status {
	case "authenticated":
		previous, err = s.cipher.DecryptNativeSession(account.ID, session.SessionCiphertext, accountAppleLoginID(account))
	case "delegate_failed":
		previous, err = s.cipher.DecryptNativeCheckpoint(account.ID, session.SessionCiphertext, accountAppleLoginID(account))
	}
	if err == nil && strings.EqualFold(previous.AppleID, accountAppleLoginID(account)) {
		client.RestoreCookies(previous.GSACookies)
	}
	return nil
}

func (c *nativeChallenge) validateMethod(method string, phoneID int) error {
	switch method {
	case applenative.MethodSMS:
		if phoneID <= 0 || !slices.ContainsFunc(c.phones, func(phone applenative.TrustedPhone) bool { return phone.ID == phoneID }) {
			return ErrPhoneSelection
		}
	case applenative.MethodTrustedDevice:
		if c.noTrustedDevices || phoneID != 0 || (c.webRepairChallengeID == "" && c.continuation != "trustedDeviceSecondaryAuth") {
			return ErrVerificationMethod
		}
	default:
		return ErrVerificationMethod
	}
	return nil
}

func (c *nativeChallenge) resolvePhoneID(method string, phoneID int) int {
	if method == applenative.MethodSMS && phoneID == 0 && len(c.phones) == 1 {
		return c.phones[0].ID
	}
	return phoneID
}

func (s *Service) applyCodeRetry(ch *nativeChallenge, err error) error {
	if errors.Is(err, applenative.ErrCodeCooldown) || errors.Is(err, applenative.ErrRateLimited) {
		kind := applenative.ErrRateLimited
		if errors.Is(err, applenative.ErrCodeCooldown) {
			kind = applenative.ErrCodeCooldown
		}
		delay := codeCooldown
		var retry *applenative.RetryError
		if errors.As(err, &retry) && retry.After > delay {
			delay = retry.After
		}
		ch.requestAfter = maxTime(ch.requestAfter, s.now().Add(delay))
		return &applenative.RetryError{Kind: kind, After: delay}
	}
	var retry *applenative.RetryError
	if errors.As(err, &retry) && retry.After > 0 {
		if next := s.now().Add(retry.After); next.After(ch.requestAfter) {
			ch.requestAfter = next
		}
	}
	return err
}

func deterministicCodeRequestFailure(err error) bool {
	var upstream *applenative.GSAAuthError
	if errors.As(err, &upstream) {
		return upstream.HTTPStatus >= 400 && upstream.HTTPStatus < 500
	}
	return errors.Is(err, ErrPhoneSelection) || errors.Is(err, ErrVerificationMethod)
}
