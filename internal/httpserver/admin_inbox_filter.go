package httpserver

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type adminInboxFilter struct {
	tokens        []string
	hasAttachment *bool
	sort          string
	order         string
}

func parseAdminInboxFilter(c *gin.Context) (adminInboxFilter, bool) {
	query := strings.TrimSpace(c.Query("q"))
	filter := adminInboxFilter{tokens: strings.Fields(strings.ToLower(query)), sort: c.DefaultQuery("sort", "received_at"), order: c.DefaultQuery("order", "desc")}
	invalid := func() (adminInboxFilter, bool) {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "Invalid inbox filter or sort parameter")
		return adminInboxFilter{}, false
	}
	if filter.sort == "" {
		filter.sort = "received_at"
	}
	if filter.order == "" {
		filter.order = "desc"
	}
	if filter.sort != "received_at" && filter.sort != "size_bytes" && filter.sort != "subject" {
		return invalid()
	}
	if filter.order != "desc" && filter.order != "asc" {
		return invalid()
	}
	if utf8.RuneCountInString(query) > 200 || len(c.QueryArray("q")) > 1 || len(c.QueryArray("has_attachment")) > 1 || len(c.QueryArray("sort")) > 1 || len(c.QueryArray("order")) > 1 {
		return invalid()
	}
	switch c.Query("has_attachment") {
	case "":
	case "true", "1":
		value := true
		filter.hasAttachment = &value
	case "false", "0":
		value := false
		filter.hasAttachment = &value
	default:
		return invalid()
	}
	return filter, true
}

func (f adminInboxFilter) active() bool { return len(f.tokens) > 0 || f.hasAttachment != nil }

func (f adminInboxFilter) matches(message inboxMessageDTO) bool {
	if f.hasAttachment != nil && *f.hasAttachment != (len(message.Attachments) > 0) {
		return false
	}
	return webmailMessageMatchesKeywords(message, f.tokens)
}

func (s *Server) loadFilteredAdminInboxMessages(ctx context.Context, alias domain.Alias, limit int, tag string, remoteImages bool, filter adminInboxFilter) ([]inboxMessageDTO, int, error) {
	// The recent-preview API caps candidates at 20. Read metadata for the whole
	// mailbox, then open bodies one at a time until the requested page is full.
	archived, err := s.store.ListArchivedMailboxMessages(ctx, alias.ID)
	if err != nil {
		return nil, 0, err
	}
	result := make([]inboxMessageDTO, 0, limit)
	if len(archived) == 0 {
		messages, total, err := s.loadInboxPreviewMessages(ctx, alias, limit, tag, remoteImages)
		for _, message := range messages {
			if filter.matches(message) {
				result = append(result, message)
			}
		}
		return result, total, err
	}
	total := len(archived)
	if filter.active() {
		// The projection includes MIME headers, body and attachment names.
		// Keep the original order and preview checks for alias-only matches.
		query := store.InboxSearchFilter{AliasID: alias.ID, Tokens: filter.tokens, HasAttachment: filter.hasAttachment, Scan: true, Limit: adminInboxMaxScan}
		candidates := make(map[int64]bool)
		for {
			rows, _, err := s.store.ListInboxMessages(ctx, query)
			if errors.Is(err, store.ErrInboxSearchPending) {
				break
			}
			if err != nil {
				return nil, 0, err
			}
			for _, row := range rows {
				candidates[row.ID] = true
			}
			if len(rows) < query.Limit {
				const projectionBodyPrefixBytes = 16 << 10
				filtered := archived[:0]
				for _, message := range archived {
					// Search projection indexes only the first 16KB of body text;
					// retain larger or truncated bodies so the full .eml preview
					// can accurately verify keyword tokens beyond the prefix.
					if candidates[message.ID] || (len(filter.tokens) > 0 && (message.ContentBytes > projectionBodyPrefixBytes || message.BodyTruncated)) {
						filtered = append(filtered, message)
					}
				}
				archived = filtered
				break
			}
			last := rows[len(rows)-1]
			query.AfterMessageID, query.AfterAliasID = last.ID, last.AliasID
		}
	}
	sort.Slice(archived, func(i, j int) bool {
		a, b := archived[i], archived[j]
		comparison := a.InternalDate.Compare(b.InternalDate)
		switch filter.sort {
		case "size_bytes":
			comparison = cmp.Compare(a.ContentBytes, b.ContentBytes)
		case "subject":
			comparison = strings.Compare(strings.ToLower(a.Subject), strings.ToLower(b.Subject))
		}
		if comparison == 0 {
			comparison = cmp.Compare(a.MailboxUID, b.MailboxUID)
		}
		if filter.order == "asc" {
			return comparison < 0
		}
		return comparison > 0
	})
	var latest *domain.LatestMessage
	if message, err := s.store.GetLatestMessage(ctx, alias.ID); err == nil {
		latest = &message
	}
	tag = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(tag, "+")))
	picked := make([]int64, 0, limit)
	batchSize := min(max(limit, archivedPreviewBatchWorker), 16)
	for start := 0; start < len(archived) && len(result) < limit; start += batchSize {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		end := min(start+batchSize, len(archived))
		chunk := archived[start:end]
		tasks := make([]archivedPreviewTask, len(chunk))
		for i, message := range chunk {
			tasks[i] = archivedPreviewTask{
				rootAddress:       alias.Address,
				msg:               message,
				latestFallback:    latest,
				allowRemoteImages: remoteImages,
			}
		}
		previews, err := s.buildArchivedPreviewsBatch(ctx, tasks)
		if err != nil {
			return nil, 0, err
		}
		for i, preview := range previews {
			if tag != "" && !sliceContainsFold(preview.PlusTags, tag) || !filter.matches(preview) {
				continue
			}
			picked = append(picked, chunk[i].ID)
			result = append(result, preview)
			if len(result) == limit {
				break
			}
		}
	}
	s.store.RecordMailJourneyClientPickedBatch(picked, alias.AccountID, alias.ID, s.now().UTC(), "admin inbox pickup")
	return result, total, nil
}

func compareAdminInboxMessages(a, b inboxMessageDTO, field string) int {
	switch field {
	case "size_bytes":
		return cmp.Compare(a.ContentBytes, b.ContentBytes)
	case "subject":
		return strings.Compare(strings.ToLower(a.Subject), strings.ToLower(b.Subject))
	default:
		return a.receivedAt.Compare(b.receivedAt)
	}
}
