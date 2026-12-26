package mail

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-sasl"

	"icloud-api/internal/domain"
)

// NativeIMAPAttestation carries per-attempt Apple Anisette headers required by
// Apple's 6-part SASL ATOKEN client plugin (/usr/lib/sasl2/atoken.so).
type NativeIMAPAttestation struct {
	MachineID       string
	OneTimePassword string
	ClientInfo      string
}

// NativeIMAPAuth is resolved from the account's native Apple session.
type NativeIMAPAuth struct {
	AccountID, ProxyRevision                      int64
	AppleLoginID                                  string
	SessionIdentity                               string
	LocalCache                                    bool
	DSID, Username, MMEAuthToken, MailToken, Host string
	PrimaryEmail                                  string
	DeliveryEmails                                []string
	Port                                          int
	MachineID, OneTimePassword, ClientInfo        string
	Attest                                        func(context.Context) (NativeIMAPAttestation, error)
	selectedToken                                 string
}

type nativeSensitiveSet struct {
	mu    sync.Mutex
	items []NativeIMAPAuth
}

func newNativeSensitiveSet(initial ...NativeIMAPAuth) *nativeSensitiveSet {
	s := &nativeSensitiveSet{items: make([]NativeIMAPAuth, 0, len(initial)+2)}
	s.items = append(s.items, initial...)
	return s
}

func (s *nativeSensitiveSet) add(auth NativeIMAPAuth) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.items = append(s.items, auth)
	s.mu.Unlock()
}

func (s *nativeSensitiveSet) list() []NativeIMAPAuth {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	out := make([]NativeIMAPAuth, len(s.items))
	copy(out, s.items)
	s.mu.Unlock()
	return out
}

type NativeAuthProvider interface {
	ResolveNativeIMAPAuth(context.Context, int64, bool) (NativeIMAPAuth, error)
}

type NativeIMAPDenialRecorder interface {
	RecordNativeIMAPDenial(context.Context, int64, string) error
}

type nativeIMAPSessionKey struct{}

// NativeIMAPSessionIdentity identifies the login that actually tried ATOKEN.
func NativeIMAPSessionIdentity(ctx context.Context) string {
	identity, _ := ctx.Value(nativeIMAPSessionKey{}).(string)
	return identity
}

func (f *Fetcher) SetNativeAuthProvider(provider NativeAuthProvider) {
	f.nativeAuthProvider = provider
}

type nativeATokenClient struct {
	mechanism string
	payload   []byte
}

var _ sasl.Client = (*nativeATokenClient)(nil)

func (c *nativeATokenClient) Start() (string, []byte, error) {
	out := make([]byte, len(c.payload))
	copy(out, c.payload)
	return c.mechanism, out, nil
}

func nativeATokenPayload(dsid, token string, att NativeIMAPAttestation) ([]byte, error) {
	if strings.TrimSpace(dsid) == "" || token == "" ||
		strings.TrimSpace(att.MachineID) == "" ||
		strings.TrimSpace(att.OneTimePassword) == "" ||
		strings.TrimSpace(att.ClientInfo) == "" {
		return nil, fmt.Errorf("%w: incomplete native IMAP ATOKEN credentials or device attestation", ErrInvalidIMAPConfig)
	}
	for _, field := range []string{dsid, token, att.MachineID, att.OneTimePassword, att.ClientInfo} {
		if strings.ContainsAny(field, "\x00\r\n") {
			return nil, fmt.Errorf("%w: invalid control character in native IMAP ATOKEN field", ErrInvalidIMAPConfig)
		}
	}
	return []byte(dsid + "\x00" + dsid + "\x00" + token + "\x00" + att.MachineID + "\x00" + att.OneTimePassword + "\x00" + att.ClientInfo), nil
}

func nativeIMAPToken(auth NativeIMAPAuth) string {
	if auth.selectedToken != "" {
		return auth.selectedToken
	}
	if auth.MailToken != "" {
		return auth.MailToken
	}
	return auth.MMEAuthToken
}

func (c *nativeATokenClient) Next([]byte) ([]byte, error) {
	return nil, errors.New("unexpected native IMAP authentication challenge")
}

var errNativeAuthUnsupported = errors.New("native IMAP ATOKEN authentication is unsupported")

// IsNativeMailUnavailable distinguishes a rejected native credential from a
// temporary network failure. Only the former selects the managed mail gateway.
func IsNativeMailUnavailable(err error) bool {
	return errors.Is(err, domain.ErrNativeMailUnavailable) || errors.Is(err, errNativeAuthUnsupported) || nativeAuthenticationFailed(err)
}

var ErrNativeIMAPAccountChanged = errors.New("native IMAP account configuration changed")

const (
	nativeIMAPAttestMinTimeout = 25 * time.Second
	nativeIMAPSetupMinBudget   = 40 * time.Second
)

func nativeIMAPAttestTimeout(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		return nativeIMAPAttestMinTimeout
	}
	return max(timeout*3, nativeIMAPAttestMinTimeout)
}

func attestNativeIMAPAuth(ctx context.Context, timeout time.Duration, auth NativeIMAPAuth, sensitive *nativeSensitiveSet) (NativeIMAPAuth, error) {
	if auth.Attest == nil {
		return auth, nil
	}
	attestCtx, cancel := context.WithTimeout(ctx, nativeIMAPAttestTimeout(timeout))
	defer cancel()
	att, err := auth.Attest(attestCtx)
	if err != nil {
		if ctx.Err() != nil {
			return NativeIMAPAuth{}, ctx.Err()
		}
		return NativeIMAPAuth{}, redactNativeError(fmt.Errorf("resolve native IMAP device attestation: %w", err), auth)
	}
	auth.MachineID = att.MachineID
	auth.OneTimePassword = att.OneTimePassword
	auth.ClientInfo = att.ClientInfo
	auth.Attest = nil
	sensitive.add(auth)
	return auth, nil
}

type preparedNativeIMAPAuth struct {
	mechanism string
	payload   []byte
	auth      NativeIMAPAuth
}

func prepareNativeIMAPAuth(ctx context.Context, client *imapclient.Client, timeout time.Duration, auth NativeIMAPAuth, sensitive *nativeSensitiveSet) (preparedNativeIMAPAuth, error) {
	prepCtx := ctx
	cancelPrep := func() {}
	if timeout > 0 {
		prepCtx, cancelPrep = context.WithTimeout(ctx, timeout)
	}
	defer cancelPrep()

	closedByPrep := make(chan struct{})
	stopPrep := context.AfterFunc(prepCtx, func() {
		_ = client.Close()
		close(closedByPrep)
	})
	greetingErr := client.WaitGreeting()
	var (
		caps   imap.CapSet
		capErr error
	)
	if greetingErr == nil {
		caps = client.Caps()
		if len(caps) == 0 {
			caps, capErr = client.Capability().Wait()
		}
	}
	if !stopPrep() {
		<-closedByPrep
		if ctx.Err() != nil {
			return preparedNativeIMAPAuth{}, ctx.Err()
		}
		return preparedNativeIMAPAuth{}, redactNativeError(fmt.Errorf("prepare native IMAP capabilities: %w", prepCtx.Err()), auth)
	}
	if greetingErr != nil {
		if ctx.Err() != nil {
			return preparedNativeIMAPAuth{}, ctx.Err()
		}
		return preparedNativeIMAPAuth{}, redactNativeError(fmt.Errorf("read native IMAP greeting: %w", greetingErr), auth)
	}
	if capErr != nil || len(caps) == 0 {
		if ctx.Err() != nil {
			return preparedNativeIMAPAuth{}, ctx.Err()
		}
		if capErr == nil {
			capErr = errors.New("empty IMAP capability set")
		}
		return preparedNativeIMAPAuth{}, redactNativeError(fmt.Errorf("query native IMAP capabilities: %w", capErr), auth)
	}
	mechanism := "ATOKEN"
	if !caps.Has(imap.AuthCap(mechanism)) {
		if !caps.Has(imap.AuthCap("ATOKEN2")) {
			return preparedNativeIMAPAuth{}, errNativeAuthUnsupported
		}
		mechanism = "ATOKEN2"
	}
	if auth.Attest != nil {
		attested, err := attestNativeIMAPAuth(ctx, timeout, auth, sensitive)
		if err != nil {
			return preparedNativeIMAPAuth{}, err
		}
		auth = attested
	}
	payload, err := nativeATokenPayload(auth.DSID, nativeIMAPToken(auth), NativeIMAPAttestation{
		MachineID:       auth.MachineID,
		OneTimePassword: auth.OneTimePassword,
		ClientInfo:      auth.ClientInfo,
	})
	if err != nil {
		return preparedNativeIMAPAuth{}, redactNativeError(err, auth)
	}
	return preparedNativeIMAPAuth{mechanism: mechanism, payload: payload, auth: auth}, nil
}

func authenticatePreparedNativeIMAP(client *imapclient.Client, prepared preparedNativeIMAPAuth) error {
	if err := client.Authenticate(&nativeATokenClient{mechanism: prepared.mechanism, payload: prepared.payload}); err != nil {
		return redactNativeError(fmt.Errorf("authenticate native IMAP: %w", err), prepared.auth)
	}
	return nil
}

// Keep typed IMAP errors and sentinel matching without exposing raw unredacted
// credentials via errors.Unwrap.
type nativeRedactedError struct {
	cause          error
	text           string
	imapErr        *imap.Error
	netErr         *redactedNetError
	uidValidityErr *UIDValidityMismatchError
}

type redactedNetError struct {
	text      string
	timeout   bool
	temporary bool
}

func (e *redactedNetError) Error() string   { return e.text }
func (e *redactedNetError) Timeout() bool   { return e.timeout }
func (e *redactedNetError) Temporary() bool { return e.temporary }

func (e *nativeRedactedError) Error() string { return e.text }

func (e *nativeRedactedError) Is(target error) bool {
	if e == nil || e.cause == nil {
		return false
	}
	return errors.Is(e.cause, target)
}

func (e *nativeRedactedError) As(target any) bool {
	if e == nil {
		return false
	}
	switch dst := target.(type) {
	case **imap.Error:
		if e.imapErr != nil {
			copied := *e.imapErr
			*dst = &copied
			return true
		}
	case *net.Error:
		if e.netErr != nil {
			copied := *e.netErr
			*dst = &copied
			return true
		}
	case **UIDValidityMismatchError:
		if e.uidValidityErr != nil {
			copied := *e.uidValidityErr
			*dst = &copied
			return true
		}
	}
	return false
}

func redactSecretsInString(text string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	return text
}

func redactNativeError(err error, auths ...NativeIMAPAuth) error {
	if err == nil {
		return nil
	}
	var secrets []string
	for _, auth := range auths {
		for _, token := range []string{auth.MMEAuthToken, auth.MailToken} {
			if token == "" {
				continue
			}
			if auth.MachineID != "" && auth.OneTimePassword != "" && auth.ClientInfo != "" {
				full := []byte(auth.DSID + "\x00" + auth.DSID + "\x00" + token + "\x00" + auth.MachineID + "\x00" + auth.OneTimePassword + "\x00" + auth.ClientInfo)
				secrets = append(secrets, base64.StdEncoding.EncodeToString(full), string(full))
			}
			legacy := []byte(auth.DSID + "\x00" + auth.DSID + "\x00" + token)
			secrets = append(secrets, base64.StdEncoding.EncodeToString(legacy), string(legacy))
		}
		secrets = append(secrets,
			auth.MMEAuthToken,
			auth.MailToken,
			auth.OneTimePassword,
			auth.MachineID,
			auth.ClientInfo,
			auth.SessionIdentity,
			auth.DSID,
			auth.Username,
			auth.AppleLoginID,
			auth.PrimaryEmail,
		)
		secrets = append(secrets, auth.DeliveryEmails...)
	}
	text := redactSecretsInString(err.Error(), secrets)
	var redactedIMAP *imap.Error
	var rawIMAP *imap.Error
	if errors.As(err, &rawIMAP) && rawIMAP != nil {
		copied := *rawIMAP
		copied.Text = redactSecretsInString(copied.Text, secrets)
		redactedIMAP = &copied
	}
	var redactedNet *redactedNetError
	var rawNet net.Error
	if errors.As(err, &rawNet) && rawNet != nil {
		redactedNet = &redactedNetError{
			text:      text,
			timeout:   rawNet.Timeout(),
			temporary: rawNet.Temporary(),
		}
	}
	var redactedUIDValidity *UIDValidityMismatchError
	var rawUIDValidity *UIDValidityMismatchError
	if errors.As(err, &rawUIDValidity) && rawUIDValidity != nil {
		copied := *rawUIDValidity
		redactedUIDValidity = &copied
	}
	return &nativeRedactedError{
		cause:          err,
		text:           text,
		imapErr:        redactedIMAP,
		netErr:         redactedNet,
		uidValidityErr: redactedUIDValidity,
	}
}

// Try the other delegated token before refreshing the native session once.
func nextNativeIMAPAuth(ctx context.Context, settings fetchSettings) (fetchSettings, bool, error) {
	auth := *settings.nativeAuth
	if auth.selectedToken == "" && auth.MailToken != "" && auth.MMEAuthToken != "" && auth.MailToken != auth.MMEAuthToken {
		auth.selectedToken = auth.MMEAuthToken
		auth.MachineID, auth.OneTimePassword, auth.ClientInfo = "", "", ""
		if err := validateNativeAuth(auth); err != nil {
			return settings, false, err
		}
		*settings.nativeAuth = auth
		return settings, true, nil
	}
	if settings.nativeRefresh == nil || !auth.LocalCache {
		return settings, false, nil
	}
	fresh, err := settings.nativeRefresh(ctx)
	if err != nil {
		return settings, false, err
	}
	fresh.selectedToken = ""
	*settings.nativeAuth, settings.nativeRefresh = fresh, nil
	if sameNativeIMAPCredentials(auth, fresh) {
		return settings, false, nil
	}
	return settings, true, nil
}

func sameNativeIMAPCredentials(a, b NativeIMAPAuth) bool {
	return a.Host == b.Host && a.Port == b.Port && a.Username == b.Username && a.DSID == b.DSID &&
		a.MailToken == b.MailToken && a.MMEAuthToken == b.MMEAuthToken
}

func finishNativeIMAPDenial(ctx context.Context, settings fetchSettings, cause error) error {
	if ctx.Err() == nil && settings.nativeDeny != nil && (nativeAuthenticationFailed(cause) || errors.Is(cause, errNativeAuthUnsupported)) {
		if err := settings.nativeDeny(ctx); err != nil {
			return errors.Join(cause, err)
		}
	}
	return cause
}

func nativeAuthenticationFailed(err error) bool {
	var protocolErr *imap.Error
	if errors.As(err, &protocolErr) {
		if protocolErr.Code == imap.ResponseCodeAuthenticationFailed || protocolErr.Code == imap.ResponseCodeAuthorizationFailed {
			return true
		}
	}
	return err != nil && domain.IsIMAPAuthenticationFailure(err.Error())
}

func nativeAuthAccount(account domain.Account, auth NativeIMAPAuth) domain.Account {
	account.IMAPHost, account.IMAPPort, account.IMAPUsername = auth.Host, auth.Port, auth.Username
	if account.IMAPUsername == "" {
		account.IMAPUsername = auth.DSID
	}
	candidates := make([]string, 0, len(auth.DeliveryEmails)+2)
	candidates = append(candidates, auth.PrimaryEmail, auth.Username)
	candidates = append(candidates, auth.DeliveryEmails...)
	account.DirectDeliveryEmails = domain.MergeDirectDeliveryEmails(account.DirectDeliveryEmails, candidates...)
	return account
}

func validateNativeAuth(auth NativeIMAPAuth) error {
	if strings.TrimSpace(auth.DSID) == "" || nativeIMAPToken(auth) == "" || strings.ContainsAny(auth.DSID+nativeIMAPToken(auth), "\x00\r\n") {
		return fmt.Errorf("%w: incomplete native IMAP credentials", ErrInvalidIMAPConfig)
	}
	return nil
}

func validateNativeAuthAccount(account domain.Account, auth NativeIMAPAuth) error {
	var revision int64
	if account.Proxy != nil {
		revision = account.Proxy.Revision
	}
	if auth.AccountID != account.ID || domain.NormalizeEmail(auth.AppleLoginID) != account.LoginID() || auth.ProxyRevision != revision {
		return ErrNativeIMAPAccountChanged
	}
	return validateNativeAuth(auth)
}

func (f *Fetcher) resolveIMAPSettings(ctx context.Context, account domain.Account, password string, settings fetchSettings) (domain.Account, fetchSettings, error) {
	if err := validateIMAPAccount(account, password); err != nil {
		f.EvictAccountConnection(account.ID)
		return account, settings, err
	}
	var err error
	settings, err = f.accountSettings(account, settings)
	if err != nil || domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative {
		return account, settings, err
	}
	if f == nil || f.nativeAuthProvider == nil {
		return account, settings, errors.New("native IMAP auth provider is unavailable")
	}
	auth, err := f.nativeAuthProvider.ResolveNativeIMAPAuth(ctx, account.ID, false)
	if err != nil {
		if errors.Is(err, domain.ErrNativeAuthRequired) {
			f.EvictAccountConnection(account.ID)
		}
		return account, settings, redactNativeError(fmt.Errorf("resolve native IMAP credentials: %w", err), auth)
	}
	if err := validateNativeAuthAccount(account, auth); err != nil {
		f.EvictAccountConnection(account.ID)
		return account, settings, err
	}
	settings.nativeAuth = &auth
	if recorder, ok := f.nativeAuthProvider.(NativeIMAPDenialRecorder); ok {
		settings.nativeDeny = func(ctx context.Context) error {
			return recorder.RecordNativeIMAPDenial(ctx, account.ID, settings.nativeAuth.SessionIdentity)
		}
	}
	sensitive := newNativeSensitiveSet(auth)
	settings.nativeSensitive = sensitive
	settings.nativeRefresh = func(ctx context.Context) (NativeIMAPAuth, error) {
		ctx = context.WithValue(ctx, nativeIMAPSessionKey{}, settings.nativeAuth.SessionIdentity)
		fresh, err := f.nativeAuthProvider.ResolveNativeIMAPAuth(ctx, account.ID, true)
		sensitive.add(fresh)
		if err != nil {
			return fresh, redactNativeError(fmt.Errorf("refresh native IMAP credentials: %w", err), sensitive.list()...)
		}
		return fresh, validateNativeAuthAccount(account, fresh)
	}
	return nativeAuthAccount(account, auth), settings, nil
}
