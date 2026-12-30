package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	stdmail "net/mail"
	"slices"
	"sort"
	"strings"
	"time"

	imap "github.com/emersion/go-imap/v2"
	imapclient "github.com/emersion/go-imap/v2/imapclient"
	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

// SharedPendingMessage carries metadata and optional staged quarantine content.
type SharedPendingMessage struct {
	UID           uint32    `json:"source_uid"`
	UIDValidity   uint32    `json:"uid_validity"`
	MessageID     string    `json:"message_id"`
	Subject       string    `json:"subject"`
	Reason        string    `json:"reason"`
	InternalDate  time.Time `json:"internal_date"`
	FromAddr      string    `json:"from_addr"`
	ToHeadersJSON string    `json:"to_headers_json"`
	Snippet       string    `json:"snippet"`
	ReceivedAt    time.Time `json:"received_at"`
	RawMIME       []byte    `json:"-"`
	RawMIMEPath   string    `json:"-"`
	RawBytes      int64     `json:"-"`
	RawSHA256     string    `json:"-"`
}

type SharedReceiverBatch struct {
	AfterPublish func(context.Context) error
	State        domain.IMAPSyncState
	Reset        bool
	HasMore      bool
	Messages     []domain.ArchivedMessage
	Pending      []SharedPendingMessage
}

func sharedRecipientHeadersJSON(header stdmail.Header) string {
	type entry struct {
		Name   string   `json:"name"`
		Values []string `json:"values"`
	}
	items := make([]entry, 0)
	for _, field := range recipientHeaderFieldsForFetch() {
		if values := headerValues(header, field); len(values) > 0 {
			items = append(items, entry{Name: field, Values: values})
		}
	}
	encoded, _ := json.Marshal(items)
	return string(encoded)
}

// ArchiveSharedWebMail consumes one source-level response with full headers.
// The caller must fetch the mailbox as a source, without filtering by an alias.
func (f *Fetcher) ArchiveSharedWebMail(ctx context.Context, receiver domain.MailReceiver, aliases []domain.Alias, previous *domain.IMAPSyncState, remote apple.WebMailResult) (SharedReceiverBatch, error) {
	out := SharedReceiverBatch{AfterPublish: remote.AfterPublish, HasMore: remote.HasMore, State: domain.IMAPSyncState{UIDValidity: remote.UIDValidity, UpdatedAt: f.settings().now().UTC()}, Reset: previous == nil || previous.UIDValidity != remote.UIDValidity}
	if remote.UIDValidity == 0 {
		return out, errors.New("shared webmail UIDVALIDITY missing")
	}
	if !out.Reset {
		out.State.LastUID = previous.LastUID
	}
	seen := make(map[uint32]bool)
	recipients := newSharedRecipientIndex(aliases, sharedReceiverAddresses(receiver, remote.DeliveryEmails...))
	for _, message := range remote.Messages {
		if err := ctx.Err(); err != nil {
			return SharedReceiverBatch{}, err
		}
		if message.UID == 0 || seen[message.UID] {
			return SharedReceiverBatch{}, errors.New("invalid shared webmail UID")
		}
		seen[message.UID] = true
		// Webmail snapshots can include older messages again; identity deduplication
		// also permits an older, late-visible item to be persisted on a later pass.
		out.State.LastUID = max(out.State.LastUID, message.UID)
		p := SharedPendingMessage{UID: message.UID, UIDValidity: remote.UIDValidity, InternalDate: message.ReceivedAt, ReceivedAt: message.ReceivedAt, ToHeadersJSON: "[]", Reason: "malformed_header"}
		if len(message.LongHeader) > f.settings().maxHeaderBytes {
			out.Pending = append(out.Pending, p)
			continue
		}
		rawHeader := strings.TrimRight(message.LongHeader, "\r\n") + "\r\n\r\n"
		parsedHeader, err := stdmail.ReadMessage(strings.NewReader(rawHeader))
		if err != nil {
			out.Pending = append(out.Pending, p)
			continue
		}
		trustedHeader := trustedDeliveryHeader([]byte(rawHeader), parsedHeader.Header)
		p.MessageID = domain.NormalizeMessageID(parsedHeader.Header.Get("Message-ID"))
		p.Subject, p.FromAddr = parsedHeader.Header.Get("Subject"), parsedHeader.Header.Get("From")
		p.ToHeadersJSON = sharedRecipientHeadersJSON(trustedHeader)
		p.Snippet, _ = truncateUTF8(message.TextBody, 4096)
		alias, reason := recipients.recipient(trustedHeader, f.AllowWeakRecipientHeaders)
		if reason != "" {
			p.Reason = reason
			out.Pending = append(out.Pending, p)
			continue
		}
		raw, err := webMailProjection(parsedHeader.Header, message)
		if err != nil {
			return SharedReceiverBatch{}, err
		}
		parsed, err := parseMIMEMessage(raw, int64(f.settings().maxBodyBytes))
		if err != nil {
			return SharedReceiverBatch{}, err
		}
		received := message.ReceivedAt
		if received.IsZero() && parsed.headerDate != nil {
			received = *parsed.headerDate
		}
		if received.IsZero() {
			received = out.State.UpdatedAt
		}
		archived := domain.ArchivedMessage{AccountID: alias.AccountID, ReceiverID: receiver.ID, SourceVersion: receiver.SourceVersion, UIDValidity: remote.UIDValidity, UID: message.UID, InternalDate: received.UTC(), RawMIME: raw, RawSize: int64(len(raw)), ContentState: domain.ArchiveContentAvailable, AliasIDs: []int64{alias.ID}, SyncedAt: out.State.UpdatedAt}
		projectParsedArchiveContent(&archived, parsed)
		archived.BodyTruncated = archived.BodyTruncated || message.BodyTruncated
		archived.OTP = ExtractOTP(archived.Subject, archived.TextBody, archived.HTMLBody)
		out.Messages = append(out.Messages, archived)
	}
	return out, nil
}

type sharedRecipientIndex struct {
	aliases       map[string][]int64
	byID          map[int64]domain.Alias
	accountEmails map[string]struct{}
	targets       map[string]struct{}
}

func sharedReceiverAddresses(receiver domain.MailReceiver, deliveryEmails ...string) map[string]struct{} {
	addresses := []string{receiver.Email, receiver.IMAPUsername}
	return normalizedICloudAddresses(append(addresses, deliveryEmails...))
}

func newSharedRecipientIndex(aliases []domain.Alias, targets map[string]struct{}) sharedRecipientIndex {
	index := sharedRecipientIndex{
		aliases: make(map[string][]int64, len(aliases)), byID: make(map[int64]domain.Alias, len(aliases)),
		accountEmails: make(map[string]struct{}), targets: targets,
	}
	for _, alias := range aliases {
		if !alias.Enabled || alias.AccountDisabled || alias.ID < 1 || alias.AccountID < 1 {
			continue
		}
		address, valid := normalizeAliasAddress(alias.Address)
		if !valid {
			continue
		}
		if previous, exists := index.byID[alias.ID]; exists {
			if previous.AccountID == alias.AccountID && domain.NormalizeEmail(previous.Address) == address {
				continue
			}
			// The same ID must never resolve to more than one owner or address.
			alias.AccountID = 0
		}
		alias.Address = address
		index.byID[alias.ID] = alias
		index.aliases[address] = append(index.aliases[address], alias.ID)
		if owner := domain.NormalizeEmail(alias.AccountEmail); owner != "" {
			index.accountEmails[owner] = struct{}{}
		}
	}
	return index
}

func (index sharedRecipientIndex) recipient(header stdmail.Header, allowWeak bool) (domain.Alias, string) {
	route, present, validHME := parseICloudHMERoute(header)
	addresses, valid := recipientAddresses(header, allowWeak && !present)
	if !valid {
		return domain.Alias{}, "malformed_recipient"
	}
	if present {
		if !validHME || !hmeRouteMatchesVisibleRecipient(header, route, index.aliases) {
			return domain.Alias{}, "malformed_hme"
		}
		id, determinate := aliasIDForAddress(route.privateAddress, index.aliases)
		if !determinate || hmeRouteHasConflictingAlias(header, route, index.aliases) {
			return domain.Alias{}, "ambiguous_recipient"
		}
		if id == 0 {
			return domain.Alias{}, "missing_recipient"
		}
		alias := index.byID[id]
		if alias.AccountID == 0 {
			return domain.Alias{}, "ambiguous_recipient"
		}
		targets := normalizedICloudAddresses([]string{alias.AccountEmail})
		for address := range index.targets {
			targets[address] = struct{}{}
		}
		if _, known := targets[route.forwardAddress]; !known {
			// A shared source may preserve an intermediate f= only in its
			// envelope chain. To/Cc cannot establish that intermediate hop.
			if _, otherOwner := index.accountEmails[route.forwardAddress]; otherOwner {
				return domain.Alias{}, "malformed_hme"
			}
			var hasIntermediate, hasSource bool
			for _, address := range addresses {
				hasIntermediate = hasIntermediate || address == route.forwardAddress
				_, source := index.targets[address]
				hasSource = hasSource || source
			}
			if !hasIntermediate || !hasSource {
				return domain.Alias{}, "malformed_hme"
			}
		}
		if hmeRouteHasUnexpectedStrongRecipient(header, route, targets, index.aliases) {
			return domain.Alias{}, "ambiguous_recipient"
		}
		return alias, ""
	}
	ids, determinate := aliasIDsForAddresses(addresses, index.aliases)
	if determinate && len(ids) == 0 && allowWeak && len(addresses) > 0 && hasAnyHeader(header, strongRecipientHeaderFields) &&
		!slices.ContainsFunc(addresses, func(address string) bool {
			_, target := index.targets[address]
			return !target
		}) {
		ids, determinate = visibleAliasIDs(header, index.aliases)
	}
	if !determinate || len(ids) > 1 {
		return domain.Alias{}, "ambiguous_recipient"
	}
	if len(ids) == 0 {
		return domain.Alias{}, "missing_recipient"
	}
	alias := index.byID[ids[0]]
	if alias.AccountID == 0 {
		return domain.Alias{}, "ambiguous_recipient"
	}
	return alias, ""
}

// FetchSharedReceiver reads a source once, including headers that cannot be routed.
func (f *Fetcher) FetchSharedReceiver(ctx context.Context, receiver domain.MailReceiver, account domain.Account, password string, aliases []domain.Alias, previous *domain.IMAPSyncState) (out SharedReceiverBatch, retErr error) {
	return f.fetchSharedReceiver(ctx, receiver, account, password, aliases, previous, true)
}

// FetchSharedReceiverDrain reads a shared source strictly for the supplied
// draining account's aliases without downloading or quarantining unrelated
// members' messages, while preserving bounded oversized-header fallback.
func (f *Fetcher) FetchSharedReceiverDrain(ctx context.Context, receiver domain.MailReceiver, account domain.Account, password string, aliases []domain.Alias, previous *domain.IMAPSyncState) (out SharedReceiverBatch, retErr error) {
	return f.fetchSharedReceiver(ctx, receiver, account, password, aliases, previous, false)
}

func (f *Fetcher) fetchSharedReceiver(ctx context.Context, receiver domain.MailReceiver, account domain.Account, password string, aliases []domain.Alias, previous *domain.IMAPSyncState, collectPending bool) (out SharedReceiverBatch, retErr error) {
	if receiver.ID < 1 || receiver.SourceVersion < 1 || !receiver.Enabled || (receiver.ReceiverType != domain.ReceiveModeIMAP && receiver.ReceiverType != domain.ReceiveModeNative) {
		return out, ErrInvalidIMAPConfig
	}
	account.Enabled = true
	account.ReceiveMode = receiver.ReceiverType
	messageAccountID := account.ID
	if receiver.ReceiverType == domain.ReceiveModeNative {
		if receiver.OwnerAccountID == nil || *receiver.OwnerAccountID < 1 {
			return out, errors.New("native shared receiver owner is unavailable")
		}
		account.ID = *receiver.OwnerAccountID
	} else if receiver.Shared {
		// Pin the shared physical connection carrier to -receiver.ID so a proxy
		// owned by another member passes ownership checks while preserving
		// proxy.AccountID for AAD decryption.
		account.ID = -receiver.ID
	}
	account.IMAPHost, account.IMAPPort = receiver.IMAPHost, receiver.IMAPPort
	account.IMAPUsername = receiver.IMAPUsername
	if account.IMAPUsername == "" {
		account.IMAPUsername = receiver.Email
	}
	account, settings, err := f.resolveIMAPSettings(ctx, account, password, f.settings())
	if err != nil {
		return out, err
	}
	if settings.nativeAuth != nil {
		defer func() { retErr = redactNativeError(retErr, settings.nativeSensitive.list()...) }()
	}
	host, address, username, err := accountEndpoint(account)
	if err != nil {
		return out, err
	}
	// A separate connection identity prevents reuse of an account's old source.
	client, _, release, err := acquireArchiveConnection(ctx, -receiver.ID, address, host, username, password, settings)
	if err != nil {
		return out, err
	}
	defer func() { release(retErr == nil) }()
	box, err := client.Select("INBOX", &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		return out, err
	}
	if box == nil || box.UIDValidity == 0 || box.UIDNext == 0 {
		return out, errors.New("invalid shared receiver UID state")
	}
	out.Reset = previous == nil || previous.UIDValidity != box.UIDValidity
	uids, more, cursor, err := discoverSharedReceiverUIDs(ctx, client, box, previous, settings)
	if err != nil {
		return out, err
	}
	out.State = domain.IMAPSyncState{UIDValidity: box.UIDValidity, LastUID: cursor, UpdatedAt: settings.now().UTC()}
	out.HasMore = more
	if len(uids) == 0 {
		return out, nil
	}
	deliveryAddresses := []string{account.IMAPUsername}
	if settings.nativeAuth != nil {
		deliveryAddresses = append(deliveryAddresses, settings.nativeAuth.PrimaryEmail, account.AppleLoginID)
		deliveryAddresses = append(deliveryAddresses, settings.nativeAuth.DeliveryEmails...)
	}
	recipients := newSharedRecipientIndex(aliases, sharedReceiverAddresses(receiver, deliveryAddresses...))
	candidates, pending, owners, err := sharedCandidateHeaders(client, uids, recipients, box.UIDValidity, settings, collectPending)
	if err != nil {
		return out, err
	}
	if collectPending {
		out.Pending = pending
	}
	// Quarantine content is fetched under the same per-message limit as routed
	// content. A partial literal aborts the whole batch before cursor publication.
	pendingByUID := make(map[uint32]int, len(out.Pending))
	for i, p := range out.Pending {
		pendingByUID[p.UID] = i
		candidates = append(candidates, archiveCandidate{uid: p.UID, rawSize: p.RawBytes, internalDate: p.InternalDate})
	}
	var fetched []domain.ArchivedMessage
	fetched, err = fetchArchivedMessages(client, candidates, messageAccountID, box.UIDValidity, out.State.UpdatedAt, settings)
	if err != nil {
		return out, err
	}
	for _, m := range fetched {
		if i, ok := pendingByUID[m.UID]; ok {
			p := &out.Pending[i]
			p.RawMIMEPath, p.RawSHA256, p.RawBytes = m.RawMIMEPath, m.RawSHA256, m.RawSize
			continue
		}
		m.AccountID = owners[m.UID]
		m.ReceiverID, m.SourceVersion = receiver.ID, receiver.SourceVersion
		out.Messages = append(out.Messages, m)
	}
	return out, nil
}

func discoverSharedReceiverUIDs(ctx context.Context, client *imapclient.Client, box *imap.SelectData, previous *domain.IMAPSyncState, settings fetchSettings) ([]uint32, bool, uint32, error) {
	upper := uint32(box.UIDNext - 1)
	last := uint32(0)
	if previous != nil && previous.UIDValidity == box.UIDValidity {
		last = previous.LastUID
	} else if upper > uint32(settings.maxCandidates) {
		last = upper - uint32(settings.maxCandidates)
	}
	if last > upper {
		var err error
		upper, err = reanchorSharedReceiverUpperUID(ctx, last, box.NumMessages, func(sequence uint32) (uint32, error) {
			uids, err := fetchArchiveSequenceUIDs(client, sequence, sequence)
			if err != nil {
				return 0, err
			}
			if mailbox := client.Mailbox(); mailbox == nil || mailbox.NumMessages != box.NumMessages || len(uids) != 1 {
				return 0, errors.New("shared receiver mailbox changed during UID probe")
			}
			return uids[0], nil
		})
		if err != nil {
			return nil, false, last, err
		}
	}
	// Wide UID gaps are discovered by a binary sequence probe, not UID enumeration.
	return discoverArchiveUIDs(client, last, upper, settings.maxIncrementalCandidates)
}

func reanchorSharedReceiverUpperUID(ctx context.Context, last, count uint32, probe func(uint32) (uint32, error)) (uint32, error) {
	if err := ctx.Err(); err != nil {
		return last, err
	}
	// UIDVALIDITY is unchanged. Never replay old UID identities if the mailbox
	// is empty or has expunged its tail, even when UIDNEXT is stale.
	if count == 0 {
		return last, nil
	}
	tail, err := probe(count)
	if err != nil {
		return last, err
	}
	if err := ctx.Err(); err != nil {
		return last, err
	}
	confirmed, err := probe(count)
	if err != nil {
		return last, err
	}
	if tail == 0 || confirmed != tail {
		return last, errors.New("shared receiver tail changed during UID probe")
	}
	if err := ctx.Err(); err != nil {
		return last, err
	}
	return max(last, tail), nil
}

func sharedCandidateHeaders(client *imapclient.Client, uids []uint32, recipients sharedRecipientIndex, validity uint32, settings fetchSettings, collectPending bool) ([]archiveCandidate, []SharedPendingMessage, map[uint32]int64, error) {
	set := imap.UIDSet{}
	requested := make(map[uint32]bool, len(uids))
	for _, uid := range uids {
		set.AddNum(imap.UID(uid))
		requested[uid] = true
	}
	fields := append(recipientHeaderFieldsForFetch(), "Message-ID", "Date", "From", "Subject")
	section := &imap.FetchItemBodySection{Specifier: imap.PartSpecifierHeader, HeaderFields: uniqueHeaderFields(fields), Partial: &imap.SectionPartial{Size: int64(settings.maxHeaderBytes) + 1}, Peek: true}
	command := client.Fetch(set, &imap.FetchOptions{UID: true, InternalDate: true, RFC822Size: true, Flags: true, BodySection: []*imap.FetchItemBodySection{section}})
	defer command.Close()
	var candidates []archiveCandidate
	var pending []SharedPendingMessage
	var truncatedList []archiveCandidate
	owners := make(map[uint32]int64)
	seen := make(map[uint32]bool)
	for message := command.Next(); message != nil; message = command.Next() {
		var c archiveCandidate
		var raw []byte
		for item := message.Next(); item != nil; item = message.Next() {
			switch item := item.(type) {
			case imapclient.FetchItemDataUID:
				c.uid = uint32(item.UID)
			case imapclient.FetchItemDataInternalDate:
				c.internalDate = item.Time
			case imapclient.FetchItemDataRFC822Size:
				c.rawSize = item.Size
			case imapclient.FetchItemDataFlags:
				for _, flag := range item.Flags {
					if flag == imap.FlagSeen {
						c.upstreamSeen = true
					}
				}
			case imapclient.FetchItemDataBodySection:
				if item.Literal != nil {
					var err error
					raw, err = io.ReadAll(io.LimitReader(item.Literal, int64(settings.maxHeaderBytes)+1))
					if err != nil {
						return nil, nil, nil, err
					}
					if _, err = io.Copy(io.Discard, item.Literal); err != nil {
						return nil, nil, nil, err
					}
				}
			}
		}
		if c.uid == 0 || !requested[c.uid] || seen[c.uid] {
			return nil, nil, nil, errors.New("unexpected shared receiver header UID")
		}
		seen[c.uid] = true
		if c.internalDate.IsZero() {
			c.internalDate = settings.now().UTC()
		}
		if len(raw) > settings.maxHeaderBytes && !collectPending {
			truncatedList = append(truncatedList, c)
			continue
		}
		p := SharedPendingMessage{UID: c.uid, UIDValidity: validity, InternalDate: c.internalDate, ReceivedAt: c.internalDate, ToHeadersJSON: "[]", Reason: "malformed_header", RawBytes: c.rawSize}
		if len(raw) > 0 && len(raw) <= settings.maxHeaderBytes {
			parsed, err := stdmail.ReadMessage(bytes.NewReader(raw))
			if err == nil {
				trustedHeader := trustedDeliveryHeader(raw, parsed.Header)
				p.MessageID = domain.NormalizeMessageID(parsed.Header.Get("Message-ID"))
				p.Subject = parsed.Header.Get("Subject")
				p.FromAddr = parsed.Header.Get("From")
				p.ToHeadersJSON = sharedRecipientHeadersJSON(trustedHeader)
				alias, reason := recipients.recipient(trustedHeader, settings.allowWeakRecipientHeaders)
				p.Reason = reason
				if reason == "" {
					c.parsed, err = parseMIMEMessageWithOptions(raw, defaultMIMELimits(0, defaultMetadataResultBytes), true)
					if err == nil {
						c.aliasIDs = []int64{alias.ID}
						owners[c.uid] = alias.AccountID
						candidates = append(candidates, c)
						continue
					}
					p.Reason = "malformed_header"
				}
			}
		}
		if collectPending {
			pending = append(pending, p)
		}
	}
	if err := command.Close(); err != nil {
		return nil, nil, nil, err
	}
	if len(seen) != len(requested) {
		return nil, nil, nil, errors.New("shared receiver header response omitted requested UID")
	}
	for _, c := range truncatedList {
		strongOnly := false
		narrowHeader, narrowErr := fetchMinimalCandidateHeader(client, c.uid, settings.maxHeaderBytes)
		if errors.Is(narrowErr, errMinimalHeaderExceeded) {
			strongOnly = true
			fallbackHeader, fallbackErr := fetchNoCCStrongCandidateHeader(client, c.uid, settings.maxHeaderBytes)
			if errors.Is(fallbackErr, errMinimalHeaderExceeded) {
				continue
			}
			if fallbackErr != nil {
				return nil, nil, nil, fmt.Errorf("fetch no-Cc strong shared candidate header for UID %d: %w", c.uid, fallbackErr)
			}
			narrowHeader = fallbackHeader
		} else if narrowErr != nil {
			return nil, nil, nil, fmt.Errorf("fetch minimal shared candidate header for UID %d: %w", c.uid, narrowErr)
		}
		if len(narrowHeader) == 0 {
			continue
		}
		parsed, err := stdmail.ReadMessage(bytes.NewReader(narrowHeader))
		if err != nil {
			continue
		}
		trustedHeader := trustedDeliveryHeader(narrowHeader, parsed.Header)
		allowWeak := settings.allowWeakRecipientHeaders
		if strongOnly {
			allowWeak = false
			if !hasAnyHeader(trustedHeader, []string{icloudHMEHeaderField}) &&
				!hasAnyHeader(trustedHeader, strongRecipientHeaderFields) {
				continue
			}
		}
		alias, reason := recipients.recipient(trustedHeader, allowWeak)
		if reason != "" {
			continue
		}
		c.parsed, err = parseMIMEMessageWithOptions(narrowHeader, defaultMIMELimits(0, defaultMetadataResultBytes), true)
		if err != nil {
			continue
		}
		c.aliasIDs = []int64{alias.ID}
		owners[c.uid] = alias.AccountID
		candidates = append(candidates, c)
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].uid < candidates[j].uid })
	sort.Slice(pending, func(i, j int) bool { return pending[i].UID < pending[j].UID })
	return candidates, pending, owners, nil
}
