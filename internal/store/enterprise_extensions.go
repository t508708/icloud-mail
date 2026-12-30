package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

// OTPQueryFilter constrains OTP lookups for per-project and sub-address (+tag)
// isolation without altering default unfiltered responses.
// ProjectSenderFilter/ProjectSubjectFilter enforce fixed project-level rules
// that are intersected (AND) with optional per-request SenderFilter/SubjectFilter.
type OTPQueryFilter struct {
	After                *time.Time
	ProjectSenderFilter  string
	ProjectSubjectFilter string
	SenderFilter         string
	SubjectFilter        string
	Tag                  string
	Limit                int
}

type DashboardAccountStats struct {
	Total                 int   `json:"total"`
	Enabled               int   `json:"enabled"`
	Disabled              int   `json:"disabled"`
	IMAPHealthy           int   `json:"imap_healthy"`
	IMAPAuthPaused        int   `json:"imap_auth_paused"`
	AppleWebConnected     int   `json:"apple_web_connected"`
	WebKeepaliveActive    int64 `json:"web_keepalive_active"`
	WebKeepaliveTotal     int64 `json:"web_keepalive_total"`
	AppleAccountConnected int   `json:"apple_account_connected"`
	AutoCreateEnabled     int   `json:"auto_create_enabled"`
	ProxyEnabled          int   `json:"proxy_enabled"`
}

type DashboardAliasStats struct {
	Total           int `json:"total"`
	Enabled         int `json:"enabled"`
	Disabled        int `json:"disabled"`
	WithMail        int `json:"with_mail"`
	WithMail24h     int `json:"with_mail_24h"`
	CreatedLastHour int `json:"created_last_hour"`
	CreatedToday    int `json:"created_today"`
}

type DashboardPoolStats struct {
	ExcludedOrUnpooled   int     `json:"excluded_or_unpooled"`
	UtilizationPct       float64 `json:"utilization_pct"`
	Available            int     `json:"available"`
	Leased               int     `json:"leased"`
	Used                 int     `json:"used"`
	Paused               int     `json:"paused"`
	Suspended            int     `json:"suspended"`
	SharedLinks          int     `json:"shared_links"`
	ProjectsTotal        int     `json:"projects_total"`
	ProjectsEnabled      int     `json:"projects_enabled"`
	PoolTotalAliases     int     `json:"pool_total_aliases"`
	PoolUsedAliases      int     `json:"pool_used_aliases"`
	PoolAvailableAliases int     `json:"pool_available_aliases"`
	PoolUtilizationPct   float64 `json:"pool_utilization_pct"`
}

type DashboardArchiveStats struct {
	ContentBytes int64 `json:"content_bytes"`
	ContentLimit int64 `json:"content_limit"`
	MessageCount int64 `json:"message_count"`
	EvictedCount int64 `json:"evicted_count"`
}

type AttentionAccount struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Email  string `json:"email"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

type DashboardSummary struct {
	Accounts          DashboardAccountStats `json:"accounts"`
	Aliases           DashboardAliasStats   `json:"aliases"`
	Pool              DashboardPoolStats    `json:"pool"`
	Archive           DashboardArchiveStats `json:"archive"`
	AttentionAccounts []AttentionAccount    `json:"attention_accounts"`
	GeneratedAt       time.Time             `json:"generated_at"`
}

func (s *Store) migrateEnterpriseExtensions(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS sender_filter TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS subject_filter TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS auto_enroll_eligible BOOLEAN NOT NULL DEFAULT TRUE`,
	} {
		if _, err := s.txExecContext(ctx, tx, stmt); err != nil {
			return fmt.Errorf("migrate postgres enterprise columns: %w", err)
		}
	}

	for _, idx := range []string{
		`CREATE INDEX IF NOT EXISTS pool_members_state_alias_idx ON pool_members(state, alias_id)`,
		`CREATE INDEX IF NOT EXISTS pool_leases_client_state_created_idx ON pool_leases(client_id, state, created_at DESC, id)`,
		`CREATE INDEX IF NOT EXISTS archived_messages_content_path_idx ON archived_messages(content_path)`,
		`CREATE INDEX IF NOT EXISTS alias_messages_alias_created_idx ON alias_messages(alias_id, created_at DESC, message_id DESC)`,
		`CREATE INDEX IF NOT EXISTS audit_logs_action_result_idx ON audit_logs(action, result, created_at DESC)`,
	} {
		if _, err := s.txExecContext(ctx, tx, idx); err != nil {
			return fmt.Errorf("create enterprise index: %w", err)
		}
	}
	return nil
}

func normalizePoolFilterRule(raw string) string {
	raw = sanitizePostgresText(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	replacer := strings.NewReplacer("\r\n", ",", "\n", ",", ";", ",", "，", ",", "；", ",")
	raw = replacer.Replace(raw)
	seen := make(map[string]struct{})
	var tokens []string
	totalLen := 0
	for part := range strings.SplitSeq(raw, ",") {
		item := strings.ToLower(strings.TrimSpace(part))
		if item == "" {
			continue
		}
		if _, exists := seen[item]; exists {
			continue
		}
		nextLen := len(item)
		if len(tokens) > 0 {
			nextLen++
		}
		if totalLen+nextLen > 500 {
			break
		}
		seen[item] = struct{}{}
		tokens = append(tokens, item)
		totalLen += nextLen
	}
	return strings.Join(tokens, ",")
}

func splitFilterTokens(raw string) []string {
	raw = normalizePoolFilterRule(raw)
	if raw == "" {
		return nil
	}
	return strings.Split(raw, ",")
}

// autoEnrollAliasTx immediately enrolls a newly created or newly confirmed
// iCloud alias into pool_members when the owning account is enabled and has
// auto_enroll turned on. Callers must already hold lockAccountVersionForUpdate.
func (s *Store) autoEnrollAliasTx(ctx context.Context, tx *sql.Tx, accountID, aliasID int64, bypassWatermark bool) error {
	if accountID < 1 || aliasID < 1 {
		return nil
	}
	var autoEnroll bool
	var enrollAfter int64
	err := s.txQueryRowContext(ctx, tx, `
		SELECT p.auto_enroll, p.enroll_after
		FROM pool_accounts p
		JOIN accounts a ON a.id = p.account_id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id = a.id
		WHERE p.account_id = ? AND a.enabled = TRUE AND COALESCE(ms.mailbox_type, 'icloud') = 'icloud'`,
		accountID,
	).Scan(&autoEnroll, &enrollAfter)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read auto-enroll state: %w", err)
	}
	if !autoEnroll {
		return nil
	}
	if !bypassWatermark && aliasID <= enrollAfter {
		return nil
	}
	_, err = s.txExecContext(ctx, tx, `
		INSERT INTO pool_members(alias_id, state, updated_at)
		SELECT al.id, 'available', ?
		FROM aliases al
		WHERE al.id = ? AND al.account_id = ?
		  AND al.enabled = TRUE
		  AND al.auto_enroll_eligible = TRUE
		  AND al.credential_mode = 'v2' AND al.credential_version > 0
		  AND COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'
		  AND `+poolUnconsumedAliasSQL+` AND `+poolUnsharedAliasSQL+`
		ON CONFLICT(alias_id) DO NOTHING`,
		timestamp(s.now()), aliasID, accountID,
	)
	if err != nil {
		return fmt.Errorf("auto-enroll alias %d: %w", aliasID, err)
	}
	return nil
}

// GetPoolClient returns a single pool client by ID.
func (s *Store) GetPoolClient(ctx context.Context, id string) (PoolClient, error) {
	return scanPoolClientRow(s.queryRowContext(ctx, `SELECT `+poolClientSelectCols+` FROM pool_clients WHERE id = ? AND deleted_at=0`, strings.TrimSpace(id)))
}

// VerifyPoolProjectOTPAccess checks that clientID is enabled, unexpired and has
// an active shared link or live lease for aliasID, returning the client and its
// configured sender/subject OTP filters.
func (s *Store) VerifyPoolProjectOTPAccess(ctx context.Context, clientID string, aliasID int64) (PoolClient, error) {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" || aliasID < 1 {
		return PoolClient{}, ErrNotFound
	}
	client, err := s.GetPoolClient(ctx, clientID)
	if err != nil {
		return PoolClient{}, err
	}
	if !client.Enabled {
		return PoolClient{}, ErrNotFound
	}
	now := s.now().UTC()
	if client.ExpiresAt != nil && !now.Before(*client.ExpiresAt) {
		return PoolClient{}, ErrNotFound
	}
	nowTS := timestamp(now)
	var authorized bool
	err = s.queryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM pool_project_aliases WHERE client_id = ? AND alias_id = ?
		) OR EXISTS(
			SELECT 1 FROM pool_leases
			WHERE client_id = ? AND alias_id = ?
			  AND (state = 'used' OR (state = 'leased' AND expires_at > ?))
		)`, clientID, aliasID, clientID, aliasID, nowTS,
	).Scan(&authorized)
	if err != nil {
		return PoolClient{}, err
	}
	if !authorized {
		return PoolClient{}, ErrNotFound
	}
	return client, nil
}

// ListAliasOTPsFiltered queries OTP records for aliasID while optionally
// filtering by receive time, sender domain/keyword, subject keyword, and +tag.
func (s *Store) ListAliasOTPsFiltered(
	ctx context.Context,
	aliasID int64,
	rootAddress string,
	filter OTPQueryFilter,
) ([]domain.OTPRecord, error) {
	limit := filter.Limit
	if limit < 1 || limit > maxOTPHistory {
		limit = maxOTPHistory
	}
	tag := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(filter.Tag, "+")))

	afterTS := int64(0)
	hasAfter := filter.After != nil && !filter.After.IsZero()
	if hasAfter {
		afterTS = timestamp(filter.After.UTC())
	}

	key := mailboxCacheKey{
		kind: mailboxOTPKey, aliasID: aliasID, root: rootAddress, limit: limit,
		projectSender: filter.ProjectSenderFilter, projectSubject: filter.ProjectSubjectFilter,
		sender: filter.SenderFilter, subject: filter.SubjectFilter, tag: tag,
		after: afterTS, hasAfter: hasAfter,
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cached, token := s.cachedMailbox(key)
	if cached != nil {
		return slices.Clone(cached.([]domain.OTPRecord)), nil
	}

	projectSenderTokens := splitFilterTokens(filter.ProjectSenderFilter)
	projectSubjectTokens := splitFilterTokens(filter.ProjectSubjectFilter)
	senderTokens := splitFilterTokens(filter.SenderFilter)
	subjectTokens := splitFilterTokens(filter.SubjectFilter)
	hasMetadataFilter := len(projectSenderTokens) > 0 || len(projectSubjectTokens) > 0 ||
		len(senderTokens) > 0 || len(subjectTokens) > 0 || tag != ""

	// Keep the partial index predicate and ordering on alias_messages.
	scanLimit := min(limit+8, maxOTPHistory)
	metadata := ""
	if hasMetadataFilter {
		scanLimit = 300
		metadata = ", m.from_json, m.to_json, m.cc_json, m.subject"
	} else if hasAfter {
		scanLimit = maxOTPHistory
	}
	query := `SELECT am.otp, m.internal_date, m.id` + metadata + `
		FROM alias_messages am
		JOIN archived_messages m ON m.id = am.message_id
		WHERE am.alias_id = $1 AND am.otp <> ''`
	args := []any{aliasID, scanLimit}
	if hasAfter {
		query += ` AND m.internal_date > $3`
		args = append(args, afterTS)
	}
	query += ` ORDER BY am.created_at DESC, am.message_id DESC LIMIT $2`
	rows, err := s.queryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list filtered alias OTPs: %w", err)
	}
	defer rows.Close()

	result := make([]domain.OTPRecord, 0, min(limit, 16))
	for rows.Next() {
		var otp, fromJSON, toJSON, ccJSON, subject string
		var ts int64
		var messageID int64
		dest := []any{&otp, &ts, &messageID}
		if hasMetadataFilter {
			dest = append(dest, &fromJSON, &toJSON, &ccJSON, &subject)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scan filtered alias OTP: %w", err)
		}
		if !domain.IsSixDigitOTP(otp) {
			continue
		}
		if hasMetadataFilter && !messageMatchesOTPFilterGroups(
			rootAddress, fromJSON, toJSON, ccJSON, subject,
			projectSenderTokens, projectSubjectTokens,
			senderTokens, subjectTokens, tag,
		) {
			continue
		}
		result = append(result, domain.OTPRecord{
			OTP: otp, Time: timeFromTimestamp(ts), MessageID: messageID,
		})
		if len(result) >= limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if s.mailboxCache.cacheable(key) {
		s.mailboxCache.put(key, token, slices.Clone(result))
	}
	return result, nil
}

// GetLatestAliasOTPFiltered returns the newest valid 6-digit OTP strictly after
// filter.After that also satisfies optional project/sender/subject/+tag rules.
func (s *Store) GetLatestAliasOTPFiltered(
	ctx context.Context,
	aliasID int64,
	rootAddress string,
	filter OTPQueryFilter,
) (domain.OTPRecord, error) {
	if filter.ProjectSenderFilter == "" && filter.ProjectSubjectFilter == "" &&
		filter.SenderFilter == "" && filter.SubjectFilter == "" &&
		strings.TrimSpace(filter.Tag) == "" && filter.After != nil {
		return s.GetLatestAliasOTPAfter(ctx, aliasID, *filter.After)
	}
	filter.Limit = 1
	records, err := s.ListAliasOTPsFiltered(ctx, aliasID, rootAddress, filter)
	if err != nil {
		return domain.OTPRecord{}, err
	}
	if len(records) == 0 {
		return domain.OTPRecord{}, ErrNotFound
	}
	return records[0], nil
}

func messageMatchesOTPFilter(
	rootAddress, fromJSON, toJSON, ccJSON, subject string,
	senderTokens, subjectTokens []string,
	tag string,
) bool {
	return messageMatchesOTPFilterGroups(
		rootAddress, fromJSON, toJSON, ccJSON, subject,
		nil, nil, senderTokens, subjectTokens, tag,
	)
}

func messageMatchesOTPFilterGroups(
	rootAddress, fromJSON, toJSON, ccJSON, subject string,
	projectSenderTokens, projectSubjectTokens []string,
	senderTokens, subjectTokens []string,
	tag string,
) bool {
	if len(projectSenderTokens) > 0 || len(senderTokens) > 0 {
		var senders []domain.MailAddress
		_ = json.Unmarshal([]byte(fromJSON), &senders)
		if len(projectSenderTokens) > 0 && !sendersMatchTokens(senders, projectSenderTokens) {
			return false
		}
		if len(senderTokens) > 0 && !sendersMatchTokens(senders, senderTokens) {
			return false
		}
	}
	if len(projectSubjectTokens) > 0 || len(subjectTokens) > 0 {
		lowerSubject := strings.ToLower(subject)
		if len(projectSubjectTokens) > 0 && !subjectMatchesTokens(lowerSubject, projectSubjectTokens) {
			return false
		}
		if len(subjectTokens) > 0 && !subjectMatchesTokens(lowerSubject, subjectTokens) {
			return false
		}
	}
	if tag != "" {
		var toList, ccList []domain.MailAddress
		_ = json.Unmarshal([]byte(toJSON), &toList)
		_ = json.Unmarshal([]byte(ccJSON), &ccList)
		if !recipientMatchesPlusTag(rootAddress, tag, toList, ccList) {
			return false
		}
	}
	return true
}

func sendersMatchTokens(senders []domain.MailAddress, tokens []string) bool {
	for _, sender := range senders {
		email := strings.ToLower(strings.TrimSpace(sender.Email))
		name := strings.ToLower(strings.TrimSpace(sender.Name))
		for _, token := range tokens {
			if senderMatchesSingleToken(email, name, token) {
				return true
			}
			// HME relay addresses encode the original sender in Email. Only
			// relay domains are allowed to use DisplayEmail or its encoded form;
			// the restored address never participates in display-name matching.
			_, host, hasHost := strings.Cut(email, "@")
			if hasHost && (host == "icloud.com" || host == "me.com" || host == "icloud.com.cn") {
				original := domain.NormalizeAppleHMESender(email, sender.DisplayEmail)
				if senderMatchesSingleToken(original, "", token) {
					return true
				}
			}
		}
	}
	return false
}

func senderMatchesSingleToken(email, name, rawToken string) bool {
	token := strings.ToLower(strings.TrimSpace(rawToken))
	if token == "" {
		return false
	}
	// Domain-style rules ("example.com" or "@example.com") match strictly against
	// sender.Email host (exact domain or subdomain suffix), never sender.Name.
	if domainRule, isDomain := parseSenderDomainToken(token); isDomain {
		at := strings.LastIndexByte(email, '@')
		if at <= 0 || at >= len(email)-1 {
			return false
		}
		host := strings.TrimSuffix(email[at+1:], ".")
		return host == domainRule || strings.HasSuffix(host, "."+domainRule)
	}
	// Full email address rules ("user@example.com") match sender.Email strictly.
	if strings.Contains(token, "@") {
		return email == token
	}
	// Plain keyword rules match sender email or display name.
	return strings.Contains(email, token) || strings.Contains(name, token)
}

func parseSenderDomainToken(token string) (string, bool) {
	if strings.ContainsAny(token, " \t\r\n") {
		return "", false
	}
	candidate := strings.TrimPrefix(token, "@")
	if strings.Contains(candidate, "@") {
		return "", false
	}
	candidate = strings.TrimSuffix(candidate, ".")
	if candidate == "" || !strings.Contains(candidate, ".") {
		return "", false
	}
	if strings.HasPrefix(candidate, ".") || strings.Contains(candidate, "..") {
		return "", false
	}
	return candidate, true
}

func subjectMatchesTokens(lowerSubject string, tokens []string) bool {
	for _, token := range tokens {
		if token != "" && strings.Contains(lowerSubject, token) {
			return true
		}
	}
	return false
}

func recipientMatchesPlusTag(rootAddress, wantTag string, groups ...[]domain.MailAddress) bool {
	root := domain.NormalizeEmail(rootAddress)
	at := strings.LastIndexByte(root, '@')
	if at <= 0 {
		return false
	}
	wantEmail := root[:at] + "+" + strings.ToLower(strings.TrimSpace(wantTag)) + root[at:]
	for _, group := range groups {
		for _, item := range group {
			if domain.NormalizeEmail(item.Email) == wantEmail {
				return true
			}
		}
	}
	return false
}

// ListRecentArchivedMailboxMessages returns the newest archived messages for an
// alias (default 5, max 20) along with the total archived message count.
func (s *Store) ListRecentArchivedMailboxMessages(
	ctx context.Context,
	aliasID int64,
	limit int,
) ([]domain.ArchivedMailboxMessage, int, error) {
	if aliasID < 1 {
		return nil, 0, ErrPoolInput
	}
	if limit < 1 {
		limit = 5
	}
	if limit > 20 {
		limit = 20
	}
	key := mailboxCacheKey{kind: mailboxRecentKey, aliasID: aliasID, limit: limit}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	cached, token := s.cachedMailbox(key)
	if cached != nil {
		page := cached.(recentMailboxPage)
		return copyRecentMailbox(page.items), page.total, nil
	}
	var total int
	rows, err := s.queryContext(ctx, `
		SELECT COUNT(*) OVER(), `+archivedMailboxColumns+`
		FROM alias_messages am
		JOIN aliases al ON al.id = am.alias_id
		JOIN archived_messages m ON m.id = am.message_id
		WHERE am.alias_id = $1
		ORDER BY m.internal_date DESC, am.mailbox_uid DESC
		LIMIT $2`, aliasID, limit,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("list recent archived mailbox messages: %w", err)
	}
	defer rows.Close()
	items := make([]domain.ArchivedMailboxMessage, 0, limit)
	for rows.Next() {
		item, scanErr := scanArchivedMailboxMessage(mailboxRow{rows, []any{&total}})
		if scanErr != nil {
			return nil, 0, scanErr
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if s.mailboxCache.cacheable(key) {
		s.mailboxCache.put(key, token, recentMailboxPage{items: copyRecentMailbox(items), total: total})
	}
	return items, total, nil
}

// HasArchivedContentFile checks file presence and exact byte length via os.Stat
// without reading and hashing the entire file body.
func (s *Store) HasArchivedContentFile(message domain.ArchivedMailboxMessage) bool {
	if message.ContentState != archiveContentAvailable || message.ContentBytes < 1 {
		return false
	}
	path, ok := s.safeArchivePath(message.ContentPath)
	if !ok {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != message.ContentBytes {
		return false
	}
	return true
}

// OpenArchivedContentForPreview opens an archived .eml file after validating
// its path and byte size, avoiding full-file SHA-256 scans on large attachments.
func (s *Store) OpenArchivedContentForPreview(message domain.ArchivedMailboxMessage) (*os.File, error) {
	path, ok := s.safeArchivePath(message.ContentPath)
	if !ok || message.ContentState != archiveContentAvailable {
		return nil, ErrNotFound
	}
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.markArchivedContentMissing(message)
			return nil, ErrNotFound
		}
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != message.ContentBytes {
		_ = file.Close()
		return nil, ErrNotFound
	}
	return file, nil
}

// LookupAliasForInbox resolves either an exact registered alias address or a
// root+tag@domain address whose root@domain is registered.
func (s *Store) LookupAliasForInbox(ctx context.Context, rawAddress string) (domain.Alias, string, error) {
	normalized := domain.NormalizeEmail(sanitizePostgresText(rawAddress))
	if normalized == "" || !strings.Contains(normalized, "@") {
		return domain.Alias{}, "", ErrNotFound
	}
	alias, err := s.GetAliasByAddress(ctx, normalized)
	if err == nil {
		return alias, "", nil
	}
	if !errors.Is(err, ErrNotFound) {
		return domain.Alias{}, "", err
	}
	at := strings.LastIndexByte(normalized, '@')
	if at <= 0 {
		return domain.Alias{}, "", ErrNotFound
	}
	local, domainPart := normalized[:at], normalized[at+1:]
	plus := strings.IndexByte(local, '+')
	if plus <= 0 || domainPart == "" {
		return domain.Alias{}, "", ErrNotFound
	}
	rootAddr := local[:plus] + "@" + domainPart
	tag := strings.TrimSpace(local[plus+1:])
	rootAlias, rootErr := s.GetAliasByAddress(ctx, rootAddr)
	if rootErr != nil {
		return domain.Alias{}, "", rootErr
	}
	return rootAlias, tag, nil
}

// SuggestInboxAliases returns up to limit enabled-account aliases matching a
// partial address or label query, prioritizing aliases that have received mail.
// A nil accountIDs slice selects all accounts; a non-nil empty slice selects none.
func (s *Store) SuggestInboxAliases(ctx context.Context, query string, limit int, accountIDs []int64) ([]domain.Alias, error) {
	for _, id := range accountIDs {
		if id <= 0 {
			return nil, ErrPoolInput
		}
	}
	if accountIDs != nil && len(accountIDs) == 0 {
		return []domain.Alias{}, nil
	}
	if limit < 1 {
		limit = 10
	}
	if limit > 30 {
		limit = 30
	}
	query = strings.TrimSpace(sanitizePostgresText(query))
	if at := strings.LastIndexByte(query, '@'); at > 0 {
		if plus := strings.IndexByte(query[:at], '+'); plus > 0 {
			query = query[:plus] + query[at:]
		}
	}
	where := ` WHERE ac.enabled = TRUE AND COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'`
	condition, args := inboxAccountCondition(accountIDs)
	where += condition
	if query != "" {
		pattern := "%" + escapeLikePattern(strings.ToLower(query)) + "%"
		where += " AND (" + inboxAliasSearchExpression("al.") + " LIKE ? ESCAPE '!' AND (LOWER(al.address) LIKE ? ESCAPE '!' OR LOWER(al.label) LIKE ? ESCAPE '!'))"
		args = append(args, pattern, pattern, pattern)
	}
	args = append(args, limit)
	rows, err := s.queryContext(ctx, `
		WITH biz_aliases AS (
			SELECT DISTINCT am.alias_id
			FROM alias_messages am
			JOIN archived_messages m ON m.id = am.message_id
			WHERE `+aliasBusinessMailSubjectFilter+`
		), page_ids AS (
			SELECT al.id, CASE WHEN ba.alias_id IS NOT NULL THEN 0 ELSE 1 END AS has_mail
			`+aliasFilterJoins+`
			LEFT JOIN biz_aliases ba ON ba.alias_id = al.id`+where+`
			ORDER BY has_mail, al.updated_at DESC, al.id DESC
			LIMIT ?
		), latest_mail AS (
			SELECT am.alias_id, MAX(m.internal_date) AS latest_received_at
			FROM alias_messages am
			JOIN archived_messages m ON m.id = am.message_id
			WHERE am.alias_id IN (SELECT id FROM page_ids) AND `+aliasBusinessMailSubjectFilter+`
			GROUP BY am.alias_id
		)
		SELECT `+aliasColumnsPrefix+`lm.latest_received_at`+aliasColumnsSuffix+aliasJoins+`
		JOIN page_ids pi ON pi.id = al.id
		LEFT JOIN latest_mail lm ON lm.alias_id = al.id
		ORDER BY pi.has_mail, al.updated_at DESC, al.id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("suggest inbox aliases: %w", err)
	}
	defer rows.Close()
	items := make([]domain.Alias, 0, limit)
	for rows.Next() {
		alias, scanErr := scanAlias(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		items = append(items, alias)
	}
	return items, rows.Err()
}
