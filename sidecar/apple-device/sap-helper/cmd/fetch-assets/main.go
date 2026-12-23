package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"sidecar-sap-helper/internal/sap/assets"
	"sidecar-sap-helper/internal/sap/unicorn"
)

type fetchedFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type fetchReport struct {
	CacheDir string        `json:"cache_dir"`
	Files    []fetchedFile `json:"files"`
}

func sha256File(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func main() {
	var (
		cacheDir    string
		timeout     time.Duration
		skipApple   bool
		skipUnicorn bool
	)
	flag.StringVar(&cacheDir, "cache-dir", "", "Target XDG_CACHE_HOME directory (creates ipatool/sap/... and ipatool/unicorn/...)")
	flag.DurationVar(&timeout, "timeout", 5*time.Minute, "Overall download and extraction timeout")
	flag.BoolVar(&skipApple, "skip-apple", false, "Skip fetching Apple SAP assets from Apple Software Update CDN")
	flag.BoolVar(&skipUnicorn, "skip-unicorn", false, "Skip fetching Unicorn 2.1.4 runtime wheel from PyPI")
	flag.Parse()

	if cacheDir != "" {
		absDir, err := filepath.Abs(cacheDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "resolve cache-dir: %v\n", err)
			os.Exit(1)
		}
		if err := os.MkdirAll(absDir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "create cache-dir: %v\n", err)
			os.Exit(1)
		}
		if err := os.Setenv("XDG_CACHE_HOME", absDir); err != nil {
			fmt.Fprintf(os.Stderr, "set XDG_CACHE_HOME: %v\n", err)
			os.Exit(1)
		}
	}

	resolvedCache, err := os.UserCacheDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve user cache dir: %v\n", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	report := fetchReport{CacheDir: resolvedCache}

	if !skipApple {
		fmt.Fprintln(os.Stderr, "[fetch-assets] Ensuring Apple SAP assets from official Apple Software Update CDN (OSXUpd10.9.pkg)...")
		if _, err := assets.Load(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "[fetch-assets] Apple SAP assets failed: %v\n", err)
			os.Exit(1)
		}
		sapDir := filepath.Join(resolvedCache, "ipatool", "sap", "apple-assets-v2")
		for _, name := range []string{"CommerceCore", "CommerceKit", "CoreFP", "CoreFP.icxs"} {
			p := filepath.Join(sapDir, name)
			n, sum, err := sha256File(p)
			if err != nil {
				fmt.Fprintf(os.Stderr, "[fetch-assets] verify %s failed: %v\n", p, err)
				os.Exit(1)
			}
			report.Files = append(report.Files, fetchedFile{Path: p, Bytes: n, SHA256: sum})
		}
	}

	if !skipUnicorn {
		fmt.Fprintln(os.Stderr, "[fetch-assets] Ensuring Unicorn 2.1.4 runtime from PyPI official wheel...")
		libPath, err := unicorn.Prefetch(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[fetch-assets] Unicorn runtime failed: %v\n", err)
			os.Exit(1)
		}
		n, sum, err := sha256File(libPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[fetch-assets] verify %s failed: %v\n", libPath, err)
			os.Exit(1)
		}
		report.Files = append(report.Files, fetchedFile{Path: libPath, Bytes: n, SHA256: sum})
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		fmt.Fprintf(os.Stderr, "encode report: %v\n", err)
		os.Exit(1)
	}
}
