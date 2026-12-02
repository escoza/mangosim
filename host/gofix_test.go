package host

import (
	"bytes"
	"encoding/binary"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tetratelabs/wazero"
)

// TestOneGuestCompileSite is the source belt over the load-time fix; the
// runtime guard is checkModule and the sum compare in compileGuest
// (TestCompileGuestRefusesUnfixed). In the host's non-test code: every
// reference to a CompileModule method is the one in compileGuest; the only
// Module literal is the one in loadModule (host.Load's and the []byte
// forms' one hashing site); fixedBytes and fixedSum are written only there
// and where (*Compiler).rewrite stamps its result;
// and the only reference to rewriteGoWasm is in (*Compiler).rewrite. A new
// compile path either goes through loadModule, rewrite and compileGuest, or fails
// here. The scan is host-only on purpose: cmd/mangosim/fastimports.go
// compiles raw guest bytes only to read their imports, which no fix
// changes.
func TestOneGuestCompileSite(t *testing.T) {
	sites := guestCompileSites(t, ".")
	want := map[string][]string{
		"CompileModule": {"compileGuest"},
		"Module{}":      {"loadModule"},
		"fixed write":   {"loadModule", "loadModule", "(*Compiler).rewrite"},
		"rewriteGoWasm": {"(*Compiler).rewrite"},
	}
	for k, w := range want {
		if got := sites[k]; !slices.Equal(got, w) {
			t.Errorf("%s in non-test host code: in %q, want exactly %q", k, got, w)
		}
	}
}

// fixedField names the fields only loadModule and rewrite may write:
// Module's two and wasmInfo.fixedSum.
var fixedField = map[string]bool{"fixedBytes": true, "fixedSum": true}

// isFixedWrite reports whether e, as an assignment target or & operand,
// writes a fixedField: x.fixedSum, x.fixedBytes[i], x.fixedBytes[:] and
// (x.f) all reach the selector. Neither field is a pointer, so *x.f is no
// write of one.
func isFixedWrite(e ast.Expr) bool {
	for {
		switch x := e.(type) {
		case *ast.SelectorExpr:
			return fixedField[x.Sel.Name]
		case *ast.IndexExpr:
			e = x.X
		case *ast.SliceExpr:
			e = x.X
		case *ast.ParenExpr:
			e = x.X
		default:
			return false
		}
	}
}

// guestCompileSites parses the non-test .go files of dir and returns the
// enclosing function of each occurrence, in file and source order, for:
// "CompileModule" (any selector of that name, called or not);
// "Module{}" (a composite literal of that type); "fixed write" (a
// fixedField as an assignment target, ++/--, & operand, copy destination
// or composite literal key); and "rewriteGoWasm" (any use of that identifier, not its
// declaration). An occurrence outside any function is recorded as
// "package scope".
func guestCompileSites(t *testing.T, dir string) map[string][]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	sites := map[string][]string{}
	fs := token.NewFileSet()
	for _, fn := range files {
		if strings.HasSuffix(fn, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fs, fn, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			where := "package scope"
			var root ast.Node = d
			if fd, ok := d.(*ast.FuncDecl); ok {
				where = funcDeclName(fd)
				if fd.Body == nil {
					continue
				}
				root = fd.Body // not fd.Name: a declaration is not a use
			}
			add := func(k string) { sites[k] = append(sites[k], where) }
			ast.Inspect(root, func(x ast.Node) bool {
				switch x := x.(type) {
				case *ast.SelectorExpr:
					if x.Sel.Name == "CompileModule" {
						add("CompileModule")
					}
				case *ast.Ident:
					if x.Name == "rewriteGoWasm" {
						add("rewriteGoWasm")
					}
				case *ast.CompositeLit:
					if id, ok := x.Type.(*ast.Ident); ok && id.Name == "Module" {
						add("Module{}")
					}
					for _, el := range x.Elts {
						if kv, ok := el.(*ast.KeyValueExpr); ok {
							if id, ok := kv.Key.(*ast.Ident); ok && fixedField[id.Name] {
								add("fixed write")
							}
						}
					}
				case *ast.AssignStmt:
					for _, l := range x.Lhs {
						if isFixedWrite(l) {
							add("fixed write")
						}
					}
				case *ast.IncDecStmt:
					if isFixedWrite(x.X) {
						add("fixed write")
					}
				case *ast.UnaryExpr:
					if x.Op == token.AND && isFixedWrite(x.X) {
						add("fixed write")
					}
				case *ast.CallExpr: // copy's destination
					if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "copy" && len(x.Args) > 0 && isFixedWrite(x.Args[0]) {
						add("fixed write")
					}
				}
				return true
			})
		}
	}
	return sites
}

// funcDeclName is "f" for a function and "(*T).m" or "(T).m" for a method.
func funcDeclName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	switch r := fd.Recv.List[0].Type.(type) {
	case *ast.StarExpr:
		if id, ok := r.X.(*ast.Ident); ok {
			return "(*" + id.Name + ")." + fd.Name.Name
		}
	case *ast.Ident:
		return "(" + r.Name + ")." + fd.Name.Name
	}
	return "?." + fd.Name.Name
}

// TestGuestCompileSitesFindsEach is the scan's positive control: a
// file with a second CompileModule (a call and a method value), Module
// literals outside loadModule and at package scope, every shape of fixed-field
// write (the round-1 bypass R1, fw.fixedBytes = wasm, among them) and
// rewriteGoWasm calls outside rewrite (the bypass R2) is reported site by
// site, so the scan cannot pass by seeing nothing.
func TestGuestCompileSitesFindsEach(t *testing.T) {
	dir := t.TempDir()
	src := `package host

var pkgFixed = Module{}

var pkgInfo = wasmInfo{stripped: b, fixedSum: s, minPages: 1}

func compileGuest() { rt.CompileModule(nil, nil) }

func loadModule() { _ = Module{fixedBytes: nil} }

func (s *Sim) spawn() { _, _ = s.rt.CompileModule(nil, nil); f := s.rt.CompileModule; _ = f }

func (s Sim) other() { _ = Module{} }

func (fresh Sim) run() { var fw Module; fw.fixedBytes = wasm; x, fw.fixedSum = 1, k }

func shapes() { w.fixedBytes[0] = 1; p := &w.fixedSum; (w.fixedSum)[1]++; copy((*q).fixedBytes[:], b); (&w).fixedSum = k; w.fixedSum, y = k, 2 }

func (s *Sim) compileChild() { c.info, err = rewriteGoWasm(wasm); f := rewriteGoWasm; _ = f; _ = s.fixedSumOK }

func (c *Compiler) rewrite() { w, err := rewriteGoWasm(m.fixedBytes); w.fixedSum = m.fixedSum }

func rewriteGoWasm(wasm []byte) {}
`
	for name, body := range map[string]string{"a.go": src, "a_test.go": "package host\n\nfunc x() { rt.CompileModule(nil, nil); _, _ = rewriteGoWasm(nil); fw.fixedBytes = nil }\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sites := guestCompileSites(t, dir)
	want := map[string][]string{
		"CompileModule": {"compileGuest", "(*Sim).spawn", "(*Sim).spawn"},
		"Module{}":      {"package scope", "loadModule", "(Sim).other"},
		"fixed write":   {"package scope", "loadModule", "(Sim).run", "(Sim).run", "shapes", "shapes", "shapes", "shapes", "shapes", "shapes", "(*Compiler).rewrite"},
		"rewriteGoWasm": {"(*Sim).compileChild", "(*Sim).compileChild", "(*Compiler).rewrite"},
	}
	if len(sites) != len(want) {
		t.Errorf("scan keys %d, want %d: %v", len(sites), len(want), sites)
	}
	for k, w := range want {
		if got := sites[k]; !slices.Equal(got, w) {
			t.Errorf("%s: got %q, want %q", k, got, w)
		}
	}
}

// TestDataSegmentsFileOffsets pins what the load-time fix will rely on:
// each segment dataSegments returns starts at file offset dataOff+at of
// the module, and its n bytes there are the bytes buildInitImage puts at
// memOff. Run on a hand-built module and on a real Go guest.
func TestDataSegmentsFileOffsets(t *testing.T) {
	for _, c := range []struct {
		name string // label in failures
		wasm []byte // module under test
	}{{"miniGoWasm", miniGoWasm()}, {"spin guest", guestWasmFor(t, "./testdata/spin")}} {
		info := &wasmInfo{funcIdx: map[string]uint32{}}
		scan, err := scanSections(c.wasm, info)
		if err != nil || scan.dataSec == nil {
			t.Fatalf("%s: scanSections: %v (has data section: %v)", c.name, err, scan != nil && scan.dataSec != nil)
		}
		if &c.wasm[scan.dataOff] != &scan.dataSec[0] {
			t.Fatalf("%s: dataOff %d is not where dataSec starts in the module", c.name, scan.dataOff)
		}
		img, err := buildInitImage(scan, info.minPages)
		if err != nil {
			t.Fatalf("%s: buildInitImage: %v", c.name, err)
		}
		segs, err := dataSegments(scan, uint64(len(img)))
		if err != nil || len(segs) == 0 {
			t.Fatalf("%s: dataSegments: %d segments, %v", c.name, len(segs), err)
		}
		for i, g := range segs {
			file := c.wasm[scan.dataOff+g.at : scan.dataOff+g.at+int(g.n)]
			// A later segment could overwrite part of this one in the
			// image; Go's linker emits none that overlap, so each matches whole.
			if !bytes.Equal(file, img[g.memOff:g.memOff+g.n]) {
				t.Fatalf("%s: segment %d (memOff %#x, %d bytes): file bytes at %d differ from the image", c.name, i, g.memOff, g.n, scan.dataOff+g.at)
			}
		}
	}
}

// TestFastCompilesStripped: a Fast runtime from (*Compiler).getModule holds the
// stripped module, which exports mangosim.pc_f_loop, and a non-Fast
// compileGuest of the same fixed module does not.
func TestFastCompilesStripped(t *testing.T) {
	wasm := guestWasmFor(t, "./testdata/spin")
	c, err := NewCompiler("")
	if err != nil {
		t.Fatal(err)
	}
	e, err := c.getModule(loadModule(wasm), Config{Harness: Harness{Fast: true, Compiler: c}})
	if err != nil {
		t.Fatal(err)
	}
	defer e.rt.Close(bgCtx)
	if _, ok := e.mod.ExportedFunctions()["mangosim.pc_f_loop"]; !ok {
		t.Fatalf("Fast pooled module does not export mangosim.pc_f_loop: not the stripped module")
	}
	w := loadModule(wasm)
	m, err := compileGuest(bgCtx, e.rt, w, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.ExportedFunctions()["mangosim.pc_f_loop"]; ok {
		t.Fatalf("non-Fast compileGuest exports mangosim.pc_f_loop: compiled the stripped module")
	}
}

// TestPrecompilePlainCompiles: a plain Precompile, the one compile path no
// run takes, compiles through loadModule and compileGuest (a Module it made
// by hand fails there) and counts one compile.
func TestPrecompilePlainCompiles(t *testing.T) {
	wasm := guestWasmFor(t, "./testdata/spin")
	c, err := NewCompiler("")
	if err != nil {
		t.Fatal(err)
	}
	before := c.Compiles()
	if err := Precompile(wasm, Config{Harness: Harness{Compiler: c}}); err != nil {
		t.Fatal(err)
	}
	if got := c.Compiles() - before; got != 1 {
		t.Fatalf("plain Precompile made %d compiles, want 1", got)
	}
}

// TestFastChildCompilesStripped: a child compiled in a Fast run gets the
// rewrite and the stripped module; in a plain run it gets neither.
func TestFastChildCompilesStripped(t *testing.T) {
	wasm := guestWasmFor(t, "./testdata/spin")
	c, err := NewCompiler("")
	if err != nil {
		t.Fatal(err)
	}
	e, err := c.getModule(loadModule(wasm), Config{Harness: Harness{Fast: true, Compiler: c}})
	if err != nil {
		t.Fatal(err)
	}
	defer e.rt.Close(bgCtx)
	if e.info == nil {
		t.Fatal("spin has no Fast rewrite")
	}
	for _, fast := range []bool{true, false} {
		s := &Sim{ctx: bgCtx, rt: e.rt, comp: c}
		if fast {
			s.info = e.info
		}
		ch, err := s.compileChild(wasm)
		if err != nil {
			t.Fatal(err)
		}
		_, stripped := ch.cm.ExportedFunctions()["mangosim.pc_f_loop"]
		if stripped != fast || (ch.info != nil) != fast {
			t.Fatalf("Fast=%v: child stripped=%v info=%v", fast, stripped, ch.info != nil)
		}
	}
}

// TestCompileGuestRefusesUnfixed is the runtime half of the guard (the
// source half is TestOneGuestCompileSite): compileGuest and rewrite refuse
// a Module that loadModule did not make, the zero value and the round-1 bypass
// R1 (bytes set by hand), and compileGuest refuses a Fast form that is not
// rewrite of its module: the bypass R2 (rewriteGoWasm of raw bytes) and
// the rewrite of another module. loadModule and rewrite of the module compile.
func TestCompileGuestRefusesUnfixed(t *testing.T) {
	wasm := guestWasmFor(t, "./testdata/spin")
	c, err := NewCompiler("")
	if err != nil {
		t.Fatal(err)
	}
	rt := wazero.NewRuntime(bgCtx)
	defer rt.Close(bgCtx)
	c.mu.Lock()
	defer c.mu.Unlock()
	w := loadModule(wasm)
	info, err := c.rewrite(w)
	if err != nil {
		t.Fatal(err)
	}
	other := loadModule(guestWasmFor(t, "./testdata/yieldlong"))
	otherInfo, err := c.rewrite(other)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := rewriteGoWasm(watchGrow(wasm))
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []struct {
		name string  // label in failures
		w    *Module // module refused
	}{{"zero Module", new(Module)}, {"bytes set by hand (R1)", &Module{fixedBytes: wasm}}} {
		for _, fast := range []*wasmInfo{nil, info} {
			if _, err := compileGuest(bgCtx, rt, u.w, fast); err == nil || !strings.Contains(err.Error(), "not made by Load") {
				t.Errorf("compileGuest(%s, fast=%v): err %v, want not made by Load", u.name, fast != nil, err)
			}
		}
		if _, err := c.rewrite(u.w); err == nil || !strings.Contains(err.Error(), "not made by Load") {
			t.Errorf("rewrite(%s): err %v, want not made by Load", u.name, err)
		}
	}
	for _, u := range []struct {
		name string    // label in failures
		fast *wasmInfo // Fast form refused for w
	}{{"rewriteGoWasm of raw bytes (R2)", raw}, {"rewrite of another module", otherInfo}} {
		if _, err := compileGuest(bgCtx, rt, w, u.fast); err == nil || !strings.Contains(err.Error(), "not (*Compiler).rewrite") {
			t.Errorf("compileGuest(w, %s): err %v, want not the rewrite", u.name, err)
		}
	}
	for _, fast := range []*wasmInfo{nil, info} {
		if _, err := compileGuest(bgCtx, rt, w, fast); err != nil {
			t.Errorf("compileGuest(fix, fast=%v): %v", fast != nil, err)
		}
	}
}

// TestWalkFuncTableAddresses: the _func address walkFuncTable passes is
// the record whose entryOff the functab names, in table order, on a real
// Go guest's initial image.
func TestWalkFuncTableAddresses(t *testing.T) {
	wasm := guestWasmFor(t, "./testdata/spin")
	info := &wasmInfo{funcIdx: map[string]uint32{}}
	scan, err := scanSections(wasm, info)
	if err != nil {
		t.Fatal(err)
	}
	mem, err := buildInitImage(scan, info.minPages)
	if err != nil {
		t.Fatal(err)
	}
	names, err := funcTableNames(mem)
	if err != nil {
		t.Fatal(err)
	}
	h := -1
	for p := 0; p+pcHeaderSize <= len(mem); p += pclnPtrSize {
		if pcHeaderAt(mem, p) == nil {
			h = p
		}
	}
	ftab := uint64(h) + binary.LittleEndian.Uint64(mem[h+pcHeaderOffs+8*4:])
	i := 0
	err = walkFuncTable(mem, h, func(name string, f uint64) {
		if want := ftab + uint64(binary.LittleEndian.Uint32(mem[ftab+8*uint64(i)+4:])); f != want || name != names[i] {
			t.Fatalf("function %d: visit(%q, %#x), want (%q, %#x)", i, name, f, names[i], want)
		}
		i++
	})
	if err != nil || i != len(names) || i == 0 {
		t.Fatalf("walkFuncTable: %d visits of %d names, %v", i, len(names), err)
	}
}
