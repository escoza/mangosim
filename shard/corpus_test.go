package shard

// Corpus tests: the shard record readers against real recorded runs (testdata/corpus, see its README;
// recorded once, never in CI). Each run dir has a hand-written EXPECT; the README has one "### family/name"
// entry per run dir and nothing else does.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var corpusRoot = filepath.Join("..", "testdata", "corpus")

// corpusDirs returns the run dirs (family/name) that have an EXPECT.
func corpusDirs(t *testing.T) []string {
	t.Helper()
	exp, err := filepath.Glob(filepath.Join(corpusRoot, "*", "*", "EXPECT"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range exp {
		out = append(out, filepath.ToSlash(strings.TrimPrefix(filepath.Dir(e), corpusRoot+string(filepath.Separator))))
	}
	if len(out) < 10 {
		t.Fatalf("only %d corpus runs, want >= 10", len(out))
	}
	return out
}

func readExpect(t *testing.T, name string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(corpusRoot, filepath.FromSlash(name), "EXPECT"))
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, l := range strings.Split(string(raw), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		k, v, _ := strings.Cut(l, " ")
		if _, dup := m[k]; !dup {
			m[k] = v
		}
	}
	return m
}

func TestCorpusRecords(t *testing.T) {
	sawViol, sawClean, sawErr := 0, 0, 0
	for _, name := range corpusDirs(t) {
		sums, _ := filepath.Glob(filepath.Join(corpusRoot, filepath.FromSlash(name), "chunks", "0", "out", "raft", "*", "*", "summary.jsonl"))
		if len(sums) == 0 {
			continue // natsim run: a log line, no record (sweep12h_test.sh and sweep_preflight_test.sh read it)
		}
		t.Run(name, func(t *testing.T) {
			ex := readExpect(t, name)
			data, err := os.ReadFile(sums[0])
			if err != nil {
				t.Fatal(err)
			}
			recs, err := ReadSummary(data)
			if err != nil {
				t.Fatal(err)
			}
			seeds, forks := SeedRecords(recs)
			if len(recs) != 1 || len(seeds) != 1 || forks != 0 {
				t.Fatalf("records=%d seeds=%d forks=%d, want 1/1/0", len(recs), len(seeds), forks)
			}
			r := seeds[0]
			if want, _ := strconv.ParseUint(ex["seed"], 10, 64); r.Seed != want || want == 0 {
				t.Errorf("seed = %d, EXPECT %s", r.Seed, ex["seed"])
			}
			if len(r.Inconclusive) != 0 {
				t.Errorf("inconclusive=%v: the corpus has no such mangosim run", r.Inconclusive)
			}
			// The warning is asked of the counts the record gives: 1 errored seed if the record carries an error.
			errored := 0
			if r.Error != "" {
				errored = 1
			}
			w := ErroredWarning(errored, 0, len(seeds))
			if ex["verdict"] == "errored" {
				sawErr++
				if r.OK || r.Violations != 0 || !strings.HasPrefix(r.Error, "vacuous:") {
					t.Errorf("errored run: ok=%v violations=%d error=%q", r.OK, r.Violations, r.Error)
				}
				if w == "" || !strings.Contains(w, "1 of 1 seeds errored") {
					t.Errorf("ErroredWarning(%d, 0, %d) = %q, want the 1 of 1 warning", errored, len(seeds), w)
				}
				if r.Summary != "" || r.TraceSHA256 != "" {
					t.Errorf("errored run has a summary or trace hash: %+v", r)
				}
				if r.Target == "" || r.GuestSHA256 == "" {
					t.Errorf("errored run lacks target or guest hash: %+v", r)
				}
				return
			}
			if r.Error != "" {
				t.Errorf("error=%q: only a run with EXPECT verdict errored may carry one", r.Error)
			}
			if w != "" {
				t.Errorf("ErroredWarning(0, 0, 1) = %q, want none", w)
			}
			if x := ErroredWarning(1, 0, len(seeds)); x == "" {
				t.Error("ErroredWarning(1, 0, 1) is empty: a sweep of only errored seeds must warn")
			}
			switch ex["verdict"] {
			case "clean":
				sawClean++
				if !r.OK || r.Violations != 0 || r.Relax != "" {
					t.Errorf("clean run: ok=%v violations=%d relax=%q", r.OK, r.Violations, r.Relax)
				}
			case "violating":
				sawViol++
				want, _ := strconv.Atoi(ex["violations"])
				if r.OK || r.Violations != want || want == 0 {
					t.Errorf("violating run: ok=%v violations=%d, EXPECT %s", r.OK, r.Violations, ex["violations"])
				}
				if r.Relax == "" || r.DiskModel == "" {
					t.Errorf("violating run carries no relax/disk_model tag: relax=%q disk_model=%q", r.Relax, r.DiskModel)
				}
			default:
				t.Errorf("EXPECT verdict %q: want clean, violating or errored", ex["verdict"])
			}
			if r.TraceSHA256 == "" || r.Summary == "" || r.Target == "" || r.GuestSHA256 == "" {
				t.Errorf("record lacks trace hash, summary, target or guest hash: %+v", r)
			}
		})
	}
	if sawViol == 0 || sawClean == 0 || sawErr == 0 {
		t.Errorf("corpus has %d clean, %d violating and %d errored mangosim runs, want all three", sawClean, sawViol, sawErr)
	}
}

func TestCorpusReadmeListsEveryRun(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(corpusRoot, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	readme := string(raw)
	have := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^### (\S+)\s*$`).FindAllStringSubmatch(readme, -1) {
		if have[m[1]] {
			t.Errorf("README lists %s twice", m[1])
		}
		have[m[1]] = true
	}
	dirs := map[string]bool{}
	for _, d := range corpusDirs(t) {
		dirs[d] = true
		if !have[d] {
			t.Errorf("run dir %s has no README entry", d)
		}
	}
	for n := range have {
		if !dirs[n] {
			t.Errorf("README entry %s has no run dir with an EXPECT", n)
		}
	}
	// Every entry names the origin/main sha it was recorded on, and every mangosim run its guest hash.
	for _, d := range corpusDirs(t) {
		_, sec, _ := strings.Cut(readme, "### "+d+"\n")
		sec, _, _ = strings.Cut(sec, "\n### ")
		if !regexp.MustCompile(`origin/main [0-9a-f]{7,40}`).MatchString(sec) {
			t.Errorf("%s: README entry has no 'origin/main <sha>'", d)
		}
		shs, _ := filepath.Glob(filepath.Join(corpusRoot, filepath.FromSlash(d), "chunks", "0", "out", "raft", "*", "*", "shard.json"))
		for _, p := range shs {
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			var sh struct {
				GuestSHA256 string `json:"guest_sha256"`
			}
			if err := json.Unmarshal(data, &sh); err != nil || sh.GuestSHA256 == "" {
				t.Fatalf("%s: no guest_sha256 (%v)", p, err)
			}
			if !strings.Contains(sec, sh.GuestSHA256) {
				t.Errorf("%s: README entry lacks the guest hash %s", d, sh.GuestSHA256)
			}
		}
	}
}

// trim.py rewrites a run's config and chunks and nothing else: the hand-written EXPECT must survive a trim, and
// stale chunk files must not. A raw dir without an rc file must stop the trim (fail closed).
func TestCorpusTrimKeepsExpect(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	src, err := os.ReadFile(filepath.Join(corpusRoot, "trim.py"))
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, "trim.py"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(tmp, "fam", "name")
	if err := os.MkdirAll(filepath.Join(run, "chunks", "0"), 0o755); err != nil {
		t.Fatal(err)
	}
	const expect = "# hand-written\nverdict clean\nseed 3\n"
	for p, c := range map[string]string{
		"EXPECT":         expect,
		"chunks/0/stale": "left by an earlier trim\n",
		"config":         "KIND=old\n",
		"chunks/0/DONE":  "rc=9 wall=9s seeds=9:9\n",
	} {
		if err := os.WriteFile(filepath.Join(run, filepath.FromSlash(p)), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw := filepath.Join(tmp, "raw")
	if err := os.MkdirAll(raw, 0o755); err != nil {
		t.Fatal(err)
	}
	trim := func() ([]byte, error) {
		return exec.Command(py, "-I", filepath.Join(tmp, "trim.py"), raw, "natsim", "fam", "name", "3").CombinedOutput()
	}
	if out, err := trim(); err == nil {
		t.Fatalf("trim without raw/rc succeeded: %s", out)
	}
	if err := os.WriteFile(filepath.Join(raw, "rc"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	log := "seed=2 ok attempts=1\nseed=3 ok attempts=5\nTOTAL seeds=1:3 ok=2\n"
	if err := os.WriteFile(filepath.Join(raw, "log"), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	// a natsim raw dir without the driver's records (summary.jsonl, refactor step 15 PR-3) stops the trim too
	if out, err := trim(); err == nil {
		t.Fatalf("trim without raw/summary.jsonl succeeded: %s", out)
	}
	const rec3 = `{"seed":3,"target":"nats","ok":true,"client_ops":5}` + "\n"
	if err := os.WriteFile(filepath.Join(raw, "summary.jsonl"), []byte(`{"seed":2,"target":"nats","ok":true,"client_ops":1}`+"\n"+rec3), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // twice: a second trim over a trimmed dir
		if out, err := trim(); err != nil {
			t.Fatalf("trim %d: %v\n%s", i, err, out)
		}
		got, err := os.ReadFile(filepath.Join(run, "EXPECT"))
		if err != nil || string(got) != expect {
			t.Fatalf("trim %d changed EXPECT: %q, %v", i, got, err)
		}
		if _, err := os.Stat(filepath.Join(run, "chunks", "0", "stale")); err == nil {
			t.Errorf("trim %d kept a stale chunk file", i)
		}
		done, _ := os.ReadFile(filepath.Join(run, "chunks", "0", "DONE"))
		if string(done) != "rc=0 wall=0s seeds=3:3\n" {
			t.Errorf("trim %d: DONE = %q", i, done)
		}
		if recs, _ := os.ReadFile(filepath.Join(run, "chunks", "0", "out", "summary.jsonl")); string(recs) != rec3 {
			t.Errorf("trim %d: out/summary.jsonl = %q, want seed 3's record", i, recs)
		}
		cfg, _ := os.ReadFile(filepath.Join(run, "config"))
		if string(cfg) != "KIND=natsim\nCHUNK=1\n" {
			t.Errorf("trim %d: config = %q", i, cfg)
		}
	}
}
