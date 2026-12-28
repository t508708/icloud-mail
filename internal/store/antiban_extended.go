package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

func (s *Store) migrateEgressBreakerStates(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS egress_breaker_states (
		egress_key TEXT PRIMARY KEY,
		state_json TEXT NOT NULL,
		open_until TIMESTAMPTZ,
		tripped_by_risk BOOLEAN NOT NULL DEFAULT FALSE,
		affected_account_count INTEGER NOT NULL DEFAULT 0,
		updated_at TIMESTAMPTZ NOT NULL
	)`)
	if err != nil {
		return fmt.Errorf("create egress breaker states: %w", err)
	}
	return nil
}

func (s *Store) migrateAccountProxyEgressProfiles(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS account_proxy_egress_profiles (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		route_fingerprint TEXT NOT NULL DEFAULT '',
		exit_ip TEXT NOT NULL DEFAULT '',
		exit_subnet24 TEXT NOT NULL DEFAULT '',
		country_code TEXT NOT NULL DEFAULT '',
		region_name TEXT NOT NULL DEFAULT '',
		city TEXT NOT NULL DEFAULT '',
		timezone TEXT NOT NULL DEFAULT '',
		asn TEXT NOT NULL DEFAULT '',
		as_org TEXT NOT NULL DEFAULT '',
		ip_type TEXT NOT NULL DEFAULT 'unknown',
		match_status TEXT NOT NULL DEFAULT 'unknown',
		match_detail TEXT NOT NULL DEFAULT '',
		probed_at TIMESTAMPTZ NOT NULL,
		updated_at TIMESTAMPTZ NOT NULL
	)`)
	if err != nil {
		return fmt.Errorf("create account proxy egress profiles: %w", err)
	}
	return nil
}

func (s *Store) migrateAccountAntiBanEventsAndWarmup(ctx context.Context, tx *sql.Tx) error {
	if _, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS account_antiban_events (
		id BIGSERIAL PRIMARY KEY,
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		kind TEXT NOT NULL,
		reason TEXT NOT NULL DEFAULT '',
		detail TEXT NOT NULL DEFAULT '',
		egress_key TEXT NOT NULL DEFAULT '',
		created_at TIMESTAMPTZ NOT NULL
	)`); err != nil {
		return fmt.Errorf("create account antiban events: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `CREATE INDEX IF NOT EXISTS idx_account_antiban_events_account_kind_created ON account_antiban_events (account_id, kind, created_at DESC)`); err != nil {
		return fmt.Errorf("create account antiban events account index: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `CREATE INDEX IF NOT EXISTS idx_account_antiban_events_kind_created ON account_antiban_events (kind, created_at DESC)`); err != nil {
		return fmt.Errorf("create account antiban events kind index: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS account_warmup_exemptions (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		exempt BOOLEAN NOT NULL DEFAULT FALSE,
		reason TEXT NOT NULL DEFAULT '',
		updated_by TEXT NOT NULL DEFAULT '',
		updated_at TIMESTAMPTZ NOT NULL
	)`); err != nil {
		return fmt.Errorf("create account warmup exemptions: %w", err)
	}
	return nil
}

func (s *Store) nowUTC() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func (s *Store) ListFamilyGroupAccountIDs(ctx context.Context, accountID int64) (string, []int64, error) {
	var roster sql.NullString
	err := s.queryRowContext(ctx, `SELECT members_json FROM apple_family_snapshots
		WHERE account_id = ? AND (member = TRUE OR organizer = TRUE)`, accountID).Scan(&roster)
	if errors.Is(err, sql.ErrNoRows) {
		return "", []int64{}, nil
	}
	if err != nil {
		return "", nil, err
	}
	var snapshot domain.FamilySnapshot
	if decodeFamilyMembers(roster.String, &snapshot) != nil {
		return "", []int64{}, nil
	}
	// Include non-local identities so the fingerprint is independent of local bindings.
	logins := make([]string, 0, len(snapshot.Members))
	for _, member := range snapshot.Members {
		if login := strings.ToLower(strings.TrimSpace(member.AppleID)); login != "" {
			logins = append(logins, login)
		}
	}
	if len(logins) == 0 {
		return "", []int64{}, nil
	}
	slices.Sort(logins)
	sum := sha256.Sum256([]byte(strings.Join(slices.Compact(logins), "\n")))
	members, err := s.ResolveFamilyMembers(ctx, snapshot.Members)
	if err != nil {
		return "", nil, err
	}
	ids := make([]int64, 0, len(members))
	for _, member := range members {
		if member.LocalAccountID > 0 && member.AppleID != "" {
			ids = append(ids, member.LocalAccountID)
		}
	}
	slices.Sort(ids)
	return "family:" + hex.EncodeToString(sum[:8]), slices.Compact(ids), nil
}

func (s *Store) ListNativeDeviceCiphertexts(ctx context.Context) ([]domain.NativeDevice, error) {
	rows, err := s.queryContext(ctx, `SELECT account_id, device_ciphertext FROM apple_native_devices ORDER BY account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.NativeDevice{}
	for rows.Next() {
		var item domain.NativeDevice
		if err := rows.Scan(&item.AccountID, &item.DeviceCiphertext); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) ListLatestFamilyObservationEvents(ctx context.Context, since time.Time) ([]domain.AccountAntiBanEvent, error) {
	rows, err := s.queryContext(ctx, `SELECT id, account_id, kind, reason, egress_key, created_at FROM (
		SELECT id, account_id, kind, reason, egress_key, created_at,
			ROW_NUMBER() OVER (PARTITION BY account_id ORDER BY created_at DESC, id DESC) AS rn
		FROM account_antiban_events
		WHERE kind IN (?, ?) AND created_at >= ?
	) AS recent WHERE rn = 1`, domain.AntiBanEventKindFamilyObserve, domain.AntiBanEventKindFamilyObserveCleared, since.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []domain.AccountAntiBanEvent
	for rows.Next() {
		var item domain.AccountAntiBanEvent
		if err := rows.Scan(&item.ID, &item.AccountID, &item.Kind, &item.Reason, &item.EgressKey, &item.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

type SensitiveVelocityCount struct {
	AccountID  int64
	Kind       string
	LastReason string
	LastAt     time.Time
	Count24h   int
}

func (s *Store) ListSensitiveVelocityCounts(ctx context.Context, since time.Time) ([]SensitiveVelocityCount, error) {
	rows, err := s.queryContext(ctx, `SELECT account_id, kind, reason, created_at, event_count FROM (
		SELECT account_id, kind, reason, created_at,
			COUNT(*) OVER (PARTITION BY account_id, kind) AS event_count,
			ROW_NUMBER() OVER (PARTITION BY account_id, kind ORDER BY created_at DESC, id DESC) AS rn
		FROM account_antiban_events
		WHERE kind IN (?, ?, ?, ?) AND created_at >= ?
	) AS recent WHERE rn = 1`, domain.AntiBanEventKindSensitiveOp, domain.AntiBanEventKindGiftCardRedeem,
		domain.AntiBanEventKindICloudPlusSub, domain.AntiBanEventKindFamilyChange, since.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []SensitiveVelocityCount
	for rows.Next() {
		var item SensitiveVelocityCount
		if err := rows.Scan(&item.AccountID, &item.Kind, &item.LastReason, &item.LastAt, &item.Count24h); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) SaveEgressBreakerState(ctx context.Context, state domain.EgressBreakerPersistedState) error {
	egressKey := strings.TrimSpace(state.EgressKey)
	if egressKey == "" {
		return fmt.Errorf("egress_key is required")
	}
	stateJSON := strings.TrimSpace(state.StateJSON)
	if stateJSON == "" {
		stateJSON = "{}"
	}
	updatedAt := state.UpdatedAt.UTC()
	if state.UpdatedAt.IsZero() {
		updatedAt = s.nowUTC()
	}
	var openUntil any
	if state.OpenUntil != nil && !state.OpenUntil.IsZero() {
		openUntil = state.OpenUntil.UTC()
	}
	_, err := s.execContext(ctx, `INSERT INTO egress_breaker_states(
			egress_key, state_json, open_until, tripped_by_risk, affected_account_count, updated_at
		) VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(egress_key) DO UPDATE SET
			state_json = excluded.state_json,
			open_until = excluded.open_until,
			tripped_by_risk = excluded.tripped_by_risk,
			affected_account_count = excluded.affected_account_count,
			updated_at = excluded.updated_at`,
		egressKey, stateJSON, openUntil, state.TrippedByRisk, state.AffectedAccountCount, updatedAt)
	return err
}

func (s *Store) DeleteEgressBreakerState(ctx context.Context, egressKey string) error {
	_, err := s.execContext(ctx, `DELETE FROM egress_breaker_states WHERE egress_key = ?`, strings.TrimSpace(egressKey))
	return err
}

func (s *Store) DeleteAccountEgressBreakerStates(ctx context.Context, accountID int64) (int64, error) {
	if accountID <= 0 {
		return 0, nil
	}
	suffix := fmt.Sprintf("|acct:%d", accountID)
	res, err := s.execContext(ctx, `DELETE FROM egress_breaker_states WHERE RIGHT(egress_key, LENGTH(?)) = ?`, suffix, suffix)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}

func (s *Store) DeleteOrphanAccountEgressBreakerStates(ctx context.Context, now time.Time, riskRetention time.Duration) (int64, error) {
	if now.IsZero() {
		now = s.nowUTC()
	} else {
		now = now.UTC()
	}
	if riskRetention <= 0 {
		riskRetention = 7 * 24 * time.Hour
	}
	riskCutoff := now.Add(-riskRetention)
	res, err := s.execContext(ctx, `DELETE FROM egress_breaker_states
		WHERE (
			egress_key ~ '\|acct:[0-9]{1,18}$'
			AND NOT EXISTS (
				SELECT 1 FROM accounts a
				WHERE a.id::text = substring(egress_key FROM '\|acct:([0-9]{1,18})$')
			)
		) OR (
			open_until IS NOT NULL
			AND open_until < ?
			AND (tripped_by_risk = FALSE OR updated_at < ?)
		)`, now, riskCutoff)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}

func (s *Store) ListEgressBreakerStates(ctx context.Context) ([]domain.EgressBreakerPersistedState, error) {
	items := []domain.EgressBreakerPersistedState{}
	rows, err := s.queryContext(ctx, `SELECT egress_key, state_json, open_until, tripped_by_risk, affected_account_count, updated_at
		FROM egress_breaker_states
		ORDER BY updated_at DESC, egress_key ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item domain.EgressBreakerPersistedState
		var openUntil sql.NullTime
		if err := rows.Scan(
			&item.EgressKey,
			&item.StateJSON,
			&openUntil,
			&item.TrippedByRisk,
			&item.AffectedAccountCount,
			&item.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if openUntil.Valid {
			t := openUntil.Time.UTC()
			item.OpenUntil = &t
		}
		item.UpdatedAt = item.UpdatedAt.UTC()
		items = append(items, item)
	}
	return items, rows.Err()
}

const accountProxyEgressProfileUpsertSQL = `INSERT INTO account_proxy_egress_profiles(
			account_id, route_fingerprint, exit_ip, exit_subnet24, country_code, region_name,
			city, timezone, asn, as_org, ip_type, match_status, match_detail, probed_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET
			route_fingerprint = excluded.route_fingerprint,
			exit_ip = excluded.exit_ip,
			exit_subnet24 = excluded.exit_subnet24,
			country_code = excluded.country_code,
			region_name = excluded.region_name,
			city = excluded.city,
			timezone = excluded.timezone,
			asn = excluded.asn,
			as_org = excluded.as_org,
			ip_type = excluded.ip_type,
			match_status = excluded.match_status,
			match_detail = excluded.match_detail,
			probed_at = excluded.probed_at,
			updated_at = excluded.updated_at`

func (s *Store) accountProxyEgressProfileUpsertArgs(profile domain.ProxyEgressProfile) []any {
	now := s.nowUTC()
	probedAt := profile.ProbedAt.UTC()
	if profile.ProbedAt.IsZero() {
		probedAt = now
	}
	updatedAt := profile.UpdatedAt.UTC()
	if profile.UpdatedAt.IsZero() {
		updatedAt = now
	}
	ipType := strings.TrimSpace(profile.IPType)
	if ipType == "" {
		ipType = domain.ProxyIPTypeUnknown
	}
	matchStatus := strings.TrimSpace(profile.MatchStatus)
	if matchStatus == "" {
		matchStatus = domain.GeoMatchStatusUnknown
	}
	return []any{
		profile.AccountID,
		strings.TrimSpace(profile.RouteFingerprint),
		strings.TrimSpace(profile.ExitIP),
		strings.TrimSpace(profile.ExitSubnet24),
		strings.TrimSpace(profile.CountryCode),
		strings.TrimSpace(profile.RegionName),
		strings.TrimSpace(profile.City),
		strings.TrimSpace(profile.Timezone),
		strings.TrimSpace(profile.ASN),
		strings.TrimSpace(profile.ASOrg),
		ipType,
		matchStatus,
		strings.TrimSpace(profile.MatchDetail),
		probedAt,
		updatedAt,
	}
}

func (s *Store) UpsertAccountProxyEgressProfile(ctx context.Context, profile domain.ProxyEgressProfile) error {
	if profile.AccountID <= 0 {
		return fmt.Errorf("account_id must be positive")
	}
	_, err := s.execContext(ctx, accountProxyEgressProfileUpsertSQL, s.accountProxyEgressProfileUpsertArgs(profile)...)
	return err
}

// UpsertAccountProxyEgressProfileIfProxyUnchanged 在与账号更新同序的 accounts 行级锁事务内，
// 原子校验账号启用态与代理配置未变更后再落库出口五维画像，避免并发切换代理时旧探针回写污染。
func (s *Store) UpsertAccountProxyEgressProfileIfProxyUnchanged(ctx context.Context, profile domain.ProxyEgressProfile, guard domain.ProxyEgressProfileGuard) (bool, error) {
	if profile.AccountID <= 0 {
		return false, fmt.Errorf("account_id must be positive")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin proxy egress profile upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := s.lockAccountVersionForUpdate(ctx, tx, profile.AccountID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}

	var (
		accountEnabled bool
		proxyEnabled   bool
		proxyRevision  int64
		endpointCT     string
		upstreamCT     string
	)
	err = s.txQueryRowContext(ctx, tx, `SELECT a.enabled,
			COALESCE(ap.enabled, FALSE),
			COALESCE(ap.revision, 0),
			COALESCE(ap.endpoint_ciphertext, ''),
			COALESCE(ap.upstream_ciphertext, '')
		FROM accounts a
		LEFT JOIN account_proxy_configs ap ON ap.account_id = a.id
		WHERE a.id = ?`, profile.AccountID).
		Scan(&accountEnabled, &proxyEnabled, &proxyRevision, &endpointCT, &upstreamCT)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check account proxy before egress profile upsert: %w", err)
	}
	if guard.RequireAccountEnabled && !accountEnabled {
		return false, nil
	}
	if proxyEnabled != guard.ProxyEnabled ||
		proxyRevision != guard.ProxyRevision ||
		endpointCT != guard.EndpointCiphertext ||
		upstreamCT != guard.UpstreamCiphertext {
		return false, nil
	}
	if _, err := s.txExecContext(ctx, tx, accountProxyEgressProfileUpsertSQL, s.accountProxyEgressProfileUpsertArgs(profile)...); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit proxy egress profile upsert: %w", err)
	}
	return true, nil
}

func (s *Store) GetAccountProxyEgressProfile(ctx context.Context, accountID int64) (domain.ProxyEgressProfile, error) {
	var profile domain.ProxyEgressProfile
	err := s.queryRowContext(ctx, `SELECT account_id, route_fingerprint, exit_ip, exit_subnet24, country_code, region_name,
			city, timezone, asn, as_org, ip_type, match_status, match_detail, probed_at, updated_at
		FROM account_proxy_egress_profiles
		WHERE account_id = ?`, accountID).
		Scan(
			&profile.AccountID,
			&profile.RouteFingerprint,
			&profile.ExitIP,
			&profile.ExitSubnet24,
			&profile.CountryCode,
			&profile.RegionName,
			&profile.City,
			&profile.Timezone,
			&profile.ASN,
			&profile.ASOrg,
			&profile.IPType,
			&profile.MatchStatus,
			&profile.MatchDetail,
			&profile.ProbedAt,
			&profile.UpdatedAt,
		)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ProxyEgressProfile{}, ErrNotFound
	}
	if err != nil {
		return domain.ProxyEgressProfile{}, err
	}
	if profile.IPType == "" {
		profile.IPType = domain.ProxyIPTypeUnknown
	}
	if profile.MatchStatus == "" {
		profile.MatchStatus = domain.GeoMatchStatusUnknown
	}
	profile.ProbedAt = profile.ProbedAt.UTC()
	profile.UpdatedAt = profile.UpdatedAt.UTC()
	return profile, nil
}

func (s *Store) DeleteAccountProxyEgressProfile(ctx context.Context, accountID int64) error {
	if accountID <= 0 {
		return nil
	}
	_, err := s.execContext(ctx, `DELETE FROM account_proxy_egress_profiles WHERE account_id = ?`, accountID)
	return err
}

func (s *Store) ListAccountProxyEgressProfiles(ctx context.Context) ([]domain.ProxyEgressProfile, error) {
	items := []domain.ProxyEgressProfile{}
	rows, err := s.queryContext(ctx, `SELECT account_id, route_fingerprint, exit_ip, exit_subnet24, country_code, region_name,
			city, timezone, asn, as_org, ip_type, match_status, match_detail, probed_at, updated_at
		FROM account_proxy_egress_profiles
		ORDER BY account_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var profile domain.ProxyEgressProfile
		if err := rows.Scan(
			&profile.AccountID,
			&profile.RouteFingerprint,
			&profile.ExitIP,
			&profile.ExitSubnet24,
			&profile.CountryCode,
			&profile.RegionName,
			&profile.City,
			&profile.Timezone,
			&profile.ASN,
			&profile.ASOrg,
			&profile.IPType,
			&profile.MatchStatus,
			&profile.MatchDetail,
			&profile.ProbedAt,
			&profile.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if profile.IPType == "" {
			profile.IPType = domain.ProxyIPTypeUnknown
		}
		if profile.MatchStatus == "" {
			profile.MatchStatus = domain.GeoMatchStatusUnknown
		}
		profile.ProbedAt = profile.ProbedAt.UTC()
		profile.UpdatedAt = profile.UpdatedAt.UTC()
		items = append(items, profile)
	}
	return items, rows.Err()
}

func (s *Store) RecordAccountAntiBanEvent(ctx context.Context, event domain.AccountAntiBanEvent) error {
	if event.AccountID <= 0 {
		return fmt.Errorf("account_id must be positive")
	}
	kind := strings.TrimSpace(event.Kind)
	if kind == "" {
		return fmt.Errorf("event kind is required")
	}
	createdAt := event.CreatedAt.UTC()
	if event.CreatedAt.IsZero() {
		createdAt = s.nowUTC()
	}
	_, err := s.execContext(ctx, `INSERT INTO account_antiban_events(
			account_id, kind, reason, detail, egress_key, created_at
		) VALUES(?, ?, ?, ?, ?, ?)`,
		event.AccountID,
		kind,
		strings.TrimSpace(event.Reason),
		strings.TrimSpace(event.Detail),
		strings.TrimSpace(event.EgressKey),
		createdAt,
	)
	if err == nil && createdAt.Unix()%64 == 0 {
		// 轻量机会式清理 14 天前历史事件，防止高敏操作审计表无限膨胀。
		_, _ = s.execContext(ctx, `WITH batch AS (
			SELECT id FROM account_antiban_events
			WHERE created_at < ? AND kind <> ?
			ORDER BY created_at ASC, id ASC LIMIT 500
		) DELETE FROM account_antiban_events WHERE id IN (SELECT id FROM batch)`, createdAt.Add(-14*24*time.Hour), domain.AntiBanEventKindTrustedPhoneSeen)
	}
	return err
}

func validTrustedPhoneSource(source string) bool {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "native", "store", "web":
		return true
	default:
		return false
	}
}

// RecordTrustedPhoneSnapshot keeps one complete latest snapshot per account and
// discovery source. The advisory lock serializes concurrent discovery results.
func (s *Store) RecordTrustedPhoneSnapshot(ctx context.Context, snapshot domain.TrustedPhoneSnapshot) error {
	if snapshot.AccountID <= 0 {
		return fmt.Errorf("account_id must be positive")
	}
	snapshot.Source = strings.ToLower(strings.TrimSpace(snapshot.Source))
	if !validTrustedPhoneSource(snapshot.Source) {
		return fmt.Errorf("invalid trusted phone source")
	}
	snapshot.AccountIdentity = domain.NormalizeEmail(snapshot.AccountIdentity)
	if snapshot.AccountIdentity == "" || len(snapshot.Phones) == 0 {
		return fmt.Errorf("trusted phone snapshot must include account identity and phones")
	}
	observedAt := snapshot.ObservedAt.UTC()
	if snapshot.ObservedAt.IsZero() || observedAt.After(s.nowUTC().Add(5*time.Minute)) {
		return fmt.Errorf("invalid trusted phone observation time")
	}
	for _, phone := range snapshot.Phones {
		if !strings.HasPrefix(phone.Fingerprint, "v1:") || phone.DialCode == "" || phone.LastDigits == "" || phone.MaskedSample == "" {
			return fmt.Errorf("incomplete trusted phone observation")
		}
	}
	snapshot.ObservedAt = observedAt
	detail, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = s.txExecContext(ctx, tx, `SELECT pg_advisory_xact_lock(hashtextextended('trusted_phone_snapshot:' || ?::text, 0))`, snapshot.AccountID); err != nil {
		return err
	}
	var email, appleLoginID string
	if err = s.txQueryRowContext(ctx, tx, `SELECT email, apple_login_id FROM accounts WHERE id = ?`, snapshot.AccountID).Scan(&email, &appleLoginID); err != nil {
		return err
	}
	identity := domain.NormalizeEmail(appleLoginID)
	if identity == "" {
		identity = domain.NormalizeEmail(email)
	}
	if identity == "" || identity != snapshot.AccountIdentity {
		return ErrCredentialsChanged
	}

	var latestID int64
	var latestAt time.Time
	err = s.txQueryRowContext(ctx, tx, `SELECT id, created_at FROM account_antiban_events
		WHERE account_id = ? AND kind = ? AND reason = ?
		ORDER BY created_at DESC, id DESC LIMIT 1 FOR UPDATE`, snapshot.AccountID, domain.AntiBanEventKindTrustedPhoneSeen, snapshot.Source).
		Scan(&latestID, &latestAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if latestID > 0 {
		if _, err = s.txExecContext(ctx, tx, `DELETE FROM account_antiban_events
			WHERE account_id = ? AND kind = ? AND reason = ? AND id <> ?`, snapshot.AccountID, domain.AntiBanEventKindTrustedPhoneSeen, snapshot.Source, latestID); err != nil {
			return err
		}
		if !observedAt.After(latestAt.UTC()) {
			return tx.Commit()
		}
		_, err = s.txExecContext(ctx, tx, `UPDATE account_antiban_events
			SET detail = ?, egress_key = '', created_at = ? WHERE id = ?`, string(detail), observedAt, latestID)
	} else {
		_, err = s.txExecContext(ctx, tx, `INSERT INTO account_antiban_events(account_id, kind, reason, detail, egress_key, created_at)
			VALUES(?, ?, ?, ?, '', ?)`, snapshot.AccountID, domain.AntiBanEventKindTrustedPhoneSeen, snapshot.Source, string(detail), observedAt)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListLatestTrustedPhoneSnapshots(ctx context.Context) ([]domain.TrustedPhoneSnapshot, error) {
	rows, err := s.queryContext(ctx, `SELECT detail FROM (
		SELECT DISTINCT ON (account_id, reason) account_id, reason, detail, created_at, id
		FROM account_antiban_events
		WHERE kind = ?
		ORDER BY account_id, reason, created_at DESC, id DESC
	) AS latest ORDER BY account_id, reason`, domain.AntiBanEventKindTrustedPhoneSeen)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.TrustedPhoneSnapshot{}
	for rows.Next() {
		var detail string
		if err := rows.Scan(&detail); err != nil {
			return nil, err
		}
		var snapshot domain.TrustedPhoneSnapshot
		if json.Unmarshal([]byte(detail), &snapshot) != nil || snapshot.AccountID <= 0 || !validTrustedPhoneSource(snapshot.Source) || len(snapshot.Phones) == 0 {
			continue
		}
		snapshot.ObservedAt = snapshot.ObservedAt.UTC()
		items = append(items, snapshot)
	}
	return items, rows.Err()
}

func (s *Store) PruneAccountAntiBanEventsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.execContext(ctx, `DELETE FROM account_antiban_events WHERE created_at < ? AND kind <> ?`, cutoff.UTC(), domain.AntiBanEventKindTrustedPhoneSeen)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *Store) CountAccountAntiBanEventsSince(ctx context.Context, accountID int64, kind string, since time.Time) (int, error) {
	var count int
	err := s.queryRowContext(ctx, `SELECT COUNT(*)
		FROM account_antiban_events
		WHERE account_id = ? AND kind = ? AND created_at >= ?`,
		accountID, strings.TrimSpace(kind), since.UTC()).Scan(&count)
	return count, err
}

func (s *Store) ListAccountAntiBanEventsSince(ctx context.Context, kind string, since time.Time) ([]domain.AccountAntiBanEvent, error) {
	items := []domain.AccountAntiBanEvent{}
	kind = strings.TrimSpace(kind)
	var (
		rows *sql.Rows
		err  error
	)
	if kind == "" {
		rows, err = s.queryContext(ctx, `SELECT id, account_id, kind, reason, detail, egress_key, created_at
			FROM account_antiban_events
			WHERE created_at >= ?
			ORDER BY created_at DESC, id DESC
			LIMIT 5000`,
			since.UTC())
	} else {
		rows, err = s.queryContext(ctx, `SELECT id, account_id, kind, reason, detail, egress_key, created_at
			FROM account_antiban_events
			WHERE kind = ? AND created_at >= ?
			ORDER BY created_at DESC, id DESC
			LIMIT 5000`,
			kind, since.UTC())
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item domain.AccountAntiBanEvent
		if err := rows.Scan(
			&item.ID,
			&item.AccountID,
			&item.Kind,
			&item.Reason,
			&item.Detail,
			&item.EgressKey,
			&item.CreatedAt,
		); err != nil {
			return nil, err
		}
		item.CreatedAt = item.CreatedAt.UTC()
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) SetAccountWarmupExemption(ctx context.Context, exemption domain.AccountWarmupExemption) error {
	if exemption.AccountID <= 0 {
		return fmt.Errorf("account_id must be positive")
	}
	updatedAt := exemption.UpdatedAt.UTC()
	if exemption.UpdatedAt.IsZero() {
		updatedAt = s.nowUTC()
	}
	_, err := s.execContext(ctx, `INSERT INTO account_warmup_exemptions(
			account_id, exempt, reason, updated_by, updated_at
		) VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET
			exempt = excluded.exempt,
			reason = excluded.reason,
			updated_by = excluded.updated_by,
			updated_at = excluded.updated_at`,
		exemption.AccountID,
		exemption.Exempt,
		strings.TrimSpace(exemption.Reason),
		strings.TrimSpace(exemption.UpdatedBy),
		updatedAt,
	)
	return err
}

func (s *Store) GetAccountWarmupExemption(ctx context.Context, accountID int64) (domain.AccountWarmupExemption, error) {
	var exemption domain.AccountWarmupExemption
	err := s.queryRowContext(ctx, `SELECT account_id, exempt, reason, updated_by, updated_at
		FROM account_warmup_exemptions
		WHERE account_id = ?`, accountID).
		Scan(
			&exemption.AccountID,
			&exemption.Exempt,
			&exemption.Reason,
			&exemption.UpdatedBy,
			&exemption.UpdatedAt,
		)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.AccountWarmupExemption{
			AccountID: accountID,
			Exempt:    false,
		}, nil
	}
	if err != nil {
		return domain.AccountWarmupExemption{}, err
	}
	exemption.UpdatedAt = exemption.UpdatedAt.UTC()
	return exemption, nil
}

func (s *Store) ListAccountWarmupExemptions(ctx context.Context) (map[int64]domain.AccountWarmupExemption, error) {
	items := make(map[int64]domain.AccountWarmupExemption)
	rows, err := s.queryContext(ctx, `SELECT account_id, exempt, reason, updated_by, updated_at
		FROM account_warmup_exemptions
		ORDER BY account_id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item domain.AccountWarmupExemption
		if err := rows.Scan(
			&item.AccountID,
			&item.Exempt,
			&item.Reason,
			&item.UpdatedBy,
			&item.UpdatedAt,
		); err != nil {
			return nil, err
		}
		item.UpdatedAt = item.UpdatedAt.UTC()
		items[item.AccountID] = item
	}
	return items, rows.Err()
}

func (s *Store) GetAccountTrustedSince(ctx context.Context, accountID int64) (*time.Time, error) {
	var trustedTS sql.NullInt64
	err := s.queryRowContext(ctx, `SELECT COALESCE(
			LEAST(
				CASE WHEN d.created_at > 0 THEN d.created_at END,
				CASE WHEN s.authenticated_at > 0 THEN s.authenticated_at END,
				(SELECT MIN(g.activated_at * 1000000)
				 FROM device_generations g
					WHERE g.account_id = a.id AND g.status='active' AND g.activated_at IS NOT NULL AND g.activated_at > 0)
			),
			CASE WHEN a.created_at > 0 THEN a.created_at END
		) AS trusted_since
		FROM accounts a
		LEFT JOIN apple_native_devices d ON d.account_id = a.id
		LEFT JOIN apple_native_sessions s ON s.account_id = a.id
		WHERE a.id = ?`, accountID).Scan(&trustedTS)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !trustedTS.Valid || trustedTS.Int64 <= 0 {
		return nil, nil
	}
	t := timeFromTimestamp(trustedTS.Int64)
	return &t, nil
}

func (s *Store) ListAccountTrustedSinceMap(ctx context.Context) (map[int64]time.Time, error) {
	result := make(map[int64]time.Time)
	rows, err := s.queryContext(ctx, `SELECT a.id,
			COALESCE(
				LEAST(
					CASE WHEN d.created_at > 0 THEN d.created_at END,
					CASE WHEN s.authenticated_at > 0 THEN s.authenticated_at END,
					dg.min_activated_at * 1000000
				),
				CASE WHEN a.created_at > 0 THEN a.created_at END
			) AS trusted_since
		FROM accounts a
		LEFT JOIN apple_native_devices d ON d.account_id = a.id
		LEFT JOIN apple_native_sessions s ON s.account_id = a.id
		LEFT JOIN (
			SELECT account_id, MIN(activated_at) AS min_activated_at
			FROM device_generations
			WHERE status='active' AND activated_at IS NOT NULL AND activated_at > 0
			GROUP BY account_id
		) dg ON dg.account_id = a.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			accountID int64
			trustedTS sql.NullInt64
		)
		if err := rows.Scan(&accountID, &trustedTS); err != nil {
			return nil, err
		}
		if trustedTS.Valid && trustedTS.Int64 > 0 {
			result[accountID] = timeFromTimestamp(trustedTS.Int64)
		}
	}
	return result, rows.Err()
}
