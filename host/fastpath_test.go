package host

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/tetratelabs/wazero"

	"go.escoza.com/mangosim/fastpath"
	"go.escoza.com/mangosim/internal/goenv"
)

// buildFast builds pkg for wasip1 with the fast-path overlay (hostMin 0 =
// the default threshold) or, with fast false, without it.
func buildFast(t *testing.T, pkg string, fast bool, hostMin int, modfile string) []byte {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "g.wasm")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"build", "-trimpath", "-buildvcs=false", "-o", out}
	if modfile != "" {
		args = append(args, "-modfile="+modfile)
	}
	var env []string
	if fast {
		b, err := fastpath.Write(fastpath.Options{Go: gocmd, HostMin: hostMin}, filepath.Join(dir, "ov"))
		if err != nil {
			t.Fatal(err)
		}
		gocmd, env = b.Go, b.Env
		args = append(args, b.Flags()...)
	}
	cmd := exec.Command(gocmd, append(args, pkg)...)
	cmd.Env = append(append(os.Environ(), env...), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s (fast=%v): %v\n%s", pkg, fast, err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func imports(t *testing.T, wasm []byte) map[string]bool {
	t.Helper()
	ctx := context.Background()
	rt := wazero.NewRuntime(ctx)
	defer rt.Close(ctx)
	cm, err := rt.CompileModule(ctx, wasm)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range cm.ImportedFunctions() {
		mod, name, _ := f.Import()
		got[mod+"."+name] = true
	}
	return got
}

var guestLine = regexp.MustCompile(`(?m)^\S+ n0\.0 +\| (.*)$`)

func guestOut(tr []byte) string {
	var b bytes.Buffer
	for _, m := range guestLine.FindAllSubmatch(tr, -1) {
		b.Write(m[1])
		b.WriteByte('\n')
	}
	return b.String()
}

// The fast path is guest-invisible: fastpath/testguest prints the same
// SHA-256, SHA-224 and CRC-32 results (every size around the thresholds,
// unaligned, chunked, continued, marshaled, HMAC, 1 MiB) natively, as a guest
// without the overlay, with it, and with every call sent to the host
// (hostMin 1); and the whole trace hash is the same with and without it.
func TestFastpathSameResults(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests")
	}
	const pkg = "../fastpath/testguest"
	nat := filepath.Join(t.TempDir(), "native")
	gocmd, gerr := goenv.Tool()
	if gerr != nil {
		t.Fatal(gerr)
	}
	if b, err := exec.Command(gocmd, "build", "-o", nat, pkg).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	want, err := exec.Command(nat).Output()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(want, []byte("\nSUM ")) {
		t.Fatalf("native output has no SUM line:\n%s", want)
	}
	plain := buildFast(t, pkg, false, 0, "")
	if im := imports(t, plain); im["mangosim.sha256_block"] || im["mangosim.crc32_update"] {
		t.Fatalf("plain build imports the fast path: %v", im)
	}
	var hashes []string
	for _, c := range []struct {
		name    string
		wasm    []byte
		hostMin int
	}{{"plain", plain, 0}, {"fast", buildFast(t, pkg, true, 0, ""), 0}, {"fast hostMin=1", buildFast(t, pkg, true, 1, ""), 1}} {
		if c.name != "plain" {
			if im := imports(t, c.wasm); !im["mangosim.sha256_block"] || !im["mangosim.crc32_update"] {
				t.Fatalf("%s: no fast-path imports: %v", c.name, im)
			}
		}
		r, err := Run(c.wasm, Config{RunSpec: RunSpec{Seed: 1, Nodes: 1, StopAt: time.Minute, Net: DefaultNet()}, Harness: Harness{Fast: true}})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := guestOut(r.Trace); got != string(want) {
			t.Fatalf("%s: guest output differs from native\n--- got\n%s--- want\n%s", c.name, got, want)
		}
		if (c.name == "plain") != (r.FastCalls == 0) {
			t.Errorf("%s: %d fast-path calls", c.name, r.FastCalls)
		}
		hashes = append(hashes, r.TraceHash)
	}
	if hashes[0] != hashes[1] || hashes[0] != hashes[2] {
		t.Errorf("trace hashes differ: %v", hashes)
	}
}

// The kv guest (net/http, three nodes, partitions and kills) gives the same
// trace hash per seed with and without the overlay. The raft guest's version
// is in raftguest/scenario; hashcheck-fastpath.sh is the full sweep (kv
// 1-300, raft 1-60, and raft seed PIN_SEED against WANT_PIN).
func TestFastpathSameTraces(t *testing.T) {
	if testing.Short() {
		t.Skip("builds guests and runs sweeps")
	}
	plain := buildFast(t, "../guest", false, 0, "")
	fast := buildFast(t, "../guest", true, 0, "")
	if bytes.Equal(plain, fast) {
		t.Fatal("the overlay did not change the kv guest")
	}
	for seed := uint64(1); seed <= 4; seed++ {
		c := cfg(seed, false, true)
		c.Fast = true
		a, err := Run(plain, c)
		if err != nil {
			t.Fatal(err)
		}
		b, err := Run(fast, c)
		if err != nil {
			t.Fatal(err)
		}
		if a.TraceHash != b.TraceHash {
			t.Errorf("kv seed %d: trace %s without the overlay, %s with it", seed, a.TraceHash, b.TraceHash)
		}
	}
}
