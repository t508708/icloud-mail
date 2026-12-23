package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"os"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

type CompactLatestMessagesOptions struct {
	LockTimeout      time.Duration
	StatementTimeout time.Duration
	// DataDirectory is the PostgreSQL server's local data mount, when its path
	// differs from SHOW data_directory (for example a bind-mounted container).
	DataDirectory string
}

type RelationBytes struct{ Total, TOAST int64 }
type CompactLatestMessagesResult struct {
	Skipped       bool
	Before, After RelationBytes
	Recovered     int64
}

// CompactLatestMessagesDataSource opens without startup migrations or ANALYZE,
// so maintenance lock limits apply before any table operation is attempted.
func CompactLatestMessagesDataSource(ctx context.Context, dataSource string, options CompactLatestMessagesOptions) (CompactLatestMessagesResult, error) {
	if !hasPostgresScheme(dataSource) {
		return CompactLatestMessagesResult{Skipped: true}, nil
	}
	connectionURL, err := normalizePostgresURL(dataSource)
	if err != nil {
		return CompactLatestMessagesResult{}, err
	}
	configuration, err := pgx.ParseConfig(connectionURL)
	if err != nil {
		return CompactLatestMessagesResult{}, fmt.Errorf("parse maintenance database configuration: %w", err)
	}
	db := stdlib.OpenDB(*configuration)
	db.SetMaxOpenConns(1)
	defer db.Close()
	return newStore(db).CompactLatestMessages(ctx, options)
}

func latestMessageRelationBytes(ctx context.Context, conn *sql.Conn) (RelationBytes, error) {
	var sizes RelationBytes
	err := conn.QueryRowContext(ctx, `SELECT pg_total_relation_size(c.oid), CASE WHEN c.reltoastrelid=0 THEN 0 ELSE pg_total_relation_size(c.reltoastrelid) END FROM pg_class c WHERE c.oid='latest_messages'::regclass`).Scan(&sizes.Total, &sizes.TOAST)
	return sizes, err
}

func compactSpaceSufficient(available uint64, total int64) bool {
	return total >= 0 && uint64(total) <= math.MaxUint64/2 && available >= uint64(total)*2
}

// CompactLatestMessages runs only through an explicit maintenance invocation.
// The dedicated connection is discarded so timeout settings never reach the
// application's pooled sessions.
func (s *Store) CompactLatestMessages(ctx context.Context, options CompactLatestMessagesOptions) (CompactLatestMessagesResult, error) {
	result := CompactLatestMessagesResult{}
	if options.LockTimeout == 0 {
		options.LockTimeout = 2 * time.Second
	}
	if options.StatementTimeout == 0 {
		options.StatementTimeout = 5 * time.Minute
	}
	if options.LockTimeout < time.Millisecond || options.StatementTimeout < time.Millisecond {
		return result, errors.New("maintenance timeouts must be at least 1ms")
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return result, err
	}
	defer conn.Close()
	defer conn.Raw(func(any) error { return driver.ErrBadConn })
	for _, setting := range []struct {
		name  string
		value time.Duration
	}{{"lock_timeout", options.LockTimeout}, {"statement_timeout", options.StatementTimeout}} {
		if _, err = conn.ExecContext(ctx, fmt.Sprintf("SET %s = '%dms'", setting.name, setting.value.Milliseconds())); err != nil {
			return result, fmt.Errorf("set %s: %w", setting.name, err)
		}
	}
	var longTransactions int64
	longTransactionThreshold := max(options.LockTimeout*2, 5*time.Second)
	err = conn.QueryRowContext(ctx, `SELECT COUNT(DISTINCT a.pid) FROM pg_stat_activity a JOIN pg_locks l ON l.pid=a.pid WHERE l.relation='latest_messages'::regclass AND l.granted AND a.pid<>pg_backend_pid() AND a.xact_start < clock_timestamp() - ($1 * interval '1 millisecond') AND a.state <> 'idle'`, longTransactionThreshold.Milliseconds()).Scan(&longTransactions)
	if err != nil {
		return result, fmt.Errorf("inspect latest_messages transactions: %w", err)
	}
	if longTransactions > 0 {
		return result, fmt.Errorf("latest_messages has %d long-running transactions", longTransactions)
	}
	result.Before, err = latestMessageRelationBytes(ctx, conn)
	if err != nil {
		return result, fmt.Errorf("read relation sizes: %w", err)
	}
	dataDirectory := options.DataDirectory
	if dataDirectory == "" {
		if err = conn.QueryRowContext(ctx, `SHOW data_directory`).Scan(&dataDirectory); err != nil {
			return result, fmt.Errorf("read PostgreSQL data directory: %w", err)
		}
	}
	var fs syscall.Statfs_t
	if err = syscall.Statfs(dataDirectory, &fs); err != nil {
		if options.DataDirectory == "" && errors.Is(err, os.ErrNotExist) {
			return result, fmt.Errorf("inspect PostgreSQL data mount %q: database and maintenance command may run in different containers; specify --data-directory with a host mount path on the same partition as the PostgreSQL data: %w", dataDirectory, err)
		}
		return result, fmt.Errorf("inspect PostgreSQL data mount %q: %w", dataDirectory, err)
	}
	if fs.Bsize <= 0 || uint64(fs.Bsize) > math.MaxUint64/max(fs.Bavail, 1) {
		return result, errors.New("PostgreSQL data mount reported invalid available space")
	}
	available := fs.Bavail * uint64(fs.Bsize)
	if !compactSpaceSufficient(available, result.Before.Total) {
		return result, fmt.Errorf("insufficient PostgreSQL data space: available=%d, required=%d", available, uint64(result.Before.Total)*2)
	}
	if _, err = conn.ExecContext(ctx, `VACUUM (FULL, ANALYZE) latest_messages`); err != nil {
		return result, fmt.Errorf("compact latest_messages: %w", err)
	}
	result.After, err = latestMessageRelationBytes(ctx, conn)
	if err != nil {
		return result, fmt.Errorf("read compacted relation sizes: %w", err)
	}
	result.Recovered = result.Before.Total - result.After.Total
	return result, nil
}
