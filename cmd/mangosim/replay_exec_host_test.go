package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// recordExecHostFixture builds and records TestPanics/1 from a fresh copy of
// testdata/pathrepro and returns the checkout directory, the trace file path,
// its parsed header and body. The header line is outside trace_sha256, so a
// caller may rewrite header fields and re-marshal without changing the body.
func recordExecHostFixture(t *testing.T) (dir, trace string, h host.Header, body []byte) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go")
	}
	dir = copyFixture(t, t.TempDir(), "checkout")
	w := pathBuild(t, dir, true)
	r := pathExec(t, dir, w)
	trace = r.files["TestPanics/1"]
	if trace == "" {
		t.Fatalf("no trace for TestPanics/1: %v", r.files)
	}
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err = host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	return dir, trace, h, body
}

// writeRewrittenTrace clones h and body, applies edit, and writes the
// marshaled trace into a fresh temp file.
func writeRewrittenTrace(t *testing.T, h host.Header, body []byte, edit func(*host.Header, *[]byte)) string {
	t.Helper()
	hc := h
	bc := append([]byte(nil), body...)
	if edit != nil {
		edit(&hc, &bc)
	}
	p := filepath.Join(t.TempDir(), "trace.txt")
	if err := os.WriteFile(p, hc.Marshal(bc), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestReplayExecUnstampedHost proves that an exec trace whose header host
// cannot be verified (an exe:... binary digest or unknown) replays
// with the recorded class's exit code, prints one whole warning line on
// stderr, and appends ReplayHostUnverifiableNote to every verdict line on
// stdout (both identical and differing traces, and non-failure "reproduced"
// lines); with -strict-host it exits 2 with today's refusal text; with a
// matching host it prints no warning and no note; and loadExecRunZone refuses
// the zero execHostPolicy.
func TestReplayExecUnstampedHost(t *testing.T) {
	dir, trace, h, body := recordExecHostFixture(t)
	t.Chdir(dir)
	thisHost := host.HostVersion()

	// Control: the recorded trace has this binary's host digest (HostSame),
	// so replay exits 1 with no warning and no unverifiable note.
	ctrlRC, ctrlSO, ctrlSE := runReplay(trace)
	wantRC, _ := replayExecExit(clsFail)
	if ctrlRC != wantRC || ctrlSE != "" || !strings.Contains(ctrlSO, "identical trace "+h.TraceSHA256) || strings.Contains(ctrlSO, host.ReplayHostUnverifiableNote) {
		t.Fatalf("control replay: rc=%d\nstdout=%q\nstderr=%q", ctrlRC, ctrlSO, ctrlSE)
	}

	// Unverifiable host identities (exe digest, unknown): identical
	// replay exits with the recorded class's code, exact one warning line on
	// stderr, exact verdict line ending with ReplayHostUnverifiableNote.
	for _, tc := range []struct {
		name  string
		host  string
		shown string
	}{
		{"exe digest", "exe:000000000000", "exe:000000000000"},
		{"unknown", "unknown", "unknown"},
	} {
		t.Run("identical/"+tc.name, func(t *testing.T) {
			p := writeRewrittenTrace(t, h, body, func(hh *host.Header, _ *[]byte) { hh.Host = tc.host })
			rc, so, se := runReplay(p)
			wantWarn := host.ReplayHostUnverifiableWarning(p, "host: trace has "+tc.shown+", this build has "+thisHost) + "\n"
			wantSO := strings.TrimSuffix(ctrlSO, "\n") + "; " + host.ReplayHostUnverifiableNote + "\n"
			if rc != wantRC {
				t.Errorf("exit %d, want %d\nstdout=%q\nstderr=%q", rc, wantRC, so, se)
			}
			if se != wantWarn {
				t.Errorf("stderr = %q\nwant   = %q", se, wantWarn)
			}
			if so != wantSO {
				t.Errorf("stdout = %q\nwant   = %q", so, wantSO)
			}
		})
	}

	// Differing trace on an unverifiable host: exit 3, exact warning once on
	// stderr, exact trace-differs line ending with ReplayHostUnverifiableNote.
	t.Run("differs", func(t *testing.T) {
		const fakeHost = "exe:000000000000"
		editedBody := append([]byte("0.000000000 sim tampered\n"), body...)
		editedSum := sha256.Sum256(editedBody)
		p := writeRewrittenTrace(t, h, body, func(hh *host.Header, b *[]byte) {
			hh.Host = fakeHost
			*b = editedBody
		})
		rc, so, se := runReplay(p)
		wantWarn := host.ReplayHostUnverifiableWarning(p, "host: trace has "+fakeHost+", this build has "+thisHost) + "\n"
		wantSO := fmt.Sprintf("mangosim replay: %s seed %d: trace differs (got %s, want %s); class now %s; %s\n",
			h.Target, h.Seed, h.TraceSHA256, hex.EncodeToString(editedSum[:]), clsFail, host.ReplayHostUnverifiableNote)
		if rc != 3 {
			t.Errorf("exit %d, want 3\nstdout=%q\nstderr=%q", rc, so, se)
		}
		if se != wantWarn {
			t.Errorf("stderr = %q\nwant   = %q", se, wantWarn)
		}
		if so != wantSO {
			t.Errorf("stdout = %q\nwant   = %q", so, wantSO)
		}
	})

	// Non-failure classes whose replayExecExit prints a second line containing
	// "reproduced" (unsupported, inconclusive, internal): when the host is
	// unverifiable, every stdout line ends with ReplayHostUnverifiableNote so
	// an identical trace never prints an unqualified "reproduced".
	t.Run("identical non-failure classes carry note on every line", func(t *testing.T) {
		sum := sha256.Sum256(body)
		sameHash := hex.EncodeToString(sum[:])
		const warn = "warning: cannot verify that this mangosim matches the one that wrote t.txt (host: trace has exe:000000000000, this build has exe:111111111111). Replaying anyway; the result says whether the trace still matches. Pass -strict-host to refuse instead."
		for _, cls := range []string{clsUnsupported, clsInconclusive, clsInternal} {
			wantExit, secondNote := replayExecExit(cls)
			var so, se bytes.Buffer
			rc := replayExecWith(h, body, func() (runOnce, string, error) {
				return func(context.Context, host.CrashMode, *host.Plan) (*host.Result, outcome) {
					return &host.Result{TraceHash: sameHash}, outcome{Class: cls, Reason: "r"}
				}, warn, nil
			}, &so, &se)
			wantSO := fmt.Sprintf("mangosim replay: %s seed %d: identical trace %s; class %s (r); %s\nmangosim replay: %s seed %d: %s; %s\n",
				h.Target, h.Seed, sameHash, cls, host.ReplayHostUnverifiableNote,
				h.Target, h.Seed, secondNote, host.ReplayHostUnverifiableNote)
			if rc != wantExit || se.String() != warn+"\n" || so.String() != wantSO {
				t.Errorf("%s: rc=%d (want %d)\nstdout=%q\nwant  =%q\nstderr=%q", cls, rc, wantExit, so.String(), wantSO, se.String())
			}
		}
	})

	// With -strict-host: exit 2, empty stdout, exact today's refusal text.
	t.Run("strict-host", func(t *testing.T) {
		const fakeHost = "exe:000000000000"
		p := writeRewrittenTrace(t, h, body, func(hh *host.Header, _ *[]byte) { hh.Host = fakeHost })
		rc, so, se := runReplay("-strict-host", p)
		wantSE := fmt.Sprintf("mangosim replay: refusing to replay %s (seed %d): %s\n  host: trace has %s, this build has %s\n",
			p, h.Seed, errBuildDiffers, fakeHost, thisHost)
		if rc != 2 || so != "" || se != wantSE {
			t.Errorf("strict: rc=%d\nstdout=%q\nstderr=%q\nwant  =%q", rc, so, se, wantSE)
		}
	})

	// Zero policy passed to loadExecRunZone: refused (fail closed) naming the
	// omission, even for a completely valid recorded trace.
	t.Run("zero policy refused", func(t *testing.T) {
		if _, err := loadExecRunZone(trace, h, "", "", "", execHostPolicy(0), os.Getenv, false, io.Discard); err == nil || !strings.Contains(err.Error(), "host policy") {
			t.Errorf("loadExecRunZone(zero policy) = %v, want error naming omitted host policy", err)
		}
	})

	// Hostile bytes in a trace header's host are refused at parse (exit 2,
	// terminal-clean); hostile bytes in a warning string (for example a file
	// path) are quoted on stderr by printHostWarn (termSafe), never emitted raw
	// as ESC or a forged second line.
	t.Run("hostile host and warning terminal-clean", func(t *testing.T) {
		p := writeRewrittenTrace(t, h, body, func(hh *host.Header, _ *[]byte) { hh.Host = "exe:00\x1b[31m\nforged" })
		rc, so, se := runReplay(p)
		if rc != 2 || so != "" || !strings.Contains(se, "want graphic characters only") {
			t.Errorf("hostile header host: exit %d\nstdout=%q\nstderr=%q", rc, so, se)
		}
		if bad := termClean(so + se); bad != "" {
			t.Errorf("hostile header output not terminal-clean: %s in %q", bad, se)
		}
		sum := sha256.Sum256(body)
		sameHash := hex.EncodeToString(sum[:])
		var soW, seW bytes.Buffer
		rcW := replayExecWith(h, body, func() (runOnce, string, error) {
			return func(context.Context, host.CrashMode, *host.Plan) (*host.Result, outcome) {
				return &host.Result{TraceHash: sameHash}, outcome{Class: clsFail}
			}, "warning: hostile \x1b[31m\nforged", nil
		}, &soW, &seW)
		if rcW != wantRC {
			t.Errorf("hostile warning: exit %d, want %d", rcW, wantRC)
		}
		if bad := termClean(soW.String() + seW.String()); bad != "" || strings.Count(seW.String(), "\n") != 1 {
			t.Errorf("hostile warning stderr must be one terminal-clean line, got %q (%s)", seW.String(), bad)
		}
	})
}

// TestReplayExecOtherRelease proves that two different source identities
// (v9.9.8 recorded, v9.9.9 replaying via buildMangosimRelease) are still
// refused (exit 2) without -strict-host, naming host and both values, while
// matching releases (v9.9.9 against v9.9.9) replay cleanly with no note.
func TestReplayExecOtherRelease(t *testing.T) {
	dir, _, h, body := recordExecHostFixture(t)
	bin := buildMangosimRelease(t, "v9.9.9")

	otherTrace := writeRewrittenTrace(t, h, body, func(hh *host.Header, _ *[]byte) { hh.Host = "v9.9.8" })
	cmd := exec.Command(bin, "replay", otherTrace)
	cmd.Dir = dir
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	var ee *exec.ExitError
	wantSE := fmt.Sprintf("mangosim replay: refusing to replay %s (seed %d): %s\n  host: trace has v9.9.8, this build has v9.9.9\n",
		otherTrace, h.Seed, errBuildDiffers)
	if !errors.As(err, &ee) || ee.ExitCode() != 2 || so.Len() != 0 || se.String() != wantSE {
		t.Fatalf("other release: err=%v\nstdout=%q\nstderr=%q\nwant  =%q", err, so.String(), se.String(), wantSE)
	}

	// Positive control: the same release v9.9.9 replays cleanly with no warning or note.
	sameTrace := writeRewrittenTrace(t, h, body, func(hh *host.Header, _ *[]byte) { hh.Host = "v9.9.9" })
	cmd2 := exec.Command(bin, "replay", sameTrace)
	cmd2.Dir = dir
	so.Reset()
	se.Reset()
	cmd2.Stdout, cmd2.Stderr = &so, &se
	err = cmd2.Run()
	ee = nil
	if !errors.As(err, &ee) || ee.ExitCode() != 1 || se.Len() != 0 || !strings.Contains(so.String(), "identical trace "+h.TraceSHA256) || strings.Contains(so.String(), host.ReplayHostUnverifiableNote) {
		t.Fatalf("same release control: err=%v\nstdout=%q\nstderr=%q", err, so.String(), se.String())
	}
}

// TestReplayExecGuestStillHard proves that a guest wasm mismatch (-wasm
// naming other bytes) stays a hard exit 2 refusal naming guest_sha256, both
// when the host matches and when the host is unverifiable.
func TestReplayExecGuestStillHard(t *testing.T) {
	dir, _, h, body := recordExecHostFixture(t)
	t.Chdir(dir)
	orig, err := os.ReadFile(h.Exec["wasm"])
	if err != nil {
		t.Fatal(err)
	}
	otherBytes := append(append([]byte(nil), orig...), 0)
	otherSum := sha256.Sum256(otherBytes)
	otherWasm := filepath.Join(t.TempDir(), "other.wasm")
	if err := os.WriteFile(otherWasm, otherBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		host string
	}{
		{"same host", h.Host},
		{"unverifiable host", "exe:000000000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeRewrittenTrace(t, h, body, func(hh *host.Header, _ *[]byte) { hh.Host = tc.host })
			rc, so, se := runReplay("-wasm", otherWasm, p)
			// -wasm is the only candidate: other bytes are refused by hash,
			// never silently replaced by the recorded copy beside the trace.
			// The seed-again line's own content is
			// TestReplaySeedAgainLine's subject; here it is part of the
			// refusal's exact text.
			wantSE := fmt.Sprintf("mangosim replay: refusing to replay %s: no test binary has the trace's guest_sha256 %s; tried:\n  %s: sha256 %s\n(pass -wasm <the test binary>)%s\n",
				p, h.GuestSHA256, otherWasm, hex.EncodeToString(otherSum[:]), execSeedAgainLine(p, h))
			if rc != 2 || so != "" || se != wantSE {
				t.Errorf("rc=%d\nstdout=%q\nstderr=%q\nwant  =%q", rc, so, se, wantSE)
			}
		})
	}
}

// TestReplayExecGoStillHard proves that a Go toolchain mismatch in the header
// stays a hard exit 2 refusal naming go, both when the host matches and when
// the host is unverifiable.
func TestReplayExecGoStillHard(t *testing.T) {
	dir, _, h, body := recordExecHostFixture(t)
	t.Chdir(dir)
	const fakeGo = "go0.0.1-test"
	for _, tc := range []struct {
		name string
		host string
	}{
		{"same host", h.Host},
		{"unverifiable host", "exe:000000000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeRewrittenTrace(t, h, body, func(hh *host.Header, _ *[]byte) {
				hh.Host = tc.host
				hh.Go = fakeGo
			})
			rc, so, se := runReplay(p)
			wantSE := fmt.Sprintf("mangosim replay: refusing to replay %s (seed %d): %s\n  go: trace has %s, this build has %s\n",
				p, h.Seed, errBuildDiffers, fakeGo, runtime.Version())
			if rc != 2 || so != "" || se != wantSE {
				t.Errorf("rc=%d\nstdout=%q\nstderr=%q\nwant  =%q", rc, so, se, wantSE)
			}
		})
	}
}

// TestShrinkExecHost proves that mangosim shrink -exec goes ahead with one
// warning line on stderr when the trace's host is unverifiable (exe digest),
// prints no warning when the host matches, and still refuses a different Go
// toolchain or release.
func TestShrinkExecHost(t *testing.T) {
	rec := shrinkkeySeed(t)
	raw, err := os.ReadFile(rec.Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	thisHost := host.HostVersion()

	t.Run("unverifiable host goes ahead with one warning line", func(t *testing.T) {
		const fakeHost = "exe:000000000000"
		p := writeRewrittenTrace(t, h, body, func(hh *host.Header, _ *[]byte) { hh.Host = fakeHost })
		plan := filepath.Join(t.TempDir(), "shrunk.json")
		var so, se bytes.Buffer
		rc := shrinkExecCmd([]string{p, "-o", plan, "-q"}, &so, &se)
		wantWarn := host.ReplayHostUnverifiableWarning(p, "host: trace has "+fakeHost+", this build has "+thisHost) + "\n"
		if rc != 0 || se.String() != wantWarn || !strings.Contains(so.String(), "mangosim shrink: replay:") {
			t.Errorf("shrink: rc=%d\nstdout=%q\nstderr=%q\nwant stderr=%q", rc, so.String(), se.String(), wantWarn)
		}
	})

	t.Run("same host prints no warning", func(t *testing.T) {
		plan := filepath.Join(t.TempDir(), "shrunk.json")
		var so, se bytes.Buffer
		rc := shrinkExecCmd([]string{rec.Trace, "-o", plan, "-q"}, &so, &se)
		if rc != 0 || se.Len() != 0 {
			t.Errorf("same host shrink: rc=%d\nstdout=%q\nstderr=%q", rc, so.String(), se.String())
		}
	})

	t.Run("different go still refused", func(t *testing.T) {
		p := writeRewrittenTrace(t, h, body, func(hh *host.Header, _ *[]byte) { hh.Go = "go0.0.1-test" })
		plan := filepath.Join(t.TempDir(), "shrunk.json")
		var so, se bytes.Buffer
		rc := shrinkExecCmd([]string{p, "-o", plan, "-q"}, &so, &se)
		wantSE := fmt.Sprintf("mangosim shrink: refusing to replay %s (seed %d): %s\n  go: trace has go0.0.1-test, this build has %s\n",
			p, h.Seed, errBuildDiffers, runtime.Version())
		if rc != 2 || so.Len() != 0 || se.String() != wantSE {
			t.Errorf("different go shrink: rc=%d\nstdout=%q\nstderr=%q\nwant stderr=%q", rc, so.String(), se.String(), wantSE)
		}
	})
}

// malformedHostShapes are the trace header "host" values no mangosim writes
// (host.HostVersion): an absent key, null, "", a bare "exe:", "exe:" with a
// non-hex tail, and "exe:" with 12 non-hex or upper-case hex digits. raw is
// the JSON that replaces the "host" member ("" drops it), tool the report
// document's paired tool.host, shown the value the refusal line prints, and
// docRefused whether the document's own tool.host check (versionTokenRE)
// refuses tool before the header comparison runs.
var malformedHostShapes = []struct {
	name, raw, tool, shown string
	docRefused             bool
}{
	{"missing", "", "", "(empty)", true},
	{"null", `"host":null`, "", "(empty)", true},
	{"empty", `"host":""`, "", "(empty)", true},
	{"exe-bare", `"host":"exe:"`, "exe:", `"exe:"`, false},
	{"exe-nonhex", `"host":"exe:zz not a digest"`, "exe:zz not a digest", `"exe:zz not a digest"`, true},
	{"exe-12-nonhex", `"host":"exe:zzzzzzzzzzzz"`, "exe:zzzzzzzzzzzz", `"exe:zzzzzzzzzzzz"`, false},
	{"exe-12-upper", `"host":"exe:ABCDEFABCDEF"`, "exe:ABCDEFABCDEF", `"exe:ABCDEFABCDEF"`, false},
}

// hostSentinel stands for the header's host in rawHostTrace's marshaled line.
const hostSentinel = "HOST-SENTINEL-4886"

// rawHostTrace is h and body marshaled with the "host" member of the header
// line replaced by raw ("" drops the member): the shapes Header.Marshal never
// writes (an absent key, null).
func rawHostTrace(t *testing.T, h host.Header, body []byte, raw string) []byte {
	t.Helper()
	h.Host = hostSentinel
	b := h.Marshal(body)
	member := `"host":"` + hostSentinel + `"`
	nl := bytes.IndexByte(b, '\n')
	if nl < 0 || bytes.Count(b[:nl], []byte(member)) != 1 {
		t.Fatalf("header line has no single %s member: %q", member, b[:max(nl, 0)])
	}
	line := string(b[:nl])
	if raw == "" {
		if !strings.Contains(line, member+",") {
			t.Fatalf("host is the header's last member: %q", line)
		}
		line = strings.Replace(line, member+",", "", 1)
	} else {
		line = strings.Replace(line, member, raw, 1)
	}
	return append([]byte(line), b[nl:]...)
}

// TestReplayExecMalformedHost proves that a trace header whose host is
// absent, null, empty, a bare "exe:" or "exe:" with a non-hex tail is refused
// (exit 2, errBuildDiffers, a host line naming the value) by exec replay,
// bundle replay and shrink -exec, with or without -strict-host, as before
// the unverifiable-host change: none of them is an unverifiable host (B1 of
// review 4886).
func TestReplayExecMalformedHost(t *testing.T) {
	dir, _, h, body := recordExecHostFixture(t)
	t.Chdir(dir)
	thisHost := host.HostVersion()
	const tail = " (not a host identity mangosim writes)\n"
	for _, sh := range malformedHostShapes {
		t.Run("exec/"+sh.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "trace.txt")
			if err := os.WriteFile(p, rawHostTrace(t, h, body, sh.raw), 0o644); err != nil {
				t.Fatal(err)
			}
			wantSE := fmt.Sprintf("mangosim replay: refusing to replay %s (seed %d): %s\n  host: trace has %s, this build has %s",
				p, h.Seed, errBuildDiffers, sh.shown, thisHost) + tail
			for _, args := range [][]string{{p}, {"-strict-host", p}} {
				rc, so, se := runReplay(args...)
				if rc != 2 || so != "" || se != wantSE {
					t.Errorf("replay %q: rc=%d\nstdout=%q\nstderr=%q\nwant  =%q", args, rc, so, se, wantSE)
				}
			}
		})
	}
}

// TestReplayBundleMalformedHost is TestReplayExecMalformedHost for a report
// bundle: each malformed trace header host, paired in the document, is
// refused with exit 2, with or without -strict-host. The document's own
// tool.host check (viewer.checkTool, versionTokenRE) already refuses the
// docRefused shapes when the bundle loads; the others pass it and are
// refused by the header comparison (DiffBuild), as on main.
func TestReplayBundleMalformedHost(t *testing.T) {
	dir, _ := rrBundle(t)
	thisHost := host.HostVersion()
	for _, sh := range malformedHostShapes {
		t.Run(sh.name, func(t *testing.T) {
			b := copyDir(t, dir)
			forgeBundle(t, b, func(raw []byte) []byte {
				h, body, err := host.ReadTraceFile(raw, host.TraceForView)
				if err != nil {
					t.Fatal(err)
				}
				return rawHostTrace(t, h, body, sh.raw)
			}, func(d *viewer.Report) {
				d.Tool.Host, d.Tool.InstallVersion, d.Tool.ModuleVersion = sh.tool, "", "(devel)"
			})
			tr := filepath.Join(b, bundleName(roleTrace))
			want := fmt.Sprintf("mangosim replay: refusing to replay %s (seed 1): %s\n  host: trace has %s, this build has %s (not a host identity mangosim writes)\n",
				tr, errBuildDiffers, sh.shown, thisHost)
			if sh.docRefused {
				want = fmt.Sprintf("tool.host is %q, want one build revision or version token", sh.tool)
			}
			for _, args := range [][]string{{b}, {"-strict-host", b}} {
				rc, so, se := runReplay(args...)
				if rc != 2 || so != "" || !strings.Contains(se, want) {
					t.Errorf("replay %q: rc=%d\nstdout=%q\nstderr=%q\nwant it to hold %q", args, rc, so, se, want)
				}
			}
		})
	}
}

// TestShrinkExecMalformedHost is TestReplayExecMalformedHost for mangosim
// shrink -exec: each malformed trace header host is refused with exit 2.
func TestShrinkExecMalformedHost(t *testing.T) {
	rec := shrinkkeySeed(t)
	raw, err := os.ReadFile(rec.Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, body, err := host.ReadTraceFile(raw, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	thisHost := host.HostVersion()
	for _, sh := range malformedHostShapes {
		t.Run(sh.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "trace.txt")
			if err := os.WriteFile(p, rawHostTrace(t, h, body, sh.raw), 0o644); err != nil {
				t.Fatal(err)
			}
			var so, se bytes.Buffer
			rc := shrinkExecCmd([]string{p, "-o", filepath.Join(t.TempDir(), "shrunk.json"), "-q"}, &so, &se)
			wantSE := fmt.Sprintf("mangosim shrink: refusing to replay %s (seed %d): %s\n  host: trace has %s, this build has %s (not a host identity mangosim writes)\n",
				p, h.Seed, errBuildDiffers, sh.shown, thisHost)
			if rc != 2 || so.Len() != 0 || se.String() != wantSE {
				t.Errorf("shrink: rc=%d\nstdout=%q\nstderr=%q\nwant  =%q", rc, so.String(), se.String(), wantSE)
			}
		})
	}
}
