package host

// Tests of host.Module (the exec-speed plan, PR 3): the module is hashed
// once per process. The source belt is TestOneModuleHashSite; the rows are
// TestModuleCopy (the private copy), TestModuleBytesFormSeesChange (the
// []byte forms still hash per call), TestModuleHashesOnce (the counter) and
// TestModuleHeaderEqualsNewHeader (GuestSHA256 unchanged). TestOneGuestCompileSite
// (gofix_test.go) is the belt over where a Module is made.

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// hashSite is one permitted use of crypto/sha256 in non-test code: where it
// is (function, and Sum256 or New) and why it is not a guest module's hash.
type hashSite struct {
	site string // "<function>:<Sum256|New>", as moduleHashSites spells it
	why  string // what it hashes, which is not the run's guest module
}

// hostHashSites is every sha256 use in host's non-test code. The one hash of
// a guest module is moduleSum; the others hash a trace body or the host
// executable, which are not modules.
var hostHashSites = []hashSite{
	{"moduleSum:Sum256", "the host's one sha256 of a whole guest module, counted (ModuleHashes)"},
	{"exeDigest:Sum256", "the host executable, for HostVersion"},
	{"(Header).marshal:Sum256", "the trace body, for trace_sha256"},
	{"checkBody:Sum256", "the trace body, against trace_sha256"},
	{"(*Sim).finish:Sum256", "the trace body, for Result.TraceHash"},
}

// cmdHashSites is every sha256 use in cmd/mangosim's non-test code. None
// hashes the test binary: exec, replay and shrink take guest_sha256 from the
// Module (host.Load, host.NewModuleHeader), and a hash of a module written
// here would sit outside ModuleHashes.
var cmdHashSites = []hashSite{
	{"(sweepResult).digest:New", "a digest over the sweep's seed trace_sha256 lines"},
	{"fileRow:Sum256", "a bundle file of any role, for the document's integrity row"},
	{"(*bundle).checkFile:Sum256", "a bundle file of any role, against the document's row"},
	{"replayRun:Sum256", "the trace body, for the shrink's final message"},
	{"compatKey:New", "the compat dir's key over the modfile, go.sum and replaced dirs"},
	{"sha256Hex:Sum256", "go.mod and go.sum of the compat dir, for staleness"},
	{"writeMergedOverlay:New", "the merged overlay's paths and bytes, for its file name"},
	{"shrinkExecCmd:Sum256", "the trace body, for the shrink's summary line"},
	{"snapshotDir:New", "the package directory's files, for mount_sha256"},
	{"snapshotDir:Sum256", "the time zone database file, for zoneinfo_sha256"},
	{"(*keepRun).attach:Sum256", "the trace body, to tell the replayed run from the recorded one (replay -keep-disk writes MANIFEST.json for the recorded one only)"},
	{"(*caseTarget).Options:Sum256", "the case's fault plan, for plan_sha256"},
}

// TestOneModuleHashSite is the source belt over the one hashing site: in the
// non-test code of host and cmd/mangosim, every use of crypto/sha256's
// Sum256 or New (under the file's own spelling of the import, a dot import
// included) is one of the rows above. A hash of a guest module written
// anywhere else fails here, so a new call site cannot hide from the counter
// (ModuleHashes), and a hash of anything else is a row with its reason. The
// scan's positive control is TestModuleHashSitesFindEach.
func TestOneModuleHashSite(t *testing.T) {
	for _, d := range []struct {
		dir  string     // the package directory, from host's
		want []hashSite // its permitted sha256 uses
	}{{".", hostHashSites}, {"../cmd/mangosim", cmdHashSites}} {
		var want []string
		for _, s := range d.want {
			want = append(want, s.site)
		}
		if got := moduleHashSites(t, d.dir); !slices.Equal(got, want) {
			t.Errorf("%s: sha256 uses in non-test code: in %q, want exactly %q (a guest module's hash belongs in host.moduleSum; anything else is a row here with its reason)", d.dir, got, want)
		}
	}
}

// moduleHashSites parses the non-test .go files of dir and returns, in file
// and source order, "<enclosing function>:<Sum256|New>" for every reference
// to crypto/sha256's Sum256 or New, under whatever name the file imports the
// package (a dot import counts any bare Sum256 or New). An occurrence outside
// any function is recorded as "package scope".
func moduleHashSites(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	var sites []string
	fs := token.NewFileSet()
	for _, fn := range files {
		if strings.HasSuffix(fn, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fs, fn, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		names, dot := map[string]bool{}, false
		for _, im := range f.Imports {
			if p, err := strconv.Unquote(im.Path.Value); err != nil || p != "crypto/sha256" {
				continue
			}
			switch {
			case im.Name == nil:
				names["sha256"] = true
			case im.Name.Name == ".":
				dot = true
			default:
				names[im.Name.Name] = true
			}
		}
		isHash := func(name string) bool { return name == "Sum256" || name == "New" }
		// sels is every identifier that is a selector's Sel (sha256.Sum256's
		// Sum256), so the dot-import pass does not count it again as bare.
		sels := map[*ast.Ident]bool{}
		ast.Inspect(f, func(x ast.Node) bool {
			if s, ok := x.(*ast.SelectorExpr); ok {
				sels[s.Sel] = true
			}
			return true
		})
		for _, d := range f.Decls {
			where := "package scope"
			var root ast.Node = d
			if fd, ok := d.(*ast.FuncDecl); ok {
				where = funcDeclName(fd)
				if fd.Body == nil {
					continue
				}
				root = fd.Body
			}
			ast.Inspect(root, func(x ast.Node) bool {
				switch x := x.(type) {
				case *ast.SelectorExpr:
					if id, ok := x.X.(*ast.Ident); ok && names[id.Name] && isHash(x.Sel.Name) {
						sites = append(sites, where+":"+x.Sel.Name)
					}
				case *ast.Ident:
					if dot && isHash(x.Name) && !sels[x] {
						sites = append(sites, where+":"+x.Name)
					}
				}
				return true
			})
		}
	}
	return sites
}

// TestModuleHashSitesFindEach is the scan's positive control: a file with
// a hash of the test binary in a function, in a method, at package scope
// and under an aliased import, a sha256.New in another method, and a dot
// import's bare Sum256, is reported site by site; a _test.go file's uses are
// not, so the scan cannot pass by seeing nothing.
func TestModuleHashSitesFindEach(t *testing.T) {
	dir := t.TempDir()
	src := `package main

import (
	"crypto/sha256"
	sh "crypto/sha256"
	. "crypto/sha256"
)

var pkgSum = sha256.Sum256(x.wasm)

func execPrepare(x *execPlan) { guestSum := sha256.Sum256(x.wasm); _ = guestSum }

func (x *execPlan) runT() { _ = sh.Sum256(x.wasm) }

func (h host) header() { _ = sha256.New(); _ = Sum256(nil) }
`
	for name, body := range map[string]string{"z.go": src, "a_test.go": "package main\n\nimport \"crypto/sha256\"\n\nfunc x() { _ = sha256.Sum256(nil) }\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := moduleHashSites(t, dir)
	want := []string{"package scope:Sum256", "execPrepare:Sum256", "(*execPlan).runT:Sum256", "(host).header:New", "(host).header:Sum256"}
	if !slices.Equal(got, want) {
		t.Fatalf("scan: got %q, want %q", got, want)
	}
}

// moduleRun runs m once on a fresh private Compiler (so the module is
// compiled again, not found in a pool) and returns the trace and the
// guest_sha256 of its header.
func moduleRun(t *testing.T, m *Module, fast bool) ([]byte, string) {
	t.Helper()
	cfg := spinCfg("never", nil)
	cfg.Fast, cfg.Compiler = fast, privateCompiler(t)
	r, err := RunModule(m, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r.Trace, NewModuleHeader(m, cfg.Seed, nil, disk.Strict).GuestSHA256
}

// TestModuleCopy is the private copy: a write to the caller's slice after
// Load changes neither what a Module compiles (plain and Fast: the trace is
// the same, on a fresh Compiler each time) nor its header's guest_sha256,
// and the Module is not hashed again; the []byte forms of the same bytes see
// the write (TestModuleBytesFormSeesChange). Mutant "copy dropped": Load
// keeps the caller's slice, and the run after the write compiles damaged
// bytes.
func TestModuleCopy(t *testing.T) {
	for _, fast := range []bool{false, true} {
		wasm := bytes.Clone(spinGuest(t))
		m := Load(wasm)
		wantTrace, wantSum := moduleRun(t, m, fast)
		n := ModuleHashes()
		wasm[0] = 0xff // a write to the caller's slice after Load: not a module any more
		gotTrace, gotSum := moduleRun(t, m, fast)
		if !bytes.Equal(gotTrace, wantTrace) || gotSum != wantSum {
			t.Fatalf("Fast=%v: after a write to the caller's slice the Module's trace (%d vs %d bytes, equal %v) or guest_sha256 (%s vs %s) changed", fast, len(gotTrace), len(wantTrace), bytes.Equal(gotTrace, wantTrace), gotSum, wantSum)
		}
		if got := ModuleHashes() - n; got != 0 {
			t.Fatalf("Fast=%v: the Module entry points hashed the module %d times, want 0", fast, got)
		}
		// The []byte forms of the written slice see the change.
		if got := NewHeader(wasm, 1, nil, disk.Strict).GuestSHA256; got == wantSum {
			t.Fatalf("Fast=%v: NewHeader(wasm) after the write still says %s: the []byte form did not see the change", fast, got)
		}
		cfg := spinCfg("never", nil)
		cfg.Fast, cfg.Compiler = fast, privateCompiler(t)
		if _, err := Run(wasm, cfg); err == nil {
			t.Fatalf("Fast=%v: Run(wasm) after the write ran: the []byte form compiled the caller's bytes, which are not a module", fast)
		}
	}
}

// TestModuleBytesFormSeesChange: a []byte caller that changes the bytes and
// calls the []byte form gets the changed module, per call: its header's
// guest_sha256 moves, and a run of it compiles the changed bytes (here: the
// magic is gone, so each run refuses it), one hash per call (ModuleHashes).
// A Module made before the change is unaffected (TestModuleCopy is the other
// half). This is the positive control of TestExecHashesModuleOnce: a run
// through a []byte entry point counts one hash.
func TestModuleBytesFormSeesChange(t *testing.T) {
	wasm := bytes.Clone(spinGuest(t))
	m := Load(wasm)
	n := ModuleHashes()
	before := NewHeader(wasm, 1, nil, disk.Strict).GuestSHA256
	wasm[0] = 0xff // not a module any more
	after := NewHeader(wasm, 1, nil, disk.Strict).GuestSHA256
	if after == before {
		t.Fatal("NewHeader(wasm) did not see the write")
	}
	if got := NewModuleHeader(m, 1, nil, disk.Strict).GuestSHA256; got != before {
		t.Fatalf("NewModuleHeader of the Module made before the write says %s, want the loaded sum %s", got, before)
	}
	if got := ModuleHashes() - n; got != 2 {
		t.Fatalf("two NewHeader calls hashed the module %d times, want 2 (one per call)", got)
	}
	cfg := spinCfg("never", nil)
	cfg.Compiler = privateCompiler(t)
	for _, fast := range []bool{false, true} {
		cfg.Fast = fast
		n = ModuleHashes()
		for i := 0; i < 3; i++ {
			if _, err := Run(wasm, cfg); err == nil {
				t.Fatalf("Fast=%v: Run(wasm) of the damaged bytes ran (call %d)", fast, i)
			}
		}
		if got := ModuleHashes() - n; got != 3 {
			t.Fatalf("Fast=%v: three Run(wasm) calls hashed the module %d times, want 3 (one per run)", fast, got)
		}
	}
}

// TestModuleHashesOnce is the counter: Load hashes once; RunModule,
// PrecompileModule, WarmModule, Compiler.FastErrModule and NewModuleHeader
// never hash (each a fresh Compiler, so each compiles); each []byte form
// hashes once per call; a Module not made by Load (nil, the zero value) is
// refused before any hash (checkModule), and NewModuleHeader, which returns
// no error, panics with the sentinel (R21). Mutants: "counter not
// incremented" (the []byte rows count 0) and "a hash left in a Module entry
// point" (its row counts above 0).
func TestModuleHashesOnce(t *testing.T) {
	wasm := spinGuest(t)
	cfg := func(fast bool) Config {
		c := spinCfg("never", nil)
		c.Fast, c.Compiler = fast, privateCompiler(t)
		return c
	}
	// The Warm rows take the package guest, as TestWarmCaches does: it ends
	// under Warm's StopAt: 1 with no args. spin's default is -at start, a
	// loop only Config.Ctx stops, and Warm sets no Ctx (a Warm of spin never
	// returns; es3-1201-hostsim6 ran it for 76 minutes until SIGQUIT).
	warm := Load(guestWasm)
	n := ModuleHashes()
	m := Load(wasm)
	if got := ModuleHashes() - n; got != 1 {
		t.Fatalf("Load hashed the module %d times, want 1", got)
	}
	n = ModuleHashes()
	for _, fast := range []bool{false, true} {
		for i := 0; i < 2; i++ {
			if _, err := RunModule(m, cfg(fast)); err != nil {
				t.Fatal(err)
			}
		}
		if err := PrecompileModule(m, cfg(fast)); err != nil {
			t.Fatal(err)
		}
		if err := WarmModule(warm, fast, privateCompiler(t)); err != nil {
			t.Fatal(err)
		}
		if err := privateCompiler(t).FastErrModule(m); err != nil {
			t.Fatal(err)
		}
		_ = NewModuleHeader(m, 1, nil, disk.Strict)
	}
	if got := ModuleHashes() - n; got != 0 {
		t.Fatalf("the Module entry points hashed the module %d times, want 0", got)
	}
	n = ModuleHashes()
	if _, err := Run(wasm, cfg(false)); err != nil {
		t.Fatal(err)
	}
	_ = NewHeader(wasm, 1, nil, disk.Strict)
	if err := privateCompiler(t).FastErr(wasm); err != nil {
		t.Fatal(err)
	}
	if err := Precompile(wasm, cfg(true)); err != nil {
		t.Fatal(err)
	}
	if err := Warm(guestWasm, false, privateCompiler(t)); err != nil {
		t.Fatal(err)
	}
	if got := ModuleHashes() - n; got != 5 {
		t.Fatalf("five []byte calls hashed the module %d times, want 5 (one per call)", got)
	}
	// Not made by Load: refused, not hashed.
	n = ModuleHashes()
	for _, u := range []struct {
		name string                // label in failures
		call func(m *Module) error // the entry point, on m
	}{
		{"RunModule(nil)", func(m *Module) error { _, err := RunModule(m, cfg(true)); return err }},
		{"RunModule(zero)", func(m *Module) error { _, err := RunModule(m, cfg(true)); return err }},
		{"PrecompileModule", func(m *Module) error { return PrecompileModule(m, cfg(true)) }},
		{"WarmModule", func(m *Module) error { return WarmModule(m, true, privateCompiler(t)) }},
		{"FastErrModule", func(m *Module) error { return privateCompiler(t).FastErrModule(m) }},
	} {
		for _, bad := range []*Module{nil, new(Module)} {
			if err := u.call(bad); !errors.Is(err, errNotLoaded) {
				t.Errorf("%s with a Module not made by Load: err %v, want %v", u.name, err, errNotLoaded)
			}
		}
	}
	if got := ModuleHashes() - n; got != 0 {
		t.Fatalf("refusing a Module not made by Load hashed %d times, want 0", got)
	}
	// NewModuleHeader returns no error, so it panics: nil with errNilModule,
	// and the zero value with errNotLoaded like the rows above. Before the
	// checkModule call it gave the zero Module a header whose guest_sha256
	// was 64 zeros (review 3954, blocking item 2). Nothing is hashed.
	n = ModuleHashes()
	for _, c := range []struct {
		name string  // label in failures
		m    *Module // the Module not made by Load
		want error   // the panic value
	}{{"nil", nil, errNilModule}, {"zero", new(Module), errNotLoaded}} {
		func() {
			defer func() {
				if r := recover(); r != c.want {
					t.Errorf("NewModuleHeader(%s): recovered %v, want the sentinel %v", c.name, r, c.want)
				}
			}()
			_ = NewModuleHeader(c.m, 1, nil, disk.Strict)
			t.Errorf("NewModuleHeader(%s) did not panic", c.name)
		}()
	}
	if got := ModuleHashes() - n; got != 0 {
		t.Fatalf("refusing a Module not made by Load in NewModuleHeader hashed %d times, want 0", got)
	}
}

// TestModuleHeaderEqualsNewHeader: GuestSHA256 and every other header field
// are the same through Load and NewModuleHeader as through NewHeader, and so
// is the marshalled header line, so a trace written from a Module is the
// trace written from the bytes (hashcheck covers the raft guest).
func TestModuleHeaderEqualsNewHeader(t *testing.T) {
	wasm := spinGuest(t)
	m := Load(wasm)
	for _, c := range []struct {
		seed uint64   // the run's seed
		args []string // the run's guest args
	}{{1, nil}, {7, []string{"-at", "never"}}} {
		a, b := NewHeader(wasm, c.seed, c.args, disk.Strict), NewModuleHeader(m, c.seed, c.args, disk.Strict)
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("seed %d: NewHeader and NewModuleHeader differ:\n%+v\n%+v", c.seed, a, b)
		}
		body := []byte("n0 1 boot\n")
		if !bytes.Equal(a.Marshal(body), b.Marshal(body)) {
			t.Fatalf("seed %d: the marshalled headers differ", c.seed)
		}
	}
	if m.fixedSum != moduleSum(wasm) {
		t.Fatal("Load's sum is not sha256 of the bytes")
	}
}
