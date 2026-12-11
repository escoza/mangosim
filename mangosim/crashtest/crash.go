// Package crashtest is a crash/recover test helper for storage code: it
// checks that what a store acknowledged survives a power loss.
//
//	crashtest.CrashRecover(t,
//		func(c *crashtest.Crash) { // write
//			s := open(c.Dir)
//			s.Put("k1")
//			s.Sync()
//			c.Ack("k1") // by the store's contract, k1 is durable now
//		},
//		func(c *crashtest.Crash) { // recover: runs on the bytes that survived
//			s := open(c.Dir)
//			for _, k := range c.Acked() {
//				if !s.Has(k) {
//					t.Errorf("lost acked key %s", k)
//				}
//			}
//		})
//
// Under `go test -exec 'mangosim exec'` write runs to its end; the seed picks
// one disk operation of write as the crash point; the host's disk model
// decides what a power loss right after that operation leaves; Dir is
// replaced by exactly those bytes, and recover runs on them. Acked holds the
// keys acked up to the crash point. Under plain `go test`, or a mangosim run
// with the crash mode off, both funcs run with no crash, Acked is every
// acked key, Crashed is false, and one log line says no crash was injected.
// Under MANGOSIM_PLAN a plan with no crash point for the scope runs it the
// same way but silently, and so does a plan whose point lies past the
// scope's last disk operation (the store changed since the plan was
// recorded): the scope runs with no crash and nothing is logged here, while
// mangosim exec names the unreached point in its summary (docs/exec.md,
// "Crash and recover"). Under mangosim exec with the seeded crash mode, a
// write that changes nothing on the disk gets no crash too; the log line
// then says so, apart from the line of a run that cannot crash.
//
// write is not interrupted, and the process is not restarted: recover runs
// in the process that ran write, so it should open a fresh store value on
// Dir rather than reuse one write made. The host side is the crash scope of
// package host (host/SPEC.md "Crash scope").
//
// Experimental: the package, its names and its behaviour may change in any
// 0.x release.
package crashtest

import (
	"os"
	"strconv"
	"sync"
)

// TB is the part of testing.TB that CrashRecover uses, so *testing.T and
// *testing.B satisfy it and the package does not link package testing into
// a guest that never calls it.
//
// Experimental: may change in any 0.x release.
type TB interface {
	Helper()
	Logf(format string, args ...any)
	Fatalf(format string, args ...any)
	TempDir() string
}

// Crash is the handle write and recover share: the directory under test and
// the keys write acknowledged.
//
// Experimental: may change in any 0.x release.
type Crash struct {
	// Dir is the directory under test: a new empty directory below
	// t.TempDir() that CrashRecover made. write keeps its files here; after a
	// crash it holds exactly what survived the power loss.
	//
	// Experimental: may change in any 0.x release.
	Dir string

	mu      sync.Mutex // guards acks, k, crashed and wroteNothing: Ack may be called from several goroutines
	acks    []ack      // every Ack, in call order
	k       int64      // the candidate disk operation the crash followed; meaningful when crashed
	crashed bool       // the host injected a crash: Dir holds the crashed image
	// wroteNothing: the host's run crashes at a seeded disk operation, but
	// this scope counted none, so write changed nothing on the disk and no
	// crash could be injected. False with no host and under the crash mode
	// off, where no crash was expected.
	wroteNothing bool
}

// crash_end's answers below 1 (host/crashscope.go crashEnd): 0 is no crash
// under CrashPlan, -1 no crash otherwise, -2 a run that crashes at a seeded
// disk operation but a scope that counted none, and below -2 a failed
// graft, of errno -(k+2).
const (
	crashEndNone  = -1 // no crash: no host, the crash mode off, or a scope left open
	crashEndEmpty = -2 // CrashSeeded, and the scope counted no disk operation
)

// ack is one Ack call: the key and the host's candidate count when it was
// made.
type ack struct {
	mark int64  // crash_mark() at the call: the disk operations the key's durability rests on
	key  string // the user's key
}

// Ack records that key is durable by the store's contract: the store has
// done what it promises makes key survive a power loss. A crash after this
// call must not lose it; a crash before it may.
//
// Experimental: may change in any 0.x release.
func (c *Crash) Ack(key string) {
	m := crashMark()
	c.mu.Lock()
	c.acks = append(c.acks, ack{mark: m, key: key})
	c.mu.Unlock()
}

// Acked returns the acked keys the crashed image must hold, in Ack order:
// after a crash, those acked before the disk operation after which the
// power was lost (every operation an earlier Ack rests on is in the image);
// during write, and with no crash, every acked key.
//
// Experimental: may change in any 0.x release.
func (c *Crash) Acked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []string{}
	for _, a := range c.acks {
		if !c.crashed || a.mark <= c.k {
			out = append(out, a.key)
		}
	}
	return out
}

// Crashed reports whether a crash was injected: true in recover when Dir
// holds the image of a power loss, false during write and in a run with no
// crash (plain go test, the crash mode off, or a write that changed nothing
// on the disk).
//
// Experimental: may change in any 0.x release.
func (c *Crash) Crashed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.crashed
}

// nothingWritten reports whether the host's run crashes at a seeded disk
// operation but this scope counted none: write changed nothing on the disk,
// so no crash could be injected (RunKV fails such a run as vacuous).
func (c *Crash) nothingWritten() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wroteNothing
}

// CrashRecover runs write, then recover, on a new directory c.Dir, with a
// power loss between them when the host injects one (see the package
// comment). If write fails the test (t.Fatalf, t.FailNow), recover does not
// run. Calls do not overlap: a CrashRecover while another one's write runs
// (parallel subtests) fails the test.
//
// Experimental: may change in any 0.x release.
func CrashRecover(t TB, write, recover func(c *Crash)) {
	t.Helper()
	crashRecover(t, write, recover, crashArm, crashEnd)
}

// crashRecover is CrashRecover with the host's crash_arm and crash_end
// passed in, so a native test can drive a refusal and a failed graft
// (crash_test.go TestCrashRecoverHostErrors). Only CrashRecover passes the
// host's, so the imports stay reachable from it alone
// (TestEventOnlyGuestImportsNoCrash).
func crashRecover(t TB, write, recover func(c *Crash), arm func(dir string) uint32, end func() int64) {
	t.Helper()
	dir, err := os.MkdirTemp(t.TempDir(), "crash")
	if err != nil {
		t.Fatalf("crashtest: %v", err)
	}
	if e := arm(dir); e != 0 {
		t.Fatalf("crashtest: the host refused a crash scope on %s: %s", dir, armErr(e))
	}
	c := &Crash{Dir: dir}
	ended := false
	defer func() {
		if !ended { // write failed the test or panicked: close the scope, skip recover
			end()
		}
	}()
	write(c)
	k := end()
	ended = true
	switch {
	case k < crashEndEmpty:
		t.Fatalf("crashtest: the host could not replace %s with the crashed image: errno %d", dir, -(k + 2))
	case k == crashEndNone, k == crashEndEmpty:
		// One Logf call for both answers: shrink -exec keys a failure by
		// its t.Log locations (failKey), and a plan re-run of a seeded
		// run's empty scope answers -1 where the run answered -2.
		why := "not under mangosim exec, the crash mode is off, or write changed nothing on the disk"
		if k == crashEndEmpty {
			why = "the run crashes at a seeded disk operation, but this scope counted none: write changed nothing on the disk"
			c.mu.Lock()
			c.wroteNothing = true
			c.mu.Unlock()
		}
		t.Logf("crashtest: no crash was injected (%s); recover runs on %s as write left it", why, dir)
	case k == 0:
		// CrashPlan with no crash-point for this scope: stay silent so
		// shrink -exec's failKey does not see a log line the seeded run
		// did not print.
	default:
		c.mu.Lock()
		c.crashed, c.k = true, k
		c.mu.Unlock()
	}
	recover(c)
}

// armErr names crash_arm's WASI errno for the failure message.
func armErr(e uint32) string {
	switch e {
	case errnoBUSY:
		return "another CrashRecover is running (EBUSY): calls do not overlap, so parallel subtests cannot each call it"
	case errnoACCES:
		return "the directory is not below the node's TMPDIR (EACCES)"
	case errnoNOTSUP:
		// crashArm refuses a disk with picks, the plan's disk-pick events
		// and Config.DiskPicks (host/pick.go diskPicks): the scope's own
		// disk calls would move a pick's op number. cmd/mangosim sets no
		// Config.DiskPicks, so under mangosim exec the plan is the source;
		// a MANGOSIM_FAULTS profile alone makes no pick.
		return "the node's disk has disk picks (a disk-pick event in the plan): a pick names a disk operation by number, and a crash scope would move that number (ENOTSUP)"
	}
	return "errno " + strconv.FormatUint(uint64(e), 10)
}

// WASI errno values crash_arm returns (host/crashscope.go crashArm).
const (
	errnoACCES  = 2
	errnoBUSY   = 10
	errnoNOTSUP = 58
)
