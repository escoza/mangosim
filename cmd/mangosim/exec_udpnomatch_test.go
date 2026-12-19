package main

// The udpnomatch fixture's exec side (the net-gaps plan, PR B): a UDP send
// that finds no socket is the trace line and the note the timeout verdict
// carries, a run without a miss (and a miss whose verdict is a fail) carries
// neither, and the count is per seed. The fixture's passing tests run
// natively in TestUdpNomatchNative.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const udpnomatchDir = "testdata/exec/udpnomatch"

// udpnomatchNote is the note one miss to 127.0.0.1:9 makes (exec_classify.go
// udpNomatchNote): the fixture's single datagram, its address last.
const udpnomatchNote = "1 UDP datagrams to addresses with no socket (last 127.0.0.1:9)"

// udpnomatchLine is the trace line the host writes for it (trace.FmtUdpNomatch).
const udpnomatchLine = "udp to 127.0.0.1:9: no socket"

// udpnomatchTrace counts the fixture line in a seed's recorded trace.
func udpnomatchTrace(t *testing.T, rec *execRecord) int {
	t.Helper()
	b, err := os.ReadFile(rec.Trace)
	if err != nil {
		t.Fatalf("read %s: %v", rec.Trace, err)
	}
	return strings.Count(string(b), udpnomatchLine)
}

// TestClosedPortIsReported: the fixture sends one datagram to 127.0.0.1:9,
// finds no socket, and stalls in the wait for a reply, so the seed's record
// is the -test.timeout verdict whose reason names the address once, and the
// trace carries the line once. The fixture's own test passes natively
// (TestUdpNomatchNative).
func TestClosedPortIsReported(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, udpnomatchDir), "net")
	rc, out, rep := runExec(t, udpnomatchDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestClosedPortIsReported$")
	if rc == 0 {
		t.Fatalf("exit 0 for a stalled run\n%s", out)
	}
	tt := testByName(rep, "TestClosedPortIsReported")
	if tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("no record for the miss test\n%s", out)
	}
	seed := &tt.Seeds[0]
	if seed.Class != "timeout" {
		t.Fatalf("class %q, want %q (reason %q)", seed.Class, "timeout", seed.Reason)
	}
	if !strings.Contains(seed.Reason, udpnomatchNote) {
		t.Fatalf("reason %q, want it to carry %q", seed.Reason, udpnomatchNote)
	}
	if n := strings.Count(seed.Reason, "127.0.0.1:9"); n != 1 {
		t.Fatalf("reason %q names the address %d times, want once", seed.Reason, n)
	}
	if n := udpnomatchTrace(t, seed); n != 1 {
		t.Fatalf("trace has %d %q lines, want 1", n, udpnomatchLine)
	}
}

// TestNoteCountPerSeed: each seed's record counts its own run's misses. The
// fixture sends one datagram per run, so both seeds' notes say one; a count
// kept across runs (a package-level table, not the per-run Sim) would say two
// on the second seed.
func TestNoteCountPerSeed(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, udpnomatchDir), "net")
	_, out, rep := runExec(t, udpnomatchDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2"}, "-test.run=^TestClosedPortIsReported$")
	tt := testByName(rep, "TestClosedPortIsReported")
	if tt == nil || len(tt.Seeds) != 2 {
		t.Fatalf("no two-seed record for the miss test\n%s", out)
	}
	for i := range tt.Seeds {
		seed := &tt.Seeds[i]
		if seed.Class != "timeout" || !strings.Contains(seed.Reason, udpnomatchNote) {
			t.Fatalf("seed %d: class %q reason %q, want the timeout note %q", seed.Seed, seed.Class, seed.Reason, udpnomatchNote)
		}
	}
}

// TestNoNoteWithoutAMiss: no datagram, no note. The fixture's no-miss shapes
// (an idle server, a client that only reads, a server closed before the
// client dials) pass at every seed with an empty reason, and a run that
// stalls without a datagram (the fixture's TestStallWithoutAMiss, asleep past
// the -test.timeout) keeps the plain -test.timeout reason, so a note at
// count 0 would redden this test.
func TestNoNoteWithoutAMiss(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, udpnomatchDir), "net")
	rc, out, rep := runExec(t, udpnomatchDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:2"}, "-test.run=^TestNoNoteWithoutAMiss$")
	if rc != 0 {
		t.Fatalf("exit %d for the no-miss shapes\n%s", rc, out)
	}
	tt := testByName(rep, "TestNoNoteWithoutAMiss")
	if tt == nil || len(tt.Seeds) != 2 {
		t.Fatalf("no two-seed record for the no-miss shapes\n%s", out)
	}
	for i := range tt.Seeds {
		seed := &tt.Seeds[i]
		if seed.Class != "pass" {
			t.Fatalf("seed %d: class %q (reason %q), want %q", seed.Seed, seed.Class, seed.Reason, "pass")
		}
		if strings.Contains(seed.Reason, "UDP datagrams") {
			t.Fatalf("seed %d: reason %q carries the note on a run without a miss", seed.Seed, seed.Reason)
		}
	}

	_, out, rep = runExec(t, udpnomatchDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestStallWithoutAMiss$")
	tt = testByName(rep, "TestStallWithoutAMiss")
	if tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("no record for the missless stall\n%s", out)
	}
	seed := &tt.Seeds[0]
	if seed.Class != "timeout" {
		t.Fatalf("missless stall: class %q (reason %q), want %q", seed.Class, seed.Reason, "timeout")
	}
	if seed.Reason != "-test.timeout fired in virtual time" {
		t.Fatalf("missless stall: reason %q, want the plain timeout reason without a no-socket note", seed.Reason)
	}
}

// TestNoNoteOnFail: the fixture misses a socket and then fails deliberately.
// The miss is real (the trace carries its line), but the verdict is a fail,
// and the note belongs to a timeout only: the reason carries none.
func TestNoNoteOnFail(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, udpnomatchDir), "net")
	rc, out, rep := runExec(t, udpnomatchDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestNoNoteOnFail$")
	if rc == 0 {
		t.Fatalf("exit 0 for the deliberate failure\n%s", out)
	}
	tt := testByName(rep, "TestNoNoteOnFail")
	if tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("no record for the deliberate failure\n%s", out)
	}
	seed := &tt.Seeds[0]
	if seed.Class != "fail" {
		t.Fatalf("class %q (reason %q), want %q", seed.Class, seed.Reason, "fail")
	}
	if strings.Contains(seed.Reason, "UDP datagrams") {
		t.Fatalf("reason %q carries the note on a fail, want none", seed.Reason)
	}
	if n := udpnomatchTrace(t, seed); n != 1 {
		t.Fatalf("trace has %d %q lines, want the one real miss", n, udpnomatchLine)
	}
}

// TestUdpNomatchNative: the fixture's passing tests pass on the host's own
// stack, in nativeFixture's fresh copy of its source: the miss's send
// succeeds and the reply deadline (or the ICMP) ends the wait
// (TestClosedPortIsReported, TestConnectedWriteIsReported,
// TestSameAddressOnce, TestUdp46MissIsReported), the delivered exchange's
// wait ends on its deadline (TestDeliveredThenStall), and the no-miss shapes
// run under their deadlines (TestNoNoteWithoutAMiss). TestNoNoteOnFail fails
// natively by design (the deliberate failure), so it is not in the -run.
func TestUdpNomatchNative(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the fixture")
	}
	dir := nativeFixture(t, fixtureSrc(t, udpnomatchDir))
	goCmd := nativeGo(nil)
	if goCmd == "" {
		t.Skip("no go tool on PATH")
	}
	cmd := exec.Command(goCmd, "test", "-count=1", "-timeout", "3m", "-run", "^(TestClosedPortIsReported|TestConnectedWriteIsReported|TestSameAddressOnce|TestUdp46MissIsReported|TestDeliveredThenStall|TestWallSpinAfterMiss|TestNoNoteWithoutAMiss)$", ".")
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("native go test of %s: %v\n%s", udpnomatchDir, err, b)
	}
}

// TestConnectedWriteIsReported: the fixture's connected shape (net.DialUDP,
// then Write) misses at the fake's connected Write (fd_fake.go), not at
// writeTo's unconnected send the other tests drive. The record is the
// timeout whose reason carries the note and names the address once, and the
// trace carries the line once.
func TestConnectedWriteIsReported(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, udpnomatchDir), "net")
	rc, out, rep := runExec(t, udpnomatchDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestConnectedWriteIsReported$")
	if rc == 0 {
		t.Fatalf("exit 0 for a stalled run\n%s", out)
	}
	tt := testByName(rep, "TestConnectedWriteIsReported")
	if tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("no record for the connected miss\n%s", out)
	}
	seed := &tt.Seeds[0]
	if seed.Class != "timeout" || !strings.Contains(seed.Reason, udpnomatchNote) {
		t.Fatalf("class %q reason %q, want the timeout note %q", seed.Class, seed.Reason, udpnomatchNote)
	}
	if n := strings.Count(seed.Reason, "127.0.0.1:9"); n != 1 {
		t.Fatalf("reason %q names the address %d times, want once", seed.Reason, n)
	}
	if n := udpnomatchTrace(t, seed); n != 1 {
		t.Fatalf("trace has %d %q lines, want 1", n, udpnomatchLine)
	}
}

// TestDeliveredThenStallHasNoNote: a request and its reply are both
// delivered and the fixture then stalls on a second reply nobody sends. The
// datagrams reached real sockets, so the reason stays the plain
// -test.timeout one and the trace carries no no-socket line: a report on a
// delivered send would name addresses the guest's datagrams reached.
func TestDeliveredThenStallHasNoNote(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, udpnomatchDir), "net")
	rc, out, rep := runExec(t, udpnomatchDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestDeliveredThenStall$")
	if rc == 0 {
		t.Fatalf("exit 0 for a stalled run\n%s", out)
	}
	tt := testByName(rep, "TestDeliveredThenStall")
	if tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("no record for the delivered-then-stall\n%s", out)
	}
	seed := &tt.Seeds[0]
	if seed.Class != "timeout" {
		t.Fatalf("class %q (reason %q), want %q", seed.Class, seed.Reason, "timeout")
	}
	if seed.Reason != "-test.timeout fired in virtual time" {
		t.Fatalf("reason %q, want the plain timeout reason without a no-socket note", seed.Reason)
	}
	if n := udpnomatchTrace(t, seed); n != 0 {
		t.Fatalf("trace has %d %q lines, want none: the datagrams were delivered", n, udpnomatchLine)
	}
}

// TestSameAddressOneLine: two datagrams to the same address with no socket
// are two misses but one trace line, and the note carries the count of two
// with the address as the last one. A report per datagram would trace the
// line twice.
func TestSameAddressOneLine(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, udpnomatchDir), "net")
	rc, out, rep := runExec(t, udpnomatchDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestSameAddressOnce$")
	if rc == 0 {
		t.Fatalf("exit 0 for a stalled run\n%s", out)
	}
	tt := testByName(rep, "TestSameAddressOnce")
	if tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("no record for the twice-sent miss\n%s", out)
	}
	seed := &tt.Seeds[0]
	if seed.Class != "timeout" {
		t.Fatalf("class %q (reason %q), want %q", seed.Class, seed.Reason, "timeout")
	}
	want := "2 UDP datagrams to addresses with no socket (last 127.0.0.1:9)"
	if !strings.Contains(seed.Reason, want) {
		t.Fatalf("reason %q, want it to carry %q", seed.Reason, want)
	}
	if n := strings.Count(seed.Reason, "127.0.0.1:9"); n != 1 {
		t.Fatalf("reason %q names the address %d times, want once", seed.Reason, n)
	}
	if n := udpnomatchTrace(t, seed); n != 1 {
		t.Fatalf("trace has %d %q lines, want 1 for two datagrams to one address", n, udpnomatchLine)
	}
}

// TestUdp46GateIsReported: the miss report fires for either UDP family. The
// fixture sends one datagram over udp4 to 127.0.0.1:9 and one over udp6 to
// [::1]:9, so the note says two datagrams with the v6 address last, and the
// trace carries each address's line once. A gate that let one family through
// and not the other loses its line here.
func TestUdp46GateIsReported(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, udpnomatchDir), "net")
	rc, out, rep := runExec(t, udpnomatchDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestUdp46MissIsReported$")
	if rc == 0 {
		t.Fatalf("exit 0 for a stalled run\n%s", out)
	}
	tt := testByName(rep, "TestUdp46MissIsReported")
	if tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("no record for the two-family miss\n%s", out)
	}
	seed := &tt.Seeds[0]
	if seed.Class != "timeout" {
		t.Fatalf("class %q (reason %q), want %q", seed.Class, seed.Reason, "timeout")
	}
	want := "2 UDP datagrams to addresses with no socket (last [::1]:9)"
	if !strings.Contains(seed.Reason, want) {
		t.Fatalf("reason %q, want it to carry %q", seed.Reason, want)
	}
	b, err := os.ReadFile(seed.Trace)
	if err != nil {
		t.Fatalf("read %s: %v", seed.Trace, err)
	}
	if n4 := strings.Count(string(b), "udp to 127.0.0.1:9: no socket"); n4 != 1 {
		t.Fatalf("trace has %d udp4 lines, want 1\n%s", n4, b)
	}
	if n6 := strings.Count(string(b), "udp to [::1]:9: no socket"); n6 != 1 {
		t.Fatalf("trace has %d udp6 lines, want 1\n%s", n6, b)
	}
}

// TestRunLimitCarriesNote: the miss then the stall end at the run limit
// (MANGOSIM_VIRTUAL_LIMIT, exec_classify's virtual-limit timeout): the
// reason is that ending's own text with the note appended, and the trace
// carries the line once. A note dropped from this ending loses it here.
func TestRunLimitCarriesNote(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, udpnomatchDir), "net")
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_VIRTUAL_LIMIT": "500ms"}
	rc, out, rep := runExec(t, udpnomatchDir, wasm, env, "-test.run=^TestClosedPortIsReported$")
	if rc == 0 {
		t.Fatalf("exit 0 for a stalled run\n%s", out)
	}
	tt := testByName(rep, "TestClosedPortIsReported")
	if tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("no record for the miss at the run limit\n%s", out)
	}
	seed := &tt.Seeds[0]
	if seed.Class != "timeout" {
		t.Fatalf("class %q (reason %q), want %q", seed.Class, seed.Reason, "timeout")
	}
	if want := "virtual time reached MANGOSIM_VIRTUAL_LIMIT (500ms) with the test still running"; !strings.HasPrefix(seed.Reason, want) {
		t.Fatalf("reason %q, want it to start with %q", seed.Reason, want)
	}
	if !strings.Contains(seed.Reason, udpnomatchNote) {
		t.Fatalf("reason %q, want it to carry %q", seed.Reason, udpnomatchNote)
	}
	if n := udpnomatchTrace(t, seed); n != 1 {
		t.Fatalf("trace has %d %q lines, want 1", n, udpnomatchLine)
	}
}

// TestWallLimitCarriesNote: the miss then the wall-burning spin end at the
// wall limit (MANGOSIM_TIMEOUT, exec_classify's wallTimeoutReason, where no
// Result is built and StoppedError carries the run's count): the reason is
// the wall ending's own text with the note appended, and the trace carries
// the line once. The fixture's wait shape (TestClosedPortIsReported) cannot
// end at the wall limit: its poll wait has no timer, and exec's idle advance
// runs the virtual clock to any finite virtual ending within seconds of
// wall — a virtual 2500000h, the duration's own range, was spent in under a
// wall second. The spin shape's clock reads charge 2us of virtual each (the
// default MANGOSIM_CLOCK_CHARGE), so both virtual endings sit behind about
// 5e11 reads — days of wall — and the 3s MANGOSIM_TIMEOUT is the ending. A
// note dropped from the wall ending loses it here.
func TestWallLimitCarriesNote(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, udpnomatchDir), "net")
	env := map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_TIMEOUT": "3s"}
	rc, out, rep := runExec(t, udpnomatchDir, wasm, env, "-test.run=^TestWallSpinAfterMiss$", "-test.timeout=2500000h")
	if rc == 0 {
		t.Fatalf("exit 0 for a stalled run\n%s", out)
	}
	tt := testByName(rep, "TestWallSpinAfterMiss")
	if tt == nil || len(tt.Seeds) != 1 {
		t.Fatalf("no record for the miss at the wall limit\n%s", out)
	}
	seed := &tt.Seeds[0]
	if seed.Class != "timeout" {
		t.Fatalf("class %q (reason %q), want %q", seed.Class, seed.Reason, "timeout")
	}
	if want := "wall timeout 3s (MANGOSIM_TIMEOUT)"; !strings.HasPrefix(seed.Reason, want) {
		t.Fatalf("reason %q, want it to start with %q", seed.Reason, want)
	}
	if !strings.Contains(seed.Reason, udpnomatchNote) {
		t.Fatalf("reason %q, want it to carry %q", seed.Reason, udpnomatchNote)
	}
	if n := strings.Count(seed.Reason, "127.0.0.1:9"); n != 1 {
		t.Fatalf("reason %q names the address %d times, want once", seed.Reason, n)
	}
	// No trace-line assert: a wall-limited run is a stopped run — host.Run
	// returns StoppedError and no Result, so exec_run records no trace at
	// all. The note is the only carrier of the count, which is why its
	// StoppedError fields exist.
}
