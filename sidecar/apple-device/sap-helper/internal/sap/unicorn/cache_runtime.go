//go:build !ios

package unicorn

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var artifactHTTPClient = &http.Client{Timeout: 2 * time.Minute}

type runtimePaths struct {
	library      string
	dependencies []string
}

func validateOverrideLibraryPath(rawPath, expectedSHA256 string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(rawPath))
	if clean == "" || clean == "." {
		return "", fmt.Errorf("SIDECAR_UNICORN_LIBRARY_PATH is empty")
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return "", fmt.Errorf("SIDECAR_UNICORN_LIBRARY_PATH invalid (%q): %w", clean, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("SIDECAR_UNICORN_LIBRARY_PATH must not be a symlink (%q)", clean)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("SIDECAR_UNICORN_LIBRARY_PATH must be a regular file (%q)", clean)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return "", fmt.Errorf("SIDECAR_UNICORN_LIBRARY_PATH must not be group/world writable (%q, mode %04o)", clean, info.Mode().Perm())
	}
	if info.Size() <= 0 || info.Size() > maxArtifactSize {
		return "", fmt.Errorf("SIDECAR_UNICORN_LIBRARY_PATH size out of range (%d bytes)", info.Size())
	}
	expected := strings.ToLower(strings.TrimSpace(expectedSHA256))
	if expected != "" {
		if len(expected) != 64 {
			return "", fmt.Errorf("SIDECAR_UNICORN_LIBRARY_SHA256 must be 64 hex chars")
		}
		if _, err := hex.DecodeString(expected); err != nil {
			return "", fmt.Errorf("SIDECAR_UNICORN_LIBRARY_SHA256 invalid hex: %w", err)
		}
		ok, err := fileMatchesSHA256(clean, expected)
		if err != nil {
			return "", fmt.Errorf("verify SIDECAR_UNICORN_LIBRARY_PATH sha256: %w", err)
		}
		if !ok {
			return "", fmt.Errorf("SIDECAR_UNICORN_LIBRARY_PATH sha256 mismatch")
		}
	}
	return clean, nil
}

func cachedRuntimePaths(ctx context.Context) (runtimePaths, error) {
	if override := strings.TrimSpace(os.Getenv("SIDECAR_UNICORN_LIBRARY_PATH")); override != "" {
		clean, err := validateOverrideLibraryPath(override, os.Getenv("SIDECAR_UNICORN_LIBRARY_SHA256"))
		if err != nil {
			return runtimePaths{}, err
		}
		prepared, err := prepareRuntimeLibrary(clean)
		if err != nil {
			return runtimePaths{}, err
		}
		if filepath.Clean(prepared) != clean {
			if _, err := validateOverrideLibraryPath(prepared, ""); err != nil {
				return runtimePaths{}, err
			}
		}
		return runtimePaths{library: prepared}, nil
	}

	goos := runtime.GOOS
	if goos == "linux" && linuxUsesMusl() {
		goos = "linux-musl"
	}

	selected, err := artifactFor(goos, runtime.GOARCH)
	if err != nil {
		return runtimePaths{}, err
	}

	cache, err := os.UserCacheDir()
	if err != nil {
		return runtimePaths{}, fmt.Errorf("locate user cache: %w", err)
	}

	root := filepath.Join(cache, "ipatool", "unicorn", unicornVersion)
	paths := runtimePaths{dependencies: make([]string, 0, len(selected.dependencies))}

	for _, dependency := range selected.dependencies {
		path, err := ensureLibrary(ctx, root, dependency, artifactHTTPClient)
		if err != nil {
			return runtimePaths{}, err
		}

		paths.dependencies = append(paths.dependencies, path)
	}

	paths.library, err = ensureLibrary(ctx, root, selected, artifactHTTPClient)
	if err != nil {
		return runtimePaths{}, err
	}

	paths.library, err = prepareRuntimeLibrary(paths.library)
	if err != nil {
		return runtimePaths{}, err
	}

	return paths, nil
}
