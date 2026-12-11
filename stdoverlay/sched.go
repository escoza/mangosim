package stdoverlay

import (
	"bytes"
	"fmt"
)

// Sched makes the order in which a guest's runnable goroutines run a
// function of the sim's seed. On wasm
// Go's run queue is strict FIFO (haveSysmon is false, so runqput never uses
// runnext and runqget always pops the head), so without the set the seed
// never reorders goroutines inside one node.
//
//   - runtime/proc.go: Fix inserts the snippet _overlay/sched/runtime/proc.go
//     into runqget, before the line that reads the head of the local run
//     queue. When more than one G is runnable, the snippet swaps the one
//     mangosimSchedPick chooses to the head; runqget's CAS then consumes it as
//     before. The snippet is the embedded source; the file is upstream's.
//   - runtime/mangosim_sched_wasip1.go (added): mangosimSched = true and
//     mangosimSchedPick, which draws from its own wyrand state (not cheaprand,
//     so no other guest draw shifts), seeded through mangosim.sched_seed on the
//     first pick and refreshed every 4096 picks.
//   - runtime/mangosim_sched_other.go (added): mangosimSched = false off wasip1,
//     where the hook would race with work stealing.
//
// runqget's text is the same in every pinned version (go1.24.4, go1.25.0,
// go1.26.10, go1.27.0 = go1.27.3): one P on wasm, no stealer, runnext
// unused. A new pin needs that re-read, not just the hash.
//
// mangosim.sched_seed is the import nothing else calls, so it identifies the
// set; mangosim.sched_span is the second, added with pct:<d>/<h>.
var Sched = Set{
	Name: "sched",
	Desc: schedDesc,
	Files: []File{
		{Rel: "runtime/proc.go", Pins: []Pin{
			pin("9cff4fca76c6778741947fbcf362530a5259b050cc7643838d6feeaa77df905a", "go1.24.4"),
			pin("6080c3885b996c1bf10c215e8e84633e13be1c00466d42a12dc182c024318de4", "go1.25.0"),
			pin("b0ea864c1dd251cd9146644863ae9126ca57761dff05862dc80ab0799925fec6", "go1.26.10"),
			pin("40d15ce858cf058cff92606001a29ee1689db88c121a2f0c283163a0d64a7375", "go1.27.0", "go1.27.3"),
		}},
		{Rel: "runtime/mangosim_sched_wasip1.go"}, // added
		{Rel: "runtime/mangosim_sched_other.go"},  // added
	},
	Imports: []string{"mangosim.sched_seed", "mangosim.sched_span"},
	Detect:  []string{"mangosim.sched_seed"},
	Fix:     fixSched,
}

const schedDesc = "sched set"

// schedFunc and schedAnchor locate the insertion point: the line of
// runqget that reads the head G of the local run queue.
const (
	schedFunc   = "\nfunc runqget(pp *p) "
	schedAnchor = "\t\tgp := pp.runq[h%uint32(len(pp.runq))].ptr()"
)

// fixSched returns upstream runtime/proc.go with src (the hook snippet)
// inserted before the anchor line inside runqget. It fails closed: no
// runqget, more than one, no end to it, or not exactly one anchor line in
// its body is an error, never a guess.
func fixSched(rel string, upstream, src []byte) ([]byte, error) {
	if rel != "runtime/proc.go" {
		return src, nil
	}
	fail := func(format string, a ...any) error {
		return fmt.Errorf("stdoverlay: %s: %s; build without the %s", rel, fmt.Sprintf(format, a...), schedDesc)
	}
	if n := bytes.Count(upstream, []byte(schedFunc)); n != 1 {
		return nil, fail("%d definitions of runqget(pp *p), want 1", n)
	}
	start := bytes.Index(upstream, []byte(schedFunc)) + 1
	end := bytes.Index(upstream[start:], []byte("\n}\n"))
	if end < 0 {
		return nil, fail("runqget has no end")
	}
	// Whole lines of the body, so that two adjacent anchor lines count as two.
	at, n := -1, 0
	for off := start; off <= start+end; {
		line := upstream[off : off+bytes.IndexByte(upstream[off:], '\n')+1]
		if string(line) == schedAnchor+"\n" {
			at, n = off, n+1
		}
		off += len(line)
	}
	if n != 1 {
		return nil, fail("%d lines %q in runqget, want 1", n, schedAnchor)
	}
	if len(src) == 0 || src[len(src)-1] != '\n' {
		return nil, fail("hook snippet does not end in a newline")
	}
	out := make([]byte, 0, len(upstream)+len(src))
	out = append(out, upstream[:at]...)
	out = append(out, src...)
	return append(out, upstream[at:]...), nil
}
