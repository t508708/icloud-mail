package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

const accountBaseColumns = `
	a.id, a.receiver_id, a.receiver_migrated, a.name, a.email, a.account_role, a.apple_login_id, a.receive_mode, a.imap_host, a.imap_port, a.imap_username,
	a.password_ciphertext, a.enabled, a.last_sync_status, a.last_sync_error,
	a.last_synced_at, a.created_at, a.updated_at,`

const accountTrailingColumns = `
	COALESCE(ams.mailbox_type, 'icloud') AS mailbox_type,
	COALESCE(ams.email_suffix, '') AS email_suffix,
	COALESCE(ams.updated_at, 0),
	COALESCE(amt.updated_at, 0),
	COALESCE(ap.enabled, FALSE),
	COALESCE(ap.endpoint_ciphertext, ''),
	COALESCE(ap.upstream_ciphertext, ''),
	COALESCE(ap.revision, 0),
	COALESCE(hfs.identity_digest, ''),
	COALESCE(hfs.known, FALSE),
	COALESCE(hfs.refreshed_at, 0),
	COALESCE(hfs.selected_forward_to, ''),
	COALESCE(hfs.forward_to_emails_json, '[]')`

const accountColumns = accountBaseColumns + `
	COALESCE(acnt.alias_count, 0) AS alias_count,
	COALESCE(acnt.disabled_alias_count, 0) AS disabled_alias_count,` + accountTrailingColumns

const accountListColumns = accountBaseColumns + `
	COALESCE(acnt.alias_count, 0) AS alias_count,
	COALESCE(acnt.disabled_alias_count, 0) AS disabled_alias_count,` + accountTrailingColumns

const accountLightColumns = accountBaseColumns + `
	0 AS alias_count,
	0 AS disabled_alias_count,` + accountTrailingColumns

const accountJoins = `
	FROM accounts a` + accountExtraJoins + accountAliasCountJoin

const accountListJoins = `
	FROM accounts a` + accountExtraJoins + `
	LEFT JOIN (
		SELECT account_id,
		       COALESCE(SUM(CASE WHEN enabled = TRUE THEN 1 ELSE 0 END), 0) AS alias_count,
		       COALESCE(SUM(CASE WHEN enabled = FALSE THEN 1 ELSE 0 END), 0) AS disabled_alias_count
		FROM aliases
		WHERE COALESCE(last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'
		GROUP BY account_id
	) acnt ON acnt.account_id = a.id`

const accountExtraJoins = `
	LEFT JOIN account_mailbox_settings ams ON ams.account_id = a.id
	LEFT JOIN account_mail_transports amt ON amt.account_id = a.id
	LEFT JOIN account_proxy_configs ap ON ap.account_id = a.id
	LEFT JOIN hme_forwarding_snapshots hfs ON hfs.account_id = a.id`

const accountAliasCountJoin = `
	LEFT JOIN LATERAL (
		SELECT COALESCE(SUM(CASE WHEN al.enabled = TRUE THEN 1 ELSE 0 END), 0) AS alias_count,
		       COALESCE(SUM(CASE WHEN al.enabled = FALSE THEN 1 ELSE 0 END), 0) AS disabled_alias_count
		FROM aliases al
		WHERE al.account_id = a.id AND COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'
	) acnt ON TRUE`

type AccountListFilter struct {
	AccountRole string
	MailboxType string
	Query       string
	Limit       int
	Offset      int
}

type AccountPage struct {
	Items []domain.Account
	Total int
}

const maxListPageLimit = 1000

var ErrInvalidAccountRole = errors.New("invalid account role")

func (s *Store) GetAccount(ctx context.Context, id int64) (domain.Account, error) {
	return scanAccount(s.queryRowContext(ctx,
		`SELECT `+accountColumns+accountJoins+` WHERE a.id = ?`, id,
	))
}

func (s *Store) GetAccountLightCached(ctx context.Context, id int64) (domain.Account, error) {
	if err := ctx.Err(); err != nil {
		return domain.Account{}, err
	}
	key := mailboxCacheKey{kind: mailboxAccountLightKey, aliasID: id}
	clone := func(a domain.Account) domain.Account {
		return copyMailboxBinding(domain.MailboxBinding{Account: a}).Account
	}
	if cached, _ := s.cachedMailbox(key); cached != nil {
		return clone(cached.(domain.Account)), nil
	}
	return loadMailboxCold(ctx, s, key, func() (domain.Account, error) {
		return scanAccount(s.queryRowContext(ctx, `SELECT `+accountLightColumns+` FROM accounts a`+accountExtraJoins+` WHERE a.id = ?`, id))
	}, clone)
}

// Cache only the aggregate, never account status, credentials or routing data.
type accountListCounts struct {
	epoch uint64
	until time.Time
	byID  map[int64][2]int
}

func (s *Store) cachedAccountCounts() (*accountListCounts, uint64) {
	e := s.mailboxCache.shared
	if !e.isListening() {
		return nil, 0
	}
	epoch := e.aliasCountEpoch.Load()
	if counts := s.mailboxCache.counts.Load(); counts != nil && counts.epoch == epoch && time.Now().Before(counts.until) {
		return counts, epoch
	}
	return nil, epoch
}

func (s *Store) GetAccountByEmail(ctx context.Context, email string) (domain.Account, error) {
	return scanAccount(s.queryRowContext(ctx,
		`SELECT `+accountColumns+accountJoins+` WHERE a.email = ?`,
		domain.NormalizeEmail(sanitizePostgresText(email)),
	))
}

func (s *Store) ListAccounts(ctx context.Context) ([]domain.Account, error) {
	return s.listAccounts(ctx, false)
}

// ListAccountsPage returns one administrator-facing page and the total number
// of accounts matching Query. Query is a case-insensitive literal substring
// match against account email, custom suffix, and name.
func (s *Store) ListAccountsPage(ctx context.Context, filter AccountListFilter) (AccountPage, error) {
	if filter.AccountRole != "" && !domain.ValidAccountRole(filter.AccountRole) {
		return AccountPage{}, ErrInvalidAccountRole
	}
	if err := validateListPage(filter.Limit, filter.Offset); err != nil {
		return AccountPage{}, fmt.Errorf("list accounts page: %w", err)
	}

	predicate := ""
	var filterArgs []any
	if query := strings.TrimSpace(sanitizePostgresText(filter.Query)); query != "" {
		pattern := "%" + escapeLikePattern(query) + "%"
		predicate = ` WHERE (
			LOWER(a.email) LIKE LOWER(?) ESCAPE '!'
			OR LOWER(a.name) LIKE LOWER(?) ESCAPE '!'
			OR LOWER(COALESCE(ams.email_suffix, '')) LIKE LOWER(?) ESCAPE '!'
		)`
		filterArgs = append(filterArgs, pattern, pattern, pattern)
	}
	if filter.AccountRole != "" {
		if predicate == "" {
			predicate = " WHERE a.account_role = ?"
		} else {
			predicate += " AND a.account_role = ?"
		}
		filterArgs = append(filterArgs, filter.AccountRole)
	}
	if mt := strings.ToLower(strings.TrimSpace(sanitizePostgresText(filter.MailboxType))); mt != "" {
		if predicate == "" {
			predicate = " WHERE COALESCE(NULLIF(LOWER(TRIM(ams.mailbox_type)), ''), 'icloud') = ?"
		} else {
			predicate += " AND COALESCE(NULLIF(LOWER(TRIM(ams.mailbox_type)), ''), 'icloud') = ?"
		}
		filterArgs = append(filterArgs, mt)
	}

	var total int
	if err := s.queryRowContext(ctx,
		`SELECT COUNT(*) FROM accounts a LEFT JOIN account_mailbox_settings ams ON ams.account_id = a.id`+predicate,
		filterArgs...,
	).Scan(&total); err != nil {
		return AccountPage{}, fmt.Errorf("count accounts page: %w", err)
	}

	// The cold path counts via the covering index only after LIMIT/OFFSET.
	counts, _ := s.cachedAccountCounts()
	columns, countJoin := accountListColumns, accountAliasCountJoin
	if counts != nil {
		columns, countJoin = accountLightColumns, ""
	}
	pageIDs := `WITH page_ids AS MATERIALIZED (
		SELECT a.id FROM accounts a
		LEFT JOIN account_mailbox_settings ams ON ams.account_id = a.id` + predicate +
		` ORDER BY CASE WHEN a.account_role = 'primary' THEN 0 ELSE 1 END, a.id ASC LIMIT ? OFFSET ?
	)
	SELECT ` + columns + ` FROM page_ids pi JOIN accounts a ON a.id = pi.id` + accountExtraJoins + countJoin +
		` ORDER BY CASE WHEN a.account_role = 'primary' THEN 0 ELSE 1 END, a.id ASC`
	args := append(append([]any{}, filterArgs...), filter.Limit, filter.Offset)
	rows, err := s.queryContext(ctx, pageIDs, args...)
	if err != nil {
		return AccountPage{}, fmt.Errorf("list accounts page: %w", err)
	}
	defer rows.Close()

	accounts := make([]domain.Account, 0, filter.Limit)
	for rows.Next() {
		account, err := scanAccount(rows)
		if err != nil {
			return AccountPage{}, err
		}
		if counts != nil {
			pair := counts.byID[account.ID]
			account.AliasCount, account.DisabledAliasCount = pair[0], pair[1]
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return AccountPage{}, fmt.Errorf("iterate accounts page: %w", err)
	}
	return AccountPage{Items: accounts, Total: total}, nil
}

func (s *Store) ListEnabledAccounts(ctx context.Context) ([]domain.Account, error) {
	return s.listAccounts(ctx, true)
}

func (s *Store) listAccounts(ctx context.Context, enabledOnly bool) ([]domain.Account, error) {
	var query string
	counts, epoch := s.cachedAccountCounts()
	if enabledOnly {
		// Syncer polling only needs account & transport metadata; skipping alias
		// aggregation avoids scanning aliases every sync cycle.
		query = `SELECT ` + accountLightColumns + ` FROM accounts a` + accountExtraJoins + ` WHERE a.enabled = TRUE`
	} else if counts != nil {
		query = `SELECT ` + accountLightColumns + ` FROM accounts a` + accountExtraJoins
	} else {
		query = `SELECT ` + accountListColumns + accountListJoins
	}
	query += ` ORDER BY CASE WHEN a.account_role = 'primary' THEN 0 ELSE 1 END, a.id ASC`
	rows, err := s.queryContext(ctx,
		query,
	)
	if err != nil {
		return nil, fmt.Errorf("list accounts: %w", err)
	}
	defer rows.Close()

	var accounts []domain.Account
	for rows.Next() {
		account, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		if !enabledOnly && counts != nil {
			pair := counts.byID[account.ID]
			account.AliasCount, account.DisabledAliasCount = pair[0], pair[1]
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate accounts: %w", err)
	}
	if !enabledOnly && counts == nil && s.mailboxCache.shared.isListening() && s.mailboxCache.shared.aliasCountEpoch.Load() == epoch {
		byID := make(map[int64][2]int, len(accounts))
		for _, a := range accounts {
			byID[a.ID] = [2]int{a.AliasCount, a.DisabledAliasCount}
		}
		s.mailboxCache.counts.Store(&accountListCounts{epoch: epoch, until: time.Now().Add(5 * time.Second), byID: byID})
	}
	return accounts, nil
}

func validateListPage(limit, offset int) error {
	if limit < 1 {
		return errors.New("limit must be positive")
	}
	if limit > maxListPageLimit {
		return fmt.Errorf("limit must not exceed %d", maxListPageLimit)
	}
	if offset < 0 {
		return errors.New("offset must not be negative")
	}
	return nil
}

func escapeLikePattern(value string) string {
	return strings.NewReplacer(
		"!", "!!",
		"%", "!%",
		"_", "!_",
	).Replace(value)
}

type accountRowFields struct {
	account                domain.Account
	proxy                  domain.AccountProxyConfig
	enabled                bool
	lastSyncedAt           sql.NullInt64
	createdAt, updatedAt   int64
	hmeDigest              string
	hmeKnown               bool
	hmeRefreshedAt         int64
	hmeSelectedForwardTo   string
	hmeForwardToEmailsJSON string
}

func (r *accountRowFields) destinations() []any {
	return []any{
		&r.account.ID, &r.account.ReceiverID, &r.account.ReceiverMigrated, &r.account.Name, &r.account.Email, &r.account.AccountRole, &r.account.AppleLoginID, &r.account.ReceiveMode, &r.account.IMAPHost, &r.account.IMAPPort,
		&r.account.IMAPUsername, &r.account.PasswordCiphertext, &r.enabled,
		&r.account.LastSyncStatus, &r.account.LastSyncError, &r.lastSyncedAt,
		&r.createdAt, &r.updatedAt, &r.account.AliasCount, &r.account.DisabledAliasCount,
		&r.account.MailboxType, &r.account.EmailSuffix,
		&r.account.MailboxConfigVersion, &r.account.MailTransportVersion,
		&r.proxy.Enabled, &r.proxy.EndpointCiphertext, &r.proxy.UpstreamCiphertext, &r.proxy.Revision,
		&r.hmeDigest, &r.hmeKnown, &r.hmeRefreshedAt,
		&r.hmeSelectedForwardTo, &r.hmeForwardToEmailsJSON,
	}
}

func scanAccount(scanner rowScanner) (domain.Account, error) {
	var row accountRowFields
	return row.finish(scanner.Scan(row.destinations()...))
}

func (r *accountRowFields) finish(err error) (domain.Account, error) {
	if err != nil {
		if err == sql.ErrNoRows {
			return domain.Account{}, ErrNotFound
		}
		return domain.Account{}, fmt.Errorf("scan account: %w", err)
	}
	r.account.Enabled = r.enabled
	r.account.LastSyncedAt = timePtr(r.lastSyncedAt)
	r.account.CreatedAt = timeFromTimestamp(r.createdAt)
	r.account.UpdatedAt = timeFromTimestamp(r.updatedAt)
	r.account.MailboxType = domain.NormalizeMailboxType(r.account.MailboxType)
	r.account.Proxy = &r.proxy
	if r.hmeKnown && r.hmeDigest == HMEForwardingIdentityDigest(r.account) {
		if r.hmeRefreshedAt > 0 {
			refreshedAt := timeFromTimestamp(r.hmeRefreshedAt)
			r.account.HMEDirectorySynced = true
			r.account.HMEDirectorySyncedAt = &refreshedAt
		}
		candidates := make([]string, 0, 4)
		if r.hmeSelectedForwardTo != "" {
			candidates = append(candidates, r.hmeSelectedForwardTo)
		}
		if r.hmeForwardToEmailsJSON != "" {
			var list []string
			if jsonErr := json.Unmarshal([]byte(r.hmeForwardToEmailsJSON), &list); jsonErr == nil {
				candidates = append(candidates, list...)
			}
		}
		r.account.DirectDeliveryEmails = domain.MergeDirectDeliveryEmails(r.account.DirectDeliveryEmails, candidates...)
	}
	if r.account.MailboxType == domain.MailboxTypeCustom {
		if suffix, suffixErr := domain.NormalizeEmailSuffix(r.account.EmailSuffix); suffixErr == nil {
			r.account.EmailSuffix = suffix
		}
	} else {
		r.account.EmailSuffix = ""
	}
	return r.account, nil
}

type accountMailboxState struct {
	Enabled      bool
	MailboxType  string
	EmailSuffix  string
	Email        string
	IMAPUsername string
}

func (s *Store) getAccountAfterWrite(id int64) (domain.Account, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.GetAccount(ctx, id)
}
