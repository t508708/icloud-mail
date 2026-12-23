package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"unicode"
)

// FamilyUsageKey joins quota observations to the roster without retaining login IDs.
func FamilyUsageKey(identity string) string {
	identity = NormalizeEmail(identity)
	if identity == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("family-storage\x00" + identity))
	return hex.EncodeToString(sum[:])
}

// NormalizeDSID validates and trims a numeric Apple DSID / person identifier.
func NormalizeDSID(dsid string) string {
	dsid = strings.TrimSpace(dsid)
	if dsid == "" || len(dsid) > 64 {
		return ""
	}
	for _, ch := range dsid {
		if ch < '0' || ch > '9' {
			return ""
		}
	}
	return strings.TrimLeft(dsid, "0")
}

// FamilyUsageDSIDKey joins quota observations keyed by DSID without retaining raw identifiers.
func FamilyUsageDSIDKey(dsid string) string {
	dsid = NormalizeDSID(dsid)
	if dsid == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("family-storage-dsid\x00" + dsid))
	return hex.EncodeToString(sum[:])
}

type FamilyMemberUsage struct {
	IdentityKey      string `json:"identity_key,omitempty"`
	DSIDKey          string `json:"dsid_key,omitempty"`
	StorageUsedBytes int64  `json:"storage_used_bytes"`
}

func ApplyFamilyStorageUsage(snapshot *FamilySnapshot, total int64, used *int64, members []FamilyMemberUsage) {
	if !snapshot.Member && !snapshot.Organizer {
		return
	}
	if total > 0 {
		snapshot.StorageTotalBytes = max(snapshot.StorageBytes, total)
	}
	if used != nil {
		n := *used
		snapshot.StorageUsedBytes = &n
	}
	snapshot.Members = NormalizeFamilyMembers(snapshot.Members)
	for i := range snapshot.Members {
		emailKey := FamilyUsageKey(snapshot.Members[i].AppleID)
		dsidKey := snapshot.Members[i].DSIDKey
		var match *FamilyMemberUsage
		for _, usage := range members {
			if usage.StorageUsedBytes < 0 {
				continue
			}
			if dsidKey != "" && usage.DSIDKey != "" {
				if usage.DSIDKey == dsidKey {
					match = &usage
					break
				}
				continue
			}
			if match == nil && emailKey != "" && usage.IdentityKey == emailKey {
				match = &usage
			}
		}
		if match != nil {
			n := match.StorageUsedBytes
			snapshot.Members[i].StorageUsedBytes = &n
		}
	}
}

type FamilyMember struct {
	AppleID              string `json:"apple_id,omitempty"`
	DSIDKey              string `json:"dsid_key,omitempty"`
	MemberKey            string `json:"member_key,omitempty"`
	DisplayName          string `json:"display_name,omitempty"`
	Organizer            bool   `json:"organizer,omitempty"`
	Self                 bool   `json:"self,omitempty"`
	Child                bool   `json:"child,omitempty"`
	StorageParticipating *bool  `json:"storage_participating,omitempty"`
	StorageUsedBytes     *int64 `json:"storage_used_bytes,omitempty"`
	UsedBytes            *int64 `json:"used_bytes,omitempty"`
	PoolOnlyUsage        bool   `json:"pool_only_usage,omitempty"`
	StorageSource        string `json:"storage_source,omitempty"`
	StorageSourceLabel   string `json:"storage_source_label,omitempty"`
	StorageSourceLabelEN string `json:"storage_source_label_en,omitempty"`
	AppleIDMasked        string `json:"apple_id_masked,omitempty"`
	DisambiguatedName    string `json:"disambiguated_name,omitempty"`
	RoleLabel            string `json:"role_label,omitempty"`
	RoleLabelEN          string `json:"role_label_en,omitempty"`
	Status               string `json:"status,omitempty"`
	LocalAccountID       int64  `json:"local_account_id,omitempty"`
	LocalRole            string `json:"local_role,omitempty"`
}

func isNaturalWuGivenName(runes []rune) bool {
	if len(runes) < 2 || runes[0] != '无' {
		return false
	}
	switch runes[1] {
	case '悔', '忌', '双', '忧', '恙', '畏', '邪', '暇', '瑕', '尘', '名', '敌', '涯', '极', '心', '言', '羡', '情', '常', '月', '风', '痕', '霜':
		return true
	default:
		return false
	}
}

func emailAlphaPrefix(appleID string) string {
	local, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(appleID)), "@")
	if local == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range local {
		if r >= 'a' && r <= 'z' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// FamilyNameRepairRule describes an optional environment-configured display name repair
// for legacy FamilyCircle snapshots (ICLOUD_FAMILY_NAME_REPAIRS).
type FamilyNameRepairRule struct {
	EmailAlphaPrefix string
	From             string
	To               string
}

var (
	familyNameRepairsMu sync.RWMutex
	familyNameRepairs   []FamilyNameRepairRule
)

func init() {
	ReloadFamilyNameRepairsFromEnv()
}

// ParseFamilyNameRepairs parses semicolon- or comma-separated repair rules from
// ICLOUD_FAMILY_NAME_REPAIRS. Each entry supports "prefix:from=to" (matched by
// lowercase ASCII letters of the Apple ID local-part) or "from=to" (any account).
func ParseFamilyNameRepairs(raw string) []FamilyNameRepairRule {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	entries := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ';' || r == ',' || r == '\n'
	})
	rules := make([]FamilyNameRepairRule, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		lhs, to, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		to = strings.TrimSpace(to)
		if to == "" {
			continue
		}
		prefix := ""
		from := strings.TrimSpace(lhs)
		if p, f, hasPrefix := strings.Cut(lhs, ":"); hasPrefix {
			prefix = emailAlphaPrefix(p)
			from = strings.TrimSpace(f)
			if prefix == "" {
				continue
			}
		}
		if from == "" || from == to {
			continue
		}
		rules = append(rules, FamilyNameRepairRule{
			EmailAlphaPrefix: prefix,
			From:             from,
			To:               to,
		})
	}
	return rules
}

// SetFamilyNameRepairs replaces the active legacy name repair rules.
func SetFamilyNameRepairs(rules []FamilyNameRepairRule) {
	cloned := make([]FamilyNameRepairRule, 0, len(rules))
	for _, r := range rules {
		from := strings.TrimSpace(r.From)
		to := strings.TrimSpace(r.To)
		if from == "" || to == "" || from == to {
			continue
		}
		prefix := ""
		if strings.TrimSpace(r.EmailAlphaPrefix) != "" {
			prefix = emailAlphaPrefix(r.EmailAlphaPrefix)
			if prefix == "" {
				continue
			}
		}
		cloned = append(cloned, FamilyNameRepairRule{
			EmailAlphaPrefix: prefix,
			From:             from,
			To:               to,
		})
	}
	familyNameRepairsMu.Lock()
	familyNameRepairs = cloned
	familyNameRepairsMu.Unlock()
}

// ReloadFamilyNameRepairsFromEnv loads optional legacy name repair rules from
// ICLOUD_FAMILY_NAME_REPAIRS (empty by default).
func ReloadFamilyNameRepairsFromEnv() {
	SetFamilyNameRepairs(ParseFamilyNameRepairs(os.Getenv("ICLOUD_FAMILY_NAME_REPAIRS")))
}

func applyConfiguredFamilyNameRepairs(alphaPrefix, name string) string {
	if name == "" {
		return name
	}
	familyNameRepairsMu.RLock()
	rules := familyNameRepairs
	familyNameRepairsMu.RUnlock()
	for _, rule := range rules {
		if rule.From != name {
			continue
		}
		if rule.EmailAlphaPrefix != "" && !strings.HasPrefix(alphaPrefix, rule.EmailAlphaPrefix) {
			continue
		}
		return rule.To
	}
	return name
}

// FamilyMemberName removes upstream placeholder components, including old snapshots.
func FamilyMemberName(value string) string {
	return FamilyMemberNameWithAppleID(value, "")
}

// FamilyMemberNameWithAppleID cleans placeholder fragments while preserving legitimate
// "无..." Chinese names (such as "无忌" / "无双") and applying optional configured repairs.
func FamilyMemberNameWithAppleID(value, appleID string) string {
	alphaPrefix := emailAlphaPrefix(appleID)
	parts := strings.Fields(value)
	if len(parts) == 2 && (parts[0] == "无" || parts[1] == "无") {
		other := parts[0]
		if other == "无" {
			other = parts[1]
		}
		runes := []rune(other)
		if !familyNamePlaceholder(other) && len(runes) > 0 && unicode.Is(unicode.Han, runes[0]) &&
			(isNaturalWuGivenName([]rune("无"+other)) || strings.HasPrefix(alphaPrefix, "wu")) {
			return "无" + other
		}
	}
	clean := make([]string, 0, len(parts))
	for _, part := range parts {
		if !familyNamePlaceholder(part) {
			clean = append(clean, part)
		}
	}
	name := strings.Join(clean, " ")
	// Some legacy FamilyCircle records concatenate the placeholder directly to
	// a Chinese given name ("无辉"). Strip it only when it is not a genuine "无..." name.
	if runes := []rune(name); len(runes) > 1 && runes[0] == '无' && !isNaturalWuGivenName(runes) && !strings.HasPrefix(alphaPrefix, "wu") {
		name = string(runes[1:])
	}
	name = applyConfiguredFamilyNameRepairs(alphaPrefix, name)
	return name
}

func familyNamePlaceholder(value string) bool {
	switch strings.ToLower(value) {
	case "无", "无无", "none", "null", "nil", "-", "--":
		return true
	default:
		return false
	}
}

func relatedFamilyEmailNames(a, b string) bool {
	localA, hostA, okA := strings.Cut(a, "@")
	localB, hostB, okB := strings.Cut(b, "@")
	if !okA || !okB || localA == "" || localB == "" || hostA == "" || hostB == "" ||
		strings.ContainsAny(a+b, "*[]") {
		return false
	}
	if localA == localB {
		return true
	}
	alpha := emailAlphaPrefix(a)
	return len(alpha) >= 4 && alpha == emailAlphaPrefix(b)
}

func familyHanNameLength(name string) int {
	n := 0
	for _, r := range name {
		if !unicode.Is(unicode.Han, r) {
			return 0
		}
		n++
	}
	return n
}

// Complete short Chinese names only when related, unmasked emails provide
// a single unambiguous longer name. Member identities and usage stay separate.
func completeRelatedFamilyNames(members []FamilyMember) {
	names := make([]string, len(members))
	for i := range members {
		names[i] = members[i].DisplayName
	}
	for i, name := range names {
		if familyHanNameLength(name) != 2 {
			continue
		}
		complete := ""
		ambiguous := false
		for j, candidate := range names {
			n := familyHanNameLength(candidate)
			if n < 3 || n > 4 || !strings.HasPrefix(candidate, name) ||
				!relatedFamilyEmailNames(members[i].AppleID, members[j].AppleID) {
				continue
			}
			if complete != "" && complete != candidate {
				ambiguous = true
				break
			}
			complete = candidate
		}
		if complete != "" && !ambiguous {
			members[i].DisplayName = complete
			// Keep the persisted roster's existing size limit after completion.
			if data, err := json.Marshal(members); err != nil || len(data) >= 4096 {
				members[i].DisplayName = name
			}
		}
	}
}

// NormalizeFamilyMembers bounds the persisted roster independently of upstream size.
func NormalizeFamilyMembers(members []FamilyMember) []FamilyMember {
	result := make([]FamilyMember, 0, min(len(members), 10))
	text := func(value string, limit int) string {
		value = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, value))
		runes := []rune(value)
		if len(runes) > limit {
			value = string(runes[:limit])
		}
		return value
	}
	for _, member := range members {
		if len(result) == 10 {
			break
		}
		member.AppleID = strings.ToLower(text(member.AppleID, 254))
		if key, err := hex.DecodeString(member.DSIDKey); err != nil || len(key) != sha256.Size {
			member.DSIDKey = ""
		}
		member.MemberKey = ""
		if member.StorageUsedBytes != nil && *member.StorageUsedBytes < 0 {
			member.StorageUsedBytes = nil
		}
		if member.StorageUsedBytes != nil {
			n := *member.StorageUsedBytes
			member.StorageUsedBytes = &n
		}
		member.DisplayName = FamilyMemberNameWithAppleID(text(member.DisplayName, 80), member.AppleID)
		if member.DisplayName == "" {
			member.DisplayName, _, _ = strings.Cut(member.AppleID, "@")
		}
		member.Status = text(member.Status, 80)
		if member.LocalAccountID <= 0 {
			member.LocalAccountID, member.LocalRole = 0, ""
		} else {
			member.LocalRole = NormalizeAccountRole(member.LocalRole)
		}
		candidate := append(result, member)
		data, err := json.Marshal(candidate)
		if err != nil || len(data) >= 4096 {
			break
		}
		result = candidate
	}
	completeRelatedFamilyNames(result)
	return result
}
