package host

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/stdoverlay"
)

// T2: the stock net package's loopback sockets go through the host when the
// guest is built with the stdoverlay "net" set (host/testdata/loopback).

var loopHashes = flag.String("loopback.hashes", "", "TestLoopbackSameSeedSameTrace: write the per-seed hashes to this file")

var (
	loopOnce       sync.Once
	loopNet, loopF []byte // the loopback guest with and without the net set
	loopErr        error
)

// loopbackWasm builds host/testdata/loopback once per process, with the
// net set and without it.
func loopbackWasm(t *testing.T) (withNet, without []byte) {
	t.Helper()
	loopOnce.Do(func() {
		dir, err := os.MkdirTemp("", "mangosim-loopback")
		if err != nil {
			loopErr = err
			return
		}
		defer os.RemoveAll(dir)
		gocmd, err := goenv.Tool()
		if err != nil {
			loopErr = err
			return
		}
		build := func(out string, set bool) ([]byte, error) {
			g, env := gocmd, []string(nil)
			args := []string{"build", "-trimpath", "-buildvcs=false", "-o", out}
			if set {
				b, err := stdoverlay.Write(stdoverlay.Options{Go: gocmd}, filepath.Join(dir, "ov"), stdoverlay.Net)
				if err != nil {
					return nil, err
				}
				g, env = b.Go, b.Env
				args = append(args, b.Flags()...)
			}
			cmd := exec.Command(g, append(args, "./testdata/loopback")...)
			cmd.Env = append(append(os.Environ(), env...), "GOOS=wasip1", "GOARCH=wasm")
			if b, err := cmd.CombinedOutput(); err != nil {
				return nil, fmt.Errorf("build loopback (net set %v): %v\n%s", set, err, b)
			}
			return os.ReadFile(out)
		}
		if loopNet, loopErr = build(filepath.Join(dir, "net.wasm"), true); loopErr != nil {
			return
		}
		loopF, loopErr = build(filepath.Join(dir, "fake.wasm"), false)
	})
	if loopErr != nil {
		t.Fatal(loopErr)
	}
	return loopNet, loopF
}

// loopHosts is the /etc/hosts mangosim exec preloads, through which "localhost"
// resolves (Go's resolver on wasip1 reads the hosts file first).
var loopHosts = []File{{Path: "/etc/hosts", Data: []byte("127.0.0.1 localhost\n::1 localhost\n")}}

func loopCfg(seed uint64, nc NetConfig, args ...string) Config {
	return Config{
		RunSpec: RunSpec{
			Seed:    seed,
			Nodes:   1,
			Servers: 1,
			StopAt:  10 * time.Minute,
			Net:     nc,
			Files:   loopHosts,
			Args:    func(int) []string { return args },
		},
	}
}

func loopRun(t *testing.T, wasm []byte, c Config) (*Result, string) {
	t.Helper()
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatal(err)
	}
	out := guestOut(r.Trace)
	if !strings.Contains(out, "FINAL done") {
		t.Fatalf("seed %d: guest did not finish:\n%s", c.Seed, tail(r.Trace, 40))
	}
	return r, out
}

func tail(tr []byte, n int) string {
	l := strings.Split(strings.TrimRight(string(tr), "\n"), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

// field returns the rest of the guest line that starts with key and a space.
func field(out, key string) string {
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(l, key+" "); ok {
			return v
		}
	}
	return ""
}

func portOf(t *testing.T, addr string) int {
	t.Helper()
	i := strings.LastIndex(addr, ":")
	p, err := strconv.Atoi(addr[i+1:])
	if i < 0 || err != nil {
		t.Fatalf("no port in %q", addr)
	}
	return p
}

func count(tr []byte, re string) int { return len(regexp.MustCompile(re).FindAll(tr, -1)) }

// Criterion 1: httptest, keep-alive and fresh connections, :0, [::1]:0 and
// localhost all work over host sockets with DefaultNet latencies, and every
// connection and segment is in the trace. The ports are the host's
// (>= 49152; the in-guest fake network numbers from 1).
func TestLoopbackRoutesThroughHost(t *testing.T) {
	withNet, _ := loopbackWasm(t)
	r, out := loopRun(t, withNet, loopCfg(1, DefaultNet()))
	t.Logf("guest output:\n%s", out)
	for _, want := range []string{"KEEPALIVE ok=200 err=0", "FRESH ok=20 err=0", "LOCALHOST ok"} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("no %q in guest output:\n%s", want, out)
		}
	}
	addr := field(out, "ADDR")
	if !strings.HasPrefix(addr, "127.0.0.1:") || portOf(t, addr) < 49152 {
		t.Errorf("httptest listener %q: want 127.0.0.1 and a host port", addr)
	}
	if a := field(out, "LISTEN0"); portOf(t, a) < 49152 {
		t.Errorf("LISTEN0 %q", a)
	}
	if a := field(out, "LISTEN6"); !strings.HasPrefix(a, "127.0.0.1:") || portOf(t, a) < 49152 {
		t.Errorf("LISTEN6 %q: want the IPv4 loopback form", a)
	}
	if a := field(out, "REMOTE"); !strings.HasPrefix(a, "127.0.0.1:") || portOf(t, a) < 49152 || a == addr {
		t.Errorf("server saw client address %q", a)
	}
	if n := count(r.Trace, `(?m) listen n0:\d+ fd=`); n != 3 {
		t.Errorf("%d listen lines, want 3 (httptest, :0, [::1]:0)", n)
	}
	if d, syn := count(r.Trace, `(?m) n0\.0 +dial n0:\d+ conn=`), count(r.Trace, `(?m) SYN arrived at n0:`); d < 22 || syn < 22 {
		t.Errorf("%d dial and %d SYN lines, want >= 22 each (1 keep-alive, 20 fresh, 1 localhost)", d, syn)
	}
	if n := count(r.Trace, `(?m) deliver \d+B [0-9a-f]+ to n0\.0`); n < 2*220 {
		t.Errorf("%d segment deliveries, want >= 440 (a request and a response each)", n)
	}
	if n := count(r.Trace, `(?m) n0\.0 +\| REQERR`); n != 0 {
		t.Errorf("%d failed requests", n)
	}
}

// The net set's host TCP sockets take every TCP socket option, on both ends,
// as Linux does (etcd's keepalive listener drops a connection whose
// SetKeepAlive fails); upstream wasip1 answers ENOPROTOOPT to each.
func TestLoopbackSockoptsAccepted(t *testing.T) {
	withNet, _ := loopbackWasm(t)
	_, out := loopRun(t, withNet, loopCfg(1, DefaultNet(), "-mode", "sockopt"))
	n := 0
	for _, l := range strings.Split(out, "\n") {
		if !strings.HasPrefix(l, "SOCKOPT ") {
			continue
		}
		n++
		if !strings.HasSuffix(l, " ok") {
			t.Errorf("%s: want ok", l)
		}
	}
	if n != 12 {
		t.Errorf("%d SOCKOPT lines, want 12 (6 options on 2 ends):\n%s", n, out)
	}
}

// MANGOSIM_LOOPBACK_WASM names a loopback guest built elsewhere (another
// toolchain: go1.24.4 with the set's overlay, step 2 of the T2 plan); it must
// route through the host and resolve localhost as the in-tree build does.
func TestLoopbackPrebuilt(t *testing.T) {
	p := os.Getenv("MANGOSIM_LOOPBACK_WASM")
	if p == "" {
		t.Skip("MANGOSIM_LOOPBACK_WASM not set")
	}
	wasm, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	_, out := loopRun(t, wasm, loopCfg(1, DefaultNet()))
	t.Logf("guest output:\n%s", out)
	for _, want := range []string{"KEEPALIVE ok=200 err=0", "FRESH ok=20 err=0", "LOCALHOST ok"} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("no %q", want)
		}
	}
	if a := field(out, "REMOTE"); portOf(t, field(out, "ADDR")) < 49152 || !strings.HasPrefix(a, "127.0.0.1:") {
		t.Errorf("not through the host (REMOTE %q)", a)
	}
}

// The same guest without the set never reaches the host: no listen or dial
// lines, and the fake network's own ports. Imports tell the two apart.
func TestNetOverlayBuilds(t *testing.T) {
	withNet, without := loopbackWasm(t)
	r, out := loopRun(t, without, loopCfg(1, DefaultNet()))
	if !strings.Contains(out, "KEEPALIVE ok=200 err=0\n") {
		t.Errorf("fake network run:\n%s", out)
	}
	if n := count(r.Trace, `(?m) (listen|dial) `); n != 0 {
		t.Errorf("fake network run has %d host listen/dial lines", n)
	}
	if p := portOf(t, field(out, "ADDR")); p >= 49152 {
		t.Errorf("fake network port %d", p)
	}
	a, b := imports(t, withNet), imports(t, without)
	for _, imp := range stdoverlay.Net.Imports {
		if !a[imp] || b[imp] {
			t.Errorf("%s: imported with the set %v, without %v", imp, a[imp], b[imp])
		}
	}
}

// Criterion 2: a reset fault reaches the stock client as a connection reset.
func TestLoopbackReset(t *testing.T) {
	withNet, _ := loopbackWasm(t)
	nc := DefaultNet()
	nc.ResetProb = 0.05
	r, out := loopRun(t, withNet, loopCfg(1, nc))
	if n := count(r.Trace, `(?m) RESET fault`); n == 0 {
		t.Fatalf("no RESET fault in the trace")
	}
	if n := count(r.Trace, `(?m) RST to n0\.0`); n == 0 {
		t.Errorf("no RST line")
	}
	if !strings.Contains(out, "Connection reset by peer") {
		t.Errorf("guest saw no connection reset:\n%s", out)
	}
}

// Criterion 2: drops (held until the retransmit) make the same work end later
// in virtual time.
func TestLoopbackDropDelays(t *testing.T) {
	withNet, _ := loopbackWasm(t)
	nc := DefaultNet()
	nc.DropProb = 0
	r0, out0 := loopRun(t, withNet, loopCfg(1, nc))
	nc.DropProb = 0.2
	r1, out1 := loopRun(t, withNet, loopCfg(1, nc))
	for _, o := range []string{out0, out1} {
		if !strings.Contains(o, "KEEPALIVE ok=200 err=0\n") || !strings.Contains(o, "FRESH ok=20 err=0\n") {
			t.Errorf("requests failed:\n%s", o)
		}
	}
	if count(r1.Trace, `(?m) drop seg n0->n0`) == 0 {
		t.Errorf("no drop lines with DropProb 0.2")
	}
	if r1.VirtEnd <= r0.VirtEnd {
		t.Errorf("VirtEnd %v with drops, %v without: want strictly later", r1.VirtEnd, r0.VirtEnd)
	}
}

// Criterion 2: a lost segment resets the connection after the RTO; the
// client sees EOF or a reset.
func TestLoopbackLoss(t *testing.T) {
	withNet, _ := loopbackWasm(t)
	nc := DefaultNet()
	nc.LossProb = 0.1
	r, out := loopRun(t, withNet, loopCfg(1, nc))
	if count(r.Trace, `(?m) LOST \d+B`) == 0 {
		t.Fatalf("no LOST line")
	}
	if !strings.Contains(out, "EOF") && !strings.Contains(out, "Connection reset by peer") {
		t.Errorf("client saw neither EOF nor a reset:\n%s", out)
	}
}

func loopSeedHashes(t *testing.T, wasm []byte, lo, hi uint64) []string {
	var hs []string
	for s := lo; s <= hi; s++ {
		r, _ := loopRun(t, wasm, loopCfg(s, DefaultNet(), "-n", "40", "-fresh", "5"))
		hs = append(hs, fmt.Sprintf("%d %s", s, r.TraceHash))
	}
	return hs
}

// Criterion 3: seeds 1-20 give the same traces twice in one process (and,
// with -loopback.hashes, a file a second process must reproduce byte for
// byte), and different seeds give different interleavings, which the fake
// network could never produce.
func TestLoopbackSameSeedSameTrace(t *testing.T) {
	withNet, _ := loopbackWasm(t)
	a := loopSeedHashes(t, withNet, 1, 20)
	b := loopSeedHashes(t, withNet, 1, 20)
	if strings.Join(a, "\n") != strings.Join(b, "\n") {
		t.Fatalf("hashes differ between two passes:\n%v\n%v", a, b)
	}
	if *loopHashes != "" {
		if err := os.WriteFile(*loopHashes, []byte(strings.Join(a, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLoopbackSeedsDiffer(t *testing.T) {
	withNet, without := loopbackWasm(t)
	distinct := map[string]bool{}
	for _, l := range loopSeedHashes(t, withNet, 1, 20) {
		distinct[strings.Fields(l)[1]] = true
	}
	if len(distinct) < 10 {
		t.Errorf("%d distinct hashes over 20 seeds with the net set, want >= 10", len(distinct))
	}
	// Without the set the network side is invisible to the host: the
	// guest's own output is the same for every seed.
	outs := map[string]bool{}
	for s := uint64(1); s <= 5; s++ {
		_, out := loopRun(t, without, loopCfg(s, DefaultNet(), "-n", "40", "-fresh", "5"))
		outs[out] = true
	}
	if len(outs) != 1 {
		t.Logf("fake network: %d distinct outputs over 5 seeds", len(outs))
	}
}

// Two :0 listens get distinct host ports, and a third after closing the
// first does not reuse its port within the run.
func TestLoopbackPort0Unique(t *testing.T) {
	withNet, _ := loopbackWasm(t)
	_, out := loopRun(t, withNet, loopCfg(1, DefaultNet(), "-mode", "port0"))
	ps := strings.Fields(field(out, "PORTS"))
	if len(ps) != 3 {
		t.Fatalf("PORTS %q\n%s", ps, out)
	}
	seen := map[int]bool{}
	for _, a := range ps {
		p := portOf(t, a)
		if p < 49152 || seen[p] {
			t.Errorf("ports %v: want three distinct host ports", ps)
		}
		seen[p] = true
	}
}

// Criterion 6: a dial outside the simulation is EHOSTUNREACH, or under
// StrictUnsupported ends the guest with Result.Unsupported.
func TestLoopbackUnreachable(t *testing.T) {
	withNet, _ := loopbackWasm(t)
	r, out := loopRun(t, withNet, loopCfg(1, DefaultNet(), "-mode", "unreach"))
	if u := field(out, "UNREACH"); !strings.Contains(u, "connect: Host is unreachable") {
		t.Errorf("UNREACH %q: want EHOSTUNREACH", u)
	}
	if count(r.Trace, `(?m) dial 8\.8\.8\.8:53 unreachable$`) != 1 || r.Unsupported != nil {
		t.Errorf("non-strict: unsupported %+v\n%s", r.Unsupported, tail(r.Trace, 10))
	}
	c := loopCfg(1, DefaultNet(), "-mode", "unreach")
	c.StrictUnsupported = true
	r, err := Run(withNet, c)
	if err != nil {
		t.Fatal(err)
	}
	if r.Unsupported == nil || r.Unsupported.Call != "net: dial 8.8.8.8:53" || r.Unsupported.Node != "n0.0" {
		t.Fatalf("strict: Unsupported %+v\n%s", r.Unsupported, tail(r.Trace, 10))
	}
	if !bytes.Contains(r.Trace, []byte(fmt.Sprintf("exit %d", UnsupportedExit))) || strings.Contains(guestOut(r.Trace), "UNREACH") {
		t.Errorf("strict: the guest was not ended at the dial:\n%s", tail(r.Trace, 10))
	}
}

// A listen on an address that is not the node's is refused before the guest
// opens any socket: EADDRNOTAVAIL, and the trace has no listen for it (only
// the node's own 10.0.0.1 listens).
func TestLoopbackForeignListen(t *testing.T) {
	withNet, _ := loopbackWasm(t)
	r, out := loopRun(t, withNet, loopCfg(1, DefaultNet(), "-mode", "foreign"))
	if f := field(out, "FOREIGN"); !strings.Contains(f, "bind: Address not available") {
		t.Errorf("FOREIGN %q: want EADDRNOTAVAIL", f)
	}
	if a := field(out, "OWNIP"); !strings.HasPrefix(a, "10.0.0.1:") {
		t.Errorf("OWNIP %q: want a listen on 10.0.0.1", a)
	}
	if n := count(r.Trace, `(?m) listen n0:\d+ fd=`); n != 1 {
		t.Errorf("%d listens in the trace, want 1 (the foreign one must open no socket)\n%s", n, tail(r.Trace, 12))
	}
}
