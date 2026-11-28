package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/hashicorp/raft"
)

// buildTags is every build constraint allowed under raftguest (R5: tags are
// for platforms, not variants of one program). wasip1 picks the network.
// mangosim_x2 marks the files that import x2store, whose modules are only in
// targets/raft/modfiles/raft-x2.mod; store_default.go is the default build's
// side of that seam. Every other file has no constraint.
var buildTags = map[string]string{
	"net_native.go":      "!wasip1",
	"net_wasip1.go":      "wasip1",
	"store_default.go":   "!mangosim_x2",
	"store_x2.go":        "mangosim_x2",
	"x2store/x2store.go": "mangosim_x2",
}

// TestBuildTags fails on a constraint that is not in buildTags, and on an
// entry of buildTags that no longer matches its file.
func TestBuildTags(t *testing.T) {
	got := map[string]string{}
	err := filepath.WalkDir(".", func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, line := range bytes.Split(b, []byte("\n")) {
			if s, ok := bytes.CutPrefix(line, []byte("//go:build ")); ok {
				got[filepath.ToSlash(p)] = string(bytes.TrimSpace(s))
			}
			if bytes.HasPrefix(line, []byte("package ")) {
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, buildTags) {
		t.Fatalf("build constraints under raftguest are %v, want %v (R5: a variant is a flag or a value, not a copy behind a tag)", got, buildTags)
	}
}

// seams are the only top-level names package main may declare in more than
// one file: each pair is one function or type, chosen by a constraint in
// buildTags. Anything else declared twice is a forked copy (R5); the server
// is one file for both builds, and only the store opening is a seam.
var seams = map[string][]string{
	"mkNet":     {"net_native.go", "net_wasip1.go"},
	"openStore": {"store_default.go", "store_x2.go"},
}

// TestOneCopy fails on a name declared in two files unless it is a seam.
func TestOneCopy(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	where := map[string][]string{}
	for _, f := range files {
		af, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range af.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				name := d.Name.Name
				if d.Recv != nil {
					name = recvName(d.Recv.List[0].Type) + "." + name
				}
				where[name] = append(where[name], f)
			case *ast.GenDecl:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						where[s.Name.Name] = append(where[s.Name.Name], f)
					case *ast.ValueSpec:
						for _, n := range s.Names {
							where[n.Name] = append(where[n.Name], f)
						}
					}
				}
			}
		}
	}
	dups := map[string][]string{}
	for name, fs := range where {
		if len(fs) > 1 && name != "_" && name != "init" {
			sort.Strings(fs)
			dups[name] = fs
		}
	}
	if !reflect.DeepEqual(dups, seams) {
		t.Fatalf("names declared in more than one file: %v, want only the seams %v", dups, seams)
	}
}

func recvName(e ast.Expr) string {
	if s, ok := e.(*ast.StarExpr); ok {
		e = s.X
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return "?"
}

// TestCheckStoreBugs: bolt and wal refuse the file-only planted bugs; the
// file store and the bugs every store plants pass.
func TestCheckStoreBugs(t *testing.T) {
	for _, c := range []struct {
		kind, bugs string
		ok         bool
	}{
		{"file", "nosync,nostablesync,nodirsync,leaseread", true},
		{"bolt", "nosync,leaseread", true},
		{"wal", "", true},
		{"bolt", "nostablesync", false},
		{"wal", "nosync,nodirsync", false},
		{"wal", "nostablesync,leaseread", false},
	} {
		err := checkStoreBugs(c.kind, opts{bugs: c.bugs})
		if (err == nil) != c.ok {
			t.Errorf("checkStoreBugs(%q, -bug %q) = %v, want ok=%v", c.kind, c.bugs, err, c.ok)
		}
	}
}

// TestOpenStoreDefault opens the default build's store through the seam the
// server calls: the file store, its STORE summary, and an APPEND line per
// stored entry, at the fixed compaction threshold.
func TestOpenStoreDefault(t *testing.T) {
	var out bytes.Buffer
	o := opts{dir: t.TempDir(), out: &out}
	st, recovered, err := openStore(o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "records=0 bytes=0 discarded=0 first=0 last=0"; recovered != want {
		t.Errorf("STORE summary %q, want %q", recovered, want)
	}
	if err := st.StoreLogs([]*raft.Log{{Index: 1, Term: 1, Data: []byte("x")}}); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("APPEND 1 1 0 %08x\n", fnv([]byte("x"))); out.String() != want {
		t.Errorf("output %q, want exactly %q", out.String(), want)
	}
}

// TestFileStoreOptions: each planted store bug sets its own flag of the file
// store and no other one, alone and together; a bug that is not a store bug
// sets none. Every bug set keeps the fixed compaction threshold, and the
// store's log and APPEND lines go to the server's output.
func TestFileStoreOptions(t *testing.T) {
	type flags struct{ NoSync, NoSyncStable, NoDirSync bool }
	for _, c := range []struct {
		bugs string
		want flags
	}{
		{"", flags{}},
		{"leaseread", flags{}},
		{"nosync", flags{NoSync: true}},
		{"nostablesync", flags{NoSyncStable: true}},
		{"nodirsync", flags{NoDirSync: true}},
		{"nosync,nostablesync", flags{NoSync: true, NoSyncStable: true}},
		{"nostablesync,nodirsync", flags{NoSyncStable: true, NoDirSync: true}},
		{"nodirsync,nosync", flags{NoSync: true, NoDirSync: true}},
		{"nosync,nostablesync,nodirsync,leaseread", flags{true, true, true}},
	} {
		var out bytes.Buffer
		so := fileStoreOptions(opts{bugs: c.bugs, out: &out})
		if got := (flags{so.NoSync, so.NoSyncStable, so.NoDirSync}); got != c.want {
			t.Errorf("-bug %q: store flags %+v, want %+v", c.bugs, got, c.want)
		}
		if so.CompactAt != compactAt {
			t.Errorf("-bug %q: CompactAt %d, want %d", c.bugs, so.CompactAt, compactAt)
		}
		if so.Logf == nil || so.OnAppend == nil {
			t.Errorf("-bug %q: Logf or OnAppend is nil", c.bugs)
			continue
		}
		so.Logf("STOREEV %d", 7)
		so.OnAppend(&raft.Log{Index: 2, Term: 3, Data: []byte("y")})
		if want := fmt.Sprintf("STOREEV 7\nAPPEND 2 3 0 %08x\n", fnv([]byte("y"))); out.String() != want {
			t.Errorf("-bug %q: output %q, want %q", c.bugs, out.String(), want)
		}
	}
}
