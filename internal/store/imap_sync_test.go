package store

import (
	"testing"

	"icloud-api/internal/domain"
)

func TestLegacyLatestMessagesKeepsHighestUnreadUIDPerAlias(t *testing.T) {
	messages := []domain.ArchivedMessage{
		{ReceiverID: 2, SourceVersion: 3, UIDValidity: 4, UID: 20, AliasIDs: []int64{8, 9}, Subject: "newest"},
		{ReceiverID: 2, SourceVersion: 3, UIDValidity: 4, UID: 10, AliasIDs: []int64{8}, Subject: "older"},
		{ReceiverID: 2, SourceVersion: 3, UIDValidity: 4, UID: 30, AliasIDs: []int64{8, 10}, UpstreamSeen: true},
		{ReceiverID: 2, SourceVersion: 3, UIDValidity: 4, UID: 20, AliasIDs: []int64{9}, Subject: "reparsed"},
	}
	latest, err := legacyLatestMessages(messages)
	if err != nil {
		t.Fatal(err)
	}
	if len(latest) != 2 || latest[8].UID != 20 || latest[8].Subject != "newest" || latest[9].Subject != "reparsed" {
		t.Fatalf("unexpected legacy messages: %#v", latest)
	}
	if messages[0].Subject != "newest" || len(messages[0].AliasIDs) != 2 {
		t.Fatal("input messages changed")
	}
}

func TestLegacyLatestMessagesSwitchesMailboxGeneration(t *testing.T) {
	cases := []struct {
		name string
		next domain.ArchivedMessage
	}{
		{"receiver", domain.ArchivedMessage{ReceiverID: 3, SourceVersion: 3, UIDValidity: 4}},
		{"source", domain.ArchivedMessage{ReceiverID: 2, SourceVersion: 4, UIDValidity: 4}},
		{"validity", domain.ArchivedMessage{ReceiverID: 2, SourceVersion: 3, UIDValidity: 1}},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			item.next.UID, item.next.AliasIDs = 1, []int64{8}
			latest, err := legacyLatestMessages([]domain.ArchivedMessage{
				{ReceiverID: 2, SourceVersion: 3, UIDValidity: 4, UID: 999, AliasIDs: []int64{8}},
				item.next,
			})
			if err != nil {
				t.Fatal(err)
			}
			if latest[8].UID != 1 || latest[8].ReceiverID != item.next.ReceiverID || latest[8].SourceVersion != item.next.SourceVersion || latest[8].UIDValidity != item.next.UIDValidity {
				t.Fatalf("generation did not switch: %#v", latest[8])
			}
		})
	}
}

func TestLegacyLatestMessagesRejectsInvalidAlias(t *testing.T) {
	for _, aliasID := range []int64{0, -1} {
		if _, err := legacyLatestMessages([]domain.ArchivedMessage{{UID: 1, AliasIDs: []int64{aliasID}}}); err == nil {
			t.Fatalf("accepted alias %d", aliasID)
		}
	}
}
