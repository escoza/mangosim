package host

import (
	"bytes"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/goenv"
	"go.escoza.com/mangosim/stdoverlay"
)

// fcntlWant is what testdata/fcntltest prints on Linux:
// TestFcntlLockNative checks it against the kernel the test runs on, and
// TestFcntlLock requires mangosim to give the same.
var fcntlWant = []string{
	"free: child getw:0:1: free whence=0 start=0 len=1 pid=-7",
	"lock 0-9: parent setw:0:10: ok",
	"same process, other fd: ok",
	"own locks are free to get: parent getw:0:1: free whence=0 start=0 len=1 pid=-7",
	"back to 0-9: parent setu:10:5: ok",
	"overlap: child setw:9:1: EAGAIN",
	"overlap: child setr:0:1: EAGAIN",
	"beside: child setw:10:1: ok",
	"which: child getr:3:50: write whence=0 start=0 len=10 pid>0=true",
	"other file: ok",
	"split: parent setu:3:3: ok",
	"split: child setw:3:3: ok",
	"split: child setw:2:1: EAGAIN",
	"split: child setw:6:1: EAGAIN",
	"split: child getw:4:0: write whence=0 start=6 len=4 pid>0=true",
	"convert 0-2: parent setr:0:3: ok",
	"converted: child setr:0:3: ok",
	"converted: child setw:0:1: EAGAIN",
	"converted: child getr:0:0: write whence=0 start=6 len=4 pid>0=true",
	"converted: child getw:0:0: read whence=0 start=0 len=3 pid>0=true",
	"fill: parent setw:0:7: ok",
	"merged: child getw:0:0: write whence=0 start=0 len=10 pid>0=true",
	"touching: parent setw:20:5: ok",
	"touching: parent setw:10:10: ok",
	"merged: child getw:12:0: write whence=0 start=0 len=25 pid>0=true",
	"bridge: parent setr:8:4: ok",
	"merged not: child getw:10:0: read whence=0 start=8 len=4 pid>0=true",
	"all: parent setu:0:0: ok",
	"to the end: parent setw:50:0: ok",
	"past the end: child setw:100000:1: EAGAIN",
	"to the end: child getw:60:1: write whence=0 start=50 len=0 pid>0=true",
	"cut the end: parent setu:70:10: ok",
	"cut: child getw:70:0: write whence=0 start=80 len=0 pid>0=true",
	"all: parent setu:0:0: ok",
	"negative length: parent setw:20:-5: ok",
	"negative length: child getw:0:0: write whence=0 start=15 len=5 pid>0=true",
	"negative length before 0: parent setw:3:-5: EINVAL",
	"negative start: parent setw:-1:1: EINVAL",
	"overflow: parent setw:9223372036854775807:2: EOVERFLOW",
	"get unlock: parent getu:0:1: EINVAL",
	"all: parent setu:0:0: ok",
	"from the offset: ok",
	"from the offset: child getw:0:0: write whence=0 start=35 len=2 pid>0=true",
	"from the end: ok",
	"from the end: child getw:40:0: write whence=0 start=90 len=2 pid>0=true",
	"overflow from the end: EOVERFLOW",
	"bad whence: EINVAL",
	"write lock, read-only fd: EBADF",
	"read lock, read-only fd: ok",
	"read lock, write-only fd: EBADF",
	"write lock, write-only fd: ok",
	"get, write-only fd: free whence=0 start=0 len=1 pid=-7",
	"bad fd: EBADF",
	"bad type: EINVAL",
	"unknown command: EINVAL",
	"nil: EFAULT",
	"before close: parent setw:0:10: ok",
	"before close: child setw:0:1: EAGAIN",
	"after close of another fd: child setw:0:1: ok",
	"after close of another fd: child getw:0:0: free whence=0 start=0 len=0 pid=-7",
	"inherited: parent setw:0:10: ok",
	"inherited: child setw:0:1: EAGAIN",
	"after the inherited fd's exit: child setw:0:1: EAGAIN",
	"all: parent setu:0:0: ok",
	"child: held",
	"child holds: parent setw:5:1: EAGAIN",
	"child holds: parent getw:5:1: write whence=0 start=0 len=10 pid>0=true",
	"child holds: ok, its pid=true",
	"child holds: parent setu:0:0: ok",
	"child wait: signal: killed",
	"child killed: parent setw:5:1: ok",
	"all: parent setu:0:0: ok",
	"child: held",
	"shared fd: parent setw:0:10: ok",
	"shared fd closed: child setw:0:10: ok",
	"shared fd closed: child getw:0:0: write whence=0 start=50 len=1 pid>0=true",
	"child wait: signal: killed",
	"child: held",
	"wait: ok, waited=true",
	"child wait: <nil>",
	"after the wait: child setw:0:1: EAGAIN",
	"all: parent setu:0:0: ok",
	"child: held",
	"wait from the offset: ok, waited=true",
	"child wait: <nil>",
	"after the wait: child getw:0:0: write whence=0 start=0 len=1 pid>0=true",
}

// TestFcntlLock: syscall.FcntlFlock between a parent and its child processes
// answers as Linux does (testdata/fcntltest). A second run of the seed, with
// Config.Fast, gives the same trace.
func TestFcntlLock(t *testing.T) {
	wasm, err := buildSets("./testdata/fcntltest", stdoverlay.Syscall, stdoverlay.Exec)
	if err != nil {
		t.Fatal(err)
	}
	var first *Result
	for _, fast := range []bool{false, true} {
		c := procCfg(5, "locks")
		c.Fast = fast
		r, err := Run(wasm, c)
		if err != nil {
			t.Fatal(err)
		}
		if got := results(r, "n0.0"); !slices.Equal(got, fcntlWant) {
			for i := range max(len(got), len(fcntlWant)) {
				g, w := "(none)", "(none)"
				if i < len(got) {
					g = got[i]
				}
				if i < len(fcntlWant) {
					w = fcntlWant[i]
				}
				if g != w {
					t.Errorf("line %d: %q, want %q", i+1, g, w)
				}
			}
			t.Fatalf("fast=%v: results differ from Linux's\n%s", fast, tail(r.Trace, 20))
		}
		if first == nil {
			first = r
		} else if !bytes.Equal(first.Trace, r.Trace) {
			t.Error("the same seed gave two traces")
		}
	}
}

// TestFcntlLockNative runs testdata/fcntltest natively on Linux and requires
// fcntlWant: the expectations TestFcntlLock holds mangosim to are Linux's.
func TestFcntlLockNative(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fcntlWant is Linux's behaviour")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "fcntltest")
	gocmd, err := goenv.Tool()
	if err != nil {
		t.Fatal(err)
	}
	build := exec.Command(gocmd, "build", "-o", bin, "./testdata/fcntltest")
	build.Env = append(os.Environ(), "GOOS=", "GOARCH=", "CGO_ENABLED=0")
	if o, err := build.CombinedOutput(); err != nil {
		t.Fatalf("native build: %v\n%s", err, o)
	}
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "LOCK_DIR="+dir)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("native run: %v\n%s", err, out)
	}
	var got []string
	for _, ln := range strings.Split(string(out), "\n") {
		if rest, ok := strings.CutPrefix(ln, "RESULT "); ok {
			got = append(got, rest)
		}
	}
	if !slices.Equal(got, fcntlWant) {
		t.Fatalf("native results:\n%s\nwant (fcntlWant):\n%s", strings.Join(got, "\n"), strings.Join(fcntlWant, "\n"))
	}
}

// TestRecLockModel holds setRecLock, recConflict and dropRecLocks to a model
// that keeps one lock type per byte and process: after every random request
// the table says the same for every byte, has no two locks of one process
// that overlap or could be one, and is sorted by start. Byte size-1 stands for
// every byte from there to the end of the file.
func TestRecLockModel(t *testing.T) {
	const size = 12
	root := &node{}
	kid := &node{proc: &proc{pid: firstPid, parent: root}}
	owners := []*node{root, kid}
	rng := rand.New(rand.NewPCG(1, 2))
	model := map[*node]*[size]byte{root: {}, kid: {}}
	var conflicts, sets, drops int
	for step := range 20000 {
		o := owners[rng.IntN(2)]
		if rng.IntN(40) == 0 {
			root.dropRecLocks(7, o)
			model[o] = &[size]byte{}
			drops++
		} else {
			a, b := rng.Int64N(size), rng.Int64N(size)
			l := recLock{owner: o, start: min(a, b), end: max(a, b), write: rng.IntN(2) == 0}
			if l.end == size-1 {
				l.end = math.MaxInt64
			}
			typ := byte('r')
			if l.write {
				typ = 'w'
			}
			unlock := rng.IntN(3) == 0
			first := int64(-1)
			for i := l.start; i < size && i <= l.end; i++ {
				if m := model[other(owners, o)][i]; m != 0 && (m == 'w' || l.write) {
					first = i
					break
				}
			}
			if c := root.recConflict(7, l); (c != nil) != (first >= 0) || c != nil && (first < c.start || first > c.end) {
				t.Fatalf("step %d: conflict of %+v is %+v, the model's first conflicting byte is %d", step, l, c, first)
			}
			if !unlock && first >= 0 {
				conflicts++
				continue
			}
			if unlock {
				typ = 0
			}
			root.setRecLock(7, l, unlock)
			for i := l.start; i < size && i <= l.end; i++ {
				model[o][i] = typ
			}
			sets++
		}
		got := map[*node]*[size]byte{root: {}, kid: {}}
		last := map[*node]recLock{}
		ls := root.recLocks[7]
		for i, l := range ls {
			if i > 0 && l.start < ls[i-1].start {
				t.Fatalf("step %d: not sorted: %+v", step, ls)
			}
			if p, ok := last[l.owner]; ok && (p.end >= l.start || p.end+1 == l.start && p.write == l.write) {
				t.Fatalf("step %d: %+v and %+v overlap or are one lock", step, p, l)
			}
			last[l.owner] = l
			for b := l.start; b < size && b <= l.end; b++ {
				got[l.owner][b] = 'r'
				if l.write {
					got[l.owner][b] = 'w'
				}
			}
			if l.end >= size && l.end != math.MaxInt64 {
				t.Fatalf("step %d: %+v ends nowhere a request did", step, l)
			}
		}
		for _, n := range owners {
			if *got[n] != *model[n] {
				t.Fatalf("step %d: the table says %q, the model %q", step, got[n][:], model[n][:])
			}
		}
		if _, ok := root.recLocks[7]; ok && len(ls) == 0 {
			t.Fatalf("step %d: an entry without locks is kept", step)
		}
	}
	if conflicts < 1000 || sets < 1000 || drops < 100 {
		t.Fatalf("%d conflicts, %d sets, %d drops: the steps do not cover the table", conflicts, sets, drops)
	}
}

func other(owners []*node, o *node) *node {
	if owners[0] == o {
		return owners[1]
	}
	return owners[0]
}

// TestCloneRecLocks: a snapshot's locks are its own copy, owned by the
// snapshot's node.
func TestCloneRecLocks(t *testing.T) {
	n, c := &node{}, &node{}
	n.setRecLock(7, recLock{owner: n, start: 0, end: 9, write: true}, false)
	c.recLocks = map[uint64][]recLock{8: {{owner: c}}}
	cloneMaps(n, c, nil, nil) // no mappings and no flocks: neither map is read
	if len(c.recLocks) != 1 || !slices.Equal(c.recLocks[7], []recLock{{owner: c, start: 0, end: 9, write: true}}) {
		t.Fatalf("cloned locks %+v", c.recLocks)
	}
	c.setRecLock(7, recLock{owner: c, start: 0, end: 9}, true)
	if !slices.Equal(n.recLocks[7], []recLock{{owner: n, start: 0, end: 9, write: true}}) {
		t.Fatalf("an unlock in the snapshot changed the original: %+v", n.recLocks)
	}
}
