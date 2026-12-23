package systemupdate

import (
	"cmp"
	"os"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
)

const DefaultUpdateRemoteURL = "https://github.com/t508708/icloud-mail"

var (
	Version, Commit, BuildTime, BuildMode string
	semanticVersion                       = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)
	digits                                = regexp.MustCompile(`^[0-9]+$`)
)

func init() {
	if Version == "" {
		for _, file := range []string{"/app/VERSION", "VERSION"} {
			if data, err := os.ReadFile(file); err == nil && strings.TrimSpace(string(data)) != "" {
				Version = string(data)
				break
			}
		}
	}
	Version = NormalizeVersion(Version)
	if Version == "" {
		Version = "dev"
	}
	if BuildMode != "binary" && BuildMode != "docker" {
		BuildMode = "binary"
		_, appErr := os.Stat("/app/icloud-api")
		if _, err := os.Stat("/.dockerenv"); err == nil && appErr == nil {
			BuildMode = "docker"
		}
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if Commit == "" && setting.Key == "vcs.revision" {
				Commit = setting.Value
			}
			if BuildTime == "" && setting.Key == "vcs.time" {
				BuildTime = setting.Value
			}
		}
	}
}

func NormalizeVersion(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) > 256 {
		return ""
	}
	parts := semanticVersion.FindStringSubmatch(raw)
	if parts == nil {
		return ""
	}
	for id := range strings.SplitSeq(parts[4], ".") {
		if len(id) > 1 && id[0] == '0' && digits.MatchString(id) {
			return ""
		}
	}
	return "v" + strings.TrimPrefix(raw, "v")
}

// Compare numeric identifiers by length first so large versions never overflow.
func compareIdentifier(a, b string) int {
	an, bn := digits.MatchString(a), digits.MatchString(b)
	switch {
	case an && !bn:
		return -1
	case !an && bn:
		return 1
	case an && bn && len(a) != len(b):
		return cmp.Compare(len(a), len(b))
	}
	return strings.Compare(a, b)
}

func IsUpdate(latest string) bool {
	a, b := semanticVersion.FindStringSubmatch(latest), semanticVersion.FindStringSubmatch(Version)
	if a == nil || b == nil {
		return false
	}
	if c := slices.CompareFunc(a[1:4], b[1:4], compareIdentifier); c != 0 {
		return c > 0
	}
	if a[4] == "" || b[4] == "" {
		return a[4] == "" && b[4] != ""
	}
	return slices.CompareFunc(strings.Split(a[4], "."), strings.Split(b[4], "."), compareIdentifier) > 0
}

func DockerCommand(remote, version string) string {
	src, err := resolveSource(remote)
	if err != nil || NormalizeVersion(version) == "" {
		return ""
	}
	// Only a GitHub project implies a GHCR namespace. Other manifests use
	// the image repository configured by the operator on the Compose host.
	tag := strings.ReplaceAll(version, "+", "-")
	if len(tag) > 128 {
		return ""
	}
	const upgrade = " docker compose up -d --pull always --no-deps icloud-api"
	if slug, ok := strings.CutPrefix(src.page, "https://github.com/"); ok {
		slug = strings.TrimSuffix(slug, "/releases")
		if match := repoPath.FindStringSubmatch("/" + slug); match != nil {
			return "ICLOUD_API_IMAGE=ghcr.io/" + strings.ToLower(slug) + ":" + tag + upgrade
		}
	}
	return "ICLOUD_API_IMAGE=\"${ICLOUD_API_IMAGE_REPOSITORY:?Set ICLOUD_API_IMAGE_REPOSITORY}:" + tag + "\"" + upgrade
}
