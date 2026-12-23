package apple

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var reFrozenSafariWebUA = regexp.MustCompile(`Macintosh; Intel Mac OS X 10_15_7\)\s+AppleWebKit/605\.1\.15\s+\(KHTML, like Gecko\)\s+Version/18\.[0-9]+(?:\.[0-9]+)?\s+Safari/605\.1\.15`)

type findingCollector struct {
	dim      FidelityDimension
	weight   int
	penalty  int
	seen     map[string]bool
	findings []FidelityFinding
}

func newCollector(dim FidelityDimension, weight int) *findingCollector {
	return &findingCollector{dim: dim, weight: weight, seen: make(map[string]bool)}
}

func (c *findingCollector) add(code string, sev FidelitySeverity, pts int, detail string) {
	c.seen[code] = true
	c.penalty += pts
	c.findings = append(c.findings, FidelityFinding{Dimension: c.dim, Code: code, Severity: sev, Penalty: pts, Detail: detail})
}

func (c *findingCollector) addIf(cond bool, code string, sev FidelitySeverity, pts int, detail string) {
	if cond {
		c.add(code, sev, pts, detail)
	}
}

func (c *findingCollector) addOnceIf(cond bool, code string, sev FidelitySeverity, pts int, detail string) {
	if cond && !c.seen[code] {
		c.add(code, sev, pts, detail)
	}
}

func (c *findingCollector) addTier(code string, crit bool, critPts, warnPts int, detail string) {
	c.add(code, pick(crit, SeverityCritical, SeverityWarning), pick(crit, critPts, warnPts), detail)
}

func (c *findingCollector) score() int { return max(0, min(c.weight, c.weight-c.penalty)) }

func pick[T any](cond bool, t, f T) T {
	if cond {
		return t
	}
	return f
}

func evaluateChannelUAFingerprint(
	c *findingCollector, ch ChannelPersonaObservation,
	model, osVer, osBuild string, osMajor, osMinor int, hasOS bool, expTZ string, now time.Time,
) {
	ua, ci := strings.TrimSpace(ch.UserAgent), strings.TrimSpace(ch.ClientInfo)
	if ch.Channel == ChannelWeb {
		if ua != "" {
			if !strings.Contains(ua, "Macintosh") || reBadWebUA.MatchString(ua) {
				c.add(CodePersonaWebUAPlatformMismatch, SeverityCritical, 12, fmt.Sprintf("web User-Agent %q is not a desktop Macintosh browser", ua))
			} else if !reFrozenSafariWebUA.MatchString(ua) {
				c.add(CodePersonaWebUAOSMismatch, SeverityCritical, 10, fmt.Sprintf("web User-Agent %q must match frozen macOS Safari 18.x (Macintosh; Intel Mac OS X 10_15_7)", ua))
			}
		}
		if ci == "{}" {
			c.add(CodePersonaWebFDInfoEmpty, SeverityWarning, 5, "web X-Apple-I-FD-Client-Info was left as an empty placeholder {}")
		} else if strings.HasPrefix(ci, "{") {
			var fd map[string]string
			if json.Unmarshal([]byte(ci), &fd) != nil {
				c.add(CodePersonaWebFDInfoMismatch, SeverityWarning, 6, "web X-Apple-I-FD-Client-Info is malformed JSON")
			} else {
				chTZ, ok := normalizeTimezoneName(ch.Timezone)
				expectedGMT := gmtOffsetLabel(pick(ok && chTZ != "", chTZ, expTZ), now)
				langTarget, fdLang := normalizePrimaryLang(ch.Language), normalizePrimaryLang(fd["L"])
				mismatch := (ua != "" && fd["U"] != "" && fd["U"] != ua) ||
					(langTarget != "" && fdLang != "" && !sameLanguageFamily(langTarget, fdLang)) ||
					(expectedGMT != "" && fd["Z"] != "" && fd["Z"] != expectedGMT)
				c.addIf(mismatch, CodePersonaWebFDInfoMismatch, SeverityWarning, 6, "web X-Apple-I-FD-Client-Info U/L/Z fields diverge from web persona headers")
			}
		}
		return
	}
	if ci != "" && model != "" && osVer != "" {
		m := reMMEClientInfo.FindStringSubmatch(ci)
		badCI := len(m) != 4 || !strings.EqualFold(strings.TrimSpace(m[1]), model) || strings.TrimSpace(m[2]) != osVer ||
			(osBuild != "" && !strings.EqualFold(strings.TrimSpace(m[3]), osBuild))
		c.addIf(badCI, CodePersonaClientInfoMismatch, SeverityCritical, 10, fmt.Sprintf("channel %s X-Mme-Client-Info %q mismatches %s (%s/%s)", ch.Channel, ci, model, osVer, osBuild))
	}
	if ua != "" && hasOS {
		if m := reDarwinMajor.FindStringSubmatch(ua); len(m) == 2 {
			darwinMaj, _ := strconv.Atoi(m[1])
			expDarwin := expectedDarwinMajorForMacOS(osMajor, osMinor)
			c.addIf(expDarwin > 0 && darwinMaj != expDarwin, CodePersonaNativeUADarwinMismatch, SeverityWarning, 8,
				fmt.Sprintf("channel %s User-Agent %q reports Darwin/%d for macOS %s (expected Darwin/%d)", ch.Channel, ua, darwinMaj, osVer, expDarwin))
		}
	}
}

func indexReconcilableAliases(aliases []Alias) map[string]Alias {
	out := make(map[string]Alias, len(aliases))
	for _, a := range aliases {
		key := strings.ToLower(strings.TrimSpace(a.HME))
		if strings.HasSuffix(key, "@privaterelay.appleid.com") {
			continue
		}
		if key = pick(key != "", key, strings.ToLower(strings.TrimSpace(a.AnonymousID))); key != "" {
			out[key] = a
		}
	}
	return out
}

func normalizePersonaRegion(raw string) Region {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return ""
	case "cn", "chn":
		return RegionChina
	case "global", "us", "usa":
		return RegionGlobal
	default:
		r, _ := RegionForCountry(raw)
		return r
	}
}

func normalizeTimezoneName(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", true
	}
	if strings.EqualFold(trimmed, "Local") {
		return "", false
	}
	loc, err := time.LoadLocation(trimmed)
	if err != nil {
		return "", false
	}
	name := loc.String()
	return pick(name == "Etc/UTC" || name == "GMT", "UTC", name), true
}

func normalizePrimaryLang(raw string) string {
	first := strings.TrimSpace(strings.SplitN(strings.SplitN(raw, ",", 2)[0], ";", 2)[0])
	return strings.ToLower(strings.ReplaceAll(first, "_", "-"))
}

func sameLanguageFamily(a, b string) bool {
	if a == "" || b == "" || a == b {
		return true
	}
	pa, _, _ := strings.Cut(a, "-")
	pb, _, _ := strings.Cut(b, "-")
	return pa == pb && (a == pa || b == pb)
}

func parseVersionMajorMinor(ver string) (int, int, bool) {
	m := reVerMajMin.FindStringSubmatch(strings.TrimSpace(ver))
	if len(m) == 0 {
		return 0, 0, false
	}
	maj, _ := strconv.Atoi(m[1])
	minV, _ := strconv.Atoi(m[2])
	return maj, minV, true
}

func minMacOSMajorForModel(model string) int {
	switch {
	case strings.HasPrefix(model, "Mac16,"):
		return 15
	case strings.HasPrefix(model, "Mac15,"):
		return 14
	case strings.HasPrefix(model, "Mac14,"):
		return 12
	default:
		return 10
	}
}

func expectedDarwinMajorForMacOS(major, minor int) int {
	return pick(major >= 11, major+9, pick(major == 10 && minor >= 12, minor+4, 0))
}

func osBuildMatchesVersion(major, minor int, build string) bool {
	m := reBuildMajor.FindStringSubmatch(build)
	if len(m) != 2 {
		return false
	}
	buildMajor, err := strconv.Atoi(m[1])
	exp := expectedDarwinMajorForMacOS(major, minor)
	return err == nil && (exp == 0 || buildMajor == exp)
}

func gmtOffsetLabel(tz string, now time.Time) string {
	loc, err := time.LoadLocation(tz)
	if tz == "" || err != nil {
		return ""
	}
	_, offset := now.In(loc).Zone()
	sign := pick(offset < 0, "-", "+")
	if offset < 0 {
		offset = -offset
	}
	return fmt.Sprintf("GMT%s%02d:%02d", sign, offset/3600, (offset%3600)/60)
}
