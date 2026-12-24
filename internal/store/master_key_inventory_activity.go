package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Activity describes nonempty encrypted values in use, independently of their
// envelope version. Inactive ciphertext still participates in key retirement.
func (s *Store) inspectCiphertextActivityTx(ctx context.Context, tx *sql.Tx, target ciphertextInventoryTarget, now int64, summary *CiphertextTargetSummary) error {
	if summary.NonEmptyRows == 0 {
		return nil
	}
	predicate := "TRUE"
	var columns []string
	var required [][2]string
	var args []any
	accountColumn := "account_id"
	switch target.table {
	case "accounts", "mail_receivers", "pool_clients", "system_default_proxy_config":
		accountColumn = ""
		columns = []string{"enabled"}
		predicate = "t.enabled=TRUE"
	case "account_proxy_configs", "account_auto_login_configs":
		columns = []string{"enabled"}
		predicate = "t.enabled=TRUE"
	case "apple_native_devices":
		columns = []string{"provisioned"}
		predicate = "t.provisioned=TRUE"
	case "apple_native_sessions", "apple_store_sessions":
		columns = []string{"status"}
		predicate = "t.status='authenticated'"
	case "apple_web_sessions", "apple_account_sessions":
		columns = []string{"authenticated"}
		predicate = "t.authenticated=TRUE"
	case "apple_aps_devices":
		columns = []string{"enabled", "cert_not_after"}
		predicate = "t.enabled=TRUE AND t.cert_not_after>?"
		args = append(args, now)
	case "device_generations", "device_app_passwords", "apple_app_passwords":
		columns = []string{"status"}
		predicate = "t.status='active'"
	case "aliases":
		columns = []string{"enabled", "last_sync_error"}
		predicate = "t.enabled=TRUE AND COALESCE(t.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING'"
	case "pending_alias_api_keys":
		accountColumn = ""
		columns = []string{"alias_id"}
		required = append(required, [2]string{"aliases", "id"}, [2]string{"aliases", "account_id"},
			[2]string{"aliases", "enabled"}, [2]string{"aliases", "last_sync_error"},
			[2]string{"accounts", "id"}, [2]string{"accounts", "enabled"})
		predicate = `EXISTS (SELECT 1 FROM aliases al JOIN accounts ac ON ac.id=al.account_id
			WHERE al.id=t.alias_id AND al.enabled=TRUE AND ac.enabled=TRUE
			AND COALESCE(al.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING')`
	case "hme_creation_intents":
		// An expired worker lease remains resumable; it does not retire the key.
	case "apple_family_invitations":
		accountColumn = "organizer_account_id"
		columns = []string{"status", "expires_at", "consumed_at", "target_account_id"}
		predicate = `t.status='pending' AND t.expires_at>? AND t.consumed_at IS NULL
			AND EXISTS (SELECT 1 FROM accounts ac WHERE ac.id=t.target_account_id AND ac.enabled=TRUE)`
		args = append(args, now)
	default:
		return fmt.Errorf("missing ciphertext activity rule for %s", target.name)
	}
	if accountColumn != "" {
		columns = append(columns, accountColumn)
		required = append(required, [2]string{"accounts", "id"}, [2]string{"accounts", "enabled"})
		predicate += " AND EXISTS (SELECT 1 FROM accounts ac WHERE ac.id=t." + accountColumn + " AND ac.enabled=TRUE)"
	}
	for _, column := range columns {
		required = append(required, [2]string{target.table, column})
	}
	// Startup inspection can precede migrations. Leave activity unclassified
	// until all columns needed for the source's lifecycle are available.
	for _, field := range required {
		exists, err := s.tableColumnExistsTx(ctx, tx, field[0], field[1])
		if err != nil {
			return fmt.Errorf("inspect ciphertext activity columns for %s: %w", target.name, err)
		}
		if !exists {
			return nil
		}
	}
	query := "SELECT COUNT(*) FROM " + target.table + " t WHERE t." + target.column + "<>'' AND (" + predicate + ")"
	if err := s.txQueryRowContext(ctx, tx, query, args...).Scan(&summary.ActiveRows); err != nil {
		return fmt.Errorf("count ciphertext activity for %s: %w", target.name, err)
	}
	summary.InactiveRows = summary.NonEmptyRows - summary.ActiveRows
	return nil
}
