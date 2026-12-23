package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

type PoolIntentRequest struct {
	Service           string `json:"service"`
	SenderDomain      string `json:"sender_domain"`
	SubjectKeyword    string `json:"subject_keyword"`
	FreshOnly         bool   `json:"fresh_only"`
	TTLSeconds        int    `json:"ttl_seconds"`
	AutoReleaseOnCode bool   `json:"auto_release_on_code"`
	RequestID         string `json:"request_id"`
}

type PoolIntentMessage struct {
	From       string    `json:"from"`
	Subject    string    `json:"subject"`
	ReceivedAt time.Time `json:"received_at"`
}

type PoolIntent struct {
	ID             string             `json:"intent_id"`
	Status         string             `json:"status"`
	Service        string             `json:"service"`
	Address        string             `json:"address"`
	LeaseID        string             `json:"lease_id"`
	ExpiresAt      time.Time          `json:"expires_at"`
	StatusURL      string             `json:"status_url"`
	OTPCode        string             `json:"otp_code,omitempty"`
	MessageSummary *PoolIntentMessage `json:"message_summary,omitempty"`
	AutoReleased   bool               `json:"auto_released"`
	ClientID       string             `json:"-"`
	CreatedAt      time.Time          `json:"-"`
	Options        PoolIntentRequest  `json:"-"`
}

// Aliases normalize to the same service so a spelling change cannot reuse an address.
var poolIntentDomains = map[string][]string{
	"chatgpt":  {"openai.com", "tm.openai.com"},
	"claude":   {"anthropic.com", "claude.ai"},
	"github":   {"github.com"},
	"google":   {"google.com", "accounts.google.com"},
	"apple":    {"apple.com", "id.apple.com"},
	"discord":  {"discord.com", "discordapp.com"},
	"telegram": {"telegram.org"},
	"x":        {"x.com", "twitter.com"},
	"stripe":   {"stripe.com"},
	"vercel":   {"vercel.com"},
	"cursor":   {"cursor.com", "cursor.sh"},
	"notion":   {"notion.so", "makenotion.com"},
	"custom":   {},
}

func normalizePoolIntent(input PoolIntentRequest) (PoolIntentRequest, error) {
	input.Service = strings.ToLower(strings.TrimSpace(input.Service))
	switch input.Service {
	case "openai":
		input.Service = "chatgpt"
	case "anthropic":
		input.Service = "claude"
	case "twitter":
		input.Service = "x"
	}
	input.SenderDomain = strings.ToLower(strings.TrimSpace(input.SenderDomain))
	input.SubjectKeyword = strings.ToLower(strings.TrimSpace(input.SubjectKeyword))
	if _, ok := poolIntentDomains[input.Service]; !ok || input.TTLSeconds < 60 || input.TTLSeconds > 86400 || len([]rune(input.SubjectKeyword)) > 200 {
		return input, ErrPoolInput
	}
	if input.SenderDomain != "" {
		if len(input.SenderDomain) > 253 || !strings.Contains(input.SenderDomain, ".") {
			return input, ErrPoolInput
		}
		for _, label := range strings.Split(input.SenderDomain, ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return input, ErrPoolInput
			}
			for _, r := range label {
				if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
					return input, ErrPoolInput
				}
			}
		}
	}
	if input.Service == "custom" && input.SenderDomain == "" && input.SubjectKeyword == "" {
		return input, ErrPoolInput
	}
	return input, nil
}

func (s *Store) migratePoolIntents(ctx context.Context, tx *sql.Tx) error {
	for _, query := range []string{
		`CREATE TABLE IF NOT EXISTS pool_intents (
		 id TEXT PRIMARY KEY, client_id TEXT NOT NULL REFERENCES pool_clients(id), request_id TEXT NOT NULL,
		 lease_id TEXT UNIQUE REFERENCES pool_leases(id) ON DELETE SET NULL, service TEXT NOT NULL, address TEXT NOT NULL,
		 options_json TEXT NOT NULL, status TEXT NOT NULL CHECK(status IN ('waiting','fulfilled','expired','cancelled')),
		 otp_code TEXT NOT NULL DEFAULT '', message_summary TEXT NOT NULL DEFAULT '', auto_released BOOLEAN NOT NULL DEFAULT FALSE,
		 created_at BIGINT NOT NULL, expires_at BIGINT NOT NULL, fulfilled_at BIGINT NOT NULL DEFAULT 0,
		 UNIQUE(client_id,request_id))`,
		`CREATE INDEX IF NOT EXISTS pool_intents_service_address ON pool_intents(service,lower(trim(address))) WHERE status='fulfilled'`,
		`CREATE INDEX IF NOT EXISTS pool_intents_client_created ON pool_intents(client_id,created_at)`,
	} {
		if _, err := s.txExecContext(ctx, tx, query); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CreatePoolIntent(ctx context.Context, clientID string, input PoolIntentRequest) (PoolIntent, error) {
	input, err := normalizePoolIntent(input)
	if err != nil {
		return PoolIntent{}, err
	}
	existing, err := scanPoolIntent(s.queryRowContext(ctx, poolIntentSelect+` WHERE client_id=? AND request_id=?`, clientID, input.RequestID))
	if err == nil {
		if existing.Options != input {
			return PoolIntent{}, ErrPoolRequestConflict
		}
		return existing, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return PoolIntent{}, err
	}
	_, err = s.claimPool(ctx, clientID, PoolClaim{RequestID: input.RequestID, Count: 1, TTLSeconds: input.TTLSeconds}, &input)
	if err != nil {
		if existing, lookupErr := scanPoolIntent(s.queryRowContext(ctx, poolIntentSelect+` WHERE client_id=? AND request_id=?`, clientID, input.RequestID)); lookupErr == nil && existing.Options == input {
			return existing, nil
		}
		return PoolIntent{}, err
	}
	return scanPoolIntent(s.queryRowContext(ctx, poolIntentSelect+` WHERE client_id=? AND request_id=?`, clientID, input.RequestID))
}

func (s *Store) insertPoolIntentTx(ctx context.Context, tx *sql.Tx, input PoolIntentRequest, lease PoolLease) error {
	id, err := poolID()
	if err != nil {
		return err
	}
	options, err := json.Marshal(input)
	if err != nil {
		return err
	}
	_, err = s.txExecContext(ctx, tx, `INSERT INTO pool_intents(id,client_id,request_id,lease_id,service,address,options_json,status,created_at,expires_at)
	 VALUES(?,?,?,?,?,?,?,'waiting',?,?)`, "int_"+id, lease.ClientID, input.RequestID, lease.ID, input.Service, lease.Address, string(options), timestamp(lease.CreatedAt), timestamp(lease.ExpiresAt))
	return err
}

const poolIntentSelect = `SELECT id,client_id,COALESCE(lease_id,''),service,address,options_json,status,otp_code,message_summary,auto_released,created_at,expires_at FROM pool_intents`

func scanPoolIntent(row rowScanner) (PoolIntent, error) {
	var v PoolIntent
	var options, summary string
	var created, expires int64
	err := row.Scan(&v.ID, &v.ClientID, &v.LeaseID, &v.Service, &v.Address, &options, &v.Status, &v.OTPCode, &summary, &v.AutoReleased, &created, &expires)
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal([]byte(options), &v.Options); err != nil {
		return v, err
	}
	if summary != "" {
		if err := json.Unmarshal([]byte(summary), &v.MessageSummary); err != nil {
			return v, err
		}
	}
	v.CreatedAt, v.ExpiresAt = timeFromTimestamp(created), timeFromTimestamp(expires)
	v.StatusURL = "/api/v1/pool/intents/" + v.ID
	return v, nil
}

func (s *Store) GetPoolIntent(ctx context.Context, clientID, id string) (PoolIntent, error) {
	return scanPoolIntent(s.queryRowContext(ctx, poolIntentSelect+` WHERE id=? AND client_id=?`, id, clientID))
}

type PoolIntentServiceStats struct {
	Service           string  `json:"service"`
	Requests          int64   `json:"requests"`
	Fulfilled         int64   `json:"fulfilled"`
	Waiting           int64   `json:"waiting"`
	Expired           int64   `json:"expired"`
	Cancelled         int64   `json:"cancelled"`
	HitRate           float64 `json:"hit_rate"`
	AvgFulfillMS      float64 `json:"avg_fulfill_ms"`
	Source            string  `json:"source,omitempty"`
	StandardClaims    int64   `json:"standard_claims,omitempty"`
	StandardClaims30d int64   `json:"standard_claims_30d,omitempty"`
	Messages24h       int64   `json:"messages_24h,omitempty"`
	OTP24h            int64   `json:"otp_24h,omitempty"`
	OTPAllTime        int64   `json:"otp_all_time,omitempty"`
}

type PoolIntentSummary struct {
	Window                  string    `json:"window"`
	UpdatedAt               time.Time `json:"updated_at"`
	IntentTotal             int64     `json:"intent_total"`
	IntentFulfilled         int64     `json:"intent_fulfilled"`
	IntentWaiting           int64     `json:"intent_waiting"`
	IntentExpired           int64     `json:"intent_expired"`
	IntentCancelled         int64     `json:"intent_cancelled"`
	IntentHitRate           float64   `json:"intent_hit_rate"`
	IntentAvgFulfillMS      float64   `json:"intent_avg_fulfill_ms"`
	PoolAvailable           int64     `json:"pool_available"`
	PoolEnrolled            int64     `json:"pool_enrolled"`
	Claims24h               int64     `json:"claims_24h"`
	Claims7d                int64     `json:"claims_7d"`
	Claims30d               int64     `json:"claims_30d"`
	ClaimsAllTime           int64     `json:"claims_all_time"`
	Messages24h             int64     `json:"messages_24h"`
	Messages7d              int64     `json:"messages_7d"`
	MessagesAllTime         int64     `json:"messages_all_time"`
	OTP24h                  int64     `json:"otp_24h"`
	OTP7d                   int64     `json:"otp_7d"`
	OTPAllTime              int64     `json:"otp_all_time"`
	StandardProjectsEnabled int64     `json:"standard_projects_enabled"`
}

type PoolIntentOverview struct {
	Items            []PoolIntentServiceStats `json:"items"`
	ObservedServices []PoolIntentServiceStats `json:"observed_services"`
	Summary          PoolIntentSummary        `json:"summary"`
}

var knownIntentServiceOrder = []string{
	"chatgpt", "claude", "github", "google", "apple", "discord",
	"telegram", "x", "stripe", "vercel", "cursor", "notion",
}

func matchKnownIntentServiceByProject(project string) string {
	p := strings.ToLower(strings.TrimSpace(project))
	if p == "" {
		return ""
	}
	switch p {
	case "chatgpt", "openai":
		return "chatgpt"
	case "claude", "anthropic":
		return "claude"
	case "x", "twitter", "x.com", "twitter.com":
		return "x"
	}
	for _, svc := range knownIntentServiceOrder {
		if svc != "x" && p == svc {
			return svc
		}
	}
	for _, kw := range []struct {
		token   string
		service string
	}{
		{"chatgpt", "chatgpt"},
		{"openai", "chatgpt"},
		{"claude", "claude"},
		{"anthropic", "claude"},
		{"github", "github"},
		{"google", "google"},
		{"apple", "apple"},
		{"discord", "discord"},
		{"telegram", "telegram"},
		{"twitter", "x"},
		{"stripe", "stripe"},
		{"vercel", "vercel"},
		{"cursor", "cursor"},
		{"notion", "notion"},
	} {
		if strings.Contains(p, kw.token) {
			return kw.service
		}
	}
	for _, part := range strings.FieldsFunc(p, func(r rune) bool {
		return r == '-' || r == '_' || r == ' ' || r == '.' || r == '/' || r == ':'
	}) {
		if part == "x" {
			return "x"
		}
	}
	return ""
}

func matchIntentServiceBySenders(senders []domain.MailAddress) string {
	for _, svc := range knownIntentServiceOrder {
		domains := poolIntentDomains[svc]
		if len(domains) == 0 {
			continue
		}
		if _, ok := matchIntentSenderAddress(senders, domains); ok {
			return svc
		}
	}
	return ""
}

func (s *Store) PoolIntentStats(ctx context.Context) ([]PoolIntentServiceStats, error) {
	rows, err := s.queryContext(ctx, `SELECT service,COUNT(*),
	 COALESCE(SUM(CASE WHEN status='fulfilled' THEN 1 ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN status='waiting' THEN 1 ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN status='expired' THEN 1 ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN status='cancelled' THEN 1 ELSE 0 END),0),
	 COALESCE(AVG(CASE WHEN status='fulfilled' THEN (fulfilled_at-created_at)/1000000.0 END),0)
	 FROM pool_intents GROUP BY service ORDER BY service`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []PoolIntentServiceStats{}
	for rows.Next() {
		var item PoolIntentServiceStats
		if err := rows.Scan(&item.Service, &item.Requests, &item.Fulfilled, &item.Waiting, &item.Expired, &item.Cancelled, &item.AvgFulfillMS); err != nil {
			return nil, err
		}
		if item.Requests > 0 {
			item.HitRate = float64(item.Fulfilled) / float64(item.Requests)
		}
		item.Source = "intent"
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) PoolIntentOverview(ctx context.Context, now time.Time) (PoolIntentOverview, error) {
	now = now.UTC()
	overview := PoolIntentOverview{
		Items:            []PoolIntentServiceStats{},
		ObservedServices: []PoolIntentServiceStats{},
		Summary: PoolIntentSummary{
			Window:    "all_time",
			UpdatedAt: now,
		},
	}
	items, err := s.PoolIntentStats(ctx)
	if err != nil {
		return overview, err
	}
	overview.Items = items
	var weightedFulfillMS float64
	for _, item := range items {
		overview.Summary.IntentTotal += item.Requests
		overview.Summary.IntentFulfilled += item.Fulfilled
		overview.Summary.IntentWaiting += item.Waiting
		overview.Summary.IntentExpired += item.Expired
		overview.Summary.IntentCancelled += item.Cancelled
		weightedFulfillMS += item.AvgFulfillMS * float64(item.Fulfilled)
	}
	if overview.Summary.IntentTotal > 0 {
		overview.Summary.IntentHitRate = float64(overview.Summary.IntentFulfilled) / float64(overview.Summary.IntentTotal)
	}
	if overview.Summary.IntentFulfilled > 0 {
		overview.Summary.IntentAvgFulfillMS = weightedFulfillMS / float64(overview.Summary.IntentFulfilled)
	}

	poolStatus, err := s.PublicPoolStatus(ctx, now)
	if err != nil {
		return overview, err
	}
	overview.Summary.PoolAvailable = poolStatus.AvailableAliases
	overview.Summary.PoolEnrolled = poolStatus.EnrolledAliases
	overview.Summary.Claims24h = poolStatus.Claims24h
	overview.Summary.Claims7d = poolStatus.Claims7d
	overview.Summary.Claims30d = poolStatus.Claims30d
	overview.Summary.Messages24h = poolStatus.Messages24h
	overview.Summary.OTP24h = poolStatus.OTP24h

	if err := s.queryRowContext(ctx, `SELECT COUNT(*) FROM pool_leases`).Scan(&overview.Summary.ClaimsAllTime); err != nil {
		return overview, err
	}
	if err := s.queryRowContext(ctx, `SELECT COUNT(*) FROM pool_clients WHERE deleted_at=0 AND enabled=TRUE`).Scan(&overview.Summary.StandardProjectsEnabled); err != nil {
		return overview, err
	}
	ts24h := timestamp(now.Add(-24 * time.Hour))
	ts7d := timestamp(now.Add(-7 * 24 * time.Hour))
	ts30d := timestamp(now.Add(-30 * 24 * time.Hour))
	var msg24h, otp24h int64
	if err := s.queryRowContext(ctx, `SELECT
	 COALESCE(SUM(CASE WHEN m.created_at>=? THEN 1 ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN m.created_at>=? THEN 1 ELSE 0 END),0),
	 COUNT(*),
	 COALESCE(SUM(CASE WHEN m.created_at>=? AND am.otp<>'' THEN 1 ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN m.created_at>=? AND am.otp<>'' THEN 1 ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN am.otp<>'' THEN 1 ELSE 0 END),0)
	 FROM alias_messages am JOIN archived_messages m ON m.id=am.message_id`, ts24h, ts7d, ts24h, ts7d).Scan(
		&msg24h,
		&overview.Summary.Messages7d,
		&overview.Summary.MessagesAllTime,
		&otp24h,
		&overview.Summary.OTP7d,
		&overview.Summary.OTPAllTime,
	); err != nil {
		return overview, err
	}
	overview.Summary.Messages24h = msg24h
	overview.Summary.OTP24h = otp24h

	observed := make(map[string]*PoolIntentServiceStats, len(items))
	getOrCreate := func(svc string) *PoolIntentServiceStats {
		if existing, ok := observed[svc]; ok {
			return existing
		}
		entry := &PoolIntentServiceStats{Service: svc}
		observed[svc] = entry
		return entry
	}
	for _, item := range items {
		copied := item
		observed[copied.Service] = &copied
	}

	projRows, err := s.queryContext(ctx, `SELECT c.project, COUNT(l.id), COALESCE(SUM(CASE WHEN l.created_at>=? THEN 1 ELSE 0 END),0)
	 FROM pool_clients c LEFT JOIN pool_leases l ON l.client_id=c.id
	 GROUP BY c.project`, ts30d)
	if err != nil {
		return overview, err
	}
	for projRows.Next() {
		var project string
		var claimsAll, claims30d int64
		if err := projRows.Scan(&project, &claimsAll, &claims30d); err != nil {
			projRows.Close()
			return overview, err
		}
		if claimsAll == 0 && claims30d == 0 {
			continue
		}
		svc := matchKnownIntentServiceByProject(project)
		if svc == "" {
			continue
		}
		entry := getOrCreate(svc)
		entry.StandardClaims += claimsAll
		entry.StandardClaims30d += claims30d
	}
	if err := projRows.Err(); err != nil {
		projRows.Close()
		return overview, err
	}
	projRows.Close()

	msgRows, err := s.queryContext(ctx, `SELECT am.otp, m.from_json, m.created_at
	 FROM alias_messages am JOIN archived_messages m ON m.id=am.message_id
	 ORDER BY m.created_at DESC LIMIT 2000`)
	if err != nil {
		return overview, err
	}
	for msgRows.Next() {
		var otp, fromJSON string
		var createdAt int64
		if err := msgRows.Scan(&otp, &fromJSON, &createdAt); err != nil {
			msgRows.Close()
			return overview, err
		}
		var senders []domain.MailAddress
		if err := json.Unmarshal([]byte(fromJSON), &senders); err != nil {
			continue
		}
		svc := matchIntentServiceBySenders(senders)
		if svc == "" {
			continue
		}
		entry := getOrCreate(svc)
		if createdAt >= ts24h {
			entry.Messages24h++
			if otp != "" {
				entry.OTP24h++
			}
		}
		if otp != "" {
			entry.OTPAllTime++
		}
	}
	if err := msgRows.Err(); err != nil {
		msgRows.Close()
		return overview, err
	}
	msgRows.Close()

	overview.ObservedServices = make([]PoolIntentServiceStats, 0, len(observed))
	for _, entry := range observed {
		hasIntent := entry.Requests > 0
		hasStandard := entry.StandardClaims > 0 || entry.StandardClaims30d > 0 || entry.Messages24h > 0 || entry.OTP24h > 0 || entry.OTPAllTime > 0
		switch {
		case hasIntent && hasStandard:
			entry.Source = "hybrid"
		case hasIntent:
			entry.Source = "intent"
		default:
			entry.Source = "standard_pool"
		}
		overview.ObservedServices = append(overview.ObservedServices, *entry)
	}
	sort.Slice(overview.ObservedServices, func(i, j int) bool {
		a, b := overview.ObservedServices[i], overview.ObservedServices[j]
		aIntent, bIntent := a.Requests > 0, b.Requests > 0
		if aIntent != bIntent {
			return aIntent
		}
		aScore := a.OTP24h + a.StandardClaims30d + a.OTPAllTime + a.StandardClaims
		bScore := b.OTP24h + b.StandardClaims30d + b.OTPAllTime + b.StandardClaims
		if aScore != bScore {
			return aScore > bScore
		}
		if a.Requests != b.Requests {
			return a.Requests > b.Requests
		}
		return a.Service < b.Service
	})
	return overview, nil
}
