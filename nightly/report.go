package nightly

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Quarantine kinds. A quarantined seed is "needs harness work": never counted
// as clean and never a hit.
const (
	QInconclusive = "inconclusive" // a check could not decide (porcupine Unknown, kit warnings)
	QTimeout      = "timeout"      // the seed exceeded the per-seed wall limit
	// QWatchdog is the D4 watchdog (config `watchdog`, host.Config.Watchdog):
	// one scheduler step held its thread's CPU for the armed window without
	// yielding, so the run stopped before the seed limit. Like a timeout it
	// is never counted as clean, as a violation or as a hit.
	QWatchdog = "watchdog"
	QError    = "error" // the run itself failed
)

// Quarantined is one seed that is neither clean nor a hit.
type Quarantined struct {
	Seed   uint64 `json:"seed"`   // seed that was quarantined
	Kind   string `json:"kind"`   // Q* word: "inconclusive", "timeout", "watchdog" or "error"
	Reason string `json:"reason"` // why: checker reasons joined by "; ", or the run error text
}

// NonDeterministic is a failing seed whose replays did not agree: a
// determinism P0, not a finding.
type NonDeterministic struct {
	Seed   uint64 `json:"seed"`   // failing seed whose replays disagreed
	Detail string `json:"detail"` // how the replays differed
}

// HitRecord is a confirmed hit of the night with what was done with it. A
// hit is filed once per distinct signature among its violations.
type HitRecord struct {
	Hit
	Classes    []FilingRecord `json:"classes"`               // one record per distinct signature among the violations
	Dir        string         `json:"dir"`                   // hits/seed-<n>/ under the run directory
	Shrunk     string         `json:"shrunk,omitempty"`      // path of the minimal plan under the run directory; "" = not shrunk
	ShrinkNote string         `json:"shrink_note,omitempty"` // why shrinking was skipped or failed; "" = nothing to note
	// DiskModel and StrictTags label the hit with the disk models its
	// confirming replay ran under and the strictness tags its crashes raised
	// (D9, host.Result). Metadata only: they never change how a hit is
	// filed or judged. strict_tags is absent when no tag fired.
	DiskModel  string   `json:"disk_model,omitempty"`
	StrictTags []string `json:"strict_tags,omitempty"` // sorted strictness tags; nil = none
}

// FilingRecord is one class a hit was filed under.
type FilingRecord struct {
	Signature
	Disposition string `json:"disposition"`      // "new class, queued", "known class (open)", "REGRESSION: ..."
	Shrunk      string `json:"shrunk,omitempty"` // path of this class's minimal plan under the run directory; "" = not shrunk
}

// SeedStats are the night's seed budget.
type SeedStats struct {
	From         uint64  `json:"from"`             // first seed of the night, inclusive
	To           uint64  `json:"to"`               // last seed of the night, inclusive
	Planned      int     `json:"planned"`          // seeds the night planned to run (To - From + 1)
	Run          int     `json:"run"`              // seeds that ran, in completed shards
	Clean        int     `json:"clean"`            // seeds with no violation and no quarantine
	Bad          int     `json:"bad"`              // seeds with a violation
	Inconclusive int     `json:"inconclusive"`     // seeds whose checks could not decide
	Errors       int     `json:"errors"`           // seeds whose run errored or timed out
	Shards       int     `json:"shards"`           // shards completed
	WallSecs     float64 `json:"wall_seconds"`     // wall time of the seed phase, seconds
	SeedsPerSec  float64 `json:"seeds_per_second"` // Run / WallSecs; 0 = no time elapsed
	Jobs         int     `json:"jobs"`             // parallel jobs per shard
	// Skipped says why the seed budget did not (fully) run: window used up,
	// frozen by a failed control, or the build failed.
	Skipped string `json:"skipped,omitempty"`
}

// RunReport is run.json: everything the dashboard shows about one night.
type RunReport struct {
	Target   string    `json:"target"`          // target name (Config.Target)
	RunID    string    `json:"run_id"`          // run id: UTC start "20060102T150405Z" unless -run-id was given
	Harness  int       `json:"harness_version"` // harness version (Config.HarnessVersion)
	Started  time.Time `json:"started"`         // wall-clock start, UTC
	WallSecs float64   `json:"wall_seconds"`    // wall time of the whole run, seconds
	Window   string    `json:"window"`          // wall-clock limit of the run (Config.Window), as a Go duration string
	// system under test as fetched this night
	Upstream struct {
		Repo    string `json:"repo"`              // git URL from the config
		Ref     string `json:"ref"`               // ref from the config: a full sha or a branch or tag
		Commit  string `json:"commit"`            // commit sha tested; "(prebuilt guest <path>)" for a prebuilt guest
		Subject string `json:"subject,omitempty"` // first line of the commit message; "" = unknown
		Pinned  bool   `json:"pinned"`            // Ref is a commit sha
	} `json:"upstream"`
	// guest build of this night
	Build struct {
		Status   string  `json:"status"`                 // "ok", "failed", "prebuilt"
		Secs     float64 `json:"seconds"`                // wall seconds spent fetching and building
		GuestSHA string  `json:"guest_sha256,omitempty"` // sha256 of the built guest wasm, hex; "" = no guest
		Log      string  `json:"log,omitempty"`          // tail of the output of a failed build
		// Failures is the number of consecutive nightly builds that failed,
		// this one included (a compile break upstream is itself a signal).
		// A failed fetch (network, bad ref) is not a build failure and is
		// counted apart in FetchFailed.
		Failures    int  `json:"consecutive_failures"`
		FetchFailed bool `json:"fetch_failed,omitempty"` // true: the fetch failed, not the build
	} `json:"build"`
	Host     string `json:"host"`     // vcs revision of the host binary
	Go       string `json:"go"`       // Go toolchain that built the host
	Identity string `json:"identity"` // image label stamped on the shards

	Controls   []CaseResult `json:"controls"`   // calibration runs; one not as expected freezes the target
	Regression []CaseResult `json:"regression"` // regression plans, run after the controls and before the seeds
	// Frozen: a control failed (now or on an earlier night and not yet
	// cleared); hits are not filed and the seed budget is not spent.
	Frozen       bool   `json:"frozen"`
	FrozenReason string `json:"frozen_reason,omitempty"` // which control failed; "" = not frozen
	// Invalid: a control did not run or could not decide (a bad flag, a
	// timeout, an inconclusive check), so the night proves nothing. No seeds
	// were run and no hit was filed. Unlike a freeze it is not carried over.
	Invalid       bool   `json:"invalid"`
	InvalidReason string `json:"invalid_reason,omitempty"` // why the night proves nothing; "" = valid night

	Seeds            SeedStats          `json:"seeds"`                      // seed budget totals of the night
	Quarantine       []Quarantined      `json:"quarantine,omitempty"`       // seeds that are neither clean nor a hit; empty = none
	NonDeterministic []NonDeterministic `json:"nondeterministic,omitempty"` // failing seeds whose replays disagreed; empty = none
	Hits             []HitRecord        `json:"hits,omitempty"`             // confirmed hits of the night; empty = none
	NewClasses       int                `json:"new_classes"`                // classes first seen tonight, queued or deferred
	DeferredClasses  int                `json:"deferred_classes"`           // of NewClasses, those stored as deferred past the per-night cap
	Queue            int                `json:"queue"`                      // open entries after the run

	// Alarms are the things a human must look at: a failed control, a
	// regression plan whose outcome changed, a determinism break, a build
	// failure. Empty is a quiet night.
	Alarms []string `json:"alarms,omitempty"`
}

// State is state.json: what carries over between nights.
type State struct {
	NextSeed      uint64 `json:"next_seed"`                  // first seed of the next night; 0 = start at Config.Seeds.From
	BuildFailures int    `json:"consecutive_build_failures"` // consecutive nights whose build failed, this one included; 0 = last build ok
	FetchFailures int    `json:"consecutive_fetch_failures"` // consecutive nights whose fetch failed; 0 = last fetch ok
	// Frozen is set when a control fails and stays until a human runs
	// `mangosim nightly -unfreeze` (or deletes it).
	Frozen       bool   `json:"frozen"`
	FrozenReason string `json:"frozen_reason,omitempty"` // which control failed; "" = not frozen
}

// LoadState reads dir/state.json (zero value if absent).
func LoadState(dir string) (State, error) {
	var s State
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

// Save writes dir/state.json.
func (s State) Save(dir string) error {
	b, _ := json.MarshalIndent(s, "", "  ")
	return writeFileAtomic(filepath.Join(dir, "state.json"), append(b, '\n'))
}

// Save writes dir/run.json.
func (r *RunReport) Save(dir string) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, "run.json"), append(b, '\n'))
}

// History reads run.json of every run directory under targetDir, oldest first.
func History(targetDir string) ([]RunReport, error) {
	ents, err := os.ReadDir(targetDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []RunReport
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(targetDir, e.Name(), "run.json"))
		if err != nil {
			continue // not a run directory (cache, src), or a run that did not finish
		}
		var r RunReport
		if json.Unmarshal(b, &r) == nil {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out, nil
}
