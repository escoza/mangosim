//go:build !wasip1

package examples_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// kitRoots are the crash kit's file groups, relative to gosim2/. The kit must
// stay generic: a third-party store's name in one of its files would tie the
// recipe to one project and let the second blind trial's workspace check find
// it. This is the crash kit's name guard.
var kitRoots = []string{
	"mangosim/crashtest",
	"cmd/mangosim/initdata",
	"examples/crashkv",
	"examples/crashlog",
	"examples/crashqueue",
	"examples/crashstore",
}

// uncoveredExamples returns, sorted, each dir whose name starts with "crash"
// and for which "examples/"+dir is not in roots: a crash example directory the
// kit's name guard would never scan. A dir that does not start with "crash"
// never comes back.
func uncoveredExamples(dirs, roots []string) []string {
	var missing []string
	for _, dir := range dirs {
		if strings.HasPrefix(dir, "crash") && !slices.Contains(roots, "examples/"+dir) {
			missing = append(missing, dir)
		}
	}
	slices.Sort(missing)
	return missing
}

var projectsRe = regexp.MustCompile(`(\d+) Go projects\b`)

// readmeProjects reads M and the project names out of the README line that
// reports the bugs mangosim found ("it has found 13 bugs in 8 Go projects so
// far, each linked to ..."). It returns the lower-case names that stand
// directly before " ([", deduplicated in order of first appearance, and fails
// unless the line is unique, M is at least 1, and there are exactly M distinct
// names.
func readmeProjects(readme string) ([]string, error) {
	var line string
	found := 0
	for _, l := range strings.Split(readme, "\n") {
		if strings.Contains(l, "bugs in") && strings.Contains(l, "Go projects") {
			line = l
			found++
		}
	}
	if found != 1 {
		return nil, fmt.Errorf("%d README lines contain both \"bugs in\" and \"Go projects\", want 1", found)
	}
	m := projectsRe.FindStringSubmatch(line)
	if m == nil {
		return nil, fmt.Errorf("no \"<M> Go projects\" in line %q", line)
	}
	want, err := strconv.Atoi(m[1])
	if err != nil {
		return nil, fmt.Errorf("parse project count in %q: %w", line, err)
	}
	if want < 1 {
		return nil, fmt.Errorf("README line names %d Go projects, want at least 1: %q", want, line)
	}
	var names []string
	seen := map[string]bool{}
	for i := 0; i < len(line); {
		j := strings.Index(line[i:], " ([")
		if j < 0 {
			break
		}
		j += i
		k := j
		for k > 0 && nameByte(line[k-1]) {
			k--
		}
		if k < j {
			name := strings.ToLower(line[k:j])
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
		i = j + len(" ([")
	}
	if len(names) != want {
		return nil, fmt.Errorf("%d distinct names stand before \" ([\" in line %q, want %d", len(names), line, want)
	}
	return names, nil
}

// nameByte reports whether b may appear in a project name.
func nameByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' ||
		b >= '0' && b <= '9' || b == '/' || b == '-' || b == '_' || b == '.'
}

// nameHit is one line of text that names a project.
type nameHit struct {
	line int    // 1-based number of the line that names a project; 0 never appears
	name string // first name in names order the line contains, as names holds it
}

// nameHits returns one nameHit per line of text that contains any name,
// case-insensitive and as a substring (the meaning of grep -i), in line order.
// The last line counts even without a trailing newline.
func nameHits(names []string, text string) []nameHit {
	var hits []nameHit
	for i, line := range strings.Split(text, "\n") {
		low := strings.ToLower(line)
		for _, name := range names {
			if name != "" && strings.Contains(low, strings.ToLower(name)) {
				hits = append(hits, nameHit{line: i + 1, name: name})
				break
			}
		}
	}
	return hits
}

// kitFile reports whether the file name under root belongs to the kit: the
// non-test .go files of crashtest, everything under initdata, and every .go
// file of the four crash examples.
func kitFile(root, name string) bool {
	switch root {
	case "mangosim/crashtest":
		return strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go")
	case "cmd/mangosim/initdata":
		return true
	}
	return strings.HasSuffix(name, ".go")
}

// kitHits walks the kit files under root and returns one "path:line: name"
// string per line that names a project. It fails when a kit directory is
// missing or holds no file the kit owns, so a walk that scans nothing cannot
// pass.
func kitHits(root string, names []string) ([]string, error) {
	var hits []string
	for _, rel := range kitRoots {
		dir := filepath.Join(root, rel)
		scanned := false
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !kitFile(rel, d.Name()) {
				return nil
			}
			scanned = true
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, h := range nameHits(names, string(data)) {
				hits = append(hits, fmt.Sprintf("%s:%d: %s", path, h.line, h.name))
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if !scanned {
			return nil, fmt.Errorf("%s: no kit file", dir)
		}
	}
	return hits, nil
}

// hitsError returns the guard's verdict for the collected hit lines.
func hitsError(hits []string) error {
	if len(hits) > 0 {
		return fmt.Errorf("crash kit files name a project from the README's bug list:\n%s", strings.Join(hits, "\n"))
	}
	return nil
}

// checkKitNames reads root/README.md, walks the kit roots under root, and
// returns the guard's verdict: an error naming every line that names a README
// project. The real test and the fixture both go through here.
func checkKitNames(root string) error {
	data, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		return fmt.Errorf("read README: %w", err)
	}
	names, err := readmeProjects(string(data))
	if err != nil {
		return err
	}
	hits, err := kitHits(root, names)
	if err != nil {
		return err
	}
	return hitsError(hits)
}

// TestKitNamesNoStore fails when any file of the crash kit names one of the
// projects in the README's bug list.
func TestKitNamesNoStore(t *testing.T) {
	if err := checkKitNames(".."); err != nil {
		t.Fatal(err)
	}
}

// buildKitTree writes readme to root/README.md, creates every kit root under
// root, and writes files (paths relative to root). It returns root.
func buildKitTree(t *testing.T, readme string, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte(readme), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, rel := range kitRoots {
		if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, body := range files {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestKitNamesFixture is the guard's positive control. It builds one kit root
// per real root under a temp directory, plants a README project name in a
// scanned file of every root in kitRoots (covering an import path, upper case,
// a name in the middle of a line, the last name, a name with a dash, and a
// default plant for any further root), adds files the kit excludes, and checks
// that checkKitNames reports one hit per root with the right file and name.
func TestKitNamesFixture(t *testing.T) {
	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatalf("read README: %v", err)
	}
	names, err := readmeProjects(string(readme))
	if err != nil {
		t.Fatalf("readmeProjects: %v", err)
	}
	clean := map[string]string{}
	for _, rel := range kitRoots {
		switch rel {
		case "mangosim/crashtest":
			clean[rel+"/main.go"] = "package main\n"
		case "cmd/mangosim/initdata":
			clean[rel+"/crash.md"] = "clean\n"
		default:
			clean[rel+"/store.go"] = "package " + filepath.Base(rel) + "\n"
		}
	}
	t.Run("clean", func(t *testing.T) {
		if err := checkKitNames(buildKitTree(t, string(readme), clean)); err != nil {
			t.Fatalf("checkKitNames on a clean tree: %v", err)
		}
	})
	t.Run("one per root", func(t *testing.T) {
		type rootPlant struct {
			file string // scanned filename under the kit root
			body string // file contents holding name at line
			line int    // 1-based line number of the planted hit
			name string // README project name expected at line
		}
		special := map[string]rootPlant{
			"mangosim/crashtest":    {"main.go", "package main\n\nimport _ \"github.com/dgraph-io/badger/v4\"\n", 3, "badger"},
			"cmd/mangosim/initdata": {"crash.md", "Use BBOLT here.\n", 1, "bbolt"},
			"examples/crashkv":      {"store_test.go", "package crashkv\n\n// a pebble-shaped layout\n", 3, "pebble"},
			"examples/crashlog":     {"store.go", "package crashlog\n\n// rosedb layout\n", 3, "rosedb"},
			"examples/crashqueue":   {"store.go", "package crashqueue\n\n// go-sqlite3 layout\n", 3, "go-sqlite3"},
		}
		// The loops below walk kitRoots, so a dropped root is simply never
		// planted and the fixture still passes. special pins every root with
		// a hand-written plant; require each in kitRoots so dropping one, or
		// widening it to a parent that kitFile scans differently, fails here
		// instead of leaving that directory unscanned.
		var missing []string
		for rel := range special {
			if !slices.Contains(kitRoots, rel) {
				missing = append(missing, rel)
			}
		}
		slices.Sort(missing)
		if len(missing) > 0 {
			t.Fatalf("special roots missing from kitRoots: %v", missing)
		}
		files := map[string]string{
			"mangosim/crashtest/main_test.go": "package main\n\n// nutsdb is not scanned\n",
			"mangosim/crashtest/notes.txt":    "nsq is not scanned\n",
			"examples/crashkv/notes.md":       "nutsdb is not scanned\n",
		}
		plants := make([]rootPlant, len(kitRoots))
		for i, rel := range kitRoots {
			p, ok := special[rel]
			if !ok {
				name := names[i%len(names)]
				p = rootPlant{"store.go", fmt.Sprintf("package %s\n\n// %s layout\n", filepath.Base(rel), name), 3, name}
			}
			plants[i] = p
			files[rel+"/"+p.file] = p.body
		}
		root := buildKitTree(t, string(readme), files)
		wantLines := make([]string, len(kitRoots))
		for i, rel := range kitRoots {
			p := plants[i]
			wantLines[i] = fmt.Sprintf("%s:%d: %s", filepath.Join(root, rel, p.file), p.line, p.name)
		}
		wantErr := "crash kit files name a project from the README's bug list:\n" + strings.Join(wantLines, "\n")
		err := checkKitNames(root)
		if err == nil || err.Error() != wantErr {
			t.Fatalf("checkKitNames = %v, want %q", err, wantErr)
		}
	})
	t.Run("one hit", func(t *testing.T) {
		files := map[string]string{}
		for path, body := range clean {
			files[path] = body
		}
		files["examples/crashkv/store.go"] = "package crashkv\n\n// a rosedb layout\n"
		root := buildKitTree(t, string(readme), files)
		want := "crash kit files name a project from the README's bug list:\n" +
			fmt.Sprintf("%s:3: rosedb", filepath.Join(root, "examples/crashkv/store.go"))
		err := checkKitNames(root)
		if err == nil || err.Error() != want {
			t.Fatalf("checkKitNames = %v, want %q", err, want)
		}
	})
	t.Run("empty project list", func(t *testing.T) {
		root := buildKitTree(t, "0 bugs in 0 Go projects\n", clean)
		err := checkKitNames(root)
		if err == nil || !strings.Contains(err.Error(), "want at least 1") {
			t.Fatalf("checkKitNames with an empty project list = %v, want a count error", err)
		}
	})
}

func TestKitNamesHelpers(t *testing.T) {
	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatalf("read README: %v", err)
	}
	want := []string{"badger", "bbolt", "go-sqlite3", "hashicorp/raft", "nsq", "nutsdb", "pebble", "rosedb"}
	t.Run("readme", func(t *testing.T) {
		got, err := readmeProjects(string(readme))
		if err != nil {
			t.Fatalf("readmeProjects: %v", err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("readmeProjects = %v, want %v", got, want)
		}
	})
	for _, tc := range []struct {
		name, text string
	}{
		{"no line", "no bug list here\n"},
		{"two lines", "1 bugs in 1 Go projects: x ([1](u))\n2 bugs in 2 Go projects: y ([2](u)), z ([3](u))\n"},
		{"count disagrees", "1 bugs in 2 Go projects: x ([1](u))\n"},
		{"count not a number", "1 bugs in many Go projects: x ([1](u))\n"},
		{"zero projects", "0 bugs in 0 Go projects\n"},
		{"project word look-alike", "1 bugs in 1 Go projectsx: x ([1](u))\n"},
		{"name look-alike", "1 bugs in 1 Go projects: badger([1](u))\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := readmeProjects(tc.text); err == nil {
				t.Fatalf("readmeProjects(%q) = nil error, want error", tc.text)
			}
		})
	}
	for _, tc := range []struct {
		name, text string
		names      []string
		want       []nameHit
	}{
		{"empty", "", []string{"badger"}, nil},
		{"whole word", "x\nbadger\ny\n", []string{"badger"}, []nameHit{{line: 2, name: "badger"}}},
		{"longer word", "x\nnotbadgerx\ny\n", []string{"badger"}, []nameHit{{line: 2, name: "badger"}}},
		{"upper case", "x\nBADGER\ny\n", []string{"badger"}, []nameHit{{line: 2, name: "badger"}}},
		{"last line no newline", "x\nbadger", []string{"badger"}, []nameHit{{line: 2, name: "badger"}}},
		{"no hit", "x\ny\n", []string{"badger"}, nil},
		{"two names on one line", "x\nbadger and rosedb\ny\n", []string{"rosedb", "badger"}, []nameHit{{line: 2, name: "rosedb"}}},
		{"empty name never matches", "x\nbadger\ny\n", []string{"", "badger"}, []nameHit{{line: 2, name: "badger"}}},
		{"two hit lines, line order", "badger\ny\nrosedb\n", []string{"badger", "rosedb"},
			[]nameHit{{line: 1, name: "badger"}, {line: 3, name: "rosedb"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := nameHits(tc.names, tc.text); !slices.Equal(got, tc.want) {
				t.Fatalf("nameHits(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
	t.Run("empty root", func(t *testing.T) {
		root := t.TempDir()
		for _, rel := range kitRoots {
			if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := kitHits(root, want); err == nil {
			t.Fatal("kitHits on empty kit directories = nil error, want error")
		}
	})
}

// TestKitRootsCoverExamples pins uncoveredExamples with rows, then checks the
// real examples directory: a crash* directory under . missing from kitRoots
// fails (the name guard would never scan it), so does no crash directory at
// all, and so does a kitRoots entry that is not a directory under ...
func TestKitRootsCoverExamples(t *testing.T) {
	seen := make(map[string]bool, len(kitRoots))
	for _, rel := range kitRoots {
		if seen[rel] {
			t.Fatalf("kitRoots lists %q twice", rel)
		}
		seen[rel] = true
	}
	for _, tc := range []struct {
		name  string
		dirs  []string
		roots []string
		want  []string
	}{
		{"missing returned", []string{"store", "crashnew"}, []string{"examples/crashkv"}, []string{"crashnew"}},
		{"all present", []string{"crashkv", "crashlog"}, []string{"examples/crashkv", "examples/crashlog"}, nil},
		{"not a crash dir, look-alike prefix", []string{"store", "Crashkv", "crasgkv", ""}, []string{"examples/crashkv"}, nil},
		{"two missing sorted", []string{"crashb", "crasha"}, []string{"examples/crashkv"}, []string{"crasha", "crashb"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := uncoveredExamples(tc.dirs, tc.roots); !slices.Equal(got, tc.want) {
				t.Fatalf("uncoveredExamples(%v, %v) = %v, want %v", tc.dirs, tc.roots, got, tc.want)
			}
		})
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	if missing := uncoveredExamples(dirs, kitRoots); len(missing) > 0 {
		t.Fatalf("crash example directories missing from kitRoots: %v", missing)
	}
	if crash := uncoveredExamples(dirs, nil); len(crash) == 0 {
		t.Fatalf("no directory under . starts with crash: a scan of nothing must not pass; dirs = %v", dirs)
	}
	for _, root := range kitRoots {
		if st, err := os.Stat(filepath.Join("..", root)); err != nil || !st.IsDir() {
			t.Fatalf("kitRoots entry %q is not a directory under ..: %v", root, err)
		}
	}
}
