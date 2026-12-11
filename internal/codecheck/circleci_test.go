package codecheck

// The macOS release jobs, .circleci/config.yml, read through the same YAML
// parser as the GitHub workflow (ciworkflow_test.go): CircleCI runs them for
// release tags only, vX.Y.Z on a commit of main. Every key the config may
// hold is a field below (KnownFields), in a step too, and the checks read the
// parsed tree: one workflow, `release`, with one entry, `macos`, whose
// filters keep every branch out and let release tags alone start the job
// (either one lost, the job builds on every push, on paid macOS minutes, and
// nothing fails); one job, `macos`, which checks that the tag is on main and
// starts every multi-line command with set -euo pipefail, so that a failed
// line fails the job.

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const circleCIPath = "../../.circleci/config.yml"

// circleCIAnyBranch is the release workflow's branches.ignore: no branch starts the job.
const circleCIAnyBranch = "/.*/"

// circleCIReleaseTag is the release workflow's tags.only: a release tag, vX.Y.Z.
const circleCIReleaseTag = `/^v[0-9]+\.[0-9]+\.[0-9]+$/`

// circleCIMergeBase is what a step of job macos must run: it exits non-zero for a tag that is not on main.
const circleCIMergeBase = `git merge-base --is-ancestor "$CIRCLE_SHA1" FETCH_HEAD`

// circleCIStrict is the first line of every multi-line command: under it, a failed line fails the job.
const circleCIStrict = "set -euo pipefail"

// circleCIFile is the config as the YAML decoder reads it: a step is still a node, since a step
// is either the bare `checkout` keyword or a `run` mapping.
type circleCIFile struct {
	Version   string                      `yaml:"version"`   // the config schema version
	Jobs      map[string]circleCIJob      `yaml:"jobs"`      // by job name
	Workflows map[string]circleCIWorkflow `yaml:"workflows"` // by workflow name
}

// circleCIJob is one job of the config.
type circleCIJob struct {
	MacOS struct {
		Xcode string `yaml:"xcode"` // the Xcode version of the macOS image
	} `yaml:"macos"` // the macOS executor
	ResourceClass string      `yaml:"resource_class"` // the runner size
	Steps         []yaml.Node `yaml:"steps"`          // in order: the `checkout` keyword or a `run` mapping
}

// circleCIWorkflow is one workflow of the config.
type circleCIWorkflow struct {
	Jobs []map[string]circleCIWorkflowJob `yaml:"jobs"` // in order: one job name and what the workflow passes it
}

// circleCIWorkflowJob is a job as a workflow names it.
type circleCIWorkflowJob struct {
	Filters struct {
		Branches struct {
			Ignore string `yaml:"ignore"` // the branches that start no run; "/.*/" is all of them
		} `yaml:"branches"` // the branch filter
		Tags struct {
			Only string `yaml:"only"` // the only tags that start a run
		} `yaml:"tags"` // the tag filter
	} `yaml:"filters"` // what starts the job
}

// circleCIConfig is the config as the checks read it: the file with the `run` steps of each job
// decoded, in order. A `checkout` step has nothing to check and is left out.
type circleCIConfig struct {
	Workflows map[string]circleCIWorkflow // by workflow name
	Jobs      map[string][]circleCIRun    // by job name: its run steps, in order
}

// circleCIRun is one `run` step.
type circleCIRun struct {
	Name            string `yaml:"name"`              // the step's display name
	Command         string `yaml:"command"`           // the shell it runs
	NoOutputTimeout string `yaml:"no_output_timeout"` // the limit on the step's silence, no_output_timeout
}

// circleCIParse parses the config with every key known, each step of each job the same way:
// CircleCI refuses a key it does not know, and a config it cannot run runs no macOS job.
func circleCIParse(b []byte) (circleCIConfig, error) {
	var f circleCIFile
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return circleCIConfig{}, err
	}
	c := circleCIConfig{Workflows: f.Workflows, Jobs: make(map[string][]circleCIRun, len(f.Jobs))}
	for name, j := range f.Jobs {
		for i := range j.Steps {
			run, isRun, err := circleCIRunDecode(&j.Steps[i])
			if err != nil {
				return circleCIConfig{}, fmt.Errorf("job %s, step %d: %w", name, i, err)
			}
			if isRun {
				c.Jobs[name] = append(c.Jobs[name], run)
			}
		}
	}
	return c, nil
}

// circleCIRunDecode decodes one step node as strictly as the rest of the file: a scalar is the
// bare `checkout` keyword, which is no run step; a mapping holds only `run`. The file's decoder
// hands a step over as a node, so the `run` mapping goes through a strict decoder of its own,
// which refuses a value that is no mapping and a key circleCIRun does not have.
func circleCIRunDecode(n *yaml.Node) (circleCIRun, bool, error) {
	var run circleCIRun
	switch {
	case n.Kind == yaml.ScalarNode && n.Value == "checkout":
		return run, false, nil
	case n.Kind == yaml.MappingNode && len(n.Content) == 2 && n.Content[0].Value == "run":
		text, err := yaml.Marshal(n.Content[1])
		if err != nil {
			return run, false, err
		}
		dec := yaml.NewDecoder(bytes.NewReader(text))
		dec.KnownFields(true)
		err = dec.Decode(&run)
		return run, true, err
	}
	return run, false, errors.New("the step is not the bare `checkout` keyword or one `run` mapping")
}

// circleCIDecode parses the config, or fails the test: a config CircleCI cannot run runs no job.
func circleCIDecode(t *testing.T, b []byte) circleCIConfig {
	t.Helper()
	c, err := circleCIParse(b)
	if err != nil {
		t.Fatalf("%s does not parse (CircleCI would run no job): %v", circleCIPath, err)
	}
	return c
}

// checkCircleCI returns the ways the config differs from the pinned shape, in a fixed order.
func checkCircleCI(c circleCIConfig) []string {
	var problems []string
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	w, ok := c.Workflows["release"]
	if len(c.Workflows) != 1 || !ok {
		bad("workflows: [%s], want [release]", strings.Join(slices.Sorted(maps.Keys(c.Workflows)), " "))
	}
	// The entry is one single-key map that names macos.
	named := ok && len(w.Jobs) == 1 && slices.Equal(slices.Sorted(maps.Keys(w.Jobs[0])), []string{"macos"})
	if ok && !named {
		bad("release: %d job entries, want 1 (macos)", len(w.Jobs))
	}
	if named {
		// The job runs for release tags only: no branch, and release tags alone.
		f := w.Jobs[0]["macos"]
		if f.Filters.Branches.Ignore != circleCIAnyBranch {
			bad("macos filters.branches.ignore = %q, want %q", f.Filters.Branches.Ignore, circleCIAnyBranch)
		}
		if f.Filters.Tags.Only != circleCIReleaseTag {
			bad("macos filters.tags.only = %q, want %q", f.Filters.Tags.Only, circleCIReleaseTag)
		}
	}
	if names := slices.Sorted(maps.Keys(c.Jobs)); !slices.Equal(names, []string{"macos"}) {
		bad("jobs: [%s], want [macos]", strings.Join(names, " "))
	}
	steps := c.Jobs["macos"] // nil when the job is missing: the two checks below then report it
	if !slices.ContainsFunc(steps, func(s circleCIRun) bool { return strings.Contains(s.Command, circleCIMergeBase) }) {
		bad("macos: no step runs %s", circleCIMergeBase)
	}
	// A one-line command is its step's whole status: only a multi-line one needs the set line.
	for _, s := range steps {
		cmd := strings.TrimSuffix(s.Command, "\n")
		if strings.Contains(cmd, "\n") && !strings.HasPrefix(cmd, circleCIStrict+"\n") {
			bad("macos step %q: a multi-line command must start with %s", s.Name, circleCIStrict)
		}
	}
	return problems
}

// TestCircleCIConfig parses the config and checks the parsed tree.
func TestCircleCIConfig(t *testing.T) {
	b, err := os.ReadFile(circleCIPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range checkCircleCI(circleCIDecode(t, b)) {
		t.Error(p)
	}
}

// circleCIStepAt returns the index of the run step of job macos named name.
func circleCIStepAt(t *testing.T, c *circleCIConfig, name string) int {
	t.Helper()
	for i, s := range c.Jobs["macos"] {
		if s.Name == name {
			return i
		}
	}
	t.Fatalf("job macos has no step named %q", name)
	return -1
}

// circleCIStepOf returns the run step of job macos named name, for a mutant to plant on.
func circleCIStepOf(t *testing.T, c *circleCIConfig, name string) *circleCIRun {
	return &c.Jobs["macos"][circleCIStepAt(t, c, name)]
}

// circleCIMacosFilter calls do on what the release workflow passes job macos, then stores it
// back: a map value is not addressable.
func circleCIMacosFilter(c *circleCIConfig, do func(j *circleCIWorkflowJob)) {
	e := c.Workflows["release"].Jobs[0]
	j := e["macos"]
	do(&j)
	e["macos"] = j
}

// TestCircleCIConfigMutants plants one wrong part of the config at a time, each on a fresh
// decode of the file, so no row sees another's plant: each must yield exactly its problem
// list. The unplanted config is the positive control. M1-M12 are the plan's rows; the rows
// after them are the forms a weakened comparison would let through.
func TestCircleCIConfigMutants(t *testing.T) {
	b, err := os.ReadFile(circleCIPath)
	if err != nil {
		t.Fatal(err)
	}
	if p := checkCircleCI(circleCIDecode(t, b)); len(p) != 0 {
		t.Fatalf("positive control: the config itself fails: %q", p)
	}
	onMain, install := "The tagged commit is on main", "Install Go (the toolchain line of go.mod)"
	ancestorLine := `macos: no step runs git merge-base --is-ancestor "$CIRCLE_SHA1" FETCH_HEAD`
	onMainLine := `macos step "The tagged commit is on main": a multi-line command must start with set -euo pipefail`
	installLine := `macos step "Install Go (the toolchain line of go.mod)": a multi-line command must start with set -euo pipefail`
	mutants := []struct {
		// name is the subtest's name; do plants the change on c; want is the whole problem list.
		name string
		do   func(t *testing.T, c *circleCIConfig)
		want []string
	}{
		{"M1 tags-filter-dropped", func(_ *testing.T, c *circleCIConfig) {
			circleCIMacosFilter(c, func(j *circleCIWorkflowJob) { j.Filters.Tags.Only = "" })
		}, []string{`macos filters.tags.only = "", want "/^v[0-9]+\\.[0-9]+\\.[0-9]+$/"`}},
		{"M2 tags-any", func(_ *testing.T, c *circleCIConfig) {
			circleCIMacosFilter(c, func(j *circleCIWorkflowJob) { j.Filters.Tags.Only = "/.*/" })
		}, []string{`macos filters.tags.only = "/.*/", want "/^v[0-9]+\\.[0-9]+\\.[0-9]+$/"`}},
		{"M3 branches-dropped", func(_ *testing.T, c *circleCIConfig) {
			circleCIMacosFilter(c, func(j *circleCIWorkflowJob) { j.Filters.Branches.Ignore = "" })
		}, []string{`macos filters.branches.ignore = "", want "/.*/"`}},
		{"M4 second-entry", func(_ *testing.T, c *circleCIConfig) {
			w := c.Workflows["release"]
			w.Jobs = append(w.Jobs, map[string]circleCIWorkflowJob{"macos": {}})
			c.Workflows["release"] = w
		}, []string{`release: 2 job entries, want 1 (macos)`}},
		{"M5 second-workflow", func(_ *testing.T, c *circleCIConfig) {
			c.Workflows["nightly"] = circleCIWorkflow{}
		}, []string{`workflows: [nightly release], want [release]`}},
		{"M6 on-main-step-dropped", func(t *testing.T, c *circleCIConfig) {
			i := circleCIStepAt(t, c, onMain)
			c.Jobs["macos"] = append(c.Jobs["macos"][:i:i], c.Jobs["macos"][i+1:]...)
		}, []string{ancestorLine}},
		{"M7 set-line-dropped", func(t *testing.T, c *circleCIConfig) {
			s := circleCIStepOf(t, c, install)
			s.Command = strings.TrimPrefix(s.Command, circleCIStrict+"\n")
		}, []string{installLine}},
		{"M8 set-line-second", func(t *testing.T, c *circleCIConfig) {
			s := circleCIStepOf(t, c, onMain)
			l := strings.SplitN(s.Command, "\n", 3)
			l[0], l[1] = l[1], l[0]
			s.Command = strings.Join(l, "\n")
		}, []string{onMainLine}},
		{"M9 set-prefix-only", func(t *testing.T, c *circleCIConfig) {
			s := circleCIStepOf(t, c, onMain)
			s.Command = strings.Replace(s.Command, circleCIStrict+"\n", "set -eo pipefail\n", 1)
		}, []string{onMainLine}},
		{"M10 one-line-exempt", func(*testing.T, *circleCIConfig) {}, nil},
		{"M11 trailing-newline-only", func(t *testing.T, c *circleCIConfig) {
			circleCIStepOf(t, c, "ci.sh quickstart").Command += "\n"
		}, nil},
		// The next boundary of the same guard: one newline is trimmed, so two leave one.
		{"two trailing newlines", func(t *testing.T, c *circleCIConfig) {
			circleCIStepOf(t, c, "ci.sh quickstart").Command += "\n\n"
		}, []string{`macos step "ci.sh quickstart": a multi-line command must start with set -euo pipefail`}},
		{"M12 two-jobs", func(_ *testing.T, c *circleCIConfig) { c.Jobs["linux"] = nil }, []string{`jobs: [linux macos], want [macos]`}},
		// A weakened comparison would let each of these through: any non-empty filter, any one
		// workflow or entry, a job count alone, or the ancestry test without --is-ancestor.
		{"tags nearly right", func(_ *testing.T, c *circleCIConfig) {
			circleCIMacosFilter(c, func(j *circleCIWorkflowJob) { j.Filters.Tags.Only = `/^v[0-9]+$/` })
		}, []string{`macos filters.tags.only = "/^v[0-9]+$/", want "/^v[0-9]+\\.[0-9]+\\.[0-9]+$/"`}},
		{"branches-ignore narrowed", func(_ *testing.T, c *circleCIConfig) {
			circleCIMacosFilter(c, func(j *circleCIWorkflowJob) { j.Filters.Branches.Ignore = "/^release$/" })
		}, []string{`macos filters.branches.ignore = "/^release$/", want "/.*/"`}},
		{"release renamed", func(_ *testing.T, c *circleCIConfig) {
			c.Workflows["releases"] = c.Workflows["release"]
			delete(c.Workflows, "release")
		}, []string{`workflows: [releases], want [release]`}},
		{"release runs another job", func(_ *testing.T, c *circleCIConfig) {
			c.Workflows["release"].Jobs[0] = map[string]circleCIWorkflowJob{"linux": {}}
		}, []string{`release: 1 job entries, want 1 (macos)`}},
		{"macos job renamed", func(_ *testing.T, c *circleCIConfig) {
			c.Jobs["darwin"] = c.Jobs["macos"]
			delete(c.Jobs, "macos")
		}, []string{`jobs: [darwin], want [macos]`, ancestorLine}},
		{"ancestry test without --is-ancestor", func(t *testing.T, c *circleCIConfig) {
			s := circleCIStepOf(t, c, onMain)
			s.Command = strings.Replace(s.Command, "merge-base --is-ancestor", "merge-base", 1)
		}, []string{ancestorLine}},
		// The set line must be the whole first line, not the start of a longer one: `set -euo pipefail +e`
		// on one line switches -e off again, and only the newline after the set line tells the two
		// apart. A check that takes the set line as a bare prefix lets this one through.
		{"first line longer than the set line", func(t *testing.T, c *circleCIConfig) {
			s := circleCIStepOf(t, c, onMain)
			s.Command = strings.Replace(s.Command, circleCIStrict+"\n", circleCIStrict+" +e\n", 1)
		}, []string{onMainLine}},
	}
	for _, m := range mutants {
		t.Run(m.name, func(t *testing.T) {
			c := circleCIDecode(t, b)
			m.do(t, &c)
			if got := checkCircleCI(c); !slices.Equal(got, m.want) {
				t.Errorf("problems %q, want %q", got, m.want)
			}
		})
	}
}

// TestCircleCIParseRefuses gives circleCIParse the real config with one wrong key or step shape
// at a time: each must be refused, since a config CircleCI cannot run runs no macOS job at all,
// and so must an empty one. Every planted text still parses as YAML (the test checks), so what
// refuses it is the strictness, not the parser. The real file is the positive control.
func TestCircleCIParseRefuses(t *testing.T) {
	b, err := os.ReadFile(circleCIPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := circleCIParse(b); err != nil {
		t.Fatalf("positive control: the config itself does not parse: %v", err)
	}
	if _, err := circleCIParse(nil); err == nil {
		t.Error("an empty config parsed")
	}
	rows := []struct {
		// name is the subtest's name; old is replaced by new once in the real file.
		name string
		old  string
		new  string
	}{
		{"a key the file does not know", "version: 2.1\n", "version: 2.1\nunknown: 1\n"},
		{"a key a job does not know", "    resource_class: m4pro.medium\n", "    resource_class: m4pro.medium\n    unknown: 1\n"},
		{"a key the workflow's job does not know", "          filters:\n", "          unknown: 1\n          filters:\n"},
		{"a key a run step does not know", "          no_output_timeout: 30m\n", "          no_output_timeout: 30m\n          unknown: always\n"},
		{"a step that is another keyword", "      - checkout\n", "      - setup_remote_docker\n"},
		{"a step mapping with a second key", "      - run:\n          name: ci.sh quickstart\n          command: bash scripts/ci.sh quickstart\n", "      - run:\n          name: ci.sh quickstart\n          command: bash scripts/ci.sh quickstart\n        unknown: 1\n"},
		{"a step mapping that is not a run", "      - checkout\n", "      - persist_to_workspace: {}\n"},
		{"a run with no mapping", "      - checkout\n", "      - checkout\n      - run:\n"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if n := strings.Count(string(b), row.old); n != 1 {
				t.Fatalf("the config holds the text to replace %d times, want once", n)
			}
			planted := []byte(strings.Replace(string(b), row.old, row.new, 1))
			var doc yaml.Node
			if err := yaml.Unmarshal(planted, &doc); err != nil {
				t.Fatalf("the planted text is not YAML at all: %v", err)
			}
			_, perr := circleCIParse(planted)
			if perr == nil {
				t.Fatalf("parsed with %s", row.name)
			}
			t.Logf("refused: %v", perr)
		})
	}
}
