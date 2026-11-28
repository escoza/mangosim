package codecheck

// Spec checks (Code of Code D1, D4, B3, A3), for the spec pilot only.
//
// Andrey's ruling T3 (review 235): specs are an experiment on at most three
// components, and no test enforces a spec outside the pilot. So there is no
// tree-wide TestSpecPresent; the pilot's spec files are listed in
// spec_pilot.txt, and every check here reads only those files.
//
//   - TestSpecPresent: each pilot file exists, sits next to non-test Go, and
//     has the six D1 sections (Purpose, Interface, Invariants, Determinism and
//     trace obligations, Non-goals, Covers).
//   - TestSpecCovers: every backticked entry under "## Covers" exists in the
//     package's non-test files (parse-only). A bare name is a top-level
//     declaration, a method, or else a string literal (a registry entry name
//     such as "fencing"); "T.M" is a method or field of top-level type T;
//     anything else ("at-most-once") is a string literal. Then, for each package whose package spec (SPEC.md) is in the
//     pilot, every exported top-level identifier must be a Covers entry of a
//     pilot spec there (B3), ratcheted by spec_covers_baseline.txt
//     ("dir:Name" per line; shrinks only). host is in the pilot through
//     SPEC-sched.md, a sub-component spec, so its exported surface is not
//     checked until host/SPEC.md (the index) joins the pilot.
//   - TestSpecRegistries: every Covers entry naming a registry table (ending in
//     Kinds, Rules, Sets, Modules, or commands) is referenced by a _test.go
//     file in the package, a cheap proxy for A3's table test.
//
// To regenerate spec_covers_baseline.txt (only to record a deliberate change):
//
//	go test ./internal/codecheck -run TestSpecCovers -update

import (
	"go/ast"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	specPilotFile    = "spec_pilot.txt"
	coversBaseline   = "spec_covers_baseline.txt"
	specCoversHeader = "## Covers"
)

// d1Sections are the headings D1 requires, in order.
var d1Sections = []string{"Purpose", "Interface", "Invariants", "Determinism and trace obligations", "Non-goals", "Covers"}

// registrySuffixes mark a Covers entry as a registry table (D4).
var registrySuffixes = []string{"Kinds", "Rules", "Sets", "Modules", "commands"}

var (
	backtickRE = regexp.MustCompile("`([^`]+)`")
	identRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	memberRE   = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\.([A-Za-z_][A-Za-z0-9_]*)$`)
)

// specSections returns the "## " headings of a spec, in order.
func specSections(md string) []string {
	var out []string
	for _, l := range strings.Split(md, "\n") {
		if h, ok := strings.CutPrefix(l, "## "); ok {
			out = append(out, strings.TrimSpace(h))
		}
	}
	return out
}

// coversEntries returns the backticked entries of the "## Covers" section, in
// order, without duplicates.
func coversEntries(md string) []string {
	var out []string
	seen := map[string]bool{}
	in := false
	for _, l := range strings.Split(md, "\n") {
		if strings.HasPrefix(l, "## ") {
			in = strings.TrimSpace(l) == specCoversHeader
			continue
		}
		if !in {
			continue
		}
		for _, m := range backtickRE.FindAllStringSubmatch(l, -1) {
			if e := m[1]; !seen[e] {
				seen[e] = true
				out = append(out, e)
			}
		}
	}
	return out
}

// pkgDecls is what a package's non-test files declare.
type pkgDecls struct {
	top     map[string]bool            // top-level funcs, types, vars and consts
	methods map[string]map[string]bool // type name to its method names
	fields  map[string]map[string]bool // struct type name to its field names (embedded fields by type name)
	any     map[string]bool            // every method name, of any type
	strs    map[string]bool            // every string literal value
}

// declsOf collects p's declarations from its non-test files.
func declsOf(p *pkgInfo) pkgDecls {
	d := pkgDecls{top: map[string]bool{}, methods: map[string]map[string]bool{}, fields: map[string]map[string]bool{}, any: map[string]bool{}, strs: map[string]bool{}}
	add := func(m map[string]map[string]bool, k, v string) {
		if m[k] == nil {
			m[k] = map[string]bool{}
		}
		m[k][v] = true
	}
	for _, f := range p.Files {
		for _, decl := range f.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if r := recvName(decl); r != "" {
					add(d.methods, r, decl.Name.Name)
					d.any[decl.Name.Name] = true
				} else {
					d.top[decl.Name.Name] = true
				}
			case *ast.GenDecl:
				for _, s := range decl.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						d.top[s.Name.Name] = true
						if st, ok := s.Type.(*ast.StructType); ok {
							for _, fl := range st.Fields.List {
								for _, id := range fl.Names {
									add(d.fields, s.Name.Name, id.Name)
								}
								if len(fl.Names) == 0 {
									add(d.fields, s.Name.Name, typeName(fl.Type))
								}
							}
						}
					case *ast.ValueSpec:
						for _, id := range s.Names {
							d.top[id.Name] = true
						}
					}
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if bl, ok := n.(*ast.BasicLit); ok && bl.Kind == token.STRING {
				if v, err := strconv.Unquote(bl.Value); err == nil {
					d.strs[v] = true
				}
			}
			return true
		})
	}
	return d
}

// checkCovers returns one message per Covers entry of spec (a file name in p)
// that p does not declare.
func checkCovers(p *pkgInfo, spec string, entries []string) []string {
	d := declsOf(p)
	where := path.Join(p.Dir, spec)
	var msgs []string
	for _, e := range entries {
		switch m := memberRE.FindStringSubmatch(e); {
		case identRE.MatchString(e):
			if !d.top[e] && !d.any[e] && !d.strs[e] {
				msgs = append(msgs, where+": Covers names `"+e+"`, which package "+p.Dir+" neither declares nor has as a string literal (renamed or removed?): fix the spec or the code")
			}
		case m != nil:
			if !d.top[m[1]] {
				msgs = append(msgs, where+": Covers names `"+e+"`, but "+p.Dir+" declares no top-level `"+m[1]+"`: fix the spec or the code")
			} else if !d.methods[m[1]][m[2]] && !d.fields[m[1]][m[2]] {
				msgs = append(msgs, where+": Covers names `"+e+"`, but `"+m[1]+"` has no method or field `"+m[2]+"`: fix the spec or the code")
			}
		default:
			if !d.strs[e] {
				msgs = append(msgs, where+": Covers names `"+e+"`, which is no string literal in "+p.Dir+" (a registry entry renamed?): fix the spec or the code")
			}
		}
	}
	return msgs
}

// uncovered returns "dir:Name" for every exported top-level identifier of p
// that is not one of the entries, sorted.
func uncovered(p *pkgInfo, entries []string) []string {
	in := map[string]bool{}
	for _, e := range entries {
		in[e] = true
	}
	var out []string
	for name := range declsOf(p).top {
		if ast.IsExported(name) && !in[name] {
			out = append(out, p.Dir+":"+name)
		}
	}
	sort.Strings(out)
	return out
}

// checkRegistries returns one message per registry entry in entries that no
// _test.go file of p references.
func checkRegistries(p *pkgInfo, spec string, entries []string) []string {
	used := map[string]bool{}
	for _, f := range p.Tests {
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				used[id.Name] = true
			}
			return true
		})
	}
	var msgs []string
	for _, e := range entries {
		if !identRE.MatchString(e) {
			continue
		}
		for _, suf := range registrySuffixes {
			if strings.HasSuffix(e, suf) && !used[e] {
				msgs = append(msgs, path.Join(p.Dir, spec)+": registry `"+e+"` has no table test: no _test.go in "+p.Dir+" references it (Code of Code A3)")
				break
			}
		}
	}
	return msgs
}

// pilotSpecs returns the pilot's spec paths (slash, relative to mangosim/).
func pilotSpecs(t *testing.T) []string {
	specs := readBaseline(t, specPilotFile)
	if len(specs) == 0 {
		t.Fatalf("%s lists no spec files", specPilotFile)
	}
	return specs
}

// pilotSpec is one pilot spec file that exists.
type pilotSpec struct {
	pkg     *pkgInfo // the package the spec sits in
	spec    string   // file name, e.g. "SPEC-sched.md"
	entries []string // its Covers entries
}

// pilotEntries returns, for each pilot spec that exists, its package and its
// Covers entries. Missing files are TestSpecPresent's to report.
func pilotEntries(t *testing.T, tr tree) []pilotSpec {
	var out []pilotSpec
	for _, sp := range pilotSpecs(t) {
		dir, file := path.Split(sp)
		dir = strings.TrimSuffix(dir, "/")
		if dir == "" {
			dir = "."
		}
		p := tr[dir]
		if p == nil {
			continue
		}
		md, ok := p.Specs[file]
		if !ok {
			continue
		}
		out = append(out, pilotSpec{p, file, coversEntries(md)})
	}
	return out
}

// TestSpecPresent checks that each pilot spec exists next to non-test Go and
// has the D1 sections in order.
func TestSpecPresent(t *testing.T) {
	tr := loadTree(t, filepath.Join("..", ".."))
	for _, sp := range pilotSpecs(t) {
		dir, file := path.Split(sp)
		dir = strings.TrimSuffix(dir, "/")
		if dir == "" {
			dir = "."
		}
		p := tr[dir]
		if p == nil || len(p.Files) == 0 {
			t.Errorf("%s lists %s, but %s holds no non-test Go: fix %s", specPilotFile, sp, dir, specPilotFile)
			continue
		}
		md, ok := p.Specs[file]
		if !ok {
			t.Errorf("pilot spec %s is missing (listed in %s): restore it, or remove it from the pilot", sp, specPilotFile)
			continue
		}
		heads := specSections(md)
		i := 0
		for _, h := range heads {
			if i < len(d1Sections) && h == d1Sections[i] {
				i++
			}
		}
		if i < len(d1Sections) {
			t.Errorf("%s: missing or out-of-order D1 section %q (want, in order: %q; have %q)", sp, "## "+d1Sections[i], d1Sections, heads)
		}
	}
}

// TestSpecCovers checks the pilot specs' Covers entries against the code, and
// the exported surface of fully piloted packages against the baseline.
func TestSpecCovers(t *testing.T) {
	tr := loadTree(t, filepath.Join("..", ".."))
	byDir := map[string][]string{} // dir to the Covers entries of its pilot specs
	whole := map[string]bool{}     // dirs whose package spec SPEC.md is in the pilot
	var dirs []string
	for _, pe := range pilotEntries(t, tr) {
		for _, m := range checkCovers(pe.pkg, pe.spec, pe.entries) {
			t.Error(m)
		}
		if _, ok := byDir[pe.pkg.Dir]; !ok {
			dirs = append(dirs, pe.pkg.Dir)
		}
		byDir[pe.pkg.Dir] = append(byDir[pe.pkg.Dir], pe.entries...)
		if pe.spec == "SPEC.md" {
			whole[pe.pkg.Dir] = true
		}
	}
	var found []finding
	for _, dir := range dirs {
		if whole[dir] {
			for _, k := range uncovered(tr[dir], byDir[dir]) {
				found = append(found, finding{Key: k})
			}
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Key < found[j].Key })
	if *update {
		var sb strings.Builder
		sb.WriteString("# Exported identifiers in no pilot spec's ## Covers (Code of Code B3); see specs_test.go.\n")
		sb.WriteString("# One dir:Name per line, sorted. Only shrinks.\n")
		for _, f := range found {
			sb.WriteString(f.Key + "\n")
		}
		if err := os.WriteFile(coversBaseline, []byte(sb.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d entries to %s", len(found), coversBaseline)
		return
	}
	newF, stale := diffBaseline(found, readBaseline(t, coversBaseline))
	for _, f := range newF {
		dir, name, _ := strings.Cut(f.Key, ":")
		t.Errorf("exported identifier %s of %s is in no pilot spec's ## Covers (Code of Code B3): add `%s` to %s/SPEC.md ## Covers, or unexport it", name, dir, name, dir)
	}
	for _, k := range stale {
		t.Errorf("baseline entry is now covered or gone; delete this line from %s: %s", coversBaseline, k)
	}
}

// TestSpecRegistries checks that every registry table a pilot spec covers has
// a table test.
func TestSpecRegistries(t *testing.T) {
	tr := loadTree(t, filepath.Join("..", ".."))
	for _, pe := range pilotEntries(t, tr) {
		for _, m := range checkRegistries(pe.pkg, pe.spec, pe.entries) {
			t.Error(m)
		}
	}
}
