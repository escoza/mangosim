package main

// The guest by hash: a replay finds the test binary by its sha256, not by the
// path the recording machine wrote into the header, so a copied mangosim-out
// tree replays from another directory (plan PR 2, item 1). Every candidate is
// taken only when its sha256 is the header's guest_sha256; a trace whose guest
// is nowhere is refused (fail closed).

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// TestReplayMovedOutDir records an exec trace, moves its whole out dir to
// another directory, and replays it from an empty working directory. The
// recorded path no longer exists; the guest is found beside the trace
// (<out>/test-<12 hex>.wasm) and the replay prints the identical-trace line
// with the recorded exit code. On origin/main this exits 2 with
// "no such file or directory (pass -wasm".
func TestReplayMovedOutDir(t *testing.T) {
	dir, trace, h, _ := recordExecHostFixture(t)
	t.Chdir(dir)
	wantRC, _ := replayExecExit(clsFail)

	// Control: the recorded path replays.
	if rc, so, se := runReplay(trace); rc != wantRC || !strings.Contains(so, "identical trace "+h.TraceSHA256) || se != "" {
		t.Fatalf("control replay: rc=%d\nstdout=%q\nstderr=%q", rc, so, se)
	}

	// The out dir is <out>/<test>/<seed>/trace.txt.
	out := filepath.Dir(filepath.Dir(filepath.Dir(trace)))
	rel, err := filepath.Rel(out, trace)
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(out, moved); err != nil {
		t.Fatal(err)
	}
	movedTrace := filepath.Join(moved, rel)
	if _, err := os.Stat(h.Exec["wasm"]); err == nil {
		t.Fatalf("the recorded path %s still exists after the move", h.Exec["wasm"])
	}
	if _, err := os.Stat(filepath.Join(moved, execWasmCopyName(h.GuestSHA256))); err != nil {
		t.Fatalf("the moved out dir holds no %s: %v", execWasmCopyName(h.GuestSHA256), err)
	}

	t.Chdir(t.TempDir()) // an empty working directory, outside any module
	rc, so, se := runReplay(movedTrace)
	if rc != wantRC || se != "" || !strings.Contains(so, "identical trace "+h.TraceSHA256) {
		t.Fatalf("moved replay: rc=%d (want %d)\nstdout=%q\nstderr=%q", rc, wantRC, so, se)
	}
}

// TestReplayWrongGuestBeside puts a file of the guest's name but other bytes
// where the replay looks for it. The replay is refused (exit 2), naming
// guest_sha256 and the candidate, and never runs the wrong guest.
func TestReplayWrongGuestBeside(t *testing.T) {
	dir, trace, h, _ := recordExecHostFixture(t)
	t.Chdir(dir)
	copyPath := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(trace))), execWasmCopyName(h.GuestSHA256))
	if copyPath != h.Exec["wasm"] {
		t.Fatalf("the writer's name %s is not the recorded path %s", copyPath, h.Exec["wasm"])
	}
	if err := os.WriteFile(copyPath, []byte("not the guest"), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, so, se := runReplay(trace)
	// No candidate matches, so the rebuild runs (no -wasm given) and prints its
	// one stderr line before the refusal. Its bytes differ from this fixture's
	// recording (the fixture records outside a mangosim env, so the rebuild's
	// overlay sets are not the recording's), and the refusal then names both
	// the wrong beside binary and the rebuild it tried, says what a differing
	// rebuilt hash means, and ends with the run-that-seed-again line.
	want := "mangosim replay: refusing to replay " + trace + ": no test binary has the trace's guest_sha256 " + h.GuestSHA256 + "; tried:\n  " + copyPath + ": sha256 "
	if rc != 2 || so != "" || !strings.Contains(se, execRebuildStart(dir)) || !strings.Contains(se, want) || !strings.Contains(se, "(pass -wasm <the test binary>)") {
		t.Fatalf("wrong guest beside: rc=%d\nstdout=%q\nstderr=%q\nwant in stderr=%q", rc, so, se, want)
	}
	if !strings.Contains(se, "rebuilt from "+dir+": sha256 ") {
		t.Errorf("the refusal does not name the rebuild it tried:\n%s", se)
	}
	if !strings.Contains(se, "a rebuilt binary whose sha256 differs means") {
		t.Errorf("the refusal does not say what a differing rebuilt hash means:\n%s", se)
	}
	if !strings.Contains(se, "to run this seed again with the code as it is now") {
		t.Errorf("the refusal does not end with the run-that-seed-again line:\n%s", se)
	}
}

// TestReplayHashesGuestOnce: the replay path hashes each guest candidate
// through host.Load, the one hashing site (host.ModuleHashes), so the counter
// moves by exactly the number of candidates read: one on the happy path, and
// two when a wrong test.wasm beside the trace is read before the recorded
// path. A raw sha256 of a candidate would not move the counter (and fails
// host's TestOneModuleHashSite), and a second host.Load in loadExecRunZone
// would move it twice on the happy path.
func TestReplayHashesGuestOnce(t *testing.T) {
	dir, trace, h, _ := recordExecHostFixture(t)
	t.Chdir(dir)
	wantRC, _ := replayExecExit(clsFail)

	// Happy path: one candidate (the copy the writer named after the hash,
	// which is also the recorded path), one hash.
	before := host.ModuleHashes()
	rc, so, se := runReplay(trace)
	if rc != wantRC || se != "" || !strings.Contains(so, "identical trace "+h.TraceSHA256) {
		t.Fatalf("control replay: rc=%d (want %d)\nstdout=%q\nstderr=%q", rc, wantRC, so, se)
	}
	if got := host.ModuleHashes() - before; got != 1 {
		t.Fatalf("a replay hashed the guest %d times, want 1", got)
	}

	// A test.wasm beside the trace is the first candidate. Its bytes are not
	// the guest, so it is hashed and skipped; the recorded copy is then hashed
	// and taken. Two candidates read, two hashes, the same replay.
	wrong := filepath.Join(filepath.Dir(trace), bundleName(roleWasm))
	if err := os.WriteFile(wrong, []byte("not the guest"), 0o644); err != nil {
		t.Fatal(err)
	}
	before = host.ModuleHashes()
	rc, so, se = runReplay(trace)
	if rc != wantRC || se != "" || !strings.Contains(so, "identical trace "+h.TraceSHA256) {
		t.Fatalf("replay with a wrong candidate beside: rc=%d (want %d)\nstdout=%q\nstderr=%q", rc, wantRC, so, se)
	}
	if got := host.ModuleHashes() - before; got != 2 {
		t.Fatalf("a replay that read two candidates hashed the guest %d times, want 2 (one per candidate through host.Load)", got)
	}
}

// TestReplayWasmFlagAlone proves -wasm is the only candidate: other bytes
// named by -wasm are refused even though the matching copy sits beside the
// trace, which must not be tried (the flag names the binary to run).
func TestReplayWasmFlagAlone(t *testing.T) {
	dir, trace, h, _ := recordExecHostFixture(t)
	t.Chdir(dir)
	other := filepath.Join(t.TempDir(), "other.wasm")
	if err := os.WriteFile(other, []byte("not the guest"), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, so, se := runReplay("-wasm", other, trace)
	if rc != 2 || so != "" || !strings.Contains(se, other) || !strings.Contains(se, "guest_sha256") {
		t.Fatalf("-wasm alone: rc=%d\nstdout=%q\nstderr=%q", rc, so, se)
	}
	if strings.Contains(se, h.Exec["wasm"]) {
		t.Errorf("-wasm given, but the beside copy %s was tried:\n%s", h.Exec["wasm"], se)
	}
}

// TestReplayGuestHashPrefix proves the comparison is the whole sha256: a
// header naming only the wrong file's first 12 hex is refused, so hashing 12
// hex digits (the copy's name length) would accept a guest the trace did not
// run.
func TestReplayGuestHashPrefix(t *testing.T) {
	dir, _, h, body := recordExecHostFixture(t)
	t.Chdir(dir)
	otherBytes := []byte("not the guest")
	otherSum := sha256.Sum256(otherBytes)
	other := filepath.Join(t.TempDir(), "other.wasm")
	if err := os.WriteFile(other, otherBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	p := writeRewrittenTrace(t, h, body, func(hh *host.Header, _ *[]byte) {
		hh.GuestSHA256 = hex.EncodeToString(otherSum[:])[:12] + strings.Repeat("0", 52)
	})
	rc, so, se := runReplay("-wasm", other, p)
	if rc != 2 || so != "" || !strings.Contains(se, "no test binary has the trace's guest_sha256") {
		t.Fatalf("prefix-only hash: rc=%d\nstdout=%q\nstderr=%q", rc, so, se)
	}
}

// TestReplayBundleTraceBeside replays a bundle-shaped trace.txt whose header
// blanks the recorded paths (scrubHeader), with the guest as the bundle's own
// test.wasm beside it. Only that candidate can match, so skipping it would
// refuse a bundle trace file.
func TestReplayBundleTraceBeside(t *testing.T) {
	dir, _, h, body := recordExecHostFixture(t)
	t.Chdir(dir)
	wasm, err := os.ReadFile(h.Exec["wasm"])
	if err != nil {
		t.Fatal(err)
	}
	b := t.TempDir()
	hc := scrubHeader(h)
	trace := filepath.Join(b, bundleName(roleTrace))
	if err := os.WriteFile(trace, hc.Marshal(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b, bundleName(roleWasm)), wasm, 0o644); err != nil {
		t.Fatal(err)
	}
	if h.Exec["zoneinfo_sha256"] != "" {
		// A bundle carries the database it mounted (bundleFiles' zone row),
		// and its trace's zoneinfo_src is blanked like the wasm path.
		z, err := os.ReadFile(h.Exec["zoneinfo_src"])
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(b, bundleName(roleZone)), z, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wantRC, _ := replayExecExit(clsFail)
	rc, so, se := runReplay(trace)
	if rc != wantRC || se != "" || !strings.Contains(so, "identical trace "+h.TraceSHA256) {
		t.Fatalf("bundle trace beside: rc=%d (want %d)\nstdout=%q\nstderr=%q", rc, wantRC, so, se)
	}
}

// TestExecWasmCandidates is the candidate table's order and the alone rule.
func TestExecWasmCandidates(t *testing.T) {
	const guest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	h := host.Header{GuestSHA256: guest, Exec: map[string]string{"wasm": "/rec/" + execWasmCopyName(guest)}}
	b := t.TempDir()
	trace := filepath.Join(b, bundleName(roleTrace))
	if err := os.WriteFile(trace, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	besideOut := filepath.Join(filepath.Dir(trace), "..", "..", execWasmCopyName(guest))
	if got, want := execWasmCandidates(trace, h, ""), []string{besideOut, h.Exec["wasm"]}; !reflect.DeepEqual(got, want) {
		t.Errorf("candidates without a bundle test.wasm = %q, want %q", got, want)
	}

	// The bundle's test.wasm beside the trace comes first when it exists.
	bundleWasm := filepath.Join(b, bundleName(roleWasm))
	if err := os.WriteFile(bundleWasm, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := execWasmCandidates(trace, h, ""), []string{bundleWasm, besideOut, h.Exec["wasm"]}; !reflect.DeepEqual(got, want) {
		t.Errorf("candidates with a bundle test.wasm = %q, want %q", got, want)
	}

	// Given, wasmPath is alone: no fallback can replace it.
	if got, want := execWasmCandidates(trace, h, "/w.wasm"), []string{"/w.wasm"}; !reflect.DeepEqual(got, want) {
		t.Errorf("candidates with -wasm = %q, want %q", got, want)
	}

	// No recorded path and no guest hash: nothing to try, and resolve refuses.
	if _, _, _, err := resolveExecWasm("/no/trace.txt", host.Header{}, "", "", disk.Strict, false, io.Discard); err == nil || !strings.Contains(err.Error(), "no test binary") {
		t.Errorf("resolveExecWasm with no candidate: err = %v, want a refusal", err)
	}
}
