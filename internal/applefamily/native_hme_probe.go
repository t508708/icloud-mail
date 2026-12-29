package applefamily

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
)

// ProbeNativeHMEChannels executes a strictly read-only, zero-persistence manual
// probe against candidate Apple native HME endpoints for one account.
// It never writes to the database, never triggers automatic recovery or risk
// mutations, and stops on the first 401/403/412/421/429 upstream response.
func (s *Service) ProbeNativeHMEChannels(ctx context.Context, accountID int64, opts applenative.HMEProbeOptions) (applenative.HMEProbeReport, error) {
	if s == nil || s.repo == nil || s.cipher == nil {
		return applenative.HMEProbeReport{}, ErrAuthRequired
	}
	if accountID < 1 {
		return applenative.HMEProbeReport{}, fmt.Errorf("无效账号 ID: %d", accountID)
	}

	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return applenative.HMEProbeReport{}, fmt.Errorf("读取账号失败: %w", err)
	}
	if !account.Enabled {
		return applenative.HMEProbeReport{}, fmt.Errorf("账号 #%d 已禁用，拒绝探针出站", accountID)
	}
	// Strictly honor global PanicStop and per-account risk freeze before any
	// outbound traffic without wiring persistence or mutating DB state.
	if s.AntiBanPolicy(ctx).PanicStop {
		return applenative.HMEProbeReport{}, ErrAntiBanPanicStop
	}
	if err := s.accountRiskPause(ctx, account.ID); err != nil {
		return applenative.HMEProbeReport{}, err
	}
	nativeSession, err := s.repo.GetNativeSession(ctx, accountID)
	if err != nil {
		return applenative.HMEProbeReport{}, fmt.Errorf("读取原生会话失败: %w", err)
	}
	if nativeSession.Status != "authenticated" || strings.TrimSpace(nativeSession.SessionCiphertext) == "" {
		return applenative.HMEProbeReport{}, fmt.Errorf("账号 #%d 原生会话未处于 authenticated 状态（status=%s）", accountID, nativeSession.Status)
	}

	loginID := accountAppleLoginID(account)
	secrets, err := s.cipher.DecryptNativeSession(accountID, nativeSession.SessionCiphertext, loginID)
	if err != nil {
		return applenative.HMEProbeReport{}, fmt.Errorf("解密原生会话失败: %w", err)
	}
	defer func() {
		if secrets.GSAAppSession != nil {
			secrets.GSAAppSession.Clear()
		}
		clear(secrets.GSTokens)
		clear(secrets.ServiceDataURLs)
	}()

	var (
		identity  domain.NativeDeviceSecrets
		pushToken []byte
		provider  string
	)
	if device, devErr := s.repo.GetNativeDevice(ctx, accountID); devErr == nil {
		provider = device.Provider
		if strings.TrimSpace(device.DeviceCiphertext) != "" {
			if dec, decErr := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, loginID); decErr == nil {
				identity = dec
				if strings.TrimSpace(identity.APSTokenB64) != "" {
					if rawToken, tokErr := base64.StdEncoding.DecodeString(identity.APSTokenB64); tokErr == nil && len(rawToken) == 32 {
						pushToken = rawToken
					}
				}
			}
		}
	} else if !errors.Is(devErr, sql.ErrNoRows) {
		return applenative.HMEProbeReport{}, fmt.Errorf("读取原生设备信息失败: %w", devErr)
	}
	defer clear(pushToken)

	transport, err := s.familyTransport(account)
	if err != nil {
		return applenative.HMEProbeReport{}, fmt.Errorf("初始化账号出口传输失败: %w", err)
	}
	appleRT := s.familyHTTPTransport(transport)

	// Zero-DB-write Anisette header resolver: never calls attachReprovisionPersistence
	// or writes any reprovision/risk state.
	headerFn := func(hctx context.Context) (map[string]string, error) {
		return s.probeAnisetteHeadersReadOnly(hctx, account, provider, identity, pushToken, appleRT)
	}

	if opts.Timeout <= 0 {
		opts.Timeout = s.cfg.NativeTimeout
		if opts.Timeout <= 0 {
			opts.Timeout = 20 * time.Second
		}
	}

	report, err := applenative.ProbeNativeHMEChannels(ctx, appleRT, headerFn, pushToken, secrets, opts)
	if err != nil {
		return applenative.HMEProbeReport{}, err
	}
	report.AccountID = accountID
	return report, nil
}

func (s *Service) probeAnisetteHeadersReadOnly(
	ctx context.Context,
	account domain.Account,
	provider string,
	identity domain.NativeDeviceSecrets,
	pushToken []byte,
	transport http.RoundTripper,
) (map[string]string, error) {
	useSidecar := provider == "sidecar_adi" || (provider == "" && s.sidecar != nil)
	if useSidecar {
		if s.sidecar == nil {
			return nil, applenative.ErrSidecarNotConfigured
		}
		if len(pushToken) != 32 || identity.IdentifierB64 == "" || identity.SerialNumber == "" {
			return nil, ErrAPSNotConfigured
		}
		rawID, err := base64.StdEncoding.DecodeString(identity.IdentifierB64)
		if err != nil || len(rawID) != 16 {
			return nil, ErrAuthRequired
		}
		defer clear(rawID)
		client, err := s.accountSidecar(ctx, account, identity)
		if err != nil {
			return nil, err
		}
		rawHeaders, err := client.GetHeaders(ctx, rawID, identity.SerialNumber, pushToken, applenative.ResolveDeviceHardwareProfile(identity))
		if err != nil {
			return nil, err
		}
		return s.accountDeviceHeaders(ctx, account.ID, identity, rawHeaders), nil
	}
	if s.headers == nil || len(s.cfg.AnisetteServers) == 0 {
		return nil, ErrAnisetteNotConfigured
	}
	anisetteCtx := WithAnisetteAccountID(ctx, account.ID)
	rawHeaders, err := s.headers.Headers(anisetteCtx, account.ID, identity, transport)
	if err != nil {
		return nil, err
	}
	return s.accountDeviceHeadersMode(ctx, account.ID, identity, rawHeaders, true), nil
}
