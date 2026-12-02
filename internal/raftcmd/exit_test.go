package raftcmd

import (
	"bytes"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// TestMainExitPaths pins the exit code of each return of Main that needs no
// guest run, in process (refactor step 16 turned the os.Exit and exit calls
// into returns; the gates read these codes: pingate wants exactly 1 for a
// violation, hashcheck's floor 2 for a sweep with no verdict). Each row names
// its return by what it checks, and its stderr marker shows the row reached
// that return and not an earlier one. A guest that is not wasm (junk) gets
// every path up to the run; the runs themselves (0, 1, 2 vacuous, the sweep's
// 0 and 2) are pinned through the binary in vacuous_test.go,
// plan_flags_test.go and cmd/mangosim's TestRaftsimSame.
func TestMainExitPaths(t *testing.T) {
	dir := t.TempDir()
	path := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	junkBytes := []byte("not a wasm module")
	junk := path("junk.wasm", junkBytes)
	plan := func(name string, args ...string) string {
		return path(name, (&host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 1, Args: args}).Marshal())
	}
	// trace writes a trace of guest wasm with the given header args; edit
	// changes the header before it is written.
	trace := func(name string, wasm []byte, args []string, edit func(*host.Header)) string {
		h := host.NewHeader(wasm, 1, args, disk.Strict)
		if edit != nil {
			edit(&h)
		}
		return path(name, h.Marshal([]byte("body\n")))
	}
	missing := filepath.Join(dir, "nodir")
	cases := []struct {
		name   string
		args   []string
		code   int
		stderr string // a marker of the return the row reaches
	}{
		{"-h", []string{"-h"}, 0, "usage: mangosim raftsim"},
		{"flag error", []string{"-nosuch"}, 2, "flag provided but not defined: -nosuch"},
		{"-plan unreadable", []string{"-plan", filepath.Join(missing, "p.json")}, 2, "nodir/p.json"},
		{"-plan args flag error", []string{"-plan", plan("badargs.json", "-nosuchplanflag")}, 2, "flag provided but not defined: -nosuchplanflag"},
		{"-plan args -h", []string{"-plan", plan("help.json", "-h")}, 0, "usage: mangosim raftsim"},
		{"-plan with -sweep", []string{"-wasm", junk, "-plan", plan("ok.json"), "-sweep", "1:2"}, 2, "does not combine with -sweep or -branch"},
		// The two -dropfaults rows that hit no refusal run on to scenario.Run,
		// where the host refuses the junk module ("not a wasm module"): the
		// same return as "single run guest does not compile" below, reached
		// past the -dropfaults and -plan refusals, which the marker shows.
		{"-dropfaults", []string{"-wasm", junk, "-dropfaults"}, 2, "not a wasm module"},
		{"-dropfaults with -replay", []string{"-wasm", junk, "-replay", filepath.Join(missing, "t.txt"), "-dropfaults"}, 2, "-dropfaults does not combine with -replay"},
		{"-dropfaults with -sweep", []string{"-wasm", junk, "-dropfaults", "-sweep", "1:2"}, 2, "-dropfaults runs one seed"},
		{"-dropfaults with -branch", []string{"-wasm", junk, "-dropfaults", "-branch", "2s"}, 2, "-dropfaults runs one seed"},
		{"-dropfaults with -swarm", []string{"-wasm", junk, "-dropfaults", "-swarm"}, 2, "-dropfaults does not combine with -swarm"},
		{"-dropfaults with -plan", []string{"-wasm", junk, "-dropfaults", "-plan", plan("drop.json")}, 2, "not a wasm module"},
		{"-cache unusable", []string{"-wasm", junk, "-cache", "/dev/null/x"}, 2, "/dev/null/x"},
		{"-cpuprofile uncreatable", []string{"-wasm", junk, "-cpuprofile", filepath.Join(missing, "cpu.prof")}, 2, "nodir/cpu.prof"},
		{"options do not resolve", []string{"-wasm", junk, "-swarm-modes", "x"}, 2, "-swarm-modes needs -swarm"},
		{"-wasm unreadable", []string{"-wasm", filepath.Join(missing, "g.wasm")}, 2, "nodir/g.wasm"},
		{"bad -sweep", []string{"-wasm", junk, "-sweep", "x"}, 2, "bad -sweep"},
		{"sweep guest does not compile", []string{"-wasm", junk, "-sweep", "1:1"}, 2, ""},
		{"single run guest does not compile", []string{"-wasm", junk}, 2, ""},
		{"-replay unreadable", []string{"-wasm", junk, "-replay", filepath.Join(missing, "t.txt")}, 2, "nodir/t.txt"},
		{"-replay not a trace", []string{"-wasm", junk, "-replay", path("junk.txt", []byte("junk\n"))}, 2, "header line"},
		{"-replay header disk model bad", []string{"-wasm", junk, "-replay", trace("disk.txt", junkBytes, nil, func(h *host.Header) { h.Disk = "nosuchdisk" })}, 2, "nosuchdisk"},
		{"-replay trace -plan unreadable", []string{"-wasm", junk, "-replay", trace("tplan.txt", junkBytes, []string{"-plan", filepath.Join(missing, "tp.json")}, nil)}, 2, "nodir/tp.json"},
		{"-replay embedded plan args flag error", []string{"-wasm", junk, "-replay", trace("eplan.txt", junkBytes, nil, func(h *host.Header) {
			h.Plan = &host.Plan{Format: host.PlanFormat, Version: host.PlanVersion, Seed: 1, Args: []string{"-nosuchembedded"}}
		})}, 2, "flag provided but not defined: -nosuchembedded"},
		{"-replay trace args flag error", []string{"-wasm", junk, "-replay", trace("targs.txt", junkBytes, []string{"-nosuchtraceflag"}, nil)}, 2, "flag provided but not defined: -nosuchtraceflag"},
		{"-replay trace args -h", []string{"-wasm", junk, "-replay", trace("thelp.txt", junkBytes, []string{"-h"}, nil)}, 0, "usage: mangosim raftsim"},
		{"-replay -fs differs", []string{"-wasm", junk, "-fs", disk.FSExt4.String(), "-replay", trace("fs.txt", junkBytes, nil, nil)}, 2, "-fs/-fsyncerr on the command line select disk model"},
		{"-replay other guest", []string{"-wasm", junk, "-replay", trace("other.txt", []byte("another guest"), nil, nil)}, 2, "refusing to replay"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var so, se bytes.Buffer
			code := Main(c.args, &so, &se)
			if code != c.code || !strings.Contains(se.String(), c.stderr) || (c.code == 2 && se.Len() == 0) {
				t.Fatalf("Main %q = %d, want %d with stderr holding %q\nstdout:\n%s\nstderr:\n%s", c.args, code, c.code, c.stderr, so.String(), se.String())
			}
		})
	}
}

// parseExit maps a parse error to the code flag.ExitOnError gave it.
func TestParseExit(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if got := parseExit(fs.Parse([]string{"-h"})); got != 0 {
		t.Errorf("-h: %d, want 0", got)
	}
	if got := parseExit(fs.Parse([]string{"-nosuch"})); got != 2 {
		t.Errorf("-nosuch: %d, want 2", got)
	}
}
