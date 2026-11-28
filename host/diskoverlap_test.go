package host

import (
	"math/rand/v2"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// stepField is the value of field name ("t", "w", ...) in a STEP result.
func stepField(res, name string) string {
	for _, f := range strings.Fields(res) {
		if v, ok := strings.CutPrefix(f, name+"="); ok {
			return v
		}
	}
	return ""
}

// A state stays on while any window of its kind is open on the node: an
// inner window of the same kind ending does not clear it, and a window with
// Dur 0 (until the run ends) is never closed by another. The repro of the
// review of PR 95: fs-readonly at 150 ms (Dur 0) plus fs-readonly at 350 ms
// for 100 ms cleared at 450 ms and later ops returned ok.
// Steps run at 100 ms, 200 ms, ...: step i at (i+1)*100 ms. The probe is
// the STEP field that carries the state's errno: the growing truncate (t)
// for read-only and shutdown; a full disk no longer fails it (grounding
// D9: it allocates no block), so the full state shows in the create (c).
func TestDiskStateNestedWindows(t *testing.T) {
	wasm := diskStateGuest(t)
	for _, tc := range []struct {
		kind, errno, probe string
	}{
		{FFSReadonly, "EROFS", "t"}, {FDiskFull, "ENOSPC", "c"}, {FFSShutdown, "EIO", "t"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			p := onePlan(FaultEvent{At: ms(150), Kind: tc.kind, Nodes: []int{0}}, // until the end
				FaultEvent{At: ms(350), Kind: tc.kind, Nodes: []int{0}, Dur: ms(100)})
			r, err := Run(wasm, diskStateCfg(disk.Mode{}, p))
			if err != nil {
				t.Fatal(err)
			}
			st := steps(t, r.Trace, "0")
			for i := 0; i <= 13; i++ {
				want := tc.errno
				if i == 0 { // 100 ms: before the window
					want = "ok"
				}
				if got := stepField(st[i], tc.probe); got != want {
					t.Fatalf("step %d: %s=%s, want %s\n%s", i, tc.probe, got, want, r.Trace)
				}
			}
			if strings.Contains(string(r.Trace), "cleared") {
				t.Fatalf("the until-the-end window was cleared:\n%s", r.Trace)
			}
		})
	}
	// An inner window nested in a finite one: the state ends with the outer.
	t.Run("finite", func(t *testing.T) {
		p := onePlan(FaultEvent{At: ms(150), Kind: FFSReadonly, Nodes: []int{0}, Dur: ms(600)}, // [150,750)
			FaultEvent{At: ms(350), Kind: FFSReadonly, Nodes: []int{0}, Dur: ms(100)})
		r, err := Run(wasm, diskStateCfg(disk.Mode{}, p))
		if err != nil {
			t.Fatal(err)
		}
		st := steps(t, r.Trace, "0")
		for i := 0; i <= 13; i++ {
			want := "ok"
			if i >= 1 && i <= 6 { // 200 ms .. 700 ms
				want = "EROFS"
			}
			if got := stepField(st[i], "t"); got != want {
				t.Fatalf("step %d: t=%s, want %s\n%s", i, got, want, r.Trace)
			}
		}
		var clears []string
		for _, l := range strings.Split(string(r.Trace), "\n") {
			if strings.Contains(l, "FS READ-ONLY cleared") {
				clears = append(clears, l)
			}
		}
		if len(clears) != 1 || !strings.Contains(clears[0], "0.750000000") {
			t.Fatalf("want one clear, at 750ms: %q", clears)
		}
	})
	// A window of another kind does not keep the state on.
	t.Run("other kind", func(t *testing.T) {
		p := onePlan(FaultEvent{At: ms(150), Kind: FFSReadonly, Nodes: []int{0}, Dur: ms(200)}, // [150,350)
			FaultEvent{At: ms(250), Kind: FDiskFull, Nodes: []int{0}})
		r, err := Run(wasm, diskStateCfg(disk.Mode{}, p))
		if err != nil {
			t.Fatal(err)
		}
		st := steps(t, r.Trace, "0")
		if got := stepField(st[1], "w"); got != "EROFS" {
			t.Fatalf("step 1: w=%s\n%s", got, r.Trace)
		}
		if got := stepField(st[3], "w"); got != "ok" { // 400 ms: read-only over; the disk is full but an overwrite works
			t.Fatalf("step 3: w=%s\n%s", got, r.Trace)
		}
		if got := stepField(st[3], "t"); got != "ok" { // the growing truncate works too: it allocates no block (D9)
			t.Fatalf("step 3: t=%s\n%s", got, r.Trace)
		}
		if got := stepField(st[3], "c"); got != "ENOSPC" { // a create does need space, so the full state still shows
			t.Fatalf("step 3: c=%s\n%s", got, r.Trace)
		}
	})
}

// Random overlapping windows of one kind on the node: at each step the
// state is on exactly when some window covers the step's time (Dur 0
// covers to the end of the run). Windows start and end at odd multiples of
// 5 ms and the steps run at multiples of 100 ms, so no window edge ties a
// step. The probe per kind is as in TestDiskStateNestedWindows: the
// truncate for read-only and shutdown, the create for a full disk (the
// truncate allocates no block, grounding D9).
func TestDiskStateRandomOverlap(t *testing.T) {
	wasm := diskStateGuest(t)
	kinds := []struct {
		kind, errno, probe string
	}{{FFSReadonly, "EROFS", "t"}, {FDiskFull, "ENOSPC", "c"}, {FFSShutdown, "EIO", "t"}}
	rng := rand.New(rand.NewPCG(8, 95))
	for it := 0; it < 12; it++ {
		k := kinds[rng.IntN(len(kinds))]
		n := 2 + rng.IntN(4)
		type win struct{ at, end int } // end 0: until the run ends
		var ws []win
		var evs []FaultEvent
		for j := 0; j < n; j++ {
			at := 10 + 10*rng.IntN(130) + 5
			dur := 0
			if rng.IntN(4) > 0 {
				dur = 10 * (1 + rng.IntN(60))
			}
			w := win{at: at}
			if dur > 0 {
				w.end = at + dur
			}
			ws = append(ws, w)
			evs = append(evs, FaultEvent{At: ms(at), Kind: k.kind, Nodes: []int{0}, Dur: ms(dur)})
		}
		r, err := Run(wasm, diskStateCfg(disk.Mode{}, onePlan(evs...)))
		if err != nil {
			t.Fatal(err)
		}
		st := steps(t, r.Trace, "0")
		for i := 0; i <= 13; i++ {
			at := (i + 1) * 100
			on := false
			for _, w := range ws {
				if w.at <= at && (w.end == 0 || at < w.end) {
					on = true
				}
			}
			want := "ok"
			if on {
				want = k.errno
			}
			if got := stepField(st[i], k.probe); got != want {
				t.Fatalf("iteration %d (%s, windows %+v): step %d at %d ms: %s=%s, want %s\n%s", it, k.kind, ws, i, at, k.probe, got, want, r.Trace)
			}
		}
	}
}

// A power loss remounts the filesystem, which clears read-only and
// shutdown: a Dur-0 window it ended is not counted open afterwards, so a
// later window of the kind clears the state at its own end.
func TestDiskStateWindowAfterPowerLoss(t *testing.T) {
	wasm := diskStateGuest(t)
	p := onePlan(FaultEvent{At: ms(150), Kind: FFSReadonly, Nodes: []int{0}}, // until the end, ended by the power loss
		FaultEvent{At: ms(250), Kind: FPowerLoss, Nodes: []int{0}, Dur: ms(30)},
		FaultEvent{At: ms(450), Kind: FFSReadonly, Nodes: []int{0}, Dur: ms(200)}) // [450,650)
	r, err := Run(wasm, diskStateCfg(disk.Mode{}, p))
	if err != nil {
		t.Fatal(err)
	}
	st := steps(t, r.Trace, "1") // incarnation 1 boots at 280 ms; steps at 380, 480, ...
	for i := 0; i <= 8; i++ {
		want := "ok"
		if i >= 1 && i <= 2 { // 480 ms, 580 ms
			want = "EROFS"
		}
		if got := stepField(st[i], "t"); got != want {
			t.Fatalf("step %d: t=%s, want %s\n%s", i, got, want, r.Trace)
		}
	}
}

// A bad range with no Path goes to the largest file at fire time; the trace
// names the file (start and end lines), so a shrunk plan can pin it.
func TestBadRangeRandomFileTraced(t *testing.T) {
	wasm := diskStateGuest(t)
	p := onePlan(FaultEvent{At: ms(150), Kind: FBadRange, Nodes: []int{0}, Dur: ms(200)})
	r, err := Run(wasm, diskStateCfg(disk.Mode{}, p))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(FaultLines(r.Trace), "\n")
	for _, w := range []string{"BAD RANGE ino=2 path=data [0,end) until 350ms", "BAD RANGE ino=2 path=data [0,end) cleared"} {
		if !strings.Contains(got, w) {
			t.Fatalf("fault lines lack %q:\n%s", w, got)
		}
	}
}
