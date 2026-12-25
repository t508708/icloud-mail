package hmesync

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"time"

	"icloud-api/internal/autologincode"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type automaticLoginRepository interface {
	GetAccountAutoLoginConfig(context.Context, int64) (domain.AccountAutoLoginConfig, error)
	ListEnabledAccountAutoLoginConfigs(context.Context) ([]domain.AccountAutoLoginConfig, error)
	GetAccountAutoLoginState(context.Context, int64, string) (domain.AccountAutoLoginState, error)
	SaveAccountAutoLoginState(context.Context, domain.AccountAutoLoginState) error
}

type automaticLoginCipher interface {
	DecryptAccountAutoLogin(string, string) (secure.AccountAutoLoginCredentials, error)
}

type automaticLoginCipherV2 interface {
	DecryptAccountAutoLoginV2(int64, string, string) (secure.AccountAutoLoginCredentials, error)
}

type automaticLoginEncryptor interface {
	EncryptAccountAutoLogin(string, secure.AccountAutoLoginCredentials) (string, error)
}

type automaticLoginEncryptorV2 interface {
	EncryptAccountAutoLoginV2(int64, string, secure.AccountAutoLoginCredentials) (string, error)
}

func (s *Service) hasAutomaticLoginCipher() bool {
	if _, ok := s.cipher.(automaticLoginCipherV2); ok {
		return true
	}
	_, ok := s.cipher.(automaticLoginCipher)
	return ok
}

func (s *Service) decryptAccountAutoLogin(account domain.Account, ciphertext string) (secure.AccountAutoLoginCredentials, error) {
	if v2, ok := s.cipher.(automaticLoginCipherV2); ok && account.ID > 0 {
		return v2.DecryptAccountAutoLoginV2(account.ID, account.LoginID(), ciphertext)
	}
	if v1, ok := s.cipher.(automaticLoginCipher); ok {
		return v1.DecryptAccountAutoLogin(account.LoginID(), ciphertext)
	}
	return secure.AccountAutoLoginCredentials{}, errors.New("automatic login cipher unavailable")
}

func (s *Service) encryptAccountAutoLogin(account domain.Account, credentials secure.AccountAutoLoginCredentials) (string, error) {
	if v2, ok := s.cipher.(automaticLoginEncryptorV2); ok && account.ID > 0 {
		return v2.EncryptAccountAutoLoginV2(account.ID, account.LoginID(), credentials)
	}
	if v1, ok := s.cipher.(automaticLoginEncryptor); ok {
		return v1.EncryptAccountAutoLogin(account.LoginID(), credentials)
	}
	return "", errors.New("automatic login encryptor unavailable")
}

type AutomaticLoginCodeFetcher interface {
	Fetch(context.Context, string) (autologincode.Result, error)
}

func WithAutomaticLoginCodeFetcher(fetcher AutomaticLoginCodeFetcher) Option {
	return func(s *Service) { s.autoLoginCodeFetcher = fetcher }
}

// WithAutoLoginSettingsLock serializes credential changes with password/code
// submission. Waiting for a provider's new code never holds this lock.
func (s *Service) WithAutoLoginSettingsLock(ctx context.Context, id int64, update func() error) error {
	release, err := s.acquireOperation(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	return update()
}

func (s *Service) automaticLoginDue(ctx context.Context, config domain.AccountAutoLoginConfig) bool {
	for _, channel := range []string{"apple_account", "icloud_web"} {
		if s.automaticChannelDue(ctx, config, channel) {
			return true
		}
	}
	return false
}

func (s *Service) automaticChannelDue(ctx context.Context, config domain.AccountAutoLoginConfig, channel string) bool {
	if !config.Enabled {
		return false
	}
	account, accountErr := s.repo.GetAccount(ctx, config.AccountID)
	if accountErr != nil {
		return false
	}
	if enabled, err := s.automaticWebChannelEnabled(ctx, account, config, channel); err != nil || !enabled {
		return false
	}
	info, err := s.automaticChannelSession(ctx, config.AccountID, channel)
	if err != nil && Code(err) != CodeAccountSessionExpired {
		return false
	}
	if err == nil && info.Status == StatusAuthenticated {
		next := s.nextAutomaticLoginWake(ctx, config, channel, info)
		return !next.IsZero() && !next.After(s.now())
	}
	state, err := s.repo.(automaticLoginRepository).GetAccountAutoLoginState(ctx, config.AccountID, channel)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false
	}
	if dormant, checkErr := s.automaticLoginDormant(ctx, account, config, channel, state, nil); checkErr != nil || dormant {
		return false
	}
	return errors.Is(err, store.ErrNotFound) || state.ConfigRevision == config.Revision && state.Status != "needs_action" &&
		(state.NextAttemptAt == nil || !state.NextAttemptAt.After(s.now()))
}

func automaticLoginDelay(failures int) time.Duration {
	delay := min(5*time.Minute*time.Duration(1<<min(max(failures-1, 0), 3)), 30*time.Minute)
	var random [2]byte
	if _, err := rand.Read(random[:]); err == nil {
		delay += time.Duration(binary.BigEndian.Uint16(random[:])%61) * time.Second
	}
	return delay
}

// automaticLoginTransientDelay bounds cooldowns for transient upstream 5xx or
// network transport glitches so a single 502/timeout does not lock an account
// out for 5-30 minutes, while still backing off smoothly on repeated failures.
func automaticLoginTransientDelay(failures int) time.Duration {
	steps := [...]time.Duration{
		30 * time.Second,
		90 * time.Second,
		3 * time.Minute,
		10 * time.Minute,
	}
	idx := min(max(failures-1, 0), len(steps)-1)
	delay := steps[idx]
	var random [2]byte
	if _, err := rand.Read(random[:]); err == nil {
		delay += time.Duration(binary.BigEndian.Uint16(random[:])%16) * time.Second
	}
	return delay
}

func (s *Service) waitAutomaticLogin(ctx context.Context, delay time.Duration) error {
	if s.autoLoginWait != nil {
		return s.autoLoginWait(ctx, delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
