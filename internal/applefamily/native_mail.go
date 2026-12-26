package applefamily

import (
	"context"
	"maps"
	"strings"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	mailfetch "icloud-api/internal/mail"
)

// Load capability flags before resolving Anisette or contacting Apple.
func (s *Service) nativeCapabilitySession(ctx context.Context, id int64) (*familyConnection, error) {
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return nil, err
	}
	if !sameNativeAccount(account, account) {
		return nil, ErrAccountUnavailable
	}
	row, err := s.repo.GetNativeSession(ctx, id)
	if readinessMissing(err) {
		return nil, ErrAuthRequired
	}
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(row.AppleID, accountAppleLoginID(account)) || s.cipher == nil {
		return nil, ErrAuthRequired
	}
	if row.Status == "expired" {
		return nil, applenative.ErrNativeSessionExpired
	}
	if row.Status != "authenticated" {
		return nil, ErrAuthRequired
	}
	secrets, err := s.cipher.DecryptNativeSession(id, row.SessionCiphertext, accountAppleLoginID(account))
	if err != nil || !strings.EqualFold(secrets.AppleID, row.AppleID) {
		return nil, ErrAuthRequired
	}
	return &familyConnection{account: account, session: row, secrets: secrets}, nil
}

func clearNativeCapabilitySession(conn *familyConnection) {
	if conn.secrets.GSAAppSession != nil {
		conn.secrets.GSAAppSession.Clear()
	}
	clear(conn.secrets.GSTokens)
	clear(conn.secrets.ServiceDataURLs)
	conn.secrets = domain.NativeSessionSecrets{}
}

func nativeIMAPSessionIdentity(conn *familyConnection) string {
	return domain.NativeMailCredentialDigest(accountAppleLoginID(conn.account), conn.secrets)
}

func (s *Service) ResolveNativeIMAPAuth(ctx context.Context, accountID int64, refresh bool) (auth mailfetch.NativeIMAPAuth, err error) {
	local, localErr := s.nativeCapabilitySession(ctx, accountID)
	if localErr == nil {
		defer clearNativeCapabilitySession(local)
		digest := nativeIMAPSessionIdentity(local)
		if local.secrets.ServiceDataURLs[domain.NativeIMAPDeniedDigestKey] == digest {
			return auth, domain.ErrNativeMailUnavailable
		}
		if !refresh {
			if config, ok := applenative.CachedMailConfig(local.secrets, local.account.Email); ok {
				return s.nativeMailAuth(local, config, true), nil
			}
		}
	}
	err = s.WithNativeSessionRecovery(ctx, accountID, func() error {
		local, err := s.nativeCapabilitySession(ctx, accountID)
		if err != nil {
			return err
		}
		defer clearNativeCapabilitySession(local)
		if local.secrets.ServiceDataURLs[domain.NativeIMAPDeniedDigestKey] == nativeIMAPSessionIdentity(local) {
			return domain.ErrNativeMailUnavailable
		}
		if refresh {
			if attempted := mailfetch.NativeIMAPSessionIdentity(ctx); attempted != "" && attempted != nativeIMAPSessionIdentity(local) {
				return mailfetch.ErrNativeIMAPAccountChanged
			}
		}
		ctx = withEgressObservation(ctx)
		ctx, finish, err := s.guardAccountReadOnlyEgress(ctx, accountID)
		if err != nil {
			return err
		}
		var upstreamErr error
		defer func() { finish(upstreamErr) }()
		conn, err := s.openFamily(ctx, accountID)
		if err != nil {
			upstreamErr = err
			return err
		}
		defer conn.close()
		resolve := func() error {
			client := applenative.NewMailClient(s.familyHTTPTransport(conn.transport), s.cfg.NativeTimeout, conn.secrets, conn.creds.AnisetteHeaders)
			client.FallbackEmail = conn.account.Email
			defer client.Close()
			var config applenative.MailConfig
			var err error
			if refresh || conn.secrets.ServiceDataURLs["nativeIMAPATokenUnavailable"] == "1" {
				config, err = client.RefreshConfig(ctx)
			} else {
				config, err = client.FetchConfig(ctx)
			}
			if err != nil {
				return err
			}
			urls := client.ServiceDataURLs()
			return s.withAccountLock(ctx, accountID, func() error {
				if err := s.checkNativeConnectionSource(ctx, conn); err != nil {
					return err
				}
				if !maps.Equal(urls, conn.secrets.ServiceDataURLs) {
					conn.secrets.ServiceDataURLs = maps.Clone(urls)
					if err := s.persistNativeConnection(ctx, conn); err != nil {
						return err
					}
				}
				auth = s.nativeMailAuth(conn, config, false)
				return nil
			})
		}
		upstreamErr = resolve()
		return upstreamErr
	})
	return auth, err
}

func (s *Service) nativeMailAuth(conn *familyConnection, config applenative.MailConfig, local bool) mailfetch.NativeIMAPAuth {
	accountID := conn.account.ID
	loginID := accountAppleLoginID(conn.account)
	revision := proxyRevision(conn.account)
	return mailfetch.NativeIMAPAuth{
		AccountID: accountID, AppleLoginID: loginID, ProxyRevision: revision,
		DSID: config.DSID, Host: config.Host, Port: config.Port, Username: config.Username,
		PrimaryEmail: config.PrimaryEmail, DeliveryEmails: append([]string(nil), config.DeliveryEmails...),
		MMEAuthToken: config.MMEAuthToken, MailToken: config.MailToken,
		SessionIdentity: nativeIMAPSessionIdentity(conn), LocalCache: local,
		Attest: func(ctx context.Context) (mailfetch.NativeIMAPAttestation, error) {
			return s.ResolveNativeIMAPAttestation(ctx, accountID, loginID, revision)
		},
	}
}

// ResolveNativeIMAPAttestation mints a fresh per-attempt Anisette OTP (X-Apple-I-MD),
// MachineID (X-Apple-I-MD-M), and ClientInfo for Apple's 6-part SASL ATOKEN handshake.
func (s *Service) ResolveNativeIMAPAttestation(ctx context.Context, accountID int64, expectedLoginID string, expectedProxyRevision int64) (mailfetch.NativeIMAPAttestation, error) {
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return mailfetch.NativeIMAPAttestation{}, err
	}
	if !sameNativeAccount(account, account) {
		return mailfetch.NativeIMAPAttestation{}, ErrAccountUnavailable
	}
	if (expectedLoginID != "" && !strings.EqualFold(accountAppleLoginID(account), expectedLoginID)) || proxyRevision(account) != expectedProxyRevision {
		return mailfetch.NativeIMAPAttestation{}, mailfetch.ErrNativeIMAPAccountChanged
	}
	if !s.nativeProviderConfigured() || (s.headers == nil && s.sidecar == nil) {
		return mailfetch.NativeIMAPAttestation{}, ErrAnisetteNotConfigured
	}
	if s.cipher == nil {
		return mailfetch.NativeIMAPAttestation{}, ErrAuthRequired
	}
	device, err := s.repo.GetNativeDevice(ctx, accountID)
	if readinessMissing(err) {
		return mailfetch.NativeIMAPAttestation{}, ErrAuthRequired
	}
	if err != nil {
		return mailfetch.NativeIMAPAttestation{}, err
	}
	identity, err := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(account))
	if err != nil {
		return mailfetch.NativeIMAPAttestation{}, ErrAuthRequired
	}
	if _, err := deviceIdentifier(identity.IdentifierB64); err != nil {
		return mailfetch.NativeIMAPAttestation{}, err
	}
	transport, err := s.familyTransport(account)
	if err != nil {
		return mailfetch.NativeIMAPAttestation{}, err
	}
	if !s.isPooledFamilyTransport(transport) {
		defer transport.CloseIdleConnections()
	}
	pushToken, err := s.apsPushToken(ctx, accountID, identity.APSTokenB64)
	if err != nil {
		return mailfetch.NativeIMAPAttestation{}, err
	}
	defer clear(pushToken)
	headers, err := s.resolveAnisetteHeaders(ctx, accountID, identity, pushToken, transport)
	if err != nil {
		return mailfetch.NativeIMAPAttestation{}, err
	}
	mdm, md, ci := applenative.ExtractMailAttestation(identity, headers)
	return mailfetch.NativeIMAPAttestation{
		MachineID:       mdm,
		OneTimePassword: md,
		ClientInfo:      ci,
	}, nil
}

// A late rejection may only annotate the credentials that actually tried IMAP.
func (s *Service) RecordNativeIMAPDenial(ctx context.Context, accountID int64, digest string) error {
	return s.withAccountLock(ctx, accountID, func() error {
		conn, err := s.nativeCapabilitySession(ctx, accountID)
		if err != nil {
			return err
		}
		defer clearNativeCapabilitySession(conn)
		if digest == "" || digest != nativeIMAPSessionIdentity(conn) {
			return nil
		}
		if conn.secrets.ServiceDataURLs[domain.NativeIMAPDeniedDigestKey] == digest {
			return nil
		}
		if conn.secrets.ServiceDataURLs == nil {
			conn.secrets.ServiceDataURLs = make(map[string]string)
		}
		conn.secrets.ServiceDataURLs[domain.NativeIMAPDeniedDigestKey] = digest
		return s.persistNativeConnection(ctx, conn)
	})
}

var _ mailfetch.NativeAuthProvider = (*Service)(nil)
var _ mailfetch.NativeIMAPDenialRecorder = (*Service)(nil)
