package compat_test

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

const (
	pebblePath = "github.com/cockroachdb/pebble/v2"
	pebbleVer  = "v2.1.7"
	procfsPath = "github.com/prometheus/procfs"
	procfsVer  = "v0.10.1" // the version pebble/v2 v2.1.7 requires
)

// pebbleEntry is the index in compat.Modules of the entry for path@version.
func pebbleEntry(t *testing.T, path, version string) int {
	t.Helper()
	for i := range compat.Modules {
		if compat.Modules[i].Path == path && compat.Modules[i].Version == version {
			return i
		}
	}
	t.Fatalf("no entry for %s@%s", path, version)
	return -1
}

// pebbleGuest opens /db on vfs.Default (the os package on the mangosim disk).
// First boot: it holds an flock on /db/LOCK through another open file and
// checks that pebble.Open fails with EAGAIN (the flock route of
// file_lock_wasip1.go), releases it, writes and syncs /booted, then writes
// k0000..k0999 with pebble.Sync, 1 ms apart (so that a kill lands among
// them even if a sync took no virtual time), printing ACK i after every
// 100th, closes,
// reopens and reads them back (GET n=), checks that memtable flushes left
// sstables (SST true), and links a file with
// vfs.LinkOrCopy, which falls back to a copy on the host's EXDEV. A boot
// that finds /booted is after a crash: it reopens and prints how many keys
// k0000.. survived in a row with their values (GOT n=).
const pebbleGuest = `package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/cockroachdb/pebble/v2/vfs"
	"golang.org/x/sys/unix"
)

func must(step string, err error) {
	if err != nil {
		fmt.Println("ERR", step, err)
		os.Exit(1)
	}
}

func open() *pebble.DB {
	db, err := pebble.Open("/db", &pebble.Options{FS: vfs.Default, MemTableSize: 256 << 10, L0CompactionThreshold: 2})
	must("open", err)
	return db
}

func key(i int) []byte { return []byte(fmt.Sprintf("k%04d", i)) }
func val(i int) []byte { return []byte(fmt.Sprintf("v%04d-%01000d", i, i)) }

// count is how many keys k0000.. are present in a row with their values.
func count(db *pebble.DB) int {
	n := 0
	for ; ; n++ {
		v, c, err := db.Get(key(n))
		if errors.Is(err, pebble.ErrNotFound) {
			return n
		}
		must("get", err)
		ok := string(v) == string(val(n))
		c.Close()
		if !ok {
			fmt.Println("BADVAL", n)
			return n
		}
	}
}

func syncDir(name string) {
	d, err := os.Open(name)
	must("opendir", err)
	must("syncdir", d.Sync())
	d.Close()
}

func main() {
	if _, err := os.Stat("/booted"); err == nil {
		db := open()
		fmt.Printf("GOT n=%d\n", count(db))
		must("close", db.Close())
		return
	}
	must("mkdir", os.MkdirAll("/db", 0o755))
	f, err := os.Create("/db/LOCK")
	must("lockfile", err)
	must("flock", unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB))
	_, err = pebble.Open("/db", &pebble.Options{FS: vfs.Default})
	fmt.Println("LOCKED", errors.Is(err, syscall.EAGAIN))
	f.Close()

	b, err := os.Create("/booted")
	must("booted", err)
	must("syncbooted", b.Sync())
	b.Close()
	syncDir("/")

	db := open()
	for i := 0; i < 1000; i++ {
		must("set", db.Set(key(i), val(i), pebble.Sync))
		time.Sleep(time.Millisecond)
		if i%100 == 99 {
			fmt.Println("ACK", i)
		}
	}
	must("close", db.Close())
	db = open()
	fmt.Printf("GET n=%d\n", count(db))
	must("close2", db.Close())
	ents, err := os.ReadDir("/db")
	must("readdir", err)
	sst := 0
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".sst") {
			sst++
		}
	}
	fmt.Println("SST", sst > 0)

	x, err := os.Create("/db/x")
	must("x", err)
	_, err = io.WriteString(x, "linked")
	must("writex", err)
	x.Close()
	err = os.Link("/db/x", "/db/y")
	fmt.Println("LINK", errors.Is(err, syscall.EXDEV))
	must("linkorcopy", vfs.LinkOrCopy(vfs.Default, "/db/x", "/db/y"))
	y, err := os.ReadFile("/db/y")
	must("ready", err)
	fmt.Printf("COPY %s\n", y)
	fmt.Println("NOSPACE", vfs.IsNoSpaceError(syscall.ENOSPC), vfs.IsNoSpaceError(syscall.EIO))
	fmt.Println("DONE")
}
`

// pebbleProg is one guest source built once, shared by the tests that run it.
type pebbleProg struct {
	once sync.Once
	wasm []byte
	src  string
}

var (
	pebbleMain   = &pebbleProg{src: pebbleGuest}
	pebbleSyncTo = &pebbleProg{src: pebbleSyncToGuest}
)

// pebbleBuild is pebbleGuest against pebble/v2 v2.1.7 through
// compat.PrepareGuest, the path mangosim build -o uses, built once.
func pebbleBuild(t *testing.T) []byte { return pebbleMain.build(t) }

func (g *pebbleProg) build(t *testing.T) []byte {
	t.Helper()
	if testing.Short() {
		t.Skip("builds pebble for wasip1 and runs it under the host")
	}
	g.once.Do(func() {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{
			"go.mod":  "module probe\n\ngo 1.24\n\nrequire " + pebblePath + " " + pebbleVer + "\n",
			"main.go": g.src,
		})
		goRun(t, dir, "mod", "tidy")
		p := compat.PrepareGuest(goCmd, dir, "", filepath.Join(t.TempDir(), "out"))
		// pebble's build list holds logrus v1.9.0 and go-kit/log v0.2.1 too,
		// whose own entries apply.
		got := pebbleApplied(p)
		if want := []string{pebblePath + "@" + pebbleVer, procfsPath + "@" + procfsVer}; p.Note != "" || !slices.Equal(got, want) {
			t.Fatalf("PrepareGuest: applied %v, want %v; note %q, skipped %+v", got, want, p.Note, p.Skipped)
		}
		cgSkipped(t, p)
		g.wasm = trimBuild(t, dir, p.Flags(), ".")
	})
	if g.wasm == nil {
		t.Fatal("the pebble guest did not build")
	}
	return g.wasm
}

// pebbleApplied is the pebble and procfs entries p applied, sorted.
func pebbleApplied(p compat.Prep) []string {
	var got []string
	for _, m := range pinned(p.Applied) {
		if m.Path == pebblePath || m.Path == procfsPath {
			got = append(got, m.Path+"@"+m.Version)
		}
	}
	slices.Sort(got)
	return got
}

// cgSkipped fails unless p's only skip is client_golang, at pebble's version
// against the reach fix F entry's: pebble/v2's build list holds client_golang
// v1.16.0, the entry serves v1.21.0, so Prepare reports the version as
// unsupported and goes on. Any other skip is a finding.
func cgSkipped(t *testing.T, p compat.Prep) {
	t.Helper()
	n := 0
	for _, s := range p.Skipped {
		if s.Path != cgPath {
			t.Errorf("unexpected skip %+v", s)
			continue
		}
		if s.Version != "v1.16.0" || s.Supported != "v1.21.0" {
			t.Errorf("client_golang skip %+v, want v1.16.0 against v1.21.0", s)
			continue
		}
		n++
	}
	if n != 1 {
		t.Errorf("client_golang skipped %d times, want once: %+v", n, p.Skipped)
	}
}

func pebbleRun(t *testing.T, wasm []byte, seed uint64, kills ...host.Kill) *host.Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	r, err := host.Run(wasm, host.Config{
		RunSpec: host.RunSpec{
			Seed:   seed,
			Nodes:  1,
			StopAt: 20 * time.Second,
			Net:    host.DefaultNet(),
			Kills:  kills,
			Disk:   disk.Mode{FS: disk.FSExt4, FsyncLat: time.Millisecond},
		},
		Harness: host.Harness{
			Ctx: ctx,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The two entries' shape: pebble adds its five files, pins the three
// upstream files they copy plus rawalloc_64bit.go and retags
// file_lock_generic.go; procfs adds one file, pins its original and retags
// fs_statfs_type.go. Every Add file is in _overlay and says it is ours.
func TestPebbleEntries(t *testing.T) {
	for _, tc := range []struct {
		path, ver, kind  string
		add, pin, retags string
	}{
		{pebblePath, pebbleVer, "add",
			"internal/rawalloc/rawalloc_wasm.go vfs/default_wasip1.go vfs/disk_usage_wasip1.go vfs/errors_wasip1.go vfs/file_lock_wasip1.go",
			"internal/rawalloc/rawalloc_64bit.go vfs/default_unix.go vfs/errors_unix.go vfs/file_lock_unix.go",
			"vfs/file_lock_generic.go"},
		{procfsPath, procfsVer, "retag", "fs_statfs_wasip1.go", "fs_statfs_notype.go", "fs_statfs_type.go"},
	} {
		m := compat.Modules[pebbleEntry(t, tc.path, tc.ver)]
		add := slices.Sorted(slices.Values(m.Add))
		var pin, retag []string
		for k := range m.Pin {
			pin = append(pin, k)
		}
		for k := range m.Retag {
			retag = append(retag, k)
		}
		slices.Sort(pin)
		slices.Sort(retag)
		if m.Kind != tc.kind || m.AnyVersion || m.Share != "" || len(m.Replace) != 0 || !slices.Contains(m.Census, "cockroachdb/pebble") ||
			strings.Join(add, " ") != tc.add || strings.Join(pin, " ") != tc.pin || strings.Join(retag, " ") != tc.retags {
			t.Errorf("%s entry %+v", tc.path, m)
		}
		for _, f := range m.Add {
			b, err := os.ReadFile(filepath.Join("_overlay", tc.path+"@"+tc.ver, filepath.FromSlash(f)))
			if err != nil || !strings.Contains(string(b), "mangosim build overlay") {
				t.Errorf("overlay file %s: %v", f, err)
			}
		}
	}
}

// Both entries apply in both layouts and map each Add file and each
// retagged file to ours; a changed upstream file (each Pin and each Retag
// sha in turn) refuses the entry: Prepare applies none of it and says which
// file, and Explain says why the package still fails.
func TestPebblePinMismatchRefused(t *testing.T) {
	dir := x7Module(t, pebblePath, pebbleVer, pebblePath)
	for name, prep := range map[string]func(string, string, string, string) compat.Prep{"Prepare": compat.Prepare, "PrepareGuest": compat.PrepareGuest} {
		p := prep(goCmd, dir, "", t.TempDir())
		if got := pebbleApplied(p); p.Note != "" || len(got) != 2 {
			t.Fatalf("%s: %+v", name, p)
		}
		cgSkipped(t, p)
		b, err := os.ReadFile(p.Build.Overlay)
		if err != nil {
			t.Fatal(err)
		}
		var ov struct{ Replace map[string]string }
		if err := json.Unmarshal(b, &ov); err != nil {
			t.Fatal(err)
		}
		for _, mod := range []struct{ path, ver string }{{pebblePath, pebbleVer}, {procfsPath, procfsVer}} {
			m := compat.Modules[pebbleEntry(t, mod.path, mod.ver)]
			files := slices.Clone(m.Add)
			for k := range m.Retag {
				files = append(files, k)
			}
			for _, f := range files {
				n := 0
				for from, to := range ov.Replace {
					if strings.HasSuffix(filepath.ToSlash(from), mod.path+"@"+mod.ver+"/"+f) {
						n++
						got, _ := os.ReadFile(to)
						if _, retagged := m.Retag[f]; retagged && !strings.Contains(string(got), "&& !wasip1\n") ||
							!retagged && !strings.Contains(string(got), "mangosim build overlay") {
							t.Errorf("%s: %s is mapped to %s, which is not ours", name, from, to)
						}
					}
				}
				if n != 1 {
					t.Errorf("%s: %s@%s %s in the overlay %d times", name, mod.path, mod.ver, f, n)
				}
			}
		}
	}
	for _, mod := range []struct{ path, ver, pkg string }{{pebblePath, pebbleVer, pebblePath + "/vfs"}, {procfsPath, procfsVer, procfsPath}} {
		i := pebbleEntry(t, mod.path, mod.ver)
		saved := compat.Modules[i]
		t.Cleanup(func() { compat.Modules[i] = saved })
		var pins []string
		for k := range saved.Pin {
			pins = append(pins, "pin "+k)
		}
		for k := range saved.Retag {
			pins = append(pins, "retag "+k)
		}
		for _, which := range pins {
			t.Run(mod.path+"/"+which, func(t *testing.T) {
				bad := saved
				bad.Pin, bad.Retag = maps.Clone(saved.Pin), maps.Clone(saved.Retag)
				kind, k, _ := strings.Cut(which, " ")
				if kind == "pin" {
					bad.Pin[k] = strings.Repeat("0", 64)
				} else {
					r := bad.Retag[k]
					r.SHA256 = strings.Repeat("0", 64)
					bad.Retag[k] = r
				}
				compat.Modules[i] = bad
				defer func() { compat.Modules[i] = saved }()
				p := compat.Prepare(goCmd, dir, "", t.TempDir())
				for _, a := range p.Applied {
					if a.Path == mod.path {
						t.Errorf("applied with a wrong %s", which)
					}
				}
				if !strings.Contains(p.Note, "upstream sha256") || !strings.Contains(p.Note, k) {
					t.Errorf("Prepare note %q", p.Note)
				}
				if msg := p.Explain(mod.pkg); !strings.Contains(msg, "not applied") || !strings.Contains(msg, "upstream sha256") {
					t.Errorf("Explain: %q", msg)
				}
			})
		}
	}
}

// pebbleSyncToGuest reaches the overlay's SyncTo: a WAL with WALBytesPerSync
// 64 KB and 1 KB values written with pebble.NoSync, 1 ms apart, so no commit
// syncs. pebble's syncingFile calls SyncTo (vfs/syncing_file.go, maybeSync)
// only once a WAL file holds more than 1 MB + WALBytesPerSync past its synced
// offset, and the overlay's SyncTo is a full fsync (see TestPebbleSyncTo for
// the arithmetic). The memtables start
// at 256 KB and double (open.go initialMemTableSize, db.go), so the WAL rotates
// at keys 248, 745, 1741 and 3735 and each rotation closes, and so syncs, the
// old WAL: that is the only durability a no-op SyncTo leaves. A spy FS counts
// the SyncTo calls that reach the overlay on a WAL (.log) file.
//
// It prints, in order: WAL <num> key=<i> when pebble creates a WAL (the key
// being written), SYNCTO key=<i> len=<n> after a WAL's SyncTo returns (the
// key being written and the file offset asked), and WROTE i after every 100th
// key. It never closes. A boot that finds /booted prints how many keys
// k0000.. survived in a row (GOT n=).
const pebbleSyncToGuest = `package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cockroachdb/pebble/v2"
	"github.com/cockroachdb/pebble/v2/vfs"
)

// cur is the index of the key being written.
var cur atomic.Int64

// spyFS counts the SyncTo calls on WAL files; it passes everything on.
type spyFS struct{ vfs.FS }

type spyFile struct{ vfs.File }

func (f spyFile) SyncTo(n int64) (bool, error) {
	full, err := f.File.SyncTo(n)
	if err == nil {
		fmt.Printf("SYNCTO key=%d len=%d\n", cur.Load(), n)
	}
	return full, err
}

func (s spyFS) wrap(name string, f vfs.File, err error) (vfs.File, error) {
	if err != nil || !strings.HasSuffix(name, ".log") {
		return f, err
	}
	return spyFile{f}, nil
}

func (s spyFS) Create(name string, c vfs.DiskWriteCategory) (vfs.File, error) {
	f, err := s.FS.Create(name, c)
	return s.wrap(name, f, err)
}

func (s spyFS) ReuseForWrite(old, name string, c vfs.DiskWriteCategory) (vfs.File, error) {
	f, err := s.FS.ReuseForWrite(old, name, c)
	return s.wrap(name, f, err)
}

func must(step string, err error) {
	if err != nil {
		fmt.Println("ERR", step, err)
		os.Exit(1)
	}
}

func open() *pebble.DB {
	db, err := pebble.Open("/db", &pebble.Options{
		FS: spyFS{vfs.Default}, MemTableSize: 8 << 20, WALBytesPerSync: 64 << 10,
		EventListener: &pebble.EventListener{WALCreated: func(i pebble.WALCreateInfo) {
			fmt.Printf("WAL %d key=%d\n", i.FileNum, cur.Load())
		}},
	})
	must("open", err)
	return db
}

func key(i int) []byte { return []byte(fmt.Sprintf("k%04d", i)) }
func val(i int) []byte { return []byte(fmt.Sprintf("v%04d-%01000d", i, i)) }

func main() {
	if _, err := os.Stat("/booted"); err == nil {
		db := open()
		n := 0
		for ; ; n++ {
			v, c, err := db.Get(key(n))
			if errors.Is(err, pebble.ErrNotFound) {
				break
			}
			must("get", err)
			ok := string(v) == string(val(n))
			c.Close()
			if !ok {
				fmt.Println("BADVAL", n)
				break
			}
		}
		fmt.Printf("GOT n=%d\n", n)
		return
	}
	must("mkdir", os.MkdirAll("/db", 0o755))
	b, err := os.Create("/booted")
	must("booted", err)
	must("syncbooted", b.Sync())
	b.Close()
	d, err := os.Open("/")
	must("opendir", err)
	must("syncdir", d.Sync())
	d.Close()

	db := open()
	for i := 0; i < 6000; i++ {
		cur.Store(int64(i))
		must("set", db.Set(key(i), val(i), pebble.NoSync))
		time.Sleep(time.Millisecond)
		if i%100 == 99 {
			fmt.Println("WROTE", i)
		}
	}
	time.Sleep(time.Hour)
}
`

var (
	reAck       = regexp.MustCompile(`(?m)\| ACK (\d+)$`)
	reWrote     = regexp.MustCompile(`(?m)\| WROTE (\d+)$`)
	reSyncTo    = regexp.MustCompile(`(?m)\| SYNCTO key=(\d+) len=(\d+)$`)
	reWAL       = regexp.MustCompile(`(?m)\| WAL (\d+) key=(\d+)$`)
	rePebbleLog = regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d `)
)

// pebbleLines are the guest's own lines, without pebble's log lines.
func pebbleLines(tr []byte) []string {
	var out []string
	for _, l := range xsysLines(tr) {
		if !rePebbleLog.MatchString(l) {
			out = append(out, l)
		}
	}
	return out
}

// pebble/v2 v2.1.7 under the host (-fs ext4, 1 ms fsyncs): the flock route
// makes Open fail with EAGAIN while another open file holds /db/LOCK; 1000
// Sync writes, a close and a reopen read back all 1000; the host's EXDEV
// for a hard link sends vfs.LinkOrCopy to its copy; IsNoSpaceError knows
// ENOSPC. The same seed gives the same trace twice.
func TestPebbleUnderHost(t *testing.T) {
	wasm := pebbleBuild(t)
	a, b := pebbleRun(t, wasm, 1), pebbleRun(t, wasm, 1)
	if a.TraceHash != b.TraceHash || string(a.Trace) != string(b.Trace) {
		t.Fatalf("two runs of seed 1 differ: %s vs %s", a.TraceHash, b.TraceHash)
	}
	t.Logf("seed 1 trace_sha256 %s", a.TraceHash)
	want := "LOCKED true\nACK 99\nACK 199\nACK 299\nACK 399\nACK 499\nACK 599\nACK 699\nACK 799\nACK 899\nACK 999\n" +
		"GET n=1000\nSST true\nLINK true\nCOPY linked\nNOSPACE true false\nDONE"
	if got := strings.Join(pebbleLines(a.Trace), "\n"); got != want {
		t.Fatalf("guest lines:\n%s\nwant:\n%s\ntrace:\n%s", got, want, tail(a.Trace, 40))
	}
}

// A power loss while the guest writes (ext4, every write synced): every key
// acknowledged before the crash is there after the restart, in a row with
// its value. A kill -9 keeps them too. This is the durability the
// SyncData-as-fsync route gives (a no-op SyncData loses them). Every write is
// synced by its own commit, so this never reaches SyncTo: TestPebbleSyncTo
// does.
func TestPebbleCrash(t *testing.T) {
	wasm := pebbleBuild(t)
	for _, tc := range []struct {
		name  string
		power bool
	}{{"power-loss", true}, {"kill", false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := pebbleRun(t, wasm, 1, host.Kill{Node: 0, At: 400 * time.Millisecond, RestartAt: 500 * time.Millisecond, PowerLoss: tc.power})
			acked := -1
			for _, m := range reAck.FindAllSubmatch(r.Trace, -1) {
				acked, _ = strconv.Atoi(string(m[1]))
			}
			lines := pebbleLines(r.Trace)
			if acked < 99 || acked == 999 || len(lines) == 0 {
				t.Fatalf("the kill did not land while the guest wrote (last ACK %d):\n%s", acked, tail(r.Trace, 40))
			}
			last := lines[len(lines)-1]
			n, err := strconv.Atoi(strings.TrimPrefix(last, "GOT n="))
			if !strings.HasPrefix(last, "GOT n=") || err != nil || n <= acked {
				t.Fatalf("after the crash %q; want GOT n= over the last ACK %d:\n%s", last, acked, tail(r.Trace, 40))
			}
			t.Logf("last ACK %d, GOT n=%d", acked, n)
		})
	}
}

// pebble reaches the overlay's SyncTo from a WAL with WALBytesPerSync set.
// A power loss keeps what the last SyncTo made durable; a SyncTo that returns
// true without an fsync keeps only what the last WAL rotation made durable
// (a rotation closes, and so syncs, the old WAL). TestPebbleCrash does not
// reach this path: its commits sync.
//
// The loss bound, from pebble v2.1.7's parameters and the guest's records:
//   - a record is about 1038 B (1006 B value, 5 B key, 12 B batch header, a
//     few bytes of op and varints, 7 B WAL chunk header; measured: a WAL of
//     1072 keys is 1113099 B).
//   - syncingFile.maybeSync asks SyncTo(offset - 1 MiB, 4 KiB aligned) once
//     that is 64 KiB (WALBytesPerSync) past syncOffset, so a WAL's first
//     SyncTo comes when it holds 1 MiB + 64 KiB = 1114112 B, 1073 keys. The
//     overlay's SyncTo is a full fsync that returns fullSync true, so
//     everything written up to the call is durable and syncOffset jumps to the
//     whole offset: the next SyncTo is another ~1073 keys on, not 64 KiB on.
//   - memtables start at 256 KB and double (open.go initialMemTableSize), so
//     the WAL rotates at keys 248, 745, 1741 and 3735 (measured: WALs 000002,
//     4, 5, 6 replay 248, 497, 997, 1994 keys; the next would be ~3990 keys
//     long, past the 6000 the guest writes). A rotation closes, and so syncs,
//     the old WAL. The WAL from 1741 gets its one SyncTo at key ~2813 and the
//     WAL from 3735 at key ~4807 (its second would be at ~5880). The guest
//     writes about 1 key/ms.
//   - so a kill in key range [2813, 3735) or [4807, 5880), about 2.9 to 3.8 s
//     and 4.9 to 5.9 s, keeps every key up to the last SyncTo (losing the up
//     to ~1073 keys since it), while the no-op SyncTo keeps only up to the
//     rotation key, so it loses everything since the rotation, more than 1073
//     keys, and n falls below the key of the last SyncTo. A kill between the
//     windows, such as 2 s (key ~1940, 200 keys into the WAL from 1741) or 4 s
//     (key ~3880, 145 keys into the WAL from 3735), is before that WAL's first
//     SyncTo: real code and the no-op both keep up to the rotation key, so the
//     two do not separate. 3.5 s (key ~3400) and 5.5 s (key ~5300) sit
//     mid-window, not on its edge.
//
// The test needs the kill to have landed after a SyncTo on the WAL that was
// current: it reads the guest's WAL and SYNCTO lines and fails with
// "precondition not met" if no SyncTo on the current WAL came before the kill,
// so a shifted pace cannot make it pass vacuously. It then wants n at least
// the key being written at the last SyncTo (that key's record was in the file
// when the fsync ran, so the SyncTo made keys 0..key durable).
func TestPebbleSyncTo(t *testing.T) {
	wasm := pebbleSyncTo.build(t)
	for _, tc := range []struct {
		seed uint64
		at   time.Duration
	}{{1, 3500 * time.Millisecond}, {1, 5500 * time.Millisecond}, {2, 5500 * time.Millisecond}} {
		t.Run(strconv.FormatUint(tc.seed, 10)+"/"+tc.at.String(), func(t *testing.T) {
			r := pebbleRun(t, wasm, tc.seed, host.Kill{Node: 0, At: tc.at, RestartAt: tc.at + 100*time.Millisecond, PowerLoss: true})
			lines := pebbleLines(r.Trace)
			if len(lines) == 0 {
				t.Fatalf("no guest lines:\n%s", tail(r.Trace, 40))
			}
			last := lines[len(lines)-1]
			n, err := strconv.Atoi(strings.TrimPrefix(last, "GOT n="))
			if !strings.HasPrefix(last, "GOT n=") || err != nil {
				t.Fatalf("after the power loss %q; want GOT n=:\n%s", last, tail(r.Trace, 40))
			}
			wrote := -1
			for _, m := range reWrote.FindAllSubmatch(r.Trace, -1) {
				wrote, _ = strconv.Atoi(string(m[1]))
			}
			if wrote < 1000 || wrote >= 5999 {
				t.Fatalf("the power loss did not land while the guest wrote (last WROTE %d):\n%s", wrote, tail(r.Trace, 40))
			}
			// Where the last WAL was created before the kill (the trace up to the
			// restart's spawn line), and the SyncTo calls after it.
			pre := r.Trace
			if i := bytes.Index(pre, []byte(" n0.1  spawn")); i >= 0 {
				pre = pre[:i]
			}
			walAt, walKey := -1, -1
			for _, m := range reWAL.FindAllSubmatchIndex(pre, -1) {
				walAt = m[0]
				walKey, _ = strconv.Atoi(string(pre[m[4]:m[5]]))
			}
			syncAt, syncKey, syncLen, syncs := -1, -1, 0, 0
			for _, m := range reSyncTo.FindAllSubmatchIndex(pre, -1) {
				if m[0] > walAt {
					syncs++
				}
				syncAt = m[0]
				syncKey, _ = strconv.Atoi(string(pre[m[2]:m[3]]))
				syncLen, _ = strconv.Atoi(string(pre[m[4]:m[5]]))
			}
			t.Logf("last WROTE %d, GOT n=%d, lost %d; the WAL current at the kill (from key %d) had %d SyncTo calls, the last at key %d offset %d",
				wrote, n, wrote-n, walKey, syncs, syncKey, syncLen)
			if walAt < 0 || syncAt < walAt {
				t.Fatalf("precondition not met: no SyncTo reached the overlay on the WAL current at the kill (WAL from key %d, last WROTE %d); the kill is before that WAL's first SyncTo, so real code and a no-op SyncTo cannot be told apart:\n%s",
					walKey, wrote, tail(r.Trace, 40))
			}
			// The last WROTE is up to 100 keys behind the guest.
			if n > wrote+100 {
				t.Errorf("GOT n=%d is more than was written (WROTE %d)", n, wrote)
			}
			if n < syncKey {
				t.Errorf("GOT n=%d: the last SyncTo (key %d, offset %d, WAL from key %d) did not make the keys up to it durable", n, syncKey, syncLen, walKey)
			}
		})
	}
}
