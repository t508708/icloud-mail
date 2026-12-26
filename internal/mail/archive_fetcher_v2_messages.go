package mail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	stdmail "net/mail"
	"os"
	"sort"
	"strings"
	"time"

	imapv2 "github.com/emersion/go-imap/v2"
	imapclientv2 "github.com/emersion/go-imap/v2/imapclient"

	"icloud-api/internal/domain"
)

// establishArchiveRecentCursor returns the UID immediately before a bounded
// recent sequence window. It intentionally advances only the account cursor;
// the next incremental batch examines all UIDs and fetches content. This
// mirrors the legacy fetcher's reset boundary and avoids backfilling an entire
// existing mailbox when an alias is newly created or re-enabled.
func establishArchiveRecentCursor(
	ctx context.Context,
	client *imapclientv2.Client,
	numMessages uint32,
	upperUID uint32,
	limit int,
) (uint32, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	if limit < 1 {
		return 0, false, errors.New("incremental UID limit must be positive")
	}
	if numMessages == 0 {
		return upperUID, false, nil
	}
	if uint64(numMessages) <= uint64(limit) {
		return 0, true, nil
	}
	// Anchor the tail before and after locating the boundary. A stable tail is
	// needed because sequence numbers can shift when an EXPUNGE interleaves with
	// the boundary FETCH; on any mismatch the caller must retry without moving
	// the persisted cursor.
	tailSequence := numMessages
	tailBefore, err := fetchArchiveSequenceUIDs(client, tailSequence, tailSequence)
	if err != nil {
		return 0, false, fmt.Errorf("anchor recent mailbox window: %w", err)
	}
	if len(tailBefore) != 1 || tailBefore[0] == 0 || tailBefore[0] > upperUID {
		return 0, false, errors.New("anchor recent mailbox window: invalid trailing UID")
	}
	boundarySequence := numMessages - uint32(limit)
	boundary, err := fetchArchiveSequenceUIDs(client, boundarySequence, boundarySequence)
	if err != nil {
		return 0, false, fmt.Errorf("locate recent mailbox window: %w", err)
	}
	if len(boundary) != 1 || boundary[0] == 0 || boundary[0] >= tailBefore[0] {
		return 0, false, fmt.Errorf(
			"recent mailbox boundary sequence %d returned invalid UID %d (tail UID %d, upper UID %d)",
			boundarySequence, func() uint32 {
				if len(boundary) == 1 {
					return boundary[0]
				}
				return 0
			}(), tailBefore[0], upperUID,
		)
	}
	tailAfter, err := fetchArchiveSequenceUIDs(client, tailSequence, tailSequence)
	if err != nil {
		return 0, false, fmt.Errorf("recheck recent mailbox window anchor: %w", err)
	}
	if len(tailAfter) != 1 || tailAfter[0] != tailBefore[0] {
		return 0, false, errors.New("recent mailbox window changed while establishing cursor")
	}
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	return boundary[0], true, nil
}

func fetchArchiveCandidateHeaders(
	client *imapclientv2.Client,
	uids []uint32,
	aliases map[string][]int64,
	account domain.Account,
	settings fetchSettings,
) ([]archiveCandidate, error) {
	fields := recipientHeaderFieldsForFetch()
	fields = append(fields, "Message-ID", "Date", "From", "Subject")
	fields = uniqueHeaderFields(fields)
	section := &imapv2.FetchItemBodySection{
		Specifier:    imapv2.PartSpecifierHeader,
		HeaderFields: fields,
		Partial:      &imapv2.SectionPartial{Offset: 0, Size: int64(settings.maxHeaderBytes) + 1},
		Peek:         true,
	}
	set := imapv2.UIDSet{}
	for _, uid := range uids {
		set.AddNum(imapv2.UID(uid))
	}
	command := client.Fetch(set, &imapv2.FetchOptions{
		UID:          true,
		Flags:        true,
		InternalDate: true,
		RFC822Size:   true,
		BodySection:  []*imapv2.FetchItemBodySection{section},
	})
	defer command.Close()
	requested := make(map[uint32]struct{}, len(uids))
	for _, uid := range uids {
		requested[uid] = struct{}{}
	}
	seen := make(map[uint32]struct{}, len(uids))
	var candidates []archiveCandidate
	type pendingTruncated struct {
		uid          uint32
		internalDate time.Time
		rawSize      int64
		upstreamSeen bool
	}
	var truncatedList []pendingTruncated
	for message := command.Next(); message != nil; message = command.Next() {
		var candidate archiveCandidate
		var header []byte
		gotHeader := false
		headerTruncated := false
		for item := message.Next(); item != nil; item = message.Next() {
			switch item := item.(type) {
			case imapclientv2.FetchItemDataUID:
				candidate.uid = uint32(item.UID)
			case imapclientv2.FetchItemDataInternalDate:
				candidate.internalDate = item.Time
			case imapclientv2.FetchItemDataRFC822Size:
				candidate.rawSize = item.Size
			case imapclientv2.FetchItemDataFlags:
				for _, flag := range item.Flags {
					if flag == imapv2.FlagSeen {
						candidate.upstreamSeen = true
						break
					}
				}
			case imapclientv2.FetchItemDataBodySection:
				if item.Literal == nil {
					continue
				}
				if !matchesHeaderFetchSection(item, section) {
					if _, err := io.Copy(io.Discard, item.Literal); err != nil {
						return nil, fmt.Errorf("drain unexpected body section: %w", err)
					}
					continue
				}
				if gotHeader {
					_, _ = io.Copy(io.Discard, item.Literal)
					return nil, fmt.Errorf("fetch candidate headers returned duplicate header section for UID %d", candidate.uid)
				}
				gotHeader = true
				if item.Literal.Size() > int64(settings.maxHeaderBytes) {
					headerTruncated = true
				}
				var readErr error
				header, readErr = io.ReadAll(io.LimitReader(item.Literal, int64(settings.maxHeaderBytes)+1))
				if readErr != nil {
					return nil, fmt.Errorf("read candidate header: %w", readErr)
				}
				if _, err := io.Copy(io.Discard, item.Literal); err != nil {
					return nil, fmt.Errorf("drain candidate header: %w", err)
				}
				if len(header) > settings.maxHeaderBytes {
					header = header[:settings.maxHeaderBytes]
					headerTruncated = true
				}
			}
		}
		if _, ok := requested[candidate.uid]; !ok || candidate.uid == 0 {
			return nil, fmt.Errorf("fetch candidate headers returned unexpected UID %d", candidate.uid)
		}
		if _, duplicate := seen[candidate.uid]; duplicate {
			return nil, fmt.Errorf("fetch candidate headers returned duplicate UID %d", candidate.uid)
		}
		seen[candidate.uid] = struct{}{}
		if !gotHeader {
			return nil, fmt.Errorf("fetch candidate headers omitted header literal for UID %d", candidate.uid)
		}
		if headerTruncated {
			truncatedList = append(truncatedList, pendingTruncated{
				uid:          candidate.uid,
				internalDate: candidate.internalDate,
				rawSize:      candidate.rawSize,
				upstreamSeen: candidate.upstreamSeen,
			})
			continue
		}
		matchedCandidate, include, err := classifyCandidateFromHeader(candidate, header, aliases, account, settings)
		if err != nil {
			return nil, err
		}
		if include {
			candidates = append(candidates, matchedCandidate)
		}
	}
	if err := command.Close(); err != nil {
		return nil, fmt.Errorf("fetch candidate headers: %w", err)
	}
	if len(seen) != len(requested) {
		return nil, fmt.Errorf("fetch candidate headers omitted %d requested UID(s)", len(requested)-len(seen))
	}
	for _, item := range truncatedList {
		candidate := archiveCandidate{
			uid:          item.uid,
			internalDate: item.internalDate,
			rawSize:      item.rawSize,
			upstreamSeen: item.upstreamSeen,
		}
		narrowHeader, narrowErr := fetchMinimalCandidateHeader(client, item.uid, settings.maxHeaderBytes)
		if errors.Is(narrowErr, errMinimalHeaderExceeded) {
			fallbackHeader, fallbackErr := fetchNoCCStrongCandidateHeader(client, item.uid, settings.maxHeaderBytes)
			if errors.Is(fallbackErr, errMinimalHeaderExceeded) {
				slog.Warn("跳过剥离Cc后仍超限的候选邮件", "account_id", account.ID, "uid", item.uid, "limit_bytes", max(settings.maxHeaderBytes, 512<<10))
				continue
			}
			if fallbackErr != nil {
				return nil, fmt.Errorf("fetch no-Cc strong candidate header for UID %d: %w", item.uid, fallbackErr)
			}
			if len(fallbackHeader) == 0 {
				slog.Warn("跳过剥离Cc降级头部为空的候选邮件", "account_id", account.ID, "uid", item.uid)
				continue
			}
			matchedCandidate, include, err := classifyStrongOnlyCandidateFromHeader(candidate, fallbackHeader, aliases, account, settings)
			if err != nil {
				return nil, err
			}
			if include {
				candidates = append(candidates, matchedCandidate)
			}
			continue
		}
		if narrowErr != nil {
			return nil, fmt.Errorf("fetch minimal candidate header for UID %d: %w", item.uid, narrowErr)
		}
		if len(narrowHeader) == 0 {
			slog.Warn("跳过精简头部为空的候选邮件", "account_id", account.ID, "uid", item.uid)
			continue
		}
		matchedCandidate, include, err := classifyCandidateFromHeader(candidate, narrowHeader, aliases, account, settings)
		if err != nil {
			return nil, err
		}
		if include {
			candidates = append(candidates, matchedCandidate)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].uid < candidates[j].uid })
	return candidates, nil
}

var errMinimalHeaderExceeded = errors.New("minimal candidate header still exceeded limit")

func classifyCandidateFromHeader(
	candidate archiveCandidate,
	header []byte,
	aliases map[string][]int64,
	account domain.Account,
	settings fetchSettings,
) (archiveCandidate, bool, error) {
	return classifyCandidateFromHeaderWithMode(candidate, header, aliases, account, settings, false)
}

// classifyStrongOnlyCandidateFromHeader classifies a message fetched via the
// bounded Cc-stripped fallback. It only permits archival when trusted strong
// delivery headers (X-ICLOUD-HME or strong envelope headers) uniquely and
// unambiguously resolve to a single alias without weak fallback or conflict.
func classifyStrongOnlyCandidateFromHeader(
	candidate archiveCandidate,
	header []byte,
	aliases map[string][]int64,
	account domain.Account,
	settings fetchSettings,
) (archiveCandidate, bool, error) {
	return classifyCandidateFromHeaderWithMode(candidate, header, aliases, account, settings, true)
}

func classifyCandidateFromHeaderWithMode(
	candidate archiveCandidate,
	header []byte,
	aliases map[string][]int64,
	account domain.Account,
	settings fetchSettings,
	strongOnly bool,
) (archiveCandidate, bool, error) {
	if len(header) == 0 {
		slog.Warn("跳过空头部候选邮件", "account_id", account.ID, "uid", candidate.uid)
		return archiveCandidate{}, false, nil
	}
	parsedHeader, err := stdmail.ReadMessage(bytes.NewReader(header))
	if err != nil {
		slog.Warn("跳过头部解析失败的候选邮件", "account_id", account.ID, "uid", candidate.uid, "reason", "malformed_header")
		return archiveCandidate{}, false, nil
	}
	trustedHeader := trustedDeliveryHeader(header, parsedHeader.Header)
	allowWeak := settings.allowWeakRecipientHeaders
	if strongOnly {
		allowWeak = false
		if !hasAnyHeader(trustedHeader, []string{icloudHMEHeaderField}) &&
			!hasAnyHeader(trustedHeader, strongRecipientHeaderFields) {
			slog.Warn("跳过剥离Cc降级后缺少强投递头的候选邮件", "account_id", account.ID, "uid", candidate.uid)
			return archiveCandidate{}, false, nil
		}
	}
	var determinate bool
	candidate.aliasIDs, determinate = classifyArchiveRecipientAliases(trustedHeader, aliases, account, allowWeak)
	if !determinate {
		// Never abort the entire mailbox batch on a single spam/malformed or
		// ambiguous message; skipping prevents permanent cursor stalls while
		// refusing to guess attribution.
		slog.Warn("跳过收件归属不明确的候选邮件", "account_id", account.ID, "uid", candidate.uid)
		return archiveCandidate{}, false, nil
	}
	if strongOnly && len(candidate.aliasIDs) != 1 {
		if len(candidate.aliasIDs) > 1 {
			slog.Warn("跳过剥离Cc降级后存在多别名冲突的候选邮件", "account_id", account.ID, "uid", candidate.uid)
		}
		return archiveCandidate{}, false, nil
	}
	if !strongOnly && len(candidate.aliasIDs) == 0 && settings.targetAliasID > 0 &&
		matchesDirectICloudTargetFallback(trustedHeader, aliases, account, settings.targetAliasID) {
		candidate.aliasIDs = []int64{settings.targetAliasID}
	}
	if settings.targetAliasID > 0 {
		matched := false
		for _, aliasID := range candidate.aliasIDs {
			if aliasID == settings.targetAliasID {
				matched = true
				break
			}
		}
		if !matched {
			return archiveCandidate{}, false, nil
		}
		// Classify with the complete recipient context, but route and fetch
		// bodies only for the requested alias's publication.
		candidate.aliasIDs = []int64{settings.targetAliasID}
	}
	if len(candidate.aliasIDs) == 0 {
		return archiveCandidate{}, false, nil
	}
	candidate.parsed, err = parseMIMEMessageWithOptions(
		header,
		defaultMIMELimits(0, defaultMetadataResultBytes),
		true,
	)
	if err != nil {
		slog.Warn("跳过元数据解析失败的候选邮件", "account_id", account.ID, "uid", candidate.uid, "reason", "metadata_parse_failed")
		return archiveCandidate{}, false, nil
	}
	if candidate.internalDate.IsZero() {
		candidate.internalDate = time.Now().UTC()
	}
	return candidate, true, nil
}

// matchesHeaderFetchSection verifies that a FETCH BODY section response
// actually corresponds to our requested top-level header fetch (offset 0) and
// covers every requested header field, rejecting unrelated sections such as
// BODY[TEXT], sub-parts, non-zero partials, or incomplete field subsets.
func matchesHeaderFetchSection(item imapclientv2.FetchItemDataBodySection, req *imapv2.FetchItemBodySection) bool {
	resp := item.Section
	if resp == nil || req == nil {
		return false
	}
	if item.MatchCommand(req) {
		return true
	}
	if resp.Specifier != imapv2.PartSpecifierHeader || len(resp.Part) > 0 || len(resp.HeaderFieldsNot) > 0 {
		return false
	}
	if resp.Partial != nil && resp.Partial.Offset != 0 {
		return false
	}
	// A server returning the full BODY[HEADER] superset contains all requested fields.
	if len(resp.HeaderFields) == 0 {
		return true
	}
	present := make(map[string]struct{}, len(resp.HeaderFields))
	for _, field := range resp.HeaderFields {
		present[strings.ToLower(strings.TrimSpace(field))] = struct{}{}
	}
	for _, want := range req.HeaderFields {
		if _, ok := present[strings.ToLower(strings.TrimSpace(want))]; !ok {
			return false
		}
	}
	return true
}

// fetchMinimalCandidateHeader retries a single UID whose initial header fetch
// exceeded maxHeaderBytes with a larger bounded header limit while keeping the
// full recipient header set intact so HME conflict checks (including Cc and
// Resent-* headers) cannot be bypassed.
func fetchMinimalCandidateHeader(client *imapclientv2.Client, uid uint32, maxBytes int) ([]byte, error) {
	narrowLimit := max(maxBytes, 256<<10)
	fields := recipientHeaderFieldsForFetch()
	fields = append(fields, "Message-ID", "Date", "From", "Subject")
	return fetchSingleCandidateHeader(client, uid, uniqueHeaderFields(fields), narrowLimit)
}

// fetchNoCCStrongCandidateHeader is a bounded fallback used only when a
// legitimate mass-Cc message still exceeds fetchMinimalCandidateHeader's limit.
// It strips Cc/Resent-Cc while retaining Received, X-ICLOUD-HME, all strong
// delivery headers, To, and basic metadata; callers must only accept a unique,
// unambiguous strong-header attribution.
func fetchNoCCStrongCandidateHeader(client *imapclientv2.Client, uid uint32, maxBytes int) ([]byte, error) {
	fallbackLimit := max(maxBytes, 512<<10)
	fields := []string{"Received", icloudHMEHeaderField}
	fields = append(fields, strongRecipientHeaderFields...)
	fields = append(fields, "To", "From", "Subject", "Date", "Message-ID")
	return fetchSingleCandidateHeader(client, uid, uniqueHeaderFields(fields), fallbackLimit)
}

func fetchSingleCandidateHeader(client *imapclientv2.Client, uid uint32, fields []string, limit int) ([]byte, error) {
	section := &imapv2.FetchItemBodySection{
		Specifier:    imapv2.PartSpecifierHeader,
		HeaderFields: fields,
		Partial:      &imapv2.SectionPartial{Offset: 0, Size: int64(limit) + 1},
		Peek:         true,
	}
	set := imapv2.UIDSet{}
	set.AddNum(imapv2.UID(uid))
	command := client.Fetch(set, &imapv2.FetchOptions{
		UID:         true,
		BodySection: []*imapv2.FetchItemBodySection{section},
	})
	defer command.Close()
	var header []byte
	gotUID := false
	gotHeader := false
	exceeded := false
	for message := command.Next(); message != nil; message = command.Next() {
		var respUID uint32
		var msgHeader []byte
		msgGotHeader := false
		msgExceeded := false
		for item := message.Next(); item != nil; item = message.Next() {
			switch item := item.(type) {
			case imapclientv2.FetchItemDataUID:
				respUID = uint32(item.UID)
			case imapclientv2.FetchItemDataBodySection:
				if item.Literal == nil {
					continue
				}
				if !matchesHeaderFetchSection(item, section) {
					if _, err := io.Copy(io.Discard, item.Literal); err != nil {
						return nil, fmt.Errorf("drain unexpected minimal body section: %w", err)
					}
					continue
				}
				if msgGotHeader {
					_, _ = io.Copy(io.Discard, item.Literal)
					return nil, fmt.Errorf("minimal candidate header returned duplicate header section for UID %d", uid)
				}
				msgGotHeader = true
				raw, err := io.ReadAll(io.LimitReader(item.Literal, int64(limit)+1))
				if err != nil {
					return nil, err
				}
				if _, err := io.Copy(io.Discard, item.Literal); err != nil {
					return nil, err
				}
				if len(raw) > limit {
					msgExceeded = true
					continue
				}
				msgHeader = raw
			}
		}
		if respUID != uid {
			return nil, fmt.Errorf("minimal candidate header returned unexpected UID %d (want %d)", respUID, uid)
		}
		if gotUID {
			return nil, fmt.Errorf("minimal candidate header returned duplicate UID %d", uid)
		}
		gotUID = true
		gotHeader = msgGotHeader
		exceeded = msgExceeded
		header = msgHeader
	}
	if err := command.Close(); err != nil {
		return nil, err
	}
	if !gotUID || !gotHeader {
		return nil, fmt.Errorf("minimal candidate header response omitted header literal for UID %d", uid)
	}
	if exceeded {
		return nil, errMinimalHeaderExceeded
	}
	return header, nil
}

func classifyArchiveRecipientAliases(
	header stdmail.Header,
	aliases map[string][]int64,
	account domain.Account,
	allowWeak bool,
) ([]int64, bool) {
	switch domain.NormalizeMailboxType(account.MailboxType) {
	case domain.MailboxTypeCustom:
		return classifyCustomRecipientAliases(header, aliases, allowWeak)
	case domain.MailboxTypeICloud:
		// Continue with the historical iCloud routing contract below. Empty
		// mailbox types normalize to iCloud for legacy in-memory accounts.
	default:
		return nil, false
	}
	return classifyICloudRecipientAliases(header, aliases, account, allowWeak)
}

// fetchArchivedMessages downloads all eligible literals in one UID FETCH.
// Apple IMAP round trips dominate synchronization latency; one command per
// bounded batch keeps progress and rollback bounded while avoiding a separate
// FETCH for every matching message.
func fetchArchivedMessages(
	client *imapclientv2.Client,
	candidates []archiveCandidate,
	accountID int64,
	uidValidity uint32,
	syncedAt time.Time,
	settings fetchSettings,
) ([]domain.ArchivedMessage, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	if settings.archiveTempDir == "" {
		return nil, errors.New("mail archive temporary directory is not configured")
	}
	if err := os.MkdirAll(settings.archiveTempDir, 0o700); err != nil {
		return nil, fmt.Errorf("create mail archive temporary directory: %w", err)
	}
	byUID := make(map[uint32]archiveCandidate, len(candidates))
	indexByUID := make(map[uint32]int, len(candidates))
	result := make([]domain.ArchivedMessage, 0, len(candidates))
	set := imapv2.UIDSet{}
	fetchCount := 0
	for _, candidate := range candidates {
		if candidate.uid == 0 {
			return nil, errors.New("archive candidate has empty UID")
		}
		if _, duplicate := byUID[candidate.uid]; duplicate {
			return nil, fmt.Errorf("archive candidates contain duplicate UID %d", candidate.uid)
		}
		byUID[candidate.uid] = candidate
		archived := domain.ArchivedMessage{
			AccountID:    accountID,
			UIDValidity:  uidValidity,
			UID:          candidate.uid,
			MessageID:    candidate.parsed.messageID,
			InternalDate: candidate.internalDate,
			HeaderDate:   candidate.parsed.headerDate,
			From:         candidate.parsed.from,
			To:           candidate.parsed.to,
			CC:           candidate.parsed.cc,
			Subject:      candidate.parsed.subject,
			RawSize:      candidate.rawSize,
			UpstreamSeen: candidate.upstreamSeen,
			AliasIDs:     append([]int64(nil), candidate.aliasIDs...),
			SyncedAt:     syncedAt,
		}
		if messageExceedsArchiveLimit(candidate.rawSize, settings.maxMessageBytes) {
			archived.ContentState = domain.ArchiveContentOversized
			archived.OTP = ExtractOTP(archived.Subject, "", "")
		} else {
			set.AddNum(imapv2.UID(candidate.uid))
			fetchCount++
		}
		indexByUID[candidate.uid] = len(result)
		result = append(result, archived)
	}
	if fetchCount == 0 {
		return result, nil
	}

	command := client.Fetch(set, &imapv2.FetchOptions{
		UID:          true,
		InternalDate: true,
		RFC822Size:   true,
		BodySection:  []*imapv2.FetchItemBodySection{{Peek: true}},
	})
	defer command.Close()
	found := make(map[uint32]bool, fetchCount)
	staged := make(map[uint32]string, fetchCount)
	var pendingPath string
	cleanup := func() {
		if pendingPath != "" {
			_ = os.Remove(pendingPath)
		}
		for _, path := range staged {
			_ = os.Remove(path)
		}
	}
	for message := command.Next(); message != nil; message = command.Next() {
		var uid uint32
		var literalSize int64
		var digest string
		var internalDate time.Time
		literalFound := false
		for item := message.Next(); item != nil; item = message.Next() {
			switch item := item.(type) {
			case imapclientv2.FetchItemDataUID:
				uid = uint32(item.UID)
			case imapclientv2.FetchItemDataInternalDate:
				internalDate = item.Time
			case imapclientv2.FetchItemDataBodySection:
				if item.Literal == nil {
					continue
				}
				if literalFound {
					_, _ = io.Copy(io.Discard, item.Literal)
					cleanup()
					return nil, errors.New("fetch archived message returned duplicate literal")
				}
				literalFound = true
				literalSize = item.Literal.Size()
				if messageExceedsArchiveLimit(literalSize, settings.maxMessageBytes) {
					if _, err := io.Copy(io.Discard, item.Literal); err != nil {
						cleanup()
						return nil, fmt.Errorf("drain oversized MIME: %w", err)
					}
					continue
				}
				path, stagedDigest, writeErr := writeArchiveLiteral(settings.archiveTempDir, item.Literal, literalSize)
				if writeErr != nil {
					cleanup()
					return nil, writeErr
				}
				pendingPath = path
				// UID may follow BODY in a valid IMAP response.
				digest = stagedDigest
			}
		}
		candidate, ok := byUID[uid]
		if !ok || uid == 0 || messageExceedsArchiveLimit(candidate.rawSize, settings.maxMessageBytes) {
			cleanup()
			return nil, fmt.Errorf("fetch archived message returned unexpected UID %d", uid)
		}
		if found[uid] || !literalFound {
			cleanup()
			return nil, fmt.Errorf("fetch archived message UID %d returned duplicate or missing literal", uid)
		}
		archived := &result[indexByUID[uid]]
		archived.RawSize = literalSize
		if !internalDate.IsZero() {
			archived.InternalDate = internalDate
		}
		if pendingPath == "" {
			archived.ContentState = domain.ArchiveContentOversized
			archived.OTP = ExtractOTP(archived.Subject, "", "")
		} else {
			staged[uid] = pendingPath
			archived.RawMIMEPath = pendingPath
			archived.RawSHA256 = digest
			archived.ContentState = domain.ArchiveContentAvailable
			pendingPath = ""
		}
		found[uid] = true
	}
	if err := command.Close(); err != nil {
		cleanup()
		if isUnsupportedBatchBodyFetch(err) {
			return fetchArchivedMessagesIndividually(client, candidates, accountID, uidValidity, syncedAt, settings)
		}
		return nil, fmt.Errorf("fetch archived messages: %w", err)
	}
	for uid := range byUID {
		if messageExceedsArchiveLimit(byUID[uid].rawSize, settings.maxMessageBytes) {
			continue
		}
		if !found[uid] {
			cleanup()
			return nil, fmt.Errorf("fetch archived message UID %d returned no literal", uid)
		}
	}

	limits := defaultMIMELimits(int64(settings.maxBodyBytes), int64(settings.maxParsedMessageBytes))
	for uid, path := range staged {
		file, err := os.Open(path)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("open staged MIME for parsing: %w", err)
		}
		parsed, parseErr := parseMIMEMessageReader(file, result[indexByUID[uid]].RawSize, limits)
		if _, err := io.Copy(io.Discard, file); err != nil {
			parseErr = &MIMEReadError{err}
		}
		closeErr := file.Close()
		archived := &result[indexByUID[uid]]
		if err := applyParsedArchiveResult(archived, parsed, parseErr); err != nil {
			cleanup()
			return nil, err
		}
		if closeErr != nil {
			cleanup()
			return nil, closeErr
		}
	}
	return result, nil
}

func isUnsupportedBatchBodyFetch(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "serverbug") || strings.Contains(message, "static uid")
}

func fetchArchivedMessagesIndividually(
	client *imapclientv2.Client,
	candidates []archiveCandidate,
	accountID int64,
	uidValidity uint32,
	syncedAt time.Time,
	settings fetchSettings,
) ([]domain.ArchivedMessage, error) {
	result := make([]domain.ArchivedMessage, 0, len(candidates))
	for _, candidate := range candidates {
		archived, err := fetchArchivedMessage(client, candidate, accountID, uidValidity, syncedAt, settings)
		if err != nil {
			for _, previous := range result {
				if previous.RawMIMEPath != "" {
					_ = os.Remove(previous.RawMIMEPath)
				}
			}
			return nil, err
		}
		result = append(result, archived)
	}
	return result, nil
}

// fetchArchivedMessage handles the single-message compatibility fallback.
func fetchArchivedMessage(
	client *imapclientv2.Client,
	candidate archiveCandidate,
	accountID int64,
	uidValidity uint32,
	syncedAt time.Time,
	settings fetchSettings,
) (domain.ArchivedMessage, error) {
	archived := domain.ArchivedMessage{
		AccountID:    accountID,
		UIDValidity:  uidValidity,
		UID:          candidate.uid,
		MessageID:    candidate.parsed.messageID,
		InternalDate: candidate.internalDate,
		HeaderDate:   candidate.parsed.headerDate,
		From:         candidate.parsed.from,
		To:           candidate.parsed.to,
		CC:           candidate.parsed.cc,
		Subject:      candidate.parsed.subject,
		RawSize:      candidate.rawSize,
		UpstreamSeen: candidate.upstreamSeen,
		AliasIDs:     append([]int64(nil), candidate.aliasIDs...),
		SyncedAt:     syncedAt,
	}
	if messageExceedsArchiveLimit(candidate.rawSize, settings.maxMessageBytes) {
		archived.ContentState = domain.ArchiveContentOversized
		archived.OTP = ExtractOTP(archived.Subject, "", "")
		return archived, nil
	}
	if settings.archiveTempDir == "" {
		return domain.ArchivedMessage{}, errors.New("mail archive temporary directory is not configured")
	}
	if err := os.MkdirAll(settings.archiveTempDir, 0o700); err != nil {
		return domain.ArchivedMessage{}, fmt.Errorf("create mail archive temporary directory: %w", err)
	}

	section := &imapv2.FetchItemBodySection{Peek: true}
	set := imapv2.UIDSetNum(imapv2.UID(candidate.uid))
	command := client.Fetch(set, &imapv2.FetchOptions{
		UID:          true,
		InternalDate: true,
		RFC822Size:   true,
		BodySection:  []*imapv2.FetchItemBodySection{section},
	})
	defer command.Close()
	var found bool
	var literalSize int64
	var temporaryPath string
	var digestText string
	keepStaged := false
	defer func() {
		if !keepStaged && temporaryPath != "" {
			_ = os.Remove(temporaryPath)
		}
	}()
	for message := command.Next(); message != nil; message = command.Next() {
		var uid uint32
		for item := message.Next(); item != nil; item = message.Next() {
			switch item := item.(type) {
			case imapclientv2.FetchItemDataUID:
				uid = uint32(item.UID)
			case imapclientv2.FetchItemDataInternalDate:
				if !item.Time.IsZero() {
					archived.InternalDate = item.Time
				}
			case imapclientv2.FetchItemDataRFC822Size:
				archived.RawSize = item.Size
			case imapclientv2.FetchItemDataBodySection:
				if item.Literal == nil {
					continue
				}
				if found {
					_, _ = io.Copy(io.Discard, item.Literal)
					return domain.ArchivedMessage{}, errors.New("fetch archived message returned duplicate literal")
				}
				found = true
				literalSize = item.Literal.Size()
				if messageExceedsArchiveLimit(literalSize, settings.maxMessageBytes) {
					if _, err := io.Copy(io.Discard, item.Literal); err != nil {
						return domain.ArchivedMessage{}, fmt.Errorf("drain oversized MIME: %w", err)
					}
					archived.ContentState = domain.ArchiveContentOversized
					continue
				}
				path, digest, writeErr := writeArchiveLiteral(settings.archiveTempDir, item.Literal, literalSize)
				if writeErr != nil {
					return domain.ArchivedMessage{}, writeErr
				}
				temporaryPath, digestText = path, digest
			}
		}
		if uid != candidate.uid {
			if temporaryPath != "" {
				_ = os.Remove(temporaryPath)
			}
			return domain.ArchivedMessage{}, fmt.Errorf("fetch archived message returned unexpected UID %d", uid)
		}
	}
	if err := command.Close(); err != nil {
		if temporaryPath != "" {
			_ = os.Remove(temporaryPath)
		}
		return domain.ArchivedMessage{}, fmt.Errorf("fetch archived message UID %d: %w", candidate.uid, err)
	}
	if !found {
		return domain.ArchivedMessage{}, fmt.Errorf("fetch archived message UID %d returned no literal", candidate.uid)
	}
	if archived.ContentState == domain.ArchiveContentOversized {
		if temporaryPath != "" {
			_ = os.Remove(temporaryPath)
		}
		archived.RawSize = max(archived.RawSize, literalSize)
		archived.OTP = ExtractOTP(archived.Subject, "", "")
		return archived, nil
	}
	archived.RawMIMEPath = temporaryPath
	archived.RawSize = literalSize
	archived.RawSHA256 = digestText
	archived.ContentState = domain.ArchiveContentAvailable
	file, err := os.Open(temporaryPath)
	if err != nil {
		_ = os.Remove(temporaryPath)
		return domain.ArchivedMessage{}, fmt.Errorf("open staged MIME for parsing: %w", err)
	}
	limits := defaultMIMELimits(int64(settings.maxBodyBytes), int64(settings.maxParsedMessageBytes))
	parsed, parseErr := parseMIMEMessageReader(file, literalSize, limits)
	if _, err := io.Copy(io.Discard, file); err != nil {
		parseErr = &MIMEReadError{err}
	}
	closeErr := file.Close()
	if err := applyParsedArchiveResult(&archived, parsed, parseErr); err != nil {
		_ = os.Remove(temporaryPath)
		return domain.ArchivedMessage{}, err
	}
	if closeErr != nil {
		_ = os.Remove(temporaryPath)
		return domain.ArchivedMessage{}, closeErr
	}
	keepStaged = true
	return archived, nil
}

func applyParsedArchiveResult(archived *domain.ArchivedMessage, parsed parsedMessage, parseErr error) error {
	if parseErr == nil {
		projectParsedArchiveContent(archived, parsed)
		archived.OTP = ExtractOTP(parsed.subject, parsed.textBody, parsed.htmlBody)
		return nil
	}
	if !isRecoverableMIMEError(parseErr) {
		return parseErr
	}
	// Routing and header metadata come from the earlier strict candidate. Only
	// completed decoded text parts may contribute to the degraded projection.
	archived.TextBody, archived.HTMLBody = parsed.textBody, parsed.htmlBody
	archived.Attachments = append([]domain.Attachment(nil), parsed.attachments...)
	archived.BodyTruncated = true
	archived.ParseError, _ = truncateUTF8(parseErr.Error(), 1024)
	subject := archived.Subject
	if strings.Contains(subject, "=?") {
		subject = ""
	}
	archived.OTP = ExtractOTP(subject, parsed.textBody, parsed.htmlBody)
	return nil
}

func projectParsedArchiveContent(archived *domain.ArchivedMessage, parsed parsedMessage) {
	archived.MessageID = parsed.messageID
	archived.HeaderDate = parsed.headerDate
	archived.From = parsed.from
	archived.To = parsed.to
	archived.CC = parsed.cc
	archived.Subject = parsed.subject
	archived.TextBody = parsed.textBody
	archived.HTMLBody = parsed.htmlBody
	archived.Attachments = append([]domain.Attachment(nil), parsed.attachments...)
	archived.BodyTruncated = parsed.bodyTruncated
}

func messageExceedsArchiveLimit(size int64, limit int) bool {
	return size > int64(limit)
}

func writeArchiveLiteral(directory string, literal imapv2.LiteralReader, expected int64) (string, string, error) {
	file, err := os.CreateTemp(directory, "sync-*.eml.tmp")
	if err != nil {
		return "", "", fmt.Errorf("create staged MIME: %w", err)
	}
	path := file.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(path)
		}
	}()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return "", "", fmt.Errorf("protect staged MIME: %w", err)
	}
	digest := sha256.New()
	written, err := io.Copy(io.MultiWriter(file, digest), literal)
	if err == nil && written != expected {
		err = fmt.Errorf("MIME literal size changed: wrote %d of %d bytes", written, expected)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", "", fmt.Errorf("write staged MIME: %w", err)
	}
	keep = true
	return path, hex.EncodeToString(digest.Sum(nil)), nil
}

func uniqueHeaderFields(fields []string) []string {
	seen := make(map[string]struct{}, len(fields))
	result := make([]string, 0, len(fields))
	for _, field := range fields {
		key := strings.ToLower(strings.TrimSpace(field))
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, field)
	}
	return result
}
