package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func loadExistingMasterKeyForReadOnly(cfg config.Config) (masterKey []byte, retiredPrimary bool, err error) {
	if strings.TrimSpace(os.Getenv("ICLOUD_API_MASTER_KEY")) == "" {
		activeID := strings.TrimSpace(cfg.ActiveKeyID)
		if hasConfiguredKeyRing(cfg) && activeID != "" && activeID != secure.PrimaryKeyID {
			masterKeyPath := strings.TrimSpace(cfg.MasterKeyFile)
			if masterKeyPath == "" {
				return nil, true, nil
			}
			if _, statErr := os.Stat(masterKeyPath); errors.Is(statErr, os.ErrNotExist) {
				return nil, true, nil
			}
		}
	}
	masterKey, err = secure.LoadMasterKey(cfg.MasterKeyFile)
	return masterKey, false, err
}

func openReadOnlyProbeStore(ctx context.Context, cfg config.Config) (*store.Store, *secure.Cipher, error) {
	masterKey, retiredPrimary, err := loadExistingMasterKeyForReadOnly(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("只读加载主密钥: %w", err)
	}
	defer zeroBytes(masterKey)
	cipher, err := secure.LoadKeyRingCipher(masterKey, cfg.MasterKeyRing, cfg.MasterKeyRingFile, cfg.ActiveKeyID)
	if err != nil {
		return nil, nil, err
	}
	cipher.SetV2WriteEnabled(cfg.EnableV2CryptoWrites)
	cipher.SetRejectUnkeyedTokens(cfg.RejectUnkeyedTokens || retiredPrimary)

	var keyOrNil []byte
	if !retiredPrimary {
		keyOrNil = append([]byte(nil), masterKey...)
	}
	defer zeroBytes(keyOrNil)
	if _, err := store.VerifyStartupContextWithKeyRing(ctx, cfg.DatabaseURL, keyOrNil, cipher); err != nil {
		return nil, nil, masterKeyVerificationError(err)
	}

	db, err := store.OpenReadOnlyContext(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, nil, fmt.Errorf("打开只读数据库: %w", err)
	}
	db.ConfigureRowCipher(cipher)
	persistedReject, _ := db.GetRejectUnkeyedTokens(ctx)
	cipher.SetRejectUnkeyedTokens(cfg.RejectUnkeyedTokens || persistedReject || retiredPrimary)
	return db, cipher, nil
}

func runNativeProbeHMEChannels(args []string) error {
	fs := flag.NewFlagSet("native probe-hme-channels", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	accountID := fs.Int64("account-id", 0, "要探测的单个账号 ID（必填）")
	mode := fs.String("mode", applenative.HMEProbeModeReadOnly, "探针模式：readonly（默认）或 single-create")
	channelFlag := fs.String("channel", "", "逗号分隔通道列表（gsa_private_email,gsa_register_hme,maildomainws_gs；single-create 模式强制仅允许指定单条通道）")
	timeoutSec := fs.Int("timeout", 25, "单次请求超时秒数")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *accountID < 1 {
		return fmt.Errorf("请指定有效的 --account-id")
	}

	var channels []string
	if trimmed := strings.TrimSpace(*channelFlag); trimmed != "" {
		channels = []string{trimmed}
	}

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("读取配置: %w", err)
	}
	totalTimeout := time.Duration(*timeoutSec)*time.Second*4 + 15*time.Second
	if totalTimeout < 30*time.Second {
		totalTimeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), totalTimeout)
	defer cancel()

	db, cipher, err := openReadOnlyProbeStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	// 只读加载后台已保存的默认兜底代理，确保探针出口与线上运行实例完全一致。
	if storedDefaultProxy, proxyLoadErr := db.GetSystemDefaultProxyConfig(ctx); proxyLoadErr == nil &&
		storedDefaultProxy.Enabled && storedDefaultProxy.EndpointCiphertext != "" {
		if endpoint, epErr := cipher.DecryptSystemProxyValue("endpoint", storedDefaultProxy.EndpointCiphertext); epErr == nil {
			var upstream string
			var upErr error
			if storedDefaultProxy.UpstreamCiphertext != "" {
				upstream, upErr = cipher.DecryptSystemProxyValue("upstream", storedDefaultProxy.UpstreamCiphertext)
			}
			if upErr == nil {
				if parsedDefault, parseErr := netproxy.ParseDefaultEgress(endpoint, upstream, netproxy.DefaultPolicy()); parseErr == nil {
					netproxy.SetAdminDefaultEgress(parsedDefault)
				}
			}
		}
	}

	familyService := applefamily.NewReadOnly(db, cipher, cfg,
		applefamily.NewRemoteAnisetteHeaders(cfg.AnisetteServers, cfg.NativeTimeout))
	defer familyService.Close()

	report, err := familyService.ProbeNativeHMEChannels(ctx, *accountID, applenative.HMEProbeOptions{
		Mode:     *mode,
		Channels: channels,
		Timeout:  time.Duration(*timeoutSec) * time.Second,
	})
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}
