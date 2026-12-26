package mail

import (
	"container/heap"
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"icloud-api/internal/domain"
)

const (
	demandAliasUIDWindow  = 4096
	maxJunkMailboxEntries = 4096
)

type junkCacheKey struct {
	accountID     int64
	host          string
	username      string
	targetAliasID int64
}

type junkCacheEntry struct {
	mailboxName string
	uidValidity uint32
	lastUID     uint32
	updatedAt   time.Time
}

type junkCacheItem struct {
	key       junkCacheKey
	entry     junkCacheEntry
	heapIndex int
}

type junkCacheMinHeap []*junkCacheItem

func (h junkCacheMinHeap) Len() int { return len(h) }
func (h junkCacheMinHeap) Less(i, j int) bool {
	return h[i].entry.updatedAt.Before(h[j].entry.updatedAt)
}
func (h junkCacheMinHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].heapIndex = i
	h[j].heapIndex = j
}
func (h *junkCacheMinHeap) Push(x any) {
	item := x.(*junkCacheItem)
	item.heapIndex = len(*h)
	*h = append(*h, item)
}
func (h *junkCacheMinHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	old[n-1] = nil
	item.heapIndex = -1
	*h = old[:n-1]
	return item
}

type junkMailboxCache struct {
	mu      sync.Mutex
	entries map[junkCacheKey]*junkCacheItem
	order   junkCacheMinHeap
}

func (c *junkMailboxCache) get(key junkCacheKey) (junkCacheEntry, bool) {
	if c == nil {
		return junkCacheEntry{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return junkCacheEntry{}, false
	}
	item, ok := c.entries[key]
	if !ok {
		return junkCacheEntry{}, false
	}
	return item.entry, true
}

func (c *junkMailboxCache) set(key junkCacheKey, entry junkCacheEntry) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[junkCacheKey]*junkCacheItem)
	}
	if item, exists := c.entries[key]; exists {
		item.entry = entry
		heap.Fix(&c.order, item.heapIndex)
		return
	}
	for len(c.entries) >= maxJunkMailboxEntries && len(c.order) > 0 {
		oldest := heap.Pop(&c.order).(*junkCacheItem)
		delete(c.entries, oldest.key)
	}
	item := &junkCacheItem{
		key:       key,
		entry:     entry,
		heapIndex: -1,
	}
	heap.Push(&c.order, item)
	c.entries[key] = item
}

type junkArchiveKey struct{}
type junkPublisher func(context.Context, domain.Account, []domain.Alias, domain.MailboxSyncResult, time.Time) error

// WithJunkArchive takes a cursor-free publisher such as ApplyAccountWebMailboxSync.
// A sync result can represent only one UIDVALIDITY; never merge Junk into INBOX.
func WithJunkArchive(ctx context.Context, publish func(context.Context, domain.Account, []domain.Alias, domain.MailboxSyncResult, time.Time) error) context.Context {
	return context.WithValue(ctx, junkArchiveKey{}, junkPublisher(publish))
}

func junkMailbox(client *imapclient.Client) (string, error) {
	if !client.Caps().Has(imap.CapSpecialUse) {
		return "Junk", nil
	}
	list := client.List("", "*", &imap.ListOptions{SelectSpecialUse: true})
	name := "Junk"
	for entry := list.Next(); entry != nil; entry = list.Next() {
		if entry.Mailbox == "" || strings.EqualFold(entry.Mailbox, "INBOX") {
			continue
		}
		var junk, noSelect bool
		for _, attr := range entry.Attrs {
			junk = junk || strings.EqualFold(string(attr), string(imap.MailboxAttrJunk))
			noSelect = noSelect || strings.EqualFold(string(attr), string(imap.MailboxAttrNoSelect))
		}
		if junk && !noSelect {
			name = entry.Mailbox
		}
	}
	return name, list.Close()
}

// Reserve the opposite half of the generation space for Junk. Decline
// ambiguous generations rather than aliasing two upstream identities.
func junkArchiveValidity(inbox, junk uint32) (uint32, bool) {
	const tag = uint32(1 << 31)
	if inbox == 0 || junk == 0 || junk >= tag {
		return 0, false
	}
	return junk | (^inbox & tag), true
}

func archiveRecentJunk(ctx context.Context, client *imapclient.Client, account, observed domain.Account, aliases []domain.Alias,
	addresses map[string][]int64, host string, inbox domain.IMAPSyncState, settings fetchSettings, publish junkPublisher,
) error {
	cacheKey := junkCacheKey{
		accountID:     account.ID,
		host:          strings.ToLower(strings.TrimSpace(host)),
		username:      strings.ToLower(strings.TrimSpace(account.IMAPUsername)),
		targetAliasID: settings.targetAliasID,
	}
	cached, hasCached := settings.junkCache.get(cacheKey)
	var name string
	var box *imap.SelectData
	var err error
	if hasCached && cached.mailboxName != "" {
		name = cached.mailboxName
		box, err = client.Select(name, &imap.SelectOptions{ReadOnly: true}).Wait()
		if err != nil {
			var status *imap.Error
			if errors.As(err, &status) && status.Type == imap.StatusResponseTypeNo {
				// Cached mailbox name disappeared or was renamed; clear stale cursor identity
				// before LIST discovery so a newly discovered mailbox with a matching
				// UIDVALIDITY never inherits an old lastUID cursor.
				box, err, name = nil, nil, ""
				hasCached = false
				cached = junkCacheEntry{}
			} else {
				return err
			}
		}
	}
	if box == nil {
		name, err = junkMailbox(client)
		if err != nil {
			return err
		}
		box, err = client.Select(name, &imap.SelectOptions{ReadOnly: true}).Wait()
		if err != nil {
			var status *imap.Error
			if errors.As(err, &status) && status.Type == imap.StatusResponseTypeNo {
				return nil
			}
			return err
		}
	}
	if box == nil || box.NumMessages == 0 || box.UIDNext <= 1 {
		settings.junkCache.set(cacheKey, junkCacheEntry{
			mailboxName: name,
			uidValidity: func() uint32 {
				if box != nil {
					return box.UIDValidity
				}
				return 0
			}(),
			lastUID:   0,
			updatedAt: inbox.UpdatedAt,
		})
		return nil
	}
	validity, ok := junkArchiveValidity(inbox.UIDValidity, box.UIDValidity)
	if !ok {
		return errors.New("ambiguous Junk UID generation")
	}
	upper := uint32(box.UIDNext - 1)
	if hasCached && cached.uidValidity == box.UIDValidity && cached.lastUID >= upper {
		settings.junkCache.set(cacheKey, junkCacheEntry{
			mailboxName: name,
			uidValidity: box.UIDValidity,
			lastUID:     upper,
			updatedAt:   inbox.UpdatedAt,
		})
		return nil
	}
	since := inbox.UpdatedAt.Add(-settings.activeRecentWindow)
	criteria := imap.SearchCriteria{}
	if settings.targetAliasAddress != "" {
		criteria = aliasRecipientSearch(settings.targetAliasAddress, host)
	}
	var set imap.UIDSet
	last := upper - min(upper, demandAliasUIDWindow)
	if hasCached && cached.uidValidity == box.UIDValidity && cached.lastUID > last && cached.lastUID < upper {
		last = cached.lastUID
	}
	set.AddRange(imap.UID(last+1), imap.UID(upper))
	criteria.UID = []imap.UIDSet{set}
	criteria.Since = since.AddDate(0, 0, -1)
	data, err := client.UIDSearch(&criteria, nil).Wait()
	if err != nil {
		return err
	}
	uids, err := validateArchiveUIDSearch(data.AllUIDs(), last, upper)
	if err != nil {
		return err
	}
	if len(uids) == 0 {
		settings.junkCache.set(cacheKey, junkCacheEntry{
			mailboxName: name,
			uidValidity: box.UIDValidity,
			lastUID:     upper,
			updatedAt:   inbox.UpdatedAt,
		})
		return nil
	}
	nextCursor := upper
	if settings.maxIncrementalCandidates > 0 && len(uids) > settings.maxIncrementalCandidates {
		// Consume the oldest contiguous batch first and advance cursor only to
		// the highest consumed UID so earlier candidates are never skipped.
		uids = uids[:settings.maxIncrementalCandidates]
		nextCursor = uids[len(uids)-1]
	}
	candidates, err := fetchArchiveCandidateHeaders(client, uids, addresses, account, settings)
	if err != nil {
		return err
	}
	recent := candidates[:0]
	for _, candidate := range candidates {
		if !candidate.internalDate.Before(since) {
			recent = append(recent, candidate)
		}
	}
	messages, err := fetchArchivedMessages(client, recent, account.ID, validity, inbox.UpdatedAt, settings)
	if err != nil {
		return err
	}
	result := domain.MailboxSyncResult{State: domain.IMAPSyncState{
		AccountID: account.ID, UIDValidity: validity, LastUID: nextCursor, UpdatedAt: inbox.UpdatedAt,
	}}
	defer func() {
		for _, message := range messages {
			if message.RawMIMEPath != "" {
				_ = os.Remove(message.RawMIMEPath)
			}
		}
	}()
	for _, message := range messages {
		if message.OTP != "" {
			result.ArchivedMessages = append(result.ArchivedMessages, message)
		}
	}
	if len(result.ArchivedMessages) > 0 {
		if err := publish(ctx, observed, aliases, result, inbox.UpdatedAt); err != nil {
			return err
		}
	}
	settings.junkCache.set(cacheKey, junkCacheEntry{
		mailboxName: name,
		uidValidity: box.UIDValidity,
		lastUID:     nextCursor,
		updatedAt:   inbox.UpdatedAt,
	})
	return nil
}

func aliasRecipientSearch(address, host string) imap.SearchCriteria {
	fields := recipientHeaderFieldsForFetch()
	lowerHost := strings.ToLower(strings.TrimSpace(host))
	if lowerHost == domain.DefaultIMAPHost ||
		strings.HasSuffix(lowerHost, ".icloud.com") ||
		strings.HasSuffix(lowerHost, ".icloud.com.cn") ||
		lowerHost == "imap.mail.icloud.com" ||
		lowerHost == "imap.mail.icloud.com.cn" {
		// iCloud returns NO [UNAVAILABLE] for SEARCH on headers such as
		// X-Original-To. Search its HME routing header and indexed recipients;
		// the full delivery-header classifier still checks every candidate.
		fields = []string{icloudHMEHeaderField, "To", "Cc"}
	}
	values := aliasRecipientSearchValues(address)
	criteria := imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: fields[0], Value: values[0]}}}
	for _, value := range values {
		for _, field := range fields {
			if value == values[0] && field == fields[0] {
				continue
			}
			next := imap.SearchCriteria{Header: []imap.SearchCriteriaHeaderField{{Key: field, Value: value}}}
			criteria = imap.SearchCriteria{Or: [][2]imap.SearchCriteria{{criteria, next}}}
		}
	}
	return criteria
}

// aliasRecipientSearchValues adds only the local-part plus prefix needed to
// discover arbitrary tagged deliveries. It is a candidate prefilter: strict
// header classification still requires either the full registered address or
// the same-domain registered root before any message body is downloaded.
func aliasRecipientSearchValues(address string) []string {
	values := []string{address}
	local, _, hasDomain := strings.Cut(address, "@")
	if plus := strings.IndexByte(local, '+'); hasDomain && plus < 0 && local != "" {
		values = append(values, local+"+")
	}
	return values
}

func discoverAliasArchiveUIDs(client *imapclient.Client, lastUID, upperUID uint32, address, host string, limit int) ([]uint32, bool, uint32, error) {
	if limit < 1 || lastUID > upperUID {
		return nil, false, lastUID, errors.New("invalid alias search window")
	}
	if lastUID == upperUID {
		return nil, false, upperUID, nil
	}
	end := upperUID
	if uint64(upperUID)-uint64(lastUID) > demandAliasUIDWindow {
		end = lastUID + demandAliasUIDWindow
	}
	set := imap.UIDSet{}
	set.AddRange(imap.UID(lastUID+1), imap.UID(end))
	criteria := aliasRecipientSearch(address, host)
	criteria.UID = []imap.UIDSet{set}
	data, err := client.UIDSearch(&criteria, nil).Wait()
	if err != nil {
		return nil, false, lastUID, err
	}
	uids, err := validateArchiveUIDSearch(data.AllUIDs(), lastUID, end)
	if err != nil {
		return nil, false, lastUID, err
	}
	if len(uids) > limit {
		return uids[:limit], true, uids[limit-1], nil
	}
	return uids, end < upperUID, end, nil
}
