//go:build !ios

package unicorn

import "context"

// Prefetch downloads (if missing) and SHA-256 verifies the pinned Unicorn
// runtime library for the current platform into the XDG cache directory
// without dynamically loading it via dlopen.
func Prefetch(ctx context.Context) (string, error) {
	paths, err := cachedRuntimePaths(ctx)
	if err != nil {
		return "", err
	}
	return paths.library, nil
}
