//go:build (darwin && !ios) || linux

package unicorn

import (
	"context"
	"fmt"
	"sync"

	"github.com/ebitengine/purego"
)

var (
	loadedLibrariesMu sync.Mutex
	loadedLibraries   = make(map[string]func() (uintptr, error))
)

// dlopenLibraryOnce loads each validated Unicorn shared library path at most once
// per process via sync.OnceValues and never calls Dlclose, preventing concurrent
// use-after-free / SIGSEGV when multiple Engine instances open and close.
func dlopenLibraryOnce(path string) (uintptr, error) {
	loadedLibrariesMu.Lock()
	loader, ok := loadedLibraries[path]
	if !ok {
		loader = sync.OnceValues(func() (uintptr, error) {
			return purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
		})
		loadedLibraries[path] = loader
	}
	loadedLibrariesMu.Unlock()

	handle, err := loader()
	if err != nil {
		loadedLibrariesMu.Lock()
		delete(loadedLibraries, path)
		loadedLibrariesMu.Unlock()
		return 0, err
	}
	return handle, nil
}

func openLibrary(ctx context.Context) (library, error) {
	paths, err := cachedRuntimePaths(ctx)
	if err != nil {
		return library{}, err
	}

	if err := ctx.Err(); err != nil {
		return library{}, fmt.Errorf("load Unicorn library: %w", err)
	}

	handle, err := dlopenLibraryOnce(paths.library)
	if err != nil {
		return library{}, fmt.Errorf("%s: %w", paths.library, err)
	}

	return library{
		handle: handle,
		close: func() error {
			// Process-wide singleton handle: never Dlclose while other engines or
			// registered purego function pointers may still reference the library.
			return nil
		},
	}, nil
}
