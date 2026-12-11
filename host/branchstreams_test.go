package host

// docs/concepts.md promises that at a branch point every random stream is
// re-seeded. applyBranch (snapshot.go) does it by hand, one Seed call per
// stream, so nothing stops the next new stream from silently keeping the base
// run's draws in every fork. TestBranchReseedsEveryStream pins the promise:
// every stream of the registry (every fixed-stream const of streams.go, plus
// every computed family, the funcs in streamFuncs) must be seeded in
// applyBranch or listed in branchExempt below with the file:line that
// justifies the exemption and the token that line must still carry, and
// every Seed call must pass applyBranch's own seed parameter as the seed.
// The scan reuses the parsing helpers of streams_test.go (registryConsts,
// streamParams, streamFuncs) and parses snapshot.go the same untype-checked
// way TestStreamLiterals parses the package.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// branchExemptEntry is one branchExempt value.
type branchExemptEntry struct {
	reason string // the justification, "file.go:line: ..." naming a file of this package's directory
	want   string // a token the cited line must contain, so a moved justification fails
}

// branchExempt names the streams applyBranch does not re-seed, each with the
// file:line in this package that justifies it: the stream is drawn only
// before the run starts, or its knob refuses to combine with a branch. An
// entry for a stream applyBranch starts seeding is stale and fails; so does
// an entry that is not a stream, one whose cited file or line does not
// exist, and one whose cited line lost the token the entry names.
var branchExempt = map[string]branchExemptEntry{
	"swarmStream":       {"swarm.go:194: SwarmDraw is a pure function run once at config time; its PCG is local to it, never a Sim stream", "func SwarmDraw"},
	"swarmSchedStream":  {"swarm.go:245: the sched-knob draw sits inside the same config-time SwarmDraw", "swarmSchedStream"},
	"livenessStream":    {"liveness.go:117: checkLiveness refuses the liveness phase with a branch, and the core is drawn once at resolve time", "does not combine with a branch re-seed"},
	"pctcpStream":       {"netsched.go:68: checkNetSched refuses Config.NetSched with a branch re-seed", "cfg.Branch != nil"},
	"crashPickStream":   {"snapshot.go:233: a branch starts from a snapshot, which crashSnapshotErr refuses once a crash scope opened (the only time the stream exists)", "crashSnapshotErr"},
	"crashImageStream":  {"snapshot.go:233: a branch starts from a snapshot, which crashSnapshotErr refuses once a crash scope opened (the only time the stream exists)", "crashSnapshotErr"},
	"crashImageAt":      {"snapshot.go:233: a branch starts from a snapshot, which crashSnapshotErr refuses once a crash scope opened (the only time an image stream exists)", "crashSnapshotErr"},
	"netProbeStream":    {"arm.go:182: armInit refuses Config.Arm with a branch re-seed, and the prober coin draws only under Config.Arm", "Config.Arm does not support a branch re-seed"},
	"netHalfOpenStream": {"arm.go:182: armInit refuses Config.Arm with a branch re-seed, and the half-open coin draws only under Config.Arm", "Config.Arm does not support a branch re-seed"},
	"clockPhaseStream":  {"clockphase.go:71: the phase is drawn once at init from a PCG local to drawClockPhase, never a Sim stream; a branch keeps the run's realtime base (TestClockPhaseSurvivesSnapshot)", "func drawClockPhase"},
}

// branchSeedErrors checks applyBranch's re-seeds against the registry. consts
// is registryConsts's parse of streams.go; snapSrc nil reads snapshot.go,
// otherwise it is its contents (the self-test feeds mutated copies); exempt
// is branchExempt or a mutated copy. The scan does not follow helpers
// applyBranch calls: a Seed moved into one is not seen and fails closed.
func branchSeedErrors(consts map[string]uint64, snapSrc any, exempt map[string]branchExemptEntry) []string {
	// Every stream the registry declares: each fixed-stream const, and each
	// computed family by the name of its func (a Seed naming the func covers
	// the family).
	streams := map[string]bool{}
	for name := range consts {
		if !streamParams[name] {
			streams[name] = true
		}
	}
	for fn := range streamFuncs {
		streams[fn] = true
	}
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, "snapshot.go", snapSrc, 0)
	if err != nil {
		return []string{fmt.Sprintf("parsing snapshot.go: %v", err)}
	}
	var body *ast.BlockStmt
	var seedParam string
	for _, d := range af.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == "applyBranch" {
			body = fd.Body
			seedParam = seedParamName(fd)
			break
		}
	}
	if body == nil {
		return []string{"snapshot.go declares no func applyBranch: the check is vacuous"}
	}
	if seedParam == "" {
		return []string{"applyBranch declares no single uint64 seed parameter: the check is vacuous"}
	}
	var errs []string
	seeded := map[string]bool{}
	sites := 0
	// applyBranch re-seeds only through .Seed calls (the newRand and NewPCG
	// calls elsewhere are construction time), so unlike TestStreamLiterals
	// only 2-argument Seed calls count here.
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 {
			return true
		}
		sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Seed" {
			return true
		}
		sites++
		if id, ok := ast.Unparen(call.Args[0]).(*ast.Ident); !ok || id.Name != seedParam {
			errs = append(errs, fmt.Sprintf("%s: .Seed's first argument is %s, not applyBranch's %s parameter", fset.Position(call.Args[0].Pos()), types.ExprString(call.Args[0]), seedParam))
		}
		switch arg := ast.Unparen(call.Args[1]).(type) {
		case *ast.Ident:
			seeded[arg.Name] = true
		case *ast.CallExpr:
			fn, ok := arg.Fun.(*ast.Ident)
			if !ok || !streamFuncs[fn.Name] {
				errs = append(errs, fmt.Sprintf("%s: applyBranch seeds from %s, not a func the registry declares", fset.Position(arg.Pos()), types.ExprString(arg.Fun)))
			} else {
				seeded[fn.Name] = true
			}
		default:
			errs = append(errs, fmt.Sprintf("%s: applyBranch's stream argument %s is not a streams.go const or func call", fset.Position(call.Args[1].Pos()), types.ExprString(call.Args[1])))
		}
		return true
	})
	if sites == 0 {
		return append(errs, "the scan found no 2-argument Seed calls in applyBranch: the check is vacuous")
	}
	for _, name := range slices.Sorted(maps.Keys(streams)) {
		if seeded[name] {
			continue
		}
		if _, ok := exempt[name]; ok {
			continue
		}
		errs = append(errs, fmt.Sprintf("stream %s is not re-seeded in applyBranch (snapshot.go): seed it there, or add it to branchExempt with a reason", name))
	}
	for _, name := range slices.Sorted(maps.Keys(exempt)) {
		e := exempt[name]
		if !streams[name] {
			errs = append(errs, fmt.Sprintf("branchExempt entry %s is not a stream in streams.go: name a fixed-stream const or a streamFuncs func", name))
		}
		if seeded[name] {
			errs = append(errs, fmt.Sprintf("branchExempt entry %s is stale: applyBranch seeds it; remove the entry", name))
		}
		if !reasonNamesHostLine(e.reason, e.want) {
			errs = append(errs, fmt.Sprintf("branchExempt entry %s: reason %q does not point at an existing line of this package naming %q", name, e.reason, e.want))
		}
	}
	return errs
}

// seedParamName returns the name of fd's only uint64 parameter (the seed
// applyBranch re-seeds with), or "" when there is not exactly one, so the
// seed-argument check reads the name from the decl and never guesses it.
func seedParamName(fd *ast.FuncDecl) string {
	name, n := "", 0
	if fd.Type.Params != nil {
		for _, f := range fd.Type.Params.List {
			if types.ExprString(f.Type) != "uint64" {
				continue
			}
			for _, id := range f.Names {
				name, n = id.Name, n+1
			}
		}
	}
	if n != 1 {
		return ""
	}
	return name
}

// reasonNamesHostLine reports whether reason starts "file.go:line: " with a
// .go file of this package's directory, a line that exists in that file, and
// a non-empty want that line contains, so a moved, renamed, deleted or
// re-worded justification fails until it is re-pointed.
func reasonNamesHostLine(reason, want string) bool {
	file, rest, ok := strings.Cut(reason, ":")
	if !ok || !strings.HasSuffix(file, ".go") || strings.Contains(file, "/") {
		return false
	}
	line, tail, ok := strings.Cut(rest, ":")
	if !ok || !strings.HasPrefix(tail, " ") {
		return false
	}
	n, err := strconv.Atoi(line)
	if err != nil || n <= 0 {
		return false
	}
	if want == "" {
		return false
	}
	src, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	lines := strings.Split(string(src), "\n")
	if n > len(lines) {
		return false
	}
	return strings.Contains(lines[n-1], want)
}

// TestBranchReseedsEveryStream is the docs/concepts.md promise, checked: at a
// branch point every registered stream is re-seeded, or exempted on purpose.
func TestBranchReseedsEveryStream(t *testing.T) {
	for _, e := range branchSeedErrors(registryConsts(t), nil, branchExempt) {
		t.Error(e)
	}
}

// TestBranchReseedSeedsEachRng is the same promise from the running side, for
// the four rngs the hand-built yieldTestSim Sim wires (sched, net, schedChaos
// and yield; it has no disks, no nodes and a nil clock rng) and the six coin
// rngs this test adds to it: after
// applyBranch each of them draws the first value of rand.NewPCG(seed, its own
// stream). The node and child-process rngs are checked the same way by
// TestApplyBranchChildStream (snapshot_bughunt_test.go), and the clock rng by
// TestClockChargeStream (clockcharge_test.go); the disk family has no
// behavioural fixture. The syntactic check above only sees names, so it
// cannot catch a stream handed to another rng's PCG.
func TestBranchReseedSeedsEachRng(t *testing.T) {
	used, _ := yieldTestSim(7, 30)
	used.netDropRng, used.netLossRng, used.netResetRng = used.newRand(7, netDropStream), used.newRand(7, netLossStream), used.newRand(7, netResetStream)
	used.udpLossRng, used.udpReorderRng, used.udpDupRng = used.newRand(7, udpLossStream), used.newRand(7, udpReorderStream), used.newRand(7, udpDupStream)
	used.cfg.Branch = &Branch{Seed: 11}
	used.applyBranch(11)
	for name, p := range map[string]struct {
		r      *rand.Rand
		stream uint64
	}{
		"sched":      {used.schedRng, schedStream},
		"net":        {used.netRng, netStream},
		"schedChaos": {used.schedChaosRng, schedChaosStream},
		"yield":      {used.yieldRng, yieldStream},
		"netDrop":    {used.netDropRng, netDropStream},
		"netLoss":    {used.netLossRng, netLossStream},
		"netReset":   {used.netResetRng, netResetStream},
		"udpLoss":    {used.udpLossRng, udpLossStream},
		"udpReorder": {used.udpReorderRng, udpReorderStream},
		"udpDup":     {used.udpDupRng, udpDupStream},
	} {
		if used.pcg[p.r] == nil {
			t.Errorf("%s rng has no pcg", name)
			continue
		}
		if got, w := used.pcg[p.r].Uint64(), rand.New(rand.NewPCG(11, p.stream)).Uint64(); got != w {
			t.Errorf("%s rng draws %#x after applyBranch(11), want stream (11, %d)'s %#x", name, got, p.stream, w)
		}
	}
}

// TestBranchReseedReasonNamesLine checks the exemption-trust helper directly,
// no sim: a valid cite passes; a missing file, line 0, a line past EOF, a
// line that lost its token, an empty token, a non-numeric line, a missing
// space after the line number, a file part that contains a slash and a cite
// of a non-.go file all fail. The last two rows cite a line that exists and
// carries its token, so the slash rule (and only it) rejects one and the .go
// suffix rule (and only it) the other; the glued-colon row carries its token
// too, so only the missing space rejects it.
func TestBranchReseedReasonNamesLine(t *testing.T) {
	for _, c := range []struct {
		reason, want string
		ok           bool
	}{
		{"swarm.go:245: the sched-knob draw", "swarmSchedStream", true},
		{"nosuch.go:1: x", "x", false},
		{"swarm.go:0: x", "x", false},
		{"swarm.go:99999: x", "x", false},
		{"swarm.go:194: SwarmDraw", "swarmSchedStream", false},
		{"swarm.go:245: the sched-knob draw", "", false},
		{"swarm.go:x: y", "y", false},
		{"swarm.go:194: func SwarmDraw", "func SwarmDraw", true},
		{"swarm.go:194:func SwarmDraw", "func SwarmDraw", false},
		{"./swarm.go:194: func SwarmDraw", "func SwarmDraw", false},
		{"SPEC.md:3: Status: pilot spec", "Status: pilot spec", false},
	} {
		if got := reasonNamesHostLine(c.reason, c.want); got != c.ok {
			t.Errorf("reasonNamesHostLine(%q, %q) = %v, want %v", c.reason, c.want, got, c.ok)
		}
	}
	// The SPEC.md row is rejected by the .go rule only while SPEC.md:3 holds
	// its token; if the file moves on, the row would pass for another reason.
	spec, err := os.ReadFile("SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(string(spec), "\n"); len(lines) < 3 || !strings.Contains(lines[2], "Status: pilot spec") {
		t.Error("SPEC.md:3 no longer holds \"Status: pilot spec\": move the .go-suffix row to a line that does")
	}
}

// TestBranchReseedSeedParamName checks the seed-name helper directly, no sim:
// a decl with exactly one uint64 parameter names the seed; a decl with none
// or with several fails closed as "" (an empty name makes branchSeedErrors
// call the whole check vacuous), so the last of several never silently wins.
func TestBranchReseedSeedParamName(t *testing.T) {
	for _, c := range []struct {
		name, src, want string
	}{
		{"one uint64 parameter", "package host\nfunc applyBranch(seed uint64) {}", "seed"},
		{"no uint64 parameter", "package host\nfunc applyBranch(cfg Config) {}", ""},
		{"two uint64 parameters", "package host\nfunc applyBranch(base, extra uint64, cfg Config) {}", ""},
	} {
		af, err := parser.ParseFile(token.NewFileSet(), "a.go", c.src, 0)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		fd, ok := af.Decls[0].(*ast.FuncDecl)
		if !ok {
			t.Fatalf("%s: first decl is not a func", c.name)
		}
		if got := seedParamName(fd); got != c.want {
			t.Errorf("%s: seedParamName = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestBranchReseedCheckCatchesMutations feeds branchSeedErrors mutated
// sources and requires each to fail, so the check is not vacuous: a deleted
// seed line (fixed stream), a deleted computed family, a new stream, a stale
// exempt entry, an exempt computed family, an exempt name that is not a
// stream, a reason without a file:line, a constant seed argument, a seed
// drawn from a conversion, and a scan that matches nothing. It also checks
// that the exemption reasons themselves fail when their cited file or line
// is gone, each broken cite planted on the first, a middle and the last
// entry of the sorted exempt walk, and that a renamed seed parameter still
// passes.
func TestBranchReseedCheckCatchesMutations(t *testing.T) {
	src, err := os.ReadFile("snapshot.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	consts := registryConsts(t)
	zz := maps.Clone(consts)
	zz["zzStream"] = 11
	stale := maps.Clone(branchExempt)
	stale["netStream"] = branchExemptEntry{"snapshot.go:63: stale", "netStream"}
	staleFunc := maps.Clone(branchExempt)
	staleFunc["nodeStream"] = branchExemptEntry{"snapshot.go:82: stale", "nodeStream"}
	notStream := maps.Clone(branchExempt)
	notStream["forkRng"] = branchExemptEntry{"snapshot.go:1: stale", "package host"}
	badReason := maps.Clone(branchExempt)
	badReason["livenessStream"] = branchExemptEntry{"checked by hand", ""}
	for _, c := range []struct {
		name   string
		src    any
		consts map[string]uint64
		exempt map[string]branchExemptEntry
		want   string // a substring one of the errors must contain
	}{
		{"seed line deleted", strings.ReplaceAll(text, "yieldStream", "netStream"), consts, branchExempt, "yieldStream is not re-seeded"},
		{"disk family deleted", strings.ReplaceAll(text, "diskStream(i)", "nodeStream(i, i)"), consts, branchExempt, "diskStream is not re-seeded"},
		{"new stream", nil, zz, branchExempt, "zzStream is not re-seeded"},
		{"stale exempt entry", nil, consts, stale, "netStream is stale"},
		{"stale exempt family", nil, consts, staleFunc, "nodeStream is stale"},
		{"exempt name is not a stream", nil, consts, notStream, "forkRng is not a stream"},
		{"reason without file:line", nil, consts, badReason, "does not point at an existing line"},
		{"constant seed argument", strings.ReplaceAll(text, "Seed(seed, diskStream(i))", "Seed(1, diskStream(i))"), consts, branchExempt, "not applyBranch's seed parameter"},
		{"seed from a conversion", strings.ReplaceAll(text, "Seed(seed, yieldStream)", "Seed(seed, uint64(yieldStream))"), consts, branchExempt, "not a func the registry declares"},
		{"vacuous scan", "package host\n\nfunc applyBranch(seed uint64) {}\n", consts, branchExempt, "vacuous"},
	} {
		t.Run(c.name, func(t *testing.T) {
			errs := branchSeedErrors(c.consts, c.src, c.exempt)
			if len(errs) == 0 {
				t.Fatal("the check passed on the mutant")
			}
			if !strings.Contains(strings.Join(errs, "; "), c.want) {
				t.Errorf("errors %q, want one containing %q", errs, c.want)
			}
		})
	}
	// A reason whose cite is broken in each direction fails: the file is
	// missing, the line is 0, past EOF, glued to its colon, or not a number.
	// Each broken cite is planted on every branchExempt entry in turn, the
	// others left pristine, and the error must name the planted entry: a walk
	// that skips any entry, at any index, leaves that entry's plant without
	// its error. A new exempt stream is covered without a new row.
	for _, name := range slices.Sorted(maps.Keys(branchExempt)) {
		for _, e := range []branchExemptEntry{
			{"nosuch.go:1: x", "x"},
			{"swarm.go:0: x", "x"},
			{"swarm.go:99999: x", "x"},
			{"swarm.go:194:func SwarmDraw", "func SwarmDraw"},
			{"swarm.go:x: y", "y"},
		} {
			bad := maps.Clone(branchExempt)
			bad[name] = e
			want := "branchExempt entry " + name + ": reason"
			found := false
			for _, err := range branchSeedErrors(consts, nil, bad) {
				if strings.HasPrefix(err, want) && strings.Contains(err, "does not point at an existing line") {
					found = true
				}
			}
			if !found {
				t.Errorf("entry %s, reason %+v: no error naming the entry's broken cite", name, e)
			}
		}
	}
	// The seed-argument check reads the parameter's name from the decl, so
	// renaming it on both sides passes.
	t.Run("seed parameter renamed", func(t *testing.T) {
		renamed := strings.ReplaceAll(text, "applyBranch(seed uint64)", "applyBranch(branchSeed uint64)")
		renamed = strings.ReplaceAll(renamed, "Seed(seed,", "Seed(branchSeed,")
		if errs := branchSeedErrors(consts, renamed, branchExempt); len(errs) > 0 {
			t.Fatalf("errors %q, want none: the check must read the parameter's name, not assume it", errs)
		}
	})
}
