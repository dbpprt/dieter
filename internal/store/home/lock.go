package home

import (
	"context"
	"log/slog"
	"os"
	"time"
)

// WritePhases accumulates timings for one writer, which may commit more
// than one transaction. Durations overlap the total hold time.
type WritePhases struct {
	Prepare, Directory, BeginSQL, SQLBody, Commit, Effects, Cleanup, JournalSync, Publish time.Duration
	Scanned, Matched, Commits                                                             int
	SQLiteCode                                                                            int
}

type writerHolder struct {
	operation string
	since     time.Time
	phases    WritePhases
}

// WriterPhases belongs to one admitted writer only. A timeout may inspect
// the holder label and start time, never its mutable phases. A direct write
// under an independent file lock has no local sample to update.
func (s *Dir) WriterPhases() *WritePhases {
	if holder := s.holder.Load(); holder != nil {
		return &holder.phases
	}
	return &WritePhases{}
}

// WriterSample describes one admission attempt. Err reports an admission
// failure, never an ambiguous failure after a write. Operation and Holder
// are fixed labels supplied by the store, never user-provided identifiers.
type WriterSample struct {
	Operation, Holder                          string
	QueueDepth                                 int32
	Wait, LocalWait, FileWait, Held, HolderAge time.Duration
	WritePhases
	Err error
}

// SetWriterObserver configures bounded diagnostics before the store is used.
// The observer runs after release (or failed admission), may run concurrently,
// and must not block. It must not call back into the writer.
func (s *Dir) SetWriterObserver(observer func(WriterSample)) { s.writerObserver = observer }

// BeginWriteLock serializes access both within the process and across CLI/server
// processes without recording a change. Conditional writers use it to
// revalidate that a domain change is still necessary before advancing the change
// counter. Kernel file locking releases the cross-process lock on process exit.
func (s *Dir) BeginWriteLock() (func(), error) {
	return s.BeginWriteLockFor("other")
}

// BeginWriteLockFor labels a bounded lock acquisition in daemon diagnostics.
func (s *Dir) BeginWriteLockFor(operation string) (func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.BeginWriteLockContextFor(ctx, operation)
}

// BeginWriteLockContext is BeginWriteLock bounded by ctx.
func (s *Dir) BeginWriteLockContext(ctx context.Context) (func(), error) {
	return s.BeginWriteLockContextFor(ctx, "other")
}

// BeginWriteLockContextFor records local queueing and kernel admission separately.
func (s *Dir) BeginWriteLockContextFor(ctx context.Context, operation string) (release func(), err error) {
	requestedAt := time.Now()
	sample := WriterSample{Operation: operation, QueueDepth: s.waiters.Add(1) - 1}
	defer func() {
		if err != nil && s.writerObserver != nil {
			sample.Wait = time.Since(requestedAt)
			sample.Err = err
			s.writerObserver(sample)
		}
	}()
	err = s.writeMu.LockContext(ctx)
	s.waiters.Add(-1)
	sample.LocalWait = time.Since(requestedAt)
	if err != nil {
		if current := s.holder.Load(); current != nil {
			sample.Holder = current.operation
			sample.HolderAge = time.Since(current.since)
		}
		return nil, writerBusy(err)
	}
	defer func() {
		if err != nil {
			s.writeMu.Unlock()
		}
	}()
	if err = os.MkdirAll(s.Root, 0700); err != nil {
		return nil, err
	}
	fileStart := time.Now()
	unlockAdmission, err := s.writerAdmission(ctx)
	sample.FileWait = time.Since(fileStart)
	if err != nil {
		if ctx.Err() != nil {
			sample.Holder = "external"
		}
		return nil, writerBusy(err)
	}
	if err = s.establishStorageSchema(); err != nil {
		unlockAdmission()
		return nil, err
	}
	acquiredAt := time.Now()
	sample.Wait = acquiredAt.Sub(requestedAt)
	holder := &writerHolder{operation: operation, since: acquiredAt}
	s.holder.Store(holder)
	return func() {
		sample.Held = time.Since(acquiredAt)
		sample.WritePhases = holder.phases
		unlockAdmission()
		s.holder.Store(nil)
		s.writeMu.Unlock()
		if s.writerObserver != nil {
			s.writerObserver(sample)
		}
		if sample.Held > 100*time.Millisecond || sample.Wait > 100*time.Millisecond {
			slog.Debug("store writer lock", "operation", operation, "waitMs", sample.Wait.Milliseconds(), "heldMs", sample.Held.Milliseconds())
		}
	}, nil
}

// WriterQueued reports whether a writer of this process holds or awaits the
// writer lock. It is a point-in-time diagnostic.
func (s *Dir) WriterQueued() bool {
	if !s.writeMu.TryLock() {
		return true
	}
	s.writeMu.Unlock()
	return false
}

// BeginWrite acquires the central writer lock and records a durable pending
// change before the caller changes domain files.
func (s *Dir) BeginWrite() (func(), error) {
	return s.BeginWriteKind(MetadataChange)
}

// BeginWriteKind is BeginWrite for a change of kind (MetadataChange or
// ConversationChange).
func (s *Dir) BeginWriteKind(kind string) (func(), error) {
	return s.BeginWriteFor("other", kind)
}

// BeginWriteFor is BeginWriteKind with a fixed operation label.
func (s *Dir) BeginWriteFor(operation, kind string) (func(), error) {
	write, err := s.BeginConditionalWriteFor(operation)
	if err != nil {
		return nil, err
	}
	if err := write.Prepare(kind); err != nil {
		write.release()
		return nil, err
	}
	return write.Finish, nil
}

// Write is a conditional writer: it compares under the same lock as ordinary
// writers, but publishes a new mutation only when domain data changes (Prepare).
type Write struct {
	store   *Dir
	release func()
	pending *PendingMutation
}

// BeginConditionalWrite acquires the writer lock; call Prepare before changing
// domain files and Finish (always) to commit and release.
func (s *Dir) BeginConditionalWrite() (*Write, error) {
	return s.BeginConditionalWriteFor("other")
}

// BeginConditionalWriteFor labels a conditional writer.
func (s *Dir) BeginConditionalWriteFor(operation string) (*Write, error) {
	release, err := s.BeginWriteLockFor(operation)
	if err != nil {
		return nil, err
	}
	return &Write{store: s, release: release}, nil
}

func (w *Write) Prepare(kind string) error {
	var err error
	start := time.Now()
	w.pending, err = w.store.PrepareMutation(kind)
	w.store.WriterPhases().Prepare += time.Since(start)
	return err
}

func (w *Write) Finish() {
	s := w.store
	if s.hooks.BeforeCommit != nil {
		s.hooks.BeforeCommit()
	}
	// A failed commit leaves the durable pending marker for reader/next
	// writer recovery. Domain data is already durable; never hide a partial write.
	start := time.Now()
	if err := s.CommitMutation(w.pending); err != nil {
		slog.Error("change commit deferred to recovery", "error", err)
	}
	s.WriterPhases().Publish += time.Since(start)
	w.release()
	// Recovery may have changed domain data even when the requested update was
	// a no-op. Waking is a hint; readers compare the counters and send nothing
	// when nothing changed.
	s.NotifyChanges()
	if s.hooks.AfterRelease != nil {
		s.hooks.AfterRelease()
	}
}

// Hooks run around every committed write. The composition root sets them once,
// before the store is used.
type Hooks struct {
	// BeforeCommit runs under the writer lock before the change commits.
	BeforeCommit func()
	// AfterRelease runs after the writer lock is released.
	AfterRelease func()
}

// SetHooks installs the write hooks. Call it before the store is used.
func (s *Dir) SetHooks(hooks Hooks) { s.hooks = hooks }
