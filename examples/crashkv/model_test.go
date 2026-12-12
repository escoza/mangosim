package crashkv

import (
	"errors"
	"math/rand/v2"
	"os"
	"runtime"
	"testing"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

// TestCrashKVModel drives Store through crashtest.KVModel inside
// crashtest.CrashRecover, using TestCrashKV's MANGOSIM_DEMO_BUG switch.
func TestCrashKVModel(t *testing.T) {
	bug, err := ParseBug(os.Getenv("MANGOSIM_DEMO_BUG"))
	if err != nil {
		t.Fatal(err)
	}
	runCrashKVModel(t, bug, 0, 0)
}

func runCrashKVModel(t *testing.T, bug Bug, failPut, failDel int) {
	var m *crashtest.KVModel
	errInj := errors.New("injected")
	crashtest.CrashRecover(t, func(c *crashtest.Crash) {
		s, err := Open(c.Dir, bug, defaultChunk)
		if err != nil {
			t.Fatalf("open before workload: %v", err)
		}
		m = crashtest.NewKVModel(c, false)
		r, puts, dels := rand.New(rand.NewPCG(1, 2)), 0, 0
		for i := range 120 {
			key := uint32(r.IntN(8))
			if i < 8 {
				key = uint32(i)
			}
			if i >= 8 && r.IntN(3) == 0 {
				op, k := m.Delete(key)
				err = errInj
				if dels++; dels != failDel {
					err = s.Delete(k)
				}
				op.Done(err)
			} else {
				op, k, v := m.Put(key, (4<<10)+r.IntN(12<<10))
				err = errInj
				if puts++; puts != failPut {
					err = s.Put(k, v)
				}
				op.Done(err)
			}
			if err != nil {
				break
			}
		}
		_ = s.Close()
	}, func(c *crashtest.Crash) {
		s, err := Open(c.Dir, bug, defaultChunk)
		if err != nil {
			t.Fatalf("%s: Open: %v", crashtest.RuleOpensAfterCrash, err)
		}
		defer s.Close()
		m.Check(t, c, s.Get)
	})
}

func TestCrashKVModelStoreError(t *testing.T) {
	t.Run("put", func(t *testing.T) { runCrashKVModel(t, BugNone, 10, 0) })
	t.Run("delete", func(t *testing.T) { runCrashKVModel(t, BugNone, 0, 1) })
}

func TestCrashKVModelNativeBugs(t *testing.T) {
	if runtime.GOOS == "wasip1" {
		return
	}
	for _, bug := range []Bug{BugNone, BugNoSync, BugDeleteNoSync, BugNoCRC, BugStrictOpen} {
		t.Run(string(bug)+"-native", func(t *testing.T) {
			t.Setenv("MANGOSIM_DEMO_BUG", string(bug))
			TestCrashKVModel(t)
		})
	}
}
