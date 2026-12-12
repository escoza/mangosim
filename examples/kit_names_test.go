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

// nameHits returns the 1-based line numbers of text that contain any name,
// case-insensitive and as a substring (the meaning of grep -i). The last line
// counts even without a trailing newline.
func nameHits(names []string, text string) []int {
	var hits []int
	for i, line := range strings.Split(text, "\n") {
		low := strings.ToLower(line)
		for _, name := range names {
			if name != "" && strings.Contains(low, strings.ToLower(name)) {
				hits = append(hits, i+1)
				break
			}
		}
	}
	return hits
}

// hitName returns the first name that appears in line, for the failure text.
func hitName(names []string, line string) string {
	low := strings.ToLower(line)
	for _, name := range names {
		if name != "" && strings.Contains(low, strings.ToLower(name)) {
			return name
		}
	}
	return ""
}

// kitFile reports whether the file name under root belongs to the kit: the
// non-test .go files of crashtest, everything under initdata, and every .go
// file of the three crash examples.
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
			lines := strings.Split(string(data), "\n")
			for _, n := range nameHits(names, string(data)) {
				hits = append(hits, fmt.Sprintf("%s:%d: %s", path, n, hitName(names, lines[n-1])))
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
// per real root under a temp directory, plants a different README project name
// in a scanned file of each (an import path, upper case, a name in the middle
// of a line, the last name, and a name with a dash), adds files the kit
// excludes, and checks that checkKitNames reports exactly one hit per root
// with the right file and name.
func TestKitNamesFixture(t *testing.T) {
	readme, err := os.ReadFile("../README.md")
	if err != nil {
		t.Fatalf("read README: %v", err)
	}
	clean := map[string]string{
		"mangosim/crashtest/main.go":     "package main\n",
		"cmd/mangosim/initdata/crash.md": "clean\n",
		"examples/crashkv/store.go":      "package crashkv\n",
		"examples/crashlog/store.go":     "package crashlog\n",
		"examples/crashqueue/store.go":   "package crashqueue\n",
	}
	t.Run("clean", func(t *testing.T) {
		if err := checkKitNames(buildKitTree(t, string(readme), clean)); err != nil {
			t.Fatalf("checkKitNames on a clean tree: %v", err)
		}
	})
	t.Run("one per root", func(t *testing.T) {
		files := map[string]string{
			"mangosim/crashtest/main.go":      "package main\n\nimport _ \"github.com/dgraph-io/badger/v4\"\n",
			"mangosim/crashtest/main_test.go": "package main\n\n// nutsdb is not scanned\n",
			"mangosim/crashtest/notes.txt":    "nsq is not scanned\n",
			"cmd/mangosim/initdata/crash.md":  "Use BBOLT here.\n",
			"examples/crashkv/store_test.go":  "package crashkv\n\n// a pebble-shaped layout\n",
			"examples/crashkv/notes.md":       "nutsdb is not scanned\n",
			"examples/crashlog/store.go":      "package crashlog\n\n// rosedb layout\n",
			"examples/crashqueue/store.go":    "package crashqueue\n\n// go-sqlite3 layout\n",
		}
		root := buildKitTree(t, string(readme), files)
		want := strings.Join([]string{
			fmt.Sprintf("%s:3: badger", filepath.Join(root, "mangosim/crashtest/main.go")),
			fmt.Sprintf("%s:1: bbolt", filepath.Join(root, "cmd/mangosim/initdata/crash.md")),
			fmt.Sprintf("%s:3: pebble", filepath.Join(root, "examples/crashkv/store_test.go")),
			fmt.Sprintf("%s:3: rosedb", filepath.Join(root, "examples/crashlog/store.go")),
			fmt.Sprintf("%s:3: go-sqlite3", filepath.Join(root, "examples/crashqueue/store.go")),
		}, "\n")
		wantErr := "crash kit files name a project from the README's bug list:\n" + want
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
		want       []int
	}{
		{"empty", "", []string{"badger"}, nil},
		{"whole word", "x\nbadger\ny\n", []string{"badger"}, []int{2}},
		{"longer word", "x\nnotbadgerx\ny\n", []string{"badger"}, []int{2}},
		{"upper case", "x\nBADGER\ny\n", []string{"badger"}, []int{2}},
		{"last line no newline", "x\nbadger", []string{"badger"}, []int{2}},
		{"no hit", "x\ny\n", []string{"badger"}, nil},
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
	t.Run("roots", func(t *testing.T) {
		roots := []string{"mangosim/crashtest", "cmd/mangosim/initdata", "examples/crashkv", "examples/crashlog", "examples/crashqueue"}
		if !slices.Equal(kitRoots, roots) {
			t.Fatalf("kitRoots = %v, want %v", kitRoots, roots)
		}
	})
}
