// Reach fix G entries (syscall coverage round 2, PR 7): the two census
// dependencies whose missing piece is a platform file each. They live here,
// not in compat.go, so the Modules registry stays under the file size limit
// (R17); the table calls them by one line each.

package compat

// gosigar is the cloudfoundry/gosigar entry: one file per platform and none
// for wasip1, so the seven methods the untagged files call have no
// definition. Upstream ships no stub for a platform without a sigar backend;
// sigar_windows.go returns ErrNotImplemented from the methods it cannot
// answer, and sigar_wasip1.go is that answer for wasip1.
func gosigar(version string, census ...string) Module {
	return Module{
		Path: "github.com/cloudfoundry/gosigar", Version: version,
		Add:    []string{"sigar_wasip1.go"},
		Kind:   "add",
		Note:   "sigar_wasip1.go for wasip1: the seven methods the untagged files call (Cpu.Get, LoadAverage.Get, Mem.Get, Mem.GetIgnoringCGroups, Swap.Get, FileSystemUsage.Get and (*ProcTime).Get) return gosigar's own ErrNotImplemented, as sigar_windows.go does for a platform with no sigar backend; nothing is invented",
		Census: census,
	}
}

// theine is the Yiling-J/theine-go entry: xruntime.CacheLineSize is
// unsafe.Sizeof(cpu.CacheLinePad{}), and on wasm golang.org/x/sys/cpu's
// cpu_wasm.go makes CacheLinePad an empty struct, so the constant is 0 and
// the [CacheLineSize - 8]byte paddings in internal/{buffer,counter,rbmutex}.go
// overflow uintptr. xruntime.go carries no build constraint, so the entry
// replaces it (upstream's file with //go:build !wasip1, byte for byte below
// the header and constraint) and adds the wasip1 definition, 64 (x86-64's
// cache line), padding only.
func theine(version string, census ...string) Module {
	return Module{
		Path: "github.com/Yiling-J/theine-go", Version: version,
		Add:     []string{"internal/xruntime/xruntime_wasip1.go"},
		Replace: map[string]string{"internal/xruntime/xruntime.go": "819903d589a3ab00bc3c5a332d5eddb9c153c6510c57ae236fb63ff3f062d451"},
		Kind:    "add",
		Note:    "internal/xruntime/xruntime_wasip1.go for wasip1 (CacheLineSize 64, x86-64's cache line, padding only: upstream's unsafe.Sizeof(cpu.CacheLinePad{}) is 0 on wasm and the [CacheLineSize - 8]byte paddings in internal/{buffer,counter,rbmutex}.go overflow uintptr); xruntime.go replaced by upstream's file with //go:build !wasip1, so its definition leaves the wasip1 build",
		Census:  census,
	}
}
