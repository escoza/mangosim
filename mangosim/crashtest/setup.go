package crashtest

// Setup runs f with fault injection held off: the disk and net faults of
// MANGOSIM_FAULTS start when f returns. Outside mangosim it only calls f.
//
// Under `mangosim exec`, entering Setup closes the test's fault window, and
// leaving it reopens that window — on every path out of f: return, panic,
// t.Fatal/t.Skip. A panic is not caught here: it goes on with the value and
// the output Go would print without Setup. Nothing is drawn or counted while
// held, and the op numbers continue when the window reopens, so
// MANGOSIM_PLAN, replay, shrink and MANGOSIM_FAULTS_MIN all behave: a forced
// minimum fault falls on the first eligible operation after the setup, never
// inside it.
//
// Setups nest and overlap (goroutines, parallel subtests): the window is
// held while at least one Setup is open, so one parallel test's Setup also
// holds the others' faults. A hold left open at its test's verdict line is
// dropped, so the next test is not held too. A hold opened before any test
// (TestMain wrapping m.Run, with a TB of your own) stays for the whole run
// and ends at its release or the run's end. A run whose tests never call
// Setup is unchanged byte for byte; with MANGOSIM_FAULTS=none Setup adds no
// trace line; under plain `go test` it only calls f. See
// docs/exec.md#faults-after-setup.
//
// Experimental: may change in any 0.x release.
func Setup(t TB, f func()) {
	t.Helper()
	id := setupHold()
	done := false
	defer func() { setupRelease(id, !done) }()
	f()
	done = true
}
