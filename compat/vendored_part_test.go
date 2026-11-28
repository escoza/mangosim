package compat

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// arrangements lists every string of kept 'k's and pruned 'p's, so that
// the pruned files come first, last and in between.
func arrangements(kept, pruned int) []string {
	if kept == 0 || pruned == 0 {
		return []string{strings.Repeat("k", kept) + strings.Repeat("p", pruned)}
	}
	var out []string
	for _, s := range arrangements(kept-1, pruned) {
		out = append(out, "k"+s)
	}
	for _, s := range arrangements(kept, pruned-1) {
		out = append(out, "p"+s)
	}
	return out
}

// vendoredPart over 0, 1 and 2 kept and 0, 1 and 2 pruned files of each
// kind, the pruned ones at every position (Add is a list, and the map
// kinds' keys sort by position), with the other kinds empty or holding one
// pruned file each. The result holds exactly the kept files; it is nil
// (prepareVendor's Skipped) only when none is kept and some were pruned,
// and m itself when none was pruned; m is never edited. SPEC.md 5a.
func TestVendoredPartCounts(t *testing.T) {
	md := t.TempDir()
	for _, kind := range []string{"add", "pin", "replace", "retag"} {
		for kept := 0; kept <= 2; kept++ {
			for pruned := 0; pruned <= 2; pruned++ {
				for _, order := range arrangements(kept, pruned) {
					for _, others := range []bool{false, true} {
						t.Run(fmt.Sprintf("%s/%s/others=%v", kind, order, others), func(t *testing.T) {
							m := &Module{Path: "example.com/m", Version: "v1.0.0"}
							put := func(kind, rel string) {
								switch kind {
								case "add":
									m.Add = append(m.Add, rel)
								case "pin":
									if m.Pin == nil {
										m.Pin = map[string]string{}
									}
									m.Pin[rel] = "sum " + rel
								case "replace":
									if m.Replace == nil {
										m.Replace = map[string]string{}
									}
									m.Replace[rel] = "sum " + rel
								case "retag":
									if m.Retag == nil {
										m.Retag = map[string]Retag{}
									}
									m.Retag[rel] = Retag{SHA256: "sum " + rel, Line: "//go:build linux"}
								}
							}
							var want []string // the kept files, in order
							for i, c := range order {
								rel := fmt.Sprintf("%d%c/f.go", i, c) // 0k/ exists, 1p/ does not
								if c == 'k' {
									if err := os.MkdirAll(filepath.Join(md, filepath.Dir(rel)), 0o755); err != nil {
										t.Fatal(err)
									}
									want = append(want, rel)
								}
								put(kind, rel)
							}
							nPruned := pruned
							if others {
								for _, o := range []string{"add", "pin", "replace", "retag"} {
									if o != kind {
										put(o, "x/f.go")
										nPruned++
									}
								}
							}
							before := entryFiles(m)
							got := vendoredPart(m, md)
							if !slices.Equal(entryFiles(m), before) {
								t.Fatalf("m was edited: %v, was %v", entryFiles(m), before)
							}
							switch {
							case nPruned == 0:
								if got != m {
									t.Fatalf("nothing pruned, got %+v, want m", got)
								}
							case kept == 0:
								if got != nil {
									t.Fatalf("nothing kept, got %+v, want nil", got)
								}
							default:
								if got == nil || got == m {
									t.Fatalf("got %p (m %p), want a copy", got, m)
								}
								var fs []string
								switch kind {
								case "add":
									fs = got.Add
								case "pin":
									fs = slices.Sorted(maps.Keys(got.Pin))
								case "replace":
									fs = slices.Sorted(maps.Keys(got.Replace))
								case "retag":
									fs = slices.Sorted(maps.Keys(got.Retag))
								}
								if !slices.Equal(fs, want) || len(entryFiles(got)) != kept || got.Path != m.Path || got.Version != m.Version {
									t.Fatalf("got %s files %v (all %v), want %v", kind, fs, entryFiles(got), want)
								}
								for _, rel := range want {
									if kind == "pin" && got.Pin[rel] != m.Pin[rel] || kind == "replace" && got.Replace[rel] != m.Replace[rel] || kind == "retag" && got.Retag[rel] != m.Retag[rel] {
										t.Fatalf("%s %s: the value changed", kind, rel)
									}
								}
							}
						})
					}
				}
			}
		}
	}
}

// entryFiles lists m's files of every kind, "kind rel", sorted.
func entryFiles(m *Module) []string {
	var out []string
	for _, rel := range m.Add {
		out = append(out, "add "+rel)
	}
	for rel := range m.Pin {
		out = append(out, "pin "+rel)
	}
	for rel := range m.Replace {
		out = append(out, "replace "+rel)
	}
	for rel := range m.Retag {
		out = append(out, "retag "+rel)
	}
	slices.Sort(out)
	return out
}
