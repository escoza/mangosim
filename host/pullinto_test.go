package host

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"os"
	"strings"
	"testing"

	"github.com/tetratelabs/wazero/api"

	"go.escoza.com/mangosim/disk"
)

// fakeMem is guest memory for the pull tests: Read is the only method
// pull, pushOne and pullInto call.
type fakeMem struct {
	api.Memory
	b []byte
}

func (m *fakeMem) Read(off, n uint32) ([]byte, bool) {
	if uint64(off)+uint64(n) > uint64(len(m.b)) {
		return nil, false
	}
	return m.b[off : off+n], true
}

// livePullTree is what crashCandidate did before the image-only pull: a
// live pull of n and of every live child under it.
func livePullTree(n *node) {
	n.pullAll()
	for _, k := range n.kids {
		if !k.done {
			livePullTree(k.n)
		}
	}
}

// pullMap is one mapping of a pull-test row: on node 0 (the parent) or 1
// (its child), file bytes [off, off+len), its stores at mapping offsets.
type pullMap struct {
	node   int
	off    int64
	len    uint32
	write  bool
	stores map[int]byte
}

// pullRig builds a live disk holding f (4096 synced bytes, byte i = i%7)
// and a parent node with one child (done: an ended one) on it, each
// mapping of maps registered in its node's memory with the file's bytes,
// then its stores applied.
func pullRig(t *testing.T, seed uint64, done bool, maps []pullMap) (*disk.FS, *disk.Inode, *node, []*fakeMem) {
	t.Helper()
	fs := disk.New(disk.Mode{Torn: true}, rand.New(rand.NewPCG(seed, 1)))
	in, e := fs.Open(fs.Root(), "f", disk.OpenFlags{Create: true, Write: true})
	if e != disk.OK {
		t.Fatal(e)
	}
	base := make([]byte, 4096)
	for i := range base {
		base[i] = byte(i % 7)
	}
	if _, e := fs.WriteAt(in, base, 0); e != disk.OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(in); e != disk.OK {
		t.Fatal(e)
	}
	mems := []*fakeMem{{b: make([]byte, 1<<15)}, {b: make([]byte, 1<<15)}}
	nodes := []*node{{fs: fs, mmem: mems[0]}, {fs: fs, mmem: mems[1]}}
	nodes[0].kids = []*proc{{n: nodes[1], done: done}}
	next := []uint32{64, 64}
	for _, m := range maps {
		mp := &mapping{in: in, off: m.off, ptr: next[m.node], len: m.len, write: m.write}
		next[m.node] += m.len + 64
		copy(mems[m.node].b[mp.ptr:mp.ptr+mp.len], base[m.off:])
		for o, v := range m.stores {
			mems[m.node].b[int(mp.ptr)+o] = v
		}
		nodes[m.node].maps = append(nodes[m.node].maps, mp)
	}
	return fs, in, nodes[0], mems
}

// TestPullIntoEqualsLivePull (T7): an image taken, then pullInto'd, holds
// the page cache, dirty sectors and crash outcome (under one stream) of an
// image taken after a live pull of the node tree, for one mapping, two and
// three mappings that stored to the same bytes and sectors (the first
// mapping wins where both changed a byte), a read-only mapping (never
// pulled), a parent and its child (the child's pass diffs against the
// parent's result), an ended child (not pulled), a store at the last byte
// of a mapping that ends at EOF and of one that ends before it, and a
// mapping that runs past EOF (only its bytes up to EOF are pulled). Each
// row's stores must reach the image (wantStored). pullInto leaves the
// live page cache and every mapping's memory as they were.
func TestPullIntoEqualsLivePull(t *testing.T) {
	rows := []struct {
		name string
		done bool
		maps []pullMap
	}{
		{"one mapping", false, []pullMap{{0, 0, 4096, true, map[int]byte{0: 'a', 1000: 'b', 1001: 'c'}}}},
		{"two mappings, one sector", false, []pullMap{
			{0, 0, 4096, true, map[int]byte{10: 'a', 20: 'c'}},
			{0, 0, 4096, true, map[int]byte{10: 'b', 11: 'x', 30: 'd'}}}},
		{"three mappings, offsets", false, []pullMap{
			{0, 0, 2048, true, map[int]byte{1500: 'a', 1501: 'z'}},
			{0, 1024, 2048, true, map[int]byte{476: 'b', 477: 'y', 900: 'e'}},
			{0, 0, 4096, true, map[int]byte{1500: 'c', 1502: 'w', 3000: 'f'}}}},
		{"read-only mapping", false, []pullMap{
			{0, 0, 4096, false, map[int]byte{5: 'r', 3000: 'r'}},
			{0, 0, 4096, true, map[int]byte{6: 'w'}}}},
		{"parent and child", false, []pullMap{
			{0, 0, 4096, true, map[int]byte{5: 'p', 7: 'r'}},
			{1, 0, 4096, true, map[int]byte{5: 'k', 600: 'q'}}}},
		{"ended child", true, []pullMap{
			{0, 0, 4096, true, map[int]byte{5: 'p'}},
			{1, 0, 4096, true, map[int]byte{5: 'k', 600: 'q'}}}},
		// The last byte of a mapping that ends at EOF (both arms of the
		// diff's end bound equal) and of one that ends before it (the
		// mapping's length binds), each a run of its own and the end of a
		// longer run.
		{"last byte, mapping ends at EOF", false, []pullMap{{0, 0, 4096, true, map[int]byte{4095: 'z'}}}},
		{"last bytes, mapping ends at EOF", false, []pullMap{{0, 0, 4096, true, map[int]byte{4093: 'x', 4094: 'y', 4095: 'z'}}}},
		{"last byte, mapping ends before EOF", false, []pullMap{{0, 1024, 2048, true, map[int]byte{0: 'a', 2047: 'z'}}}},
		// A mapping that runs past EOF (EOF binds): its stores up to the
		// file's last byte are pulled, the ones past EOF are not.
		{"mapping past EOF", false, []pullMap{{0, 3072, 2048, true, map[int]byte{1022: 'y', 1023: 'z', 1024: 'p', 2047: 'q'}}}},
		{"mapping past EOF, last byte alone", false, []pullMap{{0, 3072, 2048, true, map[int]byte{1023: 'z', 1500: 'p'}}}},
	}
	for _, row := range rows {
		for seed := uint64(1); seed <= 8; seed++ {
			fs, in, root, mems := pullRig(t, seed, row.done, row.maps)
			live := bytes.Clone(fs.Peek(in))
			mem0, mem1 := bytes.Clone(mems[0].b), bytes.Clone(mems[1].b)
			a, cpA := fs.CrashImage(rand.New(rand.NewPCG(seed, 9)), 0)
			pullInto(a, cpA, root)
			if !bytes.Equal(fs.Peek(in), live) || !bytes.Equal(mems[0].b, mem0) || !bytes.Equal(mems[1].b, mem1) {
				t.Fatalf("%s, seed %d: pullInto changed the live page cache or guest memory", row.name, seed)
			}
			livePullTree(root)
			b, cpB := fs.CrashImage(rand.New(rand.NewPCG(seed, 9)), 0)
			if pa, pb := a.Peek(cpA(in)), b.Peek(cpB(in)); !bytes.Equal(pa, pb) {
				t.Fatalf("%s, seed %d: page cache differs at %d: pullInto %q, live pull %q", row.name, seed, firstDiff(pa, pb), pa[firstDiff(pa, pb)], pb[firstDiff(pa, pb)])
			}
			if e := wantStored(a.Peek(cpA(in)), row.maps); e != "" {
				t.Fatalf("%s, seed %d: %s", row.name, seed, e)
			}
			ra, rb := a.Crash(), b.Crash()
			if ra.String() != rb.String() || !bytes.Equal(a.Peek(cpA(in)), b.Peek(cpB(in))) {
				t.Fatalf("%s, seed %d: crash %q, live pull's %q (or the torn bytes differ)", row.name, seed, ra, rb)
			}
			if ra.DirtySectors == 0 && row.name != "ended child" {
				t.Fatalf("%s, seed %d: no dirty sector: the row pulled nothing", row.name, seed)
			}
		}
	}
}

// wantStored checks a pulled page cache pc of pullRig's file against a row
// with one mapping, independently of the live pull: the file keeps its
// 4096 bytes, and each store below EOF is at its file offset ("": ok).
// Rows with more mappings are checked against the live pull only.
func wantStored(pc []byte, maps []pullMap) string {
	if len(maps) != 1 {
		return ""
	}
	if len(pc) != 4096 {
		return fmt.Sprintf("the file has %d bytes after the pull, want 4096", len(pc))
	}
	m := maps[0]
	for o, v := range m.stores {
		if fo := m.off + int64(o); fo < 4096 && pc[fo] != v {
			return fmt.Sprintf("file byte %d is %q, want the store %q", fo, pc[fo], v)
		}
	}
	return ""
}

func firstDiff(a, b []byte) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

// imageConstructorErrors checks crashscope.go's source (nil: the file) for
// the rule TestCrashImageOnlyConstructor states.
func imageConstructorErrors(src any) []string {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "crashscope.go", src, 0)
	if err != nil {
		return []string{err.Error()}
	}
	var errs []string
	images, pulls := 0, 0
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := ""
			switch f := call.Fun.(type) {
			case *ast.Ident:
				name = f.Name
			case *ast.SelectorExpr:
				name = f.Sel.Name
			}
			pos := fset.Position(call.Pos())
			switch name {
			case "Clone", "pullTree", "pullAll", "pull", "Poke", "push", "pushOne":
				errs = append(errs, fmt.Sprintf("%s: %s calls %s: a scope image is built only by CrashImage and pulled only by pullInto", pos, fn.Name.Name, name))
			case "CrashImage":
				images++
				if fn.Name.Name != "crashCandidate" || len(call.Args) == 0 || !callsFunc(call.Args[0], "crashImageAt") {
					errs = append(errs, fmt.Sprintf("%s: CrashImage in %s with a stream that is not crashImageAt(k)'s", pos, fn.Name.Name))
				}
			case "pullInto":
				pulls++
			}
			return true
		})
	}
	if images != 1 || pulls != 1 {
		errs = append(errs, fmt.Sprintf("%d CrashImage and %d pullInto calls, want one each (crashCandidate)", images, pulls))
	}
	return errs
}

// callsFunc reports whether e contains a call of the plain func name.
func callsFunc(e ast.Expr, name string) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if id, ok := c.Fun.(*ast.Ident); ok && id.Name == name {
				found = true
			}
		}
		return !found
	})
	return found
}

// TestCrashImageOnlyConstructor (T8): crashscope.go builds a scope image
// only through disk.FS.CrashImage, in crashCandidate, with a crashImageAt
// stream, pulls mapped stores only through pullInto, and calls no live
// pull, push or Poke. The check catches each mutation below.
func TestCrashImageOnlyConstructor(t *testing.T) {
	for _, e := range imageConstructorErrors(nil) {
		t.Error(e)
	}
	src, err := os.ReadFile("crashscope.go")
	if err != nil {
		t.Fatal(err)
	}
	const site = "img, cp := c.fs.CrashImage(s.newRand(s.cfg.Seed, crashImageAt(k)), s.virtNow())"
	const pullSite = "pullInto(img, cp, c.node.root())"
	for _, m := range []struct{ name, from, to string }{
		{"Clone", site, "img, cp := c.fs.Clone(s.newRand(s.cfg.Seed, crashImageAt(k)))"},
		{"shared stream", site, "img, cp := c.fs.CrashImage(s.newRand(s.cfg.Seed, crashPickStream), s.virtNow())"},
		{"live pull", pullSite, "c.node.root().pullAll(); _ = cp"},
		{"no pull", pullSite, "_ = cp"},
		{"second image", pullSite, pullSite + "; _, _ = c.fs.CrashImage(nil, 0)"},
	} {
		if !strings.Contains(string(src), m.from) {
			t.Fatalf("%s: crashscope.go has no %q", m.name, m.from)
		}
		if errs := imageConstructorErrors(strings.Replace(string(src), m.from, m.to, 1)); len(errs) == 0 {
			t.Errorf("mutation %s passes the check", m.name)
		}
	}
}
