package matrix

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// The feature set is every knob a user can turn: the fields of disk.Mode,
// host.NetConfig and host.FaultMix (by reflection), the host.Config fields
// classified as features (every Config field is reflected and must be a feature
// or wiring, see classifyConfig), the F* fault kinds of host/plan.go and the
// MANGOSIM_FAULTS profiles of cmd/mangosim/exec_faults.go (both read with go/parser,
// since the profiles are unexported in package main), and a hand list of search
// techniques that have no field to reflect. A new knob is a new key, and a key
// no row or exemption accounts for fails TestMatrixComplete.

// cfgFeatures are the host.Config fields that are features.
var cfgFeatures = []string{"Sched", "Yield", "ClockCharge", "ClockPhase", "ClockStep", "Epoch", "SpinYield", "Liveness", "Supervisor", "Branch", "RandKills", "Arm"}

// cfgWiring are the host.Config fields that are not features, each with the
// reason. Every Config field is in cfgFeatures or here, never both, and a new
// field in neither fails Features (and so TestMatrixComplete).
var cfgWiring = map[string]string{
	"Seed":              "run identity",
	"Nodes":             "topology",
	"Args":              "guest argv",
	"StopAt":            "run length",
	"Net":               "covered by the net.* keys (NetConfig fields)",
	"Kills":             "an explicit fault list; the plan.* kinds name the fault",
	"RandKillWindow":    "parameter of cfg.RandKills",
	"Pauses":            "an explicit fault list; the plan.* kinds name the fault",
	"ClockSteps":        "an explicit fault list; the plan.* kinds name the fault",
	"SlowDisks":         "an explicit fault list; the plan.* kinds name the fault",
	"DiskFaults":        "an explicit fault list; the plan.* kinds name the fault",
	"SlowIOs":           "an explicit fault list; the plan.* kinds name the fault",
	"DiskPicks":         "causal A/B control: forces or suppresses one drawn disk outcome; the faults themselves come from Disk (disk.* keys)",
	"Disk":              "covered by the disk.* keys (disk.Mode fields)",
	"NetSched":          "message-order search knob (pctcp): reorders deliveries, no fault class; off changes no trace",
	"Servers":           "which nodes are fault targets",
	"RandFaults":        "count of seeded faults; the mix.* keys and plan.* kinds name the fault",
	"FaultFrom":         "parameter of RandFaults",
	"FaultTo":           "parameter of RandFaults",
	"FaultMix":          "covered by the mix.* keys (FaultMix fields)",
	"Plan":              "covered by the plan.* keys (F* kinds)",
	"TraceSched":        "observation only: traces are unchanged",
	"WallClockLeak":     "breaks determinism; exists for the CPU benchmark",
	"Interpreter":       "wazero engine choice; same traces",
	"Prof":              "observation only",
	"Fast":              "instantiation speed-up; same traces",
	"Env":               "guest environment",
	"MemPages":          "guest memory cap; no trace change",
	"GuestProf":         "observation only",
	"Wakes":             "observation only",
	"Ctx":               "wall-time bound; never changes a finished trace",
	"Watchdog":          "wall-time busy-loop bound under Ctx; never changes a finished trace",
	"WallLimit":         "wall-time bound checked at scheduler steps; never changes a finished trace (TestWallLimitTraceUnchanged)",
	"WallLimitCalls":    "the same wall-time bound read at host calls too; never changes a finished trace (TestWallLimitCallsTraceIdentity)",
	"watchdogCPU":       "in-package test hook: the watchdog's per-thread CPU clock",
	"leakHook":          "in-package test hook: intercepts leak_settle and leak_report",
	"Files":             "preloaded disk content",
	"StrictUnsupported": "how an unsupported call ends a guest; not a fault",
	"Argv0":             "guest argv[0]",
	"Crash":             "the crash/recover helper's mode (host/crashscope.go): changes nothing for a guest that never opens a crash scope, and every caller sets CrashOff until mangosim exec turns it on (crash-helper PR 3, which moves it to cfgFeatures)",
	"Compiler":          "compile cache; never changes a trace",
	"DiskTap":           "observation only: a tap may only read the disk, and changes no trace",
}

// configFieldNames are the field names of t, descending into embedded structs
// (host.Config embeds RunSpec and Harness, and its fields are named by their
// own names, as in sim/golden_test.go).
func configFieldNames(t reflect.Type) []string {
	var ns []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct {
			ns = append(ns, configFieldNames(f.Type)...)
			continue
		}
		ns = append(ns, f.Name)
	}
	return ns
}

// classifyConfig fails closed on the fields of a Config type (its embedded
// halves included): one that is in neither features nor wiring, one in both,
// and a name in either list that is no field (so neither list goes stale).
func classifyConfig(t reflect.Type, features []string, wiring map[string]string) error {
	isFeature := map[string]bool{}
	for _, f := range features {
		isFeature[f] = true
	}
	var bad []string
	has := map[string]bool{}
	for _, n := range configFieldNames(t) {
		has[n] = true
		_, w := wiring[n]
		switch {
		case isFeature[n] && w:
			bad = append(bad, n+" is both a feature and wiring")
		case !isFeature[n] && !w:
			bad = append(bad, n+" is unclassified (add it to cfgFeatures, or to cfgWiring with a reason)")
		}
	}
	for _, f := range features {
		if !has[f] {
			bad = append(bad, "cfgFeatures names "+f+", which is no field (stale)")
		}
	}
	for n, why := range wiring {
		if !has[n] {
			bad = append(bad, "cfgWiring names "+n+", which is no field (stale)")
		}
		if strings.TrimSpace(why) == "" {
			bad = append(bad, "cfgWiring "+n+" has no reason")
		}
	}
	if len(bad) == 0 {
		return nil
	}
	sort.Strings(bad)
	return fmt.Errorf("%s: %s", t, strings.Join(bad, "; "))
}

// handFeatures are search techniques that no field or constant names.
var handFeatures = []string{"search.random", "search.swarm", "search.shrink", "search.exec"}

// Minimum parsed counts: a parser that finds fewer has lost its target (a
// renamed var, a moved file) and must fail, not report an empty set.
const (
	minPlanKinds    = 13
	minExecProfiles = 5
)

// Source files of the parsed features, relative to examples/matrix.
const (
	planFile = "../../host/plan.go"
	execFile = "../../cmd/mangosim/exec_faults.go"
)

func fieldKeys(prefix string, t reflect.Type) []string {
	var ks []string
	for i := 0; i < t.NumField(); i++ {
		ks = append(ks, prefix+"."+t.Field(i).Name)
	}
	return ks
}

// planKinds returns the string values of the F* constants of plan.go.
func planKinds(path string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return nil, err
	}
	var ks []string
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, s := range g.Specs {
			vs := s.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if len(n.Name) < 2 || n.Name[0] != 'F' || n.Name[1] < 'A' || n.Name[1] > 'Z' || i >= len(vs.Values) {
					continue
				}
				if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					v, err := strconv.Unquote(lit.Value)
					if err != nil {
						return nil, err
					}
					ks = append(ks, "plan."+v)
				}
			}
		}
	}
	if len(ks) < minPlanKinds {
		return nil, fmt.Errorf("%s: found %d F* kinds %v, want at least %d", path, len(ks), ks, minPlanKinds)
	}
	return ks, nil
}

// execProfileKeys returns the keys of the execProfiles map literal.
func execProfileKeys(path string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return nil, err
	}
	var ks []string
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "execProfiles" || len(vs.Values) != 1 {
			return true
		}
		if cl, ok := vs.Values[0].(*ast.CompositeLit); ok {
			for _, e := range cl.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if lit, ok := kv.Key.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if v, err := strconv.Unquote(lit.Value); err == nil {
							ks = append(ks, "exec."+v)
						}
					}
				}
			}
		}
		return false
	})
	if len(ks) < minExecProfiles {
		return nil, fmt.Errorf("%s: found %d execProfiles keys %v, want at least %d", path, len(ks), ks, minExecProfiles)
	}
	return ks, nil
}

// Features returns the sorted feature keys. It fails closed: an unclassified
// or stale Config field, or a parser that finds too little is an error.
func Features() ([]string, error) {
	ks := append(fieldKeys("disk", reflect.TypeOf(disk.Mode{})), fieldKeys("net", reflect.TypeOf(host.NetConfig{}))...)
	ks = append(ks, fieldKeys("mix", reflect.TypeOf(host.FaultMix{}))...)
	ct := reflect.TypeFor[host.Config]()
	if err := classifyConfig(ct, cfgFeatures, cfgWiring); err != nil {
		return nil, err
	}
	for _, name := range cfgFeatures {
		ks = append(ks, "cfg."+name)
	}
	pk, err := planKinds(planFile)
	if err != nil {
		return nil, err
	}
	ek, err := execProfileKeys(execFile)
	if err != nil {
		return nil, err
	}
	ks = append(append(append(ks, pk...), ek...), handFeatures...)
	sort.Strings(ks)
	for i := 1; i < len(ks); i++ {
		if ks[i] == ks[i-1] {
			return nil, fmt.Errorf("duplicate feature key %s", ks[i])
		}
	}
	return ks, nil
}

// account maps every feature key to the row or exemption that accounts for
// it. It reports unaccounted keys, keys two entries claim, and claims of keys
// that are not features.
func account(features []string, rows []Row, exempt map[string]string) (unaccounted, doubled, unknown []string) {
	known := map[string]bool{}
	for _, k := range features {
		known[k] = true
	}
	owner := map[string]string{}
	claim := func(k, by string) {
		if !known[k] {
			unknown = append(unknown, by+" claims "+k)
			return
		}
		if prev, ok := owner[k]; ok {
			doubled = append(doubled, fmt.Sprintf("%s: %s and %s", k, prev, by))
			return
		}
		owner[k] = by
	}
	for _, r := range rows {
		for _, k := range r.Features {
			claim(k, "row "+r.ID)
		}
	}
	for k := range exempt {
		claim(k, "exempt")
	}
	for _, k := range features {
		if _, ok := owner[k]; !ok {
			unaccounted = append(unaccounted, k)
		}
	}
	sort.Strings(unaccounted)
	sort.Strings(doubled)
	sort.Strings(unknown)
	return
}

// joined renders a key list for a failure message.
func joined(ks []string) string { return strings.Join(ks, ", ") }
