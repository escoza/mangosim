package host

// Wall-time accounting by category, enabled by Config.Prof, and wrapProf,
// the one wrapper every host import the host defines passes through, which
// carries the accounting, the spin count (Config.SpinYield, spinyield.go)
// and the host-call wall check (Config.WallLimitCalls, wallStop). Execution in a
// Sim is strictly serialized (one guest or the scheduler runs at a time), so a
// single "current category" clock per Sim attributes every nanosecond of a
// run to exactly one category. The accounting never touches simulation state
// and so cannot change a trace.

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/sys"
)

type (
	contextT = context.Context
	moduleT  = api.Module
)

type Cat int

const (
	CatSched    Cat = iota // scheduler loop, runnable scan, trace hashing glue
	CatInst                // wazero InstantiateModule up to the guest's first import call
	CatBoot                // guest code from its first import call until its first blocking poll_oneoff
	CatGuest               // guest code after boot (wasm execution, excluding host calls)
	CatNet                 // host calls: sockets, poll_oneoff, simnet bookkeeping
	CatDisk                // host calls: WASI file functions on the simulated disk
	CatHostMisc            // host calls: clock, random, stdout, fdstat
	CatEvNet               // event queue: segment / SYN / FIN / RST delivery
	CatEvFault             // event queue: kills, restarts, pauses, clock steps, crashes
	CatTeardown            // module close after exit or kill
	CatEnd                 // end of run: terminating nodes, trace sha256, finals
	CatRestore             // snapshot restore (fork mode)
	nCat
)

var catNames = [nCat]string{"sched", "instantiate", "boot (guest)", "guest cpu", "host: net+poll", "host: disk", "host: clock/rand/stdout", "events: net", "events: faults", "teardown", "end of run", "snapshot restore"}

// Prof aggregates category times over many runs (safe for concurrent runs).
type Prof struct {
	mu      sync.Mutex          // guards every field
	D       [nCat]time.Duration // wall time per category, indexed by Cat
	Compile time.Duration       // wall time spent compiling the guest wasm (once per process)
	Check   time.Duration       // wall time spent in the checks (AddCheck)
	Runs    int                 // runs merged in (merge)
	Calls   int64               // host calls
}

func (p *Prof) AddCheck(d time.Duration) {
	p.mu.Lock()
	p.Check += d
	p.mu.Unlock()
}

func (p *Prof) merge(s *Sim) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range s.prof.pacc {
		p.D[i] += s.prof.pacc[i]
	}
	p.Runs++
	p.Calls += s.prof.pcalls
}

// Report writes a table: category, total, per run, share of the run total
// (compile and check are listed separately).
func (p *Prof) Report(w io.Writer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var tot time.Duration
	for _, d := range p.D {
		tot += d
	}
	tot += p.Check
	runs := p.Runs
	if runs == 0 {
		runs = 1
	}
	fmt.Fprintf(w, "| category | total | per run | share |\n|---|---|---|---|\n")
	row := func(name string, d time.Duration) {
		fmt.Fprintf(w, "| %s | %v | %v | %.1f%% |\n", name, d.Round(time.Millisecond), (d / time.Duration(runs)).Round(10*time.Microsecond), 100*float64(d)/float64(tot))
	}
	for i, d := range p.D {
		if d > 0 {
			row(catNames[i], d)
		}
	}
	row("checker", p.Check)
	fmt.Fprintf(w, "| (compile, once per process) | %v | | |\n", p.Compile.Round(time.Millisecond))
	fmt.Fprintf(w, "runs=%d host_calls/run=%d accounted/run=%v\n", p.Runs, p.Calls/int64(runs), (tot / time.Duration(runs)).Round(time.Millisecond))
}

// acct charges the time since the last switch to the current category and
// switches to c. It returns the previous category.
func (s *Sim) acct(c Cat) Cat {
	if s.cfg.Prof == nil {
		return c
	}
	now := time.Now()
	s.prof.pacc[s.prof.pcat] += now.Sub(s.prof.plast)
	s.prof.plast = now
	prev := s.prof.pcat
	s.prof.pcat = c
	return prev
}

// wallStop is the Config.WallLimitCalls check at the entry of every host
// call (wrapProf). Past the run's wallEnd (Config.WallLimit) the calling
// guest is unwound as a killed node is, flushOut then exit 137, and the
// loop's own wallEnd test ends the run with ErrWallLimit. It runs on the
// guest's goroutine while the scheduler waits for the step, so it owns the
// sim's state as kill does, and it reads the wall clock only: no draw, no
// trace line, no virtual time (R12). An armed run always has a wallEnd:
// checkWallLimitCalls refuses WallLimitCalls without WallLimit, and run
// sets wallEnd before any guest starts.
func (s *Sim) wallStop(n *node) {
	if n == nil || !time.Now().After(s.wch.wallEnd) {
		return
	}
	n.flushOut()
	panic(sys.NewExitError(137))
}

func guestCat(n *node) Cat {
	if n.booted {
		return CatGuest
	}
	return CatBoot
}

var diskCalls = map[string]bool{
	"path_open": true, "path_create_directory": true, "path_remove_directory": true, "path_unlink_file": true,
	"path_rename": true, "path_filestat_get": true, "fd_readdir": true, "fd_seek": true, "fd_tell": true,
	"fd_pread": true, "fd_pwrite": true, "fd_sync": true, "fd_datasync": true, "fd_filestat_set_size": true,
	"fd_allocate": true,
}

var netCalls = map[string]bool{
	"poll_oneoff": true, "sock_accept": true, "sock_shutdown": true, "sock_recv": true, "sock_send": true,
	"sock_listen": true, "sock_dial": true, "sock_name": true, "fd_close": true,
}

// wrapProf wraps a host function with category accounting. fd_read/fd_write
// are charged to disk or net by fd type at call time. It is also where
// every host call is counted for Config.SpinYield and checked for
// Config.WallLimitCalls, so an import defined outside it would dodge both:
// every NewFunctionBuilder of the package exports through it
// (TestEveryImportIsWrapped).
func (s *Sim) wrapProf(name string, f fn) fn {
	c := CatHostMisc
	switch {
	case diskCalls[name]:
		c = CatDisk
	case netCalls[name]:
		c = CatNet
	}
	rw := name == "fd_read" || name == "fd_write"
	prof := func(ctx contextT, m moduleT, st []uint64) {
		if s.cfg.Prof == nil {
			f(ctx, m, st)
			return
		}
		s.prof.pcalls++
		cc := c
		if rw {
			fd := int32(st[0])
			if n := s.node(m); n != nil && fd > 2 {
				if n.file(fd) != nil {
					cc = CatDisk
				} else {
					cc = CatNet
				}
			}
		}
		s.acct(cc)
		f(ctx, m, st)
		if n := s.node(m); n != nil {
			s.acct(guestCat(n))
		}
	}
	spin := !noSpinCount[name]
	return func(ctx contextT, m moduleT, st []uint64) {
		if s.cfg.WallLimitCalls {
			s.wallStop(s.node(m))
		}
		if spin && s.cfg.SpinYield > 0 {
			s.countSpin(m)
		}
		if s.wk != nil {
			s.wakeCall(s.node(m), name)
		}
		g := s.cfg.GuestProf
		if g == nil {
			prof(ctx, m, st)
			return
		}
		// The guest leaves guest code for the import (guestprof.go). Not
		// deferred: a killed guest unwinds by panic and stays out.
		n := s.node(m)
		s.guestOut(n)
		pending := g.hostEnter()
		prof(ctx, m, st)
		g.hostExit(pending)
		s.guestIn(n)
	}
}
