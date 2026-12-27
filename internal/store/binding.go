package store

import (
	"context"
	"errors"
	"strings"

	"icloud-api/internal/domain"
)

type mailboxColdFlight struct {
	done      chan struct{}
	value     any
	err       error
	token     mailboxCacheToken
	completed bool
}

// Recheck after admission. Waiters retain their own deadlines and never reuse
// a result across a credential rotation or a listener reconnect.
func loadMailboxCold[T any](ctx context.Context, s *Store, key mailboxCacheKey, load func() (T, error), clone func(T) T) (T, error) {
	var zero T
	c := &s.mailboxCache
	shard := c.shard(key)
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if !c.cacheable(key) {
			return load()
		}
		shard.mu.Lock()
		if f := shard.flights[key]; f != nil {
			shard.mu.Unlock()
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-f.done:
			}
			if !f.completed || errors.Is(f.err, context.Canceled) || errors.Is(f.err, context.DeadlineExceeded) {
				continue
			}
			c.shared.ownerMu.RLock()
			var valid bool
			if f.err != nil {
				now := c.token(key)
				now.fillFence = f.token.fillFence
				valid = now == f.token && c.shared.isListening()
			} else {
				valid = c.validFill(key, f.token, f.value) && c.shared.isListening()
			}
			c.shared.ownerMu.RUnlock()
			if !valid {
				continue
			}
			if f.err != nil {
				return zero, f.err
			}
			v, ok := f.value.(T)
			if !ok {
				continue
			}
			return clone(v), nil
		}
		if shard.flights == nil {
			shard.flights = make(map[mailboxCacheKey]*mailboxColdFlight)
		}
		f := &mailboxColdFlight{done: make(chan struct{})}
		shard.flights[key] = f
		shard.mu.Unlock()
		defer func() {
			shard.mu.Lock()
			delete(shard.flights, key)
			close(f.done)
			shard.mu.Unlock()
		}()
		f.value, f.token = s.cachedMailbox(key)
		if f.value != nil {
			f.completed = true
			return clone(f.value.(T)), nil
		}
		v, err := load()
		f.err = err
		if err != nil {
			f.completed = true
			return zero, err
		}
		f.value = clone(v)
		f.completed = true
		if b, ok := f.value.(domain.MailboxBinding); !ok || b.Message == nil || len(b.Message.HTMLBody)+len(b.Message.TextBody) <= 64<<10 {
			c.put(key, f.token, f.value)
		}
		return v, nil
	}
}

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
	return s.mailboxByAPIKeyHash(ctx, apiKeyHash, true, nil)
}

// GetMailboxBindingByAPIKeyHashWithColdGate resolves the mailbox binding and
// invokes coldGate (when non-nil) strictly on hot-cache miss right before
// querying PostgreSQL.
func (s *Store) GetMailboxBindingByAPIKeyHashWithColdGate(
	ctx context.Context,
	apiKeyHash []byte,
	coldGate ColdAuthGate,
) (domain.MailboxBinding, error) {
	return s.mailboxByAPIKeyHash(ctx, apiKeyHash, true, coldGate)
}

// GetMailboxIdentityByAPIKeyHash resolves credentials and ownership without
// loading a message snapshot or aggregating the archive.
func (s *Store) GetMailboxIdentityByAPIKeyHash(ctx context.Context, apiKeyHash []byte) (domain.MailboxBinding, error) {
	return s.mailboxByAPIKeyHash(ctx, apiKeyHash, false, nil)
}

// GetMailboxIdentityByAPIKeyHashWithColdGate resolves credentials and ownership
// and invokes coldGate (when non-nil) strictly on hot-cache miss right before
// querying PostgreSQL.
func (s *Store) GetMailboxIdentityByAPIKeyHashWithColdGate(
	ctx context.Context,
	apiKeyHash []byte,
	coldGate ColdAuthGate,
) (domain.MailboxBinding, error) {
	return s.mailboxByAPIKeyHash(ctx, apiKeyHash, false, coldGate)
}

// GetAliasAuthMetaWithColdGate resolves minimal alias authentication metadata
// from the hot cache and invokes coldGate strictly on a cache miss before
// performing a primary-key lookup in PostgreSQL.
func (s *Store) GetAliasAuthMetaWithColdGate(
	ctx context.Context,
	aliasID int64,
	coldGate ColdAuthGate,
) (_ AliasAuthMeta, retErr error) {
	if aliasID <= 0 {
		return AliasAuthMeta{}, ErrNotFound
	}
	if err := ctx.Err(); err != nil {
		return AliasAuthMeta{}, err
	}
	key := mailboxCacheKey{kind: mailboxAliasAuthKey, aliasID: aliasID}
	cached, _ := s.cachedMailbox(key)
	if cached != nil {
		return copyAliasAuthMeta(cached.(AliasAuthMeta)), nil
	}
	if coldGate != nil {
		release, err := coldGate(ctx)
		if err != nil {
			return AliasAuthMeta{}, err
		}
		if release != nil {
			defer func() {
				release(errors.Is(retErr, ErrNotFound))
			}()
		}
	}
	return loadMailboxCold(ctx, s, key, func() (AliasAuthMeta, error) {
		var meta AliasAuthMeta
		err := s.queryRowContext(ctx,
			`SELECT id, account_id, credential_mode, api_key_hash FROM aliases WHERE id = ?`, aliasID,
		).Scan(&meta.ID, &meta.AccountID, &meta.CredentialMode, &meta.APIKeyHash)
		return meta, err
	}, copyAliasAuthMeta)
}

func (s *Store) mailboxByAPIKeyHash(
	ctx context.Context,
	apiKeyHash []byte,
	includeMessage bool,
	coldGate ColdAuthGate,
) (_ domain.MailboxBinding, retErr error) {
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
	cached, _ := s.cachedMailbox(key)
	if cached != nil {
		return copyMailboxBinding(cached.(domain.MailboxBinding)), nil
	}
	if coldGate != nil {
		release, err := coldGate(ctx)
		if err != nil {
			return domain.MailboxBinding{}, err
		}
		if release != nil {
			defer func() {
				release(errors.Is(retErr, ErrNotFound))
			}()
		}
	}
	return loadMailboxCold(ctx, s, key, func() (domain.MailboxBinding, error) {
		return s.readMailboxBinding(ctx, query, apiKeyHash, includeMessage)
	}, copyMailboxBinding)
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
