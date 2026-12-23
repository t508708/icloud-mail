package httpserver

import (
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestInboxProjectionCandidate(t *testing.T) {
	msg := domain.ArchivedMailboxMessage{AliasID: 1, MailboxUID: 20, MessageID: "id", InternalDate: time.Now()}
	latest := domain.LatestMessage{AliasID: 1, UID: 42, MessageID: "id", InternalDate: msg.InternalDate, TextBody: "preview"}
	if !inboxProjectionCandidate(msg, &latest) || inboxProjectionCandidate(msg, nil) {
		t.Fatal("expected a candidate independently of alias-local UID")
	}
	for _, mutate := range []func(*domain.LatestMessage){
		func(l *domain.LatestMessage) { l.AliasID++ },
		func(l *domain.LatestMessage) { l.InternalDate = l.InternalDate.Add(time.Second) },
		func(l *domain.LatestMessage) { l.MessageID = "other" },
		func(l *domain.LatestMessage) { l.BodyTruncated = true },
		func(l *domain.LatestMessage) { l.TextBody = "" },
	} {
		other := latest
		mutate(&other)
		if inboxProjectionCandidate(msg, &other) {
			t.Fatalf("unexpected projection candidate: %+v", other)
		}
	}
}
