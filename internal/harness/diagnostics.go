package harness

import "bytes"

// Keep both the first failure and the final provider diagnostic. The bridge
// can print arbitrary amounts of data on either stream. These logs are read
// only after Wait has joined exec's stderr copy goroutine.
const diagnosticHalf = 32 << 10

type workerLog struct {
	first, last []byte
	truncated   bool
	pid         int
	report      func(int, string)
	seen        map[string]bool
}

func (l *workerLog) Write(p []byte) (int, error) {
	n := len(p)
	if l.report != nil {
		// Match across writes, including when a short marker straddles the cut.
		prior := l.last
		if len(prior) < 96 {
			prior = append(bytes.Clone(l.first[max(0, len(l.first)-96):]), prior...)
		}
		boundary := append(bytes.Clone(prior[max(0, len(prior)-96):]), p[:min(len(p), 96)]...)
		for _, marker := range []struct{ pattern, kind string }{
			{"ENFILE", "enfile"}, {"too many open files in system", "enfile"},
			{"EMFILE", "emfile"}, {"too many open files", "open_files"},
			{"DEP0137", "node_filehandle"}, {"Closing file descriptor ", "node_filehandle"},
			{"slow statement: execution time exceeded alert threshold", "slow_statement"},
			{"unable to open database file", "database_open"},
		} {
			if marker.kind == "open_files" && (l.seen["emfile"] || l.seen["enfile"]) {
				continue
			}
			if !l.seen[marker.kind] && (bytes.Contains(p, []byte(marker.pattern)) || bytes.Contains(boundary, []byte(marker.pattern))) {
				if l.seen == nil {
					l.seen = map[string]bool{}
				}
				l.seen[marker.kind] = true
				l.report(l.pid, marker.kind)
			}
		}
	}
	take := min(diagnosticHalf-len(l.first), len(p))
	l.first = append(l.first, p[:take]...)
	p = p[take:]
	if over := len(l.last) + len(p) - diagnosticHalf; over > 0 {
		l.truncated = true
		if over >= len(l.last) {
			l.last = l.last[:0]
			p = p[len(p)-diagnosticHalf:]
		} else {
			l.last = l.last[:copy(l.last, l.last[over:])]
		}
	}
	l.last = append(l.last, p...)
	return n, nil
}

func (l *workerLog) String() string {
	if l.truncated {
		return string(l.first) + "\n[worker diagnostics truncated]\n" + string(l.last)
	}
	return string(l.first) + string(l.last)
}
