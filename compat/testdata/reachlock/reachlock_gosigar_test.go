// reachlock_gosigar_test.go is the guest test of the cloudfoundry/gosigar
// v1.3.6 add (sigar_wasip1.go): TestReachFixGUnderHost copies it into a probe
// module over the package's API. gosigar has one file per platform and none
// for wasip1, so the seven methods the untagged files call had no definition;
// the add is upstream's own answer for a platform with no sigar backend
// (sigar_windows.go returns ErrNotImplemented), and every one of them must
// return gosigar's ErrNotImplemented rather than a panic, a link error or an
// invented number. The nil-return mutant of TestReachFixGMutants fails here.

package main

import (
	"errors"
	"fmt"
	"testing"

	"github.com/cloudfoundry/gosigar"
)

func TestReachGosigar(t *testing.T) {
	calls := []struct {
		name string
		err  error
	}{
		{"Cpu.Get", (&sigar.Cpu{}).Get()},
		{"LoadAverage.Get", (&sigar.LoadAverage{}).Get()},
		{"Mem.Get", (&sigar.Mem{}).Get()},
		{"Mem.GetIgnoringCGroups", (&sigar.Mem{}).GetIgnoringCGroups()},
		{"Swap.Get", (&sigar.Swap{}).Get()},
		{"FileSystemUsage.Get", (&sigar.FileSystemUsage{}).Get("/")},
		{"ProcTime.Get", (&sigar.ProcTime{}).Get(1)},
	}
	for _, c := range calls {
		if !errors.Is(c.err, sigar.ErrNotImplemented) {
			t.Errorf("%s = %v, want sigar.ErrNotImplemented", c.name, c.err)
		}
	}
	fmt.Printf("REACH GOSIGAR %d methods ErrNotImplemented\n", len(calls))
}
