package store

import (
	"context"
	"fmt"
	"time"

	"icloud-api/internal/domain"
)

// One bounded queue per Store keeps observation work off request and archive
// transactions. Saturation drops observations; base stages remain reconstructible.
func (s *Store) enqueueMailJourney(work func(context.Context)) bool {
	if s == nil {
		return false
	}
	s.mailJourneyMu.Lock()
	defer s.mailJourneyMu.Unlock()
	if s.mailJourneyClosed {
		return false
	}
	if s.mailJourneyQueue == nil {
		s.mailJourneyQueue = make(chan func(context.Context), 256)
		s.mailJourneyDone = make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		s.mailJourneyCancel = cancel
		go func() {
			defer close(s.mailJourneyDone)
			for {
				select {
				case <-ctx.Done():
					return
				case work := <-s.mailJourneyQueue:
					limited, stop := context.WithTimeout(ctx, 2*time.Second)
					work(limited)
					stop()
				}
			}
		}()
	}
	select {
	case s.mailJourneyQueue <- work:
		return true
	default:
		return false
	}
}

func (s *Store) closeMailJourneyRecorder() {
	s.mailJourneyMu.Lock()
	s.mailJourneyClosed = true
	if s.mailJourneyCancel != nil {
		s.mailJourneyCancel()
	}
	done := s.mailJourneyDone
	s.mailJourneyMu.Unlock()
	if done != nil {
		<-done
	}
}

func (s *Store) RecordMailJourneyEventAsync(event MailJourneyEvent) {
	s.enqueueMailJourney(func(ctx context.Context) { _ = s.RecordMailJourneyEvent(ctx, event) })
}

func (s *Store) recordArchivedMailJourneys(messages []domain.ArchivedMessage) {
	for _, message := range messages {
		// Capture only the source identity, never MIME buffers or temporary files.
		accountID, receiverID, version, validity, uid := message.AccountID, message.ReceiverID, message.SourceVersion, message.UIDValidity, message.UID
		s.enqueueMailJourney(func(ctx context.Context) {
			var id int64
			if err := s.queryRowContext(ctx, `SELECT id FROM archived_messages WHERE account_id=? AND source_receiver_id=? AND source_version=? AND uid_validity=? AND upstream_uid=?`, accountID, receiverID, version, int64(validity), int64(uid)).Scan(&id); err != nil {
				return
			}
			row, err := s.journeyMessage(ctx, id)
			if err != nil {
				return
			}
			for _, event := range baseMailJourneyEvents(row, MailJourneyTraceID(accountID, id)) {
				_ = s.RecordMailJourneyEvent(ctx, event)
			}
		})
	}
}

func (s *Store) recordUnattributedMailJourney(m UnattributedMessage) {
	s.enqueueMailJourney(func(ctx context.Context) {
		row, err := s.unattributedJourneyMessage(ctx, m.ID)
		if err != nil {
			return
		}
		for _, event := range baseMailJourneyEvents(row, UnattributedMailJourneyTraceID(m.ID)) {
			_ = s.RecordMailJourneyEvent(ctx, event)
		}
	})
}

func (s *Store) RecordMailJourneyClientPicked(_ context.Context, messageID, accountID, aliasID int64, at time.Time, detail string) {
	s.RecordMailJourneyEventAsync(MailJourneyEvent{MessageID: messageID, AccountID: accountID, AliasID: aliasID, Stage: JourneyStageClientPicked, OccurredAt: at, Detail: detail})
}

func (s *Store) RecordMailJourneyClientPickedBatch(ids []int64, accountID, aliasID int64, at time.Time, detail string) {
	if len(ids) == 0 || accountID < 1 || aliasID < 1 {
		return
	}
	ids = append([]int64(nil), ids...)
	s.enqueueMailJourney(func(ctx context.Context) {
		traces := make([]string, len(ids))
		for i, id := range ids {
			traces[i] = MailJourneyTraceID(accountID, id)
		}
		_, _ = s.execContext(ctx, `INSERT INTO mail_journey_events(trace_id,message_id,account_id,alias_id,stage,status,occurred_at,detail,http_status,attempts,event_key)
			SELECT trace,id,$3,$4,$5,'ok',$6,$7,0,0,'' FROM unnest($1::text[],$2::bigint[]) AS picked(trace,id)
			WHERE id>0 ON CONFLICT(trace_id,stage,event_key,attempts) DO NOTHING`, traces, ids, accountID, aliasID, JourneyStageClientPicked, timestamp(at), sanitizePostgresText(truncate(detail, 256)))
	})
}

// RecordMailJourneyOTPPicked only marks messages present in the actual response,
// including sender/time filters and the latest-only response mode.
func (s *Store) RecordMailJourneyOTPPicked(aliasID int64, records []domain.OTPRecord, at time.Time) {
	if len(records) == 0 {
		return
	}
	records = append([]domain.OTPRecord(nil), records...)
	s.enqueueMailJourney(func(ctx context.Context) {
		for _, record := range records {
			var accountID int64
			if err := s.queryRowContext(ctx, `SELECT m.account_id FROM archived_messages m JOIN alias_messages am ON am.message_id=m.id WHERE am.alias_id=? AND m.id=?`, aliasID, record.MessageID).Scan(&accountID); err != nil {
				continue
			}
			_ = s.RecordMailJourneyEvent(ctx, MailJourneyEvent{MessageID: record.MessageID, AccountID: accountID, AliasID: aliasID, Stage: JourneyStageClientPicked, OccurredAt: at, Detail: "public OTP pickup"})
		}
	})
}

func (s *Store) RecordMailJourneyLatestPicked(aliasID int64, message domain.LatestMessage, at time.Time) {
	validity, uid, internalDate, messageID := message.UIDValidity, message.UID, message.InternalDate, message.MessageID
	s.enqueueMailJourney(func(ctx context.Context) {
		var id, accountID int64
		// Match the legacy snapshot's full source generation, not the newest archive.
		if err := s.queryRowContext(ctx, `SELECT m.id,m.account_id FROM archived_messages m JOIN alias_messages am ON am.message_id=m.id JOIN latest_messages lm ON lm.alias_id=am.alias_id WHERE am.alias_id=? AND m.source_receiver_id=lm.source_receiver_id AND m.source_version=lm.source_version AND m.uid_validity=? AND m.upstream_uid=? AND m.internal_date=? AND m.message_id=? ORDER BY m.id DESC LIMIT 1`, aliasID, int64(validity), int64(uid), timestamp(internalDate), messageID).Scan(&id, &accountID); err != nil {
			return
		}
		_ = s.RecordMailJourneyEvent(ctx, MailJourneyEvent{MessageID: id, AccountID: accountID, AliasID: aliasID, Stage: JourneyStageClientPicked, OccurredAt: at, Detail: "public mail pickup"})
	})
}

func (s *Store) RecordMailJourneyWebhook(delivery PoolWebhookDelivery, delivered bool, at time.Time) {
	if delivery.MessageID < 1 || delivery.AliasID < 1 {
		return
	}
	s.enqueueMailJourney(func(ctx context.Context) {
		var accountID int64
		if err := s.queryRowContext(ctx, `SELECT m.account_id FROM archived_messages m JOIN alias_messages am ON am.message_id=m.id WHERE m.id=? AND am.alias_id=?`, delivery.MessageID, delivery.AliasID).Scan(&accountID); err != nil {
			return
		}
		status := "failed"
		if delivered {
			status = "ok"
		}
		_ = s.RecordMailJourneyEvent(ctx, MailJourneyEvent{MessageID: delivery.MessageID, AccountID: accountID, AliasID: delivery.AliasID,
			Stage: JourneyStageWebhookDispatched, EventKey: fmt.Sprint(delivery.ID), Status: status, OccurredAt: at,
			Detail: delivery.EventType, HTTPStatus: delivery.HTTPStatus, Attempts: delivery.Attempts})
	})
}
