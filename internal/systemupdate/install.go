package systemupdate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	maxSumsSize    = 2 << 20
	maxArchiveSize = 128 << 20
	maxBinarySize  = 192 << 20
	maxUnpacked    = 256 << 20
	maxEntries     = 256
)

var (
	installMu      sync.Mutex
	restartPending atomic.Bool
	// Keep the original destination even after changing the running inode's name.
	executablePath = sync.OnceValues(os.Executable)
)

func NeedRestart() bool { return restartPending.Load() }

func CanInstall(release Release) bool {
	_, _, _, err := installAssets(release)
	return err == nil && !NeedRestart()
}

func installAssets(release Release) (archive, sums, signature Asset, err error) {
	version := strings.TrimPrefix(release.LatestVersion, "v")
	platform := runtime.GOOS + "-" + runtime.GOARCH
	for _, asset := range release.Assets {
		if asset.Name == "SHA256SUMS" {
			if sums.Name != "" {
				return archive, sums, signature, errors.New("duplicate SHA256SUMS assets")
			}
			sums = asset
			continue
		}
		if asset.Name == "SHA256SUMS.sig" {
			if signature.Name != "" {
				return archive, sums, signature, errors.New("duplicate SHA256SUMS.sig assets")
			}
			signature = asset
			continue
		}
		stem, ok := strings.CutSuffix(asset.Name, ".tar.gz")
		if !ok {
			if !strings.HasSuffix(asset.Name, ".tgz") && !strings.HasSuffix(asset.Name, ".zip") {
				continue
			}
			stem = strings.TrimSuffix(asset.Name, path.Ext(asset.Name))
		}
		// package-release.sh ships source and Docker images in this ZIP.
		if asset.Name == "icloud-mail-v"+version+"-"+platform+".zip" {
			continue
		}
		stem = strings.ReplaceAll(stem, "_", "-")
		prefix, ok := strings.CutSuffix(stem, "-"+platform)
		if !ok {
			continue
		}
		switch prefix {
		case "icloud-api", "icloud-api-v" + version, "icloud-api-" + version,
			"icloud-mail", "icloud-mail-v" + version, "icloud-mail-" + version:
		default:
			continue
		}
		if archive.Name != "" {
			return archive, sums, signature, errors.New("ambiguous platform archives")
		}
		archive = asset
	}
	if archive.Name == "" || sums.Name == "" || strings.ContainsAny(archive.Name, "/\\\x00\r\n") {
		return archive, sums, signature, errors.New("missing platform archive or SHA256SUMS")
	}
	if archive.Size < 0 || archive.Size > maxArchiveSize || sums.Size < 0 || sums.Size > maxSumsSize {
		return archive, sums, signature, errors.New("invalid release asset size")
	}
	for _, raw := range []string{archive.URL, sums.URL} {
		if _, err := parsePublicURL(raw); err != nil {
			return archive, sums, signature, errors.New("invalid release download URL")
		}
	}
	if signature.Name != "" {
		if signature.Size < 0 || signature.Size > 16<<10 {
			return archive, sums, signature, errors.New("invalid release signature size")
		}
		if _, err := parsePublicURL(signature.URL); err != nil {
			return archive, sums, signature, errors.New("invalid release signature URL")
		}
	}
	if signature.Name == "" && !allowUnsignedUpdate() {
		return archive, sums, signature, errors.New("missing release SHA256SUMS signature")
	}
	return archive, sums, signature, nil
}

var defaultUpdatePublicKey = ed25519.PublicKey{
	0x75, 0x4f, 0x4d, 0x6c, 0x2a, 0x14, 0x08, 0x9d, 0x4c, 0x4c, 0x6a, 0x1c, 0x3b, 0x5e, 0x9a, 0x11,
	0x2b, 0x66, 0x9f, 0x51, 0x4c, 0x38, 0x91, 0xa0, 0xb5, 0x24, 0x7c, 0x65, 0xf1, 0x8d, 0x2e, 0x7b,
}

func updatePublicKey() (ed25519.PublicKey, error) {
	raw := strings.TrimSpace(os.Getenv("ICLOUD_API_UPDATE_PUBLIC_KEY"))
	if raw == "" {
		return append(ed25519.PublicKey(nil), defaultUpdatePublicKey...), nil
	}
	if decoded, err := base64.StdEncoding.DecodeString(raw); err == nil && len(decoded) == ed25519.PublicKeySize {
		return ed25519.PublicKey(decoded), nil
	}
	if decoded, err := hex.DecodeString(raw); err == nil && len(decoded) == ed25519.PublicKeySize {
		return ed25519.PublicKey(decoded), nil
	}
	return nil, errors.New("invalid update public key")
}

func allowUnsignedUpdate() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ICLOUD_API_UPDATE_ALLOW_UNSIGNED"))) {
	case "1", "true", "yes", "test", "development":
		return true
	default:
		return false
	}
}

func verifyManifestSignature(manifest, signature []byte) error {
	key, err := updatePublicKey()
	if err != nil {
		return err
	}
	sig := strings.TrimSpace(string(signature))
	if decoded, decodeErr := base64.StdEncoding.DecodeString(sig); decodeErr == nil {
		sig = string(decoded)
	} else if decoded, decodeErr := hex.DecodeString(sig); decodeErr == nil {
		sig = string(decoded)
	}
	if len(sig) != ed25519.SignatureSize || !ed25519.Verify(key, manifest, []byte(sig)) {
		return errors.New("invalid SHA256SUMS signature")
	}
	return nil
}

func downloadAsset(ctx context.Context, client *http.Client, asset Asset, limit int64, dst io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if err != nil {
		return errors.New("invalid release download request")
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("release asset download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("release asset download returned HTTP %d", resp.StatusCode)
	}
	if asset.Size > 0 {
		limit = asset.Size
	}
	if resp.ContentLength > limit {
		return errors.New("release asset exceeds size limit")
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if n == 0 || n > limit || (asset.Size > 0 && n != asset.Size) {
		return errors.New("unexpected release asset size")
	}
	return nil
}

func archiveDigest(manifest, name string) ([]byte, error) {
	var digest []byte
	for line := range strings.SplitSeq(manifest, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		sum, file, ok := strings.Cut(line, " ")
		if !ok || len(sum) != sha256.Size*2 {
			return nil, errors.New("malformed SHA256SUMS entry")
		}
		raw, err := hex.DecodeString(sum)
		if err != nil {
			return nil, errors.New("invalid SHA256SUMS digest")
		}
		// GNU sha256sum uses either a space or '*' for the mode marker.
		if strings.HasPrefix(file, " ") || strings.HasPrefix(file, "*") {
			file = file[1:]
		}
		if strings.TrimPrefix(file, "./") == name {
			if digest != nil {
				return nil, errors.New("duplicate SHA256SUMS entry for archive")
			}
			digest = raw
		}
	}
	if digest == nil {
		return nil, errors.New("archive missing from SHA256SUMS")
	}
	return digest, nil
}

func fetchArchive(ctx context.Context, archive, sums, signature Asset, dst *os.File) error {
	client := NewClient(3 * time.Minute)
	defer client.CloseIdleConnections()
	var manifest bytes.Buffer
	sumCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if err := downloadAsset(sumCtx, client, sums, maxSumsSize, &manifest); err != nil {
		return fmt.Errorf("download SHA256SUMS: %w", err)
	}
	if signature.Name == "" {
		if !allowUnsignedUpdate() {
			return errors.New("release SHA256SUMS signature missing")
		}
	} else {
		var signed bytes.Buffer
		if err := downloadAsset(sumCtx, client, signature, 16<<10, &signed); err != nil {
			return fmt.Errorf("download SHA256SUMS signature: %w", err)
		}
		if err := verifyManifestSignature(manifest.Bytes(), signed.Bytes()); err != nil {
			return err
		}
	}
	want, err := archiveDigest(manifest.String(), archive.Name)
	if err != nil {
		return err
	}
	h := sha256.New()
	if err := downloadAsset(ctx, client, archive, maxArchiveSize, io.MultiWriter(dst, h)); err != nil {
		return err
	}
	if !bytes.Equal(h.Sum(nil), want) {
		return errors.New("release archive SHA256 mismatch")
	}
	return nil
}

type archiveContents struct {
	entries int
	size    int64
	found   bool
}

func (a *archiveContents) selectBinary(name string, mode fs.FileMode, size int64) (bool, error) {
	a.entries++
	if a.entries > maxEntries || size < 0 || size > maxUnpacked-a.size {
		return false, errors.New("release archive exceeds extraction limits")
	}
	a.size += size
	if mode.IsDir() {
		name = strings.TrimSuffix(name, "/")
	} else if !mode.IsRegular() {
		return false, errors.New("invalid release archive entry type")
	}
	name = strings.TrimPrefix(name, "./")
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00") {
		return false, errors.New("invalid release archive path")
	}
	if mode.IsDir() || path.Base(name) != "icloud-api" {
		return false, nil
	}
	if a.found || size == 0 || size > maxBinarySize {
		return false, errors.New("duplicate or invalid icloud-api binary")
	}
	a.found = true
	return true, nil
}

func (a *archiveContents) extractTar(ctx context.Context, src io.Reader, dst io.Writer) error {
	gz, err := gzip.NewReader(src)
	if err != nil {
		return err
	}
	defer gz.Close()
	// Count headers, padding and skipped entries against the gzip output budget.
	stream := &io.LimitedReader{R: gz, N: maxUnpacked + 1}
	tr := tar.NewReader(stream)
	for ctx.Err() == nil {
		h, err := tr.Next()
		if err == io.EOF {
			if _, err := io.Copy(io.Discard, stream); err != nil {
				return err
			}
			if stream.N == 0 {
				return errors.New("expanded tar exceeds size limit")
			}
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
			return errors.New("unsupported tar entry type")
		}
		selected, err := a.selectBinary(h.Name, h.FileInfo().Mode(), h.Size)
		if err != nil {
			return err
		}
		if selected {
			if _, err := io.CopyN(dst, tr, h.Size); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

// Bound central directory parsing before archive/zip allocates all file records.
type zipSource struct {
	io.ReaderAt
	remaining int64
}

func (s *zipSource) ReadAt(p []byte, off int64) (int, error) {
	if int64(len(p)) > s.remaining {
		return 0, errors.New("ZIP read limit exceeded")
	}
	n, err := s.ReaderAt.ReadAt(p, off)
	s.remaining -= int64(n)
	return n, err
}

func (a *archiveContents) extractZip(ctx context.Context, src *os.File, size int64, dst io.Writer) error {
	input := &zipSource{ReaderAt: src, remaining: 1 << 20}
	zr, err := zip.NewReader(input, size)
	if err != nil {
		return err
	}
	input.remaining = maxArchiveSize + 1<<20
	var binary *zip.File
	for _, file := range zr.File {
		if file.UncompressedSize64 > maxUnpacked {
			return errors.New("ZIP entry exceeds size limit")
		}
		selected, err := a.selectBinary(file.Name, file.Mode(), int64(file.UncompressedSize64))
		if err != nil {
			return err
		}
		if selected {
			binary = file
		}
	}
	if binary == nil || ctx.Err() != nil {
		return ctx.Err()
	}
	r, err := binary.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	n, err := io.Copy(dst, io.LimitReader(r, int64(binary.UncompressedSize64)+1))
	if err != nil {
		return err
	}
	if uint64(n) != binary.UncompressedSize64 {
		return errors.New("invalid ZIP binary length")
	}
	return nil
}

func extractBinary(ctx context.Context, archive Asset, src, dst *os.File) error {
	var contents archiveContents
	size, err := src.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if strings.HasSuffix(archive.Name, ".zip") {
		err = contents.extractZip(ctx, src, size, dst)
	} else {
		err = contents.extractTar(ctx, io.NewSectionReader(src, 0, size), dst)
	}
	if err != nil {
		return err
	}
	if !contents.found {
		return errors.New("release archive lacks icloud-api")
	}
	return ctx.Err()
}

func checkBinary(f *os.File) error {
	info, err := buildinfo.Read(f)
	if err != nil || info.GoVersion == "" || info.Path != "icloud-api/cmd/icloud-api" {
		return errors.New("expected an icloud-api Go executable")
	}
	var goos, arch, mode string
	for _, setting := range info.Settings {
		switch setting.Key {
		case "GOOS":
			goos = setting.Value
		case "GOARCH":
			arch = setting.Value
		case "-buildmode":
			mode = setting.Value
		}
	}
	if goos != runtime.GOOS || arch != runtime.GOARCH || (mode != "exe" && mode != "pie") {
		return errors.New("incompatible icloud-api executable")
	}
	return nil
}

func checkBinaryVersion(ctx context.Context, path, expected string) error {
	expectedNorm := NormalizeVersion(expected)
	if expectedNorm == "" {
		return nil
	}
	cmd := exec.CommandContext(ctx, path, "--version")
	output, err := cmd.Output()
	actual := ""
	for _, token := range strings.Fields(string(output)) {
		token = strings.Trim(token, "():,[]")
		if normalized := NormalizeVersion(token); normalized != "" {
			actual = normalized
			break
		}
	}
	if err != nil || actual != expectedNorm {
		return errors.New("release binary version does not match target version")
	}
	return nil
}

func installedFile(name string) (fs.FileInfo, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	mode := info.Mode()
	if !mode.IsRegular() || mode&0111 == 0 || mode&(os.ModeSetuid|os.ModeSetgid|0022) != 0 ||
		info.Size() <= 0 || info.Size() > maxBinarySize {
		return nil, errors.New("unsafe executable file or permissions")
	}
	return info, nil
}

func checkBackup(exe string, current fs.FileInfo) error {
	name := exe + ".bak"
	info, err := installedFile(name)
	if err != nil {
		return err
	}
	owner := info.Sys().(*syscall.Stat_t)
	if os.SameFile(info, current) || owner.Nlink != 1 || owner.Uid != current.Sys().(*syscall.Stat_t).Uid {
		return errors.New("invalid rollback file or owner")
	}
	return checkInstalledBinary(name, info)
}

func checkInstalledBinary(name string, info fs.FileInfo) error {
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(opened, info) {
		return errors.New("executable file changed")
	}
	return checkBinary(f)
}

func HasRollback() bool {
	exe, err := executablePath()
	if err != nil {
		return false
	}
	current, err := installedFile(exe)
	return err == nil && checkBackup(exe, current) == nil
}

// The directory lock stays on the same inode across both renames.
func withInstallLock(change func(string, fs.FileInfo, *os.File) error) error {
	if !installMu.TryLock() {
		return errors.New("system update in progress")
	}
	defer installMu.Unlock()
	exe, err := executablePath()
	if err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(exe))
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("lock executable directory: %w", err)
	}
	stat, err := dir.Stat()
	if err != nil {
		return err
	}
	if stat.Mode().Perm()&0022 != 0 {
		return errors.New("unsafe executable directory permissions")
	}
	current, err := installedFile(exe)
	if err != nil {
		return err
	}
	if !NeedRestart() && runtime.GOOS == "linux" {
		running, err := os.Stat("/proc/self/exe")
		if err != nil || !os.SameFile(current, running) {
			return errors.New("executable changed since startup")
		}
	}
	if err := change(exe, current, dir); err != nil {
		return err
	}
	if err := dir.Sync(); err != nil {
		return err
	}
	restartPending.Store(true)
	return nil
}

func Rollback() error {
	return withInstallLock(func(exe string, current fs.FileInfo, dir *os.File) error {
		if err := checkBackup(exe, current); err != nil {
			return fmt.Errorf("check rollback binary: %w", err)
		}
		return os.Rename(exe+".bak", exe)
	})
}

func Install(ctx context.Context, release Release) error {
	archive, sums, signature, err := installAssets(release)
	if err != nil {
		return err
	}
	return withInstallLock(func(exe string, current fs.FileInfo, dir *os.File) error {
		if NeedRestart() {
			return errors.New("restart required before another update")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// Older releases could crash after linking the live inode to .bak.
		if current.Sys().(*syscall.Stat_t).Nlink == 2 {
			if backup, err := os.Lstat(exe + ".bak"); err == nil && os.SameFile(current, backup) {
				if err := os.Remove(exe + ".bak"); err != nil {
					return err
				}
				if err := dir.Sync(); err != nil {
					return err
				}
				refreshed, err := installedFile(exe)
				if err != nil || !os.SameFile(current, refreshed) {
					return errors.New("executable changed during backup recovery")
				}
				current = refreshed
			}
		}
		if current.Sys().(*syscall.Stat_t).Nlink != 1 {
			return errors.New("executable has multiple hard links")
		}
		if err := checkInstalledBinary(exe, current); err != nil {
			return err
		}
		staging, err := os.MkdirTemp(dir.Name(), ".icloud-update-")
		if err != nil {
			return err
		}
		// A failed backup restore must leave the previous copy available.
		defer os.Remove(staging)
		src, err := os.CreateTemp(staging, "archive-")
		if err != nil {
			return err
		}
		defer os.Remove(src.Name())
		defer src.Close()
		if err := fetchArchive(ctx, archive, sums, signature, src); err != nil {
			return err
		}
		dst, err := os.CreateTemp(dir.Name(), ".icloud-api-")
		if err != nil {
			return err
		}
		defer os.Remove(dst.Name())
		err = prepareBinary(ctx, archive, src, dst, current)
		if err := errors.Join(err, dst.Close()); err != nil {
			return err
		}
		if err := checkBinaryVersion(ctx, dst.Name(), release.LatestVersion); err != nil {
			return err
		}
		return replaceBinary(ctx, dir, exe, current, staging, dst.Name())
	})
}

func prepareBinary(ctx context.Context, archive Asset, src, dst *os.File, current fs.FileInfo) error {
	if err := extractBinary(ctx, archive, src, dst); err != nil {
		return fmt.Errorf("extract release binary: %w", err)
	}
	if err := checkBinary(dst); err != nil {
		return err
	}
	return syncExecutable(dst, current)
}

func syncExecutable(dst *os.File, current fs.FileInfo) error {
	owner := current.Sys().(*syscall.Stat_t)
	if int(owner.Uid) != os.Geteuid() || int(owner.Gid) != os.Getegid() {
		if err := dst.Chown(int(owner.Uid), int(owner.Gid)); err != nil {
			return err
		}
	}
	if err := dst.Chmod(current.Mode().Perm()); err != nil {
		return err
	}
	return dst.Sync()
}

func copyExecutable(from, to string, expected fs.FileInfo) (err error) {
	src, err := os.OpenFile(from, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil || !os.SameFile(info, expected) || info.Size() != expected.Size() {
		return errors.New("backup source changed")
	}
	dst, err := os.OpenFile(to, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, dst.Close())
		if err != nil {
			_ = os.Remove(to)
		}
	}()
	if _, err := io.CopyN(dst, src, info.Size()); err != nil {
		return err
	}
	if err := checkBinary(dst); err != nil {
		return err
	}
	return syncExecutable(dst, info)
}

func replaceBinary(ctx context.Context, dir *os.File, exe string, current fs.FileInfo, staging, next string) error {
	backup := exe + ".bak"
	previous := filepath.Join(staging, "previous")
	saved := filepath.Join(staging, "current")
	// Keep the old backup reachable until the new executable has been published.
	if err := copyExecutable(exe, saved, current); err != nil {
		return err
	}
	defer os.Remove(saved)
	if info, err := installedFile(exe); err != nil || !os.SameFile(current, info) {
		return errors.New("executable changed during download")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := checkBackup(exe, current)
	hadBackup := err == nil
	if hadBackup {
		info, err := installedFile(backup)
		if err != nil {
			return err
		}
		if err := copyExecutable(backup, previous, info); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check existing backup: %w", err)
	}
	if err := ctx.Err(); err != nil {
		if hadBackup {
			return errors.Join(err, os.Remove(previous))
		}
		return err
	}
	if err := os.Rename(saved, backup); err != nil {
		if hadBackup {
			return errors.Join(err, os.Remove(previous))
		}
		return err
	}
	if err = dir.Sync(); err == nil {
		err = os.Rename(next, exe)
	}
	if err == nil {
		if hadBackup {
			_ = os.Remove(previous)
		}
		return nil
	}
	if hadBackup {
		if restoreErr := os.Rename(previous, backup); restoreErr != nil {
			return errors.Join(err, restoreErr)
		}
	} else if removeErr := os.Remove(backup); removeErr != nil {
		return errors.Join(err, removeErr)
	}
	return errors.Join(err, dir.Sync())
}
