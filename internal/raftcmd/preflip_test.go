package raftcmd

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"strings"
	"testing"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// preflipRaft is the pre-flip trace fixture recorded at b2a99bc3 (the WP4
// branch; the simulator and raft guest are main's) with -faults 10 -eio 0.25 -restart-on-exit -mix powerall=3,kill=3 and no -fs/-fsyncerr
// (the strict disk model): see ../cmd/mangosim/testdata/preflip/README.md. It is
// a faulted run on which each half of the flip diverges alone (ext4 shifts
// the writeback timing; the linux failed-fsync model changes what a retried
// fsync leaves durable, which a restarted node reads back). Replaying it
// must stay byte-identical at every replay site, also after the disk-model
// flip (WP4): a site that leaks either half of the new default into the
// replay differs. The guests are built the way the fixtures were recorded
// (goBuild with -trimpath -buildvcs=false), so the guest bytes, and with
// them header.GuestSHA256, match the recording on any checkout with the same
// Go toolchain.
func TestPreflipReplay(t *testing.T) {
	if testing.Short() {
		t.Skip("builds raftsim and the raft guest")
	}
	const fixture = "../../cmd/mangosim/testdata/preflip/raft.txt"
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatalf("read the pre-flip fixture (record it per ../../cmd/mangosim/testdata/preflip/README.md): %v", err)
	}
	want, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatalf("parse the pre-flip fixture: %v", err)
	}
	if s := sha256.Sum256(body); hex.EncodeToString(s[:]) != want.TraceSHA256 {
		t.Fatalf("fixture body sha %s does not match the header's trace_sha256 %s", hex.EncodeToString(s[:]), want.TraceSHA256)
	}
	dir := t.TempDir()
	bin := goBuild(t, dir, "mangosim", "./cmd/mangosim", false)
	wasmPath := goBuild(t, dir, "raft.wasm", "./raftguest", true, "-trimpath", "-buildvcs=false")
	wasm, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatal(err)
	}
	if hard, _ := want.DiffSplit(host.NewHeader(wasm, want.Seed, want.Args, disk.Strict)); len(hard) > 0 {
		t.Fatalf("the fixture's guest does not match this tree's raft guest; re-record it per ../../cmd/mangosim/testdata/preflip/README.md:\n  %s", strings.Join(hard, "\n  "))
	}
	b, err := exec.Command(bin, "raftsim", "-wasm", wasmPath, "-replay", fixture).CombinedOutput()
	out := string(b)
	// Seed 24 acknowledges no op (ok_w=0 ok_r=0): inconclusive, exit 2,
	// never a pass (checker SPEC.md invariant 22, NoAckedOp).
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 2 || !strings.Contains(out, "INCONCLUSIVE: "+checker.NoAckedOp) {
		t.Fatalf("raftsim -replay: %v, want exit 2 with INCONCLUSIVE: %s\n%s", err, checker.NoAckedOp, out)
	}
	if !strings.Contains(out, "replay: trace identical to "+fixture) || strings.Contains(out, "DIFFERS") || strings.Contains(out, "refusing to replay") {
		t.Fatalf("raftsim -replay did not reproduce the fixture byte for byte:\n%s", out)
	}
}
