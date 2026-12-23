package mail

import (
	stdmail "net/mail"
	"slices"
	"testing"

	"icloud-api/internal/domain"
)

func TestICloudHMERouteWithForwardedAndHiddenRecipients(t *testing.T) {
	aliases := map[string][]int64{"private@icloud.com": {1}, "second@icloud.com": {2}, "private+literal@icloud.com": {3}}
	active := domain.Account{Email: "owner@icloud.com", IMAPHost: "imap.example.net", IMAPUsername: "active@example.net"}
	draining := active
	draining.IMAPHost, draining.IMAPUsername = "imap.example.org", "old@example.org"
	direct := domain.Account{Email: active.Email, IMAPHost: "p01-imap.mail.icloud.com.cn", IMAPUsername: "owner"}
	for _, tc := range []struct {
		name    string
		account domain.Account
		header  stdmail.Header
		weak    bool
		want    []int64
		valid   bool
	}{
		{name: "active without envelope", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=active@example.net; r=to"}, "To": {"private@icloud.com"},
		}, want: []int64{1}, valid: true},
		{name: "draining without envelope", account: draining, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=old@example.org"},
		}, want: []int64{1}, valid: true},
		{name: "active cannot use draining target", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=old@example.org"},
		}},
		{name: "bcc with public To", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=owner@icloud.com; r=bcc"}, "To": {"public@example.com"},
		}, want: []int64{1}, valid: true},
		{name: "bcc conflicts with visible alias", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=owner@icloud.com; r=bcc"}, "To": {"second@icloud.com"},
		}, weak: true},
		{name: "direct and no visible mailbox", account: direct, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=owner@icloud.com; r=to"}, "To": {"undisclosed-recipients:;"},
		}, want: []int64{1}, valid: true},
		{name: "blank visible header", account: direct, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=owner@icloud.com; r=to"}, "To": {""},
		}, want: []int64{1}, valid: true},
		{name: "to role still checks a visible mailbox", account: direct, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=owner@icloud.com; r=to"}, "To": {"public@example.com"},
		}},
		{name: "intermediate and configured final target", account: draining, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=relay@example.net; r=bcc"},
			"Original-Recipient": {"rfc822; relay@example.net"}, "Delivered-To": {"old@example.org"},
		}, want: []int64{1}, valid: true},
		{name: "unexpected final target", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=active@example.net; r=bcc"},
			"Delivered-To":       {"active@example.net", "other@example.net"},
		}},
		{name: "conflicting RFC822 recipient", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=active@example.net; r=bcc"},
			"Original-Recipient": {"rfc822; second@icloud.com"}, "Delivered-To": {"active@example.net"},
		}},
		{name: "same alias in tagged and root forms", account: direct, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private+delivery@icloud.com; f=owner@icloud.com; r=to"},
			"To":                 {"private@icloud.com"}, "Original-Recipient": {"rfc822; private@icloud.com"},
		}, want: []int64{1}, valid: true},
		{name: "registered literal tag is a different alias", account: direct, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private+literal@icloud.com; f=owner@icloud.com; r=bcc"}, "To": {"private@icloud.com"},
		}},
		{name: "unregistered p cannot fall back", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=unknown@icloud.com; f=active@example.net; r=bcc"}, "To": {"private@icloud.com"},
		}, weak: true},
		{name: "duplicate p cannot fall back", account: active, header: stdmail.Header{
			icloudHMEHeaderField: {"p=private@icloud.com; f=active@example.net; p=second@icloud.com"}, "To": {"private@icloud.com"},
		}, weak: true},
		{name: "no HME or envelope keeps weak opt-in", account: active, header: stdmail.Header{
			"To": {"private@icloud.com"},
		}, valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids, valid := classifyICloudRecipientAliases(tc.header, aliases, tc.account, tc.weak)
			if !slices.Equal(ids, tc.want) || valid != tc.valid {
				t.Fatalf("got (%v, %v), want (%v, %v)", ids, valid, tc.want, tc.valid)
			}
		})
	}
}
