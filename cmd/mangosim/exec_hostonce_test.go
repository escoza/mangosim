package main

// The host version of an exec process is evaluated once (the exec-speed
// plan's PR 3 line): host.HostVersion
// reads and hashes the executable when the build carries no vcs stamp
// (host.exeDigest: a test binary, a build of an exported tree,
// -buildvcs=false), 2.7% of a J=1 profile in sha256 and as much again in
// os.ReadFile per call. execPrepare asked twice (the module header's and the
// report's own) and writeExecTrace once per written trace. Now execPrepare
// makes the process's one module header, the report takes its guest sum and
// its host version, and every trace header takes the report's.
// TestExecHostVersionOnce is the source belt (where exec's code may ask host
// for a header or a version at all); the rows are
// TestExecTraceHeaderTakesReportHost (writeExecTrace follows the report) and
// TestExecReportAndTraceHosts (a real run: one value in the report and its
// traces).

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// TestExecTraceHeaderTakesReportHost: the header writeExecTrace writes
// carries the report's host version, whatever it is, and the report's guest
// sum. The report's host is the process's one evaluation of
// host.HostVersion (execPrepare); a trace header never makes one of its own.
// On the base the header called host.HostVersion itself, which in a test
// binary is "exe:<digest of this test binary>": never either row's value.
func TestExecTraceHeaderTakesReportHost(t *testing.T) {
	for _, h := range []string{"exe:0123456789ab", "v1.2.3-0123456789ab+dirty"} {
		o := &execOpts{out: filepath.Join(t.TempDir(), "out"), timeout: time.Minute, vlimit: time.Hour, faults: "none"}
		rep := &execReport{Dir: "/d", GuestSHA256: "0123456789abcdef", MountSHA256: "fedcba9876543210", Host: h}
		var r execRecord
		if err := writeExecTrace(o, rep, "/d/test.wasm", "T", 1, nil, nil, &host.Result{}, &r); err != nil {
			t.Fatalf("host %q: writeExecTrace: %v", h, err)
		}
		b, err := os.ReadFile(r.Trace)
		if err != nil {
			t.Fatalf("host %q: %v", h, err)
		}
		got, _, err := host.ReadTraceFile(b, host.TraceForView)
		if err != nil {
			t.Fatalf("host %q: %v", h, err)
		}
		if got.Host != h || got.GuestSHA256 != rep.GuestSHA256 {
			t.Errorf("host %q: the trace header has host %q, guest_sha256 %q; want the report's: host %q, guest_sha256 %q", h, got.Host, got.GuestSHA256, h, rep.GuestSHA256)
		}
	}
}

// TestExecReportAndTraceHosts: in a real run (execSteps, in this process)
// report.json's host is this process's host.HostVersion(), its guest_sha256
// is the test binary's sha256, and the written trace's header carries both:
// execPrepare's one module header serves the report and its traces, so a
// trace never names another build than its report.
func TestExecReportAndTraceHosts(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, classifyDir))
	rc, out, rep := runExec(t, classifyDir, wasm, map[string]string{"MANGOSIM_SEEDS": "1:1"}, "-test.run=^TestFail$")
	tt := testByName(rep, "TestFail")
	if rc != 1 || tt == nil || len(tt.Seeds) != 1 || tt.Seeds[0].Trace == "" {
		t.Fatalf("exit %d, %+v, want exit 1 and TestFail's recorded trace\n%s", rc, tt, out)
	}
	if want := host.HostVersion(); rep.Host != want {
		t.Errorf("report.json host %q, want this process's host.HostVersion() %q", rep.Host, want)
	}
	b, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	if want := hex.EncodeToString(sum[:]); rep.GuestSHA256 != want {
		t.Errorf("report.json guest_sha256 %q, want the test binary's %q", rep.GuestSHA256, want)
	}
	tb, err := os.ReadFile(tt.Seeds[0].Trace)
	if err != nil {
		t.Fatal(err)
	}
	h, _, err := host.ReadTraceFile(tb, host.TraceForView)
	if err != nil {
		t.Fatal(err)
	}
	if h.Host != rep.Host || h.GuestSHA256 != rep.GuestSHA256 {
		t.Errorf("the trace header has host %q, guest_sha256 %q; want the report's: host %q, guest_sha256 %q", h.Host, h.GuestSHA256, rep.Host, rep.GuestSHA256)
	}
}

// hostVersionSite is one permitted place where exec's non-test code makes
// host evaluate the host version.
type hostVersionSite struct {
	site string // "<enclosing function>:<name used>", as hostVersionAsks spells it
	why  string // what the header, or the version, is for there
}

// execHostVersionSites is every such place in exec's non-test code (the
// exec*.go files). execPrepare's is the exec process's one: the report takes
// its guest_sha256 and its host from that header, and writeExecTrace builds
// its own header from the report's fields. loadExecRunZone's is a replay's
// build check (Header.Diff), once per replay command.
var execHostVersionSites = []hostVersionSite{
	// In the scan's (sorted) order: the comparison is slices.Equal, exact and
	// order-sensitive.
	{"execAcceptWasm:NewModuleHeader", "a candidate's or a rebuilt set of bytes' guest_sha256, compared with the trace's before any run and the header discarded; one per set of bytes read or rebuilt, and only the Module's sum is used (the Host field is not)"},
	{"execPrepare:NewModuleHeader", "the report's guest_sha256 and host: the exec process's one evaluation of the host version"},
	{"loadExecRunZone:NewModuleHeader", "a replay's build check against the recorded header, once per replay"},
}

// TestExecHostVersionOnce is the source belt over the host version: in the
// non-test exec*.go files, every use of host.HostVersion or of a header
// builder is one of the rows above. A second evaluation per process, or one
// per written trace, fails here whatever value it returns (in one process
// they all equal the first, so no row on values can tell them apart). The
// scan's positive control is TestHostVersionAsksFindEach.
func TestExecHostVersionOnce(t *testing.T) {
	var want []string
	for _, s := range execHostVersionSites {
		want = append(want, s.site)
	}
	if got := hostVersionAsks(t, "."); !slices.Equal(got, want) {
		t.Errorf("host version asks in exec's non-test code: got %q, want exactly %q (the exec process evaluates host.HostVersion once, in execPrepare's module header, and every trace header takes the report's; a row here needs its reason)", got, want)
	}
}

// TestHostVersionAsksFindEach is the scan's positive control: in a temp dir,
// a use at package scope, a call, a method value, one under an alias, a dot
// import's bare call and one under the plain import is reported site by site;
// a file that imports host and uses none of the names adds no site; a file
// whose host is a parameter, not the package, a _test.go file's use and a
// file outside the exec*.go glob are not reported. So the scan cannot pass
// by seeing nothing.
func TestHostVersionAsksFindEach(t *testing.T) {
	dir := t.TempDir()
	src := `package main

import (
	h "go.escoza.com/mangosim/host"
	. "go.escoza.com/mangosim/host"
)

var v = h.HostVersion()

func execPrepare() { _ = h.NewModuleHeader(nil, 0, nil, 0) }

func (x *execPlan) runT() { f := h.HostVersion; _ = f }

func (x *execPlan) trace() { _ = NewHeader(nil, 0, nil, 0); _ = v }
`
	for _, f := range [][2]string{
		{"exec_b.go", src},
		{"exec_c.go", "package main\n\nimport \"go.escoza.com/mangosim/host\"\n\nfunc q() { _ = host.NewForkHeader(nil, 0, 0, 0, 0, nil, nil, 0) }\n"},
		{"exec_a.go", "package main\n\nimport \"go.escoza.com/mangosim/host\"\n\nfunc y() { _ = host.Header{} }\n"},
		{"exec_a_test.go", "package main\n\nimport \"go.escoza.com/mangosim/host\"\n\nfunc x() { _ = host.HostVersion() }\n"},
		{"exec_noimport.go", "package main\n\ntype h struct{ HostVersion func() string }\n\nfunc w(host h) { _ = host.HostVersion() }\n"},
		{"sweep_a.go", "package main\n\nimport \"go.escoza.com/mangosim/host\"\n\nfunc z() { _ = host.HostVersion() }\n"},
	} {
		if err := os.WriteFile(filepath.Join(dir, f[0]), []byte(f[1]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := hostVersionAsks(t, dir)
	want := []string{"package scope:HostVersion", "execPrepare:NewModuleHeader", "(*execPlan).runT:HostVersion", "(*execPlan).trace:NewHeader", "q:NewForkHeader"}
	if !slices.Equal(got, want) {
		t.Fatalf("scan: got %q, want %q", got, want)
	}
}

// hostVersionAsks parses dir's non-test exec*.go files and returns, in file
// and source order, "<enclosing function>:<name>" for every use, through the
// file's own spelling of host's import (an alias or a dot import counts), of
// HostVersion or of a header builder that sets Header.Host with it
// (NewHeader, NewModuleHeader, NewForkHeader): a call and a method value
// alike. A use outside any function is "package scope".
func hostVersionAsks(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "exec*.go"))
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
		f, err := parser.ParseFile(fs, fn, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		alias, dot := "", false
		for _, im := range f.Imports {
			if p, err := strconv.Unquote(im.Path.Value); err != nil || p != "go.escoza.com/mangosim/host" {
				continue
			}
			switch {
			case im.Name == nil:
				alias = "host"
			case im.Name.Name == ".":
				dot = true
			default:
				alias = im.Name.Name
			}
		}
		// A file that does not import host keeps alias "" and dot false, so
		// nothing in it is an ask: a host of its own (a parameter, another
		// package under that name) is not the package.
		isAsk := func(name string) bool {
			return name == "HostVersion" || name == "NewHeader" || name == "NewModuleHeader" || name == "NewForkHeader"
		}
		// sels are the identifiers that are some selector's Sel (h.HostVersion's
		// HostVersion), so the dot-import pass does not count one again as bare.
		sels := map[*ast.Ident]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok {
				sels[s.Sel] = true
			}
			return true
		})
		for _, d := range f.Decls {
			where, root := "package scope", ast.Node(d)
			if fd, ok := d.(*ast.FuncDecl); ok {
				where = funcDeclName(fd)
				if fd.Body == nil {
					continue
				}
				root = fd.Body
			}
			ast.Inspect(root, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					if id, ok := n.X.(*ast.Ident); ok && id.Name == alias && isAsk(n.Sel.Name) {
						sites = append(sites, where+":"+n.Sel.Name)
					}
				case *ast.Ident:
					if dot && isAsk(n.Name) && !sels[n] {
						sites = append(sites, where+":"+n.Name)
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
