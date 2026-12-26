package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

// SecretFilePermissionIssue describes a secret file whose filesystem mode does
// not meet the recommended 0600 (no group/other bits) policy.
type SecretFilePermissionIssue struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Mode    string `json:"mode,omitempty"`
	Message string `json:"message"`
}

// SecurityConfigWarning describes a non-blocking security posture warning
// derived from runtime configuration (for example, release mode with insecure
// cookies or query-string raw API keys).
type SecurityConfigWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Detail  string `json:"detail,omitempty"`
}

type secretFileCandidate struct {
	name string
	path string
}

func secretFileCandidates(cfg Config) []secretFileCandidate {
	raw := []secretFileCandidate{
		{name: "env", path: ".env"},
		{name: "master_key", path: cfg.MasterKeyFile},
		{name: "master_key_ring", path: cfg.MasterKeyRingFile},
	}
	if strings.TrimSpace(cfg.MasterKeyRingFile) == "" && strings.TrimSpace(cfg.MasterKeyFile) != "" {
		raw = append(raw, secretFileCandidate{
			name: "master_key_ring",
			path: filepath.Join(filepath.Dir(strings.TrimSpace(cfg.MasterKeyFile)), "master-key-ring.conf"),
		})
	}
	raw = append(raw,
		secretFileCandidate{name: "public_imap_tls_key", path: cfg.PublicIMAPTLSKeyFile},
		secretFileCandidate{name: "admin_path", path: cfg.AdminPathFile},
	)

	seen := make(map[string]struct{}, len(raw))
	out := make([]secretFileCandidate, 0, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item.path)
		if trimmed == "" {
			continue
		}
		cleaned := filepath.Clean(trimmed)
		if _, exists := seen[cleaned]; exists {
			continue
		}
		seen[cleaned] = struct{}{}
		out = append(out, secretFileCandidate{name: item.name, path: cleaned})
	}
	return out
}

func checkSecretParentDirSafe(dir string) error {
	return checkSecretParentDirSafeVisited(dir, make(map[string]struct{}), 0)
}

func checkSecretParentDirSafeVisited(dir string, visited map[string]struct{}, depth int) error {
	if depth > 40 {
		return fmt.Errorf("directory symlink depth limit exceeded at %s", dir)
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("cannot resolve directory %s: %w", dir, err)
	}
	cur := filepath.Clean(absDir)
	for {
		if _, seen := visited[cur]; seen {
			return nil
		}
		visited[cur] = struct{}{}

		linfo, lerr := os.Lstat(cur)
		if lerr != nil {
			return fmt.Errorf("cannot inspect directory %s: %w", cur, lerr)
		}
		if linfo.Mode()&os.ModeSymlink != 0 {
			// Follow directory symlinks one hop at a time so every intermediate
			// symlink node's own parent/ancestor chain is also verified.
			target, rerr := os.Readlink(cur)
			if rerr != nil {
				return fmt.Errorf("cannot read directory symlink %s: %w", cur, rerr)
			}
			if !filepath.IsAbs(target) {
				baseDir := filepath.Dir(cur)
				if realBase, evalErr := filepath.EvalSymlinks(baseDir); evalErr == nil {
					baseDir = realBase
				}
				target = filepath.Join(baseDir, target)
			}
			if err := checkSecretParentDirSafeVisited(filepath.Clean(target), visited, depth+1); err != nil {
				return err
			}
		}
		info, err := os.Stat(cur)
		if err != nil {
			return fmt.Errorf("cannot inspect directory %s: %w", cur, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", cur)
		}
		perm := info.Mode().Perm()
		if perm&0o002 != 0 && info.Mode()&os.ModeSticky == 0 {
			return fmt.Errorf("directory %s is world-writable (%04o) without sticky bit", cur, perm)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}

// validateSecretSymlink safely resolves a symbolic link secret file (supporting
// Let's Encrypt /etc/letsencrypt/live/... and Kubernetes Secret ..data/... mounts)
// without ever mutating the link target. It rejects dangling/cyclic/unreadable
// links, non-regular targets, targets wider than 0600, and links or targets
// residing in world-writable directories lacking the sticky bit.
func validateSecretSymlink(item secretFileCandidate, linkInfo os.FileInfo) *SecretFilePermissionIssue {
	// Verify the directory containing the symlink itself and any intermediate
	// symlink hops before trusting the resolved target.
	cur := item.path
	for hop := 0; hop < 40; hop++ {
		dir := filepath.Dir(cur)
		if err := checkSecretParentDirSafe(dir); err != nil {
			return &SecretFilePermissionIssue{
				Name:    item.name,
				Path:    item.path,
				Mode:    linkInfo.Mode().String(),
				Message: fmt.Sprintf("secret file %s is a symbolic link in an unsafe directory: %v", item.path, err),
			}
		}
		fi, err := os.Lstat(cur)
		if err != nil {
			break
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			break
		}
		nextTarget, err := os.Readlink(cur)
		if err != nil {
			return &SecretFilePermissionIssue{
				Name:    item.name,
				Path:    item.path,
				Mode:    linkInfo.Mode().String(),
				Message: fmt.Sprintf("secret file %s is an unreadable symbolic link: %v", item.path, err),
			}
		}
		if !filepath.IsAbs(nextTarget) {
			baseDir := dir
			if realBase, evalErr := filepath.EvalSymlinks(dir); evalErr == nil {
				baseDir = realBase
			}
			nextTarget = filepath.Join(baseDir, nextTarget)
		}
		cur = filepath.Clean(nextTarget)
	}

	resolved, err := filepath.EvalSymlinks(item.path)
	if err != nil {
		return &SecretFilePermissionIssue{
			Name:    item.name,
			Path:    item.path,
			Mode:    linkInfo.Mode().String(),
			Message: fmt.Sprintf("secret file %s is a broken or unresolvable symbolic link: %v", item.path, err),
		}
	}
	if err := checkSecretParentDirSafe(filepath.Dir(resolved)); err != nil {
		return &SecretFilePermissionIssue{
			Name:    item.name,
			Path:    item.path,
			Mode:    linkInfo.Mode().String(),
			Message: fmt.Sprintf("secret file %s (symbolic link -> %s) target resides in an unsafe directory: %v", item.path, resolved, err),
		}
	}
	targetInfo, err := os.Lstat(resolved)
	if err != nil {
		return &SecretFilePermissionIssue{
			Name:    item.name,
			Path:    item.path,
			Mode:    linkInfo.Mode().String(),
			Message: fmt.Sprintf("secret file %s (symbolic link -> %s) target cannot be inspected: %v", item.path, resolved, err),
		}
	}
	perm := targetInfo.Mode().Perm()
	if !targetInfo.Mode().IsRegular() || perm&0o077 != 0 {
		return &SecretFilePermissionIssue{
			Name:    item.name,
			Path:    item.path,
			Mode:    fmt.Sprintf("%04o", perm),
			Message: fmt.Sprintf("secret file %s (symbolic link -> %s) has mode %04o; regular file with chmod 600 recommended", item.path, resolved, perm),
		}
	}
	return nil
}

// AuditSecretFilePermissions inspects all configured secret files without
// mutating filesystem metadata. It is safe for read-only health/self-check
// endpoints and skips permission checks on Windows.
func AuditSecretFilePermissions(cfg Config) []SecretFilePermissionIssue {
	if runtime.GOOS == "windows" {
		return nil
	}
	var issues []SecretFilePermissionIssue
	for _, item := range secretFileCandidates(cfg) {
		linkInfo, lstatErr := os.Lstat(item.path)
		if os.IsNotExist(lstatErr) {
			continue
		}
		if lstatErr != nil {
			issues = append(issues, SecretFilePermissionIssue{
				Name:    item.name,
				Path:    item.path,
				Message: fmt.Sprintf("无法读取密钥文件权限: %v", lstatErr),
			})
			continue
		}
		if err := checkSecretParentDirSafe(filepath.Dir(item.path)); err != nil {
			issues = append(issues, SecretFilePermissionIssue{
				Name:    item.name,
				Path:    item.path,
				Mode:    fmt.Sprintf("%04o", linkInfo.Mode().Perm()),
				Message: fmt.Sprintf("secret file %s resides in an unsafe directory: %v", item.path, err),
			})
			continue
		}
		if linkInfo.Mode()&os.ModeSymlink != 0 {
			if issue := validateSecretSymlink(item, linkInfo); issue != nil {
				issues = append(issues, *issue)
			}
			continue
		}
		perm := linkInfo.Mode().Perm()
		if !linkInfo.Mode().IsRegular() || perm&0o077 != 0 {
			issues = append(issues, SecretFilePermissionIssue{
				Name:    item.name,
				Path:    item.path,
				Mode:    fmt.Sprintf("%04o", perm),
				Message: fmt.Sprintf("secret file %s has mode %04o; regular file with chmod 600 recommended", item.path, perm),
			})
		}
	}
	return issues
}

func isReadOnlyOrPermError(err error) bool {
	return errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.EPERM) || errors.Is(err, os.ErrPermission)
}

// EnforceSecretFilePermissions checks secret file modes at process startup.
// Non-read-only main processes attempt a single chmod 0600 on overly permissive
// regular files; read-only volumes (:ro), EPERM/ErrPermission, or read-only
// worker processes emit structured WARN logs instead of crashing unless
// cfg.StrictSecretPerms is explicitly enabled.
func EnforceSecretFilePermissions(cfg Config, readOnly bool, logger *slog.Logger) ([]SecretFilePermissionIssue, error) {
	if runtime.GOOS == "windows" {
		return nil, nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	var issues []SecretFilePermissionIssue
	for _, item := range secretFileCandidates(cfg) {
		linkInfo, lstatErr := os.Lstat(item.path)
		if os.IsNotExist(lstatErr) {
			continue
		}
		if lstatErr != nil {
			issue := SecretFilePermissionIssue{
				Name:    item.name,
				Path:    item.path,
				Message: fmt.Sprintf("无法读取密钥文件权限: %v", lstatErr),
			}
			issues = append(issues, issue)
			logger.Warn("密钥文件权限检查失败",
				"secret_name", item.name,
				"path", item.path,
				"read_only_process", readOnly,
				"error", lstatErr,
			)
			continue
		}
		if err := checkSecretParentDirSafe(filepath.Dir(item.path)); err != nil {
			issue := SecretFilePermissionIssue{
				Name:    item.name,
				Path:    item.path,
				Mode:    fmt.Sprintf("%04o", linkInfo.Mode().Perm()),
				Message: fmt.Sprintf("secret file %s resides in an unsafe directory: %v", item.path, err),
			}
			issues = append(issues, issue)
			logger.Warn("密钥文件所在目录权限不安全",
				"secret_name", item.name,
				"path", item.path,
				"mode", issue.Mode,
				"message", issue.Message,
				"read_only_process", readOnly,
				"strict_secret_perms", cfg.StrictSecretPerms,
			)
			continue
		}
		if linkInfo.Mode()&os.ModeSymlink != 0 {
			// Never auto-chmod through a symbolic link; only validate the resolved target.
			if issue := validateSecretSymlink(item, linkInfo); issue != nil {
				issues = append(issues, *issue)
				logger.Warn("密钥符号链接校验未通过",
					"secret_name", item.name,
					"path", item.path,
					"mode", issue.Mode,
					"message", issue.Message,
					"read_only_process", readOnly,
					"strict_secret_perms", cfg.StrictSecretPerms,
				)
			}
			continue
		}
		info := linkInfo
		perm := info.Mode().Perm()
		if info.Mode().IsRegular() && perm&0o077 == 0 {
			continue
		}
		if !readOnly && info.Mode().IsRegular() {
			chmodErr := os.Chmod(item.path, 0o600)
			if chmodErr == nil {
				if recheck, recheckErr := os.Stat(item.path); recheckErr == nil && recheck.Mode().IsRegular() && recheck.Mode().Perm()&0o077 == 0 {
					logger.Info("已自动收紧密钥文件权限至 0600",
						"secret_name", item.name,
						"path", item.path,
						"previous_mode", fmt.Sprintf("%04o", perm),
						"mode", fmt.Sprintf("%04o", recheck.Mode().Perm()),
					)
					continue
				}
			} else {
				issue := SecretFilePermissionIssue{
					Name:    item.name,
					Path:    item.path,
					Mode:    fmt.Sprintf("%04o", perm),
					Message: fmt.Sprintf("secret file %s has mode %04o; chmod 600 failed: %v", item.path, perm, chmodErr),
				}
				issues = append(issues, issue)
				logger.Warn("密钥文件权限过宽且无法自动收紧，请在宿主机执行 chmod 600",
					"secret_name", item.name,
					"path", item.path,
					"mode", issue.Mode,
					"readonly_or_eperm", isReadOnlyOrPermError(chmodErr),
					"strict_secret_perms", cfg.StrictSecretPerms,
					"error", chmodErr,
				)
				continue
			}
		}
		issue := SecretFilePermissionIssue{
			Name:    item.name,
			Path:    item.path,
			Mode:    fmt.Sprintf("%04o", perm),
			Message: fmt.Sprintf("secret file %s has mode %04o; regular file with chmod 600 recommended", item.path, perm),
		}
		issues = append(issues, issue)
		logger.Warn("密钥文件权限过宽，建议收紧为 0600",
			"secret_name", item.name,
			"path", item.path,
			"mode", issue.Mode,
			"read_only_process", readOnly,
			"strict_secret_perms", cfg.StrictSecretPerms,
		)
	}
	if len(issues) > 0 && cfg.StrictSecretPerms {
		paths := make([]string, 0, len(issues))
		for _, item := range issues {
			paths = append(paths, item.Path)
		}
		return issues, fmt.Errorf("ICLOUD_API_STRICT_SECRET_PERMS=true: 发现 %d 个密钥文件权限不符合 0600 要求 (%s)", len(issues), strings.Join(paths, ", "))
	}
	return issues, nil
}

// AuditSecurityConfigWarnings returns non-blocking security configuration
// warnings active under GIN_MODE=release.
func AuditSecurityConfigWarnings(cfg Config) []SecurityConfigWarning {
	if !strings.EqualFold(strings.TrimSpace(cfg.GinMode), "release") {
		return nil
	}
	var warnings []SecurityConfigWarning
	if !cfg.CookieSecure {
		warnings = append(warnings, SecurityConfigWarning{
			Code:    "release_cookie_insecure",
			Message: "GIN_MODE=release 下未启用 ICLOUD_API_COOKIE_SECURE，管理会话 Cookie 可能在明文传输中暴露",
			Detail:  "请通过 HTTPS 反向代理对外服务并将 ICLOUD_API_COOKIE_SECURE 设为 true",
		})
	}
	if cfg.AllowRawAPIKeyInQuery {
		warnings = append(warnings, SecurityConfigWarning{
			Code:    "release_raw_api_key_in_query",
			Message: "GIN_MODE=release 下启用了 ICLOUD_API_ALLOW_RAW_API_KEY_IN_QUERY，明文 API Key 可能被代理与访问日志记录",
			Detail:  "请尽快迁移为请求头认证并关闭 ICLOUD_API_ALLOW_RAW_API_KEY_IN_QUERY",
		})
	}
	if HasBroadPrivateTrustedProxies(cfg) {
		warnings = append(warnings, SecurityConfigWarning{
			Code:    "release_broad_trusted_proxies",
			Message: "GIN_MODE=release 下 ICLOUD_API_TRUSTED_PROXIES 配置了宽泛私有网段，同网段来源可能伪造 X-Forwarded-For",
			Detail:  "请将 ICLOUD_API_TRUSTED_PROXIES 收紧为具体反向代理网关 IP 或精确 CIDR（如 127.0.0.1,::1）",
		})
	}
	return warnings
}

// LogSecurityConfigWarnings emits structured WARN logs for any release-mode
// security configuration warnings without blocking startup.
func LogSecurityConfigWarnings(cfg Config, logger *slog.Logger) {
	warnings := AuditSecurityConfigWarnings(cfg)
	if len(warnings) == 0 {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	for _, item := range warnings {
		logger.Warn(item.Message,
			"warning_code", item.Code,
			"detail", item.Detail,
			"gin_mode", cfg.GinMode,
		)
	}
}
