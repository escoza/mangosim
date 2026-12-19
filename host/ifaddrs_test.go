package host

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/stdoverlay"
)

// The net set's interfaces: the guest's interface table is the node's two,
// built from the node's own address (mangosim.sock_name(-1)), so a two-node
// run lists different eth0 rows.

var (
	ifOnce  sync.Once
	ifWasmB []byte
	ifErr   error
)

// ifaddrsWasm builds host/testdata/ifaddrs once per process, with the net
// set (loopbackWasm's build, this guest).
func ifaddrsWasm(t *testing.T) []byte {
	t.Helper()
	ifOnce.Do(func() {
		dir, err := os.MkdirTemp("", "mangosim-ifaddrs")
		if err != nil {
			ifErr = err
			return
		}
		defer os.RemoveAll(dir)
		gocmd, err := goenv.Tool()
		if err != nil {
			ifErr = err
			return
		}
		b, err := stdoverlay.Write(stdoverlay.Options{Go: gocmd}, filepath.Join(dir, "ov"), stdoverlay.Net)
		if err != nil {
			ifErr = err
			return
		}
		out := filepath.Join(dir, "ifaddrs.wasm")
		args := append([]string{"build", "-trimpath", "-buildvcs=false", "-o", out}, b.Flags()...)
		cmd := exec.Command(b.Go, append(args, "./testdata/ifaddrs")...)
		cmd.Env = append(append(os.Environ(), b.Env...), "GOOS=wasip1", "GOARCH=wasm")
		if o, err := cmd.CombinedOutput(); err != nil {
			ifErr = fmt.Errorf("build ifaddrs with the net set: %v\n%s", err, o)
			return
		}
		ifWasmB, ifErr = os.ReadFile(out)
	})
	if ifErr != nil {
		t.Fatal(ifErr)
	}
	return ifWasmB
}

// ifNodeLines returns the guest's stdout lines of node id: "IF", "ADDR" and
// "ALL" prints plus "FINAL done".
func ifNodeLines(t *testing.T, tr []byte, id int) []string {
	t.Helper()
	re := regexp.MustCompile(fmt.Sprintf(`(?m)^\S+ n%d\.0 +\| (.*)$`, id))
	var out []string
	for _, m := range re.FindAllSubmatch(tr, -1) {
		out = append(out, string(m[1]))
	}
	if len(out) == 0 {
		t.Fatalf("node %d printed nothing:\n%s", id, tail(tr, 40))
	}
	return out
}

// ifRow is the IF line of interface name, split into its fields (IF index
// name mtu flags mac).
func ifRow(t *testing.T, lines []string, name string) []string {
	t.Helper()
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) == 6 && f[0] == "IF" && f[2] == name {
			return f
		}
	}
	t.Fatalf("no IF line for %s among:\n%s", name, strings.Join(lines, "\n"))
	return nil
}

// ifAddrs are the addresses (the ADDR lines' last field) of name.
func ifAddrs(t *testing.T, lines []string, name string) []string {
	t.Helper()
	var out []string
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) == 3 && f[0] == "ADDR" && f[1] == name {
			out = append(out, f[2])
		}
	}
	if len(out) == 0 {
		t.Fatalf("no ADDR line for %s among:\n%s", name, strings.Join(lines, "\n"))
	}
	return out
}

// TestInterfacesTwoNodes: the interface table is per node. On a two-node
// run node 0 lists eth0 at its own 10.0.0.1 with MAC 02:0a:00:00:01:01 and
// node 1 lists 10.0.0.2 with MAC 02:0a:00:00:01:02 — the address and the
// MAC are functions of the node's own address (sock_name(-1)), not of the
// guest binary, which is the same on both. A hardcoded address or MAC gives
// node 1 node 0's row.
func TestInterfacesTwoNodes(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a guest with the net set and runs it")
	}
	wasm := ifaddrsWasm(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg := Config{
		RunSpec: RunSpec{
			Seed:   1,
			Nodes:  2,
			StopAt: 3 * time.Second,
		},
	}
	cfg.Ctx = ctx
	r, err := Run(wasm, cfg)
	if err != nil {
		t.Fatal(err)
	}
	type ifRowVals struct {
		mac  string // eth0's MAC as the guest printed it
		addr string // eth0's IPv4/mask
	}
	got := make([]ifRowVals, 2)
	for id := 0; id < 2; id++ {
		lines := ifNodeLines(t, r.Trace, id)
		lo := ifRow(t, lines, "lo")
		eth0 := ifRow(t, lines, "eth0")
		if lo[1] != "1" || lo[3] != "65536" {
			t.Fatalf("node %d: lo row %v, want index 1 MTU 65536", id, lo)
		}
		if eth0[1] != "2" || eth0[3] != "1500" {
			t.Fatalf("node %d: eth0 row %v, want index 2 MTU 1500", id, eth0)
		}
		addrs := ifAddrs(t, lines, "eth0")
		if len(addrs) != 1 {
			t.Fatalf("node %d: eth0 addresses %v, want one", id, addrs)
		}
		got[id] = ifRowVals{mac: eth0[5], addr: addrs[0]}
	}
	if got[0].addr != "10.0.0.1/24" {
		t.Fatalf("node 0: eth0 %s, want 10.0.0.1/24", got[0].addr)
	}
	if got[1].addr != "10.0.0.2/24" {
		t.Fatalf("node 1: eth0 %s, want the node's own 10.0.0.2/24", got[1].addr)
	}
	if got[0].mac != "02:0a:00:00:01:01" {
		t.Fatalf("node 0: eth0 MAC %s, want 02:0a:00:00:01:01", got[0].mac)
	}
	if got[1].mac != "02:0a:00:00:01:02" {
		t.Fatalf("node 1: eth0 MAC %s, want 02:0a:00:00:01:02, derived from the node's own address (node 0's is %s)", got[1].mac, got[0].mac)
	}
	if got[0].mac == got[1].mac {
		t.Fatalf("both nodes list MAC %s: the MAC is not derived from the node's address", got[0].mac)
	}
}
