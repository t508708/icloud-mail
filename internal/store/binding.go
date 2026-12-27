package store

import (
	"context"
	"strings"

	"icloud-api/internal/domain"
)

const mailboxIdentityAliasColumns = `
	al.id, al.account_id, ac.email, al.address, al.label,
	al.group_id, '', al.api_key_hash,
	al.api_key_prefix, al.credential_mode, al.credential_ciphertext, al.imap_password_hash,
	al.oauth_client_id, al.refresh_token_hash, al.credential_version,
	al.mailbox_uid_validity, al.mailbox_uid_next,
	al.enabled, al.last_sync_status, al.last_sync_error,
	al.last_synced_at, al.last_accessed_at, al.created_at, al.updated_at,
	NULL, NOT ac.enabled, 0,
	ac.receive_mode, ac.receiver_id`

const mailboxIdentityAccountColumns = `
	a.id, a.receiver_id, a.receiver_migrated, a.name, a.email, a.account_role, a.apple_login_id, a.receive_mode, a.imap_host, a.imap_port, a.imap_username,
	a.password_ciphertext, a.enabled, a.last_sync_status, a.last_sync_error,
	a.last_synced_at, a.created_at, a.updated_at,
	0, 0, 'icloud', '', 0, 0, FALSE, '', '', 0, '', FALSE, 0, '', '[]'`

// Disabled records are returned so the HTTP layer can apply a uniform policy.
func (s *Store) GetMailboxBindingByAPIKeyHash(
	ctx context.Context,
	apiKeyHash []byte,
) (domain.MailboxBinding, error) {
	return s.mailboxByAPIKeyHash(ctx, apiKeyHash, true)
}

// GetMailboxIdentityByAPIKeyHash resolves credentials and ownership without
// loading a message snapshot or aggregating the archive.
func (s *Store) GetMailboxIdentityByAPIKeyHash(ctx context.Context, apiKeyHash []byte) (domain.MailboxBinding, error) {
	return s.mailboxByAPIKeyHash(ctx, apiKeyHash, false)
}

func (s *Store) mailboxByAPIKeyHash(ctx context.Context, apiKeyHash []byte, includeMessage bool) (domain.MailboxBinding, error) {
	if len(apiKeyHash) == 0 {
		return domain.MailboxBinding{}, ErrNotFound
	}
	key := mailboxCacheKey{kind: mailboxIdentityKey, hash: string(apiKeyHash)}
	query := mailboxIdentityQuery
	if includeMessage {
		key.kind = mailboxBindingKey
		query = mailboxBindingQuery
	}
	if err := ctx.Err(); err != nil {
		return domain.MailboxBinding{}, err
	}
	cached, token := s.cachedMailbox(key)
	if cached != nil {
		return copyMailboxBinding(cached.(domain.MailboxBinding)), nil
	}
	binding, err := s.readMailboxBinding(ctx, query, apiKeyHash, includeMessage)
	if err == nil && s.mailboxCache.cacheable(key) && (binding.Message == nil || len(binding.Message.HTMLBody)+len(binding.Message.TextBody) <= 64<<10) {
		s.mailboxCache.put(key, token, copyMailboxBinding(binding))
	}
	return binding, err
}

const mailboxJoin = ` FROM aliases al JOIN accounts a ON a.id = al.account_id`
const mailboxDetailsJoin = mailboxJoin + accountExtraJoins + accountAliasCountJoin +
	` LEFT JOIN mail_groups mg ON mg.id = al.group_id` +
	` LEFT JOIN alias_receive_revisions arr ON arr.alias_id = al.id`

var (
	mailboxIdentityQuery = `SELECT ` +
		strings.ReplaceAll(mailboxIdentityAliasColumns, "ac.", "a.") + ", " + mailboxIdentityAccountColumns +
		mailboxJoin + ` WHERE al.api_key_hash = $1`
	mailboxDetailsColumns = `SELECT ` +
		strings.ReplaceAll(aliasColumns, "ac.", "a.") + ", " + accountColumns
	mailboxBindingQuery = mailboxDetailsColumns + `,
		COALESCE(l.alias_id,0), COALESCE(l.uid_validity,0), COALESCE(l.uid,0), COALESCE(l.message_id,''),
		COALESCE(l.internal_date,0), l.header_date, COALESCE(l.from_json,'[]'), COALESCE(l.to_json,'[]'),
		COALESCE(l.cc_json,'[]'), COALESCE(l.subject,''), COALESCE(l.text_body,''), COALESCE(l.html_body,''),
		COALESCE(l.attachments_json,'[]'), COALESCE(l.body_truncated,FALSE), COALESCE(l.synced_at,0)` +
		mailboxDetailsJoin + ` LEFT JOIN latest_messages l ON l.alias_id=al.id WHERE al.api_key_hash = $1`
)

// Reuse the message decoders when a query projects extra columns first.
type mailboxRow struct {
	rowScanner
	prefix []any
}

func (r mailboxRow) Scan(dest ...any) error {
	return r.rowScanner.Scan(append(r.prefix, dest...)...)
}

func (s *Store) readMailboxBinding(ctx context.Context, query string, arg any, includeMessage bool) (domain.MailboxBinding, error) {
	var alias aliasRowFields
	var account accountRowFields
	var binding domain.MailboxBinding
	dest := append(alias.destinations(), account.destinations()...)
	row := s.queryRowContext(ctx, query, arg)
	if includeMessage {
		message, err := scanLatestMessage(mailboxRow{row, dest})
		if err != nil {
			return domain.MailboxBinding{}, err
		}
		if message.AliasID != 0 {
			binding.Message = &message
		}
	} else if err := row.Scan(dest...); err != nil {
		return domain.MailboxBinding{}, err
	}
	var err error
	if binding.Alias, err = alias.finish(nil); err != nil {
		return domain.MailboxBinding{}, err
	}
	if binding.Account, err = account.finish(nil); err != nil {
		return domain.MailboxBinding{}, err
	}
	return binding, nil
}

func (s *Store) GetMailboxBindingByOAuthClientID(ctx context.Context, clientID string) (domain.MailboxBinding, error) {
	alias, err := s.GetAliasByOAuthClientID(ctx, clientID)
	if err != nil {
		return domain.MailboxBinding{}, err
	}
	account, err := s.GetAccount(ctx, alias.AccountID)
	if err != nil {
		return domain.MailboxBinding{}, err
	}
	return domain.MailboxBinding{Alias: alias, Account: account}, nil
}

func (s *Store) GetMailboxBindingByIMAPPasswordHash(ctx context.Context, hash []byte) (domain.MailboxBinding, error) {
	alias, err := s.GetAliasByIMAPPasswordHash(ctx, hash)
	if err != nil {
		return domain.MailboxBinding{}, err
	}
	account, err := s.GetAccount(ctx, alias.AccountID)
	if err != nil {
		return domain.MailboxBinding{}, err
	}
	return domain.MailboxBinding{Alias: alias, Account: account}, nil
}

func (s *Store) GetMailboxBindingByAddress(ctx context.Context, address string) (domain.MailboxBinding, error) {
	query := mailboxDetailsColumns + mailboxDetailsJoin + ` WHERE al.address = $1`
	return s.readMailboxBinding(ctx, query, domain.NormalizeEmail(sanitizePostgresText(address)), false)
}

func (s *Store) GetMailboxBindingByAliasID(ctx context.Context, aliasID int64) (domain.MailboxBinding, error) {
	query := mailboxDetailsColumns + mailboxDetailsJoin + ` WHERE al.id = $1`
	return s.readMailboxBinding(ctx, query, aliasID, false)
}
