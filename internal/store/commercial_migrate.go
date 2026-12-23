package store

import (
	"context"
	"database/sql"
)

func (s *Store) migrateP2(ctx context.Context, tx *sql.Tx) error {
	for _, migrate := range []func(context.Context, *sql.Tx) error{
		s.migrateSharedReceivers, s.MigrateUnattributedMessages, s.migrateSidecarAffinity, s.migrateKeyRotationJobs, s.migratePublishCoordination,
	} {
		if err := migrate(ctx, tx); err != nil {
			return err
		}
	}
	return nil
}
