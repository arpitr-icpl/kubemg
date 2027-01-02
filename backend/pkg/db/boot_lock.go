package db

import (
	"context"
	"fmt"
	"log/slog"

	"gorm.io/gorm"
)

// bootLockKey is the advisory lock every replica takes around its boot work.
// The number means nothing; it only has to be the same in every build.
const bootLockKey = 0x6b756265_6d67 // "kubemg"

// LockBoot makes the work a boot does to the database run in one process at a
// time: the schema migration, re-encrypting stored credentials, and seeding the
// first administrator. Replicas started together would otherwise race through
// each of them, and two sessions creating one table is an error, not a wait.
//
// It is a transaction-level advisory lock held on one connection while the work
// runs on the others, so it ends with the transaction or the process, whichever
// is first, and works through a pooler in transaction mode. That takes a second
// connection: a pool capped at one cannot hold the lock and do the work, so
// there it is skipped, as it was before the lock existed.
//
// Call release once the work is done. Anything that fails before that is
// expected to end the process, which releases it too.
func LockBoot(ctx context.Context, gdb *gorm.DB) (release func(), err error) {
	pool, err := gdb.DB()
	if err != nil {
		return nil, fmt.Errorf("connection pool: %w", err)
	}
	if pool.Stats().MaxOpenConnections == 1 {
		slog.Warn("boot work is not locked against another replica: DB_MAX_OPEN_CONNS is 1")
		return func() {}, nil
	}

	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("boot lock: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(bootLockKey)); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("boot lock: %w", err)
	}
	return func() { _ = tx.Rollback() }, nil
}
