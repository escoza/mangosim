package sim

// The shard target of Run and Sweep: runTarget implements shard.Target for a
// Scenario (Name, Options, Run, Artifacts), with its run-ID options, replay
// line and artifacts (faultsJSON). sim.go builds it and calls exists and
// hostIdentical from the build and replay paths.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
)

// ---- shard target ----

type runTarget struct {
	// s is the scenario being run.
	s Scenario
	// mod is the compiled guest module, loaded once (host.Load): every seed's
	// run and header take it, so the module is hashed once per sweep.
	mod     *host.Module
	testCmd string // empty when called from Sweep without a test
	dir     string // the scenario's output directory
	udp     string // "guest", "deps" or "": who calls UDP APIs (trace header)
}

func (t *runTarget) Name() string { return "sim" }

func (t *runTarget) Options() json.RawMessage {
	c := t.s.config(0)
	j, _ := json.Marshal(struct {
		Name       string   `json:"name"`                      // scenario name
		Nodes      int      `json:"nodes"`                     // node count of the run's config
		Stop       string   `json:"stop"`                      // virtual stop time, as a string
		Partitions int      `json:"partitions"`                // seeded random partitions (Net.RandPartitions)
		Kills      int      `json:"kills"`                     // seeded random kills (RandKills)
		Drops      bool     `json:"partition_drops,omitempty"` // whether partitions drop data segments (Net.PartitionDrops)
		Args0      []string `json:"args_node0,omitempty"`      // node 0's args; omitted when empty
		Checks     int      `json:"checks"`                    // number of checks the scenario runs
	}{t.s.name(), c.Nodes, c.StopAt.String(), c.Net.RandPartitions, c.RandKills, c.Net.PartitionDrops, argsOf(c, 0), len(t.s.Check)})
	return j
}

func argsOf(c host.Config, id int) []string {
	if c.Args == nil {
		return nil
	}
	return c.Args(id)
}

// stopGrace is how long after Timeout a run may take to stop.
const stopGrace = 30 * time.Second

func (t *runTarget) Run(seed uint64) (*shard.Outcome, error) {
	type res struct {
		r    *Result             // the run's result
		viol []checker.Violation // the seed's violations from the checks
		inc  []string            // why a check could not decide (inconclusive)
		err  error               // the run's error, if it failed
	}
	ch := make(chan res, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				ch <- res{err: fmt.Errorf("panic: %v", p)}
			}
		}()
		r, viol, inc, err := t.s.runOne(t.mod, seed)
		ch <- res{r, viol, inc, err}
	}()
	// runOne stops the run at Timeout (host.Config.Ctx). The backstop below
	// only fires if that stop itself failed; the run is then abandoned.
	var backstop <-chan time.Time
	if limit := t.s.timeout(); limit > 0 {
		tm := time.NewTimer(limit + stopGrace)
		defer tm.Stop()
		backstop = tm.C
	}
	var x res
	select {
	case x = <-ch:
	case <-backstop:
		return nil, fmt.Errorf("timeout: seed %d did not finish within %v of wall time, and was not stopped %v later; its run is abandoned", seed, t.s.timeout(), stopGrace)
	}
	r, viol, inc, err := x.r, x.viol, x.inc, x.err
	if err != nil {
		return nil, err
	}
	o := &shard.Outcome{TraceSHA256: r.TraceHash, Bad: len(viol) > 0, Violations: viol, Inconclusive: inc,
		Summary: fmt.Sprintf("%d violations", len(viol)), Steps: int64(r.Steps), VirtEnd: r.VirtEnd}
	shard.FillFaults(o, r.Trace) // the one cov-to-Outcome mapping, shared with the targets
	if len(inc) > 0 {
		o.Summary += fmt.Sprintf(", %d inconclusive", len(inc))
	}
	if o.Bad || len(inc) > 0 {
		o.Trace = r.Trace
	}
	if o.Bad {
		o.DiskModel, o.StrictTags = r.DiskModel, r.StrictTags // D9 labels, metadata only
	}
	return o, nil
}

// faultsJSON is the fail/<seed>/faults.json of a sim sweep: a record of the
// run's fault options and the plan lines the host traced, with the replay
// command. It is not a fault plan: mangosim shrink reads only the plan files
// of host.PlanFormat (host.ParsePlan refuses any other), which a sweep of a
// registry target writes in the same place.
type faultsJSON struct {
	Note       string   `json:"note"`       // fixed note about this file's format (faultsJSONNote)
	Scenario   string   `json:"scenario"`   // scenario name
	Seed       uint64   `json:"seed"`       // the failing seed
	Nodes      int      `json:"nodes"`      // node count of the run's config
	Stop       string   `json:"stop"`       // virtual stop time of the run's config, as a string
	Partitions int      `json:"partitions"` // Net.RandPartitions of the run's config
	Kills      int      `json:"kills"`      // RandKills of the run's config
	Plan       []string `json:"plan"`       // the host's traced "sim plan" lines; empty slice = none traced
	Violations []string `json:"violations"` // the seed's violation lines (checker.Texts)
	// Inconclusive: why the checks could not decide the seed.
	Inconclusive []string `json:"inconclusive,omitempty"`
	Replay       string   `json:"replay"` // ready-to-run replay command; "" when there is no test command
}

func (t *runTarget) replayCmd(seed uint64) string {
	if t.testCmd == "" {
		return ""
	}
	// Absolute paths and a cd: the line works from any directory, and the
	// test binary (which runs in the package directory) finds the trace.
	return fmt.Sprintf("cd %s && MANGOSIM_REPLAY=%s %s", shq(moduleRoot()), shq(filepath.Join(t.dir, "fail", fmt.Sprint(seed), "trace.txt")), t.testCmd)
}

// faultsJSONNote is the "note" of every faults.json a sim sweep writes: what
// the file holds, in a reader's words and with no internal code name.
const faultsJSONNote = "the options that generate the faults plus the plan lines the host traced; this file is a record, not a replayable fault plan (shrink the failing run with mangosim shrink -sim on the trace.txt beside it)"

func (t *runTarget) Artifacts(seed uint64, o *shard.Outcome) map[string][]byte {
	cmd := t.replayCmd(seed)
	c := t.s.config(seed)
	fj := faultsJSON{
		Note:     faultsJSONNote,
		Scenario: t.s.name(), Seed: seed, Nodes: c.Nodes, Stop: c.StopAt.String(), Partitions: c.Net.RandPartitions, Kills: c.RandKills,
		Plan: []string{}, Violations: checker.Texts(o.Violations), Inconclusive: o.Inconclusive, Replay: cmd,
	}
	for _, l := range strings.Split(string(o.Trace), "\n") {
		if f := strings.Fields(l); len(f) > 3 && f[1] == "sim" && f[2] == "plan" {
			fj.Plan = append(fj.Plan, strings.Join(f[3:], " "))
		}
	}
	j, _ := json.MarshalIndent(fj, "", "  ")
	h := host.NewModuleHeader(t.mod, seed, nil, disk.Model{FS: c.Disk.FS, FsyncErr: c.Disk.FsyncErr})
	h.Target, h.Replay, h.UDP = "sim:"+t.s.name(), cmd, t.udp
	tr := filepath.Join(t.dir, "fail", fmt.Sprint(seed), "trace.txt")
	text := strings.Join(checker.Texts(o.Violations), "\n")
	if len(o.Inconclusive) > 0 {
		text += "\nINCONCLUSIVE (a check could not decide; not a pass):\n" + strings.Join(o.Inconclusive, "\n")
	}
	report := fmt.Sprintf("scenario %s seed %d\n%s\n\nreplay: %s\nview:   mangosim view %s\n",
		t.s.name(), seed, text, cmd, tr)
	if cmd != "" && len(o.Violations) > 0 {
		report += "shrink: " + shrinkLine(tr) + "\n"
	}
	return map[string][]byte{
		"trace.txt":   h.Marshal(o.Trace),
		"faults.json": append(j, '\n'),
		"report.txt":  []byte(report),
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// hostIdentical is the suffix of a byte-identical replay report when the host
// changed since the trace was written.
func hostIdentical(change string) string {
	if change == "" {
		return ""
	}
	return host.ReplayHostIdentical(change)
}
