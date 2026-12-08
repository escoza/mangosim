package check

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
)

// --- synthetic traces: one pass and one fail per rule ---

// tline is one synthetic trace line at a virtual time.
type tline struct {
	at   time.Duration
	text string
}

// tb builds a synthetic trace (node ids 0..n-1, client nn): every server
// spawns, prints CONFIG, joins, and lists all of them at 1 s and at 59 s; the
// run stops at 60 s. Rules are driven by the lines a test adds.
type tb struct {
	lines []tline
	n     int // servers
}

const cfgLine = "CONFIG n=3 probe_interval=1s probe_timeout=500ms suspicion_mult=4 suspicion_max_mult=6 indirect=3 push_pull=30s reconnect=2s leaver=-1 leave_at=8s bug=0"

// tbN is tb for n servers; newTB is the 3-server shape.
func tbN(n int) *tb {
	b := &tb{n: n}
	cfg := strings.Replace(cfgLine, "n=3", fmt.Sprintf("n=%d", n), 1)
	all := make([]string, n)
	for i := range all {
		all[i] = fmt.Sprintf("node%d", i)
	}
	every := strings.Join(all, ",")
	for id := 0; id <= b.n; id++ {
		b.host(0, fmt.Sprintf("n%d.0", id), "spawn")
	}
	b.host(0, fmt.Sprintf("n%d.0", n), "| CLIENT idle")
	for id := 0; id < b.n; id++ {
		w := fmt.Sprintf("n%d.0", id)
		b.host(0, w, "| "+cfg)
		b.host(100*time.Millisecond, w, "| JOIN peers=2 ok=2 err=-")
		b.host(time.Second, w, "| MEMBERS "+every)
		b.host(59*time.Second, w, "| MEMBERS "+every)
	}
	return b
}

func newTB() *tb { return tbN(3) }

func (b *tb) host(at time.Duration, who, text string) *tb {
	b.lines = append(b.lines, tline{at, fmt.Sprintf("%s  %s", who, text)})
	return b
}

func (b *tb) sim(text string) *tb { return b.host(0, "sim ", text) }

// drop removes the lines whose text contains s.
func (b *tb) drop(s string) *tb {
	var keep []tline
	for _, l := range b.lines {
		if !strings.Contains(l.text, s) {
			keep = append(keep, l)
		}
	}
	b.lines = keep
	return b
}

// dropAt removes every line of process who at exactly at (a server that is
// gone at the end prints nothing then).
func (b *tb) dropAt(at time.Duration, who string) *tb {
	var keep []tline
	for _, l := range b.lines {
		if l.at == at && strings.HasPrefix(l.text, who+"  ") {
			continue
		}
		keep = append(keep, l)
	}
	b.lines = keep
	return b
}

// listAt rewrites the MEMBERS line of process who at exactly at to list
// nodes.
func (b *tb) listAt(at time.Duration, who string, nodes ...int) *tb {
	ls := make([]string, len(nodes))
	for i, n := range nodes {
		ls[i] = fmt.Sprintf("node%d", n)
	}
	b.dropAt(at, who)
	return b.host(at, who, "| MEMBERS "+strings.Join(ls, ","))
}

// joinsAt adds an "EVENT join" line of process who at exactly at for each of
// nodes: what a decider born at or before at logs for the live peers its JOIN
// push-pull merges as StateAlive (state.go:995-1035, memberlist.go:465;
// guest/main.go:202). Callers pass no process's own node.
func (b *tb) joinsAt(at time.Duration, who string, nodes ...int) *tb {
	for _, n := range nodes {
		b.host(at, who, fmt.Sprintf("| EVENT join node%d", n))
	}
	return b
}

// bytesEnd is bytes with the run's final exit lines at end instead of 60 s,
// so a test can place the end of the run where its window needs it.
func (b *tb) bytesEnd(end time.Duration) []byte {
	ls := append([]tline(nil), b.lines...)
	for id := 0; id <= b.n; id++ {
		ls = append(ls, tline{end, fmt.Sprintf("n%d.%d  exit 137", id, b.lastInc(id))})
	}
	sort.SliceStable(ls, func(i, j int) bool { return ls[i].at < ls[j].at })
	var w bytes.Buffer
	for _, l := range ls {
		fmt.Fprintf(&w, "%d.%09d %s\n", l.at/time.Second, l.at%time.Second, l.text)
	}
	return w.Bytes()
}

func (b *tb) bytes() []byte { return b.bytesEnd(60 * time.Second) }

func (b *tb) lastInc(id int) int {
	inc := 0
	for _, l := range b.lines {
		var n, i int
		if _, err := fmt.Sscanf(l.text, "n%d.%d  spawn", &n, &i); err == nil && n == id {
			inc = max(inc, i)
		}
	}
	return inc
}

const marking = "| ML INFO Marking node2 as failed, suspect timeout reached (0 peer confirmations)"

// mark adds "n0 marks node2 failed at 20 s".
func (b *tb) mark() *tb { return b.host(20*time.Second, "n0.0", marking) }

func check(t *testing.T, b *tb) *Report {
	t.Helper()
	return Check(b.bytes(), Config{Servers: 3})
}

func wantClean(t *testing.T, r *Report) {
	t.Helper()
	if !r.OK() || len(r.Warnings) > 0 {
		t.Fatalf("want clean: %s\n%v\n%v", r.Summary(), r.Violations, r.Warnings)
	}
}

func wantClass(t *testing.T, r *Report, c string) {
	t.Helper()
	for _, v := range r.Violations {
		if v.Class() == c {
			return
		}
	}
	t.Fatalf("want a %q violation: %s\n%v", c, r.Summary(), r.Violations)
}

func TestSyntheticBaseClean(t *testing.T) {
	r := check(t, newTB())
	wantClean(t, r)
	if r.Stats.Ops() == 0 || r.Stats.Live != 3 || r.Stats.Settle != 33*time.Second {
		t.Fatalf("stats: %s", r.Summary())
	}
}

// Faults counts clock steps, not nodes with a clock step: two steps on one
// node and one on another are 3 (len(t.clocks), keyed by node, counted 2).
func TestFaultsCountClockSteps(t *testing.T) {
	b := newTB().
		sim("plan clock-step n0 at 10s mono+1s real+0s").
		sim("plan clock-step n0 at 12s mono+1s real+0s").
		sim("plan clock-step n1 at 14s mono+1s real+0s")
	r := check(t, b)
	wantClean(t, r)
	if r.Stats.Faults != 3 {
		t.Fatalf("faults %d, want the 3 clock steps: %s", r.Stats.Faults, r.Summary())
	}
	if !strings.Contains(r.Summary(), "faults=3") {
		t.Fatalf("summary hides the count: %s", r.Summary())
	}
}

func TestConvergence(t *testing.T) {
	// one server still lists a node nobody else does
	b := newTB().drop("n1.0  | MEMBERS").host(59*time.Second, "n1.0", "| MEMBERS node0,node1")
	wantClass(t, check(t, b), "convergence")
	// all agree, but on a set that includes a server that is down at the end
	b = newTB().sim("plan kill n2 at 15s restart 0s").host(15*time.Second, "n2.0", "exit 137")
	wantClass(t, check(t, b), "convergence")
	// the same with the down server gone from every list is clean
	b.drop("n0.0  | MEMBERS node0,node1,node2").drop("n1.0  | MEMBERS node0,node1,node2")
	b.host(59*time.Second, "n0.0", "| MEMBERS node0,node1").host(59*time.Second, "n1.0", "| MEMBERS node0,node1")
	wantClean(t, check(t, b))
	// a fault that heals too late for the settle window: inconclusive, not clean or bad
	r := check(t, newTB().sim("plan partition [2] 30s..40s"))
	if !r.OK() || len(r.Warnings) == 0 || !strings.Contains(r.Warnings[0], "settle window") {
		t.Fatalf("late heal: want inconclusive: %s %v", r.Summary(), r.Warnings)
	}
	// a disagreement before the settle window ends is not judged
	b = newTB().host(20*time.Second, "n1.0", "| MEMBERS node1")
	wantClean(t, check(t, b))
}

// A convergence window shorter than one MEMBERS period: a live server may
// simply have had no -every tick in it, so a silent server is inconclusive
// there, not a violation. A MEMBERS line the window does hold is evidence,
// so a wrong or disagreeing list in it is still judged. The window is end -
// After; the period is the guest's -every (check.DefaultEvery when the run
// did not set it).
func TestConvergenceShortWindow(t *testing.T) {
	// the last MEMBERS lines sit at 59 s; After at 59.87 s leaves a 0.13 s
	// window, shorter than the 500 ms period: inconclusive, no violation
	r := Check(newTB().bytes(), Config{Servers: 3, Settle: 59*time.Second + 870*time.Millisecond})
	if !r.Inconclusive() || !r.OK() {
		t.Fatalf("short window: want inconclusive: %s\n%v\n%v", r.Summary(), r.Violations, r.Warnings)
	}
	if w := r.Warnings[0]; !strings.Contains(w, "59.87s") || !strings.Contains(w, "1m0s") || !strings.Contains(w, "500ms") {
		t.Fatalf("warning does not name After, end and the period: %q", w)
	}
	// a negative Config.Every is malformed and falls back to the default
	r = Check(newTB().bytes(), Config{Servers: 3, Settle: 59*time.Second + 870*time.Millisecond, Every: -1})
	if !r.Inconclusive() || !strings.Contains(r.Warnings[0], "500ms") {
		t.Fatalf("negative Every: want the default period: %s %v", r.Summary(), r.Warnings)
	}
	// the same run 2 s later is judged, and a wrong list after After in a
	// full window is still a violation (a wrong list inside a short window
	// is pinned by the wrong-line tests below)
	b := newTB().host(61*time.Second, "n0.0", "| MEMBERS node0,node1,node2").host(61*time.Second, "n2.0", "| MEMBERS node0,node1,node2").
		host(61*time.Second, "n1.0", "| MEMBERS node1")
	wantClass(t, Check(b.bytesEnd(62*time.Second), Config{Servers: 3, Settle: 59*time.Second + 870*time.Millisecond}), "convergence")
	// a window over one period with one live server printing nothing in it
	// stays a violation: a silent process is a real finding
	b = newTB().host(61*time.Second, "n0.0", "| MEMBERS node0,node1,node2").host(61*time.Second, "n2.0", "| MEMBERS node0,node1,node2")
	r = Check(b.bytesEnd(62*time.Second), Config{Servers: 3, Settle: 59*time.Second + 870*time.Millisecond})
	if r.OK() || !strings.Contains(strings.Join(checker.Texts(r.Violations), "\n"), "replica n1 reported no state") {
		t.Fatalf("silent server in a full window: want a no-state violation: %s\n%v", r.Summary(), r.Violations)
	}
	// the boundary is pinned: a window of exactly one period is judged (and,
	// with no line in it, violates), one ns shorter is inconclusive
	wantClass(t, Check(newTB().bytes(), Config{Servers: 3, Settle: 59*time.Second + 500*time.Millisecond}), "convergence")
	if r = Check(newTB().bytes(), Config{Servers: 3, Settle: 59*time.Second + 500*time.Millisecond + time.Nanosecond}); !r.Inconclusive() {
		t.Fatalf("window one ns under one period: want inconclusive: %s %v", r.Summary(), r.Warnings)
	}
}

// A MEMBERS line inside a short window is evidence: at 59.9 s n0 and n2
// list the live set and n1 lists only itself, After 59.87 s (a 130 ms
// window) — the per-line lists check and the kit's disagree check both
// still judge it, so the run violates, it does not come back inconclusive.
func TestConvergenceShortWindowWrongLine(t *testing.T) {
	b := newTB().host(59900*time.Millisecond, "n0.0", "| MEMBERS node0,node1,node2").
		host(59900*time.Millisecond, "n1.0", "| MEMBERS node1").
		host(59900*time.Millisecond, "n2.0", "| MEMBERS node0,node1,node2")
	r := Check(b.bytes(), Config{Servers: 3, Settle: 59*time.Second + 870*time.Millisecond})
	vs := strings.Join(checker.Texts(r.Violations), "\n")
	if r.OK() || !strings.Contains(vs, `lists "node1"`) || !strings.Contains(vs, "replicas disagree") {
		t.Fatalf("short window, wrong line: want the lists and disagree violations: %s\n%v\n%v", r.Summary(), r.Violations, r.Warnings)
	}
}

// The same short window with the other two servers silent: their "no state"
// is dropped (no tick in a 130 ms window), but n1's wrong list is kept, so
// the run violates with one violation, not zero and not three.
func TestConvergenceShortWindowWrongLineOthersSilent(t *testing.T) {
	b := newTB().host(59900*time.Millisecond, "n1.0", "| MEMBERS node1")
	r := Check(b.bytes(), Config{Servers: 3, Settle: 59*time.Second + 870*time.Millisecond})
	vs := strings.Join(checker.Texts(r.Violations), "\n")
	if r.OK() || !strings.Contains(vs, `lists "node1"`) || strings.Contains(vs, "reported no state") || strings.Contains(vs, "replicas disagree") {
		t.Fatalf("short window, wrong line, others silent: want only the lists violation: %s\n%v\n%v", r.Summary(), r.Violations, r.Warnings)
	}
	if len(r.Warnings) == 0 || !strings.Contains(r.Warnings[0], "500ms") {
		t.Fatalf("the short window still names the period: %v", r.Warnings)
	}
}

// The short-window property over window lengths below, at and above one
// period (end fixed at 60 s, After = end - window): a wrong MEMBERS line
// after After is a convergence violation at every length, and a live server
// silent in the window is inconclusive only below one period — at or above
// it, "no state" is a finding.
func TestConvergenceShortWindowProperty(t *testing.T) {
	for _, c := range []struct {
		name   string
		window time.Duration // end - After; the period is DefaultEvery
	}{
		{"below one period", 130 * time.Millisecond},
		{"exactly one period", DefaultEvery},
		{"above one period", 700 * time.Millisecond},
	} {
		after := 60*time.Second - c.window
		// n1 lists only itself at 59.9 s, inside the window in every row
		b := newTB().host(59900*time.Millisecond, "n0.0", "| MEMBERS node0,node1,node2").
			host(59900*time.Millisecond, "n1.0", "| MEMBERS node1").
			host(59900*time.Millisecond, "n2.0", "| MEMBERS node0,node1,node2")
		r := Check(b.bytes(), Config{Servers: 3, Settle: after})
		if r.OK() || !strings.Contains(strings.Join(checker.Texts(r.Violations), "\n"), `lists "node1"`) {
			t.Fatalf("%s, wrong line: want a convergence violation: %s\n%v\n%v", c.name, r.Summary(), r.Violations, r.Warnings)
		}
		// the base trace's last MEMBERS lines sit at 59 s, before After, so
		// every live server is silent in the window
		r = Check(newTB().bytes(), Config{Servers: 3, Settle: after})
		if c.window < DefaultEvery {
			if !r.Inconclusive() || !r.OK() || !strings.Contains(r.Warnings[0], "500ms") {
				t.Fatalf("%s, silent: want inconclusive naming the period: %s\n%v\n%v", c.name, r.Summary(), r.Violations, r.Warnings)
			}
			continue
		}
		if r.OK() || !strings.Contains(strings.Join(checker.Texts(r.Violations), "\n"), "replica n1 reported no state") {
			t.Fatalf("%s, silent: want a no-state violation: %s\n%v", c.name, r.Summary(), r.Violations)
		}
	}
}

// durExpr evaluates the duration literals the guest's flag defaults use
// (N*time.Unit products and bare time.Unit constants).
func durExpr(s string) (time.Duration, error) {
	m := regexp.MustCompile(`^(\d+)\s*\*\s*time\.(Nanosecond|Microsecond|Millisecond|Second|Minute|Hour)$`).FindStringSubmatch(s)
	if m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return 0, err
		}
		return time.Duration(n) * durUnit(m[2]), nil
	}
	if m := regexp.MustCompile(`^time\.(Nanosecond|Microsecond|Millisecond|Second|Minute|Hour)$`).FindStringSubmatch(s); m != nil {
		return durUnit(m[1]), nil
	}
	return 0, fmt.Errorf("unsupported duration expression %q", s)
}

func durUnit(name string) time.Duration {
	switch name {
	case "Nanosecond":
		return time.Nanosecond
	case "Microsecond":
		return time.Microsecond
	case "Millisecond":
		return time.Millisecond
	case "Second":
		return time.Second
	case "Minute":
		return time.Minute
	}
	return time.Hour
}

// TestDefaultEveryPinned pins DefaultEvery to the guest's -every flag default,
// read from the guest's source (adapters/memberlist/guest, its own module):
// the two are one knob, mirrored because the guest is a main package the
// checker cannot import.
func TestDefaultEveryPinned(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "adapters", "memberlist", "guest", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`fs\.DurationVar\(&o\.every, "every", ([^,]+), "`).FindSubmatch(src)
	if m == nil {
		t.Fatal("guest/main.go: the -every flag default was not found")
	}
	got, err := durExpr(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	if got != DefaultEvery {
		t.Fatalf("guest -every default %v != check.DefaultEvery %v", got, DefaultEvery)
	}
}

// Fail closed: an unknown fault line is inconclusive, a run with no
// successful join or no CONFIG is vacuous, a crash or an ERR line is bad.
func TestFailClosed(t *testing.T) {
	r := check(t, newTB().sim("plan teleport n1 at 3s"))
	if !r.OK() || len(r.Warnings) == 0 || !strings.HasPrefix(r.Warnings[0], "unknown-fault") {
		t.Fatalf("unknown plan line: %s %v", r.Summary(), r.Warnings)
	}
	b := newTB().drop("JOIN").host(time.Second, "n0.0", "| JOIN peers=2 ok=0 err=dial refused")
	wantClass(t, check(t, b), "vacuous run")
	wantClass(t, check(t, newTB().drop("CONFIG")), "vacuous run")
	wantClass(t, Check(nil, Config{}), "vacuous run")
	wantClass(t, check(t, newTB().drop("n1.0  spawn")), "vacuous run")
	wantClass(t, check(t, newTB().host(5*time.Second, "n1.0", "exit 1")), "guest crash")
	wantClass(t, check(t, newTB().host(5*time.Second, "n1.0", "| ERR create: boom")), "guest error")
	// a CONFIG without the timing fields cannot size either window: inconclusive
	r = check(t, newTB().drop("probe_interval").host(0, "n0.0", "| CONFIG n=3 suspicion_mult=4"))
	if !r.OK() || len(r.Warnings) < 2 {
		t.Fatalf("CONFIG without timings: want inconclusive: %s %v", r.Summary(), r.Warnings)
	}
	// the blocked-slot term needs probe_timeout too: without it the settle
	// window cannot be sized (inconclusive), it is not guessed
	r = check(t, newTB().drop("probe_timeout").host(0, "n0.0", "| CONFIG n=3 probe_interval=1s suspicion_mult=4 suspicion_max_mult=6 push_pull=30s reconnect=2s"))
	var settleWarn bool
	for _, w := range r.Warnings {
		settleWarn = settleWarn || strings.Contains(w, "settle window")
	}
	if !r.OK() || !settleWarn {
		t.Fatalf("CONFIG without probe_timeout: want inconclusive: %s %v", r.Summary(), r.Warnings)
	}
}

func load(t *testing.T, name string) []byte {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "testdata", name))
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

// insertLine puts line (a full trace line, with its timestamp) before the
// first line of tr that is later.
func insertLine(t *testing.T, tr []byte, line string) []byte {
	t.Helper()
	at, err := strconv.ParseFloat(line[:strings.Index(line, " ")], 64)
	if err != nil {
		t.Fatal(err)
	}
	ls := strings.SplitAfter(string(tr), "\n")
	for i, l := range ls {
		if f, err := strconv.ParseFloat(l[:max(0, strings.Index(l, " "))], 64); err == nil && f > at {
			return []byte(strings.Join(ls[:i], "") + line + "\n" + strings.Join(ls[i:], ""))
		}
	}
	t.Fatalf("no line after %v", at)
	return nil
}

// permutations of 0..n-1.
func permutations(n int) [][]int {
	if n == 0 {
		return [][]int{nil}
	}
	var out [][]int
	for _, p := range permutations(n - 1) {
		for i := 0; i <= len(p); i++ {
			q := append(append(append([]int(nil), p[:i]...), n-1), p[i:]...)
			out = append(out, q)
		}
	}
	return out
}

// orderings is every order of n lines when that is at most 120 of them, else
// the identity, the reverse and 118 shuffles from a fixed seed.
func orderings(n int) [][]int {
	if n <= 5 {
		return permutations(n)
	}
	id := make([]int, n)
	rev := make([]int, n)
	for i := range id {
		id[i], rev[i] = i, n-1-i
	}
	out := [][]int{id, rev}
	rng := rand.New(rand.NewSource(1))
	for len(out) < 120 {
		out = append(out, rng.Perm(n))
	}
	return out
}

// Inconclusive and WarningClasses are what a sweep driver reads: a trace with
// only warnings is neither clean nor bad, and a violation wins over warnings.
func TestInconclusiveAndWarningClasses(t *testing.T) {
	r := check(t, newTB().sim("plan partition [2] 30s..40s"))
	if !r.Inconclusive() || r.Classes() != nil || strings.Join(r.WarningClasses(), ",") != "convergence" {
		t.Fatalf("late heal: %s %v", r.Summary(), r.Warnings)
	}
	r = check(t, newTB().sim("plan teleport n1 at 3s").sim("plan partition [2] 30s..40s"))
	if got := strings.Join(r.WarningClasses(), ","); got != "unknown-fault,convergence" {
		t.Fatalf("warning classes = %q: %v", got, r.Warnings)
	}
	if check(t, newTB()).Inconclusive() {
		t.Fatal("clean trace reported inconclusive")
	}
	bad := check(t, newTB().sim("plan partition [2] 30s..40s").host(5*time.Second, "n1.0", "exit 1"))
	if bad.Inconclusive() || bad.OK() {
		t.Fatalf("violation must win over warnings: %s", bad.Summary())
	}
}
