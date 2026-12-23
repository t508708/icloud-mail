package mail

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"icloud-api/internal/domain"
)

const demandAliasUIDWindow = 4096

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
	name, err := junkMailbox(client)
	if err != nil {
		return err
	}
	box, err := client.Select(name, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		var status *imap.Error
		if errors.As(err, &status) && status.Type == imap.StatusResponseTypeNo {
			return nil
		}
		return err
	}
	if box == nil || box.NumMessages == 0 || box.UIDNext <= 1 {
		return nil
	}
	validity, ok := junkArchiveValidity(inbox.UIDValidity, box.UIDValidity)
	if !ok {
		return errors.New("ambiguous Junk UID generation")
	}
	upper := uint32(box.UIDNext - 1)
	since := inbox.UpdatedAt.Add(-settings.activeRecentWindow)
	criteria := imap.SearchCriteria{}
	if settings.targetAliasAddress != "" {
		criteria = aliasRecipientSearch(settings.targetAliasAddress, host)
	}
	var set imap.UIDSet
	last := upper - min(upper, demandAliasUIDWindow)
	set.AddRange(imap.UID(last+1), imap.UID(upper))
	criteria.UID = []imap.UIDSet{set}
	criteria.Since = since.AddDate(0, 0, -1)
	data, err := client.UIDSearch(&criteria, nil).Wait()
	if err != nil {
		return err
	}
	uids, err := validateArchiveUIDSearch(data.AllUIDs(), last, upper)
	if err != nil || len(uids) == 0 {
		return err
	}
	uids = uids[max(0, len(uids)-settings.maxIncrementalCandidates):]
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
		AccountID: account.ID, UIDValidity: validity, LastUID: upper, UpdatedAt: inbox.UpdatedAt,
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
	if len(result.ArchivedMessages) == 0 {
		return nil
	}
	return publish(ctx, observed, aliases, result, inbox.UpdatedAt)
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
