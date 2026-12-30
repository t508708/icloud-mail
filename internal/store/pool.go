package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

var (
	ErrPoolEmpty                   = errors.New("mailbox pool has insufficient available addresses")
	ErrPoolConflict                = errors.New("mailbox pool state conflict")
	ErrPoolRequestConflict         = errors.New("idempotency key belongs to a different request")
	ErrPoolClosed                  = errors.New("mailbox lease is closed or expired")
	ErrPoolInput                   = errors.New("invalid mailbox pool input")
	ErrPoolRetirementConflict      = errors.New("pool alias retirement operation conflicts with existing state")
	ErrPoolRetirementLeaseNotFound = errors.New("pool alias retirement lease not found")
	ErrPoolRetirementProject       = errors.New("pool alias retirement lease belongs to another project")
	ErrPoolRetirementAlias         = errors.New("pool alias retirement lease does not match alias")
	ErrPoolRetirementNotUsed       = errors.New("pool alias retirement lease is not used")
	ErrPoolRetirementNotLive       = errors.New("pool alias retirement lease is not the only live lease")
	ErrPoolRetirementNotICloud     = errors.New("pool alias retirement alias is not an authenticated iCloud alias")
	ErrPoolRetirementPending       = errors.New("pool alias retirement alias is pending Apple confirmation")
	ErrPoolRetirementShared        = errors.New("mailbox is in use by another project")
	ErrPoolClientHasLeases         = errors.New("pool project still has leases")
	ErrPoolClientUnauthorized      = errors.New("pool client key invalid or rotated")
	ErrPoolKeyNotStored            = errors.New("pool client key has no stored copy")
)

// PoolAliasPublishBusyError indicates an alias still holds an active in-flight credential publication lease.
type PoolAliasPublishBusyError struct {
	AliasID int64
}

func (e *PoolAliasPublishBusyError) Error() string {
	return fmt.Sprintf("alias %d has active credential publication lease", e.AliasID)
}

func (e *PoolAliasPublishBusyError) Unwrap() error {
	return ErrPublicationDraining
}

const (
	PoolClientModeExclusive = "exclusive"
	PoolClientModeShared    = "shared"
)

func NormalizePoolClientMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", PoolClientModeExclusive:
		return PoolClientModeExclusive, nil
	case PoolClientModeShared:
		return PoolClientModeShared, nil
	default:
		return "", ErrPoolInput
	}
}

type PoolClient struct {
	TokenHash               string     `json:"-"`
	ID                      string     `json:"id"`
	Project                 string     `json:"project"`
	Mode                    string     `json:"mode"`
	Enabled                 bool       `json:"enabled"`
	SenderFilter            string     `json:"sender_filter"`
	SubjectFilter           string     `json:"subject_filter"`
	ExpiresAt               *time.Time `json:"expires_at,omitempty"`
	RequestRate             int        `json:"request_rate"`
	DailyClaimLimit         int        `json:"daily_claim_limit"`
	ActiveLeaseLimit        int        `json:"active_lease_limit"`
	DailyDeliveryLimit      int        `json:"daily_delivery_limit"`
	WebhookEnabled          bool       `json:"webhook_enabled"`
	WebhookURL              string     `json:"webhook_url"`
	WebhookSecretConfigured bool       `json:"webhook_secret_configured"`
	CreatedAt               time.Time  `json:"created_at"`
}

type PoolAccount struct {
	AccountID          int64  `json:"account_id"`
	Email              string `json:"email"`
	Enabled            bool   `json:"enabled"`
	AutoEnroll         bool   `json:"auto_enroll"`
	Target             int    `json:"target"`
	Available          int    `json:"available"`
	Used               int    `json:"used"`
	Leased             int    `json:"leased"`
	Paused             int    `json:"paused"`
	Suspended          int    `json:"suspended"`
	InPoolTotal        int    `json:"in_pool_total"`
	TotalAliases       int    `json:"total_aliases"`
	UnenrolledEligible int    `json:"unenrolled_eligible"`
}

// PoolClaimableAccount is the deliberately minimal inventory view exposed to
// a doubly authenticated Pool client. Available matches ClaimPool eligibility.
type PoolClaimableAccount struct {
	AccountID int64 `json:"account_id"`
	Available int   `json:"available"`
}

type PoolMember struct {
	AliasID           int64     `json:"alias_id"`
	AccountID         int64     `json:"account_id"`
	Address           string    `json:"address"`
	GroupName         string    `json:"group_name"`
	State             string    `json:"state"`
	Enabled           bool      `json:"enabled"`
	AliasEnabled      bool      `json:"alias_enabled"`
	PoolAssignable    bool      `json:"pool_assignable"`
	PoolStatusLabel   string    `json:"pool_status_label"`
	PoolStatusLabelEN string    `json:"pool_status_label_en"`
	UpdatedAt         time.Time `json:"updated_at"`
}

type PoolLease struct {
	ID           string    `json:"id"`
	AliasID      int64     `json:"alias_id"`
	Address      string    `json:"address"`
	ClientID     string    `json:"client_id"`
	Project      string    `json:"project"`
	RequestID    string    `json:"request_id"`
	State        string    `json:"state"`
	LeaseMode    string    `json:"lease_mode"`
	CreatedAt    time.Time `json:"created_at"`
	ExpiresAt    time.Time `json:"expires_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	GroupName    string    `json:"group_name"`
	GroupLabel   string    `json:"group_label"`
	GroupLabelEN string    `json:"group_label_en"`
}

type PoolClaim struct {
	TokenHash  string `json:"-"`
	Mode       string `json:"-"`
	RequestID  string `json:"request_id"`
	Count      int    `json:"count"`
	AccountID  int64  `json:"account_id"`
	GroupID    int64  `json:"group_id"`
	TTLSeconds int    `json:"ttl_seconds"`
}

type PoolLeaseSummary struct {
	RetiringCount             int64 `json:"retiring_count"`
	RetiredCount              int64 `json:"retired_count"`
	ReleasedOrExpiredCount    int64 `json:"released_or_expired_count"`
	ConsumedDeletedAliasCount int64 `json:"consumed_deleted_alias_count"`
	ActiveLeasing             int64 `json:"active_leasing"`
	ConsumedUsed              int64 `json:"consumed_used"`
	ActiveOccupied            int64 `json:"active_occupied"`
	ClosedHistory             int64 `json:"closed_history"`
	TotalAll                  int64 `json:"total_all"`
}

type PoolPage[T any] struct {
	Summary *PoolLeaseSummary `json:"summary,omitempty"`
	Items   []T               `json:"items"`
	Total   int               `json:"total"`
}

type PoolMembersPage struct {
	PoolPage[PoolMember]
	ExcludedInactiveCount int64 `json:"excluded_inactive_count"`
	SuspendedCount        int64 `json:"suspended_count"`
	DisabledAliasCount    int64 `json:"disabled_alias_count"`
	UnpooledEligibleCount int64 `json:"unpooled_eligible_count"`
}

// Durable consumption survives alias replacement and lease-history cleanup.
// Keep the history expression identical to pool_lease_consumed_address.
const poolUnconsumedAliasSQL = `NOT EXISTS (SELECT 1 FROM pool_consumed_addresses consumed_address
 WHERE consumed_address.address_normalized=lower(trim(al.address)))
 AND NOT EXISTS (SELECT 1 FROM pool_leases consumed
 WHERE lower(trim(consumed.address))=lower(trim(al.address))
 AND consumed.lease_mode='exclusive'
 AND consumed.state IN ('used','retiring','retired'))`

const poolUnsharedAliasSQL = `al.pool_track<>'shared'
 AND NOT EXISTS (SELECT 1 FROM pool_project_aliases shared WHERE shared.alias_id=al.id)
 AND NOT EXISTS (SELECT 1 FROM pool_leases shared_lease WHERE shared_lease.alias_id=al.id AND shared_lease.lease_mode='shared')`

const poolClaimableAliasSQL = `al.enabled=TRUE AND a.enabled=TRUE
	AND al.pool_track IN ('unclaimed','exclusive')
	AND NOT EXISTS (SELECT 1 FROM account_self_heal sh WHERE sh.account_id=a.id AND sh.state<>'healthy')
 AND al.credential_mode='v2' AND al.credential_version>0 AND ` + poolUnconsumedAliasSQL + ` AND ` + poolUnsharedAliasSQL

// Snapshot only an available conflict as paused; preserve actual live states.
// The same expression also handles snapshots left by older deployments.
const poolSnapshotMemberStateSQL = `CASE WHEN m.state='available' AND NOT (` + poolUnconsumedAliasSQL + ` AND ` + poolUnsharedAliasSQL + `)
 THEN 'paused' ELSE m.state END`

func poolID() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func poolTokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// Writers may overlap. Only history pruning needs the exclusive side of this gate.
const poolHistoryGate = 7301944804

func (s *Store) poolTx(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := s.lockPoolTx(ctx, tx); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (s *Store) lockPoolTx(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `SELECT pg_advisory_xact_lock_shared($1::bigint)`, poolHistoryGate)
	return err
}

func (s *Store) CreatePoolClient(ctx context.Context, project string) (PoolClient, string, error) {
	return s.CreatePoolClientWithRules(ctx, project, "", "")
}

func (s *Store) CreatePoolClientWithRules(ctx context.Context, project, senderFilter, subjectFilter string) (PoolClient, string, error) {
	return s.CreatePoolClientWithRulesAndMode(ctx, project, senderFilter, subjectFilter, PoolClientModeExclusive)
}

func (s *Store) CreatePoolClientWithRulesAndMode(ctx context.Context, project, senderFilter, subjectFilter, mode string) (PoolClient, string, error) {
	project = strings.TrimSpace(project)
	if project == "" || len(project) > 80 {
		return PoolClient{}, "", ErrPoolInput
	}
	normalizedMode, err := NormalizePoolClientMode(mode)
	if err != nil {
		return PoolClient{}, "", err
	}
	senderFilter = normalizePoolFilterRule(senderFilter)
	subjectFilter = normalizePoolFilterRule(subjectFilter)
	id, err := poolID()
	if err != nil {
		return PoolClient{}, "", err
	}
	secret, err := poolID()
	if err != nil {
		return PoolClient{}, "", err
	}
	token := "pool_" + secret
	tokenCiphertext := ""
	if s.rowCipher != nil {
		tokenCiphertext, err = s.rowCipher.EncryptPoolClientToken(id, token)
		if err != nil {
			return PoolClient{}, "", err
		}
	}
	client := PoolClient{
		ID:            id,
		Project:       project,
		Mode:          normalizedMode,
		Enabled:       true,
		SenderFilter:  senderFilter,
		SubjectFilter: subjectFilter,
		CreatedAt:     s.now().UTC(),
	}
	ctx = WithScopedMailboxInvalidation(ctx)
	tx, err := s.poolTx(ctx)
	if err != nil {
		return PoolClient{}, "", err
	}
	defer tx.Rollback()
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, tokenCiphertext); err != nil {
		return PoolClient{}, "", err
	}
	_, err = s.txExecContext(ctx, tx, `INSERT INTO pool_clients(id,project,mode,token_hash,token_ciphertext,enabled,sender_filter,subject_filter,created_at) VALUES(?,?,?,?,?,TRUE,?,?,?)`,
		id, project, normalizedMode, poolTokenHash(token), tokenCiphertext, senderFilter, subjectFilter, timestamp(client.CreatedAt))
	if isUniqueConstraintError(err) {
		return PoolClient{}, "", ErrPoolConflict
	}
	if err != nil {
		return client, token, err
	}
	digest := poolTokenHash(token)
	s.InvalidatePoolClientScope(id, "", digest)
	defer s.InvalidatePoolClientScope(id, "", digest)
	return client, token, tx.Commit()
}

func (s *Store) ListPoolClients(ctx context.Context) ([]PoolClient, error) {
	rows, err := s.queryContext(ctx, `SELECT `+poolClientSelectCols+` FROM pool_clients WHERE deleted_at=0 ORDER BY `+listOrderBy(ctx, "pool/clients", "created_at DESC"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []PoolClient{}
	for rows.Next() {
		v, err := scanPoolClientRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

func (s *Store) AuthenticatePoolClient(ctx context.Context, token string) (PoolClient, error) {
	return s.AuthenticatePoolClientWithColdGate(ctx, token, nil)
}

// AuthenticatePoolClientWithColdGate authenticates a pool client token and
// invokes coldGate (when non-nil) strictly on hot-cache miss right before
// querying PostgreSQL. Hot-cache hits bypass coldGate completely.
func (s *Store) AuthenticatePoolClientWithColdGate(ctx context.Context, token string, coldGate ColdAuthGate) (_ PoolClient, retErr error) {
	if err := ctx.Err(); err != nil {
		return PoolClient{}, err
	}
	key := mailboxCacheKey{kind: mailboxPoolClientKey, hash: poolTokenHash(token)}
	var v PoolClient
	var stamp mailboxCacheToken
	var hit bool
	if !s.hasRuntimeHeartbeat() || s.fastPathSelfHeld() {
		var cached any
		cached, stamp = s.cachedMailbox(key)
		v, hit = cached.(PoolClient)
	}
	if !hit {
		if coldGate != nil {
			release, err := coldGate(ctx)
			if err != nil {
				return PoolClient{}, err
			}
			if release != nil {
				defer func() {
					release(errors.Is(retErr, ErrNotFound) || errors.Is(retErr, ErrPoolClientExpired))
				}()
			}
		}
		var err error
		v, err = scanPoolClientRow(s.queryRowContext(ctx, `SELECT `+poolClientSelectCols+` FROM pool_clients WHERE token_hash = ? AND enabled = TRUE`, key.hash))
		if err != nil {
			return PoolClient{}, err
		}
	}
	if !v.Enabled {
		return PoolClient{}, ErrNotFound
	}
	if v.ExpiresAt != nil && !s.now().UTC().Before(*v.ExpiresAt) {
		return PoolClient{}, ErrPoolClientExpired
	}
	v.TokenHash = key.hash
	if !hit && stamp.valid {
		s.mailboxCache.put(key, stamp, v)
	}
	v.ExpiresAt = copyMailboxPointer(v.ExpiresAt)
	return v, nil
}

func (s *Store) UpdatePoolClient(ctx context.Context, id string, enabled bool, rotate bool) (string, error) {
	return s.UpdatePoolClientWithRules(ctx, id, enabled, rotate, nil, nil)
}

func (s *Store) UpdatePoolClientWithRules(ctx context.Context, id string, enabled bool, rotate bool, senderFilter, subjectFilter *string) (string, error) {
	return s.UpdatePoolClientWithRulesAndMode(ctx, id, enabled, rotate, senderFilter, subjectFilter, nil)
}

func (s *Store) UpdatePoolClientWithRulesAndMode(ctx context.Context, id string, enabled bool, rotate bool, senderFilter, subjectFilter, mode *string) (string, error) {
	ctx = WithScopedMailboxInvalidation(ctx)
	id = strings.TrimSpace(id)
	if id == "" {
		return "", ErrNotFound
	}
	var targetMode string
	if mode != nil {
		var modeErr error
		targetMode, modeErr = NormalizePoolClientMode(*mode)
		if modeErr != nil {
			return "", modeErr
		}
	}
	token := ""
	tokenCiphertext := ""
	if rotate {
		secret, err := poolID()
		if err != nil {
			return "", err
		}
		token = "pool_" + secret
		if s.rowCipher != nil {
			tokenCiphertext, err = s.rowCipher.EncryptPoolClientToken(id, token)
			if err != nil {
				return "", err
			}
		}
	}
	tx, err := s.poolTx(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, tokenCiphertext); err != nil {
		return "", err
	}
	var curMode, curSender, curSubject, oldHash string
	if err := s.txQueryRowContext(ctx, tx, `SELECT mode, sender_filter, subject_filter, token_hash FROM pool_clients WHERE id = ? AND deleted_at=0 FOR UPDATE`, id).Scan(&curMode, &curSender, &curSubject, &oldHash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", err
	}
	if mode != nil && targetMode != curMode {
		var hasInFlight bool
		if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM pool_leases WHERE client_id = ? AND lease_mode='exclusive' AND state IN ('leased','retiring'))`, id).Scan(&hasInFlight); err != nil {
			return "", err
		}
		if hasInFlight {
			return "", ErrPoolClientHasLeases
		}
		curMode = targetMode
	}
	if senderFilter != nil {
		curSender = normalizePoolFilterRule(*senderFilter)
	}
	if subjectFilter != nil {
		curSubject = normalizePoolFilterRule(*subjectFilter)
	}
	query := `UPDATE pool_clients SET mode = ?, enabled = ?, sender_filter = ?, subject_filter = ?, webhook_policy_version = CASE WHEN NOT ? THEN webhook_policy_version + 1 ELSE webhook_policy_version END WHERE id = ?`
	args := []any{curMode, enabled, curSender, curSubject, enabled, id}
	newHash := oldHash
	if rotate {
		newHash = poolTokenHash(token)
		query = `UPDATE pool_clients SET mode = ?, enabled = ?, sender_filter = ?, subject_filter = ?, token_hash = ?, token_ciphertext = ?, webhook_policy_version = webhook_policy_version + 1 WHERE id = ?`
		args = []any{curMode, enabled, curSender, curSubject, newHash, tokenCiphertext, id}
	}
	result, err := s.txExecContext(ctx, tx, query, args...)
	if err != nil {
		return "", err
	}
	if err := requireAffected(result, "pool client"); err != nil {
		return "", err
	}
	if !enabled {
		_, _ = s.txExecContext(ctx, tx, `
			UPDATE pool_webhook_deliveries
			SET status = 'canceled', last_error = 'client_disabled'
			WHERE client_id = ? AND status = 'pending'`, id)
	}
	s.InvalidatePoolClientScope(id, oldHash, newHash)
	defer s.InvalidatePoolClientScope(id, oldHash, newHash)
	return token, tx.Commit()
}

// PoolClientToken never changes credentials, including legacy hash-only keys.
func (s *Store) PoolClientToken(ctx context.Context, id string) (string, error) {
	id = strings.TrimSpace(id)
	var ciphertext, digest string
	err := s.queryRowContext(ctx, `SELECT token_ciphertext, token_hash FROM pool_clients WHERE id=? AND deleted_at=0`, id).Scan(&ciphertext, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if ciphertext == "" {
		return "", ErrPoolKeyNotStored
	}
	if s.rowCipher == nil {
		return "", errors.New("pool client key cipher unavailable")
	}
	token, err := s.rowCipher.DecryptPoolClientToken(id, ciphertext)
	if err != nil || token == "" || poolTokenHash(token) != digest {
		return "", errors.New("stored pool client key is invalid")
	}
	return token, nil
}

// Keep the client ID and project name for historical leases, but revoke
// access and free the name for a new project with an independent ID.
func (s *Store) DeletePoolClient(ctx context.Context, id string) error {
	ctx = WithScopedMailboxInvalidation(ctx)
	id = strings.TrimSpace(id)
	tx, err := s.poolTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var oldHash string
	err = s.txQueryRowContext(ctx, tx, `SELECT token_hash FROM pool_clients WHERE id=? AND deleted_at=0 FOR UPDATE`, id).Scan(&oldHash)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var busy bool
	if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(
		SELECT 1 FROM pool_leases WHERE client_id=? AND state IN ('leased','used','retiring')
	)`, id).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return ErrPoolClientHasLeases
	}
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM pool_project_aliases WHERE client_id=?`, id); err != nil {
		return err
	}
	_, err = s.txExecContext(ctx, tx, `UPDATE pool_clients SET deleted_at=?, enabled=FALSE,
		token_hash='deleted:' || id, token_ciphertext='', webhook_enabled=FALSE, webhook_url='',
		webhook_secret_ciphertext='', webhook_policy_version=webhook_policy_version+1 WHERE id=?`, timestamp(s.now()), id)
	if err != nil {
		return err
	}
	s.InvalidatePoolClientScope(id, oldHash, "deleted:"+id)
	defer s.InvalidatePoolClientScope(id, oldHash, "deleted:"+id)
	return tx.Commit()
}

func (s *Store) ListPoolAccounts(ctx context.Context) ([]PoolAccount, error) {
	rows, err := s.queryContext(ctx, `WITH unhealthy_accounts AS (
	 SELECT DISTINCT account_id FROM account_self_heal WHERE state<>'healthy'
	), consumed_addrs AS (
	 SELECT address_normalized AS addr FROM pool_consumed_addresses
	 UNION
	 SELECT lower(trim(address)) AS addr FROM pool_leases WHERE lease_mode='exclusive' AND state IN ('used','retiring','retired')
	), active_lease_aliases AS (
	 SELECT DISTINCT alias_id FROM pool_leases
	 WHERE alias_id IS NOT NULL AND lease_mode='exclusive' AND (state='used' OR (state='leased' AND expires_at>?))
	), shared_aliases AS (
	 SELECT DISTINCT alias_id FROM pool_project_aliases
	 UNION
	 SELECT DISTINCT alias_id FROM pool_leases WHERE alias_id IS NOT NULL AND lease_mode='shared'
	), stats AS (
	 SELECT
	  al.account_id,
	  COUNT(*) FILTER (WHERE al.enabled=TRUE AND COALESCE(al.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING') AS total_aliases_cnt,
	  COUNT(*) FILTER (WHERE m.alias_id IS NOT NULL) AS in_pool_cnt,
	  COUNT(*) FILTER (WHERE m.state='available' AND al.enabled=TRUE AND a.enabled=TRUE
	   AND al.pool_track IN ('unclaimed','exclusive')
	   AND ua.account_id IS NULL AND al.credential_mode='v2' AND al.credential_version>0
	   AND ca.addr IS NULL AND sa.alias_id IS NULL AND ala.alias_id IS NULL) AS available_cnt,
	  COUNT(*) FILTER (WHERE m.state='used') AS used_cnt,
	  COUNT(*) FILTER (WHERE m.state='leased') AS leased_cnt,
	  COUNT(*) FILTER (WHERE m.state='paused') AS paused_cnt,
	  COUNT(*) FILTER (WHERE sm.alias_id IS NOT NULL) AS suspended_cnt,
	  COUNT(*) FILTER (WHERE m.alias_id IS NULL AND a.enabled=TRUE AND al.enabled=TRUE
	   AND al.pool_track IN ('unclaimed','exclusive')
	   AND al.credential_mode='v2' AND al.credential_version>0
	   AND COALESCE(al.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING'
	   AND ca.addr IS NULL AND sa.alias_id IS NULL) AS unenrolled_eligible_cnt
	 FROM aliases al
	 JOIN accounts a ON a.id=al.account_id
	 LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id
	 LEFT JOIN pool_members m ON m.alias_id=al.id
	 LEFT JOIN pool_suspended_members sm ON sm.alias_id=al.id
	 LEFT JOIN unhealthy_accounts ua ON ua.account_id=a.id
	 LEFT JOIN consumed_addrs ca ON ca.addr=lower(trim(al.address))
	 LEFT JOIN active_lease_aliases ala ON ala.alias_id=al.id
	 LEFT JOIN shared_aliases sa ON sa.alias_id=al.id
	 WHERE COALESCE(ms.mailbox_type,'icloud')='icloud'
	 GROUP BY al.account_id
	)
	SELECT a.id,a.email,a.enabled,COALESCE(p.auto_enroll,FALSE),COALESCE(p.target,0),
	 COALESCE(stats.available_cnt,0),
	 COALESCE(stats.used_cnt,0),
	 COALESCE(stats.leased_cnt,0),
	 COALESCE(stats.paused_cnt,0),
	 COALESCE(stats.suspended_cnt,0),
	 COALESCE(stats.in_pool_cnt,0),
	 COALESCE(stats.total_aliases_cnt,0),
	 COALESCE(stats.unenrolled_eligible_cnt,0)
	 FROM accounts a
	 LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id
	 LEFT JOIN pool_accounts p ON p.account_id=a.id
	 LEFT JOIN stats ON stats.account_id=a.id
	 WHERE COALESCE(ms.mailbox_type,'icloud')='icloud'
	 ORDER BY `+listOrderBy(ctx, "pool/accounts", "a.id"), timestamp(s.now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []PoolAccount{}
	for rows.Next() {
		var v PoolAccount
		if err := rows.Scan(
			&v.AccountID, &v.Email, &v.Enabled, &v.AutoEnroll, &v.Target,
			&v.Available, &v.Used, &v.Leased, &v.Paused, &v.Suspended, &v.InPoolTotal,
			&v.TotalAliases, &v.UnenrolledEligible,
		); err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

// ListPoolClaimableAccounts returns enabled iCloud primary accounts with an
// availability count that uses the same alias predicates as ClaimPool. The
// snapshot is advisory; ClaimPool rechecks it atomically before leasing.
func (s *Store) ListPoolClaimableAccounts(ctx context.Context) ([]PoolClaimableAccount, error) {
	return s.ListPoolClaimableAccountsForClient(ctx, "", PoolClientModeExclusive)
}

func (s *Store) ListPoolClaimableAccountsForClient(ctx context.Context, clientID, mode string) ([]PoolClaimableAccount, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if mode == PoolClientModeShared && strings.TrimSpace(clientID) != "" {
		rows, err = s.queryContext(ctx, `WITH unhealthy_accounts AS (
			SELECT DISTINCT account_id FROM account_self_heal WHERE state<>'healthy'
		), consumed_addrs AS (
			SELECT address_normalized AS addr FROM pool_consumed_addresses
			UNION
			SELECT lower(trim(address)) AS addr FROM pool_leases WHERE lease_mode='exclusive' AND state IN ('used','retiring','retired')
		), claimable_counts AS (
			SELECT al.account_id, COUNT(al.id) AS available_cnt
			FROM aliases al
			JOIN accounts a ON a.id=al.account_id
			LEFT JOIN unhealthy_accounts ua ON ua.account_id=a.id
			LEFT JOIN consumed_addrs ca ON ca.addr=lower(trim(al.address))
			WHERE a.enabled=TRUE AND al.enabled=TRUE
			  AND ua.account_id IS NULL
			  AND al.credential_mode='v2' AND al.credential_version>0 AND al.credential_ciphertext<>''
			  AND COALESCE(al.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING'
			  AND al.pool_track IN ('unclaimed','shared')
			  AND ca.addr IS NULL
			  AND NOT EXISTS (SELECT 1 FROM pool_leases pl WHERE pl.client_id=? AND pl.alias_id=al.id AND pl.lease_mode='shared')
			  AND NOT EXISTS (SELECT 1 FROM pool_leases ret WHERE ret.alias_id=al.id AND ret.state='retiring')
			GROUP BY al.account_id
		)
		SELECT a.id, COALESCE(cc.available_cnt, 0)
			FROM accounts a
			LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id
			LEFT JOIN claimable_counts cc ON cc.account_id=a.id
			WHERE a.enabled=TRUE AND COALESCE(ms.mailbox_type,'icloud')='icloud'
			ORDER BY a.id`, clientID)
	} else {
		rows, err = s.queryContext(ctx, `WITH unhealthy_accounts AS (
			SELECT DISTINCT account_id FROM account_self_heal WHERE state<>'healthy'
		), consumed_addrs AS (
			SELECT address_normalized AS addr FROM pool_consumed_addresses
			UNION
			SELECT lower(trim(address)) AS addr FROM pool_leases WHERE lease_mode='exclusive' AND state IN ('used','retiring','retired')
		), shared_aliases AS (
			SELECT DISTINCT alias_id FROM pool_project_aliases
			UNION
			SELECT DISTINCT alias_id FROM pool_leases WHERE alias_id IS NOT NULL AND lease_mode='shared'
		), claimable_counts AS (
			SELECT al.account_id, COUNT(m.alias_id) AS available_cnt
			FROM pool_members m
			JOIN aliases al ON al.id=m.alias_id
			JOIN accounts a ON a.id=al.account_id
			LEFT JOIN unhealthy_accounts ua ON ua.account_id=a.id
			LEFT JOIN consumed_addrs ca ON ca.addr=lower(trim(al.address))
			LEFT JOIN shared_aliases sa ON sa.alias_id=al.id
			WHERE m.state='available' AND a.enabled=TRUE AND al.enabled=TRUE
			  AND al.pool_track IN ('unclaimed','exclusive')
			  AND ua.account_id IS NULL
			  AND al.credential_mode='v2' AND al.credential_version>0
			  AND ca.addr IS NULL AND sa.alias_id IS NULL
			GROUP BY al.account_id
		)
		SELECT a.id, COALESCE(cc.available_cnt, 0)
			FROM accounts a
			LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id
			LEFT JOIN claimable_counts cc ON cc.account_id=a.id
			WHERE a.enabled=TRUE AND COALESCE(ms.mailbox_type,'icloud')='icloud'
			ORDER BY a.id`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []PoolClaimableAccount{}
	for rows.Next() {
		var account PoolClaimableAccount
		if err := rows.Scan(&account.AccountID, &account.Available); err != nil {
			return nil, err
		}
		result = append(result, account)
	}
	return result, rows.Err()
}

// enrollAccountPoolCandidatesTx enrolls clean, unconsumed, unshared iCloud aliases
// for one enabled account into pool_members. When includeImported is false, only
// aliases created by this system (auto_enroll_eligible=TRUE) are enrolled.
func (s *Store) enrollAccountPoolCandidatesTx(ctx context.Context, tx *sql.Tx, accountID int64, includeImported bool) (int, error) {
	eligibleFilter := ` AND al.auto_enroll_eligible=TRUE`
	if includeImported {
		eligibleFilter = ``
	}
	res, err := s.txExecContext(ctx, tx, `INSERT INTO pool_members(alias_id,state,updated_at)
	 SELECT al.id,'available',?
	 FROM aliases al
	 JOIN accounts a ON a.id=al.account_id
	 LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id
	 WHERE al.account_id=?
	   AND a.enabled=TRUE
	   AND COALESCE(ms.mailbox_type,'icloud')='icloud'
	   AND al.enabled=TRUE`+eligibleFilter+`
	   AND al.credential_mode='v2' AND al.credential_version>0
	   AND COALESCE(al.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING'
	   AND NOT EXISTS (SELECT 1 FROM pool_members existing WHERE existing.alias_id=al.id)
	   AND `+poolUnconsumedAliasSQL+` AND `+poolUnsharedAliasSQL+`
	 ORDER BY al.id
	 ON CONFLICT(alias_id) DO NOTHING`, timestamp(s.now()), accountID)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

func (s *Store) SetPoolAccount(ctx context.Context, id int64, autoEnroll bool, target int) error {
	_, err := s.SetPoolAccountAndEnroll(ctx, id, autoEnroll, target, true)
	return err
}

// SetPoolAccountAndEnroll updates auto-enrollment settings for an account.
// When autoEnroll is enabled, enroll_after is reset to 0 so system-created
// unconsumed aliases (auto_enroll_eligible=TRUE) are not stranded behind a
// watermark, and when enrollExisting is true they are enrolled immediately.
func (s *Store) SetPoolAccountAndEnroll(ctx context.Context, id int64, autoEnroll bool, target int, enrollExisting bool) (int, error) {
	if id < 1 || target < 0 || target > 10000 {
		return 0, ErrPoolInput
	}
	tx, err := s.poolTx(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err = s.lockAccountVersionForUpdate(ctx, tx, id); err != nil {
		return 0, err
	}
	_, err = s.txExecContext(ctx, tx, `INSERT INTO pool_accounts(account_id,auto_enroll,target,enroll_after)
	 VALUES(?,?,?,0)
	 ON CONFLICT(account_id) DO UPDATE SET auto_enroll=excluded.auto_enroll,target=excluded.target,
	 enroll_after=CASE WHEN excluded.auto_enroll=TRUE THEN 0 ELSE pool_accounts.enroll_after END`, id, autoEnroll, target)
	if err != nil {
		return 0, err
	}
	enrolled := 0
	if autoEnroll && enrollExisting {
		enrolled, err = s.enrollAccountPoolCandidatesTx(ctx, tx, id, false)
		if err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.markPoolEnrollDirty()
	return enrolled, nil
}

// EnsurePoolAccountAutoEnroll turns on auto_enroll for an iCloud account only
// when no explicit pool_accounts configuration exists yet, preserving any
// deliberate admin opt-out while keeping auto-creation flows pooled by default.
func (s *Store) EnsurePoolAccountAutoEnroll(ctx context.Context, accountID int64) (bool, int, error) {
	if accountID < 1 {
		return false, 0, ErrPoolInput
	}
	tx, err := s.poolTx(ctx)
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback()
	if _, err = s.lockAccountVersionForUpdate(ctx, tx, accountID); err != nil {
		return false, 0, err
	}
	var mailboxType string
	if err := s.txQueryRowContext(ctx, tx, `SELECT COALESCE(ms.mailbox_type,'icloud')
		FROM accounts a LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id WHERE a.id=?`, accountID).Scan(&mailboxType); err != nil {
		return false, 0, err
	}
	if domain.NormalizeMailboxType(mailboxType) != domain.MailboxTypeICloud {
		return false, 0, nil
	}
	res, err := s.txExecContext(ctx, tx, `INSERT INTO pool_accounts(account_id,auto_enroll,target,enroll_after)
		VALUES(?,TRUE,0,0) ON CONFLICT(account_id) DO NOTHING`, accountID)
	if err != nil {
		return false, 0, err
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return false, 0, err
	}
	enrolled := 0
	if inserted == 1 {
		enrolled, err = s.enrollAccountPoolCandidatesTx(ctx, tx, accountID, false)
		if err != nil {
			return false, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, 0, err
	}
	if inserted == 1 {
		s.markPoolEnrollDirty()
	}
	return inserted == 1, enrolled, nil
}

// EnrollAccountUnenrolledPoolAliases explicitly enrolls all clean, unconsumed,
// unshared aliases (including imported ones) of one enabled iCloud account.
func (s *Store) EnrollAccountUnenrolledPoolAliases(ctx context.Context, accountID int64) (int, error) {
	if accountID < 1 {
		return 0, ErrPoolInput
	}
	tx, err := s.poolTx(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err = s.lockAccountVersionForUpdate(ctx, tx, accountID); err != nil {
		return 0, err
	}
	var enabled bool
	var mailboxType string
	if err := s.txQueryRowContext(ctx, tx, `SELECT a.enabled, COALESCE(ms.mailbox_type,'icloud')
		FROM accounts a LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id WHERE a.id=?`, accountID).Scan(&enabled, &mailboxType); err != nil {
		return 0, err
	}
	if !enabled || domain.NormalizeMailboxType(mailboxType) != domain.MailboxTypeICloud {
		return 0, ErrPoolConflict
	}
	enrolled, err := s.enrollAccountPoolCandidatesTx(ctx, tx, accountID, true)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.markPoolEnrollDirty()
	return enrolled, nil
}

// EnableAllPoolAccountsAutoEnroll turns on auto_enroll for every enabled iCloud
// account and immediately enrolls all clean unconsumed unshared aliases.
func (s *Store) EnableAllPoolAccountsAutoEnroll(ctx context.Context) (accountsUpdated int, aliasesEnrolled int, err error) {
	tx, err := s.poolTx(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	rows, err := s.txQueryContext(ctx, tx, `SELECT a.id FROM accounts a
		LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id
		WHERE a.enabled=TRUE AND COALESCE(ms.mailbox_type,'icloud')='icloud'
		ORDER BY a.id FOR UPDATE OF a`)
	if err != nil {
		return 0, 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if scanErr := rows.Scan(&id); scanErr != nil {
			_ = rows.Close()
			return 0, 0, scanErr
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, 0, err
	}
	for _, id := range ids {
		res, execErr := s.txExecContext(ctx, tx, `INSERT INTO pool_accounts(account_id,auto_enroll,target,enroll_after)
			VALUES(?,TRUE,0,0)
			ON CONFLICT(account_id) DO UPDATE SET auto_enroll=TRUE, enroll_after=0
			WHERE pool_accounts.auto_enroll=FALSE OR pool_accounts.enroll_after>0`, id)
		if execErr != nil {
			return 0, 0, execErr
		}
		if affected, _ := res.RowsAffected(); affected > 0 {
			accountsUpdated++
		}
		n, enrollErr := s.enrollAccountPoolCandidatesTx(ctx, tx, id, true)
		if enrollErr != nil {
			return 0, 0, enrollErr
		}
		aliasesEnrolled += n
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	if accountsUpdated > 0 {
		s.markPoolEnrollDirty()
	}
	return accountsUpdated, aliasesEnrolled, nil
}

func (s *Store) EnrollPoolAliases(ctx context.Context, ids []int64) error {
	if len(ids) == 0 || len(ids) > 1000 {
		return ErrPoolInput
	}
	tx, err := s.poolTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = s.txExecContext(ctx, tx, `SELECT id FROM accounts WHERE id IN
		(SELECT account_id FROM aliases WHERE id=ANY($1::bigint[])) ORDER BY id FOR SHARE`, ids); err != nil {
		return err
	}
	var valid bool
	err = s.txQueryRowContext(ctx, tx, `WITH requested AS (
		SELECT DISTINCT unnest($1::bigint[]) AS id
	), eligible AS MATERIALIZED (
		SELECT al.id FROM requested r JOIN aliases al ON al.id=r.id JOIN accounts a ON a.id=al.account_id
		WHERE al.enabled AND a.enabled AND al.credential_mode='v2' AND al.credential_version>0
		AND COALESCE(al.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING'
		AND (`+poolUnconsumedAliasSQL+` AND `+poolUnsharedAliasSQL+` OR EXISTS (SELECT 1 FROM pool_members existing
			WHERE existing.alias_id=al.id AND existing.state IN ('available','leased','used')))
	), inserted AS (
		INSERT INTO pool_members(alias_id,state,updated_at)
		SELECT id,'available',$2 FROM eligible ORDER BY id ON CONFLICT(alias_id) DO NOTHING
	)
	SELECT (SELECT count(*) FROM requested)=(SELECT count(*) FROM eligible)`, ids, timestamp(s.now())).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return ErrPoolConflict
	}
	return tx.Commit()
}

func (s *Store) SetPoolMember(ctx context.Context, id int64, state string) error {
	if state != "available" && state != "paused" {
		return ErrPoolInput
	}
	tx, err := s.poolTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	reason := ""
	var reasonAt int64
	now := timestamp(s.now())
	if state == "paused" {
		reason, reasonAt = "manual", now
	}
	query := `UPDATE pool_members SET state=?,updated_at=?,paused_reason=?,paused_reason_updated_at=? WHERE alias_id=? AND state IN ('available','paused')`
	if state == "available" {
		query += ` AND EXISTS (SELECT 1 FROM aliases al WHERE al.id=pool_members.alias_id AND ` + poolUnconsumedAliasSQL + ` AND ` + poolUnsharedAliasSQL + `)`
	}
	result, err := s.txExecContext(ctx, tx, query, state, now, reason, reasonAt, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrPoolConflict
	}
	return tx.Commit()
}

func (s *Store) ListPoolMembers(ctx context.Context, state, search string, limit, offset int) (PoolMembersPage, error) {
	page := PoolMembersPage{PoolPage: PoolPage[PoolMember]{Items: []PoolMember{}}}
	var totalAliases, memberCount int64
	if err := s.queryRowContext(ctx, `WITH consumed_addrs AS (
	 SELECT address_normalized AS addr FROM pool_consumed_addresses
	 UNION
	 SELECT lower(trim(address)) AS addr FROM pool_leases WHERE lease_mode='exclusive' AND state IN ('used','retiring','retired')
	), shared_aliases AS (
	 SELECT DISTINCT alias_id FROM pool_project_aliases
	 UNION
	 SELECT DISTINCT alias_id FROM pool_leases WHERE alias_id IS NOT NULL AND lease_mode='shared'
	)
	SELECT
	 (SELECT COUNT(*) FROM aliases),
	 (SELECT COUNT(*) FROM pool_members),
	 (SELECT COUNT(*) FROM pool_suspended_members),
	 (SELECT COUNT(*) FROM aliases al
	  JOIN accounts a ON a.id=al.account_id
	  LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id
	  LEFT JOIN pool_members m ON m.alias_id=al.id
	  LEFT JOIN pool_suspended_members sm ON sm.alias_id=al.id
	  LEFT JOIN consumed_addrs ca ON ca.addr=lower(trim(al.address))
	  LEFT JOIN shared_aliases sa ON sa.alias_id=al.id
	  WHERE m.alias_id IS NULL AND sm.alias_id IS NULL
	    AND a.enabled=TRUE AND al.enabled=TRUE
	    AND al.pool_track IN ('unclaimed','exclusive')
	    AND COALESCE(ms.mailbox_type,'icloud')='icloud'
	    AND al.credential_mode='v2' AND al.credential_version>0
	    AND COALESCE(al.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING'
	    AND ca.addr IS NULL AND sa.alias_id IS NULL)`).Scan(&totalAliases, &memberCount, &page.SuspendedCount, &page.UnpooledEligibleCount); err != nil {
		return page, err
	}
	page.ExcludedInactiveCount = max(totalAliases-memberCount, 0)
	page.DisabledAliasCount = max(page.ExcludedInactiveCount-page.SuspendedCount-page.UnpooledEligibleCount, 0)
	const memberAntiJoinCTE = `WITH unhealthy_accounts AS (
	 SELECT DISTINCT account_id FROM account_self_heal WHERE state<>'healthy'
	), consumed_addrs AS (
	 SELECT address_normalized AS addr FROM pool_consumed_addresses
	 UNION
	 SELECT lower(trim(address)) AS addr FROM pool_leases WHERE lease_mode='exclusive' AND state IN ('used','retiring','retired')
	), shared_aliases AS (
	 SELECT DISTINCT alias_id FROM pool_project_aliases
	 UNION
	 SELECT DISTINCT alias_id FROM pool_leases WHERE alias_id IS NOT NULL AND lease_mode='shared'
	) `
	const claimableAntiJoinSQL = `al.enabled=TRUE AND a.enabled=TRUE AND al.pool_track IN ('unclaimed','exclusive') AND ua.account_id IS NULL AND al.credential_mode='v2' AND al.credential_version>0 AND ca.addr IS NULL AND sa.alias_id IS NULL`
	where := ` FROM pool_members m JOIN aliases al ON al.id=m.alias_id JOIN accounts a ON a.id=al.account_id
	 LEFT JOIN mail_groups g ON g.id=al.group_id
	 LEFT JOIN unhealthy_accounts ua ON ua.account_id=a.id
	 LEFT JOIN consumed_addrs ca ON ca.addr=lower(trim(al.address))
	 LEFT JOIN shared_aliases sa ON sa.alias_id=al.id
	 WHERE (m.state<>'available' OR (` + claimableAntiJoinSQL + `))`
	var args []any
	if state != "" {
		where += ` AND m.state=?`
		args = append(args, state)
	}
	if strings.TrimSpace(search) != "" {
		pattern := "%" + escapeLikePattern(strings.ToLower(sanitizePostgresText(search))) + "%"
		where += ` AND ` + inboxAliasSearchExpression("al.") + ` LIKE ? ESCAPE '!' AND LOWER(al.address) LIKE ? ESCAPE '!'`
		args = append(args, pattern, pattern)
	}
	if err := s.queryRowContext(ctx, memberAntiJoinCTE+`SELECT COUNT(*)`+where, args...).Scan(&page.Total); err != nil {
		return page, err
	}
	pageArgs := append(append([]any(nil), args...), limit, offset)
	rows, err := s.queryContext(ctx, memberAntiJoinCTE+`SELECT al.id,al.account_id,al.address,COALESCE(g.name,''),m.state,(al.enabled AND a.enabled),al.enabled,(`+claimableAntiJoinSQL+`),m.updated_at`+where+` ORDER BY `+listOrderBy(ctx, "pool/members", "al.id DESC")+` LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var v PoolMember
		var at int64
		if err := rows.Scan(&v.AliasID, &v.AccountID, &v.Address, &v.GroupName, &v.State, &v.Enabled, &v.AliasEnabled, &v.PoolAssignable, &at); err != nil {
			return page, err
		}
		v.UpdatedAt = time.Unix(0, at).UTC()
		v.PoolAssignable = v.State == "available" && v.PoolAssignable
		v.PoolStatusLabel, v.PoolStatusLabelEN = PoolMemberStatusLabels(v.State, v.Enabled, v.AliasEnabled, v.PoolAssignable)
		page.Items = append(page.Items, v)
	}
	return page, rows.Err()
}

// PoolMemberStatusLabels returns consistent bilingual pool status labels shared by
// the pool list API and the private-relay aliases list API (X3 alignment).
func PoolMemberStatusLabels(state string, accountEnabled, aliasEnabled, poolAssignable bool) (string, string) {
	switch {
	case state == "available" && poolAssignable:
		return "可参与分配", "Available for assignment"
	case !aliasEnabled:
		return "别名已停用", "Alias Disabled"
	case !accountEnabled:
		return "主号已停用", "Account Disabled"
	case state == "leased":
		return "租用中", "Leased"
	case state == "used":
		return "已领用", "Claimed"
	default:
		return "池内停派（别名启用）", "Pool Paused (Alias Active)"
	}
}

type AliasPoolStatus struct {
	State      string
	Assignable bool
}

// LookupAliasPoolStatuses fetches pool_members.state together with the live
// poolClaimableAliasSQL eligibility (including account_self_heal quarantine,
// v2 credential readiness, and durable consumption/shared exclusions) so the
// aliases directory renders the exact same assignability as actual pool claims.
func (s *Store) LookupAliasPoolStatuses(ctx context.Context, aliasIDs []int64) (map[int64]AliasPoolStatus, error) {
	result := make(map[int64]AliasPoolStatus, len(aliasIDs))
	if len(aliasIDs) == 0 {
		return result, nil
	}
	seen := make(map[int64]struct{}, len(aliasIDs))
	placeholders := make([]string, 0, len(aliasIDs))
	args := make([]any, 0, len(aliasIDs))
	for _, id := range aliasIDs {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}
	if len(placeholders) == 0 {
		return result, nil
	}
	rows, err := s.queryContext(ctx, `SELECT m.alias_id, (`+poolSnapshotMemberStateSQL+`), (`+poolClaimableAliasSQL+`)
		FROM pool_members m
		JOIN aliases al ON al.id = m.alias_id
		JOIN accounts a ON a.id = al.account_id
		WHERE m.alias_id IN (`+strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("lookup alias pool statuses: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var state string
		var claimable bool
		if err := rows.Scan(&id, &state, &claimable); err != nil {
			return nil, err
		}
		result[id] = AliasPoolStatus{
			State:      state,
			Assignable: state == "available" && claimable,
		}
	}
	return result, rows.Err()
}

// LookupAliasPoolStates preserves the string-only map helper on top of LookupAliasPoolStatuses.
func (s *Store) LookupAliasPoolStates(ctx context.Context, aliasIDs []int64) (map[int64]string, error) {
	statuses, err := s.LookupAliasPoolStatuses(ctx, aliasIDs)
	if err != nil {
		return nil, err
	}
	result := make(map[int64]string, len(statuses))
	for id, st := range statuses {
		result[id] = st.State
	}
	return result, nil
}

const poolLeaseSelect = `SELECT l.id,COALESCE(l.alias_id,0),l.address,l.client_id,c.project,l.request_id,l.state,l.lease_mode,l.created_at,l.expires_at,l.updated_at
 FROM pool_leases l JOIN pool_clients c ON c.id=l.client_id `

func scanPoolLease(row rowScanner) (PoolLease, error) {
	var v PoolLease
	var created, expires, updated int64
	err := row.Scan(&v.ID, &v.AliasID, &v.Address, &v.ClientID, &v.Project, &v.RequestID, &v.State, &v.LeaseMode, &created, &expires, &updated)
	if v.LeaseMode == "" {
		v.LeaseMode = PoolClientModeExclusive
	}
	v.CreatedAt = time.Unix(0, created).UTC()
	v.ExpiresAt = time.Unix(0, expires).UTC()
	v.UpdatedAt = time.Unix(0, updated).UTC()
	v.GroupLabel = "公共默认池"
	v.GroupLabelEN = "Default Shared Pool"
	return v, err
}

func (s *Store) ListPoolLeases(ctx context.Context, clientID, state string, limit, offset int) (PoolPage[PoolLease], error) {
	return s.listPoolLeases(ctx, clientID, state, limit, offset, true, false)
}

func (s *Store) ListPoolLeasesWithOptions(ctx context.Context, clientID, state string, limit, offset int, includeOrphaned bool) (PoolPage[PoolLease], error) {
	return s.listPoolLeases(ctx, clientID, state, limit, offset, true, includeOrphaned)
}

func (s *Store) ListPoolLeasesFiltered(ctx context.Context, clientID, state string, limit, offset int, includeReleased, includeOrphaned bool) (PoolPage[PoolLease], error) {
	return s.listPoolLeases(ctx, clientID, state, limit, offset, includeReleased, includeOrphaned)
}

func (s *Store) listPoolLeases(ctx context.Context, clientID, state string, limit, offset int, includeReleased, includeOrphaned bool) (PoolPage[PoolLease], error) {
	page := PoolPage[PoolLease]{Items: []PoolLease{}}
	summary, err := s.PoolLeaseSummary(ctx, clientID, s.now())
	if err != nil {
		return page, err
	}
	page.Summary = &summary
	var conds []string
	var args []any
	if clientID != "" {
		conds = append(conds, `l.client_id=?`)
		args = append(args, clientID)
	}
	if state != "" {
		conds = append(conds, `l.state=?`)
		args = append(args, state)
	} else if !includeReleased {
		conds = append(conds, `l.state IN ('leased','used','retiring')`)
	}
	if !includeOrphaned {
		conds = append(conds, `NOT (l.state IN ('retired','released','expired') AND l.alias_id IS NULL)`)
	}
	where := ""
	if len(conds) > 0 {
		where = ` WHERE ` + strings.Join(conds, ` AND `)
	}
	if err := s.queryRowContext(ctx, `SELECT COUNT(*) FROM pool_leases l`+where, args...).Scan(&page.Total); err != nil {
		return page, err
	}
	pageArgs := append(append([]any(nil), args...), limit, offset)
	rows, err := s.queryContext(ctx, poolLeaseSelect+where+` ORDER BY `+listOrderBy(ctx, "pool/leases", "l.created_at DESC,l.id")+` LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		v, err := scanPoolLease(rows)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, v)
	}
	return page, rows.Err()
}

// PoolLeaseAliases reads the alias and parent enablement together for a claim response.
func (s *Store) PoolLeaseAliases(ctx context.Context, leases []PoolLease) (map[int64]domain.Alias, error) {
	ids := make([]int64, 0, len(leases))
	for _, lease := range leases {
		if lease.AliasID > 0 && (lease.State == "leased" || lease.State == "used") {
			ids = append(ids, lease.AliasID)
		}
	}
	out := make(map[int64]domain.Alias, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.queryContext(ctx, `SELECT `+aliasColumns+aliasJoins+` WHERE al.id=ANY($1::bigint[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		alias, err := scanAlias(rows)
		if err != nil {
			return nil, err
		}
		out[alias.ID] = alias
	}
	return out, rows.Err()
}

func (s *Store) GetPoolLease(ctx context.Context, id, clientID string) (PoolLease, error) {
	if err := ctx.Err(); err != nil {
		return PoolLease{}, err
	}
	key := mailboxCacheKey{kind: mailboxPoolLeaseKey, hash: id, root: clientID}
	cached, stamp := s.cachedMailbox(key)
	if v, ok := cached.(PoolLease); ok && (v.State != "leased" || s.now().Before(v.ExpiresAt)) {
		return v, nil
	}
	v, err := scanPoolLease(s.queryRowContext(ctx, poolLeaseSelect+` WHERE l.id=? AND (?='' OR l.client_id=?)`, id, clientID, clientID))
	if err == nil && (v.State != "leased" || s.now().Before(v.ExpiresAt)) {
		s.mailboxCache.put(key, stamp, v)
	}
	return v, err
}

func (s *Store) InspectPoolLeaseAliasID(ctx context.Context, clientID, leaseID string) (int64, string, error) {
	var aliasID int64
	var state string
	err := s.queryRowContext(ctx, `SELECT COALESCE(alias_id,0), state FROM pool_leases WHERE id=? AND (?='' OR client_id=?)`, leaseID, clientID, clientID).Scan(&aliasID, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", ErrNotFound
	}
	if err != nil {
		return 0, "", err
	}
	return aliasID, state, nil
}

func (s *Store) hasActiveAliasPublicationLeaseTx(ctx context.Context, tx *sql.Tx, aliasID int64, clientID string) (bool, error) {
	nowNano := time.Now().UnixNano()
	aliasScope := fmt.Sprintf("alias:%d", aliasID)
	var active bool
	var err error
	if clientID != "" {
		err = s.txQueryRowContext(ctx, tx, `SELECT EXISTS(
			SELECT 1 FROM credential_publish_leases
			WHERE expires_at>? AND (scope='*' OR scope=? OR scope=?)
		)`, nowNano, aliasScope, "client:"+clientID).Scan(&active)
	} else {
		err = s.txQueryRowContext(ctx, tx, `SELECT EXISTS(
			SELECT 1 FROM credential_publish_leases
			WHERE expires_at>? AND (scope='*' OR scope=?)
		)`, nowNano, aliasScope).Scan(&active)
	}
	if err != nil || active {
		return active, err
	}
	return s.checkForeignFastPathLeaseTx(ctx, tx)
}

func (s *Store) poolRequestLeasesTx(ctx context.Context, tx *sql.Tx, clientID, requestID string) ([]PoolLease, error) {
	rows, err := s.txQueryContext(ctx, tx, poolLeaseSelect+` WHERE l.client_id=? AND l.request_id=? ORDER BY l.id`, clientID, requestID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []PoolLease{}
	for rows.Next() {
		v, err := scanPoolLease(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

// RefreshPool adds only addresses created after opting an account into the pool.
// Existing addresses are enrolled explicitly so previously used mail stays out.
func (s *Store) RefreshPool(ctx context.Context) error {
	_, err := s.RefreshPoolWithStats(ctx)
	return err
}

const poolEnrollReconcileInterval = 10 * time.Minute

func (s *Store) enrollNewPoolCandidates(ctx context.Context) error {
	nowNano := s.now().UTC().UnixNano()
	dirty := s.poolEnrollDirty.Swap(false)
	lastFull := s.poolEnrollLastFullAt.Load()
	if !dirty && lastFull > 0 && nowNano >= lastFull && nowNano-lastFull < int64(poolEnrollReconcileInterval) {
		return nil
	}
	restoreDirty := func() {
		if dirty {
			s.poolEnrollDirty.Store(true)
		}
	}

	var hasAutoEnrollAccounts bool
	if err := s.queryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM pool_accounts p
		JOIN accounts a ON a.id = p.account_id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id = a.id
		WHERE p.auto_enroll = TRUE
		  AND a.enabled = TRUE
		  AND COALESCE(ms.mailbox_type, 'icloud') = 'icloud'
	)`).Scan(&hasAutoEnrollAccounts); err != nil {
		restoreDirty()
		return err
	}
	if !hasAutoEnrollAccounts {
		s.poolEnrollLastFullAt.Store(nowNano)
		return nil
	}

	const maxBatches = 20
	var cursor int64
	for range maxBatches {
		ids, err := s.poolEnrollmentIDs(ctx, cursor)
		if err != nil {
			restoreDirty()
			return err
		}
		if len(ids) > 0 {
			if err := s.enrollPoolBatch(ctx, ids); err != nil {
				restoreDirty()
				return err
			}
			cursor = ids[len(ids)-1]
		}
		if len(ids) < poolEnrollBatchSize {
			s.poolEnrollLastFullAt.Store(nowNano)
			return nil
		}
	}
	// An exactly full final batch does not necessarily leave work for the next tick.
	var more bool
	if err := s.queryRowContext(ctx, `SELECT EXISTS(SELECT 1`+poolEnrollmentSQL+` AND al.id > $1)`, cursor).Scan(&more); err != nil {
		restoreDirty()
		return err
	}
	if more {
		s.poolEnrollDirty.Store(true)
	} else {
		s.poolEnrollLastFullAt.Store(nowNano)
	}
	return nil
}

const poolEnrollBatchSize = 500

// Recheck the complete candidate predicate under the write transaction's snapshot.
const poolEnrollmentSQL = ` FROM aliases al
	 JOIN pool_accounts p ON p.account_id=al.account_id
	 JOIN accounts a ON a.id=al.account_id
	 LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id
	 WHERE p.auto_enroll=TRUE
	 AND a.enabled=TRUE
	 AND al.enabled=TRUE AND al.auto_enroll_eligible=TRUE AND al.credential_mode='v2' AND al.credential_version>0
	 AND al.id>p.enroll_after
	 AND COALESCE(ms.mailbox_type,'icloud')='icloud'
	 AND COALESCE(al.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING'
	 AND NOT EXISTS (SELECT 1 FROM pool_members pm WHERE pm.alias_id = al.id)
	 AND ` + poolUnconsumedAliasSQL + ` AND ` + poolUnsharedAliasSQL

func (s *Store) poolEnrollmentIDs(ctx context.Context, cursor int64) ([]int64, error) {
	rows, err := s.queryContext(ctx, `SELECT al.id`+poolEnrollmentSQL+` AND al.id > $1 ORDER BY al.id LIMIT 500`, cursor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) enrollPoolBatch(ctx context.Context, ids []int64) error {
	tx, err := s.poolTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = s.txExecContext(ctx, tx, `INSERT INTO pool_members(alias_id,state,updated_at)
	 SELECT al.id,'available',$1`+poolEnrollmentSQL+` AND al.id = ANY($2::bigint[])
	 ORDER BY al.id FOR SHARE OF a,p SKIP LOCKED
	 ON CONFLICT(alias_id) DO NOTHING`, timestamp(s.now()), ids)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// NextPoolLeaseExpiry returns the earliest expiration timestamp among active
// leased pool_leases using the pool_lease_expiry(state, expires_at) index.
func (s *Store) NextPoolLeaseExpiry(ctx context.Context) (time.Time, bool, error) {
	var next sql.NullInt64
	if err := s.queryRowContext(ctx, `SELECT MIN(expires_at) FROM pool_leases WHERE lease_mode='exclusive' AND state='leased' AND expires_at>0`).Scan(&next); err != nil {
		return time.Time{}, false, err
	}
	if !next.Valid || next.Int64 <= 0 {
		return time.Time{}, false, nil
	}
	return timeFromTimestamp(next.Int64), true, nil
}

// RefreshPoolWithStats reports busy leases deferred to the next pass.
func (s *Store) RefreshPoolWithStats(ctx context.Context) (int, error) {
	if err := s.enrollNewPoolCandidates(ctx); err != nil {
		return 0, err
	}
	return s.expireDuePoolLeases(ctx)
}

func (s *Store) expireDuePoolLeases(ctx context.Context) (int, error) {
	rows, err := s.queryContext(ctx, `SELECT l.id FROM pool_leases l
		WHERE l.lease_mode='exclusive' AND l.state='leased' AND l.expires_at<=?
		AND NOT EXISTS (
			SELECT 1 FROM credential_publish_leases cpl
			WHERE cpl.expires_at>? AND (
				cpl.scope='*'
				OR (l.alias_id IS NOT NULL AND cpl.scope=('alias:' || CAST(l.alias_id AS TEXT)))
				OR cpl.scope=('client:' || l.client_id)
			)
		)
		ORDER BY l.expires_at,l.id LIMIT 50`, timestamp(s.now()), time.Now().UnixNano())
	if err != nil {
		return 0, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	sub, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	skipped, err := s.expirePoolBatch(sub, ids)
	if ctx.Err() != nil {
		return skipped, ctx.Err()
	}
	if err != nil && (errors.Is(sub.Err(), context.DeadlineExceeded) || isPoolRetirementBusy(err)) {
		return len(ids), nil
	}
	return skipped, err
}

func (s *Store) expirePoolBatch(ctx context.Context, ids []string) (int, error) {
	ctx = WithScopedMailboxInvalidation(ctx)
	var unlockLocalPublish func()
	defer func() {
		if unlockLocalPublish != nil {
			unlockLocalPublish()
		}
	}()
	tx, err := s.poolTx(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := timestamp(s.now())
	rows, err := s.txQueryContext(ctx, tx, `WITH parents AS MATERIALIZED (
		SELECT id FROM accounts WHERE id IN (
			SELECT al.account_id FROM aliases al JOIN pool_leases l ON l.alias_id=al.id WHERE l.id=ANY($1::text[])
		) ORDER BY id FOR UPDATE SKIP LOCKED
	)
	SELECT l.id,l.client_id,COALESCE(al.id,0),COALESCE(al.credential_version,0),
		EXISTS (SELECT 1 FROM pool_project_aliases p WHERE p.alias_id=al.id)
	FROM pool_leases l LEFT JOIN aliases al ON al.id=l.alias_id
	WHERE l.id=ANY($1) AND l.state='leased' AND l.expires_at<=$2
	AND (l.alias_id IS NULL OR al.account_id IN (SELECT id FROM parents))
	ORDER BY l.id FOR UPDATE OF l SKIP LOCKED`, ids, now)
	if err != nil {
		return 0, err
	}
	type dueRow struct {
		id, client       string
		aliasID, version int64
		shared           bool
	}
	var candidates []dueRow
	var allRotateScopes []string
	var scopeGroups [][]string
	for rows.Next() {
		var r dueRow
		if err := rows.Scan(&r.id, &r.client, &r.aliasID, &r.version, &r.shared); err != nil {
			rows.Close()
			return 0, err
		}
		candidates = append(candidates, r)
		var grp []string
		if r.aliasID > 0 {
			grp = append(grp, "alias:"+strconv.FormatInt(r.aliasID, 10))
		}
		if r.client != "" {
			grp = append(grp, "client:"+r.client)
		}
		scopeGroups = append(scopeGroups, grp)
		if r.aliasID > 0 && !r.shared {
			allRotateScopes = append(allRotateScopes, "alias:"+strconv.FormatInt(r.aliasID, 10), "client:"+r.client)
		}
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(candidates) == 0 {
		return len(ids), nil
	}
	if len(allRotateScopes) > 0 {
		if err := s.lockPublishScopesTx(ctx, tx, allRotateScopes, true); err != nil {
			return 0, err
		}
	}
	accepted, unlockLocal := s.LockAvailableLocalPublishScopesForMutation(scopeGroups)
	unlockLocalPublish = unlockLocal
	var batch poolCredentialBatch
	var locked []string
	var lockedAliases []int64
	for i, r := range candidates {
		if !accepted[i] {
			continue
		}
		locked = append(locked, r.id)
		lockedAliases = append(lockedAliases, r.aliasID)
		if r.aliasID > 0 && !r.shared {
			batch.ids = append(batch.ids, r.aliasID)
			batch.versions = append(batch.versions, r.version)
		}
	}
	if len(locked) == 0 {
		return len(ids), nil
	}
	if foreignBusy, foreignErr := s.checkForeignFastPathLeaseTx(ctx, tx); foreignErr != nil {
		return 0, foreignErr
	} else if foreignBusy {
		return len(ids), nil
	}
	if len(batch.ids) > 0 {
		if err := batch.issue(s); err != nil {
			return 0, err
		}
	}
	// Shared aliases keep credentials. Consumed addresses never return to
	// circulation. Orphan leases close without touching a member.
	var expired int
	err = s.txQueryRowContext(ctx, tx, `WITH due AS MATERIALIZED (
		SELECT l.id,l.alias_id FROM pool_leases l WHERE l.id=ANY($10::text[])
		AND NOT EXISTS (SELECT 1 FROM credential_publish_leases p WHERE p.expires_at>$11
			AND p.scope IN ('*','alias:'||l.alias_id::text,'client:'||l.client_id))
	), eligible AS (
		SELECT alias_id AS id FROM due
	), `+rotatePoolBatchSQL+`, closing AS (
		UPDATE pool_leases l SET state='expired',updated_at=$9 FROM due d
		WHERE d.id=l.id AND (d.alias_id IS NULL OR d.alias_id IN (SELECT id FROM rotated)
			OR EXISTS (SELECT 1 FROM pool_project_aliases p WHERE p.alias_id=d.alias_id))
		RETURNING l.alias_id
	), changes AS MATERIALIZED (
		SELECT al.id,CASE WHEN NOT (`+poolUnsharedAliasSQL+`) THEN 'shared_lease'
			WHEN NOT (`+poolUnconsumedAliasSQL+`) THEN 'consumed' ELSE '' END AS reason
		FROM closing c JOIN aliases al ON al.id=c.alias_id
	), live AS (
		UPDATE pool_members SET state=CASE WHEN reason='' THEN 'available' ELSE 'paused' END,
			updated_at=$9,paused_reason=reason,paused_reason_updated_at=CASE WHEN reason='' THEN 0 ELSE $9 END
		FROM changes WHERE alias_id=changes.id
	), suspended AS (
		UPDATE pool_suspended_members SET state=CASE WHEN reason='' THEN 'available' ELSE 'paused' END,
			updated_at=$9,paused_reason=reason,paused_reason_updated_at=CASE WHEN reason='' THEN 0 ELSE $9 END
		FROM changes WHERE alias_id=changes.id
	)
	SELECT count(*) FROM closing`, append(batch.args(now), locked, time.Now().UnixNano())...).Scan(&expired)
	if err != nil {
		return 0, err
	}
	invalidate := func() {
		for i, id := range locked {
			s.InvalidatePoolLeaseScope(id, lockedAliases[i])
		}
	}
	invalidate()
	defer invalidate()
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(ids) - expired, nil
}

// PoolCreationAllowed is an optional scheduler gate. The plan keeps advancing
// while stocked, so resuming after a claim preserves the hourly pacing.
func (s *Store) PoolCreationAllowed(ctx context.Context, accountID int64) (bool, error) {
	var target int
	var auto bool
	var after int64
	err := s.queryRowContext(ctx, `SELECT auto_enroll,target,enroll_after FROM pool_accounts WHERE account_id=?`, accountID).Scan(&auto, &target, &after)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !auto || target == 0 {
		return true, nil
	}
	var count int
	err = s.queryRowContext(ctx, `SELECT COUNT(*) FROM aliases al LEFT JOIN pool_members m ON m.alias_id=al.id
	 WHERE al.account_id=? AND al.enabled=TRUE AND al.credential_mode='v2' AND al.credential_version>0
	 AND `+poolUnconsumedAliasSQL+` AND `+poolUnsharedAliasSQL+`
	 AND (m.state='available' OR (m.alias_id IS NULL AND al.auto_enroll_eligible=TRUE AND al.id>?))`, accountID, after).Scan(&count)
	return count < target, err
}

func (s *Store) PoolLeaseSummary(ctx context.Context, clientID string, now time.Time) (v PoolLeaseSummary, err error) {
	err = s.queryRowContext(ctx, `SELECT COUNT(*),
 COALESCE(SUM(CASE WHEN state='leased' AND expires_at>? THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN state='used' THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN state IN ('released','expired') OR (state='leased' AND expires_at<=?) THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN state='retiring' THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN state='retired' THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN state='used' AND COALESCE(alias_id,0)=0 THEN 1 ELSE 0 END),0)
 FROM pool_leases WHERE (?='' OR client_id=?)`, timestamp(now), timestamp(now), clientID, clientID).Scan(&v.TotalAll, &v.ActiveLeasing, &v.ConsumedUsed, &v.ReleasedOrExpiredCount, &v.RetiringCount, &v.RetiredCount, &v.ConsumedDeletedAliasCount)
	v.ActiveOccupied = v.ActiveLeasing + v.ConsumedUsed
	v.ClosedHistory = v.ReleasedOrExpiredCount + v.RetiringCount + v.RetiredCount
	return
}
