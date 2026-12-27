package pgdb

import (
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"time"

	"github.com/romodevx/kontla/backend/internal/platform/worker"
)

const (
	jobLockPrefix    = "kontla/job/"
	jobUnlockTimeout = 5 * time.Second
)

// AdvisoryJobLocker takes a per-job session advisory lock from pool.
type AdvisoryJobLocker struct {
	pool *sql.DB
}

// NewAdvisoryJobLocker creates a per-job lock provider over pool.
func NewAdvisoryJobLocker(pool *sql.DB) (*AdvisoryJobLocker, error) {
	if pool == nil {
		return nil, fmt.Errorf("pgdb: nil pool")
	}
	return &AdvisoryJobLocker{pool: pool}, nil
}

// TryLock implements worker.Locker. A successful lock stays on its dedicated
// connection until unlock is called, including after a panicking job.
func (l *AdvisoryJobLocker) TryLock(ctx context.Context, name string) (func(), bool, error) {
	conn, err := l.pool.Conn(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("pgdb: job lock connection: %w", err)
	}
	var locked bool
	if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", jobLockKey(name)).Scan(&locked); err != nil {
		discardConn(conn)
		return nil, false, fmt.Errorf("pgdb: try job lock: %w", err)
	}
	if !locked {
		if err := conn.Close(); err != nil {
			return nil, false, fmt.Errorf("pgdb: release unlocked job connection: %w", err)
		}
		return nil, false, nil
	}
	return func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), jobUnlockTimeout)
		defer cancel()
		if _, err := conn.ExecContext(unlockCtx, "SELECT pg_advisory_unlock($1)", jobLockKey(name)); err != nil {
			discardConn(conn)
			return
		}
		// Close was attempted; do not discard the connection a second time.
		_ = conn.Close()
	}, true, nil
}

func jobLockKey(name string) int64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(jobLockPrefix + name))
	key := int64(hash.Sum64()) //nolint:gosec // preserve the 64 hash bits as PostgreSQL's signed advisory key
	if key == WorkerLeaderLockKey {
		key++
	}
	return key
}

var _ worker.Locker = (*AdvisoryJobLocker)(nil)
