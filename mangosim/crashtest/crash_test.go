package crashtest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tetratelabs/wazero"

	"go.escoza.com/mangosim/internal/goenv"
)

// recorder is a TB that records what CrashRecover reports. Its Fatalf ends
// the calling goroutine as testing.T's does, so run calls CrashRecover on a
// goroutine of its own.
type recorder struct {
	dir   string
	logs  []string
	fatal []string
}

func (r *recorder) Helper()         {}
func (r *recorder) TempDir() string { return r.dir }
func (r *recorder) Logf(f string, a ...any) {
	r.logs = append(r.logs, fmt.Sprintf(f, a...))
}
func (r *recorder) Fatalf(f string, a ...any) {
	r.fatal = append(r.fatal, fmt.Sprintf(f, a...))
	runtime.Goexit()
}

// run calls CrashRecover(r, write, recover) and waits for it.
func (r *recorder) run(write, recover func(*Crash)) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		CrashRecover(r, write, recover)
	}()
	<-done
}

// TestCrashRecoverNative: with no host, write runs and then recover, on the
// same new directory below t.TempDir(); Acked is every key in Ack order and
// Crashed is false in both; one log line says no crash was injected.
func TestCrashRecoverNative(t *testing.T) {
	r := &recorder{dir: t.TempDir()}
	var steps []string
	var dir string
	r.run(func(c *Crash) {
		steps = append(steps, "write")
		dir = c.Dir
		if err := os.WriteFile(filepath.Join(c.Dir, "f"), []byte("x"), 0o644); err != nil {
			t.Error(err)
		}
		for _, k := range []string{"a", "b", "c"} {
			c.Ack(k)
		}
		if got := c.Acked(); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
			t.Errorf("Acked during write = %q, want [a b c]", got)
		}
		if c.Crashed() {
			t.Error("Crashed during write = true")
		}
	}, func(c *Crash) {
		steps = append(steps, "recover")
		if c.Dir != dir {
			t.Errorf("recover's Dir = %q, write's = %q", c.Dir, dir)
		}
		if b, err := os.ReadFile(filepath.Join(c.Dir, "f")); err != nil || string(b) != "x" {
			t.Errorf("write's file in recover = %q, %v", b, err)
		}
		if got := c.Acked(); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
			t.Errorf("Acked in recover = %q, want [a b c]", got)
		}
		if c.Crashed() {
			t.Error("Crashed in recover = true with no crash")
		}
	})
	if !reflect.DeepEqual(steps, []string{"write", "recover"}) {
		t.Errorf("steps = %q, want [write recover]", steps)
	}
	if rel, err := filepath.Rel(r.dir, dir); err != nil || strings.Contains(rel, "/") || !strings.HasPrefix(rel, "crash") {
		t.Errorf("Dir = %q, want a new crash* directory directly below TempDir %q", dir, r.dir)
	}
	if len(r.fatal) != 0 {
		t.Errorf("Fatalf calls: %q", r.fatal)
	}
	if len(r.logs) != 1 || !strings.Contains(r.logs[0], "no crash was injected") {
		t.Errorf("log lines = %q, want exactly one saying no crash was injected", r.logs)
	}
}

// TestCrashRecoverWriteFails: a write that fails the test ends CrashRecover
// there; recover does not run, and nothing is logged.
func TestCrashRecoverWriteFails(t *testing.T) {
	r := &recorder{dir: t.TempDir()}
	recovered := false
	r.run(func(c *Crash) {
		r.Fatalf("store broke")
	}, func(c *Crash) { recovered = true })
	if recovered {
		t.Error("recover ran after write failed the test")
	}
	if !reflect.DeepEqual(r.fatal, []string{"store broke"}) || len(r.logs) != 0 {
		t.Errorf("fatal = %q, logs = %q; want only write's own failure", r.fatal, r.logs)
	}
}

// TestCrashRecoverRealT runs the helper with a *testing.T, which must
// satisfy TB.
func TestCrashRecoverRealT(t *testing.T) {
	n := 0
	CrashRecover(t, func(c *Crash) { n++; c.Ack("k") }, func(c *Crash) {
		n++
		if got := c.Acked(); !reflect.DeepEqual(got, []string{"k"}) {
			t.Errorf("Acked = %q", got)
		}
	})
	if n != 2 {
		t.Errorf("funcs run = %d, want 2", n)
	}
}

// TestCrashAckedAfterCrash: after a crash after candidate k, Acked is the
// keys whose mark is at most k, in Ack order: an Ack made right after
// candidate k rests only on candidates up to k, which the image holds.
func TestCrashAckedAfterCrash(t *testing.T) {
	c := &Crash{acks: []ack{{0, "a"}, {2, "b"}, {3, "c"}, {3, "d"}, {4, "e"}}}
	for _, tt := range []struct {
		k    int64
		want []string
	}{
		{0, []string{"a"}},
		{1, []string{"a"}},
		{2, []string{"a", "b"}},
		{3, []string{"a", "b", "c", "d"}},
		{4, []string{"a", "b", "c", "d", "e"}},
		{9, []string{"a", "b", "c", "d", "e"}},
	} {
		c.crashed, c.k = true, tt.k
		if got := c.Acked(); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("k=%d: Acked = %q, want %q", tt.k, got, tt.want)
		}
	}
	// With no crash, Acked is every key whatever k holds: k=0 sits below
	// every mark but a's, as after a scope with no candidate under a host
	// whose earlier scopes left marks above 0.
	for _, k := range []int64{0, 9} {
		c.crashed, c.k = false, k
		if got := c.Acked(); !reflect.DeepEqual(got, []string{"a", "b", "c", "d", "e"}) {
			t.Errorf("no crash, k=%d: Acked = %q, want all 5", k, got)
		}
	}
	if got := (&Crash{}).Acked(); got == nil || len(got) != 0 {
		t.Errorf("no acks: Acked = %#v, want an empty non-nil slice", got)
	}
}

// fakeHost is a crash_arm and crash_end for crashRecover: arm returns armE,
// end returns endK; both record their calls.
type fakeHost struct {
	armE  uint32
	endK  int64
	armed []string // arm's dir per call
	ends  int      // end's calls
}

func (h *fakeHost) arm(dir string) uint32 { h.armed = append(h.armed, dir); return h.armE }
func (h *fakeHost) end() int64            { h.ends++; return h.endK }

// TestCrashRecoverHostErrors drives crashRecover with each answer the host
// can give (host/crashscope.go crashArm, crashEnd): a refused scope fails
// the test before write runs and never ends a scope; a failed graft
// (crashErr(e) = -e-2) fails it after write, naming errno e, and skips
// recover; -1 is no crash (logged); -2 is a seeded run whose scope counted
// no disk operation (logged, with its cause, and nothingWritten for recover:
// RunKV fails it as vacuous); 0 is no crash under a plan (silent); k >= 1
// is a crash after candidate k. The scope is ended exactly once on every
// path that armed it, including a write that fails the test.
func TestCrashRecoverHostErrors(t *testing.T) {
	type outcome struct {
		wrote, recovered, crashed bool
		k                         int64
		fatal, log                string // a substring of the one Fatalf / Logf line; "" = none
		ends                      int
		nothing                   bool // recover saw nothingWritten()
	}
	tests := []struct {
		name      string
		armE      uint32
		endK      int64
		failWrite bool
		want      outcome
	}{
		{"arm EACCES", errnoACCES, -1, false, outcome{fatal: "refused a crash scope on %s: the directory is not below the node's TMPDIR (EACCES)"}},
		{"arm EBUSY", errnoBUSY, -1, false, outcome{fatal: "on %s: another CrashRecover is running (EBUSY): calls do not overlap, so parallel subtests cannot each call it"}},
		{"arm ENOTSUP", errnoNOTSUP, -1, false, outcome{fatal: "on %s: the node's disk has disk picks (a disk-pick event in the plan): a pick names a disk operation by number, and a crash scope would move that number (ENOTSUP)"}},
		{"arm EINVAL", 28, -1, false, outcome{fatal: "refused a crash scope on %s: errno 28"}},
		{"arm errno 1", 1, 3, false, outcome{fatal: "refused a crash scope on %s: errno 1"}},
		{"graft errno 1 (k=-3)", 0, -3, false, outcome{wrote: true, fatal: "with the crashed image: errno 1", ends: 1}},
		{"graft errno 44 (k=-46)", 0, -46, false, outcome{wrote: true, fatal: "with the crashed image: errno 44", ends: 1}},
		{"no crash (k=-1)", 0, -1, false, outcome{wrote: true, recovered: true, log: "no crash was injected (not under mangosim exec, the crash mode is off, or write changed nothing on the disk); recover runs on %s as write left it", ends: 1}},
		{"seeded, no disk operation (k=-2)", 0, -2, false, outcome{wrote: true, recovered: true, log: "no crash was injected (the run crashes at a seeded disk operation, but this scope counted none: write changed nothing on the disk); recover runs on %s as write left it", ends: 1, nothing: true}},
		{"no crash under plan (k=0)", 0, 0, false, outcome{wrote: true, recovered: true, crashed: false, k: 0, ends: 1}},
		{"crash after candidate 1", 0, 1, false, outcome{wrote: true, recovered: true, crashed: true, k: 1, ends: 1}},
		{"crash after candidate 3", 0, 3, false, outcome{wrote: true, recovered: true, crashed: true, k: 3, ends: 1}},
		{"write fails, the scope still ends once", 0, 3, true, outcome{wrote: true, fatal: "store broke", ends: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &fakeHost{armE: tt.armE, endK: tt.endK}
			r := &recorder{dir: t.TempDir()}
			var got outcome
			var dir string
			done := make(chan struct{})
			go func() {
				defer close(done)
				crashRecover(r, func(c *Crash) {
					got.wrote, dir = true, c.Dir
					if tt.failWrite {
						r.Fatalf("store broke")
					}
				}, func(c *Crash) {
					got.recovered = true
					got.crashed, got.k = c.Crashed(), c.k
					got.nothing = c.nothingWritten()
				}, h.arm, h.end)
			}()
			<-done
			got.ends = h.ends
			want := tt.want
			if len(h.armed) != 1 || (dir != "" && h.armed[0] != dir) {
				t.Errorf("arm calls = %q, want one, on write's Dir %q", h.armed, dir)
			}
			if len(h.armed) == 1 {
				want.fatal = strings.ReplaceAll(want.fatal, "%s", h.armed[0])
				want.log = strings.ReplaceAll(want.log, "%s", h.armed[0])
			}
			for _, x := range []struct {
				what  string
				lines []string
				want  string
			}{{"Fatalf", r.fatal, want.fatal}, {"Logf", r.logs, want.log}} {
				switch {
				case x.want == "" && len(x.lines) != 0:
					t.Errorf("%s lines = %q, want none", x.what, x.lines)
				case x.want != "" && (len(x.lines) != 1 || !strings.HasSuffix(x.lines[0], x.want)):
					t.Errorf("%s lines = %q, want one ending in %q", x.what, x.lines, x.want)
				}
			}
			got.fatal, got.log = want.fatal, want.log
			if got != want {
				t.Errorf("outcome = %+v, want %+v", got, want)
			}
		})
	}
}

// TestCrashAckConcurrent: Ack from several goroutines loses no key.
func TestCrashAckConcurrent(t *testing.T) {
	c := &Crash{}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 50 {
				c.Ack(fmt.Sprintf("%d-%d", g, i))
			}
		}()
	}
	wg.Wait()
	got := c.Acked()
	slices.Sort(got)
	if len(slices.Compact(got)) != 400 {
		t.Errorf("distinct acked keys = %d, want 400", len(got))
	}
}

// TestArmErr: crash_arm's refusals name the cause; an unknown errno is
// printed as a number.
func TestArmErr(t *testing.T) {
	for e, want := range map[uint32]string{errnoBUSY: "EBUSY", errnoACCES: "EACCES", errnoNOTSUP: "ENOTSUP", 44: "errno 44"} {
		if got := armErr(e); !strings.Contains(got, want) {
			t.Errorf("armErr(%d) = %q, want it to contain %q", e, got, want)
		}
	}
}

// TestArmErrENOTSUPNamesDiskPick: ENOTSUP means this node's disk has
// picks (host/crashscope.go crashArm), and the message names that knob
// as docs/exec.md "Crash and recover" does, a disk-pick event in the
// plan. It must not blame the fault profile: no profile sets a pick.
func TestArmErrENOTSUPNamesDiskPick(t *testing.T) {
	got := armErr(errnoNOTSUP)
	for _, want := range []string{"disk picks", "a disk-pick event in the plan", "(ENOTSUP)"} {
		if !strings.Contains(got, want) {
			t.Errorf("armErr(%d) = %q, want it to contain %q", errnoNOTSUP, got, want)
		}
	}
	if strings.Contains(got, "fault profile") {
		t.Errorf("armErr(%d) = %q: no fault profile sets a pick, so the message must not blame it", errnoNOTSUP, got)
	}
}

// TestEventOnlyGuestImportsNoCrash builds four wasip1 guests and reads
// their host imports: a //go:wasmimport is in the module only when its
// function is reachable, so a guest that uses mangosim.Event, or links
// crashtest without calling CrashRecover or Ack, imports none of the crash
// calls (and so starts under hosts older than the crash scope), while one
// that calls both imports the crash scope's three and one that runs RunKV
// imports the kit's four, crash_faulted with them (the positive controls).
func TestEventOnlyGuestImportsNoCrash(t *testing.T) {
	if testing.Short() {
		t.Skip("builds four wasip1 guests")
	}
	gobin, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		guest string
		want  []string
	}{
		{"eventonly", nil},
		{"linked", nil},
		{"calls", []string{"crash_arm", "crash_end", "crash_mark"}},
		{"runkv", []string{"crash_arm", "crash_end", "crash_faulted", "crash_mark"}},
	} {
		t.Run(tt.guest, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "g.wasm")
			cmd := exec.Command(gobin, "build", "-o", out, "./testdata/"+tt.guest)
			cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("building %s: %v\n%s", tt.guest, err, b)
			}
			wasm, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
			defer rt.Close(ctx)
			cm, err := rt.CompileModule(ctx, wasm)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, f := range cm.ImportedFunctions() {
				if mod, name, _ := f.Import(); mod == "mangosim" && strings.HasPrefix(name, "crash_") {
					got = append(got, name)
				}
			}
			slices.Sort(got)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("%s imports %q from mangosim, want %q", tt.guest, got, tt.want)
			}
		})
	}
}
