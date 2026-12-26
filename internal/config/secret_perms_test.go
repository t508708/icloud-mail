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

func TestSecretPermissionsSymlinkSafeAndUnsafeCases(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file permissions")
	}

	t.Run("allows_letsencrypt_relative_symlink_to_0600_regular_file", func(t *testing.T) {
		root := t.TempDir()
		t.Chdir(root)
		archiveDir := filepath.Join(root, "archive", "example.com")
		liveDir := filepath.Join(root, "live", "example.com")
		if err := os.MkdirAll(archiveDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(liveDir, 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(archiveDir, "privkey1.pem")
		if err := os.WriteFile(target, []byte("private-key"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(target, 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(liveDir, "privkey.pem")
		if err := os.Symlink(filepath.Join("..", "..", "archive", "example.com", "privkey1.pem"), link); err != nil {
			t.Fatal(err)
		}

		cfg := Config{PublicIMAPTLSKeyFile: link, StrictSecretPerms: true}
		if issues := AuditSecretFilePermissions(cfg); len(issues) != 0 {
			t.Fatalf("expected 0 audit issues for safe Let's Encrypt symlink, got %+v", issues)
		}
		for _, readOnly := range []bool{false, true} {
			issues, err := EnforceSecretFilePermissions(cfg, readOnly, slog.New(slog.DiscardHandler))
			if err != nil || len(issues) != 0 {
				t.Fatalf("readOnly=%v expected pass, got issues=%+v err=%v", readOnly, issues, err)
			}
		}
	})

	t.Run("allows_k8s_secret_dotdotdata_mount_symlink_to_0600_file", func(t *testing.T) {
		root := t.TempDir()
		t.Chdir(root)
		secretDir := filepath.Join(root, "k8s-secret")
		versionDir := filepath.Join(secretDir, "..2026_12_26_001")
		if err := os.MkdirAll(versionDir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(secretDir, 0o755); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(versionDir, "master.key")
		if err := os.WriteFile(target, []byte("k8s-secret-key"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(target, 0o600); err != nil {
			t.Fatal(err)
		}
		dataLink := filepath.Join(secretDir, "..data")
		if err := os.Symlink("..2026_12_26_001", dataLink); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(secretDir, "master.key")
		if err := os.Symlink(filepath.Join("..data", "master.key"), link); err != nil {
			t.Fatal(err)
		}

		cfg := Config{MasterKeyFile: link, StrictSecretPerms: true}
		if issues := AuditSecretFilePermissions(cfg); len(issues) != 0 {
			t.Fatalf("expected 0 audit issues for K8s secret mount, got %+v", issues)
		}
		for _, readOnly := range []bool{false, true} {
			issues, err := EnforceSecretFilePermissions(cfg, readOnly, slog.New(slog.DiscardHandler))
			if err != nil || len(issues) != 0 {
				t.Fatalf("readOnly=%v expected pass, got issues=%+v err=%v", readOnly, issues, err)
			}
		}
	})

	t.Run("allows_symlink_in_sticky_world_writable_dir", func(t *testing.T) {
		root := t.TempDir()
		t.Chdir(root)
		stickyDir := filepath.Join(root, "sticky")
		safeDir := filepath.Join(root, "safe")
		if err := os.MkdirAll(stickyDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(stickyDir, 0o777|os.ModeSticky); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(safeDir, 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(safeDir, "master.key")
		if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(target, 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(stickyDir, "master.key")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		cfg := Config{MasterKeyFile: link, StrictSecretPerms: true}
		if issues := AuditSecretFilePermissions(cfg); len(issues) != 0 {
			t.Fatalf("expected sticky dir symlink to pass, got %+v", issues)
		}
	})

	t.Run("rejects_dangling_cyclic_directory_and_unsafe_dir_symlinks", func(t *testing.T) {
		root := t.TempDir()
		t.Chdir(root)

		safeDir := filepath.Join(root, "safe")
		if err := os.MkdirAll(safeDir, 0o700); err != nil {
			t.Fatal(err)
		}
		safeTarget := filepath.Join(safeDir, "secret.key")
		if err := os.WriteFile(safeTarget, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(safeTarget, 0o600); err != nil {
			t.Fatal(err)
		}

		// 1. Dangling symlink.
		dangling := filepath.Join(safeDir, "dangling.key")
		if err := os.Symlink(filepath.Join(safeDir, "does-not-exist"), dangling); err != nil {
			t.Fatal(err)
		}

		// 2. Cyclic symlink.
		cycA := filepath.Join(safeDir, "cyc-a.key")
		cycB := filepath.Join(safeDir, "cyc-b.key")
		if err := os.Symlink(cycB, cycA); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(cycA, cycB); err != nil {
			t.Fatal(err)
		}

		// 3. Symlink pointing to a directory.
		targetDir := filepath.Join(safeDir, "subdir")
		if err := os.MkdirAll(targetDir, 0o700); err != nil {
			t.Fatal(err)
		}
		dirLink := filepath.Join(safeDir, "dir-link.key")
		if err := os.Symlink(targetDir, dirLink); err != nil {
			t.Fatal(err)
		}

		// 4. Symlink residing in world-writable dir without sticky bit.
		unsafeLinkDir := filepath.Join(root, "unsafe-link-dir")
		if err := os.MkdirAll(unsafeLinkDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unsafeLinkDir, 0o777); err != nil {
			t.Fatal(err)
		}
		linkInUnsafeDir := filepath.Join(unsafeLinkDir, "master.key")
		if err := os.Symlink(safeTarget, linkInUnsafeDir); err != nil {
			t.Fatal(err)
		}

		// 5. Symlink in safe dir pointing to 0600 file inside world-writable dir without sticky bit.
		unsafeTargetDir := filepath.Join(root, "unsafe-target-dir")
		if err := os.MkdirAll(unsafeTargetDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unsafeTargetDir, 0o777); err != nil {
			t.Fatal(err)
		}
		targetInUnsafeDir := filepath.Join(unsafeTargetDir, "real.key")
		if err := os.WriteFile(targetInUnsafeDir, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(targetInUnsafeDir, 0o600); err != nil {
			t.Fatal(err)
		}
		linkToUnsafeTargetDir := filepath.Join(safeDir, "to-unsafe-target.key")
		if err := os.Symlink(targetInUnsafeDir, linkToUnsafeTargetDir); err != nil {
			t.Fatal(err)
		}

		// 6. Intermediate directory symlink inside world-writable dir without sticky bit.
		unsafeHopDir := filepath.Join(root, "unsafe-hop-dir")
		if err := os.MkdirAll(unsafeHopDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unsafeHopDir, 0o777); err != nil {
			t.Fatal(err)
		}
		midDirLink := filepath.Join(unsafeHopDir, "hop")
		if err := os.Symlink(safeDir, midDirLink); err != nil {
			t.Fatal(err)
		}
		linkViaUnsafeMidDir := filepath.Join(safeDir, "via-unsafe-mid.key")
		if err := os.Symlink(filepath.Join(midDirLink, "secret.key"), linkViaUnsafeMidDir); err != nil {
			t.Fatal(err)
		}

		// 7. Regular 0700 child directory nested under a world-writable ancestor without sticky bit.
		unsafeAncestorDir := filepath.Join(root, "unsafe-ancestor")
		nestedChildDir := filepath.Join(unsafeAncestorDir, "nested-0700")
		if err := os.MkdirAll(nestedChildDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unsafeAncestorDir, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(nestedChildDir, 0o700); err != nil {
			t.Fatal(err)
		}
		nestedTarget := filepath.Join(nestedChildDir, "real.key")
		if err := os.WriteFile(nestedTarget, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(nestedTarget, 0o600); err != nil {
			t.Fatal(err)
		}
		linkToNestedUnderUnsafeAncestor := filepath.Join(safeDir, "to-nested-unsafe-ancestor.key")
		if err := os.Symlink(nestedTarget, linkToNestedUnderUnsafeAncestor); err != nil {
			t.Fatal(err)
		}
		linkInsideNestedUnderUnsafeAncestor := filepath.Join(nestedChildDir, "link.key")
		if err := os.Symlink(safeTarget, linkInsideNestedUnderUnsafeAncestor); err != nil {
			t.Fatal(err)
		}

		// 8. Multi-hop directory symlink where intermediate hop resides in a world-writable
		//    directory without sticky bit even though both start and final directories are 0700.
		safeDestDir := filepath.Join(root, "safe-dest")
		if err := os.MkdirAll(safeDestDir, 0o700); err != nil {
			t.Fatal(err)
		}
		destSecret := filepath.Join(safeDestDir, "real.key")
		if err := os.WriteFile(destSecret, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(destSecret, 0o600); err != nil {
			t.Fatal(err)
		}
		unsafeMidHopDir := filepath.Join(root, "unsafe-multihop")
		if err := os.MkdirAll(unsafeMidHopDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(unsafeMidHopDir, 0o777); err != nil {
			t.Fatal(err)
		}
		hop2Link := filepath.Join(unsafeMidHopDir, "link2")
		if err := os.Symlink(safeDestDir, hop2Link); err != nil {
			t.Fatal(err)
		}
		hop1Link := filepath.Join(safeDir, "link1")
		if err := os.Symlink(hop2Link, hop1Link); err != nil {
			t.Fatal(err)
		}
		regularViaMultiHopUnsafeDir := filepath.Join(hop1Link, "real.key")

		// 9. Regular 0600 secret file directly inside a world-writable dir without sticky bit.
		regularInUnsafeDir := filepath.Join(unsafeLinkDir, "regular-0600.key")
		if err := os.WriteFile(regularInUnsafeDir, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(regularInUnsafeDir, 0o600); err != nil {
			t.Fatal(err)
		}

		for _, tc := range []struct {
			name string
			path string
		}{
			{"dangling", dangling},
			{"cyclic", cycA},
			{"directory_target", dirLink},
			{"link_in_world_writable_dir", linkInUnsafeDir},
			{"target_in_world_writable_dir", linkToUnsafeTargetDir},
			{"intermediate_symlink_in_world_writable_dir", linkViaUnsafeMidDir},
			{"target_under_world_writable_ancestor", linkToNestedUnderUnsafeAncestor},
			{"link_under_world_writable_ancestor", linkInsideNestedUnderUnsafeAncestor},
			{"regular_via_multihop_dir_symlink_in_world_writable_dir", regularViaMultiHopUnsafeDir},
			{"regular_0600_in_world_writable_dir", regularInUnsafeDir},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := Config{MasterKeyFile: tc.path, StrictSecretPerms: true}
				if issues := AuditSecretFilePermissions(cfg); len(issues) != 1 || issues[0].Path != tc.path {
					t.Fatalf("%s: expected 1 audit issue, got %+v", tc.name, issues)
				}
				for _, readOnly := range []bool{false, true} {
					issues, err := EnforceSecretFilePermissions(cfg, readOnly, slog.New(slog.DiscardHandler))
					if err == nil || len(issues) != 1 {
						t.Fatalf("%s (readOnly=%v): expected rejection, got issues=%+v err=%v", tc.name, readOnly, issues, err)
					}
				}
			})
		}
	})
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
