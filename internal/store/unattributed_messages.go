package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/mail"
)

type UnattributedMessage struct {
	ID            int64 `json:"id"`
	ReceiverID    int64 `json:"receiver_id"`
	SourceVersion int64 `json:"source_version"`
	mail.SharedPendingMessage
	Status            string     `json:"status"`
	AssignedAccountID *int64     `json:"assigned_account_id,omitempty"`
	AssignedAliasID   *int64     `json:"assigned_alias_id,omitempty"`
	ResolvedByAdminID *int64     `json:"resolved_by_admin_id,omitempty"`
	ResolvedAt        *time.Time `json:"resolved_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	RawContentPath    string     `json:"-"`
	RawContentBytes   int64      `json:"raw_content_bytes,omitempty"`
	RawContentSHA256  string     `json:"raw_content_sha256,omitempty"`
	CanManage         bool       `json:"can_manage"`
}

// MigrateUnattributedMessages is called by the central migration transaction.
func (s *Store) MigrateUnattributedMessages(ctx context.Context, tx *sql.Tx) error {
	id := "BIGSERIAL PRIMARY KEY"
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS unattributed_messages (id ` + id + `, receiver_id BIGINT NOT NULL REFERENCES mail_receivers(id) ON DELETE CASCADE, source_version BIGINT NOT NULL CHECK(source_version>0), uid_validity BIGINT NOT NULL CHECK(uid_validity>0), source_uid BIGINT NOT NULL CHECK(source_uid>0), message_id TEXT NOT NULL DEFAULT '', subject TEXT NOT NULL DEFAULT '', from_addr TEXT NOT NULL DEFAULT '', to_headers_json TEXT NOT NULL DEFAULT '[]', snippet TEXT NOT NULL DEFAULT '', received_at BIGINT NOT NULL, reason TEXT NOT NULL, internal_date BIGINT NOT NULL, status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','assigned','discarded')), assigned_account_id BIGINT REFERENCES accounts(id) ON DELETE SET NULL, assigned_alias_id BIGINT REFERENCES aliases(id) ON DELETE SET NULL, resolved_by_admin_id BIGINT REFERENCES admins(id) ON DELETE SET NULL, resolved_at BIGINT, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL, UNIQUE(receiver_id,source_version,uid_validity,source_uid))`,
		`CREATE INDEX IF NOT EXISTS unattributed_messages_pending ON unattributed_messages(receiver_id,status,id)`,
		`CREATE INDEX IF NOT EXISTS unattributed_messages_status_received ON unattributed_messages(status,received_at DESC)`,
		`CREATE TABLE IF NOT EXISTS shared_receiver_sync_states (receiver_id BIGINT NOT NULL REFERENCES mail_receivers(id) ON DELETE CASCADE, source_version BIGINT NOT NULL, uid_validity BIGINT NOT NULL, last_uid BIGINT NOT NULL, updated_at BIGINT NOT NULL, PRIMARY KEY(receiver_id,source_version))`,
	} {
		if _, err := s.txExecContext(ctx, tx, q); err != nil {
			return err
		}
	}
	return s.migrateArchiveIntegrity(ctx, tx)
}

func scanSharedReceiverState(row rowScanner) (*domain.IMAPSyncState, error) {
	var state domain.IMAPSyncState
	var validity, uid, updated int64
	err := row.Scan(&validity, &uid, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if validity < 1 || validity > int64(^uint32(0)) || uid < 0 || uid > int64(^uint32(0)) {
		return nil, fmt.Errorf("invalid shared receiver cursor")
	}
	state.UIDValidity, state.LastUID, state.UpdatedAt = uint32(validity), uint32(uid), timeFromTimestamp(updated)
	return &state, nil
}

func (s *Store) GetSharedReceiverState(ctx context.Context, receiverID, version int64) (*domain.IMAPSyncState, error) {
	return scanSharedReceiverState(s.queryRowContext(ctx, `SELECT uid_validity,last_uid,updated_at FROM shared_receiver_sync_states WHERE receiver_id=? AND source_version=?`, receiverID, version))
}

func (s *Store) putUnattributedMessageTx(ctx context.Context, tx *sql.Tx, receiverID, version int64, p mail.SharedPendingMessage, content stagedArchiveContent, now time.Time) error {
	if receiverID < 1 || version < 1 || p.UID == 0 || p.UIDValidity == 0 || p.Reason == "" {
		return fmt.Errorf("invalid unattributed message identity")
	}
	if len(p.Subject) > 4096 {
		p.Subject = p.Subject[:4096]
	}
	if len(p.MessageID) > 1024 {
		p.MessageID = p.MessageID[:1024]
	}
	if len(p.FromAddr) > 4096 {
		p.FromAddr = p.FromAddr[:4096]
	}
	if len(p.Snippet) > 4096 {
		p.Snippet = p.Snippet[:4096]
	}
	if p.ToHeadersJSON == "" {
		p.ToHeadersJSON = "[]"
	}
	if len(p.ToHeadersJSON) > 256<<10 || !json.Valid([]byte(p.ToHeadersJSON)) {
		return fmt.Errorf("invalid recipient metadata")
	}
	if p.ReceivedAt.IsZero() {
		p.ReceivedAt = p.InternalDate
	}
	_, err := s.txExecContext(ctx, tx, `INSERT INTO unattributed_messages(receiver_id,source_version,uid_validity,source_uid,message_id,subject,from_addr,to_headers_json,snippet,received_at,reason,internal_date,created_at,updated_at,raw_content_path,raw_content_bytes,raw_content_sha256) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(receiver_id,source_version,uid_validity,source_uid) DO UPDATE SET
		raw_content_path=CASE WHEN unattributed_messages.raw_content_path='' THEN excluded.raw_content_path ELSE unattributed_messages.raw_content_path END,
		raw_content_bytes=CASE WHEN unattributed_messages.raw_content_path='' THEN excluded.raw_content_bytes ELSE unattributed_messages.raw_content_bytes END,
		raw_content_sha256=CASE WHEN unattributed_messages.raw_content_path='' THEN excluded.raw_content_sha256 ELSE unattributed_messages.raw_content_sha256 END`, receiverID, version, int64(p.UIDValidity), int64(p.UID), sanitizePostgresText(p.MessageID), sanitizePostgresText(p.Subject), sanitizePostgresText(p.FromAddr), sanitizePostgresText(p.ToHeadersJSON), sanitizePostgresText(p.Snippet), timestamp(p.ReceivedAt), p.Reason, timestamp(p.InternalDate), timestamp(now), timestamp(now), content.path, content.bytes, content.sha256)
	return err
}

// ApplySharedReceiverBatch publishes the complete source observation atomically.
func (s *Store) ApplySharedReceiverBatch(ctx context.Context, receiver domain.MailReceiver, accounts []domain.Account, aliases []domain.Alias, previous *domain.IMAPSyncState, batch mail.SharedReceiverBatch) error {
	defer s.cleanupArchiveInputs(batch.Messages)
	defer s.cleanupUnattributedInputs(batch.Pending)
	if receiver.ID < 1 || receiver.SourceVersion < 1 || batch.State.UIDValidity == 0 {
		return ErrAliasMailboxSyncStale
	}
	ids := make([]int64, 0, len(accounts))
	for _, a := range accounts {
		ids = append(ids, a.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var unlocks []func()
	releaseAccountLocks := func() {
		for i := len(unlocks) - 1; i >= 0; i-- {
			unlocks[i]()
		}
		unlocks = nil
	}
	defer releaseAccountLocks()
	for i, id := range ids {
		if i > 0 && id == ids[i-1] {
			return ErrAliasMailboxSyncStale
		}
		unlocks = append(unlocks, s.lockMailArchiveAccount(id))
	}
	quarantineLocked := len(batch.Pending) > 0
	if quarantineLocked {
		s.unattributedArchiveMu.Lock()
	}
	defer func() {
		if quarantineLocked {
			s.unattributedArchiveMu.Unlock()
		}
	}()
	if receiver.ReceiverType == domain.ReceiveModeWebmail {
		messages, err := s.preserveExistingWebmailArchive(ctx, batch.Messages)
		if err != nil {
			return err
		}
		batch.Messages = messages
	}
	staged, err := s.stageArchiveMessages(ctx, batch.Messages, receiver.ReceiverType == domain.ReceiveModeIMAP)
	if err != nil {
		return err
	}
	committed := false
	var pendingContent map[uint32]stagedArchiveContent
	defer func() {
		if !committed {
			s.cleanupPublishedArchive(staged)
			s.cleanupUnattributedPublished(ctx, pendingContent)
		}
	}()
	pendingContent, err = s.stageUnattributedMessages(receiver, batch.Pending)
	if err != nil {
		return err
	}
	publication, err := s.beginArchivePublication(ctx, true)
	if err != nil {
		return err
	}
	defer publication.Rollback()
	tx := publication.Tx
	current, err := scanMailReceiver(s.txQueryRowContext(ctx, tx, `SELECT `+receiverColumns+` FROM mail_receivers WHERE id=?`, receiver.ID))
	if err != nil {
		return err
	}
	if !current.Enabled || (current.ReceiverType != domain.ReceiveModeIMAP && current.ReceiverType != domain.ReceiveModeWebmail) || current.SourceVersion != receiver.SourceVersion || !current.UpdatedAt.Equal(receiver.UpdatedAt) {
		return ErrAliasMailboxSyncStale
	}
	known := make(map[int64]domain.Account, len(accounts))
	byAccount := make(map[int64][]domain.Alias)
	for _, a := range accounts {
		if _, duplicate := known[a.ID]; duplicate || a.ID < 1 || a.ReceiverID == nil || *a.ReceiverID != receiver.ID {
			return ErrAliasMailboxSyncStale
		}
		known[a.ID] = a
	}
	rows, err := s.txQueryContext(ctx, tx, `SELECT id,updated_at,receiver_id,enabled FROM accounts WHERE receiver_id=?`, receiver.ID)
	if err != nil {
		return err
	}
	boundCount := 0
	for rows.Next() {
		var id, version, receiverID int64
		var enabled bool
		if err := rows.Scan(&id, &version, &receiverID, &enabled); err != nil {
			_ = rows.Close()
			return err
		}
		a, ok := known[id]
		if !ok || receiverID != receiver.ID || version != timestamp(a.UpdatedAt) || enabled != a.Enabled {
			_ = rows.Close()
			return ErrAliasMailboxSyncStale
		}
		boundCount++
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if boundCount != len(accounts) {
		return ErrAliasMailboxSyncStale
	}
	healthIDs := append([]int64(nil), ids...)
	extraOwnerEnabled := false
	if current.OwnerAccountID != nil && *current.OwnerAccountID > 0 {
		ownerID := *current.OwnerAccountID
		if _, inKnown := known[ownerID]; !inKnown {
			if err := s.txQueryRowContext(ctx, tx, `SELECT enabled FROM accounts WHERE id=?`, ownerID).Scan(&extraOwnerEnabled); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			} else if err == nil {
				healthIDs = append(healthIDs, ownerID)
				sort.Slice(healthIDs, func(i, j int) bool { return healthIDs[i] < healthIDs[j] })
			}
		}
	}
	for _, id := range healthIDs {
		version, err := s.lockAccountVersionForUpdate(ctx, tx, id)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return ErrAliasMailboxSyncStale
			}
			return err
		}
		if a, ok := known[id]; ok && version != timestamp(a.UpdatedAt) {
			return ErrAliasMailboxSyncStale
		}
	}
	expectedAliases := make(map[int64]domain.Alias, len(aliases))
	for _, alias := range aliases {
		a, ok := known[alias.AccountID]
		if _, duplicate := expectedAliases[alias.ID]; !ok || !a.Enabled || !alias.Enabled || alias.ID < 1 || duplicate {
			return ErrAliasMailboxSyncStale
		}
		expectedAliases[alias.ID] = alias
		byAccount[alias.AccountID] = append(byAccount[alias.AccountID], alias)
	}
	rows, err = s.txQueryContext(ctx, tx, `SELECT al.id,al.account_id,al.address FROM aliases al JOIN accounts a ON a.id=al.account_id WHERE a.receiver_id=? AND a.enabled=TRUE AND al.enabled=TRUE`, receiver.ID)
	if err != nil {
		return err
	}
	aliasCount := 0
	for rows.Next() {
		var id, owner int64
		var address string
		if err := rows.Scan(&id, &owner, &address); err != nil {
			_ = rows.Close()
			return err
		}
		alias, ok := expectedAliases[id]
		if !ok || owner != alias.AccountID || address != alias.Address {
			_ = rows.Close()
			return ErrAliasMailboxSyncStale
		}
		aliasCount++
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if aliasCount != len(aliases) {
		return ErrAliasMailboxSyncStale
	}
	state, err := scanSharedReceiverState(s.txQueryRowContext(ctx, tx, `SELECT uid_validity,last_uid,updated_at FROM shared_receiver_sync_states WHERE receiver_id=? AND source_version=?`, receiver.ID, receiver.SourceVersion))
	if err != nil {
		return err
	}
	if (state == nil) != (previous == nil) {
		return ErrAliasMailboxSyncStale
	}
	if state != nil && (state.UIDValidity != previous.UIDValidity || state.LastUID != previous.LastUID || !state.UpdatedAt.Equal(previous.UpdatedAt)) {
		return ErrAliasMailboxSyncStale
	}
	if state != nil && state.UIDValidity == batch.State.UIDValidity && batch.State.LastUID < state.LastUID {
		return ErrAliasMailboxSyncStale
	}
	if (state == nil || state.UIDValidity != batch.State.UIDValidity) && !batch.Reset {
		return ErrAliasMailboxSyncStale
	}
	seen := make(map[uint32]bool)
	results := make(map[int64]domain.MailboxSyncResult)
	for _, message := range batch.Messages {
		if seen[message.UID] || len(message.AliasIDs) != 1 || message.ReceiverID != receiver.ID || message.SourceVersion != receiver.SourceVersion {
			return ErrAliasMailboxSyncStale
		}
		seen[message.UID] = true
		a, ok := known[message.AccountID]
		if !ok || !a.Enabled {
			return ErrAliasMailboxSyncStale
		}
		result := results[a.ID]
		result.State = batch.State
		result.State.AccountID = a.ID
		result.ArchivedMessages = append(result.ArchivedMessages, message)
		results[a.ID] = result
	}
	for id, result := range results {
		if err = validateMailboxSync(id, byAccount[id], result); err != nil {
			return err
		}
	}
	for _, p := range batch.Pending {
		if seen[p.UID] || p.UIDValidity != batch.State.UIDValidity || p.UID > batch.State.LastUID {
			return ErrAliasMailboxSyncStale
		}
		seen[p.UID] = true
		if err = s.putUnattributedMessageTx(ctx, tx, receiver.ID, receiver.SourceVersion, p, pendingContent[p.UID], batch.State.UpdatedAt); err != nil {
			return err
		}
	}
	if err = s.persistArchivedMessagesTx(ctx, tx, batch.Messages, staged, batch.State.UpdatedAt); err != nil {
		return err
	}
	for id, result := range results {
		if err = s.persistLegacyLatestMessagesTx(ctx, tx, id, result, batch.State.UpdatedAt, false); err != nil {
			return err
		}
	}
	if _, err = s.txExecContext(ctx, tx, `INSERT INTO shared_receiver_sync_states(receiver_id,source_version,uid_validity,last_uid,updated_at) VALUES(?,?,?,?,?) ON CONFLICT(receiver_id,source_version) DO UPDATE SET uid_validity=excluded.uid_validity,last_uid=excluded.last_uid,updated_at=excluded.updated_at`, receiver.ID, receiver.SourceVersion, int64(batch.State.UIDValidity), int64(batch.State.LastUID), timestamp(batch.State.UpdatedAt)); err != nil {
		return err
	}
	syncedAt := s.now().UTC()
	if batch.State.UpdatedAt.After(syncedAt) {
		syncedAt = batch.State.UpdatedAt.UTC()
	}
	syncStatus := domain.SyncStatusOK
	if batch.HasMore {
		syncStatus = domain.SyncStatusPending
	}
	syncedAtTimestamp := timestamp(syncedAt)
	enabledHealthIDs := make([]int64, 0, len(healthIDs))
	for _, id := range healthIDs {
		if a, ok := known[id]; ok {
			if !a.Enabled {
				continue
			}
		} else if !extraOwnerEnabled {
			continue
		}
		enabledHealthIDs = append(enabledHealthIDs, id)
	}
	if len(enabledHealthIDs) > 0 {
		lockedRows, lErr := s.txQueryContext(ctx, tx, `SELECT account_id FROM account_risk_states WHERE account_id=ANY($1::bigint[]) AND state=$2`, enabledHealthIDs, domain.RiskStateFrozenLocked)
		if lErr != nil {
			return lErr
		}
		var lockedSet map[int64]struct{}
		for lockedRows.Next() {
			var lockedID int64
			if scanErr := lockedRows.Scan(&lockedID); scanErr != nil {
				_ = lockedRows.Close()
				return scanErr
			}
			if lockedSet == nil {
				lockedSet = make(map[int64]struct{})
			}
			lockedSet[lockedID] = struct{}{}
		}
		if rowsErr := lockedRows.Err(); rowsErr != nil {
			_ = lockedRows.Close()
			return rowsErr
		}
		_ = lockedRows.Close()
		if len(lockedSet) > 0 {
			filtered := enabledHealthIDs[:0]
			for _, id := range enabledHealthIDs {
				if _, isLocked := lockedSet[id]; !isLocked {
					filtered = append(filtered, id)
				}
			}
			enabledHealthIDs = filtered
		}
	}
	if len(enabledHealthIDs) > 0 {
		if _, err = s.txExecContext(ctx, tx, `UPDATE aliases
			SET last_sync_status=$2,last_sync_error='',last_synced_at=$3,updated_at=$3
			WHERE account_id=ANY($1::bigint[]) AND enabled=TRUE
			AND (last_sync_status IS DISTINCT FROM $2 OR last_sync_error IS DISTINCT FROM '')`,
			enabledHealthIDs, syncStatus, syncedAtTimestamp); err != nil {
			return err
		}
		if _, err = s.txExecContext(ctx, tx, `UPDATE accounts
			SET last_sync_status=$2,last_sync_error='',last_synced_at=$3
			WHERE id=ANY($1::bigint[])
			AND (last_sync_status IS DISTINCT FROM $2 OR last_sync_error IS DISTINCT FROM '')`,
			enabledHealthIDs, syncStatus, syncedAtTimestamp); err != nil {
			return err
		}
	}
	for _, id := range enabledHealthIDs {
		if err = s.observeSelfHealTx(ctx, tx, id, "", syncedAt); err != nil {
			return err
		}
		if !batch.HasMore {
			if err = s.recordPacingEventTx(ctx, tx, id, "sync_success", syncedAt); err != nil {
				return err
			}
		}
	}
	if err = publication.Commit(); err != nil {
		return err
	}
	committed = true
	s.recordArchivedMailJourneys(batch.Messages)
	for accountID := range results {
		s.notifyMailboxChanges(accountID)
	}
	s.cleanupUnattributedPublished(ctx, pendingContent)
	s.cleanupSupersededArchive(ctx, staged)
	if quarantineLocked {
		s.unattributedArchiveMu.Unlock()
		quarantineLocked = false
	}
	releaseAccountLocks()
	return s.EnforceMailArchiveLimit(ctx)
}

const unattributedColumns = `id,receiver_id,source_version,uid_validity,source_uid,message_id,subject,from_addr,to_headers_json,snippet,received_at,reason,internal_date,status,assigned_account_id,assigned_alias_id,resolved_by_admin_id,resolved_at,created_at,updated_at,raw_content_path,raw_content_bytes,raw_content_sha256`

func scanUnattributed(row rowScanner) (UnattributedMessage, error) {
	var m UnattributedMessage
	var internal, received, created, updated int64
	var resolved sql.NullInt64
	err := row.Scan(&m.ID, &m.ReceiverID, &m.SourceVersion, &m.UIDValidity, &m.UID, &m.MessageID, &m.Subject, &m.FromAddr, &m.ToHeadersJSON, &m.Snippet, &received, &m.Reason, &internal, &m.Status, &m.AssignedAccountID, &m.AssignedAliasID, &m.ResolvedByAdminID, &resolved, &created, &updated, &m.RawContentPath, &m.RawContentBytes, &m.RawContentSHA256)
	m.InternalDate, m.CreatedAt, m.UpdatedAt = timeFromTimestamp(internal), timeFromTimestamp(created), timeFromTimestamp(updated)
	m.ReceivedAt = timeFromTimestamp(received)
	if resolved.Valid {
		at := timeFromTimestamp(resolved.Int64)
		m.ResolvedAt = &at
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return m, err
}

func (s *Store) ListUnattributedMessages(ctx context.Context, receiverID, after int64, limit int) ([]UnattributedMessage, error) {
	return s.ListUnattributedMessagesByStatus(ctx, receiverID, after, limit, "")
}

func (s *Store) ListUnattributedMessagesByStatus(ctx context.Context, receiverID, after int64, limit int, status string) ([]UnattributedMessage, error) {
	if receiverID < 1 || after < 0 || limit < 1 || limit > 200 {
		return nil, fmt.Errorf("invalid unattributed page")
	}
	if status != "" && status != "pending" && status != "assigned" && status != "discarded" {
		return nil, fmt.Errorf("invalid unattributed status")
	}
	rows, err := s.queryContext(ctx, `SELECT `+unattributedColumns+` FROM unattributed_messages WHERE receiver_id=? AND id>? AND (?='' OR status=?) ORDER BY id LIMIT ?`, receiverID, after, status, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]UnattributedMessage, 0)
	for rows.Next() {
		m, err := scanUnattributed(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, m)
	}
	return items, rows.Err()
}

func (s *Store) GetUnattributedMessage(ctx context.Context, receiverID, id int64) (UnattributedMessage, error) {
	return scanUnattributed(s.queryRowContext(ctx, `SELECT `+unattributedColumns+` FROM unattributed_messages WHERE (CAST(? AS BIGINT)=0 OR receiver_id=?) AND id=?`, receiverID, receiverID, id))
}

// AssignUnattributedMessage records a decision; metadata-only items are not delivered.
func (s *Store) AssignUnattributedMessage(ctx context.Context, receiverID, id, accountID, aliasID, adminID int64) (UnattributedMessage, error) {
	tx, err := s.beginAddressNamespaceTx(ctx)
	if err != nil {
		return UnattributedMessage{}, err
	}
	defer tx.Rollback()
	var valid bool
	if err = s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM aliases al JOIN accounts a ON a.id=al.account_id JOIN mail_receivers r ON r.id=a.receiver_id WHERE a.id=? AND al.id=? AND a.receiver_id=? AND a.enabled=TRUE AND al.enabled=TRUE AND r.enabled=TRUE)`, accountID, aliasID, receiverID).Scan(&valid); err != nil {
		return UnattributedMessage{}, err
	}
	if !valid {
		return UnattributedMessage{}, ErrNotFound
	}
	if adminID < 1 {
		return UnattributedMessage{}, fmt.Errorf("resolver admin required")
	}
	now := timestamp(s.now())
	result, err := s.txExecContext(ctx, tx, `UPDATE unattributed_messages SET status='assigned',assigned_account_id=?,assigned_alias_id=?,resolved_by_admin_id=?,resolved_at=?,updated_at=? WHERE receiver_id=? AND id=? AND status='pending'`, accountID, aliasID, adminID, now, now, receiverID, id)
	if err != nil {
		return UnattributedMessage{}, err
	}
	if err = requireAffected(result, "unattributed message"); err != nil {
		return UnattributedMessage{}, err
	}
	m, err := scanUnattributed(s.txQueryRowContext(ctx, tx, `SELECT `+unattributedColumns+` FROM unattributed_messages WHERE receiver_id=? AND id=?`, receiverID, id))
	if err != nil {
		return m, err
	}
	if err := tx.Commit(); err != nil {
		return m, err
	}
	s.recordUnattributedMailJourney(m)
	return m, nil
}

func (s *Store) DeleteUnattributedMessage(ctx context.Context, receiverID, id, adminID int64) error {
	if adminID < 1 {
		return fmt.Errorf("resolver admin required")
	}
	now := timestamp(s.now())
	r, err := s.execContext(ctx, `UPDATE unattributed_messages SET status='discarded',resolved_by_admin_id=?,resolved_at=?,updated_at=? WHERE receiver_id=? AND id=? AND status='pending'`, adminID, now, now, receiverID, id)
	if err != nil {
		return err
	}
	return requireAffected(r, "unattributed message")
}
