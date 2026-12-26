package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"icloud-api/internal/domain"
)

var ErrForwardDrainStale = errors.New("forward drain observation is stale")

func (s *Store) currentArchiveSource(ctx context.Context, accountID int64, messages []domain.ArchivedMessage) ([]domain.ArchivedMessage, error) {
	var receiverID, version int64
	if err := s.queryRowContext(ctx, `SELECT COALESCE(a.receiver_id,0),COALESCE(r.source_version,0) FROM accounts a LEFT JOIN mail_receivers r ON r.id=a.receiver_id WHERE a.id=?`, accountID).Scan(&receiverID, &version); err != nil {
		return nil, err
	}
	return archiveMessagesForSource(messages, receiverID, version), nil
}

func archiveMessagesForSource(messages []domain.ArchivedMessage, receiverID, version int64) []domain.ArchivedMessage {
	messages = append([]domain.ArchivedMessage(nil), messages...)
	for i := range messages {
		messages[i].ReceiverID = receiverID
		messages[i].SourceVersion = version
	}
	return messages
}

func scanForwardDrainState(row rowScanner) (*domain.IMAPSyncState, error) {
	var state domain.IMAPSyncState
	var validity, uid, updated, window int64
	err := row.Scan(&state.AccountID, &validity, &uid, &updated, &window)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if validity < 1 || validity > int64(^uint32(0)) || uid < 0 || uid > int64(^uint32(0)) {
		return nil, fmt.Errorf("invalid receiver cursor")
	}
	state.UIDValidity = uint32(validity)
	state.LastUID = uint32(uid)
	state.UpdatedAt = timeFromTimestamp(updated)
	if window != 0 {
		state.ActiveWindowSince = timeFromTimestamp(window)
	}
	return &state, nil
}

// GetForwardDrainState returns nil,nil when this exact source has no cursor.
func (s *Store) GetForwardDrainState(ctx context.Context, accountID, receiverID, sourceVersion int64) (*domain.IMAPSyncState, error) {
	if accountID < 1 || receiverID < 1 || sourceVersion < 1 {
		return nil, fmt.Errorf("invalid drain source identity")
	}
	state, err := scanForwardDrainState(s.queryRowContext(ctx, `SELECT account_id,uid_validity,last_uid,updated_at,active_window_since FROM forward_drain_sync_states WHERE account_id=? AND receiver_id=? AND source_version=?`, accountID, receiverID, sourceVersion))
	if err != nil || state != nil {
		return state, err
	}
	return scanForwardDrainState(s.queryRowContext(ctx, `SELECT account_id,uid_validity,last_uid,updated_at,active_window_since FROM receiver_imap_sync_states WHERE account_id=? AND receiver_id=? AND source_version=?`, accountID, receiverID, sourceVersion))
}

// ApplyForwardDrain only appends public archive messages and advances the
// receiver cursor. It never publishes account health or legacy snapshots.
func (s *Store) ApplyForwardDrain(ctx context.Context, route domain.ForwardRoute, receiver domain.MailReceiver, previous *domain.IMAPSyncState, aliases []domain.Alias, result domain.MailboxSyncResult, now time.Time) (returnedErr error) {
	defer s.cleanupArchiveInputs(result.ArchivedMessages)
	if route.AccountID < 1 || route.ID < 1 || receiver.ID < 1 || receiver.SourceVersion < 1 || route.ReceiverID == nil || *route.ReceiverID != receiver.ID {
		return ErrForwardDrainStale
	}
	webmail := receiver.ReceiverType == domain.ReceiveModeWebmail
	if result.State.AccountID != route.AccountID {
		return ErrForwardDrainStale
	}
	if webmail {
		check := result
		check.ArchivedMessages = nil
		check.LegacySnapshotUpdates = nil
		check.State.UIDValidity = 1
		if err := validateMailboxSync(route.AccountID, aliases, check); err != nil {
			return err
		}
		identities := make(map[[2]uint32]bool)
		for _, message := range result.ArchivedMessages {
			key := [2]uint32{message.UIDValidity, message.UID}
			if identities[key] {
				return fmt.Errorf("duplicate drain message")
			}
			identities[key] = true
			check.ArchivedMessages = []domain.ArchivedMessage{message}
			check.State.UIDValidity = message.UIDValidity
			check.State.LastUID = message.UID
			if err := validateMailboxSync(route.AccountID, aliases, check); err != nil {
				return err
			}
		}
	} else if err := validateMailboxSync(route.AccountID, aliases, result); err != nil {
		return err
	}
	if now.IsZero() {
		now = s.now()
	}
	now = now.UTC()
	unlock := s.lockMailArchiveAccount(route.AccountID)
	unlocked := false
	releaseArchiveLock := func() {
		if !unlocked {
			unlocked = true
			unlock()
		}
	}
	defer releaseArchiveLock()
	result.ArchivedMessages = archiveMessagesForSource(result.ArchivedMessages, receiver.ID, receiver.SourceVersion)
	if webmail {
		messages, err := s.preserveExistingWebmailArchive(ctx, result.ArchivedMessages)
		if err != nil {
			return err
		}
		result.ArchivedMessages = messages
	}
	staged, err := s.stageArchiveMessages(ctx, result.ArchivedMessages, !webmail)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			s.cleanupPublishedArchive(staged)
		}
	}()
	publication, err := s.beginArchivePublication(ctx, false)
	if err != nil {
		return err
	}
	defer publication.Rollback()
	tx := publication.Tx
	if err = s.lockAccountForUpdate(ctx, tx, route.AccountID); err != nil {
		return err
	}
	currentRoute, err := scanForwardRoute(s.txQueryRowContext(ctx, tx, `SELECT `+forwardRouteColumns+` FROM forward_routes WHERE account_id=? AND id=?`, route.AccountID, route.ID))
	if err != nil {
		return err
	}
	if currentRoute.State != ForwardRouteDraining || currentRoute.ReceiverID == nil || *currentRoute.ReceiverID != receiver.ID || currentRoute.TargetEmail != route.TargetEmail || currentRoute.DrainUntil == nil || !now.Before(*currentRoute.DrainUntil) {
		return ErrForwardDrainStale
	}
	currentReceiver, err := scanMailReceiver(s.txQueryRowContext(ctx, tx, `SELECT `+receiverColumns+` FROM mail_receivers WHERE id=?`, receiver.ID))
	if err != nil {
		return err
	}
	if !currentReceiver.Enabled {
		return ErrReceiverDisabled
	}
	if currentReceiver.SourceVersion != receiver.SourceVersion || currentReceiver.ReceiverType != receiver.ReceiverType || (!currentReceiver.Shared && currentReceiver.OwnerAccountID != nil && *currentReceiver.OwnerAccountID != route.AccountID) {
		return ErrForwardDrainStale
	}
	var enabled bool
	if err = s.txQueryRowContext(ctx, tx, `SELECT enabled FROM accounts WHERE id=?`, route.AccountID).Scan(&enabled); err != nil {
		return err
	}
	if !enabled {
		return ErrAccountDisabled
	}
	current, err := scanForwardDrainState(s.txQueryRowContext(ctx, tx, `SELECT account_id,uid_validity,last_uid,updated_at,active_window_since FROM forward_drain_sync_states WHERE account_id=? AND receiver_id=? AND source_version=?`, route.AccountID, receiver.ID, receiver.SourceVersion))
	if err != nil {
		return err
	}
	if current == nil {
		current, err = scanForwardDrainState(s.txQueryRowContext(ctx, tx, `SELECT account_id,uid_validity,last_uid,updated_at,active_window_since FROM receiver_imap_sync_states WHERE account_id=? AND receiver_id=? AND source_version=?`, route.AccountID, receiver.ID, receiver.SourceVersion))
		if err != nil {
			return err
		}
	}
	if !webmail && (current == nil) != (previous == nil) {
		return ErrForwardDrainStale
	}
	if !webmail && current != nil {
		if previous.AccountID != current.AccountID || previous.UIDValidity != current.UIDValidity || previous.LastUID != current.LastUID || !previous.UpdatedAt.Equal(current.UpdatedAt) || !previous.ActiveWindowSince.Equal(current.ActiveWindowSince) {
			return ErrForwardDrainStale
		}
		if result.State.UIDValidity == current.UIDValidity && result.State.LastUID < current.LastUID {
			return ErrForwardDrainStale
		}
		if result.State.UIDValidity != current.UIDValidity && !result.Reset {
			return ErrForwardDrainStale
		}
	} else if !webmail && !result.Reset {
		return ErrForwardDrainStale
	}
	_, result, err = s.filterMailboxRecipientsTx(ctx, tx, route.AccountID, aliases, result)
	if err != nil {
		return err
	}
	result.ArchivedMessages = archiveMessagesForSource(result.ArchivedMessages, receiver.ID, receiver.SourceVersion)
	kept := make(map[string]bool)
	for _, message := range result.ArchivedMessages {
		kept[archiveMessageKey(message)] = true
	}
	for key, content := range staged {
		if !kept[key] {
			s.cleanupPublishedArchive(map[string]stagedArchiveContent{key: content})
			delete(staged, key)
		}
	}
	if err = s.persistArchivedMessagesTx(ctx, tx, result.ArchivedMessages, staged, now); err != nil {
		return err
	}
	observed := result.State.UpdatedAt
	if observed.IsZero() {
		observed = now
	}
	if current != nil && observed.Before(current.UpdatedAt) {
		observed = current.UpdatedAt
	}
	window := int64(0)
	if result.HasMore && !result.State.ActiveWindowSince.IsZero() {
		window = timestamp(result.State.ActiveWindowSince)
	}
	if !webmail {
		if currentReceiver.Shared {
			if _, err = s.txExecContext(ctx, tx, `INSERT INTO forward_drain_sync_states(account_id,receiver_id,source_version,uid_validity,last_uid,updated_at,active_window_since) VALUES(?,?,?,?,?,?,?)
			ON CONFLICT(account_id,receiver_id,source_version) DO UPDATE SET uid_validity=excluded.uid_validity,last_uid=excluded.last_uid,updated_at=excluded.updated_at,active_window_since=excluded.active_window_since`, route.AccountID, receiver.ID, receiver.SourceVersion, int64(result.State.UIDValidity), int64(result.State.LastUID), timestamp(observed), window); err != nil {
				return err
			}
		} else {
			if _, err = s.txExecContext(ctx, tx, `INSERT INTO receiver_imap_sync_states(receiver_id,source_version,account_id,uid_validity,last_uid,updated_at,active_window_since) VALUES(?,?,?,?,?,?,?)
			ON CONFLICT(receiver_id,source_version) DO UPDATE SET uid_validity=excluded.uid_validity,last_uid=excluded.last_uid,updated_at=excluded.updated_at,active_window_since=excluded.active_window_since`, receiver.ID, receiver.SourceVersion, route.AccountID, int64(result.State.UIDValidity), int64(result.State.LastUID), timestamp(observed), window); err != nil {
				return err
			}
		}
	}
	if err = publication.Commit(); err != nil {
		return err
	}
	committed = true
	s.recordArchivedMailJourneys(result.ArchivedMessages)
	s.notifyMailboxChanges(route.AccountID)
	s.cleanupSupersededArchive(ctx, staged)
	releaseArchiveLock()
	return s.EnforceMailArchiveLimit(ctx)
}

func (s *Store) DeleteForwardDrainSeenTasks(ctx context.Context, accountID, receiverID, sourceVersion int64, uidValidity uint32, uids []uint32) error {
	if accountID < 1 || receiverID < 1 || sourceVersion < 1 || uidValidity == 0 {
		return fmt.Errorf("invalid drain Seen identity")
	}
	if len(uids) == 0 {
		return nil
	}
	uidValues := make([]int64, len(uids))
	for i, uid := range uids {
		if uid == 0 {
			return fmt.Errorf("invalid drain Seen UID")
		}
		uidValues[i] = int64(uid)
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.lockAccountForUpdate(ctx, tx, accountID); err != nil {
		return err
	}
	if _, err = s.txExecContext(ctx, tx, `DELETE FROM receiver_seen_tasks WHERE account_id=$1 AND receiver_id=$2 AND source_version=$3 AND uid_validity=$4 AND uid=ANY($5::bigint[])`, accountID, receiverID, sourceVersion, int64(uidValidity), uidValues); err != nil {
		return err
	}
	if _, err = s.txExecContext(ctx, tx, `DELETE FROM imap_seen_tasks WHERE account_id=$1 AND uid_validity=$2 AND uid=ANY($3::bigint[]) AND EXISTS(SELECT 1 FROM accounts a JOIN mail_receivers r ON r.id=a.receiver_id WHERE a.id=$1 AND r.id=$4 AND r.source_version=$5 AND r.owner_account_id=$1)`, accountID, int64(uidValidity), uidValues, receiverID, sourceVersion); err != nil {
		return err
	}
	return tx.Commit()
}
