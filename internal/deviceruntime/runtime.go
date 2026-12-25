package deviceruntime

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/applog"
	"icloud-api/internal/config"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/httpserver"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func webChallengeVerification(info *hmesync.WebVerificationInfo) applefamily.NativeAuthResult {
	result := applefamily.NativeAuthResult{
		TrustedDeviceNames: []string{},
		TrustedPhones:      []applenative.TrustedPhone{},
	}
	if info == nil {
		return result
	}
	result.Method, result.RequestAfter = info.Method, info.RequestAfter
	result.VerificationOwner, result.LocalCodeEligible = info.VerificationOwner, info.LocalCodeEligible
	result.TrustedDeviceCount, result.NoTrustedDevices = info.TrustedDeviceCount, info.NoTrustedDevices
	result.TrustedDeviceNames = append(result.TrustedDeviceNames, info.TrustedDeviceNames...)
	if info.SelectedPhoneID != 0 {
		selected := int(info.SelectedPhoneID)
		result.SelectedPhoneID = &selected
	}
	for _, phone := range info.TrustedPhones {
		result.TrustedPhones = append(result.TrustedPhones, applenative.TrustedPhone{
			ID: int(phone.ID), Label: phone.Label, Number: phone.Number, LastTwoDigits: phone.LastTwoDigits,
		})
	}
	return result
}

func WebChallengeAuthResult(result hmesync.AuthResult) applefamily.NativeAuthResult {
	out := webChallengeVerification(result.Verification)
	out.Status = result.Status
	out.ChallengeID = result.ChallengeID
	return out
}

func PublicWebChallengeResult(result any) any {
	if auth, ok := result.(hmesync.AuthResult); ok {
		return WebChallengeAuthResult(auth)
	}
	return result
}

var (
	webChallengeAuthResult      = WebChallengeAuthResult
	publicWebChallengeResult    = PublicWebChallengeResult
	configureDeviceFirst        = ConfigureDeviceFirst
	verifyRuntimeStartupContext = store.VerifyStartupContextWithKeyRing
)

// Run 独立持有设备连接、原生认证、Web 认证和会话续期。
func Run(cfg config.Config) error {
	if cfg.DeviceRuntimeMode != "worker" {
		return errors.New("独立设备进程需要 ICLOUD_API_DEVICE_RUNTIME_MODE=worker")
	}
	if len(strings.TrimSpace(cfg.DeviceRuntimeToken)) < 32 {
		return errors.New("设备运行进程需要至少 32 字符的内部令牌")
	}
	logger := slog.New(applog.WrapRedactingHandler(slog.NewJSONHandler(os.Stdout, nil)))
	if _, permErr := config.EnforceSecretFilePermissions(cfg, true, logger); permErr != nil {
		return fmt.Errorf("密钥文件权限校验失败: %w", permErr)
	}
	config.LogSecurityConfigWarnings(cfg, logger)
	key, err := loadExistingKeyOrRetiredRing(cfg)
	if err != nil {
		return err
	}
	defer clear(key)
	cipher, err := secure.LoadKeyRingCipher(key, cfg.MasterKeyRing, cfg.MasterKeyRingFile, cfg.ActiveKeyID)
	if err != nil {
		return err
	}
	startup, cancelStartup := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelStartup()
	if err := verifyAndConfigureRuntimeCipher(startup, cfg, key, cipher); err != nil {
		return err
	}
	db, err := store.OpenContextWithMaxConns(startup, cfg.DatabaseURL, cfg.DBMaxOpenConns)
	if err != nil {
		return fmt.Errorf("打开数据库: %w", err)
	}
	defer db.Close()
	db.ConfigureRowCipher(cipher)
	adminPath, err := loadExistingAdminPath(cfg)
	if err != nil {
		return err
	}
	cfg.AdminPath = adminPath
	service := applefamily.New(db, cipher, cfg, applefamily.NewRemoteAnisetteHeaders(cfg.AnisetteServers, cfg.NativeTimeout))
	defer service.Close()
	appleClient, err := apple.NewClient(apple.Config{})
	if err != nil {
		return err
	}
	locker := &accountLocker{entries: make(map[int64]*lockEntry)}
	hme, err := hmesync.New(db, cipher, appleClient, locker, hmesync.WithTrustedDeviceCodeContext(apple.WithTrustedDeviceVerification))
	if err != nil {
		return err
	}
	ConfigureDeviceFirst(hme, service)
	web, err := httpserver.New(db, cipher, cfg, logger, func(int64) error { return nil })
	if err != nil {
		return err
	}
	web.SetAppleFamilyService(service)
	web.SetHMESyncService(hme)
	web.SetAccountLocker(locker.WithAccountLock)
	router, err := web.Router()
	if err != nil {
		return err
	}
	handler, err := service.RuntimeControlHandler(cfg.DeviceRuntimeToken, adminPath, router,
		func(ctx context.Context, id int64) error {
			if err := hme.EvictRuntimeAccount(ctx, id); err != nil {
				return err
			}
			hme.NotifyAutomaticLogin(id)
			return nil
		})
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", cfg.DeviceRuntimeAddr)
	if err != nil {
		return fmt.Errorf("监听设备运行接口: %w", err)
	}
	defer listener.Close()
	runtimeCtx, cancelRuntime := context.WithCancel(context.Background())
	defer cancelRuntime()
	if err := service.StartRuntime(runtimeCtx); err != nil {
		return err
	}
	var background sync.WaitGroup
	background.Add(2)
	go func() { defer background.Done(); hme.RunAccountSessionRenewal(runtimeCtx, logger) }()
	go func() { defer background.Done(); hme.RunAutomaticLogin(runtimeCtx, logger) }()
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 3 * time.Minute, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	signals, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	logger.Info("Apple 设备运行进程已启动")
	select {
	case <-signals.Done():
	case err = <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	}
	// 先停止接收操作，再让设备连接完成交接。
	shutdown, cancelShutdown := context.WithTimeout(context.Background(), 30*time.Second)
	shutdownErr := server.Shutdown(shutdown)
	cancelShutdown()
	if shutdownErr != nil {
		_ = server.Close()
	}
	cancelRuntime()
	service.Close()
	background.Wait()
	return errors.Join(err, shutdownErr)
}

// ConfigureDeviceFirst 连接本地受信任设备验证码协调器、转发后端与网页挑战处理器。
func ConfigureDeviceFirst(hme *hmesync.Service, family *applefamily.Service) {
	hme.SetNativeHMEBackend(family)
	family.SetForwardingBackend(hme)
	family.SetAutomaticLoginNotifier(hme.NotifyAutomaticLogin)
	hme.SetLocalCodeCoordinator(hmesync.LocalCodeCoordinatorAdapter{
		LocalDeviceStatusFunc: func(ctx context.Context, id int64) (hmesync.LocalDeviceStatus, error) {
			status, err := family.GetLocalDeviceStatus(ctx, id)
			return hmesync.LocalDeviceStatus{OnboardingCompleted: status.OnboardingCompleted, ActiveGeneration: status.ActiveGeneration,
				LocalCodeEligible: status.LocalCodeEligible, NativeSessionStatus: status.NativeSessionStatus, ReasonCode: status.ReasonCode}, err
		},
		LocalDeviceReadyFunc:    family.LocalDeviceReady,
		WithCodePermitFunc:      family.WithCodePermit,
		WaitLocalCodeFunc:       family.WaitLocalCode,
		ResolveChallengeFunc:    family.ResolveSystemChallenge,
		RecordSubmittedCodeFunc: family.RecordSubmittedCode,
		BeginSignInWindowFunc:   family.BeginLocalSignInWindow,
		UpdateChallengeVerificationFunc: func(ctx context.Context, id string, adminID int64, info *hmesync.WebVerificationInfo) error {
			return family.UpdateChallengeVerification(ctx, id, adminID, webChallengeVerification(info))
		},
		RegisterChallengeFunc: func(ctx context.Context, input hmesync.LocalCodeChallenge) (hmesync.LocalCodeBinding, error) {
			aps, err := family.GetAPSStatus(ctx, input.AccountID, input.AdminID)
			if err != nil {
				return hmesync.LocalCodeBinding{}, err
			}
			if aps.Enabled {
				if err := family.PrepareRuntimeAccount(ctx, input.AccountID); err != nil {
					return hmesync.LocalCodeBinding{}, err
				}
			}
			var binding hmesync.LocalCodeBinding
			err = family.WithCodePermit(ctx, input.AccountID, func(ctx context.Context) error {
				row, err := family.RegisterSystemChallenge(ctx, input.ChallengeID, input.AccountID, input.AdminID, input.Purpose, input.Channel, input.ExpiresAt)
				if err != nil {
					return err
				}
				family.BindChallengeHandler(row.ChallengeID, input.ExpiresAt, func(ctx context.Context) error {
					if input.Validate == nil {
						return applefamily.ErrChallengeExpired
					}
					err := input.Validate(ctx)
					if errors.Is(err, hmesync.ErrFlowExpired) || errors.Is(err, hmesync.ErrAccountChanged) {
						return applefamily.ErrChallengeExpired
					}
					return err
				})
				binding = hmesync.LocalCodeBinding{ChallengeID: row.ChallengeID, SessionRev: row.SessionRevision, OwnerEpoch: row.OwnerEpoch}
				return nil
			})
			return binding, err
		},
	})
	family.SetWebChallengeCodeRequester(func(ctx context.Context, adminID, accountID int64, purpose, id, method string, phoneID int) (any, error) {
		if method == "trusted_device" {
			method = "device"
		}
		if purpose == hmesync.LocalCodePurposeAccountWeb {
			result, err := hme.RequestAccountAuthCode(ctx, adminID, accountID, id, method, int64(phoneID))
			return webChallengeAuthResult(result), err
		}
		if purpose == hmesync.LocalCodePurposeICloudWeb {
			result, err := hme.RequestAuthCode(ctx, adminID, accountID, id, method, int64(phoneID))
			return webChallengeAuthResult(result), err
		}
		return nil, applefamily.ErrChallengeExpired
	})
	family.SetWebChallengeSubmitter(func(ctx context.Context, adminID, accountID int64, purpose, id, code, method string, phoneID int) (any, error) {
		if method == "trusted_device" {
			method = "device"
		}
		if purpose == "account_web" {
			result, err := hme.VerifyAccountAuthWithMethod(ctx, adminID, accountID, id, code, method, int64(phoneID))
			if err != nil {
				return nil, err
			}
			resumed, err := family.ResumeReachableAfterAuth(ctx, accountID, adminID, id, result)
			return publicWebChallengeResult(resumed), err
		}
		if purpose != hmesync.LocalCodePurposeICloudWeb {
			return nil, applefamily.ErrChallengeExpired
		}
		result, err := hme.VerifyAuthWithMethod(ctx, adminID, accountID, id, code, method, int64(phoneID))
		return webChallengeAuthResult(result), err
	})
}

type lockEntry struct {
	token chan struct{}
	users int
}

type accountLocker struct {
	mu      sync.Mutex
	entries map[int64]*lockEntry
}

func (l *accountLocker) WithAccountLock(ctx context.Context, id int64, operation func() error) error {
	l.mu.Lock()
	entry := l.entries[id]
	if entry == nil {
		entry = &lockEntry{token: make(chan struct{}, 1)}
		entry.token <- struct{}{}
		l.entries[id] = entry
	}
	entry.users++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		entry.users--
		if entry.users == 0 {
			delete(l.entries, id)
		}
		l.mu.Unlock()
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-entry.token:
	}
	defer func() { entry.token <- struct{}{} }()
	if err := ctx.Err(); err != nil {
		return err
	}
	return operation()
}

func hasConfiguredKeyRing(cfg config.Config) bool {
	return strings.TrimSpace(cfg.MasterKeyRing) != "" || strings.TrimSpace(cfg.MasterKeyRingFile) != ""
}

func loadExistingKeyOrRetiredRing(cfg config.Config) ([]byte, error) {
	if strings.TrimSpace(os.Getenv("ICLOUD_API_MASTER_KEY")) == "" {
		activeID := strings.TrimSpace(cfg.ActiveKeyID)
		if hasConfiguredKeyRing(cfg) && activeID != "" && activeID != secure.PrimaryKeyID {
			masterKeyPath := strings.TrimSpace(cfg.MasterKeyFile)
			if masterKeyPath == "" {
				return nil, nil
			}
			if _, statErr := os.Stat(masterKeyPath); errors.Is(statErr, os.ErrNotExist) {
				return nil, nil
			}
		}
	}
	return loadExistingKey(cfg.MasterKeyFile)
}

func verifyAndConfigureRuntimeCipher(
	ctx context.Context,
	cfg config.Config,
	key []byte,
	cipher *secure.Cipher,
) error {
	cipher.SetV2WriteEnabled(cfg.EnableV2CryptoWrites)
	cipher.SetRejectUnkeyedTokens(cfg.RejectUnkeyedTokens || len(key) == 0)

	var keyOrNil []byte
	if len(key) > 0 {
		keyOrNil = append([]byte(nil), key...)
	}
	inspection, err := verifyRuntimeStartupContext(ctx, cfg.DatabaseURL, keyOrNil, cipher)
	if err != nil {
		return fmt.Errorf("请先由 API 完成数据库与主密钥初始化: %w", err)
	}
	if !inspection.MasterKeyBound {
		return errors.New("请先由 API 完成数据库与主密钥初始化")
	}
	cipher.SetRejectUnkeyedTokens(cfg.RejectUnkeyedTokens || inspection.RejectUnkeyedTokens || len(key) == 0)
	return nil
}

func loadExistingKey(path string) ([]byte, error) {
	value := strings.TrimSpace(os.Getenv("ICLOUD_API_MASTER_KEY"))
	if value == "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, errors.New("独立设备进程需要 API 使用的现有主密钥")
		}
		value = strings.TrimSpace(string(raw))
		clear(raw)
	}
	for _, decode := range []func(string) ([]byte, error){
		base64.StdEncoding.DecodeString, base64.RawStdEncoding.DecodeString,
		base64.RawURLEncoding.DecodeString, hex.DecodeString,
	} {
		key, err := decode(value)
		if err == nil && len(key) == 32 {
			return key, nil
		}
		clear(key)
	}
	return nil, errors.New("现有主密钥需要包含 32 字节的 Base64 或十六进制值")
}

func loadExistingAdminPath(cfg config.Config) (string, error) {
	value := cfg.AdminPath
	if value == "" {
		raw, err := os.ReadFile(cfg.AdminPathFile)
		if err != nil {
			return "", errors.New("独立设备进程需要 API 使用的现有管理路径文件")
		}
		value = strings.TrimSpace(string(raw))
	}
	return secure.NormalizeAdminPath(value)
}
