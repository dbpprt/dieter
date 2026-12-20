package daemon

import (
	"context"
	"errors"
	"log/slog"
	"math/bits"
	"os"
	"sync/atomic"
	"time"

	"github.com/dbpprt/dieter/internal/store"
	"github.com/dbpprt/dieter/internal/store/home"
	"github.com/dbpprt/dieter/internal/store/replica"
	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/unix"
)

// Never make a writer, worker or peer wait for logging. Only the monitor
// goroutine touches the rate limits and counters below.
type storageMonitor struct {
	writes  chan home.WriterSample
	workers chan workerWarning
	dropped atomic.Uint64
	last    map[string]time.Time
	log     *slog.Logger
}

type workerWarning struct {
	pid  int
	kind string
}

func monitorStorage(ctx context.Context, data *store.Store, log *slog.Logger) (*storageMonitor, func()) {
	ctx, cancel := context.WithCancel(ctx)
	m := &storageMonitor{writes: make(chan home.WriterSample, 128), workers: make(chan workerWarning, 16), log: log, last: map[string]time.Time{}}
	data.SetWriterObserver(m.observe)
	done := make(chan struct{})
	go func() { defer close(done); m.run(ctx, data.Replica) }()
	return m, func() { cancel(); <-done }
}

func (m *storageMonitor) observe(sample home.WriterSample) {
	select {
	case m.writes <- sample:
	default:
		m.dropped.Add(1)
	}
}
func (m *storageMonitor) worker(pid int, kind string) {
	select {
	case m.workers <- workerWarning{pid, kind}:
	default:
		m.dropped.Add(1)
	}
}

// Keys are fixed operation and error categories, never process or item IDs.
func (m *storageMonitor) allow(key string) bool {
	now := time.Now()
	if now.Sub(m.last[key]) < time.Minute {
		return false
	}
	m.last[key] = now
	return true
}

func (m *storageMonitor) writerEvent(w home.WriterSample, files int32) {
	reason := "slow"
	switch {
	case errors.Is(w.Err, unix.EMFILE):
		reason = "emfile"
	case errors.Is(w.Err, unix.ENFILE):
		reason = "enfile"
	case errors.Is(w.Err, context.DeadlineExceeded):
		reason = "admission_timeout"
	case errors.Is(w.Err, context.Canceled):
		return
	case w.Err != nil:
		reason = "admission_error"
	case w.SQLiteCode != 0:
		reason = "sqlite_error"
	case w.Commit >= 100*time.Millisecond:
		reason = "slow_commit"
	case w.Held < 250*time.Millisecond && w.Wait < 250*time.Millisecond:
		return
	}
	if !m.allow(w.Operation + "/" + reason) {
		return
	}
	m.log.Warn("storage writer", "operation", w.Operation, "reason", reason, "queueDepth", w.QueueDepth,
		"holder", w.Holder, "holderMs", w.HolderAge.Milliseconds(), "waitMs", w.Wait.Milliseconds(),
		"localWaitMs", w.LocalWait.Milliseconds(), "fileWaitMs", w.FileWait.Milliseconds(), "heldMs", w.Held.Milliseconds(),
		"prepareUs", w.Prepare.Microseconds(), "directoryUs", w.Directory.Microseconds(), "scanned", w.Scanned, "matched", w.Matched,
		"sqlBeginUs", w.BeginSQL.Microseconds(), "sqlBodyUs", w.SQLBody.Microseconds(), "sqlCommits", w.Commits,
		"sqlCommitUs", w.Commit.Microseconds(), "sqliteCode", w.SQLiteCode, "effectsUs", w.Effects.Microseconds(),
		"cleanupUs", w.Cleanup.Microseconds(), "journalSyncUs", w.JournalSync.Microseconds(), "publishUs", w.Publish.Microseconds(), "lastDaemonFDs", files)
}

// Upper bounds in microseconds, in powers of two. Use fixed storage even
// during sustained contention and include failed admissions in wait times.
type durations struct {
	buckets [64]uint64
	n       uint64
	max     time.Duration
}

func (d *durations) add(v time.Duration) {
	d.buckets[bits.Len64(uint64(v.Microseconds()))]++
	d.n++
	d.max = max(d.max, v)
}
func (d *durations) percentile(p uint64) uint64 {
	var total uint64
	for i, n := range d.buckets {
		total += n
		if total*100 >= p*d.n {
			return 1<<i - 1
		}
	}
	return 0
}
func (d *durations) summary() slog.Value {
	return slog.GroupValue(
		slog.Uint64("n", d.n), slog.Uint64("p50UsUpper", d.percentile(50)),
		slog.Uint64("p95UsUpper", d.percentile(95)), slog.Uint64("p99UsUpper", d.percentile(99)),
		slog.Int64("maxUs", d.max.Microseconds()),
	)
}

func fdCount(pid int) int32 {
	if pid <= 0 {
		return -1
	}
	p := process.Process{Pid: int32(pid)}
	n, err := p.NumFDs()
	if err != nil {
		return -1
	}
	return n
}

type descriptorPressure struct {
	consecutive int
	warned      bool
}

func (p *descriptorPressure) high(count int32, soft uint64) bool {
	if count < 0 || soft == 0 {
		p.consecutive = 0
		return false
	}
	ratio := float64(count) / float64(soft)
	if ratio < 0.7 {
		p.warned = false
	}
	if ratio < 0.8 {
		p.consecutive = 0
		return false
	}
	p.consecutive++
	if p.consecutive < 3 || p.warned {
		return false
	}
	p.warned = true
	return true
}

func (m *storageMonitor) run(ctx context.Context, peers *replica.Store) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	var wait, hold, commit durations
	var pressure descriptorPressure
	var failed, rejections, readFailures uint64
	var ticks int
	lastFDs := int32(-1)
	sample := func() {
		count := fdCount(os.Getpid())
		previous := lastFDs
		if count >= 0 {
			lastFDs = count
		}
		var limit unix.Rlimit
		if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
			limit = unix.Rlimit{}
		}
		stats := peers.Resources()
		level := slog.LevelInfo
		switch {
		case pressure.high(count, limit.Cur), stats.Rejected > rejections, stats.Failures > readFailures:
			level = slog.LevelWarn
		case ticks%10 != 0:
			return
		}
		rejections, readFailures = stats.Rejected, stats.Failures
		m.log.Log(ctx, level, "storage resources", "pid", os.Getpid(), "daemonFDs", count, "lastDaemonFDs", previous,
			"softLimit", limit.Cur, "hardLimit", limit.Max, "accounts", stats.Accounts, "sqlOpen", stats.Open,
			"sqlInUse", stats.InUse, "poolWaitMsTotal", stats.PoolWait.Milliseconds(), "snapshots", stats.Snapshots,
			"snapshotPeak", stats.PeakSnapshots, "snapshotLimit", stats.SnapshotLimit, "oldestMs", stats.Oldest.Milliseconds(),
			"rejectedTotal", rejections, "snapshotErrorsTotal", readFailures, "lastSQLiteCode", stats.LastSQLiteCode,
			"wait", wait.summary(), "hold", hold.summary(), "commitPerWriter", commit.summary(), "admissionFailures", failed,
			"dropped", m.dropped.Swap(0))
		wait, hold, commit = durations{}, durations{}, durations{}
		failed = 0
	}
	sample()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ticks++
			sample()
		case w := <-m.writes:
			wait.add(w.Wait)
			if w.Err == nil {
				hold.add(w.Held)
			} else {
				failed++
			}
			if w.Commits > 0 {
				commit.add(w.Commit)
			}
			m.writerEvent(w, lastFDs)
		case w := <-m.workers:
			if m.allow("worker/" + w.kind) {
				m.log.Warn("harness diagnostic", "category", w.kind, "workerPID", w.pid, "workerFDs", fdCount(w.pid), "lastDaemonFDs", lastFDs)
			}
		}
	}
}
