package systemupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestVerifyManifestSignature(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ICLOUD_API_UPDATE_PUBLIC_KEY", base64.StdEncoding.EncodeToString(public))
	manifest := []byte("digest  icloud-api-linux-amd64.tar.gz\n")
	signature := ed25519.Sign(private, manifest)
	if err := verifyManifestSignature(manifest, []byte(base64.StdEncoding.EncodeToString(signature))); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	signature[0] ^= 1
	if err := verifyManifestSignature(manifest, []byte(base64.StdEncoding.EncodeToString(signature))); err == nil {
		t.Fatal("modified signature accepted")
	}
}

func TestInstallAssetsRejectsVersionMismatch(t *testing.T) {
	release := Release{LatestVersion: "1.2.3", Assets: []Asset{
		{Name: "icloud-api-v9.9.9-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz", URL: "https://updates.example.invalid/a", Size: 1},
		{Name: "SHA256SUMS", URL: "https://updates.example.invalid/s", Size: 1},
		{Name: "SHA256SUMS.sig", URL: "https://updates.example.invalid/g", Size: 1},
	}}
	if _, _, _, err := installAssets(release); err == nil {
		t.Fatal("archive with mismatched version accepted")
	}
}

func TestArchiveContentsRejectsInvalidEntryNames(t *testing.T) {
	a := new(archiveContents)
	if _, err := a.selectBinary("../icloud-api", 0o755, 10); err == nil {
		t.Fatal("parent traversal accepted")
	}
	if _, err := a.selectBinary("dir\\icloud-api", 0o755, 10); err == nil {
		t.Fatal("backslash path accepted")
	}
}

func TestExtractTarSelectsBinary(t *testing.T) {
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	tw := tar.NewWriter(gz)
	body := []byte("binary")
	if err := tw.WriteHeader(&tar.Header{Name: "bin/icloud-api", Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write(body)
	_ = tw.Close()
	_ = gz.Close()
	var out bytes.Buffer
	a := new(archiveContents)
	if err := a.extractTar(t.Context(), bytes.NewReader(compressed.Bytes()), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != string(body) || !a.found {
		t.Fatalf("extracted=%q found=%v", out.String(), a.found)
	}
}

func TestArchiveDigestRejectsMalformedEntry(t *testing.T) {
	if _, err := archiveDigest("bad line\n", "icloud-api.tar.gz"); err == nil {
		t.Fatal("malformed manifest accepted")
	}
}

func TestCheckBinaryVersionAfterClose(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script helper requires POSIX runtime")
	}
	path := filepath.Join(t.TempDir(), "fake-icloud-api")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("#!/bin/sh\necho v0.3.0-rc.10\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := checkBinaryVersion(t.Context(), path, "0.3.0-rc.10"); err != nil {
		t.Fatalf("matching version rejected: %v", err)
	}
	if err := checkBinaryVersion(t.Context(), path, "0.3.0-rc.99"); err == nil {
		t.Fatal("mismatched version accepted")
	}
}
