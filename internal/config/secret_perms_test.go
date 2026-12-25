package config

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLoadStrictSecretPermsAndDBMaxOpenConns(t *testing.T) {
	t.Setenv("ICLOUD_API_STRICT_SECRET_PERMS", "")
	t.Setenv("ICLOUD_API_DB_MAX_OPEN_CONNS", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load default failed: %v", err)
	}
	if cfg.StrictSecretPerms {
		t.Fatalf("expected StrictSecretPerms default false")
	}
	if cfg.DBMaxOpenConns != DefaultDBMaxOpenConns {
		t.Fatalf("expected DBMaxOpenConns default %d, got %d", DefaultDBMaxOpenConns, cfg.DBMaxOpenConns)
	}

	t.Setenv("ICLOUD_API_STRICT_SECRET_PERMS", "true")
	t.Setenv("ICLOUD_API_DB_MAX_OPEN_CONNS", "128")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load explicit valid failed: %v", err)
	}
	if !cfg.StrictSecretPerms {
		t.Fatalf("expected StrictSecretPerms true")
	}
	if cfg.DBMaxOpenConns != 128 {
		t.Fatalf("expected DBMaxOpenConns 128, got %d", cfg.DBMaxOpenConns)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	for _, invalid := range []string{"abc", "0", "3", "257", "-10"} {
		buf.Reset()
		got := parseDBMaxOpenConns(invalid, logger)
		if got != DefaultDBMaxOpenConns {
			t.Fatalf("parseDBMaxOpenConns(%q) = %d, want %d", invalid, got, DefaultDBMaxOpenConns)
		}
		if !strings.Contains(buf.String(), "ICLOUD_API_DB_MAX_OPEN_CONNS") {
			t.Fatalf("expected WARN log for invalid DBMaxOpenConns %q, got %q", invalid, buf.String())
		}
	}

	t.Setenv("ICLOUD_API_DB_MAX_OPEN_CONNS", "999")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load with out-of-range DBMaxOpenConns should fallback instead of failing: %v", err)
	}
	if cfg.DBMaxOpenConns != DefaultDBMaxOpenConns {
		t.Fatalf("expected fallback %d, got %d", DefaultDBMaxOpenConns, cfg.DBMaxOpenConns)
	}
}

func TestSecretPermissionsRejectSymlinksWithoutChangingTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file permissions")
	}
	dir := t.TempDir()
	t.Chdir(dir)
	target := filepath.Join(dir, "target")
	link := filepath.Join(dir, "master.key")
	if err := os.WriteFile(target, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	cfg := Config{MasterKeyFile: link, StrictSecretPerms: true}
	if issues := AuditSecretFilePermissions(cfg); len(issues) != 1 || issues[0].Path != link || !strings.Contains(issues[0].Message, "symbolic link") {
		t.Fatalf("audit: %+v", issues)
	}
	for _, readOnly := range []bool{false, true} {
		issues, err := EnforceSecretFilePermissions(cfg, readOnly, slog.New(slog.DiscardHandler))
		if err == nil || len(issues) != 1 || issues[0].Path != link {
			t.Fatalf("readOnly=%v issues=%+v err=%v", readOnly, issues, err)
		}
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0644 {
		t.Fatalf("symlink target changed: %v, %v", info, err)
	}
}

func TestEnforceSecretFilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission mode bits are skipped on windows")
	}
	dir := t.TempDir()
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	defer func() { _ = os.Chdir(oldWD) }()

	files := []string{
		filepath.Join(dir, ".env"),
		filepath.Join(dir, "master.key"),
		filepath.Join(dir, "master-key-ring.conf"),
		filepath.Join(dir, "public-imap-key.pem"),
		filepath.Join(dir, "admin-path"),
	}
	for _, f := range files {
		if err := os.WriteFile(f, []byte("secret"), 0o644); err != nil {
			t.Fatalf("write %s: %v", f, err)
		}
		if err := os.Chmod(f, 0o644); err != nil {
			t.Fatalf("chmod %s: %v", f, err)
		}
	}

	cfg := Config{
		MasterKeyFile:        files[1],
		MasterKeyRingFile:    files[2],
		PublicIMAPTLSKeyFile: files[3],
		AdminPathFile:        files[4],
		StrictSecretPerms:    false,
	}

	// Read-only audit detects all 5 overly permissive files without modifying them.
	auditIssues := AuditSecretFilePermissions(cfg)
	if len(auditIssues) != 5 {
		t.Fatalf("expected 5 audit issues, got %d: %+v", len(auditIssues), auditIssues)
	}

	// Read-only worker process emits WARN, does not chmod, and does not block when StrictSecretPerms=false.
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	issues, err := EnforceSecretFilePermissions(cfg, true, logger)
	if err != nil {
		t.Fatalf("readOnly non-strict should not fail: %v", err)
	}
	if len(issues) != 5 {
		t.Fatalf("expected 5 unresolved issues in readOnly mode, got %d", len(issues))
	}
	if info, statErr := os.Stat(files[1]); statErr != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("readOnly process must not chmod files, mode=%v err=%v", info.Mode().Perm(), statErr)
	}

	// Read-only worker process with StrictSecretPerms=true blocks startup.
	strictCfg := cfg
	strictCfg.StrictSecretPerms = true
	if _, err := EnforceSecretFilePermissions(strictCfg, true, logger); err == nil {
		t.Fatalf("expected error when StrictSecretPerms=true in readOnly mode")
	}

	// Main writable process auto-tightens all 5 regular secret files to 0600.
	logBuf.Reset()
	issues, err = EnforceSecretFilePermissions(strictCfg, false, logger)
	if err != nil {
		t.Fatalf("writable main process should auto-fix regular files to 0600, got err: %v", err)
	}
	if len(issues) != 0 {
		t.Fatalf("expected 0 remaining issues after auto-chmod, got %+v", issues)
	}
	for _, f := range files {
		info, statErr := os.Stat(f)
		if statErr != nil {
			t.Fatalf("stat %s: %v", f, statErr)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("expected %s to be 0600, got %04o", f, info.Mode().Perm())
		}
		if err := CheckSecretFilePermissions(f); err != nil {
			t.Fatalf("CheckSecretFilePermissions(%s) unexpected error: %v", f, err)
		}
	}
}

func TestAuditSecurityConfigWarnings(t *testing.T) {
	releaseUnsafe := Config{
		GinMode:               "release",
		CookieSecure:          false,
		AllowRawAPIKeyInQuery: true,
		TrustedProxies:        []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"},
	}
	warnings := AuditSecurityConfigWarnings(releaseUnsafe)
	if len(warnings) != 3 {
		t.Fatalf("expected 3 release warnings, got %d: %+v", len(warnings), warnings)
	}
	if warnings[0].Code != "release_cookie_insecure" || warnings[1].Code != "release_raw_api_key_in_query" || warnings[2].Code != "release_broad_trusted_proxies" {
		t.Fatalf("unexpected warning codes: %+v", warnings)
	}

	releaseSafe := Config{
		GinMode:               "release",
		CookieSecure:          true,
		AllowRawAPIKeyInQuery: false,
		TrustedProxies:        []string{"127.0.0.1", "::1"},
	}
	if got := AuditSecurityConfigWarnings(releaseSafe); len(got) != 0 {
		t.Fatalf("expected 0 warnings for safe release config, got %+v", got)
	}

	debugUnsafe := Config{
		GinMode:               "debug",
		CookieSecure:          false,
		AllowRawAPIKeyInQuery: true,
		TrustedProxies:        []string{"10.0.0.0/8"},
	}
	if got := AuditSecurityConfigWarnings(debugUnsafe); len(got) != 0 {
		t.Fatalf("expected 0 warnings in debug mode, got %+v", got)
	}
}
