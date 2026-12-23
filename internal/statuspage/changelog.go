package statuspage

import (
	"encoding/xml"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	atomNamespace       = "http://www.w3.org/2005/Atom"
	maxChangelogEntries = 15
)

var (
	releaseHeadingRE = regexp.MustCompile(`^(v\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)(?:\s*-\s*(\d{4}-\d{2}-\d{2}))?\s*$`)
	mdLinkRE         = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	rawURLRE         = regexp.MustCompile(`https?://\S+`)
	slugCleanRE      = regexp.MustCompile(`[^a-z0-9._-]+`)
)

// AtomFeed models an RFC 4287 Atom 1.0 feed document.
type AtomFeed struct {
	XMLName xml.Name    `xml:"feed"`
	XMLNS   string      `xml:"xmlns,attr,omitempty"`
	Title   string      `xml:"title"`
	ID      string      `xml:"id"`
	Updated string      `xml:"updated"`
	Author  AtomAuthor  `xml:"author"`
	Links   []AtomLink  `xml:"link"`
	Entries []AtomEntry `xml:"entry"`
}

type AtomAuthor struct {
	Name string `xml:"name"`
}

type AtomLink struct {
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr,omitempty"`
	Href string `xml:"href,attr"`
}

type AtomEntry struct {
	Title   string   `xml:"title"`
	ID      string   `xml:"id"`
	Updated string   `xml:"updated"`
	Link    AtomLink `xml:"link"`
	Content AtomText `xml:"content"`
}

type AtomText struct {
	Type string `xml:"type,attr"`
	Body string `xml:",chardata"`
}

type parsedSection struct {
	title, slug         string
	unreleased, hasDate bool
	date                time.Time
	lines               []string
}

// BuildChangelogAtomXML parses CHANGELOG.md headings and builds a safe RFC 4287 Atom 1.0 XML feed.
func BuildChangelogAtomXML(changelogMarkdown string, baseURL string, updatedFallback time.Time) ([]byte, error) {
	var sections []parsedSection
	var cur *parsedSection
	for _, rawLine := range strings.Split(strings.ReplaceAll(changelogMarkdown, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "## ") {
			heading := strings.TrimSpace(strings.TrimPrefix(line, "## "))
			if strings.EqualFold(heading, "Unreleased") {
				sections = append(sections, parsedSection{title: "Unreleased", slug: "unreleased", unreleased: true})
				cur = &sections[len(sections)-1]
			} else if m := releaseHeadingRE.FindStringSubmatch(heading); m != nil {
				slug := strings.Trim(slugCleanRE.ReplaceAllString(strings.ToLower(m[1]), "-"), "-")
				sec := parsedSection{title: heading, slug: slug}
				if dt, err := time.Parse("2006-01-02", m[2]); m[2] != "" && err == nil {
					sec.hasDate, sec.date = true, dt.UTC()
				}
				sections = append(sections, sec)
				cur = &sections[len(sections)-1]
			} else {
				cur = nil
			}
			continue
		}
		if cur == nil || line == "" {
			continue
		}
		if strings.HasPrefix(line, "### ") {
			line = "[" + strings.TrimPrefix(line, "### ") + "]"
		}
		cleaned := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(rawURLRE.ReplaceAllString(mdLinkRE.ReplaceAllString(line, "$1"), ""), "**", ""), "`", ""))
		if cleaned != "" {
			cur.lines = append(cur.lines, cleaned)
		}
	}
	if len(sections) > maxChangelogEntries {
		sections = sections[:maxChangelogEntries]
	}
	fallback := updatedFallback.UTC().Truncate(time.Second)
	if updatedFallback.IsZero() {
		fallback = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	var latestRelease time.Time
	for _, sec := range sections {
		if sec.hasDate && sec.date.After(latestRelease) {
			latestRelease = sec.date
		}
	}
	cleanBase := sanitizeBaseURL(baseURL)
	selfHref, statusHref, feedID, idPrefix := "/status/changelog.xml", "/status", "urn:icloud-mail:changelog", "urn:icloud-mail:changelog:"
	if cleanBase != "" {
		selfHref, statusHref = cleanBase+"/status/changelog.xml", cleanBase+"/status"
		feedID, idPrefix = selfHref, selfHref+"#"
	}
	feedUpdated, prevTime := fallback, fallback
	entries := make([]AtomEntry, 0, len(sections))
	for _, sec := range sections {
		ts := prevTime
		if sec.hasDate {
			ts = sec.date
		} else if sec.unreleased {
			if ts = fallback; latestRelease.After(ts) {
				ts = latestRelease
			}
		}
		prevTime = ts
		if len(entries) == 0 || ts.After(feedUpdated) {
			feedUpdated = ts
		}
		body := strings.Join(sec.lines, "\n")
		if body == "" {
			body = sec.title
		}
		entries = append(entries, AtomEntry{
			Title: sec.title, ID: idPrefix + sec.slug, Updated: ts.UTC().Format(time.RFC3339),
			Link: AtomLink{Rel: "alternate", Type: "text/html", Href: statusHref + "#" + sec.slug}, Content: AtomText{Type: "text", Body: body},
		})
	}
	encoded, err := xml.MarshalIndent(AtomFeed{
		XMLNS: atomNamespace, Title: "iCloud Mail 发布与变更日志", ID: feedID, Updated: feedUpdated.UTC().Format(time.RFC3339),
		Author:  AtomAuthor{Name: "iCloud Mail"},
		Links:   []AtomLink{{Rel: "self", Type: "application/atom+xml", Href: selfHref}, {Rel: "alternate", Type: "text/html", Href: statusHref}},
		Entries: entries,
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(append([]byte(xml.Header), encoded...), '\n'), nil
}

func sanitizeBaseURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + u.Host + strings.TrimRight(path.Clean("/"+u.Path), "/")
}
