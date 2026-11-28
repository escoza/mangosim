package host

import (
	"bytes"
	"regexp"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

func mmapProbe(t *testing.T, wasm []byte, cs string, mode disk.Mode, kills []Kill) *Result {
	t.Helper()
	c := Config{
		RunSpec: RunSpec{
			Seed:   7,
			Nodes:  1,
			StopAt: 900 * time.Millisecond,
			Net:    DefaultNet(),
			Disk:   mode,
			Kills:  kills,
			Args:   func(int) []string { return []string{"-case", cs} },
		},
	}
	r, err := Run(wasm, c)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(r.Trace, []byte("| FAIL")) || bytes.Contains(r.Trace, []byte("| ERR")) {
		t.Fatalf("guest failure:\n%s", r.Trace)
	}
	return r
}

// The X2 coherence acceptance test: a write through another fd (pwrite,
// write, a growing write, truncate, O_TRUNC) is visible in the registered
// slice at the guest's next instruction, in every mapping of the file, and
// an unmapped slice stops following the file. Stores into a writable
// mapping are seen by pread, by other mappings and after munmap.
func TestMmapCoherence(t *testing.T) {
	wasm := buildWasm(t, "../mangosim/mmap/probeguest")
	for _, cs := range []string{"coherence", "writable", "flock"} {
		t.Run(cs, func(t *testing.T) {
			r := mmapProbe(t, wasm, cs, disk.Mode{}, nil)
			if !bytes.Contains(r.Trace, []byte("| OK "+cs)) {
				t.Fatalf("no OK line:\n%s", r.Trace)
			}
			r2 := mmapProbe(t, wasm, cs, disk.Mode{}, nil)
			if !bytes.Equal(r.Trace, r2.Trace) {
				t.Fatal("not deterministic")
			}
		})
	}
}

// A mapping the descriptor's access mode refuses (EACCES) is refused before
// it is registered or pushed: it leaves no entry in the mapping registry
// (the probe sees no fill, no following of the file, and a valid mapping of
// the same memory still succeeds), and an invalid offset is EINVAL first.
func TestMmapRefused(t *testing.T) {
	wasm := buildWasm(t, "../mangosim/mmap/probeguest")
	r := mmapProbe(t, wasm, "refused", disk.Mode{}, nil)
	if !bytes.Contains(r.Trace, []byte("| OK refused")) {
		t.Fatalf("no OK line:\n%s", r.Trace)
	}
}

var reRead = regexp.MustCompile(`(?m)\| READ (\S*)$`)

// A mapped page has page-cache durability: msync makes a store durable; a
// power loss drops an unsynced store (drop mode) or keeps or drops it whole
// (torn mode, one sector); a kill without power loss keeps it, because on a
// real OS the store is already in the page cache.
func TestMmapDurability(t *testing.T) {
	wasm := buildWasm(t, "../mangosim/mmap/probeguest")
	kill := func(power bool) []Kill {
		return []Kill{{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: power}}
	}
	read := func(r *Result) string {
		m := reRead.FindSubmatch(r.Trace)
		if m == nil || !bytes.Contains(r.Trace, []byte("| STORED")) {
			t.Fatalf("no READ after STORED:\n%s", r.Trace)
		}
		return string(m[1])
	}
	if got := read(mmapProbe(t, wasm, "durable", disk.Mode{}, kill(true))); got != "SYNCED0000" {
		t.Fatalf("power loss: file %q, want the msynced store only", got)
	}
	if got := read(mmapProbe(t, wasm, "durable", disk.Mode{}, kill(false))); got != "SYNCEDLOST" {
		t.Fatalf("kill -9: file %q, want both stores (page cache survives)", got)
	}
	seen := map[string]bool{}
	for seed := uint64(1); seed <= 12; seed++ {
		c := Config{
			RunSpec: RunSpec{
				Seed:   seed,
				Nodes:  1,
				StopAt: 900 * time.Millisecond,
				Net:    DefaultNet(),
				Disk:   disk.Mode{Torn: true},
				Kills:  kill(true),
				Args:   func(int) []string { return []string{"-case", "durable"} },
			},
		}
		r, err := Run(wasm, c)
		if err != nil {
			t.Fatal(err)
		}
		got := read(r)
		if got != "SYNCED0000" && got != "SYNCEDLOST" {
			t.Fatalf("torn seed %d: file %q is neither the synced nor the stored state", seed, got)
		}
		seen[got] = true
	}
	if len(seen) != 2 {
		t.Fatalf("torn mode over 12 seeds gave only %v", seen)
	}
}

// A lost fsync applies to msync too, and an injected EIO on msync persists
// nothing: msync shares fd_sync's fault draws.
func TestMmapMsyncLost(t *testing.T) {
	wasm := buildWasm(t, "../mangosim/mmap/probeguest")
	r := mmapProbe(t, wasm, "durable", disk.Mode{LostFsyncProb: 1}, []Kill{{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: true}})
	m := reRead.FindSubmatch(r.Trace)
	if m != nil && len(m[1]) > 0 {
		t.Fatalf("every fsync lost, but the file survived as %q:\n%s", m[1], r.Trace)
	}
}
