package host

import (
	"context"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/tetratelabs/wazero/api"
)

// xsysCall is one call of an emulated xsys host function, as the overlay
// makes it, on a Sim and its module; it returns the errno the host answered.
type xsysCall func(s *Sim, m api.Module) uint64

// xsysMod is a module of mem bytes of memory naming node n ("" names no node
// of the Sim), for the tests that call the xsys handlers without a guest.
func xsysMod(n string, mem int) stubMod {
	return stubMod{name: n, mem: stubMem{b: make([]byte, mem)}}
}

// xsysGetrlimitCall is getrlimit(resource) into offset ptr.
func xsysGetrlimitCall(resource int32, ptr uint32) xsysCall {
	return func(s *Sim, m api.Module) uint64 {
		st := []uint64{uint64(uint32(resource)), uint64(ptr)}
		s.xsysGetrlimit(context.Background(), m, st)
		return st[0]
	}
}

// xsysSetrlimitCall is setrlimit(resource) of {Cur, Max}, which the call
// stores at offset 0 before the handler reads them from offset ptr.
func xsysSetrlimitCall(resource int32, cur, mx uint64, ptr uint32) xsysCall {
	return func(s *Sim, m api.Module) uint64 {
		var b [16]byte
		binary.LittleEndian.PutUint64(b[0:], cur)
		binary.LittleEndian.PutUint64(b[8:], mx)
		m.Memory().Write(0, b[:])
		st := []uint64{uint64(uint32(resource)), uint64(ptr)}
		s.xsysSetrlimit(context.Background(), m, st)
		return st[0]
	}
}

// xsysUnameCall is uname() into offset ptr.
func xsysUnameCall(ptr uint32) xsysCall {
	return func(s *Sim, m api.Module) uint64 {
		st := []uint64{uint64(ptr)}
		s.xsysUname(context.Background(), m, st)
		return st[0]
	}
}

// xsysThen is a and then b, on the same Sim: the errno b answered.
func xsysThen(a, b xsysCall) xsysCall {
	return func(s *Sim, m api.Module) uint64 {
		a(s, m)
		return b(s, m)
	}
}

// xsysPath is one return path of an emulated xsys host function.
type xsysPath struct {
	name  string   // the path
	node  string   // the module's node; "": no node of the Sim has that name
	call  xsysCall // the path's call, on the module of node
	read  xsysCall // a call that reads the table the path belongs to, made before it on n0.0's module
	errno uint64   // what the host answers

	// Emulated after the call on a fresh Sim, and after read, then the call.
	fresh, after []string
}

// xsysPaths is every return path of xsysGetrlimit, xsysSetrlimit and
// xsysUname. Setrlimit's two comparisons (Cur against Max, Max against the
// hard limit) each have rows at equality and on either side; the other two
// rows after a read of the other table pin that a path neither clears nor
// sets a flag of a table it does not read.
func xsysPaths() []xsysPath {
	const (
		nofile = 7       // RLIMIT_NOFILE
		hard   = 1 << 20 // its hard limit in xsysRlimits
		far    = 1 << 30 // an offset past the module's memory: EFAULT
	)
	get, getUts := xsysGetrlimitCall(nofile, 0), xsysUnameCall(0) // a read of each table
	set := func(cur, mx uint64) xsysCall { return xsysSetrlimitCall(nofile, cur, mx, 0) }
	rlimit, uts := []string{"rlimit"}, []string{"uname"}
	const n = "n0.0"
	return []xsysPath{
		{name: "getrlimit resource 16", node: n, call: xsysGetrlimitCall(16, 0), read: get, errno: errnoINVAL, after: rlimit},
		{name: "getrlimit resource -1", node: n, call: xsysGetrlimitCall(-1, 0), read: get, errno: errnoINVAL, after: rlimit},
		{name: "getrlimit no node", node: "", call: get, read: get, errno: errnoINVAL, after: rlimit},
		{name: "getrlimit EFAULT", node: n, call: xsysGetrlimitCall(nofile, far), read: get, errno: errnoFAULT, after: rlimit},
		{name: "getrlimit ok", node: n, call: get, read: get, errno: 0, fresh: rlimit, after: rlimit},

		{name: "setrlimit resource 16", node: n, call: xsysSetrlimitCall(16, 1, 1, 0), read: get, errno: errnoINVAL, after: rlimit},
		{name: "setrlimit resource -1", node: n, call: xsysSetrlimitCall(-1, 1, 1, 0), read: get, errno: errnoINVAL, after: rlimit},
		{name: "setrlimit no node", node: "", call: set(1, 1), read: get, errno: errnoINVAL, after: rlimit},
		{name: "setrlimit EFAULT", node: n, call: xsysSetrlimitCall(nofile, 1, 1, far), read: get, errno: errnoFAULT, after: rlimit},
		{name: "setrlimit Cur above Max after a uname read", node: n, call: set(10, 5), read: getUts, errno: errnoINVAL, after: uts},
		// Cur against Max (at equality and on each side) for Max below, at and above the hard limit.
		{name: "setrlimit Cur below Max, Max below hard", node: n, call: set(hard-2, hard-1), read: get, errno: 0, fresh: rlimit, after: rlimit},
		{name: "setrlimit Cur = Max, Max below hard", node: n, call: set(hard-1, hard-1), read: get, errno: 0, fresh: rlimit, after: rlimit},
		{name: "setrlimit Cur above Max, Max below hard", node: n, call: set(hard, hard-1), read: get, errno: errnoINVAL, after: rlimit},
		{name: "setrlimit Cur below Max, Max = hard", node: n, call: set(hard-1, hard), read: get, errno: 0, fresh: rlimit, after: rlimit},
		{name: "setrlimit Cur = Max, Max = hard", node: n, call: set(hard, hard), read: get, errno: 0, fresh: rlimit, after: rlimit},
		{name: "setrlimit Cur above Max, Max = hard", node: n, call: set(hard+1, hard), read: get, errno: errnoINVAL, after: rlimit},
		{name: "setrlimit Cur below Max, Max above hard", node: n, call: set(hard, hard+1), read: get, errno: errnoPERM, fresh: rlimit, after: rlimit},
		{name: "setrlimit Cur = Max, Max above hard", node: n, call: set(hard+1, hard+1), read: get, errno: errnoPERM, fresh: rlimit, after: rlimit},
		{name: "setrlimit Cur above Max, Max above hard", node: n, call: set(hard+2, hard+1), read: get, errno: errnoINVAL, after: rlimit},
		{name: "setrlimit EPERM against a hard limit an accepted set lowered", node: n,
			call: xsysThen(set(1024, 4096), set(1024, 8192)), read: get, errno: errnoPERM, fresh: rlimit, after: rlimit},

		{name: "uname no node", node: "", call: getUts, read: getUts, errno: errnoFAULT, after: uts},
		{name: "uname EFAULT", node: n, call: xsysUnameCall(far), read: getUts, errno: errnoFAULT, after: uts},
		{name: "uname EFAULT after an rlimit read", node: n, call: xsysUnameCall(far), read: get, errno: errnoFAULT, after: rlimit},
		{name: "uname ok", node: n, call: getUts, read: getUts, errno: 0, fresh: uts, after: uts},
	}
}

// TestXsysEmulatedPaths pins, for every return path of the three emulated
// xsys host functions, the tables the Sim then lists (Result.Emulated): on
// a fresh Sim, a path that reads a table sets its flag and one that reads
// none sets nothing; after a read, no path clears a flag the read set; and
// after a read of both tables, every path leaves both listed, so no
// function sets its flag as a new array that drops the other table's read.
// The handlers run directly on a stubMod, so EFAULT, which no guest can ask
// x/sys/unix for, has its rows.
func TestXsysEmulatedPaths(t *testing.T) {
	sim := func() (*Sim, api.Module) {
		s := &Sim{byName: map[string]*node{"n0.0": {name: "n0.0"}}}
		return s, xsysMod("n0.0", 6*65)
	}
	reads := []xsysCall{xsysGetrlimitCall(7, 0), xsysUnameCall(0)} // a read of each table, in emulatedTables order
	both := []string{"rlimit", "uname"}
	for _, p := range xsysPaths() {
		s, _ := sim()
		if e := p.call(s, xsysMod(p.node, 6*65)); e != p.errno {
			t.Errorf("%s: errno %d, want %d", p.name, e, p.errno)
		}
		if got := s.emulated(); !slices.Equal(got, p.fresh) {
			t.Errorf("%s: Emulated on a fresh Sim %q, want %q", p.name, got, p.fresh)
		}

		s, m := sim()
		p.read(s, m)
		p.call(s, xsysMod(p.node, 6*65))
		if got := s.emulated(); !slices.Equal(got, p.after) {
			t.Errorf("%s: Emulated after a read %q, want %q", p.name, got, p.after)
		}

		s, m = sim()
		for _, r := range reads {
			r(s, m)
		}
		p.call(s, xsysMod(p.node, 6*65))
		if got := s.emulated(); !slices.Equal(got, both) {
			t.Errorf("%s: Emulated after a read of both tables %q, want %q", p.name, got, both)
		}
	}
}
