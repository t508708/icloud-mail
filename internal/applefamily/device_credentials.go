package applefamily

import (
	"context"
	"errors"
	"maps"
	"strings"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

// familyConnectionHeaderSource 每次调用均实时铸造新鲜的一次性 X-Apple-I-MD OTP，
// 绝不在连接内缓存或跨请求复放已生成的 OTP。
func (s *Service) familyConnectionHeaderSource(conn *familyConnection) func(context.Context) (map[string]string, error) {
	return func(callCtx context.Context) (map[string]string, error) {
		if s.headers == nil && s.sidecar == nil {
			return maps.Clone(conn.creds.AnisetteHeaders), nil
		}
		fresh, err := s.resolveAnisetteHeaders(callCtx, conn.account.ID, conn.device, conn.creds.APSToken, conn.transport)
		if err != nil {
			if errors.Is(err, ErrAnisetteNotConfigured) && len(conn.creds.AnisetteHeaders) > 0 {
				return maps.Clone(conn.creds.AnisetteHeaders), nil
			}
			return nil, err
		}
		regionCtx := callCtx
		if region := s.authoritativeRegionHint(callCtx, conn.account.ID, conn.secrets); region != "" {
			regionCtx = context.WithValue(callCtx, nativeRegionContextKey{}, region)
		}
		return s.accountDeviceHeaders(regionCtx, conn.account.ID, conn.device, fresh), nil
	}
}

func (s *Service) deviceGSAClient(conn *familyConnection) *applenative.GSAClient {
	client := applenative.NewGSAClient(s.familyHTTPTransport(conn.transport), s.cfg.NativeTimeout, s.familyConnectionHeaderSource(conn))
	client.RestoreCookies(conn.secrets.GSACookies)
	client.SetPushToken(conn.creds.APSToken)
	return client
}

func deviceIdentityToken(conn *familyConnection) string {
	if conn.secrets.DeviceIdentityToken != "" {
		return conn.secrets.DeviceIdentityToken
	}
	if session := conn.secrets.GSAAppSession; session != nil && session.IdentityToken != "" {
		return session.IdentityToken
	}
	return conn.secrets.GSTokens[applenative.TokenAppleIDAuth]
}

// withDeviceToken retries only an explicitly rejected device credential. It
// never starts login, sends a code, or invalidates independent iCloud tokens.
// The caller holds the account lock across renewal, retry and persistence.
func (s *Service) withDeviceToken(ctx context.Context, conn *familyConnection, client *applenative.GSAClient, service string, request func(string) error) error {
	return s.withDeviceTokenPolicy(ctx, conn, client, service, false, request)
}

// withDeviceTokenUnlocked performs device-token network calls outside the account
// lock and acquires the account lock only briefly when persisting a renewed token.
func (s *Service) withDeviceTokenUnlocked(ctx context.Context, conn *familyConnection, client *applenative.GSAClient, service string, request func(string) error) error {
	return s.withDeviceTokenPolicy(ctx, conn, client, service, true, request)
}

func canRefreshAppToken(secrets domain.NativeSessionSecrets) bool {
	return secrets.GSAAppSession != nil &&
		len(secrets.GSAAppSession.SessionKey) == 32 &&
		len(secrets.GSAAppSession.Ticket) > 0 &&
		secrets.GSAAppSession.IdentityToken != ""
}

func hasRefreshableHeartbeat(secrets domain.NativeSessionSecrets) bool {
	return strings.TrimSpace(secrets.GSTokens[applenative.TokenHeartbeat]) != "" || canRefreshAppToken(secrets)
}

func (s *Service) persistDeviceTokenUpdate(ctx context.Context, conn *familyConnection, client *applenative.GSAClient, service, renewed string, lockOnSave bool) error {
	nextSecrets := conn.secrets
	nextTokens := maps.Clone(conn.secrets.GSTokens)
	if nextTokens == nil {
		nextTokens = make(map[string]string)
	}
	nextTokens[service] = renewed
	nextSecrets.GSTokens = nextTokens
	if service == applenative.TokenAppleIDAuth {
		nextSecrets.DeviceIdentityToken = renewed
	}
	freshCookies := client.Cookies()
	nextSecrets.GSACookies = freshCookies
	nextSecrets.UpdatedAt = s.now()
	box, err := s.cipher.EncryptNativeSession(conn.account.ID, nextSecrets, accountAppleLoginID(conn.account))
	if err != nil {
		return err
	}
	row := conn.session
	row.AccountEmail = conn.account.Email
	row.SessionCiphertext = box
	savedSecrets := nextSecrets
	persist := func() error {
		expected := conn.session.SessionCiphertext
		loginID := accountAppleLoginID(conn.account)
		for attempt := 0; attempt < 3; attempt++ {
			casErr := s.saveNativeSessionCAS(ctx, expected, row, proxyRevision(conn.account))
			if casErr == nil {
				return nil
			}
			if !errors.Is(casErr, store.ErrNativeAccountChanged) || attempt == 2 {
				return casErr
			}
			latestRow, getErr := s.repo.GetNativeSession(ctx, conn.account.ID)
			if getErr != nil {
				return getErr
			}
			if latestRow.Status != "authenticated" || !strings.EqualFold(latestRow.AppleID, loginID) {
				return store.ErrNativeAccountChanged
			}
			latestSecrets, decErr := s.cipher.DecryptNativeSession(conn.account.ID, latestRow.SessionCiphertext, loginID)
			if decErr != nil {
				return store.ErrNativeAccountChanged
			}
			if conn.secrets.DSID != "" && latestSecrets.DSID != conn.secrets.DSID {
				clearDeviceTokenSecrets(&latestSecrets)
				return store.ErrNativeAccountChanged
			}
			if latestSecrets.GSTokens == nil {
				latestSecrets.GSTokens = make(map[string]string)
			}
			latestSecrets.GSTokens[service] = renewed
			if service == applenative.TokenAppleIDAuth {
				latestSecrets.DeviceIdentityToken = renewed
			}
			for _, mergeKey := range []string{applenative.TokenHeartbeat, applenative.TokenAppleIDAuth} {
				if latestSecrets.GSTokens[mergeKey] == "" && nextSecrets.GSTokens[mergeKey] != "" {
					latestSecrets.GSTokens[mergeKey] = nextSecrets.GSTokens[mergeKey]
				}
			}
			if len(latestSecrets.GSACookies) == 0 && len(freshCookies) > 0 {
				latestSecrets.GSACookies = freshCookies
			}
			latestSecrets.UpdatedAt = s.now()
			rebox, encErr := s.cipher.EncryptNativeSession(conn.account.ID, latestSecrets, loginID)
			if encErr != nil {
				clearDeviceTokenSecrets(&latestSecrets)
				return encErr
			}
			expected = latestRow.SessionCiphertext
			row = latestRow
			row.AccountEmail = conn.account.Email
			row.SessionCiphertext = rebox
			savedSecrets = latestSecrets
		}
		return store.ErrNativeAccountChanged
	}
	if lockOnSave {
		if err := s.withAccountLock(ctx, conn.account.ID, persist); err != nil {
			return err
		}
	} else if err := persist(); err != nil {
		return err
	}
	conn.session = row
	conn.secrets = savedSecrets
	return nil
}

// withHeartbeatTokenUnlocked 专用于 APS 审批与 Circle 响应的 TokenHeartbeat 发送与按需刷新：
//  1. 已有 TokenHeartbeat 先发一次；成功直返，非可刷新错直返原错；
//  2. 缺失或命中 shouldRefresh(err) 时先刷新并 CAS 持久化，再执行 beforeRetry 复核围栏/锁条件，
//     最后才调用 send(renewed) 并原样返回其结果，绝不因后置落库失败掩盖已成功的上游审批。
func (s *Service) withHeartbeatTokenUnlocked(
	ctx context.Context,
	conn *familyConnection,
	client *applenative.GSAClient,
	beforeRetry func() error,
	shouldRefresh func(error) bool,
	send func(token string) error,
) error {
	token := strings.TrimSpace(conn.secrets.GSTokens[applenative.TokenHeartbeat])
	var firstErr error
	if token != "" {
		err := send(token)
		if err == nil || shouldRefresh == nil || !shouldRefresh(err) {
			return err
		}
		firstErr = err
	}
	if err := ctx.Err(); err != nil {
		if firstErr != nil {
			return firstErr
		}
		return err
	}
	if !canRefreshAppToken(conn.secrets) {
		if firstErr != nil {
			return firstErr
		}
		return ErrAPSHeartbeat
	}
	renewed, err := client.RefreshAppToken(ctx, conn.secrets.ADSID, *conn.secrets.GSAAppSession, applenative.TokenHeartbeat)
	renewed = strings.TrimSpace(renewed)
	if err != nil || renewed == "" || renewed == token {
		if firstErr != nil {
			return firstErr
		}
		if err != nil {
			if errors.Is(err, applenative.ErrNativeSessionExpired) {
				return err
			}
			if errors.Is(err, applenative.ErrAppTokenMissing) || errors.Is(err, applenative.ErrInvalidCredentials) {
				return ErrAPSHeartbeat
			}
			return err
		}
		return ErrAPSHeartbeat
	}
	if err := s.persistDeviceTokenUpdate(ctx, conn, client, applenative.TokenHeartbeat, renewed, true); err != nil {
		return err
	}
	if beforeRetry != nil {
		if err := beforeRetry(); err != nil {
			return err
		}
	}
	return send(renewed)
}

func (s *Service) withDeviceTokenPolicy(ctx context.Context, conn *familyConnection, client *applenative.GSAClient, service string, lockOnSave bool, request func(string) error) error {
	token := conn.secrets.GSTokens[service]
	if service == applenative.TokenAppleIDAuth {
		token = deviceIdentityToken(conn)
	}
	if token != "" {
		err := request(token)
		if !errors.Is(err, applenative.ErrDeviceIdentityRequired) {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var renewed string
	var err error
	if canRefreshAppToken(conn.secrets) {
		renewed, err = client.RefreshAppToken(ctx, conn.secrets.ADSID, *conn.secrets.GSAAppSession, service)
		if err != nil {
			if errors.Is(err, applenative.ErrNativeSessionExpired) {
				return deviceIdentityRefreshError(err)
			}
			if errors.Is(err, applenative.ErrAppTokenMissing) || errors.Is(err, applenative.ErrInvalidCredentials) {
				if service == applenative.TokenAppleIDAuth {
					renewed = conn.secrets.GSTokens[service]
				}
				if renewed == "" || renewed == token {
					return deviceIdentityRefreshError(err)
				}
			} else {
				return err
			}
		}
	} else if service == applenative.TokenAppleIDAuth {
		// Older sessions may contain a distinct service token but no SRP master.
		renewed = conn.secrets.GSTokens[service]
		if renewed == token {
			renewed = ""
		}
	}
	if renewed == "" || renewed == token {
		return applenative.ErrDeviceIdentityRequired
	}
	if err := request(renewed); err != nil {
		return err
	}
	return s.persistDeviceTokenUpdate(ctx, conn, client, service, renewed, lockOnSave)
}

func clearDeviceTokenSecrets(s *domain.NativeSessionSecrets) {
	if s == nil {
		return
	}
	if s.GSAAppSession != nil {
		s.GSAAppSession.Clear()
	}
	clear(s.GSTokens)
	s.MMEAuthToken = ""
	s.DeviceIdentityToken = ""
}

func deviceIdentityRefreshError(err error) error {
	var diagnostic *applenative.GSAAuthError
	if errors.As(err, &diagnostic) && diagnostic != nil {
		copy := *diagnostic
		copy.Err = applenative.ErrDeviceIdentityRequired
		return &copy
	}
	return applenative.ErrDeviceIdentityRequired
}

func (s *Service) listDevicesForConnection(ctx context.Context, conn *familyConnection, client *applenative.GSAClient) ([]applenative.AccountDevice, error) {
	var result []applenative.AccountDevice
	err := s.withDeviceToken(ctx, conn, client, applenative.TokenAppleIDAuth, func(token string) error {
		var err error
		result, err = client.ListAccountDevices(ctx, conn.secrets.ADSID, token)
		return err
	})
	return result, err
}

func (s *Service) listDevicesForConnectionUnlocked(ctx context.Context, conn *familyConnection, client *applenative.GSAClient) ([]applenative.AccountDevice, error) {
	var result []applenative.AccountDevice
	err := s.withDeviceTokenUnlocked(ctx, conn, client, applenative.TokenAppleIDAuth, func(token string) error {
		var err error
		result, err = client.ListAccountDevices(ctx, conn.secrets.ADSID, token)
		return err
	})
	return result, err
}
