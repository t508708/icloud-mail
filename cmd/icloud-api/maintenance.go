package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"icloud-api/internal/store"
)

const defaultMaintenanceDatabaseConfigDir = "/run/icloud-api-database"

func runCompactLatestMessages(args []string) error {
	flags := flag.NewFlagSet("maintenance compact-latest-messages", flag.ContinueOnError)
	options := store.CompactLatestMessagesOptions{}
	flags.DurationVar(&options.LockTimeout, "lock-timeout", 2*time.Second, "database lock acquisition timeout")
	flags.DurationVar(&options.StatementTimeout, "statement-timeout", 5*time.Minute, "database statement timeout")
	flags.StringVar(&options.DataDirectory, "data-directory", "", "local PostgreSQL data mount path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected maintenance arguments: %v", flags.Args())
	}
	if options.LockTimeout < time.Millisecond || options.StatementTimeout < time.Millisecond {
		return fmt.Errorf("维护超时须至少为 1ms")
	}
	dataSource, err := resolveMaintenanceDatabaseURL()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), options.StatementTimeout+options.LockTimeout+30*time.Second)
	defer cancel()
	result, err := store.CompactLatestMessagesDataSource(ctx, dataSource, options)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "latest_messages 整理完成：总字节 %d -> %d，TOAST 字节 %d -> %d，净回收 %d 字节\n", result.Before.Total, result.After.Total, result.Before.TOAST, result.After.TOAST, result.Recovered)
	return nil
}

func resolveMaintenanceDatabaseURL() (string, error) {
	if dataSource := strings.TrimSpace(os.Getenv("ICLOUD_API_DATABASE_URL")); dataSource != "" {
		return dataSource, nil
	}
	explicitConfigDir := strings.TrimSpace(os.Getenv("ICLOUD_API_DATABASE_CONFIG_DIR"))
	configDir := explicitConfigDir
	if configDir == "" {
		configDir = defaultMaintenanceDatabaseConfigDir
	}
	credentialFile := filepath.Join(configDir, "credentials")
	raw, err := os.ReadFile(credentialFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && explicitConfigDir == "" {
			return "postgres://icloud_api@/icloud_api?host=/var/run/postgresql&sslmode=disable", nil
		}
		return "", fmt.Errorf("读取数据库凭据文件 %s: %w", credentialFile, err)
	}
	content := strings.TrimSuffix(string(raw), "\n")
	zeroBytes(raw)
	lines := strings.Split(content, "\n")
	if len(lines) != 4 {
		return "", fmt.Errorf("数据库凭据文件格式错误：%s", credentialFile)
	}
	databaseUser := lines[0]
	databaseName := lines[1]
	databasePassword := lines[2]
	installationID := lines[3]
	if !isValidPostgresIdentifier(databaseUser) {
		return "", errors.New("数据库用户名格式错误")
	}
	if !isValidPostgresIdentifier(databaseName) {
		return "", errors.New("数据库名格式错误")
	}
	if !isLowerHexOfLength(databasePassword, 64) {
		return "", errors.New("数据库密码格式错误")
	}
	if !isLowerHexOfLength(installationID, 32) {
		return "", errors.New("安装标识格式错误")
	}
	return fmt.Sprintf(
		"postgres://%s:%s@/%s?host=/var/run/postgresql&sslmode=disable",
		databaseUser,
		databasePassword,
		databaseName,
	), nil
}

func isValidPostgresIdentifier(value string) bool {
	if value == "" || value[0] < 'a' || value[0] > 'z' {
		return false
	}
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '_' {
			return false
		}
	}
	return true
}

func isLowerHexOfLength(value string, expected int) bool {
	if len(value) != expected {
		return false
	}
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}
