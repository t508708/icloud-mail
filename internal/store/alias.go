package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/domain"
)

// Apple sends a receipt for creating an address before it receives business mail.
const aliasBusinessMailSubjectFilter = `LOWER(TRIM(m.subject)) NOT IN ('hide my email address created','已创建“隐藏邮件地址”','已创建隐藏邮件地址')`

const aliasBusinessMailRows = ` FROM alias_messages am JOIN archived_messages m ON m.id=am.message_id
	WHERE am.alias_id=al.id AND ` + aliasBusinessMailSubjectFilter

const aliasLatestBusinessMail = `(SELECT MAX(m.internal_date)` + aliasBusinessMailRows + `)`

const aliasColumnsPrefix = `
	al.id, al.account_id, ac.email, al.address, al.label,
	al.group_id, COALESCE(mg.name, ''), al.api_key_hash,
	al.api_key_prefix, al.credential_mode, al.credential_ciphertext, al.imap_password_hash,
	al.oauth_client_id, al.refresh_token_hash, al.credential_version,
	al.mailbox_uid_validity, al.mailbox_uid_next,
	al.enabled, al.last_sync_status, al.last_sync_error,
	al.last_synced_at, al.last_accessed_at, al.created_at, al.updated_at,
	`

const aliasColumnsSuffix = `, NOT ac.enabled,
	COALESCE(arr.revision, 0),
	ac.receive_mode, ac.receiver_id`

const aliasColumns = aliasColumnsPrefix + aliasLatestBusinessMail + aliasColumnsSuffix
const aliasLightColumns = aliasColumnsPrefix + `NULL::bigint` + aliasColumnsSuffix

const aliasFilterJoins = `
	FROM aliases al
	JOIN accounts ac ON ac.id = al.account_id
	LEFT JOIN mail_groups mg ON mg.id = al.group_id`

const aliasJoins = aliasFilterJoins + `
	LEFT JOIN alias_receive_revisions arr ON arr.alias_id = al.id`

type AliasListFilter struct {
	AccountID           *int64
	AccountIDs          []int64
	OnlyEnabledAccounts bool
	Enabled             *bool
	GroupID             *int64
	Ungrouped           bool
	WithLatestMail      bool
	WithoutLatestMail   bool
	PoolEnrollable      bool
	Query               string
	Limit               int
	Offset              int
}

type AliasCountSummary struct {
	ActiveTotal   int `json:"active_total"`
	DisabledTotal int `json:"disabled_total"`
	AllTotal      int `json:"all_total"`
}

type AliasPage struct {
	Items   []domain.Alias
	Total   int
	Summary AliasCountSummary `json:"summary"`
}

// AliasAdminStateUpdate describes the optional administrator-facing alias
// fields that must be applied together. GroupIDPresent distinguishes an
// omitted group from an explicit nil value, which removes the alias from its
// current group.
type AliasAdminStateUpdate struct {
	Label          *string
	Enabled        *bool
	GroupID        *int64
	GroupIDPresent bool
}

func (s *Store) CreateAlias(ctx context.Context, alias domain.Alias) (domain.Alias, error) {
	ctx = WithScopedMailboxInvalidation(ctx)
	credentialMode, err := aliasCredentialMode(alias)
	if err != nil {
		return domain.Alias{}, fmt.Errorf("create alias: %w", err)
	}
	if credentialMode == domain.AliasCredentialModeV2 && s.credentialFactory == nil {
		return domain.Alias{}, errors.New("create alias: v2 credential factory is not configured")
	}
	initialHash, err := provisionalAliasHash(alias.APIKeyHash)
	if err != nil {
		return domain.Alias{}, fmt.Errorf("create alias provisional credential: %w", err)
	}
	now := s.now()
	status := strings.TrimSpace(sanitizePostgresText(alias.LastSyncStatus))
	if status == "" {
		status = domain.SyncStatusPending
	}
	syncError := strings.TrimSpace(sanitizePostgresText(alias.LastSyncError))
	if !alias.Enabled && syncError == domain.AppleAliasConfirmationPending {
		return domain.Alias{}, fmt.Errorf("create alias: reserved confirmation marker: %w", ErrAliasConfirmationPending)
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return domain.Alias{}, fmt.Errorf("begin alias creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	accountVersion, err := s.lockAccountVersionForUpdate(ctx, tx, alias.AccountID)
	if err != nil {
		return domain.Alias{}, fmt.Errorf("lock account for alias creation: %w", err)
	}
	if alias.Enabled {
		if err := s.requireEnabledAliasCapacity(ctx, tx, alias.AccountID); err != nil {
			return domain.Alias{}, fmt.Errorf("create alias: %w", err)
		}
	}
	var groupID any
	if alias.GroupID != nil {
		if *alias.GroupID < 1 {
			return domain.Alias{}, errors.New("create alias: group ID must be positive")
		}
		if err := s.lockMailGroupForMove(ctx, tx, *alias.GroupID); err != nil {
			return domain.Alias{}, fmt.Errorf("create alias: %w", err)
		}
		groupID = *alias.GroupID
	}
	var id int64
	err = s.txQueryRowContext(ctx, tx, `
		INSERT INTO aliases(
			account_id, address, label, group_id, api_key_hash, api_key_prefix, credential_mode, enabled,
			last_sync_status, last_sync_error, last_synced_at,
			last_accessed_at, created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		RETURNING id`,
		alias.AccountID, domain.NormalizeEmail(sanitizePostgresText(alias.Address)),
		strings.TrimSpace(sanitizePostgresText(alias.Label)), groupID,
		initialHash, strings.TrimSpace(sanitizePostgresText(alias.APIKeyPrefix)),
		credentialMode, alias.Enabled,
		status, syncError, nullableTimestamp(alias.LastSyncedAt),
		nullableTimestamp(alias.LastAccessedAt), timestamp(now), timestamp(now),
	).Scan(&id)
	if err != nil {
		return domain.Alias{}, fmt.Errorf("create alias: %w", err)
	}
	// Explicit legacy callers provide an already-established API-key hash and
	// must not be silently rotated as part of the v2 credential setup.
	if s.credentialFactory != nil && credentialMode == domain.AliasCredentialModeV2 {
		material, err := s.installGeneratedAliasCredentialsTx(ctx, tx, id, 1, true)
		if err != nil {
			return domain.Alias{}, fmt.Errorf("create alias credentials: %w", err)
		}
		initialHash = material.APIKeyHash
	}
	if alias.Enabled {
		// Alias membership does not change the mailbox UID stream. Preserve its
		// cursor so a new alias starts at the current position instead of rescanning history.
		if _, err := s.bumpAccountVersionTx(ctx, tx, alias.AccountID, accountVersion); err != nil {
			return domain.Alias{}, fmt.Errorf("advance account version after alias creation: %w", err)
		}
		if err := s.autoEnrollAliasTx(ctx, tx, alias.AccountID, id, false); err != nil {
			return domain.Alias{}, err
		}
	}
	if err := s.commitMailboxScopes(tx, []int64{id}, alias.AccountID, [][]byte{initialHash}); err != nil {
		return domain.Alias{}, fmt.Errorf("commit alias creation: %w", err)
	}
	s.markPoolEnrollDirty()
	s.PublishOperationalEvent("alias_create", "info", alias.AccountID, now)
	return s.getAliasAfterWrite(id)
}

func provisionalAliasHash(existing []byte) ([]byte, error) {
	if len(existing) > 0 {
		return append([]byte(nil), existing...), nil
	}
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return nil, err
	}
	return value, nil
}

func aliasCredentialMode(alias domain.Alias) (string, error) {
	mode := strings.TrimSpace(alias.CredentialMode)
	switch mode {
	case "":
		// Before credential modes existed, Store callers supplied the
		// established API-key hash directly. Treat that shape as legacy so
		// embedded callers keep their original key and mailbox contract. A
		// hash-less call is the unambiguous new-alias shape and therefore v2.
		if len(alias.APIKeyHash) > 0 {
			return domain.AliasCredentialModeLegacy, nil
		}
		return domain.AliasCredentialModeV2, nil
	case domain.AliasCredentialModeV2:
		return domain.AliasCredentialModeV2, nil
	case domain.AliasCredentialModeLegacy:
		if len(alias.APIKeyHash) != 32 {
			return "", errors.New("legacy credential mode requires a 32-byte API key hash")
		}
		return domain.AliasCredentialModeLegacy, nil
	default:
		return "", fmt.Errorf("unsupported credential mode %q", mode)
	}
}

// UpdateAlias updates mutable administrator metadata. Address and account
// ownership are immutable; moving an alias requires deleting and recreating it.
func (s *Store) UpdateAlias(ctx context.Context, alias domain.Alias) (domain.Alias, error) {
	label := strings.TrimSpace(alias.Label)
	enabled := alias.Enabled
	if err := s.updateAliasState(ctx, alias.ID, &label, &enabled, nil, false); err != nil {
		return domain.Alias{}, fmt.Errorf("update alias: %w", err)
	}
	return s.getAliasAfterWrite(alias.ID)
}

func (s *Store) GetAlias(ctx context.Context, id int64) (domain.Alias, error) {
	return scanAlias(s.queryRowContext(ctx,
		`SELECT `+aliasColumns+aliasJoins+` WHERE al.id = ?`, id,
	))
}

func (s *Store) GetAliasLightCached(ctx context.Context, id int64) (domain.Alias, error) {
	if err := ctx.Err(); err != nil {
		return domain.Alias{}, err
	}
	key := mailboxCacheKey{kind: mailboxAliasLightKey, aliasID: id}
	clone := func(a domain.Alias) domain.Alias { return copyMailboxBinding(domain.MailboxBinding{Alias: a}).Alias }
	if cached, _ := s.cachedMailbox(key); cached != nil {
		return clone(cached.(domain.Alias)), nil
	}
	return loadMailboxCold(ctx, s, key, func() (domain.Alias, error) {
		return scanAlias(s.queryRowContext(ctx, `SELECT `+aliasLightColumns+aliasJoins+` WHERE al.id = ?`, id))
	}, clone)
}

func (s *Store) GetAliasByAddress(ctx context.Context, address string) (domain.Alias, error) {
	return scanAlias(s.queryRowContext(ctx,
		`SELECT `+aliasColumns+aliasJoins+` WHERE al.address = ?`,
		domain.NormalizeEmail(sanitizePostgresText(address)),
	))
}

// ListAliases lists all aliases when accountIDs is empty, or aliases for the
// single supplied account ID.
func (s *Store) ListAliases(ctx context.Context, accountIDs ...int64) ([]domain.Alias, error) {
	return s.listAliases(ctx, false, accountIDs...)
}

// ListAliasesPage returns one administrator-facing page and the total number
// of aliases matching the optional primary-account, group, latest-mail, and
// literal substring filters. Query matches alias address and label
// case-insensitively.
func (s *Store) ListAliasesPage(ctx context.Context, filter AliasListFilter) (AliasPage, error) {
	if err := validateListPage(filter.Limit, filter.Offset); err != nil {
		return AliasPage{}, fmt.Errorf("list aliases page: %w", err)
	}
	if filter.WithLatestMail && filter.WithoutLatestMail {
		return AliasPage{}, errors.New("list aliases page: latest-mail filters are mutually exclusive")
	}

	predicates := []string{`COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'`}
	var filterArgs []any
	if filter.OnlyEnabledAccounts {
		predicates = append(predicates, `EXISTS (SELECT 1 FROM accounts ac WHERE ac.id = al.account_id AND ac.enabled = TRUE)`)
	}
	if filter.AccountID != nil {
		if *filter.AccountID < 1 {
			return AliasPage{}, errors.New("list aliases page: account ID must be positive")
		}
		predicates = append(predicates, `al.account_id = ?`)
		filterArgs = append(filterArgs, *filter.AccountID)
	}
	if filter.GroupID != nil {
		if *filter.GroupID < 1 {
			return AliasPage{}, errors.New("list aliases page: group ID must be positive")
		}
		predicates = append(predicates, `al.group_id = ?`)
		filterArgs = append(filterArgs, *filter.GroupID)
	}
	if filter.Ungrouped {
		if filter.GroupID != nil {
			return AliasPage{}, errors.New("list aliases page: group ID and ungrouped filter are mutually exclusive")
		}
		predicates = append(predicates, `al.group_id IS NULL`)
	}
	if filter.WithLatestMail {
		predicates = append(predicates, `EXISTS (SELECT 1`+aliasBusinessMailRows+`)`)
	}
	if filter.WithoutLatestMail {
		predicates = append(predicates, `NOT EXISTS (SELECT 1`+aliasBusinessMailRows+`)`)
	}
	if filter.PoolEnrollable {
		predicates = append(predicates,
			`al.enabled = TRUE`,
			`al.credential_mode = 'v2'`,
			`al.credential_version > 0`,
			`COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'`,
			`EXISTS (SELECT 1 FROM accounts a LEFT JOIN account_mailbox_settings ms ON ms.account_id = a.id WHERE a.id = al.account_id AND a.enabled = TRUE AND COALESCE(ms.mailbox_type, 'icloud') = 'icloud')`,
			`NOT EXISTS (SELECT 1 FROM pool_members pm WHERE pm.alias_id = al.id)`,
			poolUnconsumedAliasSQL,
			poolUnsharedAliasSQL,
		)
	}
	if query := strings.TrimSpace(sanitizePostgresText(filter.Query)); query != "" {
		pattern := "%" + escapeLikePattern(query) + "%"
		predicates = append(predicates, "("+inboxAliasSearchExpression("al.")+" LIKE ? ESCAPE '!' AND (LOWER(al.address) LIKE ? ESCAPE '!' OR LOWER(al.label) LIKE ? ESCAPE '!'))")
		lowerPattern := strings.ToLower(pattern)
		filterArgs = append(filterArgs, lowerPattern, lowerPattern, lowerPattern)
	}

	if filter.AccountIDs != nil {
		if len(filter.AccountIDs) == 0 {
			predicates = append(predicates, "1=0")
		} else {
			marks := make([]string, len(filter.AccountIDs))
			for i, id := range filter.AccountIDs {
				marks[i] = "?"
				filterArgs = append(filterArgs, id)
			}
			predicates = append(predicates, "al.account_id IN ("+strings.Join(marks, ",")+")")
		}
	}
	predicate := " WHERE " + strings.Join(predicates, " AND ")
	var summary AliasCountSummary
	if err := s.queryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN al.enabled = TRUE AND ac.enabled = TRUE THEN 1 ELSE 0 END), 0)`+aliasFilterJoins+predicate, filterArgs...).Scan(&summary.AllTotal, &summary.ActiveTotal); err != nil {
		return AliasPage{}, fmt.Errorf("summarize aliases page: %w", err)
	}
	summary.DisabledTotal = summary.AllTotal - summary.ActiveTotal
	if filter.Enabled != nil {
		if *filter.Enabled {
			predicate += ` AND al.enabled = TRUE AND ac.enabled = TRUE`
		} else {
			predicate += ` AND (al.enabled = FALSE OR ac.enabled = FALSE)`
		}
	}
	total := summary.AllTotal
	if filter.Enabled != nil {
		if *filter.Enabled {
			total = summary.ActiveTotal
		} else {
			total = summary.DisabledTotal
		}
	}

	orderBy := listOrderBy(ctx, "aliases", "al.address, al.id")
	args := append(append([]any{}, filterArgs...), filter.Limit, filter.Offset)
	var query string
	if strings.Contains(orderBy, aliasLatestBusinessMail) {
		sortedOrderBy := strings.ReplaceAll(orderBy, aliasLatestBusinessMail, "lm.latest_received_at")
		query = `WITH latest_mail AS (
			SELECT am.alias_id, MAX(m.internal_date) AS latest_received_at
			FROM alias_messages am JOIN archived_messages m ON m.id = am.message_id
			WHERE ` + aliasBusinessMailSubjectFilter + `
			GROUP BY am.alias_id
		), page_ids AS (
			SELECT al.id` + aliasFilterJoins + ` LEFT JOIN latest_mail lm ON lm.alias_id = al.id` + predicate + ` ORDER BY ` + sortedOrderBy + ` LIMIT ? OFFSET ?
		)
		SELECT ` + aliasColumnsPrefix + `lm.latest_received_at` + aliasColumnsSuffix + aliasJoins +
			` JOIN page_ids pi ON pi.id = al.id LEFT JOIN latest_mail lm ON lm.alias_id = al.id
			ORDER BY ` + sortedOrderBy
	} else {
		query = `WITH page_ids AS (
			SELECT al.id` + aliasFilterJoins + predicate + ` ORDER BY ` + orderBy + ` LIMIT ? OFFSET ?
		), latest_mail AS (
			SELECT am.alias_id, MAX(m.internal_date) AS latest_received_at
			FROM alias_messages am JOIN archived_messages m ON m.id = am.message_id
			WHERE am.alias_id IN (SELECT id FROM page_ids) AND ` + aliasBusinessMailSubjectFilter + `
			GROUP BY am.alias_id
		)
		SELECT ` + aliasColumnsPrefix + `lm.latest_received_at` + aliasColumnsSuffix + aliasJoins +
			` JOIN page_ids pi ON pi.id = al.id LEFT JOIN latest_mail lm ON lm.alias_id = al.id
			ORDER BY ` + orderBy
	}
	rows, err := s.queryContext(ctx, query, args...)
	if err != nil {
		return AliasPage{}, fmt.Errorf("list aliases page: %w", err)
	}
	defer rows.Close()

	aliases := make([]domain.Alias, 0, filter.Limit)
	for rows.Next() {
		alias, err := scanAlias(rows)
		if err != nil {
			return AliasPage{}, err
		}
		aliases = append(aliases, alias)
	}
	if err := rows.Err(); err != nil {
		return AliasPage{}, fmt.Errorf("iterate aliases page: %w", err)
	}
	return AliasPage{Items: aliases, Total: total, Summary: summary}, nil
}

func (s *Store) ListAliasesByAccount(ctx context.Context, accountID int64) ([]domain.Alias, error) {
	return s.ListAliases(ctx, accountID)
}

// ListEnabledAliasesByAccount returns the active aliases used by mailbox sync.
// Keeping this query separate preserves the administrator-facing list while
// allowing PostgreSQL to use the enabled-alias partial index.
func (s *Store) ListEnabledAliasesByAccount(ctx context.Context, accountID int64) ([]domain.Alias, error) {
	return s.listAliases(ctx, true, accountID)
}

func (s *Store) listAliases(ctx context.Context, enabledOnly bool, accountIDs ...int64) ([]domain.Alias, error) {
	if len(accountIDs) > 1 {
		return nil, fmt.Errorf("list aliases: expected at most one account id")
	}
	query := `SELECT ` + aliasLightColumns + aliasJoins
	var args []any
	var predicates []string
	if len(accountIDs) == 1 {
		predicates = append(predicates, `al.account_id = ?`)
		args = append(args, accountIDs[0])
	}
	if enabledOnly {
		predicates = append(predicates, `al.enabled = TRUE`)
	}
	predicates = append(predicates, `COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'`)
	if len(predicates) > 0 {
		query += ` WHERE ` + strings.Join(predicates, ` AND `)
	}
	query += ` ORDER BY al.address, al.id`

	rows, err := s.queryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list aliases: %w", err)
	}
	defer rows.Close()

	var aliases []domain.Alias
	for rows.Next() {
		alias, err := scanAlias(rows)
		if err != nil {
			return nil, err
		}
		aliases = append(aliases, alias)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate aliases: %w", err)
	}
	return aliases, nil
}

func (s *Store) DeleteAlias(ctx context.Context, id int64) error {
	ctx = WithScopedMailboxInvalidation(ctx)
	var accountID int64
	var enabled bool
	var lastSyncError string
	if err := s.queryRowContext(ctx,
		`SELECT account_id, enabled, last_sync_error FROM aliases WHERE id = ?`, id,
	).Scan(&accountID, &enabled, &lastSyncError); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		return fmt.Errorf("read alias account before delete: %w", err)
	}
	if !enabled && lastSyncError == domain.AppleAliasConfirmationPending {
		return fmt.Errorf("delete alias: %w", ErrAliasConfirmationPending)
	}

	tx, err := s.poolTx(ctx)
	if err != nil {
		return fmt.Errorf("begin alias deletion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	accountVersion, err := s.lockAccountVersionForUpdate(ctx, tx, accountID)
	if err != nil {
		return fmt.Errorf("lock alias account before delete: %w", err)
	}
	var currentEnabled bool
	var currentLastSyncError string
	if err := s.txQueryRowContext(ctx, tx,
		`SELECT enabled, last_sync_error FROM aliases WHERE id = ? AND account_id = ?`, id, accountID,
	).Scan(&currentEnabled, &currentLastSyncError); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		return fmt.Errorf("read alias state before delete: %w", err)
	}
	if !currentEnabled && currentLastSyncError == domain.AppleAliasConfirmationPending {
		return fmt.Errorf("delete alias: %w", ErrAliasConfirmationPending)
	}
	if err := s.closeDeletedAliasPoolLeasesTx(ctx, tx, id); err != nil {
		return fmt.Errorf("close deleted alias leases: %w", err)
	}
	result, err := s.txExecContext(ctx, tx,
		`DELETE FROM aliases WHERE id = ? AND account_id = ?`, id, accountID,
	)
	if err != nil {
		return fmt.Errorf("delete alias: %w", err)
	}
	if err := requireAffected(result, "alias"); err != nil {
		return err
	}
	if currentEnabled {
		if _, err := s.bumpAccountVersionTx(ctx, tx, accountID, accountVersion); err != nil {
			return fmt.Errorf("advance account version after alias delete: %w", err)
		}
	}
	if err := s.commitMailboxScopes(tx, []int64{id}, accountID, nil); err != nil {
		return fmt.Errorf("commit alias deletion: %w", err)
	}
	return nil
}

// Fence both reads already in flight and reads started while COMMIT was pending.
func (s *Store) commitMailboxScopes(tx *sql.Tx, aliases []int64, accountID int64, newHashes [][]byte) error {
	accounts := []int64{accountID}
	s.InvalidateRotatedAliases(aliases, accounts, nil, newHashes)
	defer s.InvalidateRotatedAliases(aliases, accounts, nil, newHashes)
	return tx.Commit()
}

func (s *Store) getAliasAfterWrite(id int64) (domain.Alias, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.GetAlias(ctx, id)
}

type aliasAccessWriter struct {
	mu         sync.Mutex
	pending    map[int64]int64
	recent     map[int64]int64
	stop, done chan struct{}
	closed     bool
	err        error
}

func (s *Store) TouchAliasAccess(ctx context.Context, id int64, accessedAt time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if id <= 0 {
		return ErrNotFound
	}
	if s == nil || s.db == nil {
		return sql.ErrConnDone
	}
	w := &s.aliasAccess
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return sql.ErrConnDone
	}
	if w.stop == nil {
		w.stop, w.done = make(chan struct{}), make(chan struct{})
		w.pending, w.recent = make(map[int64]int64), make(map[int64]int64)
		go s.runAliasAccessWriter()
	}
	ts := timestamp(accessedAt)
	if prev, ok := w.pending[id]; ok {
		w.pending[id] = max(prev, ts)
	} else if last, ok := w.recent[id]; !ok || ts >= last+int64(time.Minute) {
		w.pending[id] = ts
	}
	return nil
}

func (s *Store) runAliasAccessWriter() {
	w := &s.aliasAccess
	defer close(w.done)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			_ = s.flushAliasAccess()
		case <-w.stop:
			w.err = s.flushAliasAccess()
			return
		}
	}
}

func (s *Store) closeAliasAccessWriter() error {
	w := &s.aliasAccess
	w.mu.Lock()
	if !w.closed && w.stop != nil {
		close(w.stop)
	}
	w.closed = true
	done := w.done
	w.mu.Unlock()
	if done != nil {
		<-done
	}
	return w.err
}

func (s *Store) flushAliasAccess() error {
	w := &s.aliasAccess
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	cutoff := timestamp(now().Add(-time.Minute))
	w.mu.Lock()
	for id, last := range w.recent {
		if last <= cutoff {
			delete(w.recent, id)
		}
	}
	if len(w.pending) == 0 {
		w.mu.Unlock()
		return nil
	}
	pending := w.pending
	w.pending = make(map[int64]int64)
	ids := make([]int64, 0, len(pending))
	for id, ts := range pending {
		ids = append(ids, id)
		w.recent[id] = ts
	}
	w.mu.Unlock()
	slices.Sort(ids)
	ctx, cancel := context.WithTimeout(WithScopedMailboxInvalidation(context.Background()), 5*time.Second)
	defer cancel()
	for len(ids) > 0 {
		n := min(len(ids), 512)
		var query strings.Builder
		query.WriteString(`UPDATE aliases SET last_accessed_at = GREATEST(aliases.last_accessed_at, v.ts) FROM (VALUES `)
		args := make([]any, 0, 2*n)
		for i, id := range ids[:n] {
			if i > 0 {
				query.WriteByte(',')
			}
			fmt.Fprintf(&query, "($%d::bigint,$%d::bigint)", 2*i+1, 2*i+2)
			args = append(args, id, pending[id])
		}
		query.WriteString(`) AS v(id, ts) WHERE aliases.id = v.id AND (aliases.last_accessed_at IS NULL OR aliases.last_accessed_at < v.ts)`)
		if _, err := s.execContext(ctx, query.String(), args...); err != nil {
			w.mu.Lock()
			for _, id := range ids {
				w.pending[id] = max(w.pending[id], pending[id])
			}
			w.mu.Unlock()
			return fmt.Errorf("flush alias access: %w", err)
		}
		ids = ids[n:]
	}
	return nil
}

// UpdateAliasAdminState applies label, enabled state and group in one transaction.
func (s *Store) UpdateAliasAdminState(
	ctx context.Context,
	id int64,
	update AliasAdminStateUpdate,
) (domain.Alias, error) {
	if update.Label == nil && update.Enabled == nil && !update.GroupIDPresent {
		return domain.Alias{}, errors.New("update alias admin state: no changes requested")
	}
	if err := s.updateAliasState(
		ctx,
		id,
		update.Label,
		update.Enabled,
		update.GroupID,
		update.GroupIDPresent,
	); err != nil {
		return domain.Alias{}, fmt.Errorf("update alias admin state: %w", err)
	}
	return s.getAliasAfterWrite(id)
}

func (s *Store) updateAliasState(
	ctx context.Context,
	id int64,
	label *string,
	enabled *bool,
	groupID *int64,
	groupIDPresent bool,
) error {
	ctx = WithScopedMailboxInvalidation(ctx)
	if groupIDPresent && groupID != nil && *groupID < 1 {
		return errors.New("group ID must be positive")
	}
	var accountID int64
	if err := s.queryRowContext(ctx,
		`SELECT account_id FROM aliases WHERE id = ?`, id,
	).Scan(&accountID); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		return fmt.Errorf("read alias account: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	accountVersion, err := s.lockAccountVersionForUpdate(ctx, tx, accountID)
	if err != nil {
		return fmt.Errorf("lock alias account: %w", err)
	}

	var currentEnabled bool
	var lastSyncError string
	if err := s.txQueryRowContext(ctx, tx,
		`SELECT enabled, last_sync_error FROM aliases WHERE id = ? AND account_id = ?`, id, accountID,
	).Scan(&currentEnabled, &lastSyncError); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		return fmt.Errorf("read alias state: %w", err)
	}
	if groupIDPresent && groupID != nil {
		if err := s.lockMailGroupForMove(ctx, tx, *groupID); err != nil {
			return err
		}
	}
	if !currentEnabled && lastSyncError == domain.AppleAliasConfirmationPending &&
		(label != nil || (enabled != nil && *enabled)) {
		return ErrAliasConfirmationPending
	}
	targetEnabled := currentEnabled
	if enabled != nil {
		targetEnabled = *enabled
	}
	reenabled := targetEnabled && !currentEnabled
	clearReservedMarker := enabled != nil && !targetEnabled && currentEnabled && lastSyncError == domain.AppleAliasConfirmationPending
	if reenabled {
		if err := s.requireEnabledAliasCapacity(ctx, tx, accountID); err != nil {
			return err
		}
	}
	if targetEnabled != currentEnabled || label != nil {
		if _, err := s.bumpAccountVersionTx(ctx, tx, accountID, accountVersion); err != nil {
			return fmt.Errorf("advance account version after alias state change: %w", err)
		}
	}

	updates := make([]string, 0, 6)
	args := make([]any, 0, 8)
	if label != nil {
		updates = append(updates, "label = ?")
		args = append(args, strings.TrimSpace(sanitizePostgresText(*label)))
	}
	if enabled != nil {
		updates = append(updates, "enabled = ?")
		args = append(args, targetEnabled)
	}
	if groupIDPresent {
		var value any
		if groupID != nil {
			value = *groupID
		}
		updates = append(updates, "group_id = ?")
		args = append(args, value)
	}
	if reenabled {
		updates = append(updates,
			"last_sync_status = ?",
			"last_sync_error = ''",
			"last_synced_at = NULL",
		)
		args = append(args, domain.SyncStatusPending)
	} else if clearReservedMarker {
		updates = append(updates, "last_sync_error = ''")
	}
	updates = append(updates, "updated_at = ?")
	args = append(args, timestamp(s.now()), id)
	result, err := s.txExecContext(ctx, tx,
		`UPDATE aliases SET `+strings.Join(updates, ", ")+` WHERE id = ?`, args...,
	)
	if err != nil {
		return fmt.Errorf("write alias: %w", err)
	}
	if err := requireAffected(result, "alias"); err != nil {
		return err
	}

	if err := s.commitMailboxScopes(tx, []int64{id}, accountID, nil); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	s.markPoolEnrollDirty()
	return nil
}

func (s *Store) requireEnabledAliasCapacity(ctx context.Context, tx *sql.Tx, accountID int64) error {
	state, err := s.readAccountMailboxStateTx(ctx, tx, accountID)
	if err != nil {
		return fmt.Errorf("read account mailbox before alias capacity check: %w", err)
	}
	if !mailboxHasEnabledAliasLimit(state.MailboxType) {
		return nil
	}

	count, err := s.countAliasCreationOccupancyTx(ctx, tx, accountID)
	if err != nil {
		return fmt.Errorf("count enabled and confirmation-pending aliases: %w", err)
	}
	if count >= domain.MaxEnabledAliasesPerAccount {
		return ErrAliasLimit
	}
	return nil
}

func mailboxHasEnabledAliasLimit(mailboxType string) bool {
	return domain.NormalizeMailboxType(mailboxType) != domain.MailboxTypeCustom
}

type aliasRowFields struct {
	alias                                          domain.Alias
	enabled                                        bool
	groupID                                        sql.NullInt64
	mailboxUIDValidity, mailboxUIDNext             int64
	lastSyncedAt, lastAccessedAt, latestReceivedAt sql.NullInt64
	createdAt, updatedAt                           int64
}

func (r *aliasRowFields) destinations() []any {
	return []any{
		&r.alias.ID, &r.alias.AccountID, &r.alias.AccountEmail, &r.alias.Address, &r.alias.Label,
		&r.groupID, &r.alias.GroupName,
		&r.alias.APIKeyHash, &r.alias.APIKeyPrefix, &r.alias.CredentialMode, &r.alias.CredentialCiphertext,
		&r.alias.IMAPPasswordHash, &r.alias.OAuthClientID, &r.alias.RefreshTokenHash,
		&r.alias.CredentialVersion, &r.mailboxUIDValidity, &r.mailboxUIDNext,
		&r.enabled, &r.alias.LastSyncStatus,
		&r.alias.LastSyncError, &r.lastSyncedAt, &r.lastAccessedAt,
		&r.createdAt, &r.updatedAt, &r.latestReceivedAt, &r.alias.AccountDisabled,
		&r.alias.ReceiveRevision,
		&r.alias.AccountReceiveMode, &r.alias.AccountReceiverID,
	}
}

func scanAlias(scanner rowScanner) (domain.Alias, error) {
	var row aliasRowFields
	return row.finish(scanner.Scan(row.destinations()...))
}

func (r *aliasRowFields) finish(err error) (domain.Alias, error) {
	if err != nil {
		if err == sql.ErrNoRows {
			return domain.Alias{}, ErrNotFound
		}
		return domain.Alias{}, fmt.Errorf("scan alias: %w", err)
	}
	r.alias.Enabled = r.enabled
	r.alias.AccountReceiveMode = domain.NormalizeReceiveMode(r.alias.AccountReceiveMode)
	if r.groupID.Valid {
		value := r.groupID.Int64
		if value < 1 {
			return domain.Alias{}, fmt.Errorf("scan alias: invalid group ID")
		}
		r.alias.GroupID = &value
	}
	if r.mailboxUIDValidity < 1 || r.mailboxUIDValidity > int64(^uint32(0)) ||
		r.mailboxUIDNext < 1 || r.mailboxUIDNext > int64(^uint32(0)) {
		return domain.Alias{}, fmt.Errorf("scan alias: invalid mailbox UID state")
	}
	r.alias.MailboxUIDValidity = uint32(r.mailboxUIDValidity)
	r.alias.MailboxUIDNext = uint32(r.mailboxUIDNext)
	r.alias.LastSyncedAt = timePtr(r.lastSyncedAt)
	r.alias.LastAccessedAt = timePtr(r.lastAccessedAt)
	r.alias.CreatedAt = timeFromTimestamp(r.createdAt)
	r.alias.UpdatedAt = timeFromTimestamp(r.updatedAt)
	r.alias.LatestReceivedAt = timePtr(r.latestReceivedAt)
	return r.alias, nil
}
