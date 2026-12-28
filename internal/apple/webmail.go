package apple

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"net/mail"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var ErrWebMailAuthentication = errors.New("web mail authentication required")

type WebMailResult struct {
	UIDValidity    uint32
	Messages       []WebMailMessage
	HasMore        bool
	NextCursor     *WebMailCursor
	NextState      *WebMailSyncState
	DeliveryEmails []string
	// AfterPublish advances the read position only after durable mail publication.
	AfterPublish func(context.Context) error
}

// WebMailBrokenUID tracks bounded retry state with cooldown for an isolated
// corrupt/missing message so it never blocks sibling mail and is never permanently lost.
type WebMailBrokenUID struct {
	Attempts      int   `json:"attempts"`
	NextRetryUnix int64 `json:"next_retry_unix,omitempty"`
}

// WebMailSyncState caches verified per-thread modseq stamps and whole-account
// dispatched UIDs for a specific INBOX UIDValidity generation.
type WebMailSyncState struct {
	InboxID        string                      `json:"inbox_id,omitempty"`
	UIDValidity    uint32                      `json:"uid_validity,omitempty"`
	ThreadStamps   map[string]string           `json:"thread_stamps,omitempty"`
	DispatchedUIDs []uint32                    `json:"dispatched_uids,omitempty"`
	BrokenMessages map[uint32]WebMailBrokenUID `json:"broken_messages,omitempty"`
}

type WebMailReadOptions struct {
	AliasAddress string
	// KnownUIDs / KnownUIDsByValidity hold UIDs already durably delivered to the
	// current read target (for AliasAddress != "", that specific alias; for
	// AliasAddress == "", whole-account dispatched UIDs).
	KnownUIDs                  map[uint32]struct{}
	KnownUIDsByValidity        map[uint32]map[uint32]struct{}
	MaxDispatchedUIDByValidity map[uint32]uint32
	HeadOnly                   bool
	// Concurrency > 0 sets thread/get parallelism; < 0 forces sequential (1);
	// 0 defaults to 4 on real HTTP transports and 1 on custom test RoundTrippers.
	Concurrency int
	Now         func() time.Time
}

// One encrypted session retains one read position, never an unbounded alias map.
// Switching recipients starts at the head so positions cannot skip other mail.
type WebMailCursor struct {
	Scope           string   `json:"scope"`
	UIDValidity     uint32   `json:"uid_validity"`
	SearchLimit     int      `json:"search_limit"`
	ThreadID        string   `json:"thread_id"`
	ThreadStamp     string   `json:"thread_stamp,omitempty"`
	BeforeUID       uint32   `json:"before_uid,omitempty"`
	WindowExhausted bool     `json:"window_exhausted,omitempty"`
	SeenThreads     []string `json:"seen_threads,omitempty"`
}

var ErrWebMailWindowLimit = errors.New("web mail history exceeds the bounded search window")

const (
	webMailSearchWindowLimit  = 1024
	webMailMaxCachedThreads   = 256
	webMailMaxDispatchedUIDs  = 4096
	webMailMaxBrokenUIDs      = 128
	webMailBrokenRetryCeiling = 3
	webMailBrokenCooldown     = 5 * time.Minute
	webMailDefaultConc        = 4
)

type WebMailMessage struct {
	UID                            uint32
	LongHeader, TextBody, HTMLBody string
	ReceivedAt                     time.Time
	BodyTruncated                  bool
}

const webMailMaxBody = 512 << 10

func (c *Client) ReadAliasMail(ctx context.Context, session Session, aliasAddress string) (WebMailResult, Session, error) {
	alias, err := mail.ParseAddress(strings.TrimSpace(aliasAddress))
	if err != nil || !strings.EqualFold(alias.Address, strings.TrimSpace(aliasAddress)) {
		return WebMailResult{}, session, fmt.Errorf("invalid alias address")
	}
	return c.ReadMailboxMailWithOptions(ctx, session, WebMailReadOptions{AliasAddress: alias.Address})
}

// ReadSharedReceiverMail reads the bounded INBOX view before any alias routing.
func (c *Client) ReadSharedReceiverMail(ctx context.Context, session Session) (WebMailResult, Session, error) {
	return c.ReadMailboxMailWithOptions(ctx, session, WebMailReadOptions{})
}

// ReadMailboxMailWithOptions reads INBOX messages with verified UIDValidity,
// head-first incremental scanning, and bounded thread concurrency.
func (c *Client) ReadMailboxMailWithOptions(ctx context.Context, session Session, opts WebMailReadOptions) (WebMailResult, Session, error) {
	if strings.TrimSpace(opts.AliasAddress) != "" {
		alias, err := mail.ParseAddress(strings.TrimSpace(opts.AliasAddress))
		if err != nil || !strings.EqualFold(alias.Address, strings.TrimSpace(opts.AliasAddress)) {
			return WebMailResult{}, session, fmt.Errorf("invalid alias address")
		}
		opts.AliasAddress = alias.Address
	}
	return c.readMailboxMail(ctx, session, opts)
}

func (c *Client) effectiveWebMailConcurrency(requested int) int {
	if requested < 0 {
		return 1
	}
	if requested > 0 {
		return min(requested, 8)
	}
	if c != nil && !c.customTransport {
		return webMailDefaultConc
	}
	return 1
}

type webMailSearchThread struct {
	ThreadID string          `json:"threadId"`
	Modseq   json.RawMessage `json:"modseq"`
	Count    int             `json:"count"`
}

type webMailThreadDetail struct {
	MessageMetadataList []webMailMessageMeta `json:"messageMetadataList"`
}

type webMailMessageMeta struct {
	UID     json.RawMessage `json:"uid"`
	Folder  string          `json:"folder"`
	Subject string          `json:"subject"`
	Date    json.RawMessage `json:"date"`
	From    json.RawMessage `json:"from"`
	To      json.RawMessage `json:"to"`
	CC      json.RawMessage `json:"cc"`
	BCC     json.RawMessage `json:"bcc"`
	Parts   []struct {
		PartID      string `json:"partId"`
		ContentType string `json:"contentType"`
		IsAttach    bool   `json:"isAttach"`
		FileName    string `json:"fileName"`
	} `json:"parts"`
}

func webMailThreadStamp(modseq json.RawMessage, count int) string {
	raw := strings.Trim(strings.TrimSpace(string(modseq)), `"`)
	if raw == "" || raw == "null" || raw == "0" {
		return ""
	}
	return raw + ":" + strconv.Itoa(count)
}

// isIsolatableSingleMessageError returns true ONLY for whitelisted per-message
// corrupt/missing entity codes on HTTP 200 responses. Transient or generic server
// business errors (e.g. SERVER_INTERNAL_ERROR) return false so they propagate normally.
func isIsolatableSingleMessageError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrWebMailAuthentication) || IsRateLimited(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var opErr *Error
	if !errors.As(err, &opErr) {
		return false
	}
	if opErr.StatusCode < 200 || opErr.StatusCode >= 300 || opErr.Err != nil || opErr.Retryable {
		return false
	}
	switch strings.ToUpper(strings.TrimSpace(opErr.ServiceCode)) {
	case "CORRUPT_MESSAGE_ENTITY", "PART_DECODE_FAILED", "MESSAGE_NOT_FOUND", "ENTITY_NOT_FOUND", "UID_NOT_FOUND", "INVALID_MESSAGE", "MIME_PARSE_ERROR":
		return true
	default:
		return false
	}
}

func (c *Client) recoverWebMailSession(ctx context.Context, checkpoint, current Session, cause error) (*operation, Session, string, error) {
	if !errors.Is(cause, ErrWebMailAuthentication) || current.SessionToken == "" || IsRateLimited(cause) || errors.Is(cause, ErrTermsRequired) {
		return nil, current, "", cause
	}
	// Mirror Validate's single-shot SessionToken exchange before declaring webmail auth expired.
	// Preserve non-auth recovery errors (rate-limit, network, terms) instead of swallowing them
	// into ErrWebMailAuthentication.
	recoverySession := checkpoint
	recoverySession.Region = current.Region
	recoverySession.CountryCode = current.CountryCode
	recoverySession.Account = current.Account
	recOp, recErr := c.newOperationForContext(ctx, &recoverySession)
	if recErr != nil {
		return nil, current, "", recErr
	}
	acct, loginErr := recOp.accountLogin(ctx)
	if loginErr != nil {
		if !errors.Is(loginErr, ErrAuthentication) && !errors.Is(loginErr, ErrInvalidSession) && !errors.Is(loginErr, ErrWebMailAuthentication) {
			return nil, current, "", loginErr
		}
		return nil, current, "", cause
	}
	if string(acct.DSInfo.DSID) == "" || (checkpoint.DSID != "" && string(acct.DSInfo.DSID) != checkpoint.DSID) {
		return nil, current, "", cause
	}
	recoverySession.applyAccount(acct)
	if requiresTwoFactor(recoverySession) {
		return nil, current, "", cause
	}
	recOp.persist(&recoverySession)
	recoverySession.ValidatedAt = time.Now().UTC()
	refreshedBase, baseErr := webMailBase(recoverySession)
	if baseErr != nil {
		return nil, current, "", baseErr
	}
	return recOp, recoverySession, refreshedBase, nil
}

func queryWebMailInbox(ctx context.Context, op *operation, base, clientID, dsid string) (string, uint32, error) {
	var folders struct {
		DomainObjects []struct {
			Identifier  string          `json:"identifier"`
			Name        string          `json:"name"`
			UIDValidity json.RawMessage `json:"uidValidity"`
		} `json:"domainObjects"`
	}
	body := map[string]any{
		"domain":        "mailbox",
		"includeLabels": true,
		"predicate":     map[string]any{"type": "eq", "expression": map[string]any{"type": "property", "property": "isMboxDeleted"}, "value": false},
		"properties":    []string{"identifier", "name", "uidValidity"},
	}
	var build, mastering string
	if op != nil && op.owner != nil {
		build = op.owner.clientBuildNumber
		mastering = op.owner.clientMasteringNumber
	}
	if err := webMailJSON(ctx, op, webMailEndpointWithBuild(base, "/mailws2/v1/geqs/query", clientID, dsid, build, mastering), body, &folders); err != nil {
		return "", 0, err
	}
	for _, f := range folders.DomainObjects {
		if f.Name == "INBOX" {
			id := f.Identifier
			uv := rawUint32(f.UIDValidity)
			if id == "" || uv == 0 {
				return "", 0, operationError("locate web mail inbox", ErrInvalidResponse, 0, nil)
			}
			return id, uv, nil
		}
	}
	return "", 0, operationError("locate web mail inbox", ErrInvalidResponse, 0, nil)
}

func (c *Client) readMailboxMail(ctx context.Context, session Session, opts WebMailReadOptions) (WebMailResult, Session, error) {
	var result WebMailResult
	aliasAddress := opts.AliasAddress
	checkpoint := session
	if session.DSID == "" || len(session.Cookies) == 0 {
		return result, checkpoint, operationError("read web mail", ErrWebMailAuthentication, 0, nil)
	}
	op, err := c.newOperationForContext(ctx, &session)
	if err != nil {
		return result, checkpoint, err
	}
	base, err := webMailBase(session)
	if err != nil {
		return result, checkpoint, err
	}
	clientID, dsid := session.ClientID, session.DSID
	endpoint := func(path string) string {
		return webMailEndpointWithBuild(base, path, clientID, dsid, c.clientBuildNumber, c.clientMasteringNumber)
	}
	conc := c.effectiveWebMailConcurrency(opts.Concurrency)

	var inbox struct {
		id          string
		uidValidity uint32
	}
	var search struct {
		ThreadList []webMailSearchThread `json:"threadList"`
	}
	doSearch := func(limit int) error {
		return webMailJSON(ctx, op, endpoint("/mailws2/v1/thread/search"), map[string]any{
			"responseType":        "THREAD_DIGEST",
			"includeFolderStatus": false,
			"maxResults":          limit,
			"sessionHeaders":      map[string]any{"folder": "INBOX", "modseq": nil, "threadmodseq": nil, "condstore": 1, "qresync": 1, "threadmode": 1},
		}, &search)
	}

	// Always verify live UIDValidity via geqs/query so mailbox recreation is never
	// conflated with an old generation. When concurrency > 1 and searchLimit is
	// known to be 20, overlap geqs/query and thread/search in parallel to save 1 RTT.
	canOverlapHeadSearch := conc > 1 && !c.customTransport &&
		(opts.HeadOnly || session.WebMailCursor == nil || session.WebMailCursor.WindowExhausted || session.WebMailCursor.SearchLimit == 20)
	searchPreloaded := false

	if canOverlapHeadSearch {
		var wg sync.WaitGroup
		var inboxErr, searchErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			inbox.id, inbox.uidValidity, inboxErr = queryWebMailInbox(ctx, op, base, clientID, dsid)
		}()
		go func() {
			defer wg.Done()
			searchErr = doSearch(20)
		}()
		wg.Wait()
		if inboxErr != nil {
			if recOp, recSess, recBase, recErr := c.recoverWebMailSession(ctx, checkpoint, session, inboxErr); recOp != nil && recErr == nil {
				op, session, base = recOp, recSess, recBase
				clientID, dsid = session.ClientID, session.DSID
				inbox.id, inbox.uidValidity, err = queryWebMailInbox(ctx, op, base, clientID, dsid)
				search.ThreadList = nil
				searchPreloaded = false
			} else {
				err = recErr
			}
			if err != nil {
				return result, checkpoint, err
			}
		} else if searchErr != nil {
			if recOp, recSess, recBase, recErr := c.recoverWebMailSession(ctx, checkpoint, session, searchErr); recOp != nil && recErr == nil {
				op, session, base = recOp, recSess, recBase
				clientID, dsid = session.ClientID, session.DSID
				if inbox.id, inbox.uidValidity, err = queryWebMailInbox(ctx, op, base, clientID, dsid); err != nil {
					return result, checkpoint, err
				}
				search.ThreadList = nil
				searchPreloaded = false
			} else {
				return WebMailResult{}, checkpoint, recErr
			}
		} else {
			searchPreloaded = true
		}
	} else {
		inbox.id, inbox.uidValidity, err = queryWebMailInbox(ctx, op, base, clientID, dsid)
		if err != nil {
			if recOp, recSess, recBase, recErr := c.recoverWebMailSession(ctx, checkpoint, session, err); recOp != nil && recErr == nil {
				op, session, base = recOp, recSess, recBase
				clientID, dsid = session.ClientID, session.DSID
				inbox.id, inbox.uidValidity, err = queryWebMailInbox(ctx, op, base, clientID, dsid)
			} else {
				err = recErr
			}
			if err != nil {
				return result, checkpoint, err
			}
		}
	}

	result.UIDValidity = inbox.uidValidity
	scope := dsid + "\x00" + inbox.id + "\x00" + strings.ToLower(aliasAddress)
	cursor := session.WebMailCursor
	if opts.HeadOnly {
		cursor = nil
	}
	if cursor != nil && (cursor.Scope != scope || cursor.UIDValidity != inbox.uidValidity || cursor.SearchLimit < 20 || cursor.SearchLimit > webMailSearchWindowLimit || len(cursor.ThreadID) > 1024) {
		cursor = nil
	}
	if cursor != nil && cursor.WindowExhausted {
		cursor = nil
	}
	searchLimit := 20
	if cursor != nil {
		searchLimit = cursor.SearchLimit
	}

	if !searchPreloaded || searchLimit != 20 {
		search.ThreadList = nil
		if err = doSearch(searchLimit); err != nil {
			return WebMailResult{}, checkpoint, err
		}
	}
	if len(search.ThreadList) > searchLimit {
		return WebMailResult{}, checkpoint, fmt.Errorf("web mail thread limit exceeded")
	}
	if search.ThreadList == nil {
		return WebMailResult{}, checkpoint, operationError("search web mail", ErrInvalidResponse, 0, nil)
	}

	// State is strictly scoped to the verified live inbox.uidValidity!
	// If UIDValidity changed upstream, all prior stamps, dispatched UIDs, and broken states are discarded.
	nowTime := time.Now().UTC()
	if opts.Now != nil {
		nowTime = opts.Now().UTC()
	}
	nowUnix := nowTime.Unix()
	var prevStamps map[string]string
	var prevDispatched []uint32
	brokenMessages := make(map[uint32]WebMailBrokenUID)
	if session.WebMailState != nil && session.WebMailState.UIDValidity == inbox.uidValidity {
		prevStamps = session.WebMailState.ThreadStamps
		prevDispatched = session.WebMailState.DispatchedUIDs
		for k, v := range session.WebMailState.BrokenMessages {
			if len(brokenMessages) < webMailMaxBrokenUIDs {
				brokenMessages[k] = v
			}
		}
	}
	windowIndex := make(map[string]int, len(search.ThreadList))
	for idx, t := range search.ThreadList {
		if t.ThreadID != "" {
			if _, exists := windowIndex[t.ThreadID]; !exists {
				windowIndex[t.ThreadID] = idx
			}
		}
	}
	nextStamps := make(map[string]string, min(len(prevStamps)+len(search.ThreadList), webMailMaxCachedThreads))
	for _, t := range search.ThreadList {
		if len(nextStamps) >= webMailMaxCachedThreads {
			break
		}
		if t.ThreadID != "" && prevStamps[t.ThreadID] != "" {
			nextStamps[t.ThreadID] = prevStamps[t.ThreadID]
		}
	}
	for k, v := range prevStamps {
		if len(nextStamps) >= webMailMaxCachedThreads {
			break
		}
		if k != "" && v != "" && nextStamps[k] == "" {
			nextStamps[k] = v
		}
	}
	recordThreadStamp := func(threadID, stamp string) {
		if threadID == "" || stamp == "" || webMailMaxCachedThreads <= 0 {
			return
		}
		if _, exists := nextStamps[threadID]; exists {
			nextStamps[threadID] = stamp
			return
		}
		if len(nextStamps) >= webMailMaxCachedThreads {
			evictKey := ""
			for k := range nextStamps {
				if _, inWindow := windowIndex[k]; !inWindow {
					evictKey = k
					break
				}
			}
			if evictKey == "" {
				inIdx, incomingInWindow := windowIndex[threadID]
				if !incomingInWindow {
					return
				}
				tailIdx := -1
				for k := range nextStamps {
					if idx := windowIndex[k]; idx > tailIdx {
						tailIdx = idx
						evictKey = k
					}
				}
				if evictKey == "" || tailIdx <= inIdx {
					return
				}
			}
			delete(nextStamps, evictKey)
		}
		nextStamps[threadID] = stamp
	}

	// Build knownUIDs for this verified generation:
	// - Single-alias reads (aliasAddress != ""): only UIDs already linked to this alias.
	// - Whole-account reads (aliasAddress == ""): only UIDs <= whole-account IMAP LastUID
	//   or UIDs previously dispatched by whole-account WebMailState.DispatchedUIDs.
	knownUIDs := make(map[uint32]struct{}, len(opts.KnownUIDs)+len(prevDispatched))
	for uid := range opts.KnownUIDs {
		knownUIDs[uid] = struct{}{}
	}
	if byVal := opts.KnownUIDsByValidity[inbox.uidValidity]; len(byVal) > 0 {
		for uid := range byVal {
			knownUIDs[uid] = struct{}{}
		}
	}
	var maxDispatchedUID uint32
	if aliasAddress == "" {
		maxDispatchedUID = opts.MaxDispatchedUIDByValidity[inbox.uidValidity]
		for _, uid := range prevDispatched {
			knownUIDs[uid] = struct{}{}
		}
	}
	nextDispatchedMap := make(map[uint32]struct{}, len(prevDispatched)+32)
	for _, uid := range prevDispatched {
		nextDispatchedMap[uid] = struct{}{}
	}

	start := 0
	var seenSet map[string]bool
	if cursor != nil {
		found := false
		for i, thread := range search.ThreadList {
			if thread.ThreadID == cursor.ThreadID {
				start, found = i, true
				if cursor.BeforeUID == 0 {
					start++
				}
				break
			}
		}
		if !found {
			cursor = nil
		} else if len(cursor.SeenThreads) > 0 {
			seenSet = make(map[string]bool, len(cursor.SeenThreads))
			for _, id := range cursor.SeenThreads {
				seenSet[id] = true
			}
		}
	}

	// Always prioritize newly arrived / modified head threads in [0..start)
	// before continuing pagination from [start..).
	type candidateThread struct {
		thread     webMailSearchThread
		stamp      string
		isHeadBump bool
	}
	candidates := make([]candidateThread, 0, len(search.ThreadList))
	if cursor != nil && start > 0 {
		for i := 0; i < start; i++ {
			t := search.ThreadList[i]
			st := webMailThreadStamp(t.Modseq, t.Count)
			if st != "" && prevStamps[t.ThreadID] == st {
				recordThreadStamp(t.ThreadID, st)
				continue
			}
			if seenSet != nil && seenSet[t.ThreadID] {
				oldStamp := prevStamps[t.ThreadID]
				if st == "" || oldStamp == "" || oldStamp == st {
					continue
				}
			}
			candidates = append(candidates, candidateThread{thread: t, stamp: st, isHeadBump: true})
		}
	}
	for i := start; i < len(search.ThreadList); i++ {
		t := search.ThreadList[i]
		st := webMailThreadStamp(t.Modseq, t.Count)
		partialResume := cursor != nil && cursor.ThreadID == t.ThreadID && cursor.BeforeUID != 0
		if !partialResume && st != "" && prevStamps[t.ThreadID] == st {
			recordThreadStamp(t.ThreadID, st)
			continue
		}
		candidates = append(candidates, candidateThread{thread: t, stamp: st})
	}

	seenThreadHistory := make([]string, 0, min(len(search.ThreadList)+16, webMailSearchWindowLimit))
	seenThreadDedup := make(map[string]bool, len(search.ThreadList)+16)
	recordSeenThread := func(id string) {
		if id != "" && !seenThreadDedup[id] && len(seenThreadHistory) < webMailSearchWindowLimit {
			seenThreadDedup[id] = true
			seenThreadHistory = append(seenThreadHistory, id)
		}
	}
	if cursor != nil {
		for _, id := range cursor.SeenThreads {
			recordSeenThread(id)
		}
	}
	// Only preserve threads before start in seenThreadHistory if they were ALREADY
	// verified complete (either in cursor.SeenThreads or matching prevStamps), never
	// unconditionally — otherwise an incomplete head thread would be skipped on page 2.
	for i := 0; i < start && i < len(search.ThreadList); i++ {
		t := search.ThreadList[i]
		st := webMailThreadStamp(t.Modseq, t.Count)
		if st != "" && prevStamps[t.ThreadID] == st {
			recordSeenThread(t.ThreadID)
		}
	}

	lastThread := ""
	lastStamp := ""
	if cursor != nil && cursor.BeforeUID == 0 {
		lastThread = cursor.ThreadID
		lastStamp = cursor.ThreadStamp
	} else if len(search.ThreadList) > 0 && len(candidates) == 0 {
		last := search.ThreadList[len(search.ThreadList)-1]
		lastThread = last.ThreadID
		lastStamp = webMailThreadStamp(last.Modseq, last.Count)
		for _, t := range search.ThreadList {
			recordSeenThread(t.ThreadID)
		}
	}

	continueAt := func(thread, stamp string, before uint32) {
		if opts.HeadOnly {
			return
		}
		result.HasMore = true
		seenCopy := append([]string(nil), seenThreadHistory...)
		result.NextCursor = &WebMailCursor{
			Scope:       scope,
			UIDValidity: inbox.uidValidity,
			SearchLimit: searchLimit,
			ThreadID:    thread,
			ThreadStamp: stamp,
			BeforeUID:   before,
			SeenThreads: seenCopy,
		}
	}

	batchCount := min(len(candidates), 20)
	for i := 0; i < batchCount; i++ {
		if candidates[i].thread.ThreadID == "" || len(candidates[i].thread.ThreadID) > 1024 {
			return WebMailResult{}, checkpoint, operationError("read web mail thread", ErrInvalidResponse, 0, nil)
		}
	}

	batchConc := min(conc, batchCount)
	fetchedDetails := make([]webMailThreadDetail, batchCount)
	fetchThreadOne := func(tCtx context.Context, threadID string) (webMailThreadDetail, error) {
		var detail webMailThreadDetail
		err := webMailJSON(tCtx, op, endpoint("/mailws2/v1/thread/get"), map[string]any{
			"threadId":       threadID,
			"sessionHeaders": map[string]any{"folder": "INBOX", "modseq": nil, "threadmodseq": nil, "condstore": 1, "qresync": 1, "threadmode": 1},
		}, &detail)
		if err != nil {
			return detail, err
		}
		if detail.MessageMetadataList == nil {
			return detail, fmt.Errorf("web mail message limit exceeded")
		}
		return detail, nil
	}

	if batchConc > 1 && batchCount > 1 {
		fetchCtx, cancelFetch := context.WithCancel(ctx)
		var wg sync.WaitGroup
		sem := make(chan struct{}, batchConc)
		var firstErr error
		var errMu sync.Mutex
		for idx := 0; idx < batchCount; idx++ {
			idx := idx
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-fetchCtx.Done():
					return
				}
				defer func() { <-sem }()
				if fetchCtx.Err() != nil {
					return
				}
				detail, tErr := fetchThreadOne(fetchCtx, candidates[idx].thread.ThreadID)
				if tErr != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = tErr
						cancelFetch()
					}
					errMu.Unlock()
					return
				}
				fetchedDetails[idx] = detail
			}()
		}
		wg.Wait()
		cancelFetch()
		if firstErr != nil {
			if ctx.Err() != nil {
				return WebMailResult{}, checkpoint, ctx.Err()
			}
			return WebMailResult{}, checkpoint, firstErr
		}
	}

	seenUIDs := make(map[uint32]bool)
	bodyBytes := 0
	tolerant := opts.HeadOnly || len(knownUIDs) > 0 || opts.KnownUIDsByValidity != nil || opts.MaxDispatchedUIDByValidity != nil

readThreads:
	for idx := 0; idx < len(candidates); idx++ {
		cand := candidates[idx]
		t := cand.thread
		if idx >= 20 || len(result.Messages) >= 32 || bodyBytes >= webMailMaxBody {
			if lastThread == "" && idx > 0 {
				lastThread = candidates[idx-1].thread.ThreadID
				lastStamp = candidates[idx-1].stamp
			}
			if lastThread != "" {
				continueAt(lastThread, lastStamp, 0)
			}
			break
		}
		var thread webMailThreadDetail
		if batchConc > 1 && batchCount > 1 {
			thread = fetchedDetails[idx]
		} else {
			thread, err = fetchThreadOne(ctx, t.ThreadID)
			if err != nil {
				return WebMailResult{}, checkpoint, err
			}
		}

		sort.SliceStable(thread.MessageMetadataList, func(i, j int) bool {
			return rawUint32(thread.MessageMetadataList[i].UID) > rawUint32(thread.MessageMetadataList[j].UID)
		})

		var lastUID uint32
		threadComplete := true
		applyBeforeUID := cursor != nil && cursor.ThreadID == t.ThreadID && cursor.BeforeUID != 0 &&
			(cand.stamp == "" || cursor.ThreadStamp == "" || cand.stamp == cursor.ThreadStamp)

		for _, m := range thread.MessageMetadataList {
			uid := rawUint32(m.UID)
			if applyBeforeUID && uid >= cursor.BeforeUID {
				continue
			}
			folder := m.Folder
			if _, suffix, ok := strings.Cut(folder, ":"); ok {
				folder = suffix
			}
			// Conversations may span Sent/Junk. Their UIDs do not identify INBOX messages.
			if folder != "" && folder != "INBOX" {
				continue
			}
			if uid == 0 {
				if tolerant {
					threadComplete = false
					continue
				}
				return WebMailResult{}, checkpoint, fmt.Errorf("web mail message missing uid")
			}
			if seenUIDs[uid] {
				continue
			}
			if (maxDispatchedUID > 0 && uid <= maxDispatchedUID) || hasUID(knownUIDs, uid) {
				seenUIDs[uid] = true
				lastUID = uid
				continue
			}
			if tolerant {
				if bm, exists := brokenMessages[uid]; exists && bm.Attempts >= webMailBrokenRetryCeiling && bm.NextRetryUnix > nowUnix {
					// Still inside cooldown window: temporarily skip so sibling messages are not blocked,
					// but NEVER mark the thread complete so cooldown expiry can re-probe this UID!
					threadComplete = false
					seenUIDs[uid] = true
					lastUID = uid
					continue
				}
			}
			if aliasAddress != "" && !webMailRecipientMatch(aliasAddress, m.To, m.CC, m.BCC) {
				continue
			}
			if len(result.Messages) >= 32 || bodyBytes >= webMailMaxBody {
				threadComplete = false
				continueAt(t.ThreadID, cand.stamp, lastUID)
				break readThreads
			}
			seenUIDs[uid] = true
			parts := make([]string, 0, 8)
			types := make([]string, 0, 8)
			omitted := false
			partValid := true
			for _, p := range m.Parts {
				if p.IsAttach || p.FileName != "" {
					omitted = true
					continue
				}
				kind, _, typeErr := mime.ParseMediaType(p.ContentType)
				if typeErr == nil && (kind == "text/plain" || kind == "text/html") {
					if p.PartID == "" {
						if tolerant {
							omitted = true
							continue
						}
						partValid = false
						break
					}
					if len(parts) == 8 {
						omitted = true
						continue
					}
					parts = append(parts, p.PartID)
					types = append(types, kind)
				} else {
					omitted = true
				}
			}
			if !partValid {
				return WebMailResult{}, checkpoint, fmt.Errorf("web mail part limit exceeded")
			}

			msg := WebMailMessage{UID: uid, ReceivedAt: rawTime(m.Date), BodyTruncated: omitted}
			// Fetch one text part at a time: GUIDs and response ordering are opaque.
			requests := parts
			if len(requests) == 0 {
				requests = []string{""}
			}
			msgFailed := false
			for i, partID := range requests {
				requested := []string{}
				if partID != "" {
					requested = []string{partID}
				}
				var detail struct {
					LongHeader string `json:"longHeader"`
					Parts      []struct {
						Content string `json:"content"`
					} `json:"parts"`
				}
				msgErr := webMailJSON(ctx, op, endpoint("/mailws2/v1/message/get"), map[string]any{
					"uid":            strconv.FormatUint(uint64(uid), 10),
					"parts":          requested,
					"dontMarkAsRead": true,
					"sessionHeaders": map[string]any{"folder": "INBOX", "modseq": nil, "threadmodseq": nil, "condstore": 1, "qresync": 1, "threadmode": 1},
				}, &detail)
				invalidShape := msgErr == nil && (detail.LongHeader == "" || len(detail.LongHeader) > 128<<10 || len(detail.Parts) != len(requested) || (msg.LongHeader != "" && detail.LongHeader != msg.LongHeader))

				// Never archive a truncated bodyless message on transient network/5xx/generic errors.
				// Only isolate whitelisted deterministic corrupt/missing message responses, and enter
				// a bounded cooldown after 3 attempts while keeping threadComplete=false so recovery
				// can always re-probe and fetch the full OTP body later.
				if tolerant && ctx.Err() == nil && (invalidShape || isIsolatableSingleMessageError(msgErr)) {
					bm := brokenMessages[uid]
					if len(brokenMessages) >= webMailMaxBrokenUIDs && bm.Attempts == 0 {
						for k := range brokenMessages {
							delete(brokenMessages, k)
							break
						}
					}
					bm.Attempts++
					if bm.Attempts >= webMailBrokenRetryCeiling {
						bm.NextRetryUnix = nowTime.Add(webMailBrokenCooldown).Unix()
					} else {
						bm.NextRetryUnix = 0
					}
					brokenMessages[uid] = bm
					msgFailed = true
					threadComplete = false
					break
				}
				if msgErr != nil {
					return WebMailResult{}, checkpoint, msgErr
				}
				if invalidShape {
					return WebMailResult{}, checkpoint, operationError("decode web mail message", ErrInvalidResponse, 0, nil)
				}
				msg.LongHeader = detail.LongHeader
				for _, p := range detail.Parts {
					remaining := min(webMailMaxBody-bodyBytes, (64<<10)-len(msg.TextBody)-len(msg.HTMLBody))
					if len(p.Content) > remaining {
						for remaining > 0 && !utf8.RuneStart(p.Content[remaining]) {
							remaining--
						}
						p.Content = p.Content[:remaining]
						msg.BodyTruncated = true
					}
					bodyBytes += len(p.Content)
					if i < len(types) && types[i] == "text/html" {
						msg.HTMLBody += p.Content
					} else {
						msg.TextBody += p.Content
					}
				}
			}
			if msgFailed {
				continue
			}
			delete(brokenMessages, uid)
			result.Messages = append(result.Messages, msg)
			if aliasAddress == "" && (maxDispatchedUID == 0 || uid > maxDispatchedUID) {
				nextDispatchedMap[uid] = struct{}{}
			}
			lastUID = uid
		}
		if threadComplete {
			recordSeenThread(t.ThreadID)
		}
		if !cand.isHeadBump {
			lastThread = t.ThreadID
			lastStamp = cand.stamp
		}
		// ONLY whole-account reads (aliasAddress == "") may advance global ThreadStamps!
		// Single-alias reads never stamp a thread globally, preventing multi-recipient
		// CC/BCC messages from skipping unlinked sibling aliases.
		if aliasAddress == "" && threadComplete && cand.stamp != "" {
			recordThreadStamp(t.ThreadID, cand.stamp)
		}
	}

	if !opts.HeadOnly && !result.HasMore && len(search.ThreadList) == searchLimit && searchLimit < webMailSearchWindowLimit {
		if lastThread == "" && len(search.ThreadList) > 0 {
			last := search.ThreadList[len(search.ThreadList)-1]
			lastThread = last.ThreadID
			lastStamp = webMailThreadStamp(last.Modseq, last.Count)
		}
		continueAt(lastThread, lastStamp, 0)
		if result.NextCursor != nil {
			result.NextCursor.SearchLimit = min(searchLimit*2, webMailSearchWindowLimit)
		}
	}

	dispatchedSlice := make([]uint32, 0, len(nextDispatchedMap))
	for uid := range nextDispatchedMap {
		if maxDispatchedUID == 0 || uid > maxDispatchedUID {
			dispatchedSlice = append(dispatchedSlice, uid)
		}
	}
	sort.Slice(dispatchedSlice, func(i, j int) bool { return dispatchedSlice[i] > dispatchedSlice[j] })
	if len(dispatchedSlice) > webMailMaxDispatchedUIDs {
		dispatchedSlice = dispatchedSlice[:webMailMaxDispatchedUIDs]
	}

	result.NextState = &WebMailSyncState{
		InboxID:        inbox.id,
		UIDValidity:    inbox.uidValidity,
		ThreadStamps:   maps.Clone(nextStamps),
		DispatchedUIDs: dispatchedSlice,
		BrokenMessages: maps.Clone(brokenMessages),
	}
	op.persist(&session)
	return result, session, nil
}

func hasUID(set map[uint32]struct{}, uid uint32) bool {
	if len(set) == 0 {
		return false
	}
	_, ok := set[uid]
	return ok
}

func webMailBase(s Session) (string, error) {
	for _, raw := range []string{s.MailGatewayURL, strings.Replace(strings.TrimRight(s.MailURL, "/"), "-mailws.", "-mccgateway.", 1), strings.Replace(strings.TrimRight(s.PremiumMailSettingsURL, "/"), "-maildomainws.", "-mccgateway.", 1)} {
		if raw == "" {
			continue
		}
		u, e := url.Parse(raw)
		if e == nil && validICloudServiceURL(u) && (strings.Contains(u.Hostname(), "-mccgateway.") || strings.Contains(u.Hostname(), "-mailws.") || strings.Contains(u.Hostname(), "-maildomainws.")) {
			if !strings.Contains(u.Hostname(), "-mccgateway.") {
				continue
			}
			return strings.TrimRight(u.String(), "/"), nil
		}
	}
	return "", fmt.Errorf("web mail service unavailable")
}
func webMailEndpoint(base, path, clientID, dsid string) string {
	return webMailEndpointWithBuild(base, path, clientID, dsid, "", "")
}

func webMailEndpointWithBuild(base, path, clientID, dsid, build, mastering string) string {
	build = strings.TrimSpace(build)
	if build == "" {
		build = defaultBuild
	}
	mastering = strings.TrimSpace(mastering)
	if mastering == "" {
		mastering = defaultMastering
	}
	u, _ := url.Parse(strings.TrimRight(base, "/") + path)
	q := u.Query()
	q.Set("clientBuildNumber", build)
	q.Set("clientMasteringNumber", mastering)
	q.Set("clientId", clientID)
	q.Set("dsid", dsid)
	if path == "/mailws2/v1/geqs/query" {
		q.Set("clientIntent", "fetchMailboxCountQuery")
	}
	u.RawQuery = q.Encode()
	return u.String()
}
func webMailJSON(ctx context.Context, op *operation, raw string, body, out any) error {
	headers := op.serviceHeadersForURL(raw)
	headers.Set("Sec-Fetch-Site", "same-site")
	headers.Set("Sec-Fetch-Mode", "cors")
	headers.Set("Sec-Fetch-Dest", "empty")
	u, _ := url.Parse(raw)
	operationName := "web mail " + u.Path
	if u.Path == "/mailws2/v1/geqs/query" {
		headers.Set("Content-Type", "text/plain;charset=UTF-8")
	}
	r, e := op.request(ctx, operationName, http.MethodPost, raw, body, headers)
	if e != nil {
		return e
	}
	if r.status < 200 || r.status >= 300 {
		kind := ErrService
		if r.status == 401 || r.status == 403 || r.status == 421 || r.status == 450 {
			kind = ErrWebMailAuthentication
		}
		return r.operationError(operationName, kind, nil)
	}
	var envelope struct {
		ErrorCode     json.RawMessage   `json:"errorCode"`
		ServiceErrors []json.RawMessage `json:"serviceErrors"`
		Success       *bool             `json:"success"`
	}
	if json.Unmarshal(r.body, &envelope) != nil {
		return r.operationError(operationName, ErrInvalidResponse, nil)
	}
	code := strings.Trim(string(envelope.ErrorCode), `"`)
	if (code != "" && code != "null" && code != "0") || len(envelope.ServiceErrors) > 0 || (envelope.Success != nil && !*envelope.Success) {
		return r.operationError(operationName, ErrService, nil)
	}
	if e = json.Unmarshal(r.body, out); e != nil {
		return r.operationError(operationName, ErrInvalidResponse, nil)
	}
	return nil
}
func webMailRecipientMatch(want string, values ...json.RawMessage) bool {
	for _, raw := range values {
		var v any
		if json.Unmarshal(raw, &v) != nil {
			continue
		}
		var walk func(any) bool
		walk = func(x any) bool {
			switch z := x.(type) {
			case string:
				a, e := mail.ParseAddress(z)
				return e == nil && strings.EqualFold(a.Address, want)
			case []any:
				for _, i := range z {
					if walk(i) {
						return true
					}
				}
			case map[string]any:
				if email, ok := z["email"].(string); ok {
					return walk(email)
				}
			}
			return false
		}
		if walk(v) {
			return true
		}
	}
	return false
}
func rawUint32(r json.RawMessage) uint32 {
	var n uint64
	if json.Unmarshal(r, &n) == nil && n > 0 && n <= ^uint64(0)>>32 {
		return uint32(n)
	}
	var s string
	if json.Unmarshal(r, &s) == nil {
		x, err := strconv.ParseUint(s, 10, 32)
		if err == nil && x > 0 {
			return uint32(x)
		}
	}
	return 0
}
func rawTime(r json.RawMessage) time.Time {
	var n int64
	var text string
	if json.Unmarshal(r, &text) == nil {
		if parsed, err := time.Parse(time.RFC3339Nano, text); err == nil {
			return parsed.UTC()
		}
		if parsed, err := mail.ParseDate(text); err == nil {
			return parsed.UTC()
		}
		if parsed, err := strconv.ParseInt(text, 10, 64); err == nil {
			n = parsed
		}
	}
	if n != 0 || json.Unmarshal(r, &n) == nil {
		if n > 1e12 {
			return time.UnixMilli(n).UTC()
		}
		if n > 1e9 {
			return time.Unix(n, 0).UTC()
		}
	}
	return time.Time{}
}
