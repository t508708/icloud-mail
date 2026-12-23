package applefamily

import (
	"testing"

	"icloud-api/internal/domain"
)

func TestAPSResponseAccountMatches(t *testing.T) {
	worker := domain.Account{ID: 5, Email: "owner@example.com", MailboxType: domain.MailboxTypeICloud, MailboxConfigVersion: 10}
	current := worker
	current.MailboxConfigVersion = 11
	challenge := challengeSummary{LoginID: worker.Email, AccountRevision: 11}
	if !apsResponseAccountMatches(worker, current, &challenge) {
		t.Fatal("mailbox edit before notification invalidated a fresh decision")
	}
	if apsResponseAccountMatches(worker, current, nil) {
		t.Fatal("missing notification snapshot accepted a changed revision")
	}
	if !apsResponseAccountMatches(worker, worker, nil) {
		t.Fatal("unchanged connection rejected")
	}
	for name, change := range map[string]func(*domain.Account){
		"newer mailbox edit": func(a *domain.Account) { a.MailboxConfigVersion++ },
		"account":            func(a *domain.Account) { a.ID++ },
		"login":              func(a *domain.Account) { a.AppleLoginID = "other@example.com" },
		"email":              func(a *domain.Account) { a.Email = "other@example.com" },
		"proxy":              func(a *domain.Account) { a.Proxy = &domain.AccountProxyConfig{Revision: 2} },
	} {
		changed := current
		change(&changed)
		if apsResponseAccountMatches(worker, changed, &challenge) {
			t.Errorf("accepted changed %s", name)
		}
	}
}
