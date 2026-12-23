package mail

import (
	"context"
	"errors"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

func TestArchiveWebMailSkipsMalformedAndTracksPageUID(t *testing.T) {
	account := domain.Account{ID: 4, Enabled: true, MailboxType: domain.MailboxTypeCustom}
	alias := domain.Alias{ID: 8, AccountID: account.ID, Enabled: true, Address: "code@example.org"}
	header := "Delivered-To: code@example.org\r\nSubject: Verification code 123456"
	now := time.Now().UTC()
	remote := apple.WebMailResult{
		UIDValidity: 3, HasMore: true,
		Messages: []apple.WebMailMessage{
			{UID: 20, LongHeader: header, ReceivedAt: now},
			{UID: 81, LongHeader: "broken header"},
			{UID: 0, LongHeader: header},
			{UID: 70, LongHeader: "Delivered-To: another@example.org"},
			{UID: 9, LongHeader: header, ReceivedAt: now},
		},
	}
	f := NewFetcher()
	result, err := f.ArchiveWebMail(context.Background(), account, alias, []domain.Alias{alias}, remote)
	if err != nil {
		t.Fatal(err)
	}
	if !result.HasMore || result.State.LastUID != 81 || len(result.ArchivedMessages) != 2 ||
		result.ArchivedMessages[0].UID != 9 || result.ArchivedMessages[1].UID != 20 {
		t.Fatalf("last=%d hasMore=%t count=%d", result.State.LastUID, result.HasMore, len(result.ArchivedMessages))
	}
	remote.Messages = remote.Messages[3:4]
	result, err = f.ArchiveAccountWebMail(context.Background(), account, []domain.Alias{alias}, remote)
	if err != nil || len(result.ArchivedMessages) != 0 || result.State.LastUID != 70 {
		t.Fatalf("unrelated page: last=%d count=%d err=%v", result.State.LastUID, len(result.ArchivedMessages), err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.ArchiveAccountWebMail(ctx, account, []domain.Alias{alias}, remote); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
}
