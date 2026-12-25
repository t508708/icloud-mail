//go:build (darwin && !ios) || linux

package unicorn

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

func TestValidateOverrideLibraryPathSecurityChecks(t *testing.T) {
	dir := t.TempDir()
	libPath := filepath.Join(dir, "libunicorn.so.2")
	payload := []byte("synthetic-unicorn-binary-content")
	if err := os.WriteFile(libPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(sum[:])

	// Valid non-symlink, owner-only regular file without SHA-256 or with matching SHA-256.
	if got, err := validateOverrideLibraryPath(libPath, ""); err != nil || got != libPath {
		t.Fatalf("expected valid path, got %q err=%v", got, err)
	}
	if got, err := validateOverrideLibraryPath(libPath, wantHex); err != nil || got != libPath {
		t.Fatalf("expected valid path with matching sha256, got %q err=%v", got, err)
	}

	// Wrong SHA-256 or malformed SHA-256 must fail closed.
	if _, err := validateOverrideLibraryPath(libPath, hex.EncodeToString(make([]byte, 32))); err == nil {
		t.Fatal("expected sha256 mismatch to be rejected")
	}
	if _, err := validateOverrideLibraryPath(libPath, "not-hex"); err == nil {
		t.Fatal("expected malformed sha256 to be rejected")
	}

	// Symlink must be rejected.
	linkPath := filepath.Join(dir, "link.so")
	if err := os.Symlink(libPath, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := validateOverrideLibraryPath(linkPath, ""); err == nil {
		t.Fatal("expected symlink override path to be rejected")
	}
	if ok, err := fileMatchesSHA256(linkPath, wantHex); ok || err != nil {
		t.Fatalf("expected fileMatchesSHA256 to reject symlink (ok=false), got ok=%v err=%v", ok, err)
	}

	// Directory must be rejected.
	if _, err := validateOverrideLibraryPath(dir, ""); err == nil {
		t.Fatal("expected directory override path to be rejected")
	}
	if ok, err := fileMatchesSHA256(dir, wantHex); ok || err != nil {
		t.Fatalf("expected fileMatchesSHA256 to reject directory (ok=false), got ok=%v err=%v", ok, err)
	}

	// Group-writable or world-writable file must be rejected.
	for _, mode := range []os.FileMode{0o620, 0o664, 0o666} {
		if err := os.Chmod(libPath, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := validateOverrideLibraryPath(libPath, ""); err == nil {
			t.Fatalf("expected writable mode %04o to be rejected", mode)
		}
	}
}

func TestDlopenLibraryOnceIsSingletonAndConcurrentSafe(t *testing.T) {
	compiler, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc not available")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "dummy.c")
	so := filepath.Join(dir, "libdummy_unicorn_test.so")
	if err := os.WriteFile(src, []byte("int sidecar_unicorn_once_probe(void) { return 42; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(compiler, "-shared", "-fPIC", "-Wall", "-Wextra", "-Werror", "-o", so, src).CombinedOutput(); err != nil {
		t.Fatalf("compile dummy so: %s: %v", out, err)
	}

	const goroutines = 16
	handles := make([]uintptr, goroutines)
	errs := make([]error, goroutines)
	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			handles[idx], errs[idx] = dlopenLibraryOnce(so)
		}(i)
	}
	wg.Wait()

	var first uintptr
	for i := range goroutines {
		if errs[i] != nil {
			t.Fatalf("goroutine %d dlopenLibraryOnce failed: %v", i, errs[i])
		}
		if handles[i] == 0 {
			t.Fatalf("goroutine %d returned zero handle", i)
		}
		if first == 0 {
			first = handles[i]
		} else if handles[i] != first {
			t.Fatalf("expected singleton handle %#x, goroutine %d got %#x", first, i, handles[i])
		}
	}

	// Loading a nonexistent path must fail and NOT poison subsequent lookups.
	missing := filepath.Join(dir, "missing.so")
	if _, err := dlopenLibraryOnce(missing); err == nil {
		t.Fatal("expected error for missing shared library")
	}
	loadedLibrariesMu.Lock()
	_, stillCached := loadedLibraries[missing]
	loadedLibrariesMu.Unlock()
	if stillCached {
		t.Fatal("failed dlopen attempt must be evicted from loadedLibraries")
	}
}
