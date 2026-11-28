package check

// Real traces for the Marker.Move fail-stop (seed 1134); helpers are in
// real_test.go.

import (
	"slices"
	"strings"
	"testing"
)

// Seed 1134 (n0.1): a directory fsync EIO during the Open replay's flush, and
// pebble's deliberate fail-stop at Marker.Move 2 ms later. The panic is
// excused as a fail-stop even though Open had not finished; before that it was
// reported as open-teardown-panic.
func TestRealMarkerMovePanicIsFailStop(t *testing.T) {
	base := load(t, "marker-move-eio-seed1134.txt.gz")
	r := Check(base, Config{Servers: 1})
	if !r.OK() || r.Stats.FailStops != 1 || hasClass(r, "open-teardown-panic") {
		t.Fatalf("want the Marker.Move panic counted as one excused fail-stop and the run clean: %s %v", r.Summary(), r.Violations)
	}
}

// Probes on the same record: each edit breaks one link of the excuse and the
// n0.1 exit must be judged again (harness checklist item 10). A mutant that
// drops one link of the excuse passes the positive test above but fails here.
func TestRealMarkerMoveNotExcused(t *testing.T) {
	base := load(t, "marker-move-eio-seed1134.txt.gz")
	const (
		fault  = "n0.1  disk: EIO fsync ino=2"
		panicL = "n0.1  | panic: sync /data: input/output error"
		frame  = "n0.1  | github.com/cockroachdb/pebble/v2/vfs/atomicfs.(*Marker).Move("
		site   = "vfs/atomicfs/marker.go:231 +0x40"
	)
	for _, s := range []string{fault, panicL, frame, site} {
		if !strings.Contains(string(base), s) {
			t.Fatalf("fixture lacks %q", s)
		}
	}
	for name, f := range map[string]func(string) []string{
		"no injected fault": func(l string) []string {
			if strings.Contains(l, fault) {
				return nil
			}
			return []string{l}
		},
		"fault 11 ms before": func(l string) []string {
			if strings.Contains(l, fault) {
				return []string{"3.166703163" + l[len(at(l)):]}
			}
			return []string{l}
		},
		"fault after the panic": func(l string) []string {
			if strings.Contains(l, fault) {
				return []string{"3.178703163" + l[len(at(l)):]}
			}
			return []string{l}
		},
		"fault is not an fsync": func(l string) []string {
			if strings.Contains(l, fault) {
				return []string{at(l) + " n0.1  disk: EIO write ino=2 off=0"}
			}
			return []string{l}
		},
		"ENOSPC fault, EIO panic": func(l string) []string {
			if strings.Contains(l, fault) {
				return []string{at(l) + " n0.1  disk: ENOSPC fsync ino=2"}
			}
			return []string{l}
		},
		"panic text is not an errno": func(l string) []string {
			if strings.Contains(l, panicL) {
				return []string{at(l) + " n0.1  | panic: sync /data: something else"}
			}
			return []string{l}
		},
		"another frame raised it": func(l string) []string {
			if strings.Contains(l, frame) {
				return []string{at(l) + " n0.1  | github.com/cockroachdb/pebble/v2.(*Batch).apply(0xf787e0)"}
			}
			return []string{l}
		},
		"another line of marker.go": func(l string) []string {
			if strings.Contains(l, site) {
				return []string{strings.Replace(l, "marker.go:231", "marker.go:300", 1)}
			}
			return []string{l}
		},
		"fault in another incarnation": func(l string) []string {
			if strings.Contains(l, fault) {
				return []string{at(l) + " n0.0  disk: EIO fsync ino=2"}
			}
			return []string{l}
		},
		// The links below are the place and the exit code (harness checklist
		// item 10). The stack edits reach markerCause's in.sawPanic branch.
		"fault on the client node only": func(l string) []string {
			if strings.Contains(l, fault) {
				return []string{at(l) + " n1.0  disk: EIO fsync ino=2"}
			}
			return []string{l}
		},
		"exit 1": func(l string) []string { return exitCode(l, "1") },
		"exit 1, explicit panic frame": func(l string) []string {
			var out []string
			for _, m := range exitCode(l, "1") {
				out = append(out, explicitPanic(m)...)
			}
			return out
		},
		// Marker.Move runs above the panic( frame (a deferred call) and the
		// panic was called by another function.
		"marker above a panic( frame called by another function": func(l string) []string {
			if strings.Contains(l, site) {
				return append([]string{l}, stackLines(l, otherCaller...)...)
			}
			return []string{l}
		},
		// The panicking goroutine's own frames are the raising ones; Marker.Move
		// frames in another goroutine's block name nothing.
		"marker frames in another goroutine": func(l string) []string {
			if strings.Contains(l, "goroutine 13 [running]:") {
				return append([]string{l}, stackLines(l, append(slices.Clone(otherCaller), "", "goroutine 14 [select]:")...)...)
			}
			return []string{l}
		},
		"marker frames in another goroutine, panic frame elided": func(l string) []string {
			if strings.Contains(l, "goroutine 13 [running]:") {
				return append([]string{l}, stackLines(l, append(slices.Clone(otherCaller[2:]), "", "goroutine 14 [select]:")...)...)
			}
			return []string{l}
		},
	} {
		r := Check(mutate(base, f), Config{Servers: 1})
		if r.OK() || r.Stats.FailStops != 0 {
			t.Errorf("%s: want the exit judged, not excused: %s %v", name, r.Summary(), r.Violations)
		}
	}
}

// otherCaller is a panic( frame called by a function that is not Marker.Move:
// the form a deferred-call or re-raised stack takes.
var otherCaller = []string{
	"panic({0xb3e260, 0xc60840})",
	"\truntime/panic.go:785 +0x132",
	"github.com/cockroachdb/pebble/v2.(*Batch).apply(0xf787e0)",
	"\tgithub.com/cockroachdb/pebble/v2@v2.1.7/batch.go:1 +0x1",
}

// stackLines are dump lines of n0.1 with the given bodies, at the time of line l.
func stackLines(l string, bodies ...string) []string {
	var out []string
	for _, b := range bodies {
		out = append(out, at(l)+" n0.1  | "+b)
	}
	return out
}

// explicitPanic puts the panic( frame that Marker.Move called above the
// Marker.Move frames: the fixture's stack with the panic frame not elided.
func explicitPanic(l string) []string {
	if strings.Contains(l, "goroutine 13 [running]:") {
		return append([]string{l}, stackLines(l, otherCaller[:2]...)...)
	}
	return []string{l}
}

// exitCode gives n0.1 the exit code code in place of 2.
func exitCode(l, code string) []string {
	if strings.HasSuffix(l, "n0.1  exit 2") {
		return []string{at(l) + " n0.1  exit " + code}
	}
	return []string{l}
}

// The same panic with the panic( frame in the dump, called by Marker.Move, is
// the fail-stop too (the in.sawPanic branch of markerCause). The negatives
// above that add a panic( frame differ from it only in who called it.
func TestRealMarkerMoveExplicitPanicFrameIsFailStop(t *testing.T) {
	tr := mutate(load(t, "marker-move-eio-seed1134.txt.gz"), explicitPanic)
	if !strings.Contains(string(tr), "n0.1  | panic({") {
		t.Fatal("the edit did not add the panic( frame")
	}
	r := Check(tr, Config{Servers: 1})
	if !r.OK() || r.Stats.FailStops != 1 || hasClass(r, "open-teardown-panic") {
		t.Fatalf("want one excused fail-stop and a clean run: %s %v", r.Summary(), r.Violations)
	}
}
