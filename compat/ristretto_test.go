package compat_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/host"
)

const (
	ristrettoPath = "github.com/dgraph-io/ristretto/v2"
	ristrettoVer  = "v2.2.0"
	badgerVer     = "v4.9.6" // requires ristretto v2.2.0, as v4.8.0 does
)

// ristrettoEntry is the index of the ristretto entry in compat.Modules.
func ristrettoEntry(t *testing.T) int {
	t.Helper()
	for i := range compat.Modules {
		if compat.Modules[i].Path == ristrettoPath && compat.Modules[i].Version == ristrettoVer {
			return i
		}
	}
	t.Fatal("no ristretto entry")
	return -1
}

// badgerGuest opens two databases: /data with SyncWrites, /data2 without.
// On its first boot it sets a in /data, closes, reopens and reads it back
// (GET), sets b in /data and c in /data2, prints READY, and after a second
// of virtual time closes both (DONE). A boot that finds /booted (written and
// synced before READY) is after a crash: it prints what survived (GOT) and
// closes. Each open fsyncs the database's files once (see open). The
// options are small: a mapping is a make'd slice in the guest's 4 GiB of
// wasm memory, and DefaultOptions' 2 GiB value log runs out of it.
const badgerGuest = `package main

import (
	"errors"
	"fmt"
	"os"
	"time"

	badger "github.com/dgraph-io/badger/v4"
)

func must(step string, err error) {
	if err != nil {
		fmt.Println("ERR", step, err)
		os.Exit(1)
	}
}

func open(dir string, sync bool) *badger.DB {
	db, err := badger.Open(badger.DefaultOptions(dir).WithSyncWrites(sync).WithLogger(nil).
		WithValueLogFileSize(16 << 20).WithMemTableSize(8 << 20).WithBlockCacheSize(8 << 20).WithIndexCacheSize(0))
	must("open "+dir, err)
	// Two stand-ins, fsyncing every file of dir once the database is open,
	// so the crash test sees only what ristretto's mappings make durable:
	// badger writes KEYREGISTRY through O_DSYNC and never fsyncs it, and on
	// wasip1 its y package opens files without O_DSYNC (y/file_dsync.go
	// excludes wasip1); and the size ristretto's ftruncate gives a new .mem
	// file is durable on ext4 and XFS once badger fsyncs the directory, which
	// the default simulated disk (strict POSIX) does not do.
	es, err := os.ReadDir(dir)
	must("readdir "+dir, err)
	for _, e := range es {
		f, err := os.OpenFile(dir+"/"+e.Name(), os.O_RDWR, 0)
		must("open "+e.Name(), err)
		must("fsync "+e.Name(), f.Sync())
		f.Close()
	}
	return db
}

func set(db *badger.DB, k, v string) {
	must("set "+k, db.Update(func(txn *badger.Txn) error { return txn.Set([]byte(k), []byte(v)) }))
}

func get(db *badger.DB, k string) string {
	var v []byte
	err := db.View(func(txn *badger.Txn) error {
		it, err := txn.Get([]byte(k))
		if err != nil {
			return err
		}
		v, err = it.ValueCopy(nil)
		return err
	})
	if errors.Is(err, badger.ErrKeyNotFound) {
		return "missing"
	}
	must("get "+k, err)
	return string(v)
}

func main() {
	if _, err := os.Stat("/booted"); err == nil {
		db, db2 := open("/data", true), open("/data2", false)
		fmt.Printf("GOT a=%s b=%s c=%s\n", get(db, "a"), get(db, "b"), get(db2, "c"))
		must("close", db.Close())
		must("close2", db2.Close())
		fmt.Println("DONE")
		return
	}
	db := open("/data", true)
	set(db, "a", "1")
	must("close", db.Close())
	db = open("/data", true)
	fmt.Printf("GET a=%s\n", get(db, "a"))
	f, err := os.Create("/booted")
	must("create", err)
	must("fsync", f.Sync())
	must("close marker", f.Close())
	d, err := os.Open("/")
	must("open /", err)
	must("fsync /", d.Sync())
	d.Close()
	db2 := open("/data2", false)
	set(db, "b", "2")
	set(db2, "c", "3")
	fmt.Println("READY")
	time.Sleep(time.Second)
	must("close", db.Close())
	must("close2", db2.Close())
	fmt.Println("DONE")
}
`

var (
	badgerOnce sync.Once
	badgerWasm []byte
)

// skipShort skips a test that builds ristretto for wasip1 and runs it under
// the host. Callers reach it before badgerOnce, so the Once only ever runs
// when the guest is really built.
func skipShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds ristretto for wasip1 and runs it under the host")
	}
}

// ristrettoGuest builds main (package main of module probe, requiring req)
// through compat.PrepareGuest, the path mangosim build -o uses. drop removes the
// ristretto entry for the build (the guest as it was before it).
func ristrettoGuest(t *testing.T, req, main string, drop bool) []byte {
	t.Helper()
	skipShort(t)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module probe\n\ngo 1.24\n\nrequire " + req + "\n",
		"main.go": main,
	})
	goRun(t, dir, "mod", "tidy")
	if drop {
		i := ristrettoEntry(t)
		saved := slices.Clone(compat.Modules)
		t.Cleanup(func() { compat.Modules = saved })
		compat.Modules = slices.Delete(slices.Clone(compat.Modules), i, i+1)
	}
	p := compat.PrepareGuest(goCmd, dir, "", filepath.Join(t.TempDir(), "out"))
	applied := false
	for _, m := range p.Applied {
		applied = applied || m.Path == ristrettoPath
	}
	if p.Note != "" || applied == drop {
		t.Fatalf("PrepareGuest (ristretto entry dropped: %v): %+v", drop, p)
	}
	return trimBuild(t, dir, p.Flags(), ".")
}

// badgerBuild is badgerGuest against badger v4.9.6, built once with the
// entry (drop false) and each time without it.
func badgerBuild(t *testing.T, drop bool) []byte {
	t.Helper()
	skipShort(t)
	req := "github.com/dgraph-io/badger/v4 " + badgerVer
	if drop {
		return ristrettoGuest(t, req, badgerGuest, true)
	}
	badgerOnce.Do(func() { badgerWasm = ristrettoGuest(t, req, badgerGuest, false) })
	if badgerWasm == nil {
		t.Fatal("the badger guest did not build")
	}
	return badgerWasm
}

func badgerRun(t *testing.T, wasm []byte, seed uint64, kills ...host.Kill) *host.Result {
	t.Helper()
	r, err := host.Run(wasm, host.Config{RunSpec: host.RunSpec{Seed: seed, Nodes: 1, StopAt: 3 * time.Second, Net: host.DefaultNet(), Kills: kills}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The entry's shape: one route entry for v2.2.0 that replaces exactly
// mmap_wasip1.go and rtutil.s, whose overlay files exist, and which badger,
// the census row, needs.
func TestRistrettoEntry(t *testing.T) {
	m := compat.Modules[ristrettoEntry(t)]
	if m.Kind != "route" || m.AnyVersion || len(m.Add) != 0 || len(m.Retag) != 0 || len(m.Pin) != 0 || !slices.Contains(m.Census, "dgraph-io/badger") {
		t.Errorf("entry %+v", m)
	}
	var keys []string
	for k := range m.Replace {
		keys = append(keys, k)
		if _, err := os.Stat(filepath.Join("_overlay", ristrettoPath+"@"+ristrettoVer, filepath.FromSlash(k))); err != nil {
			t.Errorf("overlay file: %v", err)
		}
	}
	slices.Sort(keys)
	if strings.Join(keys, " ") != "z/mmap_wasip1.go z/rtutil.s" {
		t.Errorf("Replace %v", keys)
	}
}

// The overlay is applied in both layouts (copies for go test, the virtual
// root for guest builds) and maps both upstream files to ours; an upstream
// file that differs from either pin is refused: no overlay for ristretto,
// and Prepare and Explain say why.
func TestRistrettoPinMismatchRefused(t *testing.T) {
	dir := x7Module(t, ristrettoPath, ristrettoVer, ristrettoPath+"/z")
	i := ristrettoEntry(t)
	for name, prep := range map[string]func(string, string, string, string) compat.Prep{"Prepare": compat.Prepare, "PrepareGuest": compat.PrepareGuest} {
		p := prep(goCmd, dir, "", t.TempDir())
		if ap := pinned(p.Applied); p.Note != "" || len(ap) != 1 || ap[0] != &compat.Modules[i] || len(p.Skipped) != 0 {
			t.Fatalf("%s: %+v", name, p)
		}
		b, err := os.ReadFile(p.Build.Overlay)
		if err != nil {
			t.Fatal(err)
		}
		var ov struct{ Replace map[string]string }
		if err := json.Unmarshal(b, &ov); err != nil {
			t.Fatal(err)
		}
		n := 0
		for from, to := range ov.Replace {
			for _, f := range []string{"z/mmap_wasip1.go", "z/rtutil.s"} {
				if strings.HasSuffix(filepath.ToSlash(from), ristrettoPath+"@"+ristrettoVer+"/"+f) {
					n++
					if got, _ := os.ReadFile(to); !strings.Contains(string(got), "mangosim build overlay") {
						t.Errorf("%s: %s is mapped to %s, which is not ours", name, from, to)
					}
				}
			}
		}
		if n != 2 {
			t.Errorf("%s: %d of ristretto's two files in the overlay:\n%s", name, n, b)
		}
		if out, err := wasip1(dir, p.Flags(), ristrettoPath+"/z"); err != nil {
			t.Errorf("%s: does not build with the overlay: %v\n%s", name, err, out)
		}
	}
	saved := compat.Modules[i]
	t.Cleanup(func() { compat.Modules[i] = saved })
	for k := range saved.Replace {
		t.Run(k, func(t *testing.T) {
			bad := saved
			bad.Replace = map[string]string{}
			for k2, v := range saved.Replace {
				bad.Replace[k2] = v
			}
			bad.Replace[k] = strings.Repeat("0", 64)
			compat.Modules[i] = bad
			defer func() { compat.Modules[i] = saved }()
			p := compat.Prepare(goCmd, dir, "", t.TempDir())
			if len(pinned(p.Applied)) != 0 || !strings.Contains(p.Note, "upstream sha256") || !strings.Contains(p.Note, k) {
				t.Fatalf("Prepare: applied %d, note %q", len(pinned(p.Applied)), p.Note)
			}
			if msg := p.Explain(ristrettoPath + "/z"); !strings.Contains(msg, "not applied") || !strings.Contains(msg, "upstream sha256") {
				t.Errorf("Explain: %q", msg)
			}
		})
	}
}

// badger v4.9.6 under the host with the entry: Open, Set with SyncWrites,
// Close, reopen and Get work, and the same seed gives the same trace twice.
// Without the entry the same guest dies at its first memtable with ristretto's
// ENOSYS ("Not implemented on wasip1"), which is why the entry exists although
// ristretto builds for wasip1 as upstream ships it.
func TestRistrettoBadgerUnderHost(t *testing.T) {
	wasm := badgerBuild(t, false)
	a, b := badgerRun(t, wasm, 1), badgerRun(t, wasm, 1)
	if a.TraceHash != b.TraceHash || string(a.Trace) != string(b.Trace) {
		t.Fatalf("two runs of seed 1 differ: %s vs %s", a.TraceHash, b.TraceHash)
	}
	t.Logf("seed 1 trace_sha256 %s", a.TraceHash)
	if got, want := strings.Join(xsysLines(a.Trace), "\n"), "GET a=1\nREADY\nDONE"; got != want {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", got, want, tail(a.Trace, 40))
	}
	old := badgerRun(t, badgerBuild(t, true), 1)
	if !strings.Contains(string(old.Trace), "Not implemented on wasip1") || strings.Contains(string(old.Trace), "READY") {
		t.Fatalf("without the entry the guest did not fail on ristretto's ENOSYS:\n%s", tail(old.Trace, 20))
	}
}

// What survives a crash is what the mapping registry's durability says
// (host/MMAP.md): a power loss keeps the write SyncWrites msynced (b) and
// loses the one nothing synced (c); a kill -9 keeps both, because the page
// cache survives. Both databases open again after either.
func TestRistrettoBadgerCrash(t *testing.T) {
	wasm := badgerBuild(t, false)
	for _, tc := range []struct {
		name  string
		power bool
		want  string
	}{
		{"power-loss", true, "GOT a=1 b=2 c=missing"},
		{"kill", false, "GOT a=1 b=2 c=3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := badgerRun(t, wasm, 1, host.Kill{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: tc.power})
			want := "GET a=1\nREADY\n" + tc.want + "\nDONE"
			if got := strings.Join(xsysLines(r.Trace), "\n"); got != want {
				t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", got, want, tail(r.Trace, 40))
			}
		})
	}
}

// zGuest calls ristretto's z mapping functions directly and prints each
// result: a store through a writable mapping shows in the file after Msync
// and in a read-only mapping of another fd, and the error paths answer as
// the overlay's comments say Linux does.
const zGuest = `package main

import (
	"fmt"
	"os"

	"github.com/dgraph-io/ristretto/v2/z"
)

func say(what string, err error) { fmt.Printf("%s %v\n", what, err) }

func main() {
	f, err := os.OpenFile("/f", os.O_RDWR|os.O_CREATE, 0o644)
	say("create", err)
	say("truncate", f.Truncate(8192))
	_, err = z.Mmap(f, true, 0)
	say("mmap-size0", err)
	b, err := z.Mmap(f, true, 8192)
	say("mmap", err)
	if err != nil {
		return
	}
	b[0], b[4096] = 'x', 'y'
	say("msync", z.Msync(b))
	say("msync-page1", z.Msync(b[4096:]))
	say("msync-unaligned", z.Msync(b[1:]))
	say("msync-empty", z.Msync(nil))
	say("madvise", z.Madvise(b, false))
	ro, err := os.Open("/f")
	say("open-ro", err)
	_, err = z.Mmap(ro, true, 4096)
	say("mmap-ro-writable", err)
	r, err := z.Mmap(ro, false, 4096)
	say("mmap-ro", err)
	fmt.Printf("ro-sees %c\n", r[0])
	say("munmap-prefix", z.Munmap(b[:4096]))
	say("munmap-empty", z.Munmap(nil))
	say("munmap", z.Munmap(b))
	say("munmap-again", z.Munmap(b))
	say("msync-unmapped", z.Msync(b))
	say("munmap-ro", z.Munmap(r))
	got := make([]byte, 1)
	_, err = f.ReadAt(got, 4096)
	say("readat", err)
	fmt.Printf("file-has %c\n", got[0])
	fmt.Println("DONE")
}
`

// ristretto's z functions under the host with the entry: the mapping is
// coherent with the file, and every error path answers its Linux errno.
// Without the entry, mmap is ENOSYS.
func TestRistrettoMmapErrnos(t *testing.T) {
	req := ristrettoPath + " " + ristrettoVer
	r := badgerRun(t, ristrettoGuest(t, req, zGuest, false), 1)
	want := strings.Join([]string{
		"create <nil>", "truncate <nil>",
		"mmap-size0 Invalid argument", "mmap <nil>",
		"msync <nil>", "msync-page1 <nil>", "msync-unaligned Invalid argument", "msync-empty Invalid argument",
		"madvise <nil>", "open-ro <nil>",
		"mmap-ro-writable Permission denied", "mmap-ro <nil>", "ro-sees x",
		"munmap-prefix Invalid argument", "munmap-empty Invalid argument", "munmap <nil>",
		"munmap-again Invalid argument", "msync-unmapped Out of memory", "munmap-ro <nil>",
		"readat <nil>", "file-has y", "DONE",
	}, "\n")
	if got := strings.Join(xsysLines(r.Trace), "\n"); got != want {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", got, want, tail(r.Trace, 40))
	}
	old := badgerRun(t, ristrettoGuest(t, req, zGuest, true), 1)
	if got := xsysLines(old.Trace); len(got) != 4 || got[3] != "mmap Not implemented on wasip1" {
		t.Fatalf("without the entry: %q", got)
	}
}

// subrangeGuest maps two pages, stores to both, msyncs only the second, and
// is cut. After the reboot the file keeps the second page even on a power
// loss: msync of a subrange persists at least that subrange. The first page
// is not asserted: mangosim fsyncs the whole file, stronger than Linux
// (host/MMAP.md).
const subrangeGuest = `package main

import (
	"fmt"
	"os"
	"time"

	"github.com/dgraph-io/ristretto/v2/z"
)

func must(what string, err error) {
	if err != nil {
		fmt.Printf("FAIL %s: %v\n", what, err)
		os.Exit(1)
	}
}

func main() {
	if _, err := os.Stat("/booted"); err == nil {
		got, err := os.ReadFile("/f")
		must("read", err)
		fmt.Printf("AFTER len=%d page1=%d\n", len(got), got[4096])
		return
	}
	f, err := os.OpenFile("/f", os.O_RDWR|os.O_CREATE, 0o644)
	must("create", err)
	must("truncate", f.Truncate(8192))
	must("fsync", f.Sync())
	m, err := os.Create("/booted")
	must("marker", err)
	must("fsync marker", m.Sync())
	d, err := os.Open("/")
	must("open /", err)
	must("fsync /", d.Sync())
	b, err := z.Mmap(f, true, 8192)
	must("mmap", err)
	b[0], b[4096] = 'x', 'y'
	must("msync page1", z.Msync(b[4096:]))
	fmt.Println("READY")
	time.Sleep(time.Second)
}
`

// Msync of a subrange persists it: a power loss keeps the page msynced;
// a kill -9 keeps it too.
func TestRistrettoMsyncSubrange(t *testing.T) {
	wasm := ristrettoGuest(t, ristrettoPath+" "+ristrettoVer, subrangeGuest, false)
	for _, tc := range []struct {
		name  string
		power bool
		want  string
	}{
		{"power-loss", true, "AFTER len=8192 page1=121"},
		{"kill", false, "AFTER len=8192 page1=121"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := badgerRun(t, wasm, 1, host.Kill{Node: 0, At: 500 * time.Millisecond, RestartAt: 600 * time.Millisecond, PowerLoss: tc.power})
			if got := strings.Join(xsysLines(r.Trace), "\n"); got != "READY\n"+tc.want {
				t.Fatalf("guest lines:\n%s\nwant READY and %s\ntrace:\n%s", got, tc.want, tail(r.Trace, 40))
			}
		})
	}
}

const (
	// The v0.x pseudo-version whose z/simd assembly is untagged: badger
	// v3.2011.0 pins it (go.mod: ristretto v0.0.4-0.20201205013540-bafef7527542
	// and DataDog/zstd v1.4.1). From the next pseudo-version on the assembly is
	// search_amd64.s, which wasm never takes, so this entry covers exactly one
	// version.
	simdPath = "github.com/dgraph-io/ristretto"
	simdVer  = "v0.0.4-0.20201205013540-bafef7527542"
)

// simdEntry is the index of the v0.x simd entry in compat.Modules.
func simdEntry(t *testing.T) int {
	t.Helper()
	for i := range compat.Modules {
		if compat.Modules[i].Path == simdPath && compat.Modules[i].Version == simdVer {
			return i
		}
	}
	t.Fatal("no ristretto v0.x simd entry")
	return -1
}

// simdGuest asks z/simd's Search for the answers the amd64 assembly gives and
// the entry's pure-Go Search must give too: the first index i with
// xs[i] >= k, halved; len/2 when there is none; Naive's under 8.
const simdGuest = `package main

import (
	"fmt"

	"github.com/dgraph-io/ristretto/z/simd"
)

func main() {
	xs := []uint64{0, 2, 4, 6, 8, 10, 12, 14, 16, 18, 20, 22, 24, 26, 28, 30}
	fmt.Println("first16", simd.Search(xs, 16))
	fmt.Println("none16", simd.Search(xs, 31))
	fmt.Println("zero16", simd.Search(xs, 0))
	fmt.Println("small", simd.Search([]uint64{0, 2, 4, 6}, 100))
	fmt.Println("DONE")
}
`

// The v0.x simd entry: one retag entry whose three retags (the untagged
// assembly, its bodyless stub, and z's empty rtutil.s, whose retag keeps asm
// out of the guest layout's package directory) and one add (the pure-Go
// Search) make the overlay build z/simd — and with it z — for wasip1; the
// build itself is TestX7EntriesBuild's. This test pins the entry's shape,
// sees the retags' constraint land in the overlay, and plants each retag
// dropped (the guest build fails again, the copies one too where the file
// would break it) and each pin wrong (the entry refuses).
func TestRistrettoSimdEntry(t *testing.T) {
	m := compat.Modules[simdEntry(t)]
	if m.Kind != "retag" || m.AnyVersion || len(m.Add) != 1 || m.Add[0] != "z/simd/search_wasip1.go" || m.Replace != nil || m.Pin != nil || !slices.Contains(m.Census, "dgraph-io/badger") {
		t.Errorf("entry %+v", m)
	}
	keys := slices.Sorted(maps.Keys(m.Retag))
	if strings.Join(keys, " ") != "z/rtutil.s z/simd/search.s z/simd/stub_search.go" {
		t.Fatalf("Retag %v", keys)
	}
	for _, k := range keys {
		if m.Retag[k].Line != "" {
			t.Errorf("retag %s names a constraint line %q; upstream's file has none", k, m.Retag[k].Line)
		}
		if _, err := os.Stat(filepath.Join("_overlay", simdPath+"@"+simdVer, filepath.FromSlash(m.Add[0]))); err != nil {
			t.Errorf("overlay file: %v", err)
		}
	}
	// The rest of what an entry must do — upstream z fails with the assembler's
	// "unrecognized instruction", Prepare applies exactly this entry and only
	// it, z builds with the overlay in the copies and the VirtualRoot layouts,
	// and go.mod/go.sum are untouched — is TestX7EntriesBuild's, which builds
	// this entry (Kind "retag") like every other.
	dir := x7Module(t, simdPath, simdVer, simdPath+"/z")
	p := compat.Prepare(goCmd, dir, "", t.TempDir())
	if ap := pinned(p.Applied); p.Note != "" || len(ap) != 1 || ap[0] != &compat.Modules[simdEntry(t)] {
		t.Fatalf("Prepare: %+v", p)
	}
	// The retags landed: the overlay's copy of each retagged file carries the
	// prepended constraint.
	b, err := os.ReadFile(p.Build.Overlay)
	if err != nil {
		t.Fatal(err)
	}
	var ov struct{ Replace map[string]string }
	if err := json.Unmarshal(b, &ov); err != nil {
		t.Fatal(err)
	}
	retagged := 0
	for from, to := range ov.Replace {
		for _, k := range keys {
			if !strings.HasSuffix(filepath.ToSlash(from), simdPath+"@"+simdVer+"/"+k) {
				continue
			}
			retagged++
			got, _ := os.ReadFile(to)
			if !strings.HasPrefix(string(got), "//go:build !wasip1\n") {
				t.Errorf("%s is mapped to %s, which does not start with the prepended constraint:\n%.80s", k, to, got)
			}
		}
	}
	if retagged != 3 {
		t.Errorf("%d of the three retagged files in the overlay:\n%s", retagged, b)
	}
	// Each retag dropped (the mutant of its own kind: the pin is fine, the
	// edit is not there) fails the build again, in the layout its file
	// breaks, and the entry refuses a wrong upstream file for each. The two
	// z/simd files break every layout (the assembler rejects search.s's amd64
	// instructions; the stub redeclares the added Search), so the copies
	// build fails too. z/rtutil.s is empty and assembles for wasm: the copies
	// build still succeeds without its retag, and the guest build fails,
	// where the go command runs asm in a package directory that is not on
	// disk (SPEC, Non-goals) — the layout `mangosim build -o` hands to go.
	saved := compat.Modules[simdEntry(t)]
	t.Cleanup(func() { compat.Modules[simdEntry(t)] = saved })
	for _, k := range keys {
		for _, mc := range []string{"dropped", "wrong sha"} {
			t.Run(k+" "+mc, func(t *testing.T) {
				bad := saved
				bad.Retag = map[string]compat.Retag{}
				for k2, v := range saved.Retag {
					bad.Retag[k2] = v
				}
				switch mc {
				case "dropped":
					delete(bad.Retag, k)
				case "wrong sha":
					v := bad.Retag[k]
					v.SHA256 = strings.Repeat("0", 64)
					bad.Retag[k] = v
				}
				compat.Modules[simdEntry(t)] = bad
				defer func() { compat.Modules[simdEntry(t)] = saved }()
				p := compat.Prepare(goCmd, dir, "", t.TempDir())
				if mc == "wrong sha" {
					if len(pinned(p.Applied)) != 0 || !strings.Contains(p.Note, "upstream sha256") || !strings.Contains(p.Note, k) {
						t.Fatalf("Prepare: applied %d, note %q", len(pinned(p.Applied)), p.Note)
					}
					return
				}
				if p.Note != "" || len(pinned(p.Applied)) != 1 {
					t.Fatalf("Prepare with %s dropped: %+v", k, p)
				}
				_, copiesErr := wasip1(dir, p.Flags(), simdPath+"/z")
				if k != "z/rtutil.s" && copiesErr == nil {
					t.Errorf("z builds with the %s retag dropped", k)
				}
				if k == "z/rtutil.s" && copiesErr != nil {
					t.Errorf("the copies build fails with the %s retag dropped: %v", k, copiesErr)
				}
				g := compat.PrepareGuest(goCmd, dir, "", t.TempDir())
				if g.Note != "" {
					t.Fatalf("PrepareGuest with %s dropped: %+v", k, g)
				}
				if _, err := wasip1(dir, g.Flags(), simdPath+"/z"); err == nil {
					t.Errorf("z builds with the %s retag dropped in the guest layout", k)
				}
			})
		}
	}
}

// z/simd's Search under the host: the entry's pure-Go Search answers as the
// amd64 assembly it stands in for, on the entry's own probe module, in a
// guest built through PrepareGuest.
func TestRistrettoSimdUnderHost(t *testing.T) {
	skipShort(t)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module probe\n\ngo 1.24\n\nrequire " + simdPath + " " + simdVer + "\n",
		"main.go": simdGuest,
	})
	goRun(t, dir, "mod", "tidy")
	p := compat.PrepareGuest(goCmd, dir, "", filepath.Join(t.TempDir(), "out"))
	if ap := pinned(p.Applied); p.Note != "" || len(ap) != 1 || ap[0] != &compat.Modules[simdEntry(t)] {
		t.Fatalf("PrepareGuest: %+v", p)
	}
	wasm := trimBuild(t, dir, p.Flags(), ".")
	r, err := host.Run(wasm, host.Config{RunSpec: host.RunSpec{Seed: 1, Nodes: 1, StopAt: 3 * time.Second, Net: host.DefaultNet()}})
	if err != nil {
		t.Fatal(err)
	}
	want := "first16 4\nnone16 8\nzero16 0\nsmall 2\nDONE"
	if got := strings.Join(xsysLines(r.Trace), "\n"); got != want {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", got, want, tail(r.Trace, 40))
	}
}
