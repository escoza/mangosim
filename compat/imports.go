package compat

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// The imports of the overlay files: an overlay that imports a package of a
// module compat has an entry for is applied only where that module's own
// overlay is applied too (mmap-go's overlay file imports golang.org/x/sys/unix,
// which upstream's mmap_wasm.go does not; compiled without the x/sys overlay
// it was written against, the build fails where it worked without compat).

// knownModule is the module of Modules whose path is the longest prefix of
// the import path imp ("" when none is: the import needs no overlay).
func knownModule(imp string) string {
	best := ""
	for i := range Modules {
		if p := Modules[i].Path; len(p) > len(best) && under(imp, p) {
			best = p
		}
	}
	return best
}

// overlayImports is the modules compat has an entry for whose packages the
// overlay files of entry e import (its Add files and Replace files, the
// latter in path order; a Retag file keeps upstream's imports), sorted: an
// overlay that adds an import of golang.org/x/sys/unix needs that module's
// own overlay in the same build (unmetImports). Only .go files are read (a
// replacement .s file, ristretto's z/rtutil.s, has no imports to speak of),
// and one the overlay tree does not have is skipped: whatever reads the
// entry's files (the guard, the structural check, writeFound) refuses or
// errors on it already. A .go file that cannot be parsed is an error.
func overlayImports(e *Module) ([]string, error) {
	set := map[string]bool{}
	for _, rel := range slices.Concat(e.Add, slices.Sorted(maps.Keys(e.Replace))) {
		if !strings.HasSuffix(rel, ".go") {
			continue
		}
		b, err := fs.ReadFile(overlayFiles, path.Join("_overlay", e.src(), rel))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		f, err := parser.ParseFile(token.NewFileSet(), rel, b, parser.ImportsOnly)
		if err != nil {
			return nil, fmt.Errorf("the overlay file %s: %v", rel, err)
		}
		for _, im := range f.Imports {
			if p, err := strconv.Unquote(im.Path.Value); err == nil {
				if m := knownModule(p); m != "" {
					set[m] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(set)), nil
}

// unmetImports is the modules of overlayImports(e) whose overlay is not
// applied in the same build (not a module of found): e.g. golang.org/x/sys
// when the build list replaces it by a directory, has it at a version without
// an entry, or a vendor tree lacks it. The go command would then compile the
// imported package without the overlay it was written against, and fail a
// build that works without compat (mmap-go's upstream mmap_wasm.go imports
// no x/sys). An entry with any is not applied.
func unmetImports(e *Module, found map[*Module]string) []string {
	imps, err := overlayImports(e)
	if err != nil {
		return []string{err.Error()}
	}
	var unmet []string
	for _, m := range imps {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(found)), func(f *Module) bool { return f.Path == m }) {
			unmet = append(unmet, m)
		}
	}
	return unmet
}

// withoutUnmet removes from found every entry with an unmet import
// (unmetImports), again while removing one leaves another without a module
// its overlay imports, and reports each removed one in skipped (or, strict,
// returns the first as an error). why says, for a needed module, why its own
// entry is not applied in this build ("" when it simply is not in the build).
func withoutUnmet(found map[*Module]string, skipped *[]Skipped, strict bool, why func(path string) string) error {
	for {
		var drop []*Module
		for m := range found {
			if len(unmetImports(m, found)) > 0 {
				drop = append(drop, m)
			}
		}
		if len(drop) == 0 {
			return nil
		}
		sort.Slice(drop, func(i, j int) bool { return drop[i].Path < drop[j].Path })
		for _, m := range drop {
			var needs []string
			for _, p := range unmetImports(m, found) {
				if w := why(p); w != "" {
					p += " (" + w + ")"
				}
				needs = append(needs, p)
			}
			delete(found, m)
			if strict {
				return fmt.Errorf("compat: the overlay for %s@%s imports %s, whose overlay is not applied in this build", m.Path, m.Version, strings.Join(needs, ", "))
			}
			*skipped = append(*skipped, Skipped{Path: m.Path, Version: m.Version, Supported: supported(m.Path), Main: m.main,
				Note: fmt.Sprintf("its overlay imports %s, whose overlay is not applied in this build", strings.Join(needs, ", "))})
		}
	}
}
