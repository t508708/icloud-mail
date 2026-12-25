package applefamily

import (
	"bytes"
	"context"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

const (
	defaultDeviceCodeWindow        = 30 * time.Second
	defaultDeviceCodeRetryInterval = 1 * time.Second
)

func (s *Service) reserveTrustedDeviceCode(ctx context.Context, accountID int64, generate func() (applenative.SidecarCodeResult, error)) (applenative.SidecarCodeResult, error) {
	window := s.deviceCodeWindow
	if window <= 0 {
		window = defaultDeviceCodeWindow
	}
	retryInterval := s.deviceCodeRetryInterval
	if retryInterval <= 0 {
		retryInterval = defaultDeviceCodeRetryInterval
	}
	for {
		code, err := generate()
		if err != nil {
			return applenative.SidecarCodeResult{}, err
		}
		now := s.now()
		var wait time.Duration
		s.deviceCodeMu.Lock()
		if s.deviceCodeReservations == nil {
			s.deviceCodeReservations = make(map[int64]deviceCodeReservation)
		}
		if prev, ok := s.deviceCodeReservations[accountID]; ok && prev.code == code.Code && now.Before(prev.expiresAt) {
			wait = prev.expiresAt.Sub(now)
			if wait > retryInterval {
				wait = retryInterval
			}
			if wait <= 0 {
				wait = time.Millisecond
			}
		} else {
			if len(s.deviceCodeReservations) >= 2048 {
				for k, v := range s.deviceCodeReservations {
					if !now.Before(v.expiresAt) {
						delete(s.deviceCodeReservations, k)
					}
				}
			}
			s.deviceCodeReservations[accountID] = deviceCodeReservation{
				code:      code.Code,
				expiresAt: now.Add(window),
			}
		}
		s.deviceCodeMu.Unlock()
		if wait == 0 {
			return code, nil
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return applenative.SidecarCodeResult{}, ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *Service) generateTrustedDeviceCodeUnlocked(ctx context.Context, accountID int64) (TrustedDeviceCodeResult, error) {
	if s.sidecar == nil {
		return TrustedDeviceCodeResult{}, applenative.ErrSidecarNotConfigured
	}
	var account domain.Account
	var identity domain.NativeDeviceSecrets
	var device domain.NativeDevice
	var generation store.DeviceGeneration
	var proxy netproxy.Config
	var rawID, pushToken []byte
	defer func() { clear(rawID); clear(pushToken) }()
	readGeneration := func() (store.DeviceGeneration, error) {
		if repo, ok := s.repo.(interface {
			GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
		}); ok {
			value, err := repo.GetActiveDeviceGeneration(ctx, accountID)
			if readinessMissing(err) {
				return store.DeviceGeneration{}, nil
			}
			return value, err
		}
		return store.DeviceGeneration{}, nil
	}
	if err := s.withAccountLock(ctx, accountID, func() error {
		var err error
		account, err = s.apsAccount(ctx, accountID)
		if err != nil {
			return err
		}
		identity, rawID, err = s.loadOrCreateDeviceSecrets(ctx, account)
		if err != nil {
			return err
		}
		device, err = s.repo.GetNativeDevice(ctx, accountID)
		if err != nil {
			return err
		}
		pushToken, err = s.apsPushToken(ctx, accountID, identity.APSTokenB64)
		if err != nil {
			return err
		}
		if len(pushToken) != 32 {
			return ErrAPSNotConfigured
		}
		generation, err = readGeneration()
		if err != nil {
			return err
		}
		proxy, err = s.accountProxy(account)
		return err
	}); err != nil {
		return TrustedDeviceCodeResult{}, err
	}
	client, err := s.accountSidecar(ctx, account, identity)
	if err != nil {
		return TrustedDeviceCodeResult{}, err
	}
	hwProfile := applenative.ResolveDeviceHardwareProfile(identity)
	code, err := s.reserveTrustedDeviceCode(ctx, accountID, func() (applenative.SidecarCodeResult, error) {
		return client.GenerateCode(ctx, rawID, identity.SerialNumber, pushToken, hwProfile)
	})
	if err != nil {
		return TrustedDeviceCodeResult{}, err
	}
	var result TrustedDeviceCodeResult
	err = s.withAccountLock(ctx, accountID, func() error {
		current, err := s.repo.GetAccount(ctx, accountID)
		if err != nil {
			return err
		}
		if !sameNativeAccount(account, current) {
			return store.ErrNativeAccountChanged
		}
		currentProxy, err := s.accountProxy(current)
		if err != nil {
			return err
		}
		if currentProxy.Endpoint != proxy.Endpoint || currentProxy.Upstream != proxy.Upstream {
			return store.ErrNativeAccountChanged
		}
		currentDevice, err := s.repo.GetNativeDevice(ctx, accountID)
		if err != nil {
			return err
		}
		if currentDevice.DeviceCiphertext != device.DeviceCiphertext {
			return store.ErrNativeAccountChanged
		}
		currentGeneration, err := readGeneration()
		if err != nil {
			return err
		}
		if currentGeneration != generation {
			return store.ErrNativeAccountChanged
		}
		currentToken, err := s.apsPushToken(ctx, accountID, identity.APSTokenB64)
		defer clear(currentToken)
		if err != nil {
			return err
		}
		if !bytes.Equal(currentToken, pushToken) {
			return store.ErrNativeAccountChanged
		}
		result = TrustedDeviceCodeResult{Code: code.Code, ExpiresIn: 60, DisplayHideAfterSeconds: 60, GeneratedAt: s.now()}
		return nil
	})
	return result, err
}
