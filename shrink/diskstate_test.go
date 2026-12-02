package shrink

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/internal/goenv"
)

// diskStateWasm builds host/testdata/diskstate (the guest that prints the
// errno of each fs op every 100 ms).
func diskStateWasm(t *testing.T) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "g.wasm")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(gocmd, "build", "-o", out, "../host/testdata/diskstate")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var (
	reBadRead = regexp.MustCompile(`(?m)\| STEP \d+ .* rd=EIO st=ok `)
	reENOSPC  = regexp.MustCompile(`(?m)\| STEP \d+ .* c=ENOSPC `) // an overwrite and a growing truncate work on a full disk (D9: no block); a create does not
	reEROFS   = regexp.MustCompile(`(?m)\| STEP \d+ w=EROFS `)
	reShut    = regexp.MustCompile(`(?m)\| STEP \d+ w=EIO `)
)

// D8: shrinking and replaying a plan that holds each persistent disk kind.
// The class kept is a read that fails while stat works: only a bad range
// on data that is not in the page cache produces it, so the 1-minimal plan
// is the bad range plus the power loss that emptied the cache. The disk-
// full, read-only and shutdown faults (each visible in the original run's
// output) go; the result replays to its recorded trace hash.
func TestShrinkDiskStates(t *testing.T) {
	wasm := diskStateWasm(t)
	ms := func(n int) host.Dur { return host.Dur(time.Duration(n) * time.Millisecond) }
	p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 5, Faults: []host.FaultEvent{
		{ID: 0, At: ms(120), Kind: host.FDiskFull, Nodes: []int{0}, Dur: ms(100)},
		{ID: 1, At: ms(250), Kind: host.FPowerLoss, Nodes: []int{0}, Dur: ms(30)},
		{ID: 2, At: ms(320), Kind: host.FBadRange, Nodes: []int{0}, Path: "data", Dur: ms(400)},
		{ID: 3, At: ms(750), Kind: host.FFSReadonly, Nodes: []int{0}, Dur: ms(200)},
		{ID: 4, At: ms(1000), Kind: host.FDiskFull, Nodes: []int{0}, Dur: ms(150)},
		{ID: 5, At: ms(1200), Kind: host.FFSShutdown, Nodes: []int{0}},
	}}
	if err := p.Validate(1); err != nil {
		t.Fatal(err)
	}
	run := func(pl *host.Plan) (*host.Result, error) {
		return host.Run(wasm, host.Config{RunSpec: host.RunSpec{Seed: 5, Nodes: 1, StopAt: 1500 * time.Millisecond, Net: host.DefaultNet(), Plan: pl}})
	}
	classes := func(tr []byte) []string {
		var cls []string
		for _, c := range []struct {
			re   *regexp.Regexp
			name string
		}{{reBadRead, "bad read"}, {reENOSPC, "enospc"}, {reEROFS, "erofs"}, {reShut, "shutdown"}} {
			if c.re.Match(tr) {
				cls = append(cls, c.name)
			}
		}
		return cls
	}
	orig, err := run(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := classes(orig.Trace); len(got) != 4 {
		t.Fatalf("the original run shows %v, want all four kinds' errors", got)
	}
	test := func(c Candidate) ([]string, string, error) {
		r, err := run(c.Plan)
		if err != nil {
			return nil, "", err
		}
		return classes(r.Trace), r.TraceHash, nil
	}
	r, err := Shrink(Candidate{Plan: p}, test, Options{Class: "bad read", Budget: 40})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("shrunk in %d runs: %v", r.Runs, r.Steps)
	if len(r.Best.Plan.Faults) != 2 || !has(r.Best, 1) || !has(r.Best, 2) {
		t.Fatalf("best plan %v", r.Best.Plan.Faults)
	}
	q, _, err := host.ParsePlan(r.Best.Plan.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	re, err := run(q)
	if err != nil {
		t.Fatal(err)
	}
	if re.TraceHash != r.ID {
		t.Fatalf("the shrunk plan's file replays to %s, the shrinker recorded %s", re.TraceHash, r.ID)
	}
	t.Logf("shrunk plan replays: sha256=%s\n%s", re.TraceHash, q.Describe())
}

// Persistent disk states merge like windows on the same disks and range;
// one that lasts until the end (Dur 0), or another range, does not.
func TestMergeDiskStates(t *testing.T) {
	s := func(v string) host.Dur { d, _ := time.ParseDuration(v); return host.Dur(d) }
	a := host.FaultEvent{ID: 2, At: s("1s"), Kind: host.FDiskFull, Nodes: []int{0}, Dur: s("1s")}
	b := host.FaultEvent{ID: 1, At: s("1.5s"), Kind: host.FDiskFull, Nodes: []int{0}, Dur: s("2s")}
	m, ok := merge(a, b)
	if !ok || m.ID != 1 || m.At != s("1s") || m.Dur != s("2.5s") {
		t.Fatalf("merge: %v %+v", ok, m)
	}
	c := b
	c.Dur = 0
	if _, ok := merge(a, c); ok {
		t.Fatal("merged a state that lasts until the end")
	}
	c = b
	c.Nodes = []int{1}
	if _, ok := merge(a, c); ok {
		t.Fatal("merged different disks")
	}
	x := host.FaultEvent{At: s("1s"), Kind: host.FBadRange, Nodes: []int{0}, Path: "a", Dur: s("1s")}
	y := x
	y.Path = "b"
	if _, ok := merge(x, y); ok {
		t.Fatal("merged bad ranges of different files")
	}
	y = x
	y.At = s("1.5s")
	if _, ok := merge(x, y); !ok {
		t.Fatal("did not merge the same bad range")
	}
	if _, ok := merge(a, host.FaultEvent{Kind: host.FFSReadonly, Nodes: []int{0}, At: s("1s"), Dur: s("1s")}); ok {
		t.Fatal("merged different kinds")
	}
}
