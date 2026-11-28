package host

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

// The disk-call latency knobs per host wrapper, through a real guest
// (testdata/calllat): which wrapper waits on which knob, one draw per call
// (R11), and a kill or a power loss inside a read, write or metadata wait.

var (
	clOnce sync.Once
	clWasm []byte
)

func calllatWasm(t *testing.T) []byte {
	t.Helper()
	clOnce.Do(func() { clWasm = buildWasm(t, "./testdata/calllat") })
	if clWasm == nil {
		t.Fatal("testdata/calllat did not build")
	}
	return clWasm
}

// clKnob names the Mode knob each of the guest's calls waits on, "" for
// none: the host's wrapper list (host/fs.go). The guest's call names are
// its "OP <call>" lines; every one is listed, so a call that appears or
// vanishes fails clWaits.
var clKnob = map[string]string{
	"mkdir": "op", "rmdir": "", "open": "op", "write": "write", "pwrite": "write", "seek": "",
	"read": "read", "pread": "read", "fstat": "", "stat": "op", "truncate": "op", "fsync": "",
	"rename": "op", "unlink": "op", "opendir": "op", "readdir": "op", "close": "", "closedir": "",
}

// clLat is each knob's mean latency in these tests: a wait is in [10, 30) ms.
const clLat = 20 * time.Millisecond

// clReps is the guest's rounds of every call.
const clReps = 12

// clMode is a Mode with one knob ("read", "write", "op") at clLat.
func clMode(knob string) disk.Mode {
	switch knob {
	case "read":
		return disk.Mode{ReadLat: clLat}
	case "write":
		return disk.Mode{WriteLat: clLat}
	case "op":
		return disk.Mode{OpLat: clLat}
	}
	return disk.Mode{}
}

// clRun runs the calllat guest on one node with mode m and kills, with a
// 30 s wall deadline.
func clRun(t *testing.T, m disk.Mode, kills []Kill) *Result {
	t.Helper()
	return clRunArgs(t, m, kills, []string{"-reps", strconv.Itoa(clReps)})
}

// clRunArgs is clRun with the guest's arguments.
func clRunArgs(t *testing.T, m disk.Mode, kills []Kill, args []string) *Result {
	t.Helper()
	calllatWasm(t) // build before the deadline starts (a once-only build)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  1,
			StopAt: 20 * time.Second,
			Net:    DefaultNet(),
			Disk:   m,
			Kills:  kills,
			Args:   func(int) []string { return args },
		},
		Harness: Harness{
			Ctx: ctx,
		},
	}
	r, err := Run(calllatWasm(t), c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// clOp is one "OP <call> <ns>" line of n0.0: when the call returned and
// how long it took.
type clOp struct {
	at, took time.Duration
}

// clWaits reads every "OP" line of who, by call, and fails on an ERR line
// or a call clKnob does not list.
func clWaits(t *testing.T, tr []byte, who string) map[string][]clOp {
	t.Helper()
	out := map[string][]clOp{}
	for _, l := range kfLines(tr) {
		if l.who != who {
			continue
		}
		if strings.HasPrefix(l.msg, "| ERR ") {
			t.Fatalf("guest error %q\n%s", l.msg, tr)
		}
		f := strings.Fields(l.msg)
		if len(f) != 4 || f[1] != "OP" {
			continue
		}
		if _, ok := clKnob[f[2]]; !ok {
			t.Fatalf("call %q is not in clKnob", f[2])
		}
		ns, err := strconv.ParseInt(f[3], 10, 64)
		if err != nil {
			t.Fatalf("bad OP line %q", l.msg)
		}
		out[f[2]] = append(out[f[2]], clOp{l.at, time.Duration(ns)})
	}
	return out
}

// TestCallLatWaitsPerWrapper: a property over the host's wrapper list. With
// one knob on, every call the knob covers waits once per call, a wait in
// [lat/2, 3lat/2) with at least one of its clReps waits under lat (two
// draws per call would sum to at least lat every time), and every other
// call, rmdir, fstat, seek, fsync and close among them, takes no
// virtual time. With all knobs off no call waits. A wrapper that loses its
// draw, draws another knob's latency, or gains a draw fails here.
func TestCallLatWaitsPerWrapper(t *testing.T) {
	for _, knob := range []string{"", "read", "write", "op"} {
		t.Run("knob="+knob, func(t *testing.T) {
			r := clRun(t, clMode(knob), nil)
			if len(kfFind(kfLines(r.Trace), "n0.0", "| DONE")) != 1 {
				t.Fatalf("no DONE\n%s", r.Trace)
			}
			got := clWaits(t, r.Trace, "n0.0")
			for call, k := range clKnob {
				ops := got[call]
				if len(ops) != clReps {
					t.Fatalf("%s: %d OP lines, want %d", call, len(ops), clReps)
				}
				short := false
				for _, o := range ops {
					switch {
					case knob == "" || k != knob:
						if o.took != 0 {
							t.Errorf("%s took %v with only %q on, want 0 (no draw)", call, o.took, knob)
						}
					case o.took < clLat/2 || o.took >= clLat*3/2:
						t.Errorf("%s took %v, want one wait in [%v, %v)", call, o.took, clLat/2, clLat*3/2)
					}
					short = short || o.took < clLat
				}
				if knob != "" && k == knob && !short {
					t.Errorf("%s: every wait >= %v, as two draws per call give", call, clLat)
				}
			}
		})
	}
}

// clWait is the first wait of call in a fault-free run under m: its start
// and end.
func clWait(t *testing.T, m disk.Mode, call string) (from, to time.Duration) {
	t.Helper()
	ops := clWaits(t, clRun(t, m, nil).Trace, "n0.0")[call]
	if len(ops) == 0 || ops[0].took == 0 {
		t.Fatalf("%s: no wait under %+v", call, m)
	}
	return ops[0].at - ops[0].took, ops[0].at
}

// TestKillInCallWait: the state matrix's kill and power-loss cells of the
// read, write and metadata waits (and an fsync wait with OpLat on beside
// it). A plain kill in the wait is traced deferred at its instant with the
// wait's spelling and the process dies at the wait's end, the call never
// returning; a second kill in the same wait adds a deferred line and not a
// second death; a restart due inside the wait spawns at the death; a power
// loss ends the process at once with no deferred line and no death line.
func TestKillInCallWait(t *testing.T) {
	both := disk.Mode{OpLat: clLat, FsyncLat: clLat}
	for _, c := range []struct {
		name string
		m    disk.Mode
		call string
		def  string // the deferred spelling
		die  string // the death spelling
	}{
		{"read", clMode("read"), "read", "KILL (deferred: disk op)", "KILL (after disk op)"},
		{"pread", clMode("read"), "pread", "KILL (deferred: disk op)", "KILL (after disk op)"},
		{"write", clMode("write"), "write", "KILL (deferred: disk op)", "KILL (after disk op)"},
		{"open", clMode("op"), "open", "KILL (deferred: disk op)", "KILL (after disk op)"},
		{"truncate+fsynclat", both, "truncate", "KILL (deferred: disk op)", "KILL (after disk op)"},
		{"fsync+oplat", both, "fsync", "KILL (deferred: fsync in progress)", "KILL (after fsync)"},
		{"rename-after-fsync", both, "rename", "KILL (deferred: disk op)", "KILL (after disk op)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			from, to := clWait(t, c.m, c.call)
			mid := from + (to-from)/2
			others := []string{"KILL", "KILL (deferred: fsync in progress)", "KILL (after fsync)", "KILL (deferred: disk op)", "KILL (after disk op)"}
			noCall := func(t *testing.T, tr []byte, who string) {
				t.Helper()
				if n := len(clWaits(t, tr, who)[c.call]); n != 0 {
					t.Fatalf("%s: %d OP %s lines, want 0: the call never returns\n%s", who, n, c.call, tr)
				}
			}
			t.Run("kill", func(t *testing.T) {
				r := clRun(t, c.m, []Kill{{Node: 0, At: mid}})
				ls := kfLines(r.Trace)
				if d := kfOne(t, ls, r.Trace, "n0.0", c.def); d.at != mid {
					t.Fatalf("deferred at %v, want %v", d.at, mid)
				}
				if d := kfOne(t, ls, r.Trace, "n0.0", c.die); d.at != to {
					t.Fatalf("death at %v, want the wait's end %v", d.at, to)
				}
				for _, msg := range others {
					if msg != c.def && msg != c.die && len(kfFind(ls, "n0.0", msg)) != 0 {
						t.Fatalf("a %q line\n%s", msg, r.Trace)
					}
				}
				kfOne(t, ls, r.Trace, "n0.0", "exit 137")
				noCall(t, r.Trace, "n0.0")
			})
			t.Run("two-kills", func(t *testing.T) {
				r := clRun(t, c.m, []Kill{{Node: 0, At: from + (to-from)/4}, {Node: 0, At: from + 3*(to-from)/4}})
				ls := kfLines(r.Trace)
				if n := len(kfFind(ls, "n0.0", c.def)); n != 2 {
					t.Fatalf("%d deferred lines, want 2\n%s", n, r.Trace)
				}
				if d := kfOne(t, ls, r.Trace, "n0.0", c.die); d.at != to {
					t.Fatalf("death at %v, want %v", d.at, to)
				}
				noCall(t, r.Trace, "n0.0")
			})
			t.Run("restart-pending", func(t *testing.T) {
				r := clRun(t, c.m, []Kill{{Node: 0, At: mid, RestartAt: mid + time.Millisecond}})
				ls := kfLines(r.Trace)
				death := kfOne(t, ls, r.Trace, "n0.0", c.die).at
				if sp := kfOne(t, ls, r.Trace, "n0.1", "spawn"); sp.at != death || death != to {
					t.Fatalf("n0.1 spawn at %v, death %v, want both at the wait's end %v", sp.at, death, to)
				}
				noCall(t, r.Trace, "n0.0")
				kfOne(t, ls, r.Trace, "n0.1", "| DONE")
			})
			t.Run("power-loss", func(t *testing.T) {
				r := clRun(t, c.m, []Kill{{Node: 0, At: mid, PowerLoss: true}})
				ls := kfLines(r.Trace)
				if d := kfOne(t, ls, r.Trace, "n0.0", "KILL (power loss)"); d.at != mid {
					t.Fatalf("power loss at %v, want %v", d.at, mid)
				}
				for _, msg := range others {
					if len(kfFind(ls, "n0.0", msg)) != 0 {
						t.Fatalf("a %q line after a power loss\n%s", msg, r.Trace)
					}
				}
				noCall(t, r.Trace, "n0.0")
			})
		})
	}
}

// TestPowerLossWriteWaitRestartTwice: the state matrix's "restart, then a
// second power loss" cell through the host. A power loss inside a write
// wait, a restart, a second power loss after the restarted guest's own
// writes, a second restart: both crashes are traced,
// the second cuts n0.1 short, n0.2 runs to DONE, and the run is a pure function of its config
// (two runs give one trace). The mark's own outcome is
// disk.TestPowerLossInWriteWaitClearsMark's.
func TestPowerLossWriteWaitRestartTwice(t *testing.T) {
	from, to := clWait(t, clMode("write"), "write")
	mid := from + (to-from)/2
	second := mid + 100*time.Millisecond // inside n0.1's run of about 0.5 s
	kills := []Kill{{Node: 0, At: mid, PowerLoss: true, RestartAt: mid + time.Millisecond}, {Node: 0, At: second, PowerLoss: true, RestartAt: second + time.Millisecond}}
	r := clRun(t, clMode("write"), kills)
	ls := kfLines(r.Trace)
	var crashes []time.Duration
	for _, l := range ls {
		if strings.HasPrefix(l.msg, "disk crash:") {
			crashes = append(crashes, l.at)
		}
	}
	if !slices.Equal(crashes, []time.Duration{mid, second}) {
		t.Fatalf("disk crashes at %v, want %v and %v\n%s", crashes, mid, second, r.Trace)
	}
	if n := len(kfFind(ls, "n0.1", "| DONE")); n != 0 { // the second loss cuts n0.1 short
		t.Fatalf("n0.1 reached DONE %d times before the second power loss at %v\n%s", n, second, r.Trace)
	}
	kfOne(t, ls, r.Trace, "n0.2", "| DONE")
	if again := clRun(t, clMode("write"), kills); string(again.Trace) != string(r.Trace) {
		t.Fatalf("two runs of one config differ (%d vs %d bytes)", len(r.Trace), len(again.Trace))
	}
}

// TestPowerLossAfterCompletedWrite: the state matrix's "power loss after a
// completed write" cell through the host (fileWrite's WriteEnd). With ext4
// torn, WriteLat and ReadLat on, and a guest that writes 8 KiB (16 dirty
// sectors), a power loss inside pwrite's wait finds the file in flight and
// keeps some of its dirty sectors (the positive control: the test can see a
// tear), while a power loss inside the next read's wait, after write and
// pwrite returned, finds no file in flight and keeps none. A write mark left
// after its call returned would tear the file at the read's power loss too.
func TestPowerLossAfterCompletedWrite(t *testing.T) {
	m := disk.Mode{FS: disk.FSExt4, Torn: true, ReadLat: clLat, WriteLat: clLat}
	args := []string{"-reps", "1", "-size", "8192"}
	ops := clWaits(t, clRunArgs(t, m, nil, args).Trace, "n0.0")
	crash := func(call string) (kept, dirty int) {
		t.Helper()
		if len(ops[call]) == 0 || ops[call][0].took == 0 {
			t.Fatalf("%s: no wait under %+v", call, m)
		}
		at := ops[call][0].at - ops[call][0].took/2 // inside the wait
		r := clRunArgs(t, m, []Kill{{Node: 0, At: at, PowerLoss: true}}, args)
		var lines []string
		for _, l := range kfLines(r.Trace) {
			if strings.HasPrefix(l.msg, "disk crash:") {
				lines = append(lines, l.msg)
			}
		}
		if len(lines) != 1 {
			t.Fatalf("%s: %d disk crash lines, want 1\n%s", call, len(lines), r.Trace)
		}
		if _, err := fmt.Sscanf(lines[0], "disk crash: sectors kept %d/%d", &kept, &dirty); err != nil {
			t.Fatalf("%s: crash line %q: %v", call, lines[0], err)
		}
		return kept, dirty
	}
	if kept, dirty := crash("pwrite"); dirty < 16 || kept == 0 {
		t.Fatalf("power loss in the pwrite wait: kept %d of %d dirty sectors, want some of at least 16", kept, dirty)
	}
	if kept, dirty := crash("read"); dirty < 16 || kept != 0 {
		t.Fatalf("power loss in the read wait after a completed write: kept %d of %d dirty sectors, want none of at least 16", kept, dirty)
	}
}
