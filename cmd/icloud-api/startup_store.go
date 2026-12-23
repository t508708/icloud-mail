package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func initializeCipherWithStore(
	ctx context.Context,
	database startupStore,
	masterKey []byte,
) (*secure.Cipher, error) {
	defer zeroBytes(masterKey)
	cipher, err := secure.NewCipher(masterKey)
	if err != nil {
		return nil, fmt.Errorf("初始化凭据加密: %w", err)
	}
	if err := database.VerifyMasterKeyWithValidator(ctx, masterKey, cipher); err != nil {
		return nil, masterKeyVerificationError(err)
	}
	return cipher, nil
}

func masterKeyVerificationError(err error) error {
	if errors.Is(err, store.ErrMasterKeyMismatch) {
		return fmt.Errorf("主密钥与 PostgreSQL 数据库不匹配；请恢复与该数据库配套的 keys 卷或原 ICLOUD_API_MASTER_KEY: %w", err)
	}
	return fmt.Errorf("校验 PostgreSQL 主密钥指纹: %w", err)
}

func zeroBytes(value []byte) {
	for index := range value {
		value[index] = 0
	}
}

func openInitializedStore(
	ctx context.Context,
	cfg config.Config,
) (*store.Store, *secure.Cipher, bool, error) {
	db, cipher, keyCreated, err := openStoreWithMasterKey(ctx, cfg)
	if err != nil {
		return nil, nil, false, err
	}
	if err := initializeStoreServices(ctx, cfg, db, cipher); err != nil {
		_ = db.Close()
		return nil, nil, false, err
	}
	return db, cipher, keyCreated, nil
}

type keyRingStartupVerifier interface {
	VerifyStartupWithKeyRing(context.Context, []byte, *secure.Cipher) error
}

func hasConfiguredKeyRing(cfg config.Config) bool {
	return strings.TrimSpace(cfg.MasterKeyRing) != "" || strings.TrimSpace(cfg.MasterKeyRingFile) != ""
}

func loadMasterKeyOrRetiredRing(cfg config.Config) (masterKey []byte, keyCreated bool, retiredPrimary bool, err error) {
	if strings.TrimSpace(os.Getenv("ICLOUD_API_MASTER_KEY")) == "" {
		activeID := strings.TrimSpace(cfg.ActiveKeyID)
		if hasConfiguredKeyRing(cfg) && activeID != "" && activeID != secure.PrimaryKeyID {
			masterKeyPath := strings.TrimSpace(cfg.MasterKeyFile)
			if masterKeyPath == "" {
				return nil, false, true, nil
			}
			if _, statErr := os.Stat(masterKeyPath); errors.Is(statErr, os.ErrNotExist) {
				return nil, false, true, nil
			}
		}
	}
	masterKey, keyCreated, err = secure.LoadOrCreateMasterKey(cfg.MasterKeyFile)
	return masterKey, keyCreated, false, err
}

func verifyStoreStartupKey(
	ctx context.Context,
	database startupStore,
	masterKey []byte,
	retiredPrimary bool,
	cipher *secure.Cipher,
) error {
	defer zeroBytes(masterKey)
	if verifier, ok := any(database).(keyRingStartupVerifier); ok {
		var keyOrNil []byte
		if !retiredPrimary {
			keyOrNil = append([]byte(nil), masterKey...)
		}
		if err := verifier.VerifyStartupWithKeyRing(ctx, keyOrNil, cipher); err != nil {
			return masterKeyVerificationError(err)
		}
		return nil
	}
	if retiredPrimary {
		return errors.New("数据库存储尚不支持已退役 primary 主密钥的密钥环启动校验")
	}
	_, err := initializeCipherWithStore(ctx, database, append([]byte(nil), masterKey...))
	return err
}

func openStoreWithMasterKey(ctx context.Context, cfg config.Config) (*store.Store, *secure.Cipher, bool, error) {
	masterKey, keyCreated, retiredPrimary, err := loadMasterKeyOrRetiredRing(cfg)
	if err != nil {
		return nil, nil, false, fmt.Errorf("加载主密钥: %w", err)
	}
	defer zeroBytes(masterKey)
	cipher, err := secure.LoadKeyRingCipher(masterKey, cfg.MasterKeyRing, cfg.MasterKeyRingFile, cfg.ActiveKeyID)
	if err != nil {
		return nil, nil, false, err
	}
	cipher.SetV2WriteEnabled(cfg.EnableV2CryptoWrites)
	cipher.SetRejectUnkeyedTokens(cfg.RejectUnkeyedTokens || retiredPrimary)

	db, err := store.OpenContextWithMaxConns(ctx, cfg.DatabaseURL, cfg.DBMaxOpenConns)
	if err != nil {
		return nil, nil, false, fmt.Errorf("打开数据库: %w", err)
	}
	if err := verifyStoreStartupKey(ctx, db, append([]byte(nil), masterKey...), retiredPrimary, cipher); err != nil {
		_ = db.Close()
		return nil, nil, false, err
	}
	persistedReject, _ := db.GetRejectUnkeyedTokens(ctx)
	cipher.SetRejectUnkeyedTokens(cfg.RejectUnkeyedTokens || persistedReject || retiredPrimary)
	return db, cipher, keyCreated, nil
}

func initializeStoreServices(ctx context.Context, cfg config.Config, db *store.Store, cipher *secure.Cipher) error {
	db.ConfigureRowCipher(cipher)
	db.ConfigureAliasCredentialFactory(func(aliasID, version int64) (domain.AliasCredentialMaterial, error) {
		_, material, issueErr := secure.NewAliasCredentialMaterial(cipher, aliasID, version)
		return material, issueErr
	})
	db.ConfigureAliasCredentialReuseFactory(func(aliasID, version int64, pendingCiphertext string) (domain.AliasCredentialMaterial, error) {
		var (
			apiKey     string
			decryptErr error
		)
		if strings.HasPrefix(pendingCiphertext, "v1.") {
			apiKey, decryptErr = cipher.Decrypt(pendingCiphertext)
		} else {
			apiKey, decryptErr = cipher.DecryptPendingAliasAPIKeyV2(aliasID, pendingCiphertext)
		}
		if decryptErr != nil {
			return domain.AliasCredentialMaterial{}, fmt.Errorf("解密待领取 API Key: %w", decryptErr)
		}
		_, material, issueErr := secure.NewAliasCredentialMaterialWithAPIKey(cipher, aliasID, version, apiKey)
		apiKey = ""
		return material, issueErr
	})
	db.ConfigureAliasCredentialRevealFactory(func(aliasID int64, credentialCiphertext string) (string, error) {
		credentials, decryptErr := cipher.DecryptAliasCredentials(aliasID, credentialCiphertext)
		if decryptErr != nil {
			return "", decryptErr
		}
		return credentials.APIKey, nil
	})
	db.ConfigureAliasPendingKeyRotationFactory(func(aliasID int64, credentialCiphertext string) (string, error) {
		credentials, decryptErr := cipher.DecryptAliasCredentials(aliasID, credentialCiphertext)
		if decryptErr != nil {
			return "", fmt.Errorf("解密轮换后的隐私邮箱凭据: %w", decryptErr)
		}
		pendingCiphertext, encryptErr := cipher.EncryptPendingAliasAPIKeyV2(aliasID, credentials.APIKey)
		if encryptErr != nil {
			return "", fmt.Errorf("加密轮换后的待领取 API Key: %w", encryptErr)
		}
		return pendingCiphertext, nil
	})
	db.ConfigureAliasAPIKeyRotationFactory(func(aliasID, version int64, credentialCiphertext, apiKey string) (domain.AliasCredentialMaterial, error) {
		credentials, decryptErr := cipher.DecryptAliasCredentials(aliasID, credentialCiphertext)
		if decryptErr != nil {
			return domain.AliasCredentialMaterial{}, decryptErr
		}
		credentials.APIKey = apiKey
		rotatedCiphertext, encryptErr := cipher.EncryptAliasCredentials(aliasID, credentials)
		if encryptErr != nil {
			return domain.AliasCredentialMaterial{}, encryptErr
		}
		return domain.AliasCredentialMaterial{
			Ciphertext:       rotatedCiphertext,
			APIKeyHash:       secure.HashToken(credentials.APIKey),
			APIKeyPrefix:     credentials.APIKey[:12],
			IMAPPasswordHash: secure.HashToken(credentials.IMAPPassword),
			OAuthClientID:    credentials.ClientID,
			RefreshTokenHash: secure.HashToken(credentials.RefreshToken),
			Version:          version,
		}, nil
	})
	if err := db.EnsureAliasCredentials(ctx); err != nil {
		return fmt.Errorf("初始化隐私邮箱凭证: %w", err)
	}
	if err := db.ConfigureMailArchive(cfg.MailContentDir, cfg.MailContentLimitBytes); err != nil {
		return fmt.Errorf("初始化邮件归档: %w", err)
	}
	if _, err := db.LoadMailArchivePolicy(ctx, domain.DefaultMailArchivePolicy(cfg.MailContentLimitBytes, cfg.MailContentRetentionDays)); err != nil {
		return fmt.Errorf("加载邮件归档策略: %w", err)
	}
	if err := db.ReconcileMailArchive(ctx); err != nil {
		return fmt.Errorf("检查邮件归档文件: %w", err)
	}
	if err := db.EnforceMailArchiveLimit(ctx); err != nil {
		return fmt.Errorf("执行邮件归档留存: %w", err)
	}
	return nil
}

type adminBootstrapStatus string

const (
	adminBootstrapCreated  adminBootstrapStatus = "admin-created"
	adminBootstrapExisting adminBootstrapStatus = "admin-existing"
	adminBootstrapRequired adminBootstrapStatus = "admin-required"
)

func runStartupVerification() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("读取配置: %w", err)
	}
	masterKey, _, retiredPrimary, err := loadMasterKeyOrRetiredRing(cfg)
	if err != nil {
		cfg.AdminPassword = ""
		return fmt.Errorf("加载主密钥: %w", err)
	}
	defer zeroBytes(masterKey)
	cipher, err := secure.LoadKeyRingCipher(masterKey, cfg.MasterKeyRing, cfg.MasterKeyRingFile, cfg.ActiveKeyID)
	if err != nil {
		cfg.AdminPassword = ""
		return err
	}
	cipher.SetV2WriteEnabled(cfg.EnableV2CryptoWrites)
	cipher.SetRejectUnkeyedTokens(cfg.RejectUnkeyedTokens || retiredPrimary)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var keyOrNil []byte
	if !retiredPrimary {
		keyOrNil = append([]byte(nil), masterKey...)
	}
	inspection, err := store.VerifyStartupContextWithKeyRing(ctx, cfg.DatabaseURL, keyOrNil, cipher)
	if err != nil {
		cfg.AdminPassword = ""
		if errors.Is(err, store.ErrMasterKeyMismatch) {
			return masterKeyVerificationError(err)
		}
		return fmt.Errorf("启动预检: %w", err)
	}
	cipher.SetRejectUnkeyedTokens(cfg.RejectUnkeyedTokens || inspection.RejectUnkeyedTokens || retiredPrimary)

	status, err := checkAdminBootstrapCount(inspection.AdminCount, cfg.AdminUsername, cfg.AdminPassword)
	cfg.AdminPassword = ""
	if err != nil {
		return err
	}
	fmt.Println(status)
	return nil
}

func runAdminReset() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("读取配置: %w", err)
	}
	masterKey, _, retiredPrimary, err := loadMasterKeyOrRetiredRing(cfg)
	if err != nil {
		cfg.AdminPassword = ""
		return fmt.Errorf("加载主密钥: %w", err)
	}
	defer zeroBytes(masterKey)
	cipher, err := secure.LoadKeyRingCipher(masterKey, cfg.MasterKeyRing, cfg.MasterKeyRingFile, cfg.ActiveKeyID)
	if err != nil {
		cfg.AdminPassword = ""
		return err
	}
	cipher.SetV2WriteEnabled(cfg.EnableV2CryptoWrites)
	cipher.SetRejectUnkeyedTokens(cfg.RejectUnkeyedTokens || retiredPrimary)

	ctx := context.Background()
	db, err := store.OpenContextWithMaxConns(ctx, cfg.DatabaseURL, cfg.DBMaxOpenConns)
	if err != nil {
		cfg.AdminPassword = ""
		return fmt.Errorf("打开数据库: %w", err)
	}
	defer db.Close()

	return executeAdminReset(ctx, os.Stdout, db, &cfg, masterKey, retiredPrimary, cipher)
}

func executeAdminReset(
	ctx context.Context,
	out io.Writer,
	db *store.Store,
	cfg *config.Config,
	masterKey []byte,
	retiredPrimary bool,
	cipher *secure.Cipher,
) error {
	if verifyErr := verifyStoreStartupKey(
		ctx, db, append([]byte(nil), masterKey...), retiredPrimary, cipher,
	); verifyErr != nil {
		cfg.AdminPassword = ""
		return verifyErr
	}
	persistedReject, _ := db.GetRejectUnkeyedTokens(ctx)
	cipher.SetRejectUnkeyedTokens(cfg.RejectUnkeyedTokens || persistedReject || retiredPrimary)
	username, resetErr := resetAdminCredentials(ctx, db, cfg.AdminUsername, cfg.AdminPassword)
	cfg.AdminPassword = ""
	if resetErr != nil {
		return resetErr
	}
	fmt.Fprintf(out, "管理员凭据已重置，当前用户名：%s；所有旧登录会话已注销。\n", username)
	return nil
}

func bootstrapAdmin(ctx context.Context, db *store.Store, username, configuredPassword string) error {
	_, err := bootstrapAdminWithStatus(ctx, db, username, configuredPassword)
	return err
}

func bootstrapAdminWithStatus(
	ctx context.Context,
	db *store.Store,
	username, configuredPassword string,
) (adminBootstrapStatus, error) {
	status, err := checkAdminBootstrap(ctx, db, username, configuredPassword)
	if err != nil || status == adminBootstrapExisting {
		return status, err
	}
	username = strings.TrimSpace(username)
	hash, err := bcrypt.GenerateFromPassword([]byte(configuredPassword), 12)
	if err != nil {
		return "", fmt.Errorf("哈希管理员密码: %w", err)
	}
	if _, err := db.CreateAdmin(ctx, username, string(hash)); err != nil {
		return "", fmt.Errorf("创建初始管理员: %w", err)
	}
	return adminBootstrapCreated, nil
}

func checkAdminBootstrap(
	ctx context.Context,
	db *store.Store,
	username, configuredPassword string,
) (adminBootstrapStatus, error) {
	count, err := db.CountAdmins(ctx)
	if err != nil {
		return "", fmt.Errorf("检查管理员: %w", err)
	}
	return checkAdminBootstrapCount(count, username, configuredPassword)
}

func checkAdminBootstrapCount(count int, username, configuredPassword string) (adminBootstrapStatus, error) {
	if count > 0 {
		return adminBootstrapExisting, nil
	}
	username = strings.TrimSpace(username)
	if err := validateAdminCredentials(username, configuredPassword); err != nil {
		return "", fmt.Errorf("首次启动管理员配置无效: %w", err)
	}
	return adminBootstrapRequired, nil
}

func resetAdminCredentials(ctx context.Context, db *store.Store, username, configuredPassword string) (string, error) {
	username = strings.TrimSpace(username)
	if err := validateAdminCredentials(username, configuredPassword); err != nil {
		return "", fmt.Errorf("管理员重置配置无效: %w", err)
	}

	admin, lookupErr := db.GetAdminByUsername(ctx, username)
	if lookupErr != nil {
		if !errors.Is(lookupErr, store.ErrNotFound) {
			return "", fmt.Errorf("读取管理员: %w", lookupErr)
		}
		admins, err := db.ListAdmins(ctx)
		if err != nil {
			return "", fmt.Errorf("读取管理员: %w", err)
		}
		if len(admins) == 0 {
			if err := bootstrapAdmin(ctx, db, username, configuredPassword); err != nil {
				return "", err
			}
			return username, nil
		}
		if len(admins) != 1 {
			return "", fmt.Errorf("数据库中有 %d 个管理员且没有用户名 %q；无法安全确定要重置的账号", len(admins), username)
		}
		admin = admins[0]
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(configuredPassword), 12)
	if err != nil {
		return "", fmt.Errorf("哈希管理员密码: %w", err)
	}
	if err := db.ResetAdminCredentialsAndRevokeSessions(ctx, admin.ID, admin.PasswordVersion, username, string(hash)); err != nil {
		return "", fmt.Errorf("重置管理员凭据: %w", err)
	}
	return username, nil
}

func configuredAdminMatches(ctx context.Context, db *store.Store, username, configuredPassword string) (bool, error) {
	admin, err := db.GetAdminByUsername(ctx, username)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return bcrypt.CompareHashAndPassword([]byte(admin.PasswordHash), []byte(configuredPassword)) == nil, nil
}

func validateAdminCredentials(username, password string) error {
	if username == "" {
		return fmt.Errorf("ICLOUD_API_ADMIN_USER 不能为空")
	}
	if len(username) > 128 {
		return fmt.Errorf("ICLOUD_API_ADMIN_USER 不能超过 128 字节")
	}
	if password == "" {
		return fmt.Errorf("必须设置 ICLOUD_API_ADMIN_PASSWORD")
	}
	if len(password) < 12 {
		return fmt.Errorf("ICLOUD_API_ADMIN_PASSWORD 至少需要 12 字节")
	}
	if len(password) > 72 {
		return fmt.Errorf("ICLOUD_API_ADMIN_PASSWORD 不能超过 72 字节")
	}
	return nil
}

func printKey() error {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return fmt.Errorf("生成主密钥: %w", err)
	}
	fmt.Println(base64.StdEncoding.EncodeToString(key))
	return nil
}

func runNativeResetIMAPDenial(rawID string) error {
	accountID, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
	if err != nil || accountID < 1 {
		return fmt.Errorf("无效主号 ID: %q", rawID)
	}
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("读取配置: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	db, cipher, _, err := openInitializedStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	account, err := db.GetAccount(ctx, accountID)
	if err != nil {
		return fmt.Errorf("读取主号: %w", err)
	}
	session, err := db.GetNativeSession(ctx, accountID)
	if err != nil {
		return fmt.Errorf("读取原生会话: %w", err)
	}
	loginID := strings.TrimSpace(account.AppleLoginID)
	if loginID == "" {
		loginID = strings.TrimSpace(account.Email)
	}
	secrets, err := cipher.DecryptNativeSession(accountID, session.SessionCiphertext, loginID)
	if err != nil {
		return fmt.Errorf("解密原生会话: %w", err)
	}
	defer func() {
		if secrets.GSAAppSession != nil {
			secrets.GSAAppSession.Clear()
		}
		clear(secrets.GSTokens)
		clear(secrets.ServiceDataURLs)
	}()
	hadDigest := secrets.ServiceDataURLs[domain.NativeIMAPDeniedDigestKey] != ""
	hadFlag := secrets.ServiceDataURLs["nativeIMAPATokenUnavailable"] != ""
	if !hadDigest && !hadFlag {
		fmt.Printf("account_id=%d 无已记录的原生 IMAP 拒绝标记\n", accountID)
		return nil
	}
	delete(secrets.ServiceDataURLs, domain.NativeIMAPDeniedDigestKey)
	delete(secrets.ServiceDataURLs, "nativeIMAPATokenUnavailable")
	box, err := cipher.EncryptNativeSession(accountID, secrets, loginID)
	if err != nil {
		return fmt.Errorf("重新加密原生会话: %w", err)
	}
	session.SessionCiphertext = box
	if err := db.SaveNativeSession(ctx, session); err != nil {
		return fmt.Errorf("保存原生会话: %w", err)
	}
	fmt.Printf("account_id=%d 已清除原生 IMAP 拒绝标记 (had_digest=%v, had_flag=%v)\n", accountID, hadDigest, hadFlag)
	return nil
}
