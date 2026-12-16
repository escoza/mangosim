package main

// The disk profile's EIO draw covers writes and fsyncs, not only reads: one
// coin per fault-eligible op (disk.faultDrawn), a failed write landing no
// bytes and a failed fsync's data left to the profile's failed-fsync model.
// These tests pin what the profile doc and docs/exec.md's Faults table say
// about that: a guest that writes and fsyncs in a loop sees both trace kinds
// across seeds, the default and disk-linux profiles differ after a failed
// fsync, and a failing seed replays.
//
// The loop test lives in its own fixture package (testdata/exec/diskeio),
// never in the shared faults fixture (testdata/exec/faults): any change to
// the faults package's files moves its pinned mount hash, and the pre-flip
// fixtures (testdata/preflip/exec.txt and execfsync.txt) replay against it.
// TestFsyncErrModel stays in the faults fixture: it was already there.

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// diskeioDir is the diskeio fixture package, kept out of the shared faults
// fixture so the latter stays byte-identical to main (see the file comment).
const diskeioDir = "testdata/exec/diskeio"

// countEIO reads every trace under dir (one per (test, seed)) and counts the
// lines naming an injected EIO on op ("write", "fsync"): the host's
// "disk: EIO <op> ino=..." lines (host/fs.go derr). It returns the count and
// the seeds whose trace holds at least one.
func countEIO(t *testing.T, dir, test, op string) (int, []uint64) {
	t.Helper()
	n, seeds := 0, []uint64{}
	ents, err := os.ReadDir(filepath.Join(dir, test))
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	for _, e := range ents {
		tr, err := os.ReadFile(filepath.Join(dir, test, e.Name(), "trace.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if c := bytes.Count(tr, []byte("disk: EIO "+op+" ")); c > 0 {
			n += c
			seeds = append(seeds, seedOf(e.Name()))
		}
	}
	return n, seeds
}

// TestExecDiskEIOOps: across seeds 1:200 under MANGOSIM_FAULTS=disk, a guest
// that writes and fsyncs in a loop sees the profile's EIO draw on writes and
// on fsyncs (about 1% per op: 40 writes and up to 10 fsyncs a seed), so both
// trace kinds must appear; every failing seed is a fault-fail (the fixture's
// faults-off baseline passes), the test is tagged fault-surfaced (its blocks
// name the injected error), and one fsync-EIO seed replays identically from
// its trace and its fault plan. The guest is the diskeio fixture (see the
// file comment), not the shared faults fixture.
func TestExecDiskEIOOps(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, diskeioDir))
	const run = "-test.run=^TestWriteFsyncLoop$"
	outDir := t.TempDir()
	_, out, rep := runExec(t, diskeioDir, wasm, map[string]string{
		"MANGOSIM_OUT": outDir, "MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:200", "MANGOSIM_J": "8",
	}, run)
	tt := testByName(rep, "TestWriteFsyncLoop")
	if tt == nil {
		t.Fatalf("no TestWriteFsyncLoop row\n%s", out)
	}
	pkgOut := execPkgOut(t, outDir, diskeioDir)
	nw, sw := countEIO(t, pkgOut, "TestWriteFsyncLoop", "write")
	nf, sf := countEIO(t, pkgOut, "TestWriteFsyncLoop", "fsync")
	if nw == 0 || nf == 0 {
		t.Errorf("seeds 1:200 under disk: %d write-EIO and %d fsync-EIO trace lines; want both seen (write seeds %v, fsync seeds %v)", nw, nf, sw, sf)
	}
	for _, s := range tt.Seeds {
		if s.Class != clsPass && s.Class != clsFaultFail {
			t.Errorf("seed %d: class %s, want pass or fault-fail (the faults-off baseline of this fixture passes)", s.Seed, s.Class)
			break
		}
	}
	if tt.Rollup != rollFaultFail || tt.Tag != tagFaultSurfaced {
		t.Errorf("roll-up %s tag %q, want fault-fail (fault-surfaced)", tt.Rollup, tt.Tag)
	}
	// Replay one failing seed that failed on an fsync EIO: from its trace and
	// from its fault plan, both identical.
	rec := firstSeed(tt, clsFaultFail)
	for i := range tt.Seeds {
		r := &tt.Seeds[i]
		if r.Class != clsFaultFail || r.Trace == "" {
			continue
		}
		if b, err := os.ReadFile(r.Trace); err == nil && bytes.Contains(b, []byte("disk: EIO fsync ")) {
			rec = r
			break
		}
	}
	if rec == nil || rec.Class != clsFaultFail {
		t.Fatalf("no fault-fail seed to replay\n%s", out)
	}
	replayIdentical(t, diskeioDir, wasm, rec, "TestWriteFsyncLoop")
}

// TestExecFsyncErrModelDiffers: a failed fsync's data is the profile's
// failed-fsync model's, and the two models differ guest-visibly.
// TestFsyncErrModel fsyncs one file 50 times through a first descriptor and
// 30 times through a second opened before the failures. Under disk (posix) a
// failed fsync keeps the data dirty, so no descriptor ever reports an earlier
// failure; under disk-linux the second fd's first fsync reports the dropped
// writeback once (errseq; the "EIO (pending errseq)" trace line). Both
// profiles draw the same fsync EIOs, so both must show some, and the
// pending-errseq line only disk-linux.
func TestExecFsyncErrModelDiffers(t *testing.T) {
	wasm := faultsFixture(t)
	const run = "-test.run=^TestFsyncErrModel$"
	linDir, posDir := t.TempDir(), t.TempDir()
	_, lout, lrep := runExec(t, faultsDir, wasm, map[string]string{
		"MANGOSIM_OUT": linDir, "MANGOSIM_FAULTS": "disk-linux", "MANGOSIM_SEEDS": "1:40", "MANGOSIM_J": "8",
	}, run)
	_, pout, prep := runExec(t, faultsDir, wasm, map[string]string{
		"MANGOSIM_OUT": posDir, "MANGOSIM_FAULTS": "disk", "MANGOSIM_SEEDS": "1:40", "MANGOSIM_J": "8",
	}, run)
	if lt := testByName(lrep, "TestFsyncErrModel"); lt == nil || lt.Rollup != rollFaultFail {
		t.Errorf("disk-linux: %+v, want fault-fail\n%s", lt, lout)
	}
	if pt := testByName(prep, "TestFsyncErrModel"); pt == nil || pt.Rollup != rollFaultFail {
		t.Errorf("disk: %+v, want fault-fail\n%s", pt, pout)
	}
	nl, sl := countEIO(t, execPkgOut(t, linDir, faultsDir), "TestFsyncErrModel", "fsync")
	np, sp := countEIO(t, execPkgOut(t, posDir, faultsDir), "TestFsyncErrModel", "fsync")
	if nl == 0 || np == 0 {
		t.Errorf("fsync EIOs: disk-linux %d (%v), disk %d (%v); want both profiles to draw some", nl, sl, np, sp)
	}
	lin := readAllTraces(t, execPkgOut(t, linDir, faultsDir))
	pos := readAllTraces(t, execPkgOut(t, posDir, faultsDir))
	if !strings.Contains(lin, "(pending errseq)") {
		t.Errorf("disk-linux: no pending-errseq fsync line in any of 40 seeds (fsync-EIO seeds %v)", sl)
	}
	if strings.Contains(pos, "(pending errseq)") {
		t.Errorf("disk (posix): a pending-errseq fsync line, which only a Linux failed-fsync model reports")
	}
}

// readAllTraces concatenates every trace under dir (one subdirectory per
// test, one per seed below it).
func readAllTraces(t *testing.T, dir string) string {
	t.Helper()
	var all bytes.Buffer
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		runs, err := os.ReadDir(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range runs {
			b, err := os.ReadFile(filepath.Join(dir, e.Name(), r.Name(), "trace.txt"))
			if err != nil {
				t.Fatal(err)
			}
			all.Write(b)
		}
	}
	return all.String()
}

// seedOf is the seed number a run directory is named by.
func seedOf(name string) uint64 {
	s, err := strconv.ParseUint(name, 10, 64)
	if err != nil {
		return 0
	}
	return s
}
