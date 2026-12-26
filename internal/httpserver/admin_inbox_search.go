package httpserver

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/store"
)

const (
	adminInboxMaxScan      = 600
	adminInboxMaxScanBytes = 64 << 20
)

// The embedded preview keeps mailbox_uid/otp/content_bytes as compatibility
// fields; uid/extracted_code/size_bytes are their list-facing counterparts.
type adminInboxSearchItem struct {
	inboxMessageDTO
	MessageID      int64  `json:"message_id"`
	RFCMessageID   string `json:"rfc_message_id"`
	UID            uint32 `json:"uid"`
	ExtractedCode  string `json:"extracted_code"`
	HTMLBody       string `json:"html_body"`
	HasAttachments bool   `json:"has_attachments"`
	SizeBytes      int64  `json:"size_bytes"`
	AliasID        int64  `json:"alias_id"`
	AliasAddress   string `json:"alias_address"`
	AliasLabel     string `json:"alias_label"`
	AccountID      int64  `json:"account_id"`
	AccountEmail   string `json:"account_email"`
}

func (s *Server) adminInboxAccountIDs(c *gin.Context) ([]int64, bool) {
	params, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "Invalid query encoding")
		return nil, false
	}
	values := append(append([]string{}, params["account_ids"]...), params["account_id"]...)
	ids := make([]int64, 0)
	seen := make(map[int64]bool)
	count := 0
	for _, raw := range values {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			id, err := strconv.ParseInt(part, 10, 64)
			count++
			if err != nil || id <= 0 || count > 200 || strings.IndexFunc(part, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
				writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "account_ids must contain at most 200 positive integers")
				return nil, false
			}
			if !seen[id] {
				ids = append(ids, id)
				seen[id] = true
			}
		}
	}
	snapshot, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return nil, false
	}
	if len(ids) > 0 {
		for _, id := range ids {
			if !snapshot.allows(id, adminPermissionView) {
				s.adminAPIDenyResourcePermission(c, id, adminPermissionView)
				return nil, false
			}
		}
		return ids, true
	}
	if snapshot.allows(0, adminPermissionView) {
		return nil, true
	}
	accounts, err := s.store.ListAccounts(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return nil, false
	}
	for _, account := range accounts {
		if snapshot.allows(account.ID, adminPermissionView) {
			ids = append(ids, account.ID)
		}
	}
	return ids, true
}

func (s *Server) adminAPIInboxMessages(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	ids, ok := s.adminInboxAccountIDs(c)
	if !ok {
		return
	}
	filter, ok := parseAdminInboxFilter(c)
	if !ok {
		return
	}
	limit, ok := adminAPIQueryInt(c, "limit", 20, 1, 50)
	if !ok {
		return
	}
	offset, ok := adminAPIQueryInt(c, "offset", 0, 0, math.MaxInt)
	if !ok {
		return
	}
	aliasID := int64(0)
	var aliasAccountID int64
	if raw := strings.TrimSpace(c.Query("alias_id")); raw != "" {
		var err error
		aliasID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || aliasID < 1 {
			writeAdminAPIError(c, 400, "VALIDATION_FAILED", "Invalid alias_id")
			return
		}
		alias, err := s.store.GetAlias(c.Request.Context(), aliasID)
		if err != nil {
			s.writeAdminAPIStoreReadError(c, err)
			return
		}
		if !s.adminAPIRequireAccountPermission(c, alias.AccountID, adminPermissionView) {
			return
		}
		aliasAccountID = alias.AccountID
	}
	query := store.InboxSearchFilter{AccountIDs: ids, AliasID: aliasID, Sort: filter.sort, Order: filter.order, Limit: limit, Offset: offset, Tokens: filter.tokens, HasAttachment: filter.hasAttachment}
	rows, total, err := s.store.ListInboxMessages(c.Request.Context(), query)
	fallback := errors.Is(err, store.ErrInboxSearchPending)
	if fallback {
		query.Tokens, query.HasAttachment = nil, nil
		query.Scan, query.Limit, query.Offset = true, adminInboxMaxScan, 0
		rows, _, err = s.store.ListInboxMessages(c.Request.Context(), query)
	}
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	items := make([]adminInboxSearchItem, 0, len(rows))
	matched := 0
	scannedFiles, scannedBytes := 0, int64(0)
	scannedCapped := false
	for {
		batchRows := rows
		if fallback {
			allowed := 0
			for _, row := range rows {
				if scannedFiles >= adminInboxMaxScan || scannedBytes > adminInboxMaxScanBytes-row.ContentBytes {
					scannedCapped = true
					break
				}
				scannedFiles++
				if row.ContentBytes > 0 {
					scannedBytes += row.ContentBytes
				}
				allowed++
			}
			batchRows = rows[:allowed]
		}
		const previewChunk = 32
		for start := 0; start < len(batchRows); start += previewChunk {
			if err := c.Request.Context().Err(); err != nil {
				return
			}
			end := min(start+previewChunk, len(batchRows))
			chunk := batchRows[start:end]
			tasks := make([]archivedPreviewTask, len(chunk))
			for i, row := range chunk {
				tasks[i] = archivedPreviewTask{
					rootAddress:       row.AliasAddress,
					msg:               row.ArchivedMailboxMessage,
					allowRemoteImages: false,
				}
			}
			previews, err := s.buildArchivedPreviewsBatch(c.Request.Context(), tasks)
			if err != nil {
				if c.Request.Context().Err() != nil {
					return
				}
				s.writeAdminAPIInternalError(c, err)
				return
			}
			for i, row := range chunk {
				preview := previews[i]
				if fallback && filter.hasAttachment != nil && *filter.hasAttachment != (len(preview.Attachments) > 0) {
					continue
				}
				aliasText := strings.ToLower(row.AliasAddress + "\n" + row.AliasLabel)
				metadata := inboxMessageDTO{Subject: row.Subject, From: row.From, To: row.To, CC: row.CC, OTP: row.OTP}
				matches := true
				for _, token := range filter.tokens {
					if !fallback {
						break
					}
					if !strings.Contains(aliasText, token) && !webmailMessageMatchesKeywords(metadata, []string{token}) && !webmailMessageMatchesKeywords(preview, []string{token}) {
						matches = false
						break
					}
				}
				if !matches {
					continue
				}
				matched++
				items = append(items, adminInboxSearchItem{inboxMessageDTO: preview, MessageID: row.ID, RFCMessageID: preview.MessageID,
					UID: preview.MailboxUID, ExtractedCode: preview.OTP, HTMLBody: preview.SafeHTML, HasAttachments: len(preview.Attachments) > 0, SizeBytes: preview.ContentBytes,
					AliasID: row.AliasID, AliasAddress: row.AliasAddress, AliasLabel: row.AliasLabel, AccountID: row.AccountID, AccountEmail: row.AccountEmail})
			}
		}
		if fallback {
			sortAdminInboxSearchItems(items, filter)
			keep := offset + min(limit, math.MaxInt-offset)
			if keep < len(items) {
				clear(items[keep:])
			}
			items = items[:min(keep, len(items))]
		}
		if scannedCapped || !fallback || len(rows) < query.Limit {
			break
		}
		last := rows[len(rows)-1]
		query.AfterMessageID, query.AfterAliasID = last.ID, last.AliasID
		rows, _, err = s.store.ListInboxMessages(c.Request.Context(), query)
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
	}
	if fallback {
		total = matched
		start := min(offset, len(items))
		items = items[start : start+min(limit, len(items)-start)]
	}
	syncWarning, dataAsOf := s.inboxOnDemandFreshness(c.Request.Context(), ids, aliasAccountID)
	writeAdminAPIData(c, http.StatusOK, gin.H{"items": items, "total": total, "limit": limit, "offset": offset, "scanned_capped": scannedCapped, "sync_warning": syncWarning, "data_as_of": dataAsOf})
}

func sortAdminInboxSearchItems(items []adminInboxSearchItem, filter adminInboxFilter) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		comparison := compareAdminInboxMessages(a.inboxMessageDTO, b.inboxMessageDTO, filter.sort)
		if comparison == 0 {
			comparison = cmp.Compare(a.ID, b.ID)
			if comparison == 0 {
				comparison = cmp.Compare(a.AliasID, b.AliasID)
			}
		}
		if filter.order == "asc" {
			return comparison < 0
		}
		return comparison > 0
	})
}

// inboxOnDemandFreshness implements the operator-facing half of the
// on-demand receive decision (wave13 0-6, user chose option 2 on
// 2026-12-07): mail is fetched only on demand, so the global inbox
// must say how old its data is instead of silently presenting stale
// archives as current.
//
// Scoping follows adminInboxAccountIDs semantics exactly: a nil id
// set means every visible account, a non-nil empty set means no
// visible accounts (no metadata is reported at all), and an alias
// query is scoped to that alias's account alone. Freshness is judged
// by the worst scoped account, so one fresh account cannot mask
// another account's stale or missing sync.
const inboxOnDemandStaleAfter = 6 * time.Hour

func (s *Server) inboxOnDemandFreshness(ctx context.Context, ids []int64, aliasAccountID int64) (string, *time.Time) {
	if !s.cfg.MailOnDemandOnly {
		return "", nil
	}
	if aliasAccountID == 0 && ids != nil && len(ids) == 0 {
		return "", nil
	}
	accounts, err := s.store.ListAccounts(ctx)
	if err != nil {
		return "", nil
	}
	scoped := make(map[int64]bool, len(ids))
	for _, id := range ids {
		scoped[id] = true
	}
	now := s.now().UTC()
	var stalest *time.Time
	neverSynced, staleCount, inScope := 0, 0, 0
	for _, account := range accounts {
		if !account.Enabled {
			continue
		}
		if aliasAccountID > 0 {
			if account.ID != aliasAccountID {
				continue
			}
		} else if ids != nil && !scoped[account.ID] {
			continue
		}
		inScope++
		if account.LastSyncedAt == nil {
			neverSynced++
			continue
		}
		if stalest == nil || account.LastSyncedAt.Before(*stalest) {
			value := *account.LastSyncedAt
			stalest = &value
		}
		if now.Sub(*account.LastSyncedAt) > inboxOnDemandStaleAfter {
			staleCount++
		}
	}
	if inScope == 0 {
		return "", nil
	}
	if neverSynced > 0 {
		return "按需收件模式：部分主号尚无同步记录，新邮件需打开邮箱或手动同步后才会到达。", nil
	}
	if staleCount > 0 {
		return "按需收件模式：部分主号自 " + stalest.In(time.FixedZone("CST", 8*3600)).Format("01-02 15:04") + " 后未同步，其新邮件需打开对应邮箱或手动同步后才会到达。", stalest
	}
	return "", stalest
}
