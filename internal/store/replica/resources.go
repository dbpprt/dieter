package replica

import (
	"database/sql"
	"errors"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
)

func sqliteCode(err error) int {
	var e *sqlite.Error
	if err != nil && errors.As(err, &e) {
		return e.Code()
	}
	return 0
}

type snapshotMetrics struct {
	// Guarded by peerDBMu and bounded by peerSnapshotSlots.
	started            map[*peerView]time.Time
	peak               int
	rejected, failures atomic.Uint64
	lastCode           atomic.Int32
}

// ResourceStats distinguishes pinned snapshots and SQL connections from
// process descriptors. SQLite may retain a file after a connection closes.
type ResourceStats struct {
	Accounts, Open, InUse, Snapshots, PeakSnapshots, SnapshotLimit int
	Oldest                                                         time.Duration
	PoolWait                                                       time.Duration
	Rejected, Failures                                             uint64
	LastSQLiteCode                                                 int32
}

// Resources reports aggregate counts without opening a connection or
// retaining account identifiers. The daemon samples it outside the writer.
func (s *Store) Resources() ResourceStats {
	s.peerDBMu.Lock()
	defer s.peerDBMu.Unlock()
	m := &s.snapshots
	stats := ResourceStats{
		Accounts: len(s.peerDBs), Snapshots: len(m.started), PeakSnapshots: m.peak,
		SnapshotLimit: cap(s.peerSnapshotSlots), Rejected: m.rejected.Load(),
		Failures: m.failures.Load(), LastSQLiteCode: m.lastCode.Load(),
	}
	for _, start := range m.started {
		stats.Oldest = max(stats.Oldest, time.Since(start))
	}
	for _, pools := range []map[string]*sql.DB{s.peerDBs, s.peerReadDBs} {
		for _, db := range pools {
			v := db.Stats()
			stats.Open += v.OpenConnections
			stats.InUse += v.InUse
			stats.PoolWait += v.WaitDuration
		}
	}
	return stats
}
