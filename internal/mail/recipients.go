package mail

import (
	"bytes"
	stdmail "net/mail"
	"net/netip"
	"net/textproto"
	"slices"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/net/publicsuffix"

	"icloud-api/internal/domain"
)

const (
	icloudHMEHeaderField = "X-ICLOUD-HME"
	maxICloudHMEBytes    = 8 << 10
	maxICloudHMEParams   = 32
)

var strongRecipientHeaderFields = []string{
	"X-Original-To",
	"X-Apple-Original-To",
	"Original-Recipient",
	"X-Original-Recipient",
	"X-Apple-Original-Recipient",
	"Final-Recipient",
	"X-Original-Rcpt-To",
	"Envelope-To",
	"X-Envelope-To",
	"X-Forwarded-To",
	"Delivered-To",
	"X-Delivered-To",
	"X-Rcpt-To",
}

var weakRecipientHeaderFields = []string{
	"To",
	"Cc",
	"Apparently-To",
	"Resent-To",
	"Resent-Cc",
}

// Custom mailbox delivery agents do not share iCloud's routing contract.
// Select the first header tier that is present and never fall through when
// that tier is malformed or cannot be mapped to enabled aliases.
var customRecipientHeaderTiers = [][]string{
	{"X-Original-To", "X-Apple-Original-To", "X-Original-Rcpt-To"},
	{"Original-Recipient", "X-Original-Recipient", "X-Apple-Original-Recipient", "Final-Recipient"},
	{"Envelope-To", "X-Envelope-To", "X-Forwarded-To"},
	{"Delivered-To", "X-Delivered-To", "X-Rcpt-To"},
}

type icloudHMERoute struct {
	privateAddress string
	forwardAddress string
	recipientRole  string
	senderAddress  string
}

// iCloudReceiveMode describes the two delivery routes that can exist while an
// account still uses the iCloud Hide My Email contract. The persisted mailbox
// type intentionally remains "icloud" for both routes: Apple synchronization
// and alias management must continue to use the iCloud integration even when
// the IMAP source is a third-party forwarding mailbox.
type iCloudReceiveMode uint8

const (
	iCloudReceiveDirect iCloudReceiveMode = iota
	iCloudReceiveForwarded
)

// iCloudReceiveModeForAccount infers the route from the configured IMAP
// source. A default iCloud endpoint with the primary address as its username
// is direct delivery. A non-iCloud endpoint or a different email username is
// the forwarding route. The username check also keeps the classifier useful
// for legacy/in-memory accounts that do not have an endpoint populated.
func iCloudReceiveModeForAccount(account domain.Account) iCloudReceiveMode {
	if domain.NormalizeReceiveMode(account.ReceiveMode) == domain.ReceiveModeNative {
		return iCloudReceiveDirect
	}
	if domain.UsesForwardedICloudIMAP(account) {
		return iCloudReceiveForwarded
	}
	return iCloudReceiveDirect
}

func recipientAddresses(header stdmail.Header, allowWeak bool) ([]string, bool) {
	if hasAnyHeader(header, strongRecipientHeaderFields) {
		return addressesFromHeaders(header, strongRecipientHeaderFields)
	}
	if !allowWeak {
		return nil, true
	}
	return addressesFromHeaders(header, weakRecipientHeaderFields)
}

// recipientHeaderFieldsForFetch includes weak fields and Received headers even
// when weak matching is disabled. Received headers establish the trusted top
// delivery boundary so forged sender-supplied delivery headers below external
// hops are ignored.
func recipientHeaderFieldsForFetch() []string {
	fields := []string{"Received", icloudHMEHeaderField}
	fields = append(fields, strongRecipientHeaderFields...)
	fields = append(fields, weakRecipientHeaderFields...)
	return fields
}

type orderedHeaderField struct {
	name  string
	value string
}

func parseOrderedHeaderFields(raw []byte) []orderedHeaderField {
	if len(raw) == 0 {
		return nil
	}
	var fields []orderedHeaderField
	offset := 0
	for offset < len(raw) {
		lineEnd := bytes.IndexByte(raw[offset:], '\n')
		var line []byte
		if lineEnd < 0 {
			line = raw[offset:]
			offset = len(raw)
		} else {
			line = raw[offset : offset+lineEnd]
			offset += lineEnd + 1
		}
		line = bytes.TrimSuffix(line, []byte("\r"))
		if len(line) == 0 {
			break
		}
		if (line[0] == ' ' || line[0] == '\t') && len(fields) > 0 {
			cont := strings.TrimSpace(string(line))
			if cont != "" {
				fields[len(fields)-1].value += " " + cont
			}
			continue
		}
		colon := bytes.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		name := strings.TrimSpace(string(line[:colon]))
		value := strings.TrimSpace(string(line[colon+1:]))
		fields = append(fields, orderedHeaderField{name: name, value: value})
	}
	return fields
}

func isStrongDeliveryHeader(name string) bool {
	for _, field := range strongRecipientHeaderFields {
		if strings.EqualFold(name, field) {
			return true
		}
	}
	return false
}

func isWeakRecipientHeader(name string) bool {
	for _, field := range weakRecipientHeaderFields {
		if strings.EqualFold(name, field) {
			return true
		}
	}
	return false
}

func isDeliveryRoutingHeader(name string) bool {
	return strings.EqualFold(name, icloudHMEHeaderField) || isStrongDeliveryHeader(name)
}

func isOriginContentHeader(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "from", "subject", "date", "message-id", "mime-version", "content-type":
		return true
	default:
		return false
	}
}

func isAppleRelayHost(host string) bool {
	host = strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]().,;:\"<>"))
	if host == "" {
		return false
	}
	for _, suffix := range []string{".icloud.com", ".icloud.com.cn", ".me.com", ".mac.com", ".apple.com"} {
		if host == strings.TrimPrefix(suffix, ".") || strings.HasSuffix(host, suffix) {
			return true
		}
	}
	// Apple internal MTA / mailgateway pod names (e.g. p00-icloudmta-smtpin-...,
	// p204-mailgateway-smtp-...) strictly match ^p[0-9]+-(icloudmta|mailgateway)-.+
	// without dots.
	return isAppleInternalPodHost(host)
}

func isAppleInternalPodHost(host string) bool {
	if len(host) < 13 || host[0] != 'p' || strings.Contains(host, ".") {
		return false
	}
	i := 1
	for i < len(host) && host[i] >= '0' && host[i] <= '9' {
		i++
	}
	if i == 1 || i >= len(host) || host[i] != '-' {
		return false
	}
	rest := host[i+1:]
	var suffix string
	switch {
	case strings.HasPrefix(rest, "icloudmta-"):
		suffix = rest[len("icloudmta-"):]
	case strings.HasPrefix(rest, "mailgateway-"):
		suffix = rest[len("mailgateway-"):]
	default:
		return false
	}
	if suffix == "" {
		return false
	}
	for j := 0; j < len(suffix); j++ {
		c := suffix[j]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

type parsedReceivedClauses struct {
	hasFrom      bool
	fromHost     string
	fromComments []string
	byHost       string
	malformed    bool
}

func isASCIIHeaderSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

// parseReceivedClauses parses top-level RFC 5321 Received clauses (from/by)
// while respecting arbitrary ASCII whitespace (spaces/tabs) and nested (...)
// comments so keywords inside comments cannot truncate or spoof hosts.
func parseReceivedClauses(value string) parsedReceivedClauses {
	var out parsedReceivedClauses
	s := strings.TrimSpace(value)
	if s == "" {
		return out
	}

	section := ""
	i := 0
	for i < len(s) {
		for i < len(s) && isASCIIHeaderSpace(s[i]) {
			i++
		}
		if i >= len(s) || s[i] == ';' {
			break
		}
		if s[i] == '(' {
			depth := 0
			start := i + 1
			for i < len(s) {
				if s[i] == '\\' && i+1 < len(s) {
					i += 2
					continue
				}
				if s[i] == '(' {
					depth++
				} else if s[i] == ')' {
					depth--
					if depth == 0 {
						comment := strings.TrimSpace(s[start:i])
						if section == "from" && comment != "" {
							out.fromComments = append(out.fromComments, comment)
						}
						i++
						break
					}
				}
				i++
			}
			if depth != 0 {
				out.malformed = true
				return out
			}
			continue
		}
		start := i
		for i < len(s) && !isASCIIHeaderSpace(s[i]) && s[i] != '(' && s[i] != ')' && s[i] != ';' {
			i++
		}
		if i == start {
			// Stray unmatched ')' at top level.
			out.malformed = true
			return out
		}
		tok := s[start:i]
		lowerTok := strings.ToLower(tok)
		switch lowerTok {
		case "from":
			if !out.hasFrom && section == "" {
				out.hasFrom = true
				section = "from"
				continue
			}
		case "by":
			if out.byHost == "" {
				section = "by"
				continue
			}
		case "via", "with", "id", "for":
			section = lowerTok
			continue
		}
		cleaned := strings.ToLower(strings.Trim(tok, "[]().,;:\"<>"))
		if section == "from" && out.fromHost == "" {
			out.fromHost = cleaned
		} else if section == "by" && out.byHost == "" {
			out.byHost = cleaned
		}
	}
	return out
}

func parseReceivedIP(token string) (netip.Addr, bool) {
	cleaned := strings.ToLower(strings.Trim(strings.TrimSpace(token), "[]().,;:\"<>"))
	if strings.HasPrefix(cleaned, "ipv6:") {
		cleaned = strings.TrimPrefix(cleaned, "ipv6:")
	}
	if idx := strings.IndexByte(cleaned, '%'); idx > 0 {
		cleaned = cleaned[:idx]
	}
	addr, err := netip.ParseAddr(cleaned)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr, true
}

var appleIPv6Prefix = netip.MustParsePrefix("2620:149::/32")

func isApplePublicIP(addr netip.Addr) bool {
	addr = addr.Unmap()
	if addr.Is4() {
		// Apple owns the entire 17.0.0.0/8 allocation.
		return addr.As4()[0] == 17
	}
	return appleIPv6Prefix.Contains(addr)
}

func isInternalPeerIP(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast()
}

type receivedPeerCommentInfo struct {
	totalIPs              int
	allInternalIPs        bool
	hasNonLoopbackIP      bool
	hasApplePublicIP      bool
	hasExternalNonAppleIP bool
	hasAppleRDNS          bool
	nonAppleRDNS          []string
	hasUnknown            bool
}

func inspectReceivedPeerComments(comments []string) receivedPeerCommentInfo {
	var info receivedPeerCommentInfo
	recordIP := func(addr netip.Addr) {
		addr = addr.Unmap()
		info.totalIPs++
		if !addr.IsLoopback() {
			info.hasNonLoopbackIP = true
		}
		if isInternalPeerIP(addr) {
			return
		}
		if isApplePublicIP(addr) {
			info.hasApplePublicIP = true
			return
		}
		info.hasExternalNonAppleIP = true
	}
	for _, comment := range comments {
		fields := strings.FieldsFunc(comment, func(r rune) bool {
			return unicode.IsSpace(r) || r == '(' || r == ')' || r == ',' || r == ';'
		})
		for _, raw := range fields {
			tok := strings.ToLower(strings.Trim(raw, "[]\"'<>"))
			if tok == "" {
				continue
			}
			// Ignore key=value annotations like helo=... or ehlo=... when checking
			// reverse DNS, except inspect IP values if present (e.g. client-ip=...).
			if k, v, hasEq := strings.Cut(tok, "="); hasEq {
				if addr, ok := parseReceivedIP(v); ok {
					recordIP(addr)
				}
				if k == "unknown" || v == "unknown" {
					info.hasUnknown = true
				}
				continue
			}
			if tok == "unknown" {
				info.hasUnknown = true
				continue
			}
			if addr, ok := parseReceivedIP(tok); ok {
				recordIP(addr)
				continue
			}
			if tok == "localhost" {
				continue
			}
			if strings.Contains(tok, ".") {
				if isAppleRelayHost(tok) {
					info.hasAppleRDNS = true
				} else {
					info.nonAppleRDNS = append(info.nonAppleRDNS, tok)
				}
			}
		}
	}
	info.allInternalIPs = info.totalIPs > 0 && !info.hasApplePublicIP && !info.hasExternalNonAppleIP
	return info
}

// fromCommentsValidatePeer inspects MTA-recorded parenthesized peer metadata
// (reverse DNS and IP literals) in a Received "from" clause. It defeats EHLO
// spoofing such as "from mail.icloud.com (attacker.evil [203.0.113.5])" or
// "from localhost ([203.0.113.5])".
func fromCommentsValidatePeer(comments []string, allowApplePeer bool, trustedAppleByHost bool) (hasUntrusted, hasAppleRDNS bool) {
	info := inspectReceivedPeerComments(comments)
	// Any external non-Apple public IP is always untrusted.
	if info.hasExternalNonAppleIP {
		return true, info.hasAppleRDNS
	}
	if allowApplePeer {
		// Apple-to-Apple internal hops (e.g. internal 10.x.x.x or pod hops into
		// mailgateway) are trusted so long as no external non-Apple public IP appears.
		if trustedAppleByHost {
			return false, info.hasAppleRDNS
		}
		if info.hasUnknown || len(info.nonAppleRDNS) > 0 {
			return true, info.hasAppleRDNS
		}
		return false, info.hasAppleRDNS
	}
	if info.hasApplePublicIP || info.hasUnknown || len(info.nonAppleRDNS) > 0 || info.hasAppleRDNS {
		return true, info.hasAppleRDNS
	}
	if info.hasNonLoopbackIP && !info.allInternalIPs {
		return true, info.hasAppleRDNS
	}
	return false, info.hasAppleRDNS
}

func shareInternalMailDomain(fromHost, byHost string) bool {
	fromHost = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(fromHost)), ".")
	byHost = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(byHost)), ".")
	if fromHost == "" || byHost == "" {
		return false
	}
	if _, ok := parseReceivedIP(fromHost); ok {
		return false
	}
	if _, ok := parseReceivedIP(byHost); ok {
		return false
	}
	if !strings.Contains(fromHost, ".") || !strings.Contains(byHost, ".") {
		return false
	}
	fromDomain, err1 := publicsuffix.EffectiveTLDPlusOne(fromHost)
	byDomain, err2 := publicsuffix.EffectiveTLDPlusOne(byHost)
	return err1 == nil && err2 == nil && fromDomain != "" && fromDomain == byDomain
}

func isInternalRelayHostMatch(host, byHost string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" || host == "unknown" {
		return false
	}
	if !strings.Contains(host, ".") {
		return true
	}
	if strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".lan") ||
		strings.HasSuffix(host, ".home.arpa") {
		return true
	}
	return shareInternalMailDomain(host, byHost)
}

func isAppleRelayReceived(value string) bool {
	p := parseReceivedClauses(value)
	if p.malformed {
		return false
	}
	if isAppleRelayHost(p.byHost) {
		return true
	}
	if p.hasFrom {
		if isAppleRelayHost(p.fromHost) {
			untrusted, _ := fromCommentsValidatePeer(p.fromComments, true, false)
			return !untrusted
		}
		if addr, ok := parseReceivedIP(p.fromHost); ok && isApplePublicIP(addr) {
			untrusted, _ := fromCommentsValidatePeer(p.fromComments, true, false)
			return !untrusted
		}
		peer := inspectReceivedPeerComments(p.fromComments)
		if peer.hasApplePublicIP && !peer.hasExternalNonAppleIP && !peer.hasUnknown && len(peer.nonAppleRDNS) == 0 {
			return true
		}
	}
	return false
}

func isTrustedRelayReceived(value string) bool {
	p := parseReceivedClauses(value)
	if p.malformed {
		return false
	}
	if !p.hasFrom {
		// Internal LDA hops such as "by mx.local with LMTP" have no external from clause.
		return true
	}
	if p.fromHost == "" {
		return false
	}
	peer := inspectReceivedPeerComments(p.fromComments)
	// Hard security floor: any external non-Apple public IP immediately marks
	// this Received hop as crossing an untrusted boundary.
	if peer.hasExternalNonAppleIP {
		return false
	}
	cleanInternalPeer := peer.allInternalIPs && !peer.hasUnknown && !peer.hasAppleRDNS
	if cleanInternalPeer {
		for _, rdns := range peer.nonAppleRDNS {
			if !isInternalRelayHostMatch(rdns, p.byHost) {
				cleanInternalPeer = false
				break
			}
		}
	}
	if addr, ok := parseReceivedIP(p.fromHost); ok {
		if isInternalPeerIP(addr) {
			if peer.hasApplePublicIP {
				return false
			}
			if cleanInternalPeer {
				return true
			}
			untrusted, _ := fromCommentsValidatePeer(p.fromComments, false, false)
			return !untrusted
		}
		if isApplePublicIP(addr) {
			untrusted, _ := fromCommentsValidatePeer(p.fromComments, true, isAppleRelayHost(p.byHost))
			return !untrusted
		}
		return false
	}
	if p.fromHost == "localhost" {
		if cleanInternalPeer {
			return true
		}
		untrusted, _ := fromCommentsValidatePeer(p.fromComments, false, false)
		return !untrusted
	}
	if isAppleRelayHost(p.fromHost) {
		untrusted, _ := fromCommentsValidatePeer(p.fromComments, true, isAppleRelayHost(p.byHost))
		return !untrusted
	}
	// Legitimate receiver-side internal LDA/anti-spam/delivery hops whose peer
	// IPs are exclusively private/ULA/loopback/link-local without unknown or
	// foreign RDNS/hostnames (prevents Docker/NAT edge spoofing such as
	// "from attacker.evil (unknown [172.18.0.1]) by mx.internal").
	if cleanInternalPeer && isInternalRelayHostMatch(p.fromHost, p.byHost) {
		return true
	}
	// Same-provider internal datacenter handoff (e.g. *.prod.outlook.com -> *.outlook.com)
	// when no external public IP or foreign peer metadata is present.
	if !peer.hasApplePublicIP && !peer.hasUnknown && shareInternalMailDomain(p.fromHost, p.byHost) {
		for _, rdns := range peer.nonAppleRDNS {
			if !shareInternalMailDomain(rdns, p.byHost) {
				return false
			}
		}
		if peer.hasAppleRDNS && !isAppleRelayHost(p.byHost) {
			return false
		}
		return true
	}
	return false
}

// trustedDeliveryHeader strips sender-forged delivery headers (Delivered-To,
// X-Original-To, X-ICLOUD-HME, etc.) that appear below an untrusted external
// Received boundary or after sender-authored message headers, while preserving
// genuine Apple mailgateway trailing X-ICLOUD-HME headers backed by top-level
// trusted Apple Received evidence.
func trustedDeliveryHeader(rawHeader []byte, parsed stdmail.Header) stdmail.Header {
	entries := parseOrderedHeaderFields(rawHeader)
	if len(entries) == 0 {
		return parsed
	}
	hasReceived := false
	lastNonTrailingIdx := -1
	for i, e := range entries {
		if strings.EqualFold(e.name, "Received") {
			hasReceived = true
			lastNonTrailingIdx = i
			continue
		}
		if isOriginContentHeader(e.name) || isStrongDeliveryHeader(e.name) || isWeakRecipientHeader(e.name) {
			lastNonTrailingIdx = i
		}
	}
	filtered := make(stdmail.Header, len(parsed))
	for k, vals := range parsed {
		if isDeliveryRoutingHeader(k) {
			continue
		}
		filtered[k] = append([]string(nil), vals...)
	}
	crossedUntrusted := false
	seenOriginHeader := false
	seenTopDelivery := false
	hasTopAppleRelay := false
	for i, e := range entries {
		if strings.EqualFold(e.name, "Received") {
			if !seenOriginHeader && !crossedUntrusted && isAppleRelayReceived(e.value) {
				hasTopAppleRelay = true
			}
			if !isTrustedRelayReceived(e.value) {
				crossedUntrusted = true
			}
			continue
		}
		if isOriginContentHeader(e.name) {
			seenOriginHeader = true
			if hasReceived {
				crossedUntrusted = true
			}
			continue
		}
		if !isDeliveryRoutingHeader(e.name) {
			continue
		}
		if strings.EqualFold(e.name, icloudHMEHeaderField) {
			// Apple's mailgateway appends X-ICLOUD-HME at the very end of the
			// message header block (after Received, From, Date, Subject, and To).
			// Accept it either in the trusted top section or in the trailing
			// append position backed by top-level trusted Apple Received
			// evidence, while continuing to strip sender-forged headers injected
			// below external Received hops or without trusted Apple provenance.
			isTrailing := i > lastNonTrailingIdx
			if hasReceived {
				if crossedUntrusted && !(isTrailing && hasTopAppleRelay) {
					continue
				}
			} else if seenOriginHeader && seenTopDelivery {
				continue
			}
		} else {
			if hasReceived {
				if crossedUntrusted {
					continue
				}
			} else if seenOriginHeader && seenTopDelivery {
				// Without Received headers, preserve legacy minimal fixtures while
				// still dropping forged delivery headers appended below From/Subject
				// when a top-of-message delivery header already exists.
				continue
			}
			seenTopDelivery = true
		}
		canon := textproto.CanonicalMIMEHeaderKey(e.name)
		filtered[canon] = append(filtered[canon], e.value)
	}
	return filtered
}

func addressesFromHeaders(header stdmail.Header, fields []string) ([]string, bool) {
	return parseRecipientAddresses(header, fields, false)
}

func parseRecipientAddresses(header stdmail.Header, fields []string, allowBlank bool) ([]string, bool) {
	seen := make(map[string]struct{})

	for _, field := range fields {
		for _, value := range headerValues(header, field) {
			if allowBlank && strings.TrimSpace(value) == "" {
				continue
			}
			if isRFC822RecipientHeader(field) {
				var ok bool
				value, ok = normalizeRFC822RecipientValue(field, value)
				if !ok {
					return nil, false
				}
			}
			addresses, err := headerAddressParser.ParseList(value)
			if err != nil {
				return nil, false
			}
			for _, address := range addresses {
				normalized := domain.NormalizeEmail(address.Address)
				if normalized != "" {
					seen[normalized] = struct{}{}
				}
			}
		}
	}

	result := make([]string, 0, len(seen))
	for address := range seen {
		result = append(result, address)
	}
	sort.Strings(result)
	return result, true
}

func normalizeRFC822RecipientValue(field, value string) (string, bool) {
	addressType, addressValue, found := strings.Cut(value, ";")
	if found {
		if !strings.EqualFold(strings.TrimSpace(addressType), "rfc822") {
			return "", false
		}
		return strings.TrimSpace(addressValue), true
	}
	// A few Apple/MTA variants omit the RFC 3461 type prefix even though the
	// field name is retained. Keep the stricter behavior for the standardized
	// Original-Recipient fields while accepting these two known variants.
	if strings.EqualFold(field, "X-Apple-Original-Recipient") ||
		strings.EqualFold(field, "Final-Recipient") {
		return strings.TrimSpace(value), strings.TrimSpace(value) != ""
	}
	return "", false
}

func isRFC822RecipientHeader(field string) bool {
	switch {
	case strings.EqualFold(field, "Original-Recipient"),
		strings.EqualFold(field, "X-Original-Recipient"),
		strings.EqualFold(field, "X-Apple-Original-Recipient"),
		strings.EqualFold(field, "Final-Recipient"):
		return true
	default:
		return false
	}
}

func hasAnyHeader(header stdmail.Header, fields []string) bool {
	for key := range header {
		for _, field := range fields {
			if strings.EqualFold(key, field) {
				return true
			}
		}
	}
	return false
}

func headerValues(header stdmail.Header, field string) []string {
	var result []string
	for key, values := range header {
		if strings.EqualFold(key, field) {
			result = append(result, values...)
		}
	}
	return result
}

func normalizeAliasAddress(value string) (string, bool) {
	value = strings.TrimSpace(value)
	parsed, err := headerAddressParser.Parse(value)
	if err != nil {
		return "", false
	}
	normalized := domain.NormalizeEmail(parsed.Address)
	return normalized, normalized != ""
}

func matchingAliasIDsForAccount(
	header stdmail.Header,
	aliases map[string][]int64,
	account domain.Account,
	allowWeak bool,
) []int64 {
	aliasID, determinate := classifyRecipientAlias(header, aliases, account, allowWeak)
	if !determinate || aliasID == 0 {
		return nil
	}
	return []int64{aliasID}
}

func classifyRecipientAlias(
	header stdmail.Header,
	aliases map[string][]int64,
	account domain.Account,
	allowWeak bool,
) (int64, bool) {
	switch domain.NormalizeMailboxType(account.MailboxType) {
	case domain.MailboxTypeCustom:
		aliasIDs, determinate := classifyCustomRecipientAliases(header, aliases, allowWeak)
		if !determinate || len(aliasIDs) != 1 {
			return 0, false
		}
		return aliasIDs[0], true
	case domain.MailboxTypeICloud:
		// Continue with the historical iCloud routing contract below. Empty
		// mailbox types normalize to iCloud for legacy in-memory accounts.
	default:
		return 0, false
	}

	// Preserve the legacy weak-header contract for the single-alias projection:
	// a visible To/Cc list is only decisive when it contains exactly one
	// mailbox. The archive projection can still retain multiple uniquely mapped
	// aliases when the explicit weak-header opt-in is enabled.
	if allowWeak && !hasAnyHeader(header, strongRecipientHeaderFields) {
		if _, present, _ := parseICloudHMERoute(header); !present {
			weakAddresses, valid := addressesFromHeaders(header, weakRecipientHeaderFields)
			if !valid || len(weakAddresses) != 1 {
				return 0, false
			}
		}
	}

	aliasIDs, determinate := classifyICloudRecipientAliases(header, aliases, account, allowWeak)
	if !determinate {
		return 0, false
	}
	if len(aliasIDs) == 0 {
		return 0, true
	}
	if len(aliasIDs) != 1 {
		return 0, false
	}
	return aliasIDs[0], true
}

// classifyICloudRecipientAliases classifies an iCloud message for both the
// legacy single-alias projection and the v2 archive. Apple normally preserves
// an explicit HME routing header. Forwarding providers may instead retain the
// HME address only in To/Cc while rewriting Delivered-To (or another strong
// envelope header) to the configured IMAP mailbox. In that case the visible
// address is accepted only when the strong delivery metadata also names the
// configured mailbox identity.
func classifyICloudRecipientAliases(
	header stdmail.Header,
	aliases map[string][]int64,
	account domain.Account,
	allowWeak bool,
) ([]int64, bool) {
	route, present, valid := parseICloudHMERoute(header)
	if present {
		if !valid {
			return nil, false
		}
		aliasID, determinate := aliasIDForAddress(route.privateAddress, aliases)
		if !determinate ||
			!hmeRouteMatchesForwardTarget(header, route, account, aliasID > 0) ||
			!hmeRouteMatchesVisibleRecipient(header, route, aliases) ||
			hmeRouteHasUnexpectedStrongRecipient(header, route, iCloudRouteAddresses(account), aliases) ||
			hmeRouteHasConflictingAlias(header, route, aliases) {
			return nil, false
		}
		if aliasID == 0 {
			return nil, true
		}
		return []int64{aliasID}, true
	}

	strongPresent := hasAnyHeader(header, strongRecipientHeaderFields)
	if strongPresent {
		strongAddresses, valid := addressesFromHeaders(header, strongRecipientHeaderFields)
		if !valid {
			return nil, false
		}
		strongIDs, determinate := iCloudStrongAliasIDs(strongAddresses, aliases, account)
		if !determinate {
			return nil, false
		}

		// If a strong header already names one or more registered HME aliases,
		// it is authoritative. A visible header that names a different local
		// alias is a conflict, while the forwarding mailbox itself is ignored.
		visibleIDs, visibleValid := visibleAliasIDs(header, aliases)
		if !visibleValid {
			return nil, false
		}
		if len(strongIDs) > 0 {
			if len(visibleIDs) > 0 && !sameAliasIDSet(strongIDs, visibleIDs) {
				return nil, false
			}
			return strongIDs, true
		}

		// A third-party forwarding mailbox commonly leaves only the physical
		// delivery address in strong headers. Recovering the HME address from
		// To/Cc remains an explicit weak-header opt-in even when that physical
		// address matches the configured mailbox.
		if !allowWeak {
			return nil, true
		}
		if !iCloudDeliveryTargetsOnly(strongAddresses, account) {
			return nil, true
		}
		return visibleIDs, true
	}

	if !allowWeak {
		return nil, true
	}
	weakAddresses, valid := addressesFromHeaders(header, weakRecipientHeaderFields)
	if !valid {
		return nil, false
	}
	return aliasIDsForAddresses(weakAddresses, aliases)
}

// matchesDirectICloudTargetFallback covers Apple's direct-mailbox delivery
// form where the upstream service reduces root+tag to the registered root and
// omits every routable envelope header. It is available only to a targeted
// on-demand read; account-wide scans retain the strict delivery-header rule.
func matchesDirectICloudTargetFallback(
	header stdmail.Header,
	aliases map[string][]int64,
	account domain.Account,
	targetAliasID int64,
) bool {
	if targetAliasID < 1 || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud ||
		iCloudReceiveModeForAccount(account) != iCloudReceiveDirect ||
		hasAnyHeader(header, []string{icloudHMEHeaderField}) ||
		hasAnyHeader(header, strongRecipientHeaderFields) {
		return false
	}
	for _, field := range weakRecipientHeaderFields {
		if !strings.EqualFold(field, "To") && hasAnyHeader(header, []string{field}) {
			return false
		}
	}
	if !hasAnyHeader(header, []string{"To"}) {
		return false
	}
	addresses, valid := addressesFromHeaders(header, []string{"To"})
	if !valid || len(addresses) != 1 {
		return false
	}
	ids, matched := aliasIDsForAddress(addresses[0], aliases)
	return matched && len(ids) == 1 && ids[0] == targetAliasID
}

// hmeRouteMatchesForwardTarget accepts Apple's account-level forwarding
// address. A forwarded message without envelope headers must name a known
// local alias and a configured target. An unconfigured intermediate address
// still requires evidence of both that address and the final delivery target.
func hmeRouteMatchesForwardTarget(
	header stdmail.Header,
	route icloudHMERoute,
	account domain.Account,
	knownAlias bool,
) bool {
	directTargets := iCloudDirectDeliveryTargets(account)
	_, directTarget := directTargets[route.forwardAddress]
	if iCloudReceiveModeForAccount(account) == iCloudReceiveDirect {
		return directTarget
	}
	targets := iCloudFinalDeliveryTargets(account)
	_, finalTarget := targets[route.forwardAddress]
	if !hasAnyHeader(header, strongRecipientHeaderFields) {
		return knownAlias && (directTarget || finalTarget)
	}

	// In a forwarding chain `f=` can name an intermediate address (the
	// reported sample has `f=ling@...` and `Delivered-To: mango@...`). Accept
	// that address only when the same message also carries a configured final
	// delivery target in a strong envelope header.
	foundRouteAddress := directTarget || finalTarget
	foundConfiguredTarget := false
	addresses, valid := addressesFromHeaders(header, strongRecipientHeaderFields)
	if !valid {
		return false
	}
	for _, address := range addresses {
		if address == route.forwardAddress {
			foundRouteAddress = true
		}
		if _, isTarget := targets[address]; isTarget {
			foundConfiguredTarget = true
		}
	}
	return foundRouteAddress && foundConfiguredTarget
}

// visibleAliasIDs extracts aliases from the user-visible recipient fields. It
// intentionally does not include strong envelope fields; those are evaluated
// separately so a forwarding mailbox cannot be mistaken for an HME alias.
func visibleAliasIDs(header stdmail.Header, aliases map[string][]int64) ([]int64, bool) {
	if !hasAnyHeader(header, weakRecipientHeaderFields) {
		return nil, true
	}
	addresses, valid := addressesFromHeaders(header, weakRecipientHeaderFields)
	if !valid {
		return nil, false
	}
	return aliasIDsForAddresses(addresses, aliases)
}

func aliasIDsForAddresses(addresses []string, aliases map[string][]int64) ([]int64, bool) {
	seen := make(map[int64]struct{})
	for _, address := range addresses {
		ids, matched := aliasIDsForAddress(address, aliases)
		if !matched {
			continue
		}
		if len(ids) != 1 || ids[0] <= 0 {
			return nil, false
		}
		seen[ids[0]] = struct{}{}
	}
	result := make([]int64, 0, len(seen))
	for id := range seen {
		result = append(result, id)
	}
	sort.Slice(result, func(i, j int) bool { return result[i] < result[j] })
	return result, true
}

func sameAliasIDSet(left, right []int64) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func iCloudStrongAliasIDs(
	addresses []string,
	aliases map[string][]int64,
	account domain.Account,
) ([]int64, bool) {
	ids, valid := aliasIDsForAddresses(addresses, aliases)
	if !valid {
		return nil, false
	}
	routeTargets := iCloudRouteAddresses(account)
	finalTargets := iCloudFinalDeliveryTargets(account)
	foundFinalTarget := false
	for _, address := range addresses {
		if _, matched := aliasIDsForAddress(address, aliases); matched {
			continue
		}
		if _, isTarget := routeTargets[address]; !isTarget {
			return nil, false
		}
		if _, isFinalTarget := finalTargets[address]; isFinalTarget {
			foundFinalTarget = true
		}
	}
	if iCloudReceiveModeForAccount(account) == iCloudReceiveForwarded && !foundFinalTarget {
		return nil, false
	}
	return ids, true
}

func iCloudDeliveryTargetsOnly(addresses []string, account domain.Account) bool {
	if len(addresses) == 0 {
		return false
	}
	targets := iCloudRouteAddresses(account)
	if len(targets) == 0 {
		return false
	}
	finalTargets := iCloudFinalDeliveryTargets(account)
	foundFinalTarget := false
	for _, address := range addresses {
		if _, ok := targets[address]; !ok {
			return false
		}
		if _, ok := finalTargets[address]; ok {
			foundFinalTarget = true
		}
	}
	return iCloudReceiveModeForAccount(account) == iCloudReceiveDirect || foundFinalTarget
}

// iCloudDirectDeliveryTargets contains every Apple-confirmed mailbox address
// belonging directly to this iCloud account: its account email, login identity,
// and any verified native @icloud.com/@me.com/@mac.com delivery addresses.
func iCloudDirectDeliveryTargets(account domain.Account) map[string]struct{} {
	values := make([]string, 0, len(account.DirectDeliveryEmails)+2)
	values = append(values, account.Email, account.AppleLoginID)
	values = append(values, account.DirectDeliveryEmails...)
	return normalizedICloudAddresses(values)
}

// iCloudRouteAddresses contains every address that may legitimately appear in
// the delivery chain: the Apple account addresses and, for a forwarded source,
// the configured physical IMAP username.
func iCloudRouteAddresses(account domain.Account) map[string]struct{} {
	targets := iCloudDirectDeliveryTargets(account)
	if iCloudReceiveModeForAccount(account) == iCloudReceiveForwarded {
		for address := range normalizedICloudAddresses([]string{account.IMAPUsername}) {
			targets[address] = struct{}{}
		}
	}
	return targets
}

// iCloudFinalDeliveryTargets identifies the address that proves this message
// reached the mailbox being read. In forwarded mode the iCloud primary is an
// allowed chain address, but it is not sufficient as final delivery evidence.
func iCloudFinalDeliveryTargets(account domain.Account) map[string]struct{} {
	if iCloudReceiveModeForAccount(account) == iCloudReceiveForwarded {
		return normalizedICloudAddresses([]string{account.IMAPUsername})
	}
	return iCloudDirectDeliveryTargets(account)
}

func normalizedICloudAddresses(values []string) map[string]struct{} {
	targets := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		parsed, err := headerAddressParser.Parse(value)
		if err != nil || parsed.Name != "" {
			continue
		}
		if normalized := domain.NormalizeEmail(parsed.Address); normalized != "" {
			targets[normalized] = struct{}{}
		}
	}
	return targets
}

func classifyCustomRecipientAliases(
	header stdmail.Header,
	aliases map[string][]int64,
	allowWeak bool,
) ([]int64, bool) {
	addresses, valid := customRecipientAddresses(header, allowWeak)
	if !valid {
		return nil, false
	}
	if len(addresses) == 0 {
		return nil, true
	}

	seenIDs := make(map[int64]string, len(addresses))
	for _, address := range addresses {
		aliasIDs, matched := aliasIDsForAddress(address, aliases)
		if !matched || len(aliasIDs) != 1 || aliasIDs[0] <= 0 {
			return nil, false
		}
		aliasID := aliasIDs[0]
		if previousAddress, duplicate := seenIDs[aliasID]; duplicate && previousAddress != address {
			return nil, false
		}
		seenIDs[aliasID] = address
	}

	result := make([]int64, 0, len(seenIDs))
	for aliasID := range seenIDs {
		result = append(result, aliasID)
	}
	sort.Slice(result, func(i, j int) bool { return result[i] < result[j] })
	return result, true
}

func customRecipientAddresses(header stdmail.Header, allowWeak bool) ([]string, bool) {
	for _, fields := range customRecipientHeaderTiers {
		if hasAnyHeader(header, fields) {
			addresses, valid := addressesFromHeaders(header, fields)
			return addresses, valid && len(addresses) > 0
		}
	}
	if !allowWeak {
		return nil, true
	}
	if !hasAnyHeader(header, weakRecipientHeaderFields) {
		return nil, true
	}
	addresses, valid := addressesFromHeaders(header, weakRecipientHeaderFields)
	return addresses, valid && len(addresses) > 0
}

func aliasIDForAddress(address string, aliases map[string][]int64) (int64, bool) {
	aliasIDs, matched := aliasIDsForAddress(address, aliases)
	if !matched {
		return 0, true
	}
	if len(aliasIDs) != 1 || aliasIDs[0] <= 0 {
		return 0, false
	}
	return aliasIDs[0], true
}

// aliasIDsForAddress only accepts an exact registered address, except that an
// otherwise-unregistered local-part tag may resolve to its exact same-domain
// root. This preserves a literal alias such as root+tag@example.com when it is
// registered, and deliberately performs no domain, dot, or fuzzy matching.
func aliasIDsForAddress(address string, aliases map[string][]int64) ([]int64, bool) {
	if aliasIDs, matched := aliases[address]; matched {
		return aliasIDs, true
	}
	local, domain, hasDomain := strings.Cut(address, "@")
	if !hasDomain || local == "" || domain == "" || strings.Contains(domain, "@") {
		return nil, false
	}
	plus := strings.IndexByte(local, '+')
	if plus < 1 || plus == len(local)-1 {
		return nil, false
	}
	root := local[:plus] + "@" + domain
	aliasIDs, matched := aliases[root]
	return aliasIDs, matched
}

// Apple encodes HME routing as semicolon-separated metadata, not an address
// list, so validate it independently before ordinary recipient classification.
func parseICloudHMERoute(header stdmail.Header) (icloudHMERoute, bool, bool) {
	values := headerValues(header, icloudHMEHeaderField)
	if len(values) == 0 {
		return icloudHMERoute{}, false, true
	}
	if len(values) != 1 {
		return icloudHMERoute{}, true, false
	}
	route, valid := parseICloudHMEValue(values[0])
	return route, true, valid
}

func parseICloudHMEValue(value string) (icloudHMERoute, bool) {
	if len(value) == 0 || len(value) > maxICloudHMEBytes || strings.ContainsAny(value, "\r\n") {
		return icloudHMERoute{}, false
	}
	parts := strings.Split(value, ";")
	if len(parts) == 0 || len(parts) > maxICloudHMEParams {
		return icloudHMERoute{}, false
	}
	params := make(map[string]string, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return icloudHMERoute{}, false
		}
		key, parameterValue, found := strings.Cut(part, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		parameterValue = strings.TrimSpace(parameterValue)
		if !found || !validICloudHMEParameterKey(key) ||
			strings.ContainsAny(parameterValue, "\r\n") {
			return icloudHMERoute{}, false
		}
		if _, duplicate := params[key]; duplicate {
			return icloudHMERoute{}, false
		}
		params[key] = parameterValue
	}

	privateAddress, ok := parseICloudHMEAddress(params, "p")
	if !ok {
		return icloudHMERoute{}, false
	}
	forwardAddress, ok := parseICloudHMEAddress(params, "f")
	if !ok || privateAddress == forwardAddress {
		return icloudHMERoute{}, false
	}
	// Older HME messages omit the role and use To.
	recipientRole := "to"
	if value, exists := params["r"]; exists {
		recipientRole = strings.ToLower(strings.TrimSpace(value))
		if recipientRole != "to" && recipientRole != "cc" && recipientRole != "bcc" {
			return icloudHMERoute{}, false
		}
	}
	if sender, exists := params["s"]; exists {
		if _, ok := parseICloudHMEAddressValue(sender); !ok {
			return icloudHMERoute{}, false
		}
	}
	return icloudHMERoute{
		privateAddress: privateAddress,
		forwardAddress: forwardAddress,
		recipientRole:  recipientRole,
		senderAddress:  domain.NormalizeEmail(params["s"]),
	}, true
}

func parseICloudHMEAddress(params map[string]string, key string) (string, bool) {
	value, exists := params[key]
	if !exists {
		return "", false
	}
	return parseICloudHMEAddressValue(value)
}

func parseICloudHMEAddressValue(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, " \t;,<>\"") {
		return "", false
	}
	parsed, err := headerAddressParser.Parse(value)
	if err != nil || parsed.Name != "" || !strings.EqualFold(parsed.Address, value) {
		return "", false
	}
	normalized := domain.NormalizeEmail(parsed.Address)
	return normalized, normalized != ""
}

func validICloudHMEParameterKey(key string) bool {
	if key == "" {
		return false
	}
	for _, char := range key {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
			return false
		}
	}
	return true
}

func hmeRouteMatchesVisibleRecipient(header stdmail.Header, route icloudHMERoute, aliases map[string][]int64) bool {
	if route.recipientRole == "bcc" {
		return true
	}
	field := "To"
	if route.recipientRole == "cc" {
		field = "Cc"
	}
	addresses, valid := parseRecipientAddresses(header, []string{field}, true)
	if !valid {
		return false
	}
	for _, address := range addresses {
		if hmeRouteMatchesPrivateAddress(address, route, aliases) {
			return true
		}
	}
	return len(addresses) == 0
}

func hmeRouteMatchesPrivateAddress(address string, route icloudHMERoute, aliases map[string][]int64) bool {
	if address == route.privateAddress {
		return true
	}
	privateID, ok := aliasIDForAddress(route.privateAddress, aliases)
	addressID, valid := aliasIDForAddress(address, aliases)
	return ok && valid && privateID > 0 && addressID == privateID
}

// hmeRouteHasUnexpectedStrongRecipient keeps an HME route bound to the same
// physical delivery chain. A forwarding mailbox may expose the Apple route,
// its intermediate address, and the configured final target; an unrelated
// strong recipient is evidence that the message belongs to another mailbox.
func hmeRouteHasUnexpectedStrongRecipient(
	header stdmail.Header,
	route icloudHMERoute,
	targets map[string]struct{},
	aliases map[string][]int64,
) bool {
	for _, field := range strongRecipientHeaderFields {
		if !hasAnyHeader(header, []string{field}) {
			continue
		}
		addresses, valid := addressesFromHeaders(header, []string{field})
		if !valid || len(addresses) == 0 {
			return true
		}
		for _, address := range addresses {
			if address == route.forwardAddress || hmeRouteMatchesPrivateAddress(address, route, aliases) {
				continue
			}
			if _, isTarget := targets[address]; isTarget {
				continue
			}
			return true
		}
	}
	return false
}

func hmeRouteHasConflictingAlias(
	header stdmail.Header,
	route icloudHMERoute,
	aliases map[string][]int64,
) bool {
	routeAliasID, _ := aliasIDForAddress(route.privateAddress, aliases)
	conflicts := func(address string) bool {
		if address == route.privateAddress {
			return false
		}
		id, determinate := aliasIDForAddress(address, aliases)
		return !determinate || (id > 0 && id != routeAliasID)
	}
	if conflicts(route.forwardAddress) {
		return true
	}
	strong, validStrong := addressesFromHeaders(header, strongRecipientHeaderFields)
	visible, validVisible := parseRecipientAddresses(header, weakRecipientHeaderFields, true)
	return !validStrong || !validVisible || slices.ContainsFunc(strong, conflicts) || slices.ContainsFunc(visible, conflicts)
}
