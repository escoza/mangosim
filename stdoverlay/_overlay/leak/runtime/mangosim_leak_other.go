// Added to package runtime by mangosim's "leak" overlay set
// (stdoverlay/leak.go); not part of the Go distribution.

//go:build !wasip1

package runtime

import _ "unsafe" // go:linkname

// os_mangosimBeforeExit is os.mangosimBeforeExit, which os.Exit calls (the
// set's replacement of os/proc.go). Off wasip1 it is a no-op: the settle and
// the report are mangosim.leak_settle and mangosim.leak_report, which only
// the mangosim host exports (mangosim_leak_wasip1.go).
//
//go:linkname os_mangosimBeforeExit os.mangosimBeforeExit
func os_mangosimBeforeExit(code int) {}
