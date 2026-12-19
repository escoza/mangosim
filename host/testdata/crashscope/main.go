// Command crashscope is the crash-scope test guest (host/crashscope_test.go).
// It calls the three crash-scope imports raw, as the crash/recover helper
// will. Results are "RESULT ..." and "OP ..." lines on stdout.
//
//	-mode lose     arms /tmp/s, writes A and syncs it and the directory, writes
//	               B unsynced, ends: "RESULT k=<k> sync=<mark after the
//	               syncs> n=<mark before end> liveB=<B readable before end>
//	               A=<A's bytes after> B=<B's bytes after>"
//	-mode tail     arms /tmp/s, syncs T (512 bytes) and the directory, appends
//	               3 sectors to T and writes C, unsynced, ends: "RESULT
//	               k=<k> sync=<mark after the syncs> n=<mark before end>
//	               tl=<T's bytes after> tk=<of its 3 appended sectors, how
//	               many are there after> C=<C's bytes after>"
//	-mode uniform  arms /tmp/s, makes 20 directories (20 candidates), ends:
//	               "RESULT k=<k> n=<mark before end>"
//	-mode busy     arms /tmp/s twice: "RESULT busy=<second errno>"
//	-mode other    writes /tmp/o unsynced, arms /tmp/s, writes and syncs a file
//	               in it, ends: "RESULT k=<k> o=<o's bytes after>"
//	-mode twice    scope 1 writes and syncs X, ends; scope 2 writes Y
//	               unsynced, ends: "RESULT k1=<k1> x1=<X after 1> closed=<mark
//	               delta of a write between the scopes> k2=<k2> x2=<X after 2>"
//	-mode ops      arms /tmp/s and prints "OP <call> <mark delta>" for one call
//	               of each kind, then ends
//	-mode root     arms "/": "RESULT root=<errno>"
//	-mode orphan   two nodes: node 0 arms and exits (-exit, 3 by default);
//	               node 1 arms after (orphan)
//	-mode child, kidexit, kidkill, kidown: child processes (kids; the exec
//	               build)
//	-mode aged     arms /tmp/s, writes F (9000 bytes) unsynced at 1 s, makes
//	               a directory each second for 40 s (40 candidates), sleeps
//	               50 s, ends: "RESULT k=<k> n=<mark before end> f=<F after:
//	               its length, "z" after it when not all its bytes are f, "-"
//	               when missing>"
//	-mode pscope   two scopes with mapped stores (pscope): "RESULT k1=<k1>
//	               s=<digest of /tmp/s> o1=<what a second mapping saw> k2=<k2>
//	               t=<digest of /tmp/t> o2=<...>"
//	-mode pkid     a child maps a file (pkid; the exec build)
//	-mode noarm    disk calls and a mapped store, no scope (noarm)
//	-mode nops     optionally runs a prior scope of -prior Mkdir candidates on
//	               /tmp/p, then arms /tmp/s, makes -ops Mkdir candidates, and
//	               ends: "RESULT first=<mark at arm> n=<mark before end> k=<k>"
package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"go.escoza.com/mangosim/mangosim/mmap"
)

//go:wasmimport mangosim crash_arm
func crashArm(p unsafe.Pointer, n uint32) uint32

//go:wasmimport mangosim crash_mark
func crashMark() int64

//go:wasmimport mangosim crash_end
func crashEnd() int64

//go:wasmimport mangosim crash_faulted
func crashFaulted() int32

//go:wasmimport wasi_snapshot_preview1 fd_datasync
func fdDatasync(fd int32) uint32

//go:wasmimport wasi_snapshot_preview1 fd_allocate
func fdAllocate(fd int32, off, n int64) uint32

//go:wasmimport mangosim fcntl_lock
func fcntlLock(fd int32, cmd, typ, whence uint32, start, n int64, out unsafe.Pointer) uint32

func arm(dir string) uint32 {
	b := []byte(dir)
	return crashArm(unsafe.Pointer(&b[0]), uint32(len(b)))
}

func must(err error) {
	if err != nil {
		fmt.Println("RESULT ERR", err)
		os.Exit(1)
	}
}

func armOK(dir string) {
	must(os.MkdirAll(dir, 0o755))
	if e := arm(dir); e != 0 {
		fmt.Println("RESULT ERR arm errno", e)
		os.Exit(1)
	}
}

// syncFile writes data to name and fsyncs it.
func syncFile(name, data string) {
	f, err := os.Create(name)
	must(err)
	_, err = f.WriteString(data)
	must(err)
	must(f.Sync())
	must(f.Close())
}

func syncDir(dir string) {
	d, err := os.Open(dir)
	must(err)
	must(d.Sync())
	must(d.Close())
}

func read(name string) string {
	b, err := os.ReadFile(name)
	if err != nil {
		return "-"
	}
	return fmt.Sprintf("%q", b)
}

func main() {
	mode := flag.String("mode", "lose", "")
	dir := flag.String("dir", "/tmp/s", "armdir: the directory armed")
	nodeID := flag.Int("node", 0, "multi, orphan: this node's id")
	exitCode := flag.Int("exit", 3, "orphan: node 0's exit code")
	env := flag.String("env", "", "child: entries added to the child's environment, comma-separated")
	prior := flag.Int("prior", 0, "nops: candidates in an earlier scope before the tested one")
	nops := flag.Int("ops", 0, "nops: candidates in the tested scope")
	flag.Parse()
	switch *mode {
	case "faulted":
		// crash_faulted's raw answer, with the scope never armed: the run's
		// configuration decides it.
		fmt.Printf("RESULT faulted=%d\n", crashFaulted())
	case "lose":
		armOK("/tmp/s")
		syncFile("/tmp/s/A", "aaaa")
		syncDir("/tmp/s")
		sync := crashMark()
		must(os.WriteFile("/tmp/s/B", []byte("bbbb"), 0o644))
		liveB := read("/tmp/s/B") == `"bbbb"`
		n := crashMark()
		k := crashEnd()
		fmt.Printf("RESULT k=%d sync=%d n=%d liveB=%v A=%s B=%s\n", k, sync, n, liveB, read("/tmp/s/A"), read("/tmp/s/B"))
	case "tail":
		// T is synced at 512 bytes of t, then 3 sectors (a, b, c) are
		// appended to it and C is written, unsynced: an image taken after
		// that tears, one coin for the size, one per sector, one for C's name.
		armOK("/tmp/s")
		syncFile("/tmp/s/T", strings.Repeat("t", 512))
		syncDir("/tmp/s")
		sync := crashMark()
		f, err := os.OpenFile("/tmp/s/T", os.O_WRONLY, 0)
		must(err)
		_, err = f.WriteAt([]byte(strings.Repeat("a", 512)+strings.Repeat("b", 512)+strings.Repeat("c", 512)), 512)
		must(err)
		must(f.Close())
		must(os.WriteFile("/tmp/s/C", []byte("cccc"), 0o644))
		n := crashMark()
		k := crashEnd()
		tl, tk := -1, 0 // T's bytes after (-1: no T); how many of its 3 appended sectors are still there
		if b, err := os.ReadFile("/tmp/s/T"); err == nil {
			tl = len(b)
			for i, ch := range []byte("abc") {
				if tl >= 512*(i+2) && bytes.Equal(b[512*(i+1):512*(i+2)], bytes.Repeat([]byte{ch}, 512)) {
					tk++
				}
			}
		}
		fmt.Printf("RESULT k=%d sync=%d n=%d tl=%d tk=%d C=%s\n", k, sync, n, tl, tk, read("/tmp/s/C"))
	case "uniform":
		armOK("/tmp/s")
		for i := range 20 {
			must(os.Mkdir(fmt.Sprintf("/tmp/s/%d", i), 0o755))
		}
		n := crashMark()
		fmt.Printf("RESULT k=%d n=%d\n", crashEnd(), n)
	case "busy":
		armOK("/tmp/s")
		fmt.Printf("RESULT busy=%d\n", arm("/tmp/s"))
		crashEnd()
	case "root":
		fmt.Printf("RESULT root=%d\n", arm("/"))
	case "other":
		must(os.MkdirAll("/tmp/s", 0o755))
		must(os.WriteFile("/tmp/o", []byte("oooo"), 0o644))
		armOK("/tmp/s")
		syncFile("/tmp/s/F", "ffff")
		fmt.Printf("RESULT k=%d o=%s\n", crashEnd(), read("/tmp/o"))
	case "twice":
		armOK("/tmp/s")
		syncFile("/tmp/s/X", "xxxx")
		syncDir("/tmp/s")
		k1 := crashEnd()
		x1 := read("/tmp/s/X")
		m0 := crashMark()
		must(os.WriteFile("/tmp/s/Z", []byte("zzzz"), 0o644)) // no scope open: not a candidate
		closed := crashMark() - m0
		armOK("/tmp/s")
		must(os.WriteFile("/tmp/s/Y", []byte("yyyy"), 0o644))
		k2 := crashEnd()
		fmt.Printf("RESULT k1=%d x1=%s closed=%d k2=%d x2=%s\n", k1, x1, closed, k2, read("/tmp/s/X"))
	case "ops":
		ops()
	case "twouni":
		armOK("/tmp/s")
		for i := range 5 {
			must(os.Mkdir(fmt.Sprintf("/tmp/s/%d", i), 0o755))
		}
		k1 := crashEnd()
		armOK("/tmp/t")
		first := crashMark()
		for i := range 10 {
			must(os.Mkdir(fmt.Sprintf("/tmp/t/%d", i), 0o755))
		}
		fmt.Printf("RESULT k1=%d first=%d k2=%d\n", k1, first, crashEnd())
	case "armdir":
		must(os.MkdirAll(*dir, 0o755))
		e := arm(*dir)
		fmt.Printf("RESULT arm=%d k=%d tmp=%s\n", e, crashEnd(), os.TempDir())
	case "gone":
		armOK("/tmp/s")
		must(os.WriteFile("/tmp/s/F", []byte("ffff"), 0o644))
		must(os.RemoveAll("/tmp/s"))
		fmt.Printf("RESULT k=%d\n", crashEnd())
	case "mmap":
		armOK("/tmp/s")
		syncFile("/tmp/s/m", string(make([]byte, 4096)))
		syncDir("/tmp/s")
		f, err := os.OpenFile("/tmp/s/m", os.O_RDWR, 0)
		must(err)
		mp, err := mmap.Map(f, 0, 4096, true)
		must(err)
		mp[0] = 'M' // a store through the mapping: no host call, no msync
		must(os.Mkdir("/tmp/s/x", 0o755))
		n := crashMark()
		k := crashEnd()
		m := "-" // the image lost m (k before its fsync)
		if b, err := os.ReadFile("/tmp/s/m"); err == nil && len(b) > 0 {
			m = fmt.Sprintf("%q", b[:1])
		}
		fmt.Printf("RESULT k=%d n=%d m=%s\n", k, n, m)
	case "multi":
		multi(*nodeID)
	case "orphan":
		orphan(*nodeID, *exitCode)
	case "child", "kidexit", "kidkill", "kidown", "armexit", "noop", "armhold":
		kids(*mode, *dir, *env)
	case "again", "leave":
		again(*mode == "leave")
	case "aged":
		armOK("/tmp/s")
		time.Sleep(time.Second)
		must(os.WriteFile("/tmp/s/F", bytes.Repeat([]byte("f"), 9000), 0o644))
		for i := range 40 {
			time.Sleep(time.Second)
			must(os.Mkdir(fmt.Sprintf("/tmp/s/%d", i), 0o755))
		}
		n := crashMark()
		time.Sleep(50 * time.Second) // the live disk runs on; the image's clock stays at its candidate's
		k := crashEnd()
		f := "-"
		if b, err := os.ReadFile("/tmp/s/F"); err == nil {
			f = strconv.Itoa(len(b))
			if len(b) > 0 && !bytes.Equal(b, bytes.Repeat([]byte("f"), len(b))) {
				f += "z"
			}
		}
		fmt.Printf("RESULT k=%d n=%d f=%s\n", k, n, f)
	case "crossf":
		armOK("/tmp/s")
		syncFile("/tmp/s/A", "aaaa")
		must(os.WriteFile("/tmp/s/B", []byte("bbbb"), 0o644))
		time.Sleep(time.Second) // the plan's cross-file event fires here
		must(os.WriteFile("/tmp/s/C", []byte("cccc"), 0o644))
		n := crashMark()
		fmt.Printf("RESULT k=%d n=%d\n", crashEnd(), n)
	case "pscope":
		pscope()
	case "pkid", "kidmap":
		pkid(*mode)
	case "noarm":
		noarm()
	case "nops":
		if *prior > 0 {
			armOK("/tmp/p")
			for i := range *prior {
				must(os.Mkdir(fmt.Sprintf("/tmp/p/%d", i), 0o755))
			}
			crashEnd()
		}
		armOK("/tmp/s")
		first := crashMark()
		for i := range *nops {
			must(os.Mkdir(fmt.Sprintf("/tmp/s/%d", i), 0o755))
		}
		n := crashMark()
		fmt.Printf("RESULT first=%d n=%d k=%d\n", first, n, crashEnd())
	}
}

func exists(name string) bool { _, err := os.Stat(name); return err == nil }

// multi is the two-node mode: node 0 arms /tmp/s, writes and syncs A, and
// ends at 2 s; node 1, at 1 s, ends (not its scope) and arms (EBUSY), then
// at 3 s arms /tmp/t and writes T unsynced. Both nodes print a RESULT line.
func multi(id int) {
	if id == 0 {
		armOK("/tmp/s")
		syncFile("/tmp/s/A", "aaaa")
		time.Sleep(2 * time.Second)
		n := crashMark()
		fmt.Printf("RESULT node=0 k=%d n=%d A=%s\n", crashEnd(), n, read("/tmp/s/A"))
		return
	}
	time.Sleep(time.Second)
	end := crashEnd()
	must(os.MkdirAll("/tmp/t", 0o755))
	busy := arm("/tmp/t")
	time.Sleep(2 * time.Second)
	armOK("/tmp/t")
	first := crashMark()
	must(os.WriteFile("/tmp/t/T", []byte("tttt"), 0o644))
	n := crashMark()
	fmt.Printf("RESULT node=1 end=%d busy=%d first=%d k=%d n=%d\n", end, busy, first, crashEnd(), n)
}

// orphan is the two-node mode of an owner that exits without crash_end
// and is never restarted: node 0 arms /tmp/s, writes f and exits (its
// -exit code, 3 by default); node 1, at 1 s, arms /tmp/t, writes T and
// ends: "RESULT node=1 arm=<errno> k=<k>".
func orphan(id, code int) {
	if id == 0 {
		armOK("/tmp/s")
		must(os.WriteFile("/tmp/s/f", []byte("ffff"), 0o644))
		os.Exit(code)
	}
	time.Sleep(time.Second)
	must(os.MkdirAll("/tmp/t", 0o755))
	e := arm("/tmp/t")
	must(os.WriteFile("/tmp/t/T", []byte("tttt"), 0o644))
	fmt.Printf("RESULT node=1 arm=%d k=%d\n", e, crashEnd())
}

// kids are the child-process modes, for a build with the stdoverlay exec
// set (os/exec runs this program again as a child on the same disk):
//
//	child    runs "-mode armdir -dir <dir>" with the -env entries added to
//	         its environment and prints the child's output (its RESULT)
//	kidexit  arms /tmp/s, runs a child that exits (noop), writes A, ends:
//	         "RESULT k=<k>"
//	kidkill  runs a child that arms /tmp/s and writes f (armhold), kills it
//	         once it printed "armed", arms /tmp/t, writes T, ends: "RESULT
//	         arm=<errno> k=<k>"
//	kidown   runs a child that arms /tmp/s and writes f, then exits by
//	         itself (armexit, exit 0), waits for it, arms /tmp/t, writes T,
//	         ends: "RESULT arm=<errno> k=<k>"
func kids(mode, dir, env string) {
	switch mode {
	case "child":
		c := exec.Command(os.Args[0], "-mode", "armdir", "-dir", dir)
		c.Env = append(os.Environ(), strings.Split(env, ",")...)
		out, err := c.Output()
		must(err)
		fmt.Print(string(out))
	case "kidexit":
		armOK("/tmp/s")
		must(exec.Command(os.Args[0], "-mode", "noop").Run())
		must(os.WriteFile("/tmp/s/A", []byte("aaaa"), 0o644))
		fmt.Printf("RESULT k=%d\n", crashEnd())
	case "kidkill":
		c := exec.Command(os.Args[0], "-mode", "armhold")
		out, err := c.StdoutPipe()
		must(err)
		must(c.Start())
		line, err := bufio.NewReader(out).ReadString('\n')
		must(err)
		if line != "armed\n" {
			must(fmt.Errorf("child said %q", line))
		}
		must(c.Process.Kill())
		_ = c.Wait()
		must(os.MkdirAll("/tmp/t", 0o755))
		e := arm("/tmp/t")
		must(os.WriteFile("/tmp/t/T", []byte("tttt"), 0o644))
		fmt.Printf("RESULT arm=%d k=%d\n", e, crashEnd())
	case "kidown":
		_, err := exec.Command(os.Args[0], "-mode", "armexit").Output()
		must(err)
		must(os.MkdirAll("/tmp/t", 0o755))
		e := arm("/tmp/t")
		must(os.WriteFile("/tmp/t/T", []byte("tttt"), 0o644))
		fmt.Printf("RESULT arm=%d k=%d\n", e, crashEnd())
	case "armexit":
		armOK("/tmp/s")
		must(os.WriteFile("/tmp/s/f", []byte("ffff"), 0o644))
		fmt.Println("armed")
	case "armhold":
		armOK("/tmp/s")
		must(os.WriteFile("/tmp/s/f", []byte("ffff"), 0o644))
		fmt.Println("armed")
		time.Sleep(10 * time.Second)
	case "noop":
	}
}

// again is the restart mode: the first incarnation (no /tmp/mk) writes
// /tmp/mk durably, arms /tmp/s, writes f, then sleeps to be killed (leave:
// exits 3 without crash_end instead); the next one arms /tmp/s again,
// writes g and ends: "RESULT arm2=<errno> first=<mark> k=<k> n=<mark>".
func again(leave bool) {
	if !exists("/tmp/mk") {
		must(os.MkdirAll("/tmp/s", 0o755))
		syncFile("/tmp/mk", "1")
		syncDir("/tmp")
		armOK("/tmp/s")
		must(os.WriteFile("/tmp/s/f", []byte("ffff"), 0o644))
		if leave {
			os.Exit(3)
		}
		time.Sleep(10 * time.Second)
		return
	}
	e := arm("/tmp/s")
	first := crashMark()
	syncFile("/tmp/s/g", "gggg")
	n := crashMark()
	fmt.Printf("RESULT arm2=%d first=%d k=%d n=%d\n", e, first, crashEnd(), n)
}

// op prints the mark delta of f, the calls named call.
func op(call string, f func()) {
	m := crashMark()
	f()
	fmt.Printf("OP %s %d\n", call, crashMark()-m)
}

func ops() {
	armOK("/tmp/s")
	var f *os.File
	var err error
	op("path_open+create", func() { f, err = os.OpenFile("/tmp/s/a", os.O_RDWR|os.O_CREATE, 0o644); must(err) })
	op("fd_write", func() { _, err = f.Write([]byte("0123456789")); must(err) })
	op("fd_pwrite", func() { _, err = f.WriteAt([]byte("ab"), 2); must(err) })
	op("fd_read", func() { _, err = f.Read(make([]byte, 2)); _ = err })
	op("fd_pread", func() { _, err = f.ReadAt(make([]byte, 2), 0); must(err) })
	op("fd_seek", func() { _, err = f.Seek(0, 0); must(err) })
	op("fd_sync", func() { must(f.Sync()) })
	op("fd_datasync", func() {
		if e := fdDatasync(int32(f.Fd())); e != 0 {
			must(fmt.Errorf("datasync errno %d", e))
		}
	})
	op("fd_filestat_set_size", func() { must(f.Truncate(4)) })
	op("fd_allocate", func() {
		if e := fdAllocate(int32(f.Fd()), 0, 8192); e != 0 {
			must(fmt.Errorf("allocate errno %d", e))
		}
	})
	var mp []byte
	op("mmap", func() { mp, err = mmap.Map(f, 0, 4096, true); must(err) })
	mp[0] = 'M'
	op("msync", func() { must(mmap.Sync(mp)) })
	op("munmap", func() { must(mmap.Unmap(mp)) })
	op("flock", func() { must(mmap.Flock(f, mmap.LOCK_EX)) })
	op("fcntl_lock", func() {
		var out [4]int64
		if e := fcntlLock(int32(f.Fd()), 1, 1, 0, 0, 1, unsafe.Pointer(&out)); e != 0 { // a write lock on byte 0
			must(fmt.Errorf("fcntl_lock errno %d", e))
		}
	})
	must(f.Close())
	op("path_open+existing", func() { f, err = os.OpenFile("/tmp/s/a", os.O_RDWR|os.O_CREATE, 0o644); must(err) })
	must(f.Close())
	op("path_open+trunc", func() { f, err = os.OpenFile("/tmp/s/a", os.O_WRONLY|os.O_TRUNC, 0o644); must(err) })
	must(f.Close())
	op("path_open+read", func() { f, err = os.Open("/tmp/s/a"); must(err) })
	must(f.Close())
	op("path_filestat_get", func() { _, err = os.Stat("/tmp/s/a"); must(err) })
	op("fd_readdir", func() { _, err = os.ReadDir("/tmp/s"); must(err) })
	op("path_create_directory", func() { must(os.Mkdir("/tmp/s/sub", 0o755)) })
	op("path_symlink", func() { must(os.Symlink("a", "/tmp/s/l")) })
	op("path_rename", func() { must(os.Rename("/tmp/s/a", "/tmp/s/b")) })
	op("path_link", func() { _ = os.Link("/tmp/s/b", "/tmp/s/c") })
	op("path_unlink_file", func() { must(os.Remove("/tmp/s/b")) })
	op("path_remove_directory", func() { must(os.Remove("/tmp/s/sub")) })
	op("fd_write+stdout", func() { fmt.Println("stdout line") })
	op("failed+unlink", func() { _ = os.Remove("/tmp/s/none") })
	crashEnd()
}
