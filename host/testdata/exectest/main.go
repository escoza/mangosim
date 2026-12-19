// Command exectest is the X5 test guest (host/proc_test.go): a wasip1
// program built with the stdoverlay "exec" set that runs os/exec children.
// argv[1] picks the mode; a child started with GO_WANT_HELPER_PROCESS=1 runs
// helper(argv[1:]) instead. Results are "RESULT ..." lines on stdout. The
// "net*" modes (TestProcPartitionCutsChildSockets) are built with the "net"
// set too and take their address as argv[2].
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.escoza.com/mangosim/mangosim/mmap"
)

func main() {
	if os.Getenv("GO_WANT_HELPER_PROCESS") == "1" {
		helper(os.Args[1:])
		return
	}
	mode := "selfexec"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	switch mode {
	case "selfexec":
		out, err := self("echo", "hello from the child").Output()
		res("selfexec %q %v", out, err)
	case "pipes":
		// 1 MiB through the child's stdout: 16 times the pipe's capacity,
		// so the child blocks on a full pipe again and again.
		out, err := self("big", "1048576").Output()
		res("pipes len=%d sha=%x err=%v", len(out), sha256.Sum256(out), err)
		res("pipes want sha=%x", sha256.Sum256(pattern(1<<20)))
	case "stdin":
		in := pattern(200000)
		c := self("cat")
		c.Stdin = bytes.NewReader(in)
		out, err := c.Output()
		res("stdin equal=%v len=%d err=%v", bytes.Equal(in, out), len(out), err)
		// a child reading stdin from a pipe the parent writes and closes
		c = self("count")
		w, _ := c.StdinPipe()
		var b bytes.Buffer
		c.Stdout = &b
		if err := c.Start(); err != nil {
			res("stdin start %v", err)
			return
		}
		io.WriteString(w, strings.Repeat("x", 12345))
		w.Close()
		err = c.Wait()
		res("stdin count=%s err=%v", strings.TrimSpace(b.String()), err)
	case "codes":
		for _, code := range []string{"0", "3"} {
			err := self("exit", code).Run()
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				res("code %s exit=%d %s", code, ee.ExitCode(), ee)
			} else {
				res("code %s err=%v", code, err)
			}
		}
	case "kill":
		c := self("sleep", "1h")
		if err := c.Start(); err != nil {
			res("kill start %v", err)
			return
		}
		time.Sleep(50 * time.Millisecond)
		res("kill signal0=%v", c.Process.Signal(syscall.Signal(0)))
		res("kill kill=%v", c.Process.Kill())
		err := c.Wait()
		ws := c.ProcessState.Sys().(syscall.WaitStatus)
		res("kill wait=%v exit=%d signaled=%v signal=%d", err, c.ProcessState.ExitCode(), ws.Signaled(), ws.Signal())
		res("kill again=%v", c.Process.Kill())
	case "race":
		// two children print interleaved lines to the inherited stdout,
		// paced by their own random streams
		a, b := self("chatter", "a"), self("chatter", "b")
		a.Stdout, b.Stdout = os.Stdout, os.Stdout
		a.Start()
		b.Start()
		res("race a=%v b=%v", a.Wait(), b.Wait())
	case "nonwasm":
		err := exec.Command("testdata/hello.sh").Run()
		res("nonwasm %v", err)
	case "missing":
		res("missing slash %v", exec.Command("/nope/tool.wasm").Run())
		res("missing path %v", exec.Command("git").Run())
	case "exe":
		// TestProcExecutable: os.Executable next to the argv[0] the host
		// started this guest with (the overlay answers the host's SelfExe for
		// the argv[0] values mangosim gives, this program's host's error
		// otherwise)
		p, err := os.Executable()
		res("exe %s %q %v", os.Args[0], p, err)
	case "diskwasm":
		// /bin/tool.wasm is this program (the test preloads it), found
		// through $PATH and compiled from the disk
		p, err := exec.LookPath("tool.wasm")
		res("diskwasm lookpath %s %v", p, err)
		c := exec.Command("tool.wasm", "echo", "from disk")
		c.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1")
		out, err := c.Output()
		res("diskwasm %q %v", out, err)
	case "longchild":
		// a child that outlives everything (TestProcKillNode, snapshot)
		c := self("sleep", "1h")
		c.Stdout = os.Stdout
		res("longchild start=%v", c.Start())
		res("longchild wait=%v", c.Wait())
	case "devfdstdio":
		// the child's stdout is the parent's reopen of /dev/fd/1: the traced
		// end travels to the child (spawnProc's slot keeps traced), so its
		// vio line lands in the child's own traced output, not the null
		// device (TestDevFdSpawnTraced)
		w, err := syscall.Open("/dev/fd/1", syscall.O_WRONLY, 0)
		if err != nil {
			res("devfdstdio open %v", err)
			return
		}
		c := self("vio")
		c.Stdout = os.NewFile(uintptr(w), "/dev/fd/1")
		err = c.Run()
		syscall.Close(w)
		res("devfdstdio %v", err)
	case "devfdstdio2":
		// as devfdstdio, and the child itself reopens its stdout, the
		// parent's traced reopen: the reopen of a traced end is the traced
		// output again, so its vio2 line lands in the child's traced output
		// (TestDevFdChildReopenTraced)
		w, err := syscall.Open("/dev/fd/1", syscall.O_WRONLY, 0)
		if err != nil {
			res("devfdstdio2 open %v", err)
			return
		}
		c := self("vioreopen", "vio2")
		c.Stdout = os.NewFile(uintptr(w), "/dev/fd/1")
		err = c.Run()
		syscall.Close(w)
		res("devfdstdio2 %v", err)
	case "devfdinherit":
		// the child inherits the parent's own stdout (no table entry in
		// either) and reopens /dev/fd/1: its vio5 line lands in the child's
		// traced output (TestDevFdChildReopenTraced)
		c := self("vioreopen", "vio5")
		c.Stdout = os.Stdout
		res("devfdinherit %v", c.Run())
	case "devfdreopen2":
		// the main process reopens its own reopen of /dev/fd/1: vio4 through
		// the first, vio3 through the second, both in the traced output
		// (TestDevFdReopenOfReopenTraced)
		w, err := syscall.Open("/dev/fd/1", syscall.O_WRONLY, 0)
		if err != nil {
			res("devfdreopen2 open %v", err)
			return
		}
		n1, err := os.NewFile(uintptr(w), "/dev/fd/1").WriteString("vio4\n")
		if err != nil {
			res("devfdreopen2 first %v", err)
			return
		}
		f2, err := os.OpenFile(fmt.Sprintf("/dev/fd/%d", w), os.O_WRONLY, 0)
		if err != nil {
			res("devfdreopen2 open2 %v", err)
			return
		}
		n2, err := f2.WriteString("vio3\n")
		res("devfdreopen2 first=%d second=%d %v", n1, n2, err)
	case "fsyncchild":
		// a child that outlives everything, a writable mapping of /m and an
		// fsync loop on /f (TestKillFsyncChildAndMapping): before record i's
		// fsync the mapping holds "store i"
		m, err := os.OpenFile("/m", os.O_RDWR|os.O_CREATE, 0o644)
		if err == nil {
			err = m.Truncate(4096)
		}
		var b []byte
		if err == nil {
			b, err = mmap.Map(m, 0, 4096, true)
		}
		if err != nil {
			res("fsyncchild map %v", err)
			return
		}
		res("fsyncchild mapped %q", strings.TrimRight(string(b[:16]), "\x00"))
		c := self("sleep", "1h")
		res("fsyncchild start=%v", c.Start())
		f, err := os.OpenFile("/f", os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
		if err != nil {
			res("fsyncchild open %v", err)
			return
		}
		for i := 0; ; i++ {
			copy(b, fmt.Sprintf("store %06d", i))
			if _, err := f.Write([]byte("x")); err != nil {
				res("fsyncchild write %v", err)
				return
			}
			if err := f.Sync(); err != nil {
				res("fsyncchild sync %v", err)
				return
			}
			res("fsyncchild ack %d", i)
		}
	case "clockspin":
		// reads the clock 1000 times (TestClockCharge*): prints the first and
		// the smallest step between reads and the total, in ns
		start := time.Now()
		prev, first, min := start, time.Duration(-1), time.Duration(1<<62)
		for range 1000 {
			now := time.Now()
			d := now.Sub(prev)
			if first < 0 {
				first = d
			}
			if d < min {
				min = d
			}
			prev = now
		}
		res("clockspin first=%d min=%d total=%d", int64(first), int64(min), int64(prev.Sub(start)))
	case "clockstep":
		// raw clock_time_get of both ids in a loop (TestClockStepIds):
		// prints, per id in ns, the smallest delta between consecutive reads
		// and the total advance from the first read to the last, so a test
		// can tell a step that reached only one id from one that reached
		// both. The minimum alone cannot: both ids read the node's shared
		// compSkew, so a step gated on one id still reaches the other id
		// through the interleaved sibling reads, and each id's smallest
		// delta stays the step; the total advance per id does not.
		const reads = 200
		var prev, mins, first, tots [2]int64
		mins[0], mins[1] = 1<<62, 1<<62
		for i := 0; i < reads; i++ {
			for id := uint32(0); id < 2; id++ {
				var t uint64
				if e := clockTimeGet(id, 0, &t); e != 0 {
					res("clockstep err id=%d errno=%d", id, e)
					return
				}
				if i == 0 {
					first[id] = int64(t)
				}
				if i > 0 {
					if d := int64(t) - prev[id]; d < mins[id] {
						mins[id] = d
					}
				}
				prev[id] = int64(t)
			}
		}
		tots[0], tots[1] = prev[0]-first[0], prev[1]-first[1]
		res("clockstep min0=%d min1=%d tot0=%d tot1=%d", mins[0], mins[1], tots[0], tots[1])
	case "clockfork":
		// clock reads before and after a sleep (TestClockChargeFork): the
		// virtual clock must reach a branch point between the two spins
		spin := func() time.Duration {
			t0 := time.Now()
			for range 200 {
				time.Now()
			}
			return time.Since(t0)
		}
		a := spin()
		time.Sleep(10 * time.Millisecond)
		res("clockfork before=%d after=%d", int64(a), int64(spin()))
	case "clockphase":
		// realtime reads around a file write and a 10ms sleep
		// (TestClockPhase*): wall0, the file's mtime and wall1 in Unix ns, so
		// a test can check the realtime base and that file times agree; mono
		// is the raw monotonic clock at wall1, absolute (not a time.Since
		// difference, where an offset would cancel), so a test can check the
		// phase never reaches it
		w0 := time.Now().UnixNano()
		err := os.WriteFile("/cphase", []byte("x"), 0o644)
		var mt int64
		if fi, serr := os.Stat("/cphase"); serr == nil {
			mt = fi.ModTime().UnixNano()
		} else if err == nil {
			err = serr
		}
		time.Sleep(10 * time.Millisecond)
		w1 := time.Now().UnixNano()
		var mono uint64
		if e := clockTimeGet(1, 0, &mono); e != 0 && err == nil {
			err = fmt.Errorf("clock_time_get: errno %d", e)
		}
		res("clockphase wall0=%d mtime=%d wall1=%d mono=%d err=%v", w0, mt, w1, int64(mono), err)
	case "clocktimer":
		// a timer that only a spinning reader can reach (TestClockChargeTimer)
		start := time.Now()
		fired := false
		time.AfterFunc(5*time.Millisecond, func() { fired = true })
		for !fired {
			runtime.Gosched()
			time.Now()
		}
		res("clocktimer elapsed=%d", int64(time.Since(start)))
	case "sleepchild":
		// a child that sleeps 5ms (TestProcPause*, TestProcClockStep)
		res("sleepchild %v", self("sleep", "5ms").Run())
	case "manykids":
		// more spawns over a lifetime than the live-process limit
		// (TestProcManySpawns)
		ok := 0
		var last error
		for i := 0; i < 120; i++ {
			if err := self("exit", "0").Run(); err != nil {
				last = err
			} else {
				ok++
			}
		}
		res("manykids ok=%d last=%v", ok, last)
	case "pipeonly":
		r, w, err := os.Pipe()
		if err != nil {
			res("pipeonly %v", err)
			return
		}
		go func() {
			w.Write(pattern(300000))
			w.Close()
		}()
		b, err := io.ReadAll(r)
		res("pipeonly len=%d equal=%v err=%v", len(b), bytes.Equal(b, pattern(300000)), err)
	case "netparent":
		// the node's own process is netServe's client: the control rows of
		// TestProcPartitionCutsChildSockets
		netRound(os.Args[2])
	case "netchild":
		// an os/exec child is that client (the same test): what it prints is
		// traced under the child's own name
		c := self("netdial", os.Args[2])
		c.Stdout = os.Stdout
		res("netchild start=%v", c.Start())
		res("netchild wait=%v", c.Wait())
	case "netserve":
		netServe(os.Args[2])
	case "flock":
		flockMode()
	case "sysprocattr":
		// TestProcSysProcAttr: one self-exec per name in argv[2:], with
		// SysProcAttr set as the name says ("nil" leaves it nil, and
		// "setsid+pgid" sets two fields)
		for _, name := range os.Args[2:] {
			c := self("echo", name)
			a, err := sysProcAttr(name)
			if err != nil {
				res("sysprocattr %s %v", name, err)
				continue
			}
			c.SysProcAttr = a
			out, err := c.Output()
			res("sysprocattr %s out=%q err=%v enosys=%v", name, out, err, errors.Is(err, syscall.ENOSYS))
		}
	default:
		res("unknown mode %s", mode)
	}
}

func self(args ...string) *exec.Cmd {
	c := exec.Command(os.Args[0], args...)
	c.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1")
	return c
}

// sysProcAttr is the SysProcAttr the "sysprocattr" mode's name asks for:
// nil for "nil", zero for "zero", else the Linux fields the name names,
// "+"-joined ("setpgid+pgid" sets both; Pgid to 7). Each field is set by
// name through reflect, not a composite literal, because exectest must
// build without the exec set too (plain wasip1 declares no SysProcAttr
// fields): host TestLocateGoFuncsMatchesNames and
// TestRewriteGoWasmGuestsIdentity build it plain, cmd/mangosim
// TestBuildStdExec with -std none and fastpath. A build without the field
// reports it instead of spawning. The composite-literal form is
// cmd/mangosim TestExecSysProcAttr's fixture.
func sysProcAttr(name string) (*syscall.SysProcAttr, error) {
	switch name {
	case "nil":
		return nil, nil
	case "zero":
		return &syscall.SysProcAttr{}, nil
	}
	a := &syscall.SysProcAttr{}
	for _, part := range strings.Split(name, "+") {
		field := map[string]string{
			"setsid": "Setsid", "setpgid": "Setpgid", "pgid": "Pgid",
			"foreground": "Foreground", "setctty": "Setctty", "ctty": "Ctty",
			"noctty": "Noctty", "pdeathsig": "Pdeathsig", "credential": "Credential",
		}[part]
		if field == "" {
			return nil, fmt.Errorf("unknown name %q", part)
		}
		f := reflect.ValueOf(a).Elem().FieldByName(field)
		switch {
		case !f.IsValid():
			return nil, fmt.Errorf("SysProcAttr has no field %s", field)
		case f.Kind() == reflect.Bool:
			f.SetBool(true)
		case f.Kind() == reflect.Ptr:
			// Credential, as &Credential{Uid: 2, Gid: 2}: built through
			// reflect, because a build without the exec set has no
			// syscall.Credential to name.
			p := reflect.New(f.Type().Elem())
			p.Elem().FieldByName("Uid").SetUint(2)
			p.Elem().FieldByName("Gid").SetUint(2)
			f.Set(p)
		case f.Kind() >= reflect.Uint && f.Kind() <= reflect.Uintptr:
			// Pdeathsig is a Signal, which wasip1's syscall declares as
			// uint8, not Linux's int.
			f.SetUint(7)
		default:
			f.SetInt(7)
		}
	}
	return a, nil
}

func res(f string, a ...any) { fmt.Printf("RESULT "+f+"\n", a...) }

func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i/251)
	}
	return b
}

func helper(args []string) {
	if len(args) == 0 {
		os.Exit(2)
	}
	switch args[0] {
	case "echo":
		fmt.Print(strings.Join(args[1:], " "))
	case "vio":
		fmt.Println("vio")
	case "vioreopen":
		// reopen /dev/fd/1 inside the child and write args[1] through it
		f, err := os.OpenFile("/dev/fd/1", os.O_WRONLY, 0)
		if err != nil {
			fmt.Println("vioreopen-open-failed", err)
			return
		}
		n, err := f.WriteString(args[1] + "\n")
		fmt.Println("vioreopen-wrote", n, err)
	case "exit":
		n, _ := strconv.Atoi(args[1])
		os.Exit(n)
	case "big":
		n, _ := strconv.Atoi(args[1])
		b := pattern(n)
		for len(b) > 0 { // in odd-sized writes
			k := min(len(b), 40000)
			os.Stdout.Write(b[:k])
			b = b[k:]
		}
	case "cat":
		io.Copy(os.Stdout, os.Stdin)
	case "count":
		b, _ := io.ReadAll(os.Stdin)
		fmt.Println(len(b))
	case "sleep":
		d, _ := time.ParseDuration(args[1])
		time.Sleep(d)
	case "trylock", "holdlock":
		lockHelper(args)
	case "chatter":
		for i := 0; i < 8; i++ {
			time.Sleep(time.Duration(rand.IntN(5000)) * time.Microsecond)
			fmt.Printf("chatter %s %d %d\n", args[1], i, rand.IntN(1000))
		}
	case "netdial":
		netRound(args[1])
	default:
		os.Exit(2)
	}
}

// netEpoch is the simulator's realtime start, 2026-01-01T00:00:00Z, in Unix
// ns. Under mangosim the wall clock of every node and of every child is this
// plus the virtual time since the run started, so they all report the same
// at= for one instant.
const netEpoch = int64(1767225600) * 1e9

// netAt are the times since the run started at which a client of netServe
// writes "ping k" (k is 1 to 5): before the partition of
// TestProcPartitionCutsChildSockets (300ms to 1300ms), at its start, inside
// it, at its end and after it.
var netAt = []time.Duration{100 * time.Millisecond, 300 * time.Millisecond, 500 * time.Millisecond, 1300 * time.Millisecond, 2000 * time.Millisecond}

// netMs is the virtual time since the run started, in ms.
func netMs() int64 { return (time.Now().UnixNano() - netEpoch) / 1e6 }

// netUntil sleeps until the virtual time d since the run started.
func netUntil(d time.Duration) {
	time.Sleep(time.Unix(0, netEpoch).Add(d).Sub(time.Now()))
}

// netRound is the client of the "netserve" mode: "netparent" runs it in the
// node's own process and "netchild" in an os/exec child (helper mode
// "netdial"). It dials addr at netAt[0], writes "ping k" at each netAt and
// reads the answers in a goroutine, so that every write and every answer
// has its own RESULT line at its own time (at= is netMs()).
func netRound(addr string) {
	netUntil(netAt[0])
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		res("net dial %v", err)
		return
	}
	defer conn.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		br := bufio.NewReader(conn)
		for range netAt {
			line, err := br.ReadString('\n')
			if err != nil {
				res("net read %v", err)
				return
			}
			res("net reply=%q at=%d", strings.TrimSpace(line), netMs())
		}
	}()
	for i, at := range netAt {
		netUntil(at)
		_, err := fmt.Fprintf(conn, "ping %d\n", i+1)
		res("net sent=%d err=%v at=%d", i+1, err, netMs())
	}
	<-done
}

// netServe listens on addr and answers each line it reads with the same
// line: one RESULT line per accepted connection and one per line read, at=
// the virtual time it read the line (netMs()).
func netServe(addr string) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		res("netserve listen %v", err)
		return
	}
	defer ln.Close()
	for k := 1; ; k++ {
		conn, err := ln.Accept()
		if err != nil {
			res("netserve accept %v", err)
			return
		}
		res("netserve accepted=%d at=%d", k, netMs())
		go func() {
			defer conn.Close()
			br := bufio.NewReader(conn)
			for {
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				at := netMs()
				if _, err := fmt.Fprint(conn, line); err != nil {
					res("netserve write %v", err)
					return
				}
				res("netserve got=%q at=%d", strings.TrimSpace(line), at)
			}
		}()
	}
}
