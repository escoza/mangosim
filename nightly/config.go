// Package nightly is the logic of the continuous runner (N1): the target
// config, the violation signature and the class database that dedupes hits,
// the pass/fail reading of regression plans and controls, and the static
// dashboard. It knows nothing about wasm or git; cmd/mangosim/nightly.go drives
// the host, the shard runner and replay with it.
package nightly

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is continuous/<target>.yaml.
type Config struct {
	// Target names the output directory (continuous/out/<target>/).
	Target string `yaml:"target"`
	// HarnessVersion is bumped on every harness-side change (guest, checker,
	// fault mix, invariants). Hits across versions are not compared: the class
	// database is archived and restarted when it changes.
	HarnessVersion int `yaml:"harness_version"`

	Upstream Upstream `yaml:"upstream"` // git repo, ref and Go module of the system under test
	Build    Build    `yaml:"build"`    // recipe for the wasip1 guest build

	// Scenario holds the raft scenario options as raftsim flags
	// (["-servers","3","-faults","6","-mix","partition=3,..."]), the same
	// flags `mangosim sweep`, `replay` and `shrink` take.
	Scenario struct {
		Args []string `yaml:"args"` // raftsim flags; empty = the scenario defaults
	} `yaml:"scenario"`

	// seed schedule of each night: first seed, count, shard size
	Seeds struct {
		// From is the first seed of the first night; later nights continue
		// where the previous one stopped (state.json).
		From uint64 `yaml:"from"`
		// Budget is the number of fresh seeds per night.
		Budget int `yaml:"budget"`
		// ShardSize is the seeds per shard: the unit of the window check.
		ShardSize int `yaml:"shard_size"`
	} `yaml:"seeds"`

	// Window is the wall-clock limit of the whole nightly run (fetch, build,
	// controls, regression plans, seeds, replays). No shard starts after it.
	Window time.Duration `yaml:"window"`
	// SeedTimeout is the wall-clock limit of one seed; a seed that exceeds it
	// is quarantined as a timeout, never counted as clean or as a hit.
	SeedTimeout time.Duration `yaml:"seed_timeout"`
	// Watchdog arms the D4 host watchdog (host.Config.Watchdog) for every
	// run of the night, seeds and cases alike: one scheduler step that holds
	// its thread's CPU for this much wall time without yielding stops the
	// run, which is quarantined as "watchdog". 0, the default, leaves the
	// watchdog off; a negative value is refused.
	Watchdog time.Duration `yaml:"watchdog"`
	// MaxNewClasses caps the new classes entering the verification queue per
	// night; further new classes are stored as deferred (3.9: default 3).
	MaxNewClasses int `yaml:"max_new_classes"`
	// ShrinkBudget is the max runs `mangosim shrink` may spend on each new class
	// (Q1); 0 turns shrinking off.
	ShrinkBudget int `yaml:"shrink_budget"`

	// Regression are fault plans with an expected outcome, run before the
	// seed budget. Controls run before those; a failed control freezes hits.
	Regression []Case `yaml:"regression"`
	Controls   []Case `yaml:"controls"` // calibration cases; at least one expects violates and one expects clean
}

// Upstream is the system under test.
type Upstream struct {
	Repo string `yaml:"repo"` // git URL (the nightly host must reach it)
	// Ref is a full commit sha (pinned) or a branch or tag (tracking).
	Ref string `yaml:"ref"`
	// Module is the Go module path of the upstream, replaced by the checkout.
	Module string `yaml:"module"`
}

// Build is the guest build recipe: the guest is
//
//	GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -mod=mod \
//	    -modfile=<run>/build.mod -tags <Tags> -o raft.wasm <Package>
//
// where build.mod is BaseModfile with Upstream.Module replaced by the
// checkout of Upstream.Ref.
type Build struct {
	Package     string   `yaml:"package"`      // main package of the guest, relative to the mangosim root
	BaseModfile string   `yaml:"base_modfile"` // go.mod to start from (its .sum sits next to it), relative to the root
	Tags        []string `yaml:"tags"`         // go build tags for the guest; empty = none
}

// Case is a run with an expected outcome: a regression plan or a control.
// Exactly one of Plan (a faults.json, run with its own seed and options) or
// Seed (a seeded run with Args on top of the scenario defaults) is set.
type Case struct {
	Name   string   `yaml:"name"`           // case name, unique across regression and controls
	Plan   string   `yaml:"plan,omitempty"` // path relative to the mangosim root
	Seed   uint64   `yaml:"seed,omitempty"` // seed of a seeded run; 0 = unset (then Plan is set)
	Args   []string `yaml:"args,omitempty"` // raftsim flags; with Plan they override the plan's options
	Expect string   `yaml:"expect"`         // "violates" or "clean"
	// Class, for Expect "violates", is the violation class that must show
	// (checker.ClassIs: "log matching" covers both log matching classes).
	// Empty accepts any class.
	Class string `yaml:"class,omitempty"`
	Note  string `yaml:"note,omitempty"` // free text for humans; the runner does not read it
}

const (
	ExpectViolates = "violates"
	ExpectClean    = "clean"
)

var targetRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// Load reads and validates a config file. Unknown keys are an error.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse reads and validates a config.
func Parse(b []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("nightly config: %w", err)
	}
	c.defaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) defaults() {
	if c.Seeds.From == 0 {
		c.Seeds.From = 1
	}
	if c.Seeds.ShardSize == 0 {
		c.Seeds.ShardSize = 200
	}
	if c.Window == 0 {
		c.Window = 2 * time.Hour
	}
	if c.SeedTimeout == 0 {
		c.SeedTimeout = 3 * time.Minute
	}
	if c.MaxNewClasses == 0 {
		c.MaxNewClasses = 3
	}
	if c.Build.Package == "" {
		c.Build.Package = "./raftguest"
	}
	if c.HarnessVersion == 0 {
		c.HarnessVersion = 1
	}
}

// Validate checks the config; the error lists every problem.
func (c *Config) Validate() error {
	var errs []string
	bad := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	if !targetRE.MatchString(c.Target) {
		bad("target %q: want lowercase letters, digits, '.', '_', '-'", c.Target)
	}
	if c.Upstream.Repo == "" || c.Upstream.Ref == "" || c.Upstream.Module == "" {
		bad("upstream needs repo, ref and module")
	}
	if c.Build.BaseModfile == "" {
		bad("build.base_modfile is required (the go.mod the replace is applied to)")
	}
	if c.Seeds.Budget <= 0 {
		bad("seeds.budget must be positive")
	}
	if c.Seeds.ShardSize <= 0 || c.Window <= 0 || c.SeedTimeout <= 0 || c.MaxNewClasses < 0 || c.ShrinkBudget < 0 {
		bad("seeds.shard_size, window, seed_timeout must be positive; max_new_classes and shrink_budget not negative")
	}
	if c.Watchdog < 0 {
		bad("watchdog must be 0 (off) or a positive wall time")
	}
	seen := map[string]bool{}
	for _, rc := range []struct {
		role  string // "regression" or "controls"
		cases []Case // the cases configured under that role
	}{{"regression", c.Regression}, {"controls", c.Controls}} {
		for i, k := range rc.cases {
			where := fmt.Sprintf("%s[%d] %q", rc.role, i, k.Name)
			switch {
			case k.Name == "":
				bad("%s: name is required", where)
			case seen[k.Name]:
				bad("%s: duplicate case name", where)
			}
			seen[k.Name] = true
			if k.Expect != ExpectViolates && k.Expect != ExpectClean {
				bad("%s: expect must be %q or %q, got %q", where, ExpectViolates, ExpectClean, k.Expect)
			}
			if (k.Plan == "") == (k.Seed == 0) {
				bad("%s: exactly one of plan or seed is required", where)
			}
			if k.Class != "" && k.Expect != ExpectViolates {
				bad("%s: class only applies to expect: violates", where)
			}
		}
	}
	// The controls are the calibration: without one that must violate and one
	// that must stay clean, a night proves nothing about the checker.
	var nv, nc int
	for _, k := range c.Controls {
		switch k.Expect {
		case ExpectViolates:
			nv++
		case ExpectClean:
			nc++
		}
	}
	if nv == 0 {
		bad("controls needs at least one with expect: %s (a planted bug the checker must find)", ExpectViolates)
	}
	if nc == 0 {
		bad("controls needs at least one with expect: %s (a run the checker must pass)", ExpectClean)
	}
	if len(errs) > 0 {
		s := "nightly config:"
		for _, e := range errs {
			s += "\n  " + e
		}
		return fmt.Errorf("%s", s)
	}
	return nil
}
