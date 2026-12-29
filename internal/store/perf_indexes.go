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
	{"pool_leases_alias_id_idx", "ON pool_leases(alias_id)"},
	{"pool_retirement_items_alias_id_idx", "ON pool_alias_retirement_job_items(alias_id)"},
	{"mail_journey_events_occurred_at_idx", "ON mail_journey_events(occurred_at)"},
	{"unattributed_messages_receiver_id_idx", "ON unattributed_messages(receiver_id, id)"},
	{"credential_publish_leases_expires_at_idx", "ON credential_publish_leases(expires_at)"},
	{"archived_messages_evicted_search_body_idx", "ON archived_messages(synced_at, id) WHERE content_state = 'evicted' AND search_body <> ''"},
	{"audit_logs_routine_created_idx", "ON audit_logs(created_at DESC, id DESC) INCLUDE (action) WHERE (" + auditRoutinePredicate + ")"},
	{"audit_logs_non_routine_created_idx", "ON audit_logs(created_at DESC, id DESC) INCLUDE (action) WHERE " + auditDefaultHiddenActionsPredicate + " AND NOT (" + auditRoutinePredicate + ")"},
	{"audit_logs_visible_created_idx", "ON audit_logs(created_at DESC, id DESC) INCLUDE (action) WHERE " + auditDefaultHiddenActionsPredicate},
	// 10x-50x scale index governance: Index-Only Scan covering indexes, bounded prune paths, and HOT-friendly partial indexes.
	{"aliases_account_enabled_confirmed_idx", "ON aliases(account_id, enabled) WHERE COALESCE(last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'"},
	{"aliases_account_id_id_auto_enroll_idx", "ON aliases(account_id, id) WHERE enabled = TRUE AND auto_enroll_eligible = TRUE AND credential_mode = 'v2' AND credential_version > 0 AND COALESCE(last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'"},
	{"apple_alias_creation_events_created_at_idx", "ON apple_alias_creation_events(created_at DESC)"},
	{"archived_messages_internal_date_id_desc_idx", "ON archived_messages(internal_date DESC, id DESC)"},
	{"archived_messages_created_at_sla_idx", "ON archived_messages(created_at DESC) INCLUDE (account_id, internal_date)"},
	{"archived_messages_available_bytes_idx", "ON archived_messages(internal_date, id) INCLUDE (content_bytes) WHERE content_state = 'available'"},
	{"alias_messages_created_at_idx", "ON alias_messages(created_at, alias_id, message_id)"},
	{"account_jobs_terminal_updated_idx", "ON account_jobs(updated_at, id) WHERE status IN ('completed', 'failed', 'cancelled')"},
	{"account_jobs_recent_obs_idx", "ON account_jobs(updated_at, account_id) WHERE status IN ('running', 'completed')"},
	{"account_jobs_active_account_due_idx", "ON account_jobs(account_id, next_run_at) WHERE status IN ('pending', 'running')"},
	{"webhook_deliveries_pending_created_idx", "ON webhook_deliveries(created_at, id) WHERE status = 'pending'"},
	{"pool_leases_created_at_id_desc_idx", "ON pool_leases(created_at DESC, id)"},
	{"idx_account_antiban_events_created_at", "ON account_antiban_events(created_at DESC, id DESC)"},
	{"account_pacing_events_observed_at_idx", "ON account_pacing_events(observed_at)"},
	{"auth_challenges_created_desc_idx", "ON auth_challenges(created_at DESC, challenge_id)"},
	{"batch_jobs_status_updated_idx", "ON batch_jobs(status, updated_at)"},
	{"unattributed_messages_resolved_prune_idx", "ON unattributed_messages(resolved_at, id) WHERE status IN ('assigned', 'discarded') AND resolved_at > 0"},
	{"audit_logs_trusted_account_idx", "ON audit_logs(resource_id, created_at DESC, id DESC) WHERE resource_type = 'account' AND ((action = 'apple_device_code' AND result = 'success') OR (action = 'apple_aps_respond' AND result IN ('allow', 'approve', 'success')) OR (action = 'trusted_2fa' AND result = 'success') OR (action = 'challenge_approve' AND result = 'approved'))"},
	{"audit_logs_admin_created_idx", "ON audit_logs(admin_id, created_at DESC, id DESC) WHERE admin_id IS NOT NULL"},
}
