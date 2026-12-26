package store

// Register with the existing query_indexes revision so populated tables use
// CREATE INDEX CONCURRENTLY IF NOT EXISTS outside the schema transaction.
func init() {
	additiveQueryIndexes = append(additiveQueryIndexes, performanceQueryIndexes...)
}

var performanceQueryIndexes = []queryIndex{
	{"account_grants_admin_account_idx", "ON account_grants(admin_id, account_id)"},
	{"pool_consumed_addresses_lease_consumed_idx", "ON pool_consumed_addresses(first_lease_id, consumed_at)"},
	{"pool_webhook_deliveries_created_at_idx", "ON pool_webhook_deliveries(created_at)"},
	{"archived_messages_created_at_idx", "ON archived_messages(created_at)"},
	{"pool_leases_alias_id_idx", "ON pool_leases(alias_id)"},
	{"pool_retirement_items_alias_id_idx", "ON pool_alias_retirement_job_items(alias_id)"},
	{"audit_logs_resource_action_result_created_idx", "ON audit_logs(resource_type, resource_id, action, result, created_at)"},
	{"mail_journey_events_occurred_at_idx", "ON mail_journey_events(occurred_at)"},
	{"unattributed_messages_receiver_id_idx", "ON unattributed_messages(receiver_id, id)"},
	{"credential_publish_leases_expires_at_idx", "ON credential_publish_leases(expires_at)"},
	{"account_jobs_status_updated_at_idx", "ON account_jobs(status, updated_at)"},
	{"archived_messages_evicted_search_body_idx", "ON archived_messages(synced_at, id) WHERE content_state = 'evicted' AND search_body <> ''"},
	{"audit_logs_routine_created_idx", "ON audit_logs(created_at DESC, id DESC) INCLUDE (action) WHERE (" + auditRoutinePredicate + ")"},
	{"audit_logs_non_routine_created_idx", "ON audit_logs(created_at DESC, id DESC) INCLUDE (action) WHERE " + auditDefaultHiddenActionsPredicate + " AND NOT (" + auditRoutinePredicate + ")"},
	{"audit_logs_visible_created_idx", "ON audit_logs(created_at DESC, id DESC) INCLUDE (action) WHERE " + auditDefaultHiddenActionsPredicate},
}
