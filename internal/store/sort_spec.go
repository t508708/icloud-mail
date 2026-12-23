package store

import (
	"context"
	"errors"
	"strings"
)

// SortSpec contains a public column key, never a caller-supplied SQL expression.
type SortSpec struct {
	Key   string
	Order string
}

type listSortKey struct{}

type listSort struct {
	resource string
	spec     SortSpec
}

type sortColumns struct {
	defaultKey string
	tie        string
	columns    map[string]string
}

var listSortColumns = map[string]sortColumns{
	"aliases": {"address", "al.id ASC", map[string]string{
		"address": "al.address", "label": "al.label", "account_email": "ac.email", "enabled": "(al.enabled AND ac.enabled)",
		"created_at": "al.created_at", "updated_at": "al.updated_at",
		"latest_received_at": "COALESCE(" + aliasLatestBusinessMail + ",0)",
	}},
	"pool/members": {"id", "al.id ASC", map[string]string{
		"id": "al.id", "address": "al.address", "account_email": "a.email", "enabled": "(al.enabled AND a.enabled)", "lease_state": "m.state", "updated_at": "m.updated_at",
	}},
	"pool/leases": {"created_at", "l.id ASC", map[string]string{
		"id": "l.id", "address": "l.address", "client_name": "c.project", "status": "l.state", "created_at": "l.created_at", "expires_at": "l.expires_at",
	}},
	"pool/mailboxes": {"id", "al.id ASC", map[string]string{
		"id": "al.id", "address": "al.address", "account_email": "a.email", "enabled": "(al.enabled AND a.enabled)", "updated_at": "al.updated_at",
	}},
	"pool/accounts": {"id", "a.id ASC", map[string]string{
		"id": "a.id", "email": "a.email", "pool_enabled": "COALESCE(p.auto_enroll,FALSE)",
		"total_aliases":     "(SELECT COUNT(*) FROM aliases counted WHERE counted.account_id=a.id)",
		"available_aliases": "(SELECT COUNT(*) FROM pool_members m JOIN aliases al ON al.id=m.alias_id WHERE al.account_id=a.id AND m.state='available' AND " + poolClaimableAliasSQL + ")",
	}},
	"pool/clients": {"created_at", "id ASC", map[string]string{
		"id": "id", "name": "project", "enabled": "enabled", "rate_limit_rpm": "request_rate", "max_active_leases": "active_lease_limit", "created_at": "created_at",
	}},
	"batch-jobs": {"id", "id ASC", map[string]string{
		"id": "id", "kind": "kind", "status": "status", "total_count": "total_items", "created_at": "created_at", "updated_at": "updated_at",
	}},
	"challenges": {"created_at", "challenge_id ASC", map[string]string{
		"created_at": "created_at", "expires_at": "expires_at", "status": "CASE WHEN status='pending' AND expires_at<=? THEN 'expired' ELSE status END",
		"account_email": "COALESCE((SELECT a.email FROM accounts a WHERE a.id=auth_challenges.account_id),'')",
	}},
	"audit": {"created_at", "id ASC", map[string]string{
		"id": "id", "created_at": "created_at", "action": "action", "username": "username", "result": "result",
	}},
	"family/overview": {"email", "a.id ASC", map[string]string{
		"email": "a.email", "role": "CASE WHEN afs.organizer=TRUE THEN 'organizer' WHEN afs.member=TRUE THEN 'member' ELSE 'none' END",
		"status": "COALESCE(ans.status,'login_required')", "member_count": "COALESCE(afs.members_count,0)",
	}},
	// These resources sort their complete visible snapshots in memory.
	"accounts":           {"email", "", map[string]string{"email": "", "alias_count": "", "health_bucket": "", "credential_expires_at": "", "created_at": "", "updated_at": ""}},
	"logs":               {"id", "", map[string]string{"id": "", "time": "", "level": ""}},
	"inbox/unattributed": {"id", "", map[string]string{"id": "", "received_at": "", "status": ""}},
}

func ParseSortSpec(resource, key, order string) (SortSpec, error) {
	columns, exists := listSortColumns[resource]
	order = strings.ToLower(order)
	if !exists || order != "" && order != "asc" && order != "desc" {
		return SortSpec{}, errors.New("unsupported list sort")
	}
	if key == "" && order == "" {
		return SortSpec{}, nil
	}
	if key == "" {
		key = columns.defaultKey
	}
	if _, exists := columns.columns[key]; !exists {
		return SortSpec{}, errors.New("unsupported list sort")
	}
	if order == "" {
		order = "asc"
	}
	return SortSpec{Key: key, Order: order}, nil
}

// WithListSort carries ordering through service facades without changing their
// repository interfaces. Each query accepts only its own resource's options.
func WithListSort(ctx context.Context, resource string, spec SortSpec) context.Context {
	return context.WithValue(ctx, listSortKey{}, listSort{resource, spec})
}

func listOrderBy(ctx context.Context, resource, original string) string {
	value, ok := ctx.Value(listSortKey{}).(listSort)
	if !ok || value.resource != resource || value.spec.Key == "" {
		return original
	}
	spec, err := ParseSortSpec(resource, value.spec.Key, value.spec.Order)
	if err != nil {
		return original
	}
	columns := listSortColumns[resource]
	expression := columns.columns[spec.Key]
	if expression == "" {
		return original
	}
	direction := " ASC"
	if spec.Order == "desc" {
		direction = " DESC"
	}
	return expression + direction + ", " + columns.tie
}
