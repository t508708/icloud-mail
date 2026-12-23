package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const familyChallengePurposes = `'native_login','device_onboard','store_login','family_member_add','account_web','icloud_web','aps_approval','circle_pairing'`

func (s *Store) migrateFamilyMemberChallengePurpose(ctx context.Context, tx *sql.Tx) error {
	var definition string
	err := tx.QueryRowContext(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conrelid='auth_challenges'::regclass AND conname='auth_challenges_purpose_check'`).Scan(&definition)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if strings.Contains(definition, "'family_member_add'") {
		return nil
	}
	for _, statement := range []string{
		`ALTER TABLE auth_challenges DROP CONSTRAINT IF EXISTS auth_challenges_purpose_check`,
		`ALTER TABLE auth_challenges ADD CONSTRAINT auth_challenges_purpose_check CHECK(purpose IN (` + familyChallengePurposes + `))`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("extend family challenge purposes: %w", err)
		}
	}
	return nil
}
