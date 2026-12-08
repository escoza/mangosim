package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"go.escoza.com/mangosim/shard"
)

// testCmd is `mangosim test [packages] [-seeds a:b] [-j N] [-out DIR] [-cache DIR] [-run RE] [-timeout D] [-v] [-allow-udp]`.
//
// It runs `go test` on the packages (default ./...) with the sweep settings in
// the environment (MANGOSIM_SEEDS, MANGOSIM_J, MANGOSIM_OUT; see package sim). Tests
// that call sim.Run build their guest for wasip1, sweep the seed range through
// the shard runner (the code behind `mangosim sweep --shard`) and write DIR
// (default mangosim-out/); other tests run once, as usual. -cache sets the
// persistent compile cache (MANGOSIM_CACHE; default <user cache dir>/mangosim/wazero,
// "off" for none). Packages run one at a
// time (-p 1), so -j is the whole machine's parallelism. When go test is done,
// it prints, per scenario, the seeds that violated a check and a replay
// command for each. The exit code is go test's.
func testCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	seeds := fs.String("seeds", "1:100", "seed range a:b (inclusive)")
	jobs := fs.Int("j", min(runtime.NumCPU(), 4), "parallel runs")
	out := fs.String("out", "mangosim-out", "output directory")
	cacheDir := fs.String("cache", "", `persistent wazero compile cache dir (default <user cache dir>/mangosim/wazero; "off" for none)`)
	run := fs.String("run", "", "only tests matching this regexp (go test -run)")
	timeout := fs.String("timeout", "0", "go test -timeout (0 = none; a big sweep outlives go test's 10m default)")
	verbose := fs.Bool("v", false, "go test -v")
	allowUDP := fs.Bool("allow-udp", false, "experimental: run guests whose own code calls UDP APIs (net.ListenUDP and friends reach no other node: total packet loss; simnet.ListenPacket is the simulated UDP)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: mangosim test [packages] [-seeds a:b] [-j N] [-out DIR] [-cache DIR] [-run RE] [-timeout D] [-v] [-allow-udp]   (packages default ./...)")
		fs.PrintDefaults()
	}
	// Flags may come after the package list: mangosim test ./... -seeds 1:100 -j 6
	var pkgs []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		pkgs = append(pkgs, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(pkgs) == 0 {
		pkgs = []string{"./..."}
	}
	if r, err := shard.ParseSeedRange(*seeds); err != nil || r.Last < r.First {
		fmt.Fprintln(stderr, "bad -seeds (want a:b):", *seeds)
		return 2
	}
	if *jobs < 1 {
		fmt.Fprintln(stderr, "bad -j:", *jobs)
		return 2
	}
	outAbs, err := filepath.Abs(*out)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	gt := []string{"test", "-count=1", "-p", "1", "-timeout", *timeout}
	if *run != "" {
		gt = append(gt, "-run", *run)
	}
	if *verbose {
		gt = append(gt, "-v")
	}
	gt = append(gt, pkgs...)
	cmd := exec.Command("go", gt...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Env = append(hostTestEnv(os.Environ()), "MANGOSIM_SEEDS="+*seeds, fmt.Sprintf("MANGOSIM_J=%d", *jobs), "MANGOSIM_OUT="+outAbs)
	if *allowUDP {
		cmd.Env = append(cmd.Env, "MANGOSIM_ALLOW_UDP=1")
	}
	if *verbose {
		cmd.Env = append(cmd.Env, "MANGOSIM_BUILD_VERBOSE=1") // keep the raw compiler output under the diagnosis
	}
	if *cacheDir != "" {
		c := *cacheDir
		if c != "off" {
			if c, err = filepath.Abs(c); err != nil {
				fmt.Fprintln(stderr, err)
				return 2
			}
		}
		cmd.Env = append(cmd.Env, "MANGOSIM_CACHE="+c)
	}
	fmt.Fprintf(stderr, "mangosim: go %s  (seeds %s, -j %d, out %s)\n", strings.Join(gt, " "), *seeds, *jobs, *out)
	start := time.Now()
	code := 0
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			fmt.Fprintln(stderr, "mangosim test:", err)
			return 2
		}
	}
	if inconclusive := summarize(stdout, outAbs, *out, start, code); inconclusive > 0 && code == 0 {
		fmt.Fprintf(stderr, "mangosim: %d inconclusive seeds: failing the run (inconclusive is never a pass)\n", inconclusive)
		code = 1
	}
	return code
}

// hostTestEnv is environ as the host-side go children of `mangosim test`,
// `mangosim replay` (of a sim.Run trace), and `mangosim bench` should see it.
// After eval "$(mangosim env)" the shell exports GOOS=wasip1 GOARCH=wasm and a
// GOFLAGS with mangosim's -overlay, -modfile and -trimpath: they are meant for
// the stock go command building a guest, and here they would build a native
// test or benchmark binary for wasip1 (exec format error) or carry mangosim
// env's overlay and modfile into bench's own builds. GOOS and GOARCH are
// dropped, and GOFLAGS is the caller's own (userGoflags).
func hostTestEnv(environ []string) []string {
	get := func(k string) string {
		v := ""
		for _, e := range environ {
			if n, x, ok := strings.Cut(e, "="); ok && n == k {
				v = x // the last one wins, as in os/exec
			}
		}
		return v
	}
	var env []string
	for _, e := range environ {
		if n, _, _ := strings.Cut(e, "="); n != "GOOS" && n != "GOARCH" && n != "GOFLAGS" {
			env = append(env, e)
		}
	}
	if g := userGoflags(get, ""); g != "" { // "": with no GOFLAGS, go reads the go env file itself
		env = append(env, "GOFLAGS="+g)
	}
	return env
}

// summarize prints one block per scenario whose sweep finished since start,
// and returns how many inconclusive seeds they hold. code is go test's exit:
// with no sweep to summarize, a go test that failed is named as the cause,
// and the sim.Run hint stays for exit 0.
func summarize(w io.Writer, outAbs, outShown string, start time.Time, code int) (inconclusive int) {
	ents, _ := os.ReadDir(outAbs)
	type row struct {
		meta shard.Meta // the scenario's shard.json summary
		dir  string     // the scenario's directory name under mangosim-out
	}
	var rows []row
	for _, e := range ents {
		p := filepath.Join(outAbs, e.Name(), "shard.json")
		st, err := os.Stat(p)
		if err != nil || st.ModTime().Before(start.Add(-time.Second)) {
			continue
		}
		var m shard.Meta
		if b, err := os.ReadFile(p); err != nil || json.Unmarshal(b, &m) != nil {
			continue
		}
		rows = append(rows, row{m, e.Name()})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].dir < rows[j].dir })
	if len(rows) == 0 {
		if code != 0 {
			fmt.Fprintf(w, "mangosim: go test failed (exit %d) before any scenario sweep finished; see its output above\n", code)
			return 0
		}
		fmt.Fprintf(w, "mangosim: no scenario sweeps ran (a test must call sim.Run); nothing written to %s\n", outShown)
		return 0
	}
	fmt.Fprintf(w, "mangosim: results in %s\n", outShown)
	fmt.Fprintln(w, "  (violating: a check failed. inconclusive: no violation, but a check could not decide; never a pass, fails the run. errored: no verdict, e.g. a timeout)")
	for _, r := range rows {
		m := r.meta
		inconclusive += len(m.Inconclusive)
		fmt.Fprintf(w, "  %-24s %d seeds %d:%d  %d violating  %d inconclusive  %d errored  %.1fs\n", r.dir, m.Runs, m.From, m.To, len(m.Bad), len(m.Inconclusive), len(m.Errors), m.WallSecs)
		if line, warn := m.FaultCoverage(); line != "" {
			fmt.Fprintf(w, "    %s\n", line)
			if warn != "" {
				fmt.Fprintf(w, "    %s\n", warn)
			}
		}
		if b, err := os.ReadFile(filepath.Join(outAbs, r.dir, "build-warnings.txt")); err == nil {
			fmt.Fprintf(w, "    build warnings (the guest builds, but see below):\n%s", indent(string(b), "      "))
		}
		for i, seed := range m.Inconclusive {
			if i == 5 {
				fmt.Fprintf(w, "    ... and %d more inconclusive under %s/%s/fail/\n", len(m.Inconclusive)-5, outShown, r.dir)
				break
			}
			var fj struct {
				Inconclusive []string `json:"inconclusive"` // why the check could not decide; empty -> "(no message)"
				Replay       string   `json:"replay"`       // the seed's replay command
			}
			b, _ := os.ReadFile(filepath.Join(outAbs, r.dir, "fail", fmt.Sprint(seed), "faults.json"))
			json.Unmarshal(b, &fj)
			fmt.Fprintf(w, "    seed %d INCONCLUSIVE (a check could not decide; not a pass): %s\n", seed, firstOr(fj.Inconclusive, "(no message)"))
			fmt.Fprintf(w, "      replay: %s\n      view:   mangosim view %s\n", fj.Replay, shellQuotePath(fmt.Sprintf("%s/%s/fail/%d/trace.txt", outShown, r.dir, seed)))
		}
		if len(m.Errors) > 0 {
			msgs := map[uint64]string{}
			if b, err := os.ReadFile(filepath.Join(outAbs, r.dir, "summary.jsonl")); err == nil {
				recs, _ := shard.ReadSummary(b)
				for _, rec := range recs {
					msgs[rec.Seed] = rec.Error
				}
			}
			for i, seed := range m.Errors {
				if i == 5 {
					fmt.Fprintf(w, "    ... and %d more errored seeds (see %s/%s/summary.jsonl)\n", len(m.Errors)-5, outShown, r.dir)
					break
				}
				fmt.Fprintf(w, "    seed %d ERRORED (no verdict): %s\n", seed, msgs[seed])
			}
		}
		for i, seed := range m.Bad {
			if i == 5 {
				fmt.Fprintf(w, "    ... and %d more under %s/%s/fail/\n", len(m.Bad)-5, outShown, r.dir)
				break
			}
			var fj struct {
				Violations []string `json:"violations"` // what the checks caught; empty -> "(no message)"
				Replay     string   `json:"replay"`     // the seed's replay command
			}
			b, _ := os.ReadFile(filepath.Join(outAbs, r.dir, "fail", fmt.Sprint(seed), "faults.json"))
			json.Unmarshal(b, &fj)
			fmt.Fprintf(w, "    seed %d: %s\n", seed, firstOr(fj.Violations, "(no message)"))
			fmt.Fprintf(w, "      replay: %s\n      view:   mangosim view %s\n", fj.Replay, shellQuotePath(fmt.Sprintf("%s/%s/fail/%d/trace.txt", outShown, r.dir, seed)))
		}
	}
	return inconclusive
}

// indent prefixes every non-empty line of s.
func indent(s, prefix string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = prefix + l
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

func firstOr(s []string, def string) string {
	if len(s) == 0 {
		return def
	}
	if len(s) > 1 {
		return fmt.Sprintf("%s (+%d more)", s[0], len(s)-1)
	}
	return s[0]
}
