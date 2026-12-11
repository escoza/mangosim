package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// TestNetCloseOptions: MANGOSIM_NETCLOSE is parsed, is a runner error when
// unknown (exit 2), is recorded in a plan's args, and a plan's own value
// is used (and may be repeated, but not contradicted). The default is posix
// and writes nothing to the args.
func TestNetCloseOptions(t *testing.T) {
	o, err := execOptions(func(string) string { return "" })
	if err != nil || o.tune.Close != host.ClosePosixSim || len(o.tune.args()) != 0 {
		t.Fatalf("default: %+v, %v", o, err)
	}
	for _, v := range []string{"linux", "posix"} {
		o, err := execOptions(func(k string) string {
			if k == "MANGOSIM_NETCLOSE" {
				return v
			}
			return ""
		})
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		want := v == "linux"
		if (o.tune.Close == host.CloseLinux) != want || (len(o.tune.args()) == 1) != want {
			t.Errorf("%s: close %v, args %v", v, o.tune.Close, o.tune.args())
		}
	}
	if _, err := execOptions(func(k string) string {
		if k == "MANGOSIM_NETCLOSE" {
			return "bogus"
		}
		return ""
	}); err == nil || !strings.Contains(err.Error(), "want posix or linux") {
		t.Errorf("bogus: %v", err)
	}
	// With a faults profile the model is in the plan's args and comes back.
	tune := faultTune{Close: host.CloseLinux}
	p := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 3, Args: append([]string{"MANGOSIM_FAULTS=disk"}, tune.args()...),
		Faults: []host.FaultEvent{{ID: 0, Kind: host.FDiskEIO, Nodes: []int{0}, Op: 1}}}
	if got := planTune(p); got.Close != host.CloseLinux {
		t.Errorf("planTune: %+v", got)
	}
	plan := filepath.Join(t.TempDir(), "p.json")
	os.WriteFile(plan, p.Marshal(), 0o644)
	for _, c := range []struct {
		nc, want string
	}{{"", ""}, {"linux", ""}, {"posix", ""}} {
		o, err := execOptions(func(k string) string {
			switch k {
			case "MANGOSIM_PLAN":
				return plan
			case "MANGOSIM_NETCLOSE":
				return c.nc
			}
			return ""
		})
		if err != nil || o.tune.Close != host.CloseLinux {
			t.Errorf("plan with MANGOSIM_NETCLOSE=%q: %+v, %v; want the plan's linux", c.nc, o, err)
		}
	}
	// A plan recorded under posix cannot be replayed with linux.
	posixPlan := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 3, Args: []string{"MANGOSIM_FAULTS=disk"}, Faults: p.Faults}
	posixFile := filepath.Join(t.TempDir(), "posix.json")
	os.WriteFile(posixFile, posixPlan.Marshal(), 0o644)
	if _, err := execOptions(func(k string) string {
		switch k {
		case "MANGOSIM_PLAN":
			return posixFile
		case "MANGOSIM_NETCLOSE":
			return "linux"
		}
		return ""
	}); err == nil || !strings.Contains(err.Error(), "differs from the plan") {
		t.Errorf("linux over a posix plan: %v", err)
	}
	bad := &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 3, Args: []string{"MANGOSIM_FAULTS=disk", "MANGOSIM_NETCLOSE=bogus"},
		Faults: p.Faults}
	badFile := filepath.Join(t.TempDir(), "bad.json")
	os.WriteFile(badFile, bad.Marshal(), 0o644)
	if _, err := execOptions(func(k string) string {
		if k == "MANGOSIM_PLAN" {
			return badFile
		}
		return ""
	}); err == nil || !strings.Contains(err.Error(), "MANGOSIM_NETCLOSE") {
		t.Errorf("plan with a bogus model: %v", err)
	}
}

// TestNetCloseReachesHostConfig: the twin of the watchdog's
// TestExecWatchdogReachesHostConfig for the net-close mode (D10) — what a run
// actually carries is what hostConfig puts in host.Config.Net.Close. The
// unset default is ClosePosixSim: parseNetClose parses "" as posix
// (exec_faults.go: 'parseNetClose parses MANGOSIM_NETCLOSE ("" is posix)') and
// execHostConfig assigns the mode unconditionally (exec.go:
// 'cfg.Net.Close = spec.closeMode'), so a run without the knob closes
// sockets exactly as every pre-netclose run did. Pure data over execOpts, so
// no wasm is built.
func TestNetCloseReachesHostConfig(t *testing.T) {
	getenv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	for _, tc := range []struct {
		set  string // MANGOSIM_NETCLOSE as the environment holds it ("" = unset)
		want host.CloseMode
	}{
		{"", host.ClosePosixSim}, // unset: posix, the pre-netclose behaviour
		{"posix", host.ClosePosixSim},
		{"linux", host.CloseLinux},
	} {
		env := map[string]string{}
		if tc.set != "" {
			env["MANGOSIM_NETCLOSE"] = tc.set
		}
		o, err := execOptions(getenv(env))
		if err != nil {
			t.Fatal(err)
		}
		cfg := (&execPlan{o: o, comp: host.DefaultCompiler()}).hostConfig(context.Background(), host.CrashSeeded, 7, nil, nil, nil)
		if cfg.Net.Close != tc.want {
			t.Errorf("MANGOSIM_NETCLOSE=%q: the run carries host.Config.Net.Close=%v, want %v", tc.set, cfg.Net.Close, tc.want)
		}
	}
}

// TestNetCloseReachesShrinkHostConfig: the twin of
// TestNetCloseReachesHostConfig for the re-run side — what a replay -exec or
// shrink -exec re-run carries is execRun.hostConfig, the same builder
// (execHostConfig) fed with the trace header's own mode (loadExecRun parses
// Header.Exec["net_close"] into tune.Close, exec_shrink.go), so a re-run
// closes sockets exactly as the recorded run did. The header values go
// through headerNetClose, the parse loadExecRun itself uses (not a copy of
// it), so its refusals — a value that is not a mode — are pinned here too.
// The unset default is ClosePosixSim: headerNetClose("") is posix and exec.go
// assigns 'cfg.Net.Close = spec.closeMode' unconditionally. Pure data over
// the fields loadExecRun fills, so no wasm or trace is built.
func TestNetCloseReachesShrinkHostConfig(t *testing.T) {
	for _, tc := range []struct {
		netClose string // Header.Exec["net_close"] as the trace holds it ("" = absent)
		want     host.CloseMode
		refuse   bool // refused by the header parse itself (fail closed)
	}{
		{"", host.ClosePosixSim, false}, // absent: a trace recorded before the knob existed
		{"posix", host.ClosePosixSim, false},
		{"linux", host.CloseLinux, false},
		{"bogus", 0, true}, // not a mode: refused, never re-run under a silent default
	} {
		// The header is absent only when the key is not in it at all.
		h := host.Header{Exec: map[string]string{}}
		if tc.netClose != "" {
			h.Exec["net_close"] = tc.netClose
		}
		mode, err := headerNetClose(h)
		if tc.refuse {
			// The refusal is parseNetClose's own text, which names the knob
			// in its MANGOSIM_NETCLOSE spelling.
			if err == nil || !strings.Contains(err.Error(), "NETCLOSE") {
				t.Fatalf("Header.Exec[net_close]=%q: %v, want a refusal naming the netclose knob", tc.netClose, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		cfg := (&execRun{h: host.Header{Seed: 7}, tune: faultTune{Close: mode}, comp: host.DefaultCompiler()}).hostConfig(context.Background(), host.CrashSeeded, nil, nil, nil)
		if cfg.Net.Close != tc.want {
			t.Errorf("Header.Exec[net_close]=%q: the re-run carries host.Config.Net.Close=%v, want %v", tc.netClose, cfg.Net.Close, tc.want)
		}
	}
}

const eofcompleteDir = "testdata/exec/eofcomplete"

// TestExecEOFComplete (D10): a client that takes EOF for "the message is
// complete" reads a response from a child guest the test kills partway
// through. The default posix model resets the connection, so the client
// sees an error and the test passes at every seed. MANGOSIM_NETCLOSE=linux
// closes the dead child's socket with a FIN as Linux does, the read ends in
// EOF with a short body, and the test fails: the truncation bug surfaces.
func TestExecEOFComplete(t *testing.T) {
	wasm := buildStdWasm(t, filepath.Join(testWd, eofcompleteDir), defaultStd)
	env := func(nc string) map[string]string {
		return map[string]string{"MANGOSIM_SEEDS": "1:6", "MANGOSIM_J": "2", "MANGOSIM_NETCLOSE": nc}
	}
	rc, out, rep := runExec(t, eofcompleteDir, wasm, env(""))
	if c := classes(rep)["TestTruncatedResponse"]; rc != 0 || c != rollStablePass {
		t.Fatalf("default: exit %d, %q, want stable-pass\n%s", rc, c, out)
	}
	rc, out, rep = runExec(t, eofcompleteDir, wasm, env("linux"))
	tt := testByName(rep, "TestTruncatedResponse")
	if rc != 1 || tt == nil || tt.Rollup != rollStableFail {
		t.Fatalf("-netclose linux: exit %d, %+v, want stable-fail\n%s", rc, tt, out)
	}
	// The trace header records the model, so a replay uses it too.
	rec := tt.Seeds[0]
	if rec.Trace == "" {
		t.Fatalf("no trace for the failing run: %+v", rec)
	}
	b, err := os.ReadFile(rec.Trace)
	if err != nil || !strings.Contains(string(b), "net_close") || !strings.Contains(string(b), "a truncated response taken as complete") {
		t.Fatalf("trace: want the net_close header and the failure message: %v", err)
	}
	var so, se bytes.Buffer
	if _, _ = replayFile(rec.Trace, "", "", &so, &se); !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
		t.Fatalf("replay is not the identical trace:\n%s%s", so.String(), se.String())
	}
	if rc, _, _ := runExec(t, eofcompleteDir, wasm, env("bogus")); rc == 0 {
		t.Errorf("MANGOSIM_NETCLOSE=bogus accepted")
	}
}
