package check

// Real traces: testdata/ holds runs recorded from the real guest under the
// host (targets/pebble/record_test.go). Each is checked for its expected
// class, and the clean one carries the planted mutants (one per failure path
// the synthetic tests cannot reach with real line shapes).

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func load(t *testing.T, name string) []byte {
	t.Helper()
	f, err := os.Open("../testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mutate(trace []byte, f func(line string) []string) []byte {
	var out []string
	for _, l := range strings.Split(strings.TrimRight(string(trace), "\n"), "\n") {
		out = append(out, f(l)...)
	}
	return []byte(strings.Join(out, "\n") + "\n")
}

func realClean(t *testing.T) []byte {
	t.Helper()
	tr := load(t, "clean-faults0-seed1.txt.gz")
	r := Check(tr, Config{Servers: 1})
	s := r.Stats
	if !r.OK() || len(r.Warnings) != 0 || !s.Done || !s.Dumped || s.Acked < 500 || s.Effects < s.Acked || s.Flushes == 0 || s.Compactions == 0 {
		t.Fatalf("control: the recorded clean trace is not clean or not live: %s %v", r.Summary(), r.Violations)
	}
	return tr
}

func TestRealCanaryIsAckWithoutEffect(t *testing.T) {
	r := Check(load(t, "canary-nosync-seed1.txt.gz"), Config{Servers: 1})
	if !hasClass(r, "ack-without-effect") || !r.Stats.Dumped || hasClass(r, "harness-incomplete") {
		t.Fatalf("recorded nosync loss not flagged as a lost write: %s %v", r.Summary(), r.Classes())
	}
}

// Pebble's deliberate panic at a failed WAL rotation (the error value printed
// as a bare pointer, then "unlock of unlocked mutex") after an injected EIO is
// a fail-stop, not a restart failure. Mutant: the injected fault line removed
// -> restart failure.
func TestRealRotateWALPanicIsFailStop(t *testing.T) {
	tr := load(t, "rotatewal-panic-eio-seed15.txt.gz")
	r := Check(tr, Config{Servers: 1})
	if hasClass(r, "restart failure") || r.Stats.FailStops < 1 {
		t.Fatalf("rotateWAL panic not excused: %s %v", r.Summary(), r.Violations)
	}
	noFault := mutate(tr, func(l string) []string {
		if strings.Contains(l, "  disk: E") {
			return nil
		}
		return []string{l}
	})
	if r := Check(noFault, Config{Servers: 1}); !hasClass(r, "restart failure") {
		t.Fatalf("rotateWAL panic without an injected fault excused: %s", r.Summary())
	}
}

func TestRealMutantEffectRemoved(t *testing.T) {
	done := false
	tr := mutate(realClean(t), func(l string) []string {
		if !done && strings.Contains(l, " | EV effect scope=pebble ") {
			done = true
			return nil
		}
		return []string{l}
	})
	if r := Check(tr, Config{Servers: 1}); count(r, "ack-without-effect") != 1 {
		t.Fatalf("want exactly 1 ack-without-effect, got %s %v", r.Summary(), r.Violations)
	}
}

func TestRealMutantDumpMissing(t *testing.T) {
	tr := mutate(realClean(t), func(l string) []string {
		if strings.Contains(l, "CLIENT dump journal=") || strings.Contains(l, " | EV effect scope=pebble ") {
			return nil
		}
		return []string{l}
	})
	if r := Check(tr, Config{Servers: 1}); !hasClass(r, "harness-incomplete") {
		t.Fatalf("want harness-incomplete, got %s %v", r.Summary(), r.Violations)
	}
}

func TestRealMutantMalformedLine(t *testing.T) {
	done := false
	tr := mutate(realClean(t), func(l string) []string {
		if !done && strings.Contains(l, " | EV kv.inv ") {
			done = true
			return []string{l + ` bad="unterminated`}
		}
		return []string{l}
	})
	if r := Check(tr, Config{Servers: 1}); len(r.Warnings) == 0 {
		t.Fatalf("a malformed event must make the run inconclusive: %s", r.Summary())
	}
}

// Benign mutants leave the real clean trace clean.
func TestRealNoFalsePositiveOnBenignMutants(t *testing.T) {
	base := realClean(t)
	for name, f := range map[string]func(string) []string{
		"trailing-space": func(l string) []string { return []string{l + " "} },
		"noise-lines": func(l string) []string {
			if strings.Contains(l, "CLIENT dump journal=") {
				return []string{"0.500000000 n0.0  | PEBBLE ERROR metrics", "0.500000000 n0.0  KILL", l}
			}
			return []string{l}
		},
	} {
		if r := Check(mutate(base, f), Config{Servers: 1}); !r.OK() || len(r.Warnings) != 0 {
			t.Errorf("%s: false positive: %s %v %v", name, r.Summary(), r.Violations, r.Warnings)
		}
	}
}

// at is a trace line's time field.
func at(l string) string { ts, _, _ := strings.Cut(l, " "); return ts }

// panicMem is the frames a nil deref inside the old WAL's Close puts between
// the panic( frame and rotateWAL, at the time of line l.
func panicMem(l string) []string {
	return []string{at(l) + " n0.1  | runtime.panicmem(...)", at(l) + " n0.1  | \truntime/panic.go:262",
		at(l) + " n0.1  | github.com/cockroachdb/pebble/v2/record.(*LogWriter).Close(0xe94000)",
		at(l) + " n0.1  | \tgithub.com/cockroachdb/pebble/v2@v2.1.7/record/log_writer.go:690 +0x12", l}
}

// The reviewer's probes on #392, as edits of the recorded rotateWAL panic
// (seed 15, n0.1): each is a real failure of the same shape with the fault or
// the frame elsewhere, and none may be excused (harness checklist item 10).
func TestRealRotateWALNotExcused(t *testing.T) {
	base := load(t, "rotatewal-panic-eio-seed15.txt.gz")
	const (
		fault  = "n0.1  disk: EIO rename data/000018.log data/000024.log"
		walErr = "n0.1  | PEBBLE walerr create "
		panicL = "n0.1  | panic: (*withstack.withStack) 0xd8c828"
		frame  = "n0.1  | github.com/cockroachdb/pebble/v2.(*DB).rotateWAL(0xe76508)"
		header = "n0.1  | goroutine 20 [running]:"
	)
	for _, s := range []string{fault, walErr, panicL, frame, header} {
		if !strings.Contains(string(base), s) {
			t.Fatalf("fixture lacks %q", s)
		}
	}
	for name, f := range map[string]func(string) []string{
		// P1: a nil deref inside the old WAL's Close, rotateWAL below it, after
		// an unrelated EIO on an sstable read.
		"P1 nil deref under rotateWAL": func(l string) []string {
			switch {
			case strings.Contains(l, fault):
				return []string{at(l) + " n0.1  disk: EIO read ino=12 off=0"}
			case strings.Contains(l, walErr):
				return nil
			case strings.Contains(l, panicL):
				return []string{at(l) + " n0.1  | panic: runtime error: invalid memory address or nil pointer dereference",
					at(l) + " n0.1  | [signal 0xb code=0x0 addr=0x0 pc=0x0]"}
			case strings.Contains(l, frame):
				return panicMem(l)
			}
			return []string{l}
		},
		// P1 with the WAL fault and walerr kept: the frame that called panic
		// is still not rotateWAL.
		"P1 with a WAL fault": func(l string) []string {
			if strings.Contains(l, frame) {
				return panicMem(l)
			}
			return []string{l}
		},
		// P5: the panicking goroutine is goroutine 1 with its own panic;
		// rotateWAL is only in goroutine 20's stack, dumped after it.
		"P5 rotateWAL in another goroutine": func(l string) []string {
			switch {
			case strings.Contains(l, panicL):
				return []string{at(l) + " n0.1  | panic: pebble: inconsistent batch count: 2 vs 3"}
			case strings.HasSuffix(l, header):
				return []string{at(l) + " n0.1  | goroutine 1 [running]:",
					at(l) + " n0.1  | github.com/cockroachdb/pebble/v2.(*Batch).apply(0xe41450)",
					at(l) + " n0.1  | \tgithub.com/cockroachdb/pebble/v2@v2.1.7/batch.go:1101 +0x20",
					at(l) + " n0.1  | ", at(l) + " n0.1  | goroutine 20 [semacquire]:"}
			}
			return []string{l}
		},
		// The WAL fault and walerr a second before the panic: outside the window.
		"fault outside the window": func(l string) []string {
			if strings.Contains(l, fault) || strings.Contains(l, walErr) {
				return []string{"7.518683518" + l[len(at(l)):]}
			}
			return []string{l}
		},
		// A fault on another file: no walerr line ties it to the WAL.
		"fault not on a WAL file": func(l string) []string {
			if strings.Contains(l, walErr) {
				return nil
			}
			return []string{l}
		},
	} {
		r := Check(mutate(base, f), Config{Servers: 1})
		if !hasClass(r, "restart failure") || r.Stats.FailStops != 2 {
			t.Errorf("%s: want the n0.1 exit a restart failure (and only the 2 FAILSTOP exits excused): %s %v", name, r.Summary(), r.Violations)
		}
	}
}

func count(r *Report, class string) int {
	n := 0
	for _, v := range r.Violations {
		if v.Class() == class {
			n++
		}
	}
	return n
}

// The pinned seeds of the read-before-sync excuse (173 and 329: a get read a
// pending Sync put, and the power loss that ended the incarnation dropped the
// record before its WAL sync — pebble v2.1.7 commit.go:174-178 allows that).
// Excused with the warning, the only one.
func TestRealReadBeforeSyncExcused(t *testing.T) {
	for _, f := range []string{"read-before-sync-seed173.txt.gz", "read-before-sync-seed329.txt.gz"} {
		wantExcused(t, f, Check(load(t, f), Config{Servers: 1}))
	}
}

// Each hard limit of the excuse re-broken on the recorded seed 173: the
// violation stands exactly as it did before the excuse existed.
func TestRealReadBeforeSyncHardLimits(t *testing.T) {
	base := load(t, "read-before-sync-seed173.txt.gz")
	const (
		info = " | EV kv.info id=c0-273"
		kill = "9.962489829 n0.1  KILL (power loss)"
	)
	for _, s := range []string{info, kill, " | EV kv.inv id=c0-273 op=put key=k1 val=c0-273", " | EV kv.ok id=gc2-260 val=c0-273"} {
		if !strings.Contains(string(base), s) {
			t.Fatalf("fixture lacks %q", s)
		}
	}
	// The put was acked after all: an acked write lost is never excused (the
	// client's DONE counters and the released acks now disagree too, extra
	// harness-incomplete violations).
	acked := mutate(base, func(l string) []string {
		if strings.Contains(l, info) {
			return []string{strings.Replace(l, "kv.info", "kv.ok", 1)}
		}
		return []string{l}
	})
	wantNotExcused(t, "the put acked", Check(acked, Config{Servers: 1}))
	// A kill -9 instead of the power loss: the page cache keeps the record.
	killed := mutate(base, func(l string) []string {
		if strings.HasPrefix(l, kill) {
			return []string{strings.Replace(l, "KILL (power loss)", "KILL", 1)}
		}
		return []string{l}
	})
	wantNotExcused(t, "kill -9, not a power loss", Check(killed, Config{Servers: 1}))
}

// The pinned late WAL fail-stop (seed 2478: the injected EIO on the WAL write
// at 7.339 s, the walerr at +0 ns, the fatal commit error at +68 ms): clean,
// the stop excused through the WAL tie. Each tie broken on the recorded trace
// turns the exit back into a restart failure.
func TestRealLateWALFailStop(t *testing.T) {
	base := load(t, "late-wal-eio-seed2478.txt.gz")
	const (
		fault  = " n0.1  disk: EIO write ino=19 off=0 len=2093 landed=0"
		walErr = " n0.1  | PEBBLE walerr write /data/000015.log: write /data/000015.log: input/output error"
		stop   = " n0.1  | FAILSTOP io=eio fatal: pebble: fatal commit error: write /data/000015.log: input/output error"
	)
	for _, s := range []string{fault, walErr, stop} {
		if !strings.Contains(string(base), s) {
			t.Fatalf("fixture lacks %q", s)
		}
	}
	r := Check(base, Config{Servers: 1})
	wantOK(t, "seed 2478", r)
	if r.Stats.FailStops < 1 || !slices.Contains(r.Stats.StopGaps, 68134956*time.Nanosecond) {
		t.Fatalf("the late stop is not counted with its 68 ms gap: %s %v", r.Summary(), r.Stats.StopGaps)
	}
	// A tie broken on the real trace: the exit is a restart failure again.
	for name, f := range map[string]func(string) []string{
		"no walerr (B2)": func(l string) []string {
			if strings.Contains(l, walErr) {
				return nil
			}
			return []string{l}
		},
		"another file in the stop (B1)": func(l string) []string {
			if strings.Contains(l, stop) {
				return []string{strings.Replace(l, "/data/000015.log", "/data/000016.log", 1)}
			}
			return []string{l}
		},
		// 20 ms after the fault: past failStopWindow, still before the stop,
		// so only the walerr's window leg is broken.
		"walerr past the fault's window (B3)": atShift(walErr, 20*time.Millisecond),
		// 50 ms past the stop's time, the line kept in place.
		"walerr after the stop": atShift(walErr, 80*time.Millisecond),
	} {
		wantClass(t, name, Check(mutate(base, f), Config{Servers: 1}), "restart failure")
	}
}

// atShift returns a mutator that moves every line containing substr d later
// in time, keeping its place in the file.
func atShift(substr string, d time.Duration) func(string) []string {
	return func(l string) []string {
		if !strings.Contains(l, substr) {
			return []string{l}
		}
		x := nsAt(at(l)) + int64(d)
		return []string{fmt.Sprintf("%d.%09d", x/1e9, x%1e9) + l[len(at(l)):]}
	}
}
