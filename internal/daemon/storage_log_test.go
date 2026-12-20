package daemon

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dbpprt/dieter/internal/store/home"
)

func TestStorageDiagnosticsAreBoundedAndRedacted(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	m := &storageMonitor{log: slog.New(slog.NewTextHandler(&b, nil)), last: map[string]time.Time{}, writes: make(chan home.WriterSample, 1)}
	w := home.WriterSample{Operation: "peer.merge", Holder: "card.create", Err: errors.New("private account details")}
	m.observe(w)
	m.observe(w)
	if m.dropped.Load() != 1 {
		t.Fatal("unbounded observer")
	}
	m.writerEvent(w, 17)
	m.writerEvent(w, 17)
	m.writerEvent(home.WriterSample{Operation: "turn.append", WritePhases: home.WritePhases{Commit: 101 * time.Millisecond}}, 17)
	m.writerEvent(home.WriterSample{Operation: "card.create", Held: time.Millisecond}, 17)
	output := b.String()
	if strings.Contains(output, "private") || strings.Count(output, "storage writer") != 2 || !strings.Contains(output, "holder=card.create") || !strings.Contains(output, "reason=slow_commit") {
		t.Fatal(output)
	}
	var d durations
	for i := range 100 {
		d.add(time.Duration(i) * time.Microsecond)
	}
	if d.percentile(50) != 63 || d.percentile(99) != 127 {
		t.Fatal(d)
	}
}

func TestDescriptorPressureRequiresSustainedSamples(t *testing.T) {
	t.Parallel()
	if fdCount(os.Getpid()) < 1 {
		t.Fatal("cannot read own descriptor count")
	}
	var p descriptorPressure
	for i, n := range []int32{90, -1, 90, 90, 90, 90, 72, 81, 90, 91, 69, 80, 81, 82} {
		if p.high(n, 100) != (i == 4 || i == 13) {
			t.Fatalf("unexpected pressure alert at %d", i)
		}
	}
}
