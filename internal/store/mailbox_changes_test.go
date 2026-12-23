package store

import (
	"testing"
	"time"
)

func TestMailboxChangesArchiveOnly(t *testing.T) {
	s := &Store{now: time.Now}
	first, delay := s.MailboxChanges(1)
	second, _ := s.MailboxChanges(1)
	other, _ := s.MailboxChanges(2)
	if first == nil || first != second || delay < 2*time.Second || delay > 3*time.Second {
		t.Fatalf("invalid subscription or delay %s", delay)
	}
	s.notifyMailboxChanges(1)
	select {
	case <-first:
	default:
		t.Fatal("commit did not wake subscribers")
	}
	select {
	case <-other:
		t.Fatal("commit woke another account")
	default:
	}
}
