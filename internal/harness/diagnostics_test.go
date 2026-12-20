package harness

import (
	"strings"
	"testing"
)

func TestWorkerLogBoundsAndClassifiesSplitWarnings(t *testing.T) {
	t.Parallel()
	var signals []string
	log := workerLog{report: func(_ int, kind string) { signals = append(signals, kind) }}
	for _, part := range []string{"initial error\nDEP0", "137 private", strings.Repeat("x", 5*diagnosticHalf), "sqlx slow statement: execution time ", "exceeded alert threshold DEP0137\nfinal error"} {
		if n, err := log.Write([]byte(part)); err != nil || n != len(part) {
			t.Fatal(n, err)
		}
	}
	if got := strings.Join(signals, ","); got != "node_filehandle,slow_statement" {
		t.Fatal(got)
	}
	got := log.String()
	if len(got) > 2*diagnosticHalf+64 || !strings.HasPrefix(got, "initial error") || !strings.HasSuffix(got, "final error") || !strings.Contains(got, "[worker diagnostics truncated]") {
		t.Fatal("missing boundary diagnostics or exceeded bound")
	}
}

func TestWorkerLogOnlyReportsSpecificWarnings(t *testing.T) {
	t.Parallel()
	var signals []string
	log := workerLog{report: func(_ int, kind string) { signals = append(signals, kind) }}
	for _, msg := range []string{"statistics on garbage collection", "ENFILE: too many open files in system", "Closing file descriptor 23 on garbage collection", "DEP0137"} {
		_, _ = log.Write([]byte(msg + "\n"))
	}
	if got := strings.Join(signals, ","); got != "enfile,node_filehandle" {
		t.Fatal(got)
	}
}
