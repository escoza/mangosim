package stdoverlay

// Leak adds an end-of-test goroutine report to a guest (EXPERIMENTAL). A
// test that passes can leave goroutines parked in socket reads which a fault
// silenced (a half-open connection, a silent prober): with no read deadline
// they never learn that the peer is gone. The runtime exits a process
// without another host call after testing's generated main calls
// os.Exit(m.Run()), so the last place the host can look at the process is
// that call. The set hooks it:
//
//   - os/proc.go: upstream's file, one hash from go1.24.4 to go1.27.3, plus
//     one marked region: os.Exit calls mangosimBeforeExit(code) right before
//     runtime_beforeExit. Nothing else differs (TestLeakProcIsUpstreamPlusHook).
//   - runtime/mangosim_leak_wasip1.go (added): the hook. It asks the host
//     how long the process runs on (mangosim.leak_settle: nanoseconds, 0
//     for none) and sleeps that long when the host says so, as any goroutine
//     sleeps, so guest timers (read deadlines) fire; then it hands the host
//     the goroutines parked in a socket read and the stack of every
//     goroutine (mangosim.leak_report).
//   - runtime/mangosim_leak_other.go (added): the hook is a no-op off wasip1.
//
// Deps:
//
//   - runtime/netpoll_wasip1.go: the netpoller's table pds and its lock mtx,
//     which the collector of parked readers reads.
//   - runtime/netpoll.go: pollDesc.fd, pollDesc.rg and pdWait (rg is the
//     parked goroutine while it exceeds pdWait, netpollblock). go1.24.4's
//     file differs from go1.25.0's only in the fd sequence tagging and the
//     padding of a poll descriptor.
//
// timeSleep and Stack (runtime/time.go, runtime/mprof.go) are called under
// the names time.Sleep and debug.Stack call them; a Go release that changes
// them fails the build, not a run, so they are not pinned.
//
// What the host makes of the report (how long to settle, what counts as a
// leak) is the host's, not the set's; until host grows it the host answers 0
// and the hook returns at once, so a guest built with the set runs as one
// built without it.
//
// Only the hook makes the set's imports, and the linker keeps it only where
// os.Exit is reachable: a program that does not link os imports neither
// (TestLeakOverlayDeadCode), and so do they identify the set.
var Leak = Set{
	Name: "leak",
	Desc: "leak overlay",
	Files: []File{
		{Rel: "os/proc.go", Pins: []Pin{pin("54ed65b25fe5251adb4b7799117f38ba0b2176610f2d21b333a7a5745e988200", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
		{Rel: "runtime/mangosim_leak_wasip1.go"}, // added
		{Rel: "runtime/mangosim_leak_other.go"},  // added
	},
	Deps: []File{
		{Rel: "runtime/netpoll_wasip1.go", Pins: []Pin{pin("5462ad1c05a38ba052d77b3795fb284e2606471585ef5faef4f99cc27f400082", "go1.24.4", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3")}},
		{Rel: "runtime/netpoll.go", Pins: []Pin{
			pin("5e51769ba4a9cea1b0ec54c847c847c8ebbc2cf8ef9c470a34fe7cf0d4c8b743", "go1.24.4"),
			pin("f7c606d3fa0a3b9499fd5f42b81918a98f0b99a6029fca2010cabc710fc9ea65", "go1.25.0", "go1.26.10", "go1.27.0", "go1.27.3"),
		}},
	},
	Imports: []string{"mangosim.leak_settle", "mangosim.leak_report"},
}
