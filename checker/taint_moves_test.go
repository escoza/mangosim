package checker

import (
	"os"
	"strings"
	"sync"
	"testing"
)

// Move edits: moving a line between roles never fabricates a violation.

// hRole is the op id and role of client line l: "inv", or "done" for a
// completion (ok, fail, info); ok is false for any other line.
func hRole(l string) (id, role string, ok bool) {
	bar := strings.Index(l, " | ")
	if bar < 0 {
		return "", "", false
	}
	f := strings.Fields(l[bar+3:])
	if len(f) < 3 || f[0] != "H" {
		return "", "", false
	}
	switch f[1] {
	case "inv":
		return f[2], "inv", true
	case "ok", "fail", "info":
		return f[2], "done", true
	}
	return "", "", false
}

// moveEdit is one client line moved onto another op's id.
type moveEdit struct {
	name  string   // the edit, for the error text
	j     int      // the other op's line of the same role, in the unedited trace
	lines []string // the edited trace
}

// moveTargets are the lines j of ls whose op id differs from line i's and
// whose role is line i's: the targets of moveEdits.
func moveTargets(ls []string, i int) []int {
	id, role, _ := hRole(ls[i])
	var out []int
	for j, l := range ls {
		if y, r, ok := hRole(l); ok && r == role && y != id {
			out = append(out, j)
		}
	}
	return out
}

// moveEdits are the move edits of client line i of ls onto each target j
// (moveTargets) that pick keeps (n: j's rank among the targets): line i
// removed, and re-emitted with j's op id and j's time immediately before j
// (it takes j's slot and j is refused: review 1030 P1) and immediately
// after j (it is refused itself).
func moveEdits(ls []string, i int, pick func(n int) bool) []moveEdit {
	f := strings.Fields(ls[i][strings.Index(ls[i], " | ")+3:])
	var out []moveEdit
	for n, j := range moveTargets(ls, i) {
		if !pick(n) {
			continue
		}
		y, _, _ := hRole(ls[j])
		g := append([]string(nil), f...)
		g[2] = y
		moved := ls[j][:strings.Index(ls[j], " | ")] + " | " + strings.Join(g, " ")
		for _, pos := range []struct {
			name string // where the moved line goes
			at   int    // its index in ls, before line i is removed
		}{{"before", j}, {"after", j + 1}} {
			ed := make([]string, 0, len(ls))
			for k := 0; k <= len(ls); k++ {
				if k == pos.at {
					ed = append(ed, moved)
				}
				if k < len(ls) && k != i {
					ed = append(ed, ls[k])
				}
			}
			out = append(out, moveEdit{name: pos.name + " " + strings.TrimSpace(ls[j]), j: j, lines: ed})
		}
	}
	return out
}

// runMoves checks the move edits of every stride-th client line of base
// (stride 0: every line), on every target (all) or on one rotating target
// per line: a moved line may add no violation beyond those of the base
// and of deleting line i or line j (no conflictRe allowance: every
// violation a move can change is a join of a client op). It returns the
// number of edits run. Each worker's lines are fixed, so the run does not
// depend on -shuffle or -count.
func runMoves(t *testing.T, name string, base []string, stride int, all bool) int {
	before := check(t, base...)
	if len(before.Unreadable) != 0 {
		t.Fatalf("%s: the base refuses lines: %q", name, before.Unreadable)
	}
	allowed := viols(before)
	var mu sync.Mutex
	dels := map[int]map[string]bool{}
	del := func(k int) map[string]bool {
		mu.Lock()
		v, ok := dels[k]
		mu.Unlock()
		if !ok {
			v = viols(check(t, append(append([]string(nil), base[:k]...), base[k+1:]...)...))
			mu.Lock()
			dels[k] = v
			mu.Unlock()
		}
		return v
	}
	var hl []int
	for i, l := range base {
		if _, _, ok := hRole(l); ok {
			hl = append(hl, i)
		}
	}
	if stride < 1 {
		stride = 1
	}
	var wg sync.WaitGroup
	var edits int
	work := make(chan int)
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range work {
				i := hl[n]
				nt := len(moveTargets(base, i))
				pick := func(k int) bool { return all || k == (n/stride)%max(nt, 1) }
				for _, e := range moveEdits(base, i, pick) {
					r := check(t, e.lines...)
					mu.Lock()
					edits++
					mu.Unlock()
					if !refuses(r, e.lines) {
						t.Errorf("%s: line %q moved %s: no line refused (%q)", name, base[i], e.name, r.Unreadable)
					}
					di, dj := del(i), del(e.j)
					for v := range viols(r) {
						if !allowed[v] && !di[v] && !dj[v] {
							t.Errorf("%s: line %q moved %s: adds violation %q", name, base[i], e.name, v)
						}
					}
				}
			}
		}()
	}
	for n := range hl {
		if n%stride == 0 {
			work <- n
		}
	}
	close(work)
	wg.Wait()
	return edits
}

// TestMoveEditsNeverFabricate (review 1030 BLOCKING 1): moving one client
// line onto another op's id, before or after that op's line of the same
// role, adds no violation beyond deleting either line. Every pair on the
// client bases (joinBase, shapeBase, clientAbsenceBase); on the corpus
// traces every 16th client line with one rotating target, every line with
// CHECKER_TAINT_FULL=1.
func TestMoveEditsNeverFabricate(t *testing.T) {
	bases := map[string][]string{"joinBase": joinBase()}
	for _, b := range syntheticBases() {
		bases[b.name] = b.lines
	}
	// The server absence bases have one op: nothing to move onto.
	for _, name := range []string{"joinBase", "shapeBase", "clientAbsenceBase"} {
		if n := runMoves(t, name, bases[name], 1, true); n == 0 {
			t.Errorf("%s: no move edit ran", name)
		}
	}
	stride := 16
	if os.Getenv("CHECKER_TAINT_FULL") != "" {
		stride = 1
	}
	for _, name := range []string{"etcdraft-s80479", "etcdraft-s26973", "etcdraft-s83807", "etcdraft-s36690"} {
		if n := runMoves(t, name, strings.Split(string(realTrace(t, name)), "\n"), stride, false); n == 0 {
			t.Errorf("%s: no move edit ran", name)
		}
	}
}
