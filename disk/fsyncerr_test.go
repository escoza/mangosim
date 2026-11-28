package disk

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// failingFS is a disk whose next fault-eligible op fails with EIO when
// *fail is set (a Hook, as a fault plan injects it); the flag clears.
func failingFS(m Mode) (*FS, *bool) { return failingFSSeed(m, 1) }

// failingFSSeed is failingFS on the given rng seed (the tear draws).
func failingFSSeed(m Mode, seed uint64) (*FS, *bool) {
	fs := newFS(m, seed)
	fail := new(bool)
	fs.Hook = func(drawn Errno, canEIO, canSpace bool) Errno {
		if *fail && canEIO {
			*fail = false
			return EIO
		}
		return drawn
	}
	return fs, fail
}

// durableOld writes "old" to file a and makes it and its entry durable.
func durableOld(t *testing.T, fs *FS) *Inode {
	t.Helper()
	f := mustOpen(t, fs, "a", create)
	fs.WriteAt(f, []byte("old"), 0)
	if _, e := fs.Sync(f); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatal(e)
	}
	return f
}

// Linux (ext4/XFS/btrfs): a failed fsync drops the dirty sectors without
// persisting them, the page cache keeps the new bytes, and the retry
// returns OK and persists the size with zeros over the dropped bytes; a
// crash loses the written bytes.
func TestFsyncErrLinuxDropsDirty(t *testing.T) {
	fs, fail := failingFS(Mode{FsyncErr: FsyncErrLinux})
	f := durableOld(t, fs)
	fs.WriteAt(f, []byte("new data, two sectors"), 500)
	dirty := len(f.dirty)
	if dirty != 2 {
		t.Fatalf("dirty sectors before fsync: %d", dirty)
	}
	*fail = true
	if lost, e := fs.Sync(f); e != EIO || lost {
		t.Fatalf("fsync: lost=%v %v", lost, e)
	}
	if len(f.dirty) != 0 || string(f.dur) != "old" || fs.Stats.FsyncDropped != dirty {
		t.Fatalf("after EIO: dirty %d dur %q dropped %d", len(f.dirty), f.dur, fs.Stats.FsyncDropped)
	}
	if got := fs.Dump()["a"]; len(got) != 521 || got[500:] != "new data, two sectors" {
		t.Fatalf("page cache lost the new bytes: %q", got)
	}
	if seq, seen := fs.ErrSeq(f); seq != 1 || seen != 0 {
		t.Fatalf("errseq %d/%d", seq, seen)
	}
	if lost, e := fs.Sync(f); e != OK || lost {
		t.Fatalf("retry: lost=%v %v", lost, e)
	}
	want := "old" + string(make([]byte, 518))
	if string(f.dur) != want {
		t.Fatalf("retry persisted %q, want old and zeros to 521", f.dur)
	}
	fs.Crash()
	if got := fs.Dump()["a"]; got != want {
		t.Fatalf("after crash: %q", got)
	}
}

// Linux tracks dirtiness per page: a later write anywhere in a page whose
// earlier failed fsync was dropped dirties the whole page, so the next
// successful fsync writes the dropped bytes too. Default sector size
// (512) and page size (4096): a 600-byte record that got EIO, a retry that
// returned OK, then a small append in the same page; after a crash the
// record is intact.
func TestFsyncErrLinuxLaterWrite(t *testing.T) {
	fs, fail := failingFS(Mode{FsyncErr: FsyncErrLinux})
	f := mustOpen(t, fs, "a", create)
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatal(e)
	}
	rec := bytes.Repeat([]byte("R"), 600)
	fs.WriteAt(f, rec, 0)
	*fail = true
	if _, e := fs.Sync(f); e != EIO {
		t.Fatal(e)
	}
	if _, e := fs.Sync(f); e != OK { // the retry "succeeds" and persists the size, zeros
		t.Fatal(e)
	}
	if !bytes.Equal(f.dur, make([]byte, 600)) || !f.dropped {
		t.Fatalf("retry persisted %d bytes (want 600 zeros), dropped %v, pages %q", len(f.dur), f.dropped, pagePattern(string(f.dur)))
	}
	fs.WriteAt(f, []byte("tail"), 600) // same page, next sector
	if _, e := fs.Sync(f); e != OK {
		t.Fatal(e)
	}
	want := string(rec) + "tail"
	if string(f.dur) != want || f.dropped {
		t.Fatalf("durable len %d (head %q) dropped %v, want the whole page, pages %q", len(f.dur), f.dur[:min(8, len(f.dur))], f.dropped, pagePattern(string(f.dur)))
	}
	fs.Crash()
	if got := fs.Dump()["a"]; got != want {
		t.Fatalf("after crash: len %d, want the record intact (len %d), pages %q", len(got), len(want), pagePattern(got))
	}
}

// A write in another page leaves the dropped page dropped: its bytes stay
// a hole of zeros.
func TestFsyncErrLinuxOtherPage(t *testing.T) {
	fs, fail := failingFS(Mode{FsyncErr: FsyncErrLinux})
	f := mustOpen(t, fs, "a", create)
	fs.Sync(fs.Root())
	fs.WriteAt(f, []byte("record"), 0)
	*fail = true
	fs.Sync(f)
	fs.WriteAt(f, []byte("tail"), 4096) // page 1
	if _, e := fs.Sync(f); e != OK {
		t.Fatal(e)
	}
	want := string(make([]byte, 4096)) + "tail"
	if string(f.dur) != want || !f.dropped {
		t.Fatalf("durable len %d head %q dropped %v, pages %q", len(f.dur), f.dur[:8], f.dropped, pagePattern(string(f.dur)))
	}
	fs.WriteAt(f, []byte("R"), 5) // page 0 again: the record persists
	fs.Sync(f)
	if string(f.dur[:6]) != "recorR" || f.dropped {
		t.Fatalf("durable head %q dropped %v", f.dur[:6], f.dropped)
	}
}

// With a page the size of a sector (PageSize 4, SectorSize 4) the model is
// sector-granular: after a dropped append, a later write and fsync persist
// only the new sector, the dropped range is a hole of zeros, and rewriting
// a dropped sector persists it.
func TestFsyncErrLinuxLaterWriteSmallPages(t *testing.T) {
	fs, fail := failingFS(Mode{FsyncErr: FsyncErrLinux, SectorSize: 4, PageSize: 4})
	f := durableOld(t, fs)               // "old" in sector 0
	fs.WriteAt(f, []byte("ABCDEFGH"), 4) // sectors 1, 2
	*fail = true
	if _, e := fs.Sync(f); e != EIO {
		t.Fatal(e)
	}
	fs.WriteAt(f, []byte("tail"), 12) // sector 3
	if _, e := fs.Sync(f); e != OK {
		t.Fatal(e)
	}
	if want := "old\x00\x00\x00\x00\x00\x00\x00\x00\x00tail"; string(f.dur) != want {
		t.Fatalf("durable %q, want %q", f.dur, want)
	}
	if got := fs.Dump()["a"]; got != "old\x00ABCDEFGHtail" {
		t.Fatalf("page cache %q", got)
	}
	fs.WriteAt(f, []byte("EFGH"), 8) // rewrite sector 2
	fs.Sync(f)
	if want := "old\x00\x00\x00\x00\x00EFGHtail"; string(f.dur) != want {
		t.Fatalf("durable %q, want %q", f.dur, want)
	}
	fs.WriteAt(f, []byte("ABCD"), 4)
	fs.Sync(f)
	if string(f.dur) != "old\x00ABCDEFGHtail" || f.dropped {
		t.Fatalf("durable %q dropped %v", f.dur, f.dropped)
	}
}

// A page size below the sector size, or not a multiple of it, resolves to
// whole sectors.
func TestPageSizeResolved(t *testing.T) {
	for _, c := range []struct {
		ss, ps int
		want   int64
	}{
		{512, 0, 4096}, {512, 4096, 4096}, {512, 100, 512}, {512, 1000, 1024}, {4096, 0, 4096}, {8192, 4096, 8192},
	} {
		fs := newFS(Mode{SectorSize: c.ss, PageSize: c.ps}, 1)
		if got := fs.pageSize(); got != c.want {
			t.Errorf("sector %d page %d: %d, want %d", c.ss, c.ps, got, c.want)
		}
	}
}

// Posix (the default): the failed fsync keeps the data dirty and the
// retry persists it; no error sequence is kept.
func TestFsyncErrPosixUnchanged(t *testing.T) {
	fs, fail := failingFS(Mode{})
	f := durableOld(t, fs)
	fs.WriteAt(f, []byte("new"), 0)
	*fail = true
	if _, e := fs.Sync(f); e != EIO {
		t.Fatal(e)
	}
	if len(f.dirty) != 1 || fs.Stats.FsyncDropped != 0 {
		t.Fatalf("dirty %d dropped %d", len(f.dirty), fs.Stats.FsyncDropped)
	}
	if seq, seen := fs.ErrSeq(f); seq != 0 || seen != 0 {
		t.Fatalf("errseq %d/%d under posix", seq, seen)
	}
	if _, e := fs.Sync(f); e != OK {
		t.Fatal(e)
	}
	fs.Crash()
	if got := fs.Dump()["a"]; got != "new" {
		t.Fatalf("retry did not persist: %q", got)
	}
}

// A failed directory fsync leaves the journal as it was under every model,
// and keeps no error sequence.
func TestFsyncErrDirUnchanged(t *testing.T) {
	for _, m := range []FsyncErrMode{FsyncErrPosix, FsyncErrLinux} {
		fs, fail := failingFS(Mode{FsyncErr: m})
		mustOpen(t, fs, "x", create)
		*fail = true
		if _, e := fs.Sync(fs.Root()); e != EIO {
			t.Fatal(e)
		}
		if len(fs.journal) != 1 {
			t.Fatalf("%v: journal %d ops", m, len(fs.journal))
		}
		if seq, _ := fs.ErrSeq(fs.Root()); seq != 0 {
			t.Fatalf("%v: dir errseq %d", m, seq)
		}
		if _, e := fs.Sync(fs.Root()); e != OK {
			t.Fatal(e)
		}
		fs.Crash()
		if _, ok := fs.Dump()["x"]; !ok {
			t.Fatalf("%v: retried dir fsync did not commit", m)
		}
	}
}

// The error sequence: each failed fsync advances seq, ErrSeen records what
// was reported, a clone copies both, a crash (power loss) resets both, and
// without a crash (a kill) they stay.
func TestErrseqCounters(t *testing.T) {
	fs, fail := failingFS(Mode{FsyncErr: FsyncErrLinux})
	f := durableOld(t, fs)
	check := func(what string, wseq, wseen uint64) {
		t.Helper()
		if seq, seen := fs.ErrSeq(f); seq != wseq || seen != wseen {
			t.Fatalf("%s: errseq %d/%d, want %d/%d", what, seq, seen, wseq, wseen)
		}
	}
	check("fresh", 0, 0)
	*fail = true
	fs.Sync(f)
	check("first EIO", 1, 0)
	fs.ErrSeen(f, 1)
	check("reported", 1, 1)
	fs.ErrSeen(f, 0) // never moves back
	check("stale report", 1, 1)
	fs.WriteAt(f, []byte("x"), 0)
	*fail = true
	fs.Sync(f)
	check("second EIO", 2, 1)
	fs.Sync(f) // a clean fsync does not touch it
	check("clean fsync", 2, 1)
	c, ino := fs.Clone(rand.New(rand.NewPCG(1, 2)))
	if seq, seen := c.ErrSeq(ino(f)); seq != 2 || seen != 1 {
		t.Fatalf("clone: %d/%d", seq, seen)
	}
	check("kill (no crash)", 2, 1)
	fs.Crash()
	f, _ = fs.Lookup(fs.Root(), "a")
	check("after power loss", 0, 0)
}

// A Linux model draws nothing more than Posix: the same op script with
// drawn EIOs consumes the same number of values from the stream.
func TestFsyncErrDrawsNothing(t *testing.T) {
	run := func(m FsyncErrMode) (draws int, eios int) {
		src := &countSrc{src: rand.NewPCG(3, 9)}
		fs := New(Mode{EIOProb: 0.3, LostFsyncProb: 0.2, FsyncErr: m}, rand.New(src))
		f, e := fs.Open(fs.Root(), "a", create)
		for e != OK {
			f, e = fs.Open(fs.Root(), "a", create)
		}
		for i := 0; i < 200; i++ {
			fs.WriteAt(f, []byte("0123456789"), int64(i*300))
			fs.Sync(f)
			fs.Sync(f)
		}
		return src.n, fs.Stats.EIOs
	}
	pd, pe := run(FsyncErrPosix)
	for _, m := range []FsyncErrMode{FsyncErrLinux} {
		if d, e := run(m); d != pd || e != pe {
			t.Fatalf("%v: %d draws %d EIOs, posix %d %d", m, d, e, pd, pe)
		}
	}
	if pe == 0 {
		t.Fatal("no EIO drawn: the script tests nothing")
	}
}

// SetMode switches the model on and off (the host's fault window).
func TestSetModeFsyncErr(t *testing.T) {
	fs := newFS(Mode{Torn: true}, 1)
	fs.SetMode(Mode{FsyncErr: FsyncErrLinux})
	if m := fs.Mode(); m.FsyncErr != FsyncErrLinux || !m.Torn {
		t.Fatalf("mode %+v", m)
	}
	fs.SetMode(Mode{})
	if fs.Mode().FsyncErr != FsyncErrPosix {
		t.Fatal("not restored")
	}
}

func TestParseFsyncErr(t *testing.T) {
	for _, m := range []FsyncErrMode{FsyncErrPosix, FsyncErrLinux} {
		if got, err := ParseFsyncErr(m.String()); err != nil || got != m {
			t.Fatalf("%v: %v %v", m, got, err)
		}
	}
	if got, err := ParseFsyncErr("btrfs"); err != nil || got != FsyncErrLinux {
		t.Fatalf("btrfs: %v %v, want the linux alias", got, err)
	}
	if got := FsyncErrMode(2).String(); got != "FsyncErrMode(2)" {
		t.Fatalf("an unknown mode prints %q", got)
	}
	if _, err := ParseFsyncErr("ext4"); err == nil {
		t.Fatal("ext4 parsed")
	}
}

// The size-after-EIO cells (the research notes,
// Results and Verdicts: Linux 6.18.60 and 7.2.15, ext4 and btrfs, 5 of 5
// reps). Every cell starts from failedAppend: 4096 B of 'A' durable, then
// 4096 B of 'B' appended whose fsync got EIO.
var (
	pageA = bytes.Repeat([]byte("A"), 4096)
	pageB = bytes.Repeat([]byte("B"), 4096)
	pageC = bytes.Repeat([]byte("C"), 4096)
	pageZ = make([]byte, 4096)
)

// linuxFsyncErrNames are the -fsyncerr names that drop a failed writeback:
// "linux" and "btrfs" (an alias of linux since the probe), each parsed as
// the flag parses it (fsyncErrMode).
var linuxFsyncErrNames = []string{"linux", "btrfs"}

// fsyncErrMode parses an -fsyncerr name, as the flag does.
func fsyncErrMode(t *testing.T, name string) FsyncErrMode {
	t.Helper()
	m, err := ParseFsyncErr(name)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// failedAppend makes pageA durable in file a (data and entry), appends
// pageB and fails its fsync with EIO.
func failedAppend(t *testing.T, fs *FS, fail *bool) *Inode {
	t.Helper()
	f := mustOpen(t, fs, "a", create)
	fs.WriteAt(f, pageA, 0)
	if _, e := fs.Sync(f); e != OK {
		t.Fatal(e)
	}
	if _, e := fs.Sync(fs.Root()); e != OK {
		t.Fatal(e)
	}
	fs.WriteAt(f, pageB, 4096)
	*fail = true
	if _, e := fs.Sync(f); e != EIO {
		t.Fatalf("fsync of the append: %v, want EIO", e)
	}
	return f
}

// fsyncErrModes enumerates the modes String names: every uint8 whose String
// is a name rather than the FsyncErrMode(N) fallback. A const String does not
// name is missed here; declaredFsyncErrModes counts the consts instead.
func fsyncErrModes() []FsyncErrMode {
	var modes []FsyncErrMode
	for v := 0; v < 256; v++ {
		if m := FsyncErrMode(v); !strings.HasPrefix(m.String(), "FsyncErrMode(") {
			modes = append(modes, m)
		}
	}
	return modes
}

// declaredFsyncErrModes counts the names in disk.go's const block typed
// FsyncErrMode, so a const added without a String case is seen.
func declaredFsyncErrModes(t *testing.T) int {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "disk.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST || len(g.Specs) == 0 {
			continue
		}
		if v, ok := g.Specs[0].(*ast.ValueSpec); !ok || !isIdent(v.Type, "FsyncErrMode") {
			continue
		}
		for _, sp := range g.Specs {
			n += len(sp.(*ast.ValueSpec).Names)
		}
	}
	if n == 0 {
		t.Fatal("disk.go: no const block typed FsyncErrMode")
	}
	return n
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

// TestFsyncErrNamesRoundTrip ties String, fsyncErrNames, ParseFsyncErr and
// the text marshalling together, so a mode without a name, a name without a
// mode, a moved alias or a second name for a mode fails here.
func TestFsyncErrNamesRoundTrip(t *testing.T) {
	modes := fsyncErrModes()
	if n := declaredFsyncErrModes(t); len(modes) != n {
		t.Fatalf("String names %d modes (%v); disk.go declares %d FsyncErrMode consts", len(modes), modes, n)
	}
	for i, m := range modes {
		if m != FsyncErrMode(i) {
			t.Fatalf("named modes %v; want 0..%d in order (the consts are an iota run)", modes, len(modes)-1)
		}
	}
	canonical := make(map[FsyncErrMode]string, len(modes))
	for _, m := range modes {
		s := m.String()
		back, err := ParseFsyncErr(s)
		if err != nil || back != m {
			t.Fatalf("String %q parses to %v, %v; want %v", s, back, err, m)
		}
		text, err := m.MarshalText()
		if err != nil || string(text) != s {
			t.Fatalf("MarshalText of mode %d: %q, %v; want %q", uint8(m), text, err, s)
		}
		var um FsyncErrMode
		if err := um.UnmarshalText(text); err != nil || um != m {
			t.Fatalf("UnmarshalText(%q) gives mode %d, %v; want %d", text, uint8(um), err, uint8(m))
		}
		canonical[m] = s
	}
	selfNamed := make(map[FsyncErrMode]int, len(modes))
	var aliases []string
	for _, n := range fsyncErrNames {
		got, err := ParseFsyncErr(n.name)
		if err != nil || got != n.mode {
			t.Fatalf("listed name %q parses to %v, %v; want %v", n.name, got, err, n.mode)
		}
		if canonical[n.mode] == n.name {
			selfNamed[n.mode]++
			continue
		}
		aliases = append(aliases, n.name)
	}
	for _, m := range modes {
		if selfNamed[m] != 1 {
			t.Fatalf("mode %d has %d names equal to its String %q; want 1", uint8(m), selfNamed[m], m.String())
		}
	}
	slices.Sort(aliases)
	// The alias set and what each alias parses to, as the parse doc states.
	wantAlias := map[string]FsyncErrMode{"btrfs": FsyncErrLinux}
	if len(aliases) != len(wantAlias) {
		t.Fatalf("alias names %q; want [btrfs]", aliases)
	}
	for _, name := range aliases {
		want, ok := wantAlias[name]
		if !ok {
			t.Fatalf("alias name %q not in [btrfs]", name)
		}
		if got := fsyncErrMode(t, name); got != want {
			t.Fatalf("alias %q parses to %v; want %v", name, got, want)
		}
	}
}

func cat(b ...[]byte) string { return string(bytes.Join(b, nil)) }

// A retried fsync after a failed append returns OK and persists the
// in-memory size, with zeros over the dropped bytes: a crash gives 8192 B,
// "A" then zeros (probe: noc/crash 8192 AZ). The page cache still differs
// from durable state, so the file stays dropped.
func TestFsyncErrRetryPersistsSize(t *testing.T) {
	for _, name := range linuxFsyncErrNames {
		fs, fail := failingFS(Mode{FsyncErr: fsyncErrMode(t, name)})
		f := failedAppend(t, fs, fail)
		if _, e := fs.Sync(f); e != OK {
			t.Fatalf("%s: retry %v", name, e)
		}
		if string(f.dur) != cat(pageA, pageZ) || !f.dropped {
			t.Fatalf("%s: after the retry durable len %d, want 8192 (A, zeros); dropped %v, pages %q", name, len(f.dur), f.dropped, pagePattern(string(f.dur)))
		}
		fs.Crash()
		if got := fs.Dump()["a"]; got != cat(pageA, pageZ) {
			t.Fatalf("%s: after crash len %d, want 8192 (A, zeros), pages %q", name, len(got), pagePattern(got))
		}
	}
}

// pagePattern prints got as one rune per 4096-byte page: "A", "B" or "0"
// when the page is all that fill byte, "?" otherwise, so a failure shows
// the shape ("A0" = A then zeros).
func pagePattern(got string) string {
	var sb strings.Builder
	for i := 0; i < len(got); i += 4096 {
		page := got[i:min(i+4096, len(got))]
		switch {
		case page == string(pageA):
			sb.WriteByte('A')
		case page == string(pageB):
			sb.WriteByte('B')
		case page == string(pageZ):
			sb.WriteByte('0')
		default:
			sb.WriteByte('?')
		}
	}
	return sb.String()
}

// A replacing rename after a failed append, with no retry, carries the
// in-memory size into the target: ext4's auto_da_alloc starts writeback of
// the source at the rename (C52), and a writeback after the error persists
// the size with zeros over the dropped page, as the 30 s timer does (D5 gap
// (b)). So a crash after the dir fsync gives b 8192 B, A then zeros. The
// old size cap at this caller would give 4096 B.
func TestFsyncErrRenameAfterEIOCarriesSize(t *testing.T) {
	modes := map[string]Mode{
		"ordered": {FsyncErr: FsyncErrLinux, Torn: true, TornProfile: TornOrdered},
		"ext4":    {FsyncErr: FsyncErrLinux, FS: FSExt4},
	}
	for name, m := range modes {
		fs, fail := failingFS(m)
		b := mustOpen(t, fs, "b", create)
		fs.WriteAt(b, []byte("old"), 0)
		if _, e := fs.Sync(b); e != OK {
			t.Fatalf("%s: fsync b %v", name, e)
		}
		failedAppend(t, fs, fail)
		if e := fs.Rename(fs.Root(), "a", fs.Root(), "b"); e != OK {
			t.Fatalf("%s: rename %v", name, e)
		}
		if _, e := fs.Sync(fs.Root()); e != OK {
			t.Fatalf("%s: dir fsync %v", name, e)
		}
		fs.Crash()
		if got := fs.Dump()["b"]; got != cat(pageA, pageZ) {
			t.Fatalf("%s: after crash b len %d pages %q, want 8192 (A, zeros)", name, len(got), pagePattern(got))
		}
	}
}

// With no retry a crash keeps the durable 4096 B "A" (probe: nor/crash
// 4096 A): the control for the retry cell.
func TestFsyncErrNoRetryCrash(t *testing.T) {
	for _, name := range linuxFsyncErrNames {
		fs, fail := failingFS(Mode{FsyncErr: fsyncErrMode(t, name)})
		failedAppend(t, fs, fail)
		fs.Crash()
		if got := fs.Dump()["a"]; got != string(pageA) {
			t.Fatalf("%s: after crash len %d, want 4096 (A), pages %q", name, len(got), pagePattern(got))
		}
	}
}

// The page cache does not revert on a failed fsync, under linux nor under
// the btrfs alias (probe Verdicts: content revert FALSE, size revert
// FALSE): the size stays 8192 and a read returns the new bytes. "btrfs"
// parses to linux and prints as linux, in a disk model name too.
func TestFsyncErrNoRevert(t *testing.T) {
	for _, name := range linuxFsyncErrNames {
		fs, fail := failingFS(Mode{FsyncErr: fsyncErrMode(t, name)})
		f := failedAppend(t, fs, fail)
		if got := fs.Dump()["a"]; got != cat(pageA, pageB) || fs.Size(f) != 8192 {
			t.Fatalf("%s: after EIO len %d size %d, want the page cache AB, pages %q", name, len(got), fs.Size(f), pagePattern(got))
		}
		buf := make([]byte, 4096)
		if n, e := fs.ReadAt(f, buf, 4096); e != OK || n != 4096 || !bytes.Equal(buf, pageB) {
			t.Fatalf("%s: read at 4096: %d %v", name, n, e)
		}
	}
	if m := fsyncErrMode(t, "btrfs"); m != FsyncErrLinux || m.String() != "linux" {
		t.Fatalf("btrfs parsed as %v", m)
	}
	if mo, err := ParseModel("ext4+btrfs"); err != nil || mo != Linux {
		t.Fatalf("ext4+btrfs: %+v %v", mo, err)
	}
}

// An O_APPEND write after the failed fsync lands at the in-memory size,
// 8192, and a successful fsync then persists A, zeros, C (probe: full/err
// 12288 AZC).
func TestFsyncErrAppendAfterEIO(t *testing.T) {
	for _, name := range linuxFsyncErrNames {
		fs, fail := failingFS(Mode{FsyncErr: fsyncErrMode(t, name)})
		f := failedAppend(t, fs, fail)
		off := fs.Size(f) // the O_APPEND position
		if off != 8192 {
			t.Fatalf("%s: append lands at %d, want 8192", name, off)
		}
		fs.WriteAt(f, pageC, off)
		if _, e := fs.Sync(f); e != OK {
			t.Fatalf("%s: fsync %v", name, e)
		}
		fs.Crash()
		if got := fs.Dump()["a"]; got != cat(pageA, pageZ, pageC) {
			t.Fatalf("%s: after crash len %d, want 12288 (A, zeros, C), pages %q", name, len(got), pagePattern(got))
		}
	}
}

// A torn crash after the retry gives what a plain one does, 8192 B, A then
// zeros, on every seed. No tear runs for the file at all: the retry left
// nothing dirty and the durable size equal to the current one, so Crash
// skips it (and draws nothing for it).
func TestFsyncErrRetryTornCrash(t *testing.T) {
	for _, prof := range []TornProfileMode{TornOrdered, TornPosix} {
		for _, name := range linuxFsyncErrNames {
			for seed := uint64(1); seed <= 20; seed++ {
				fs, fail := failingFSSeed(Mode{FsyncErr: fsyncErrMode(t, name), Torn: true, TornProfile: prof}, seed)
				f := failedAppend(t, fs, fail)
				if _, e := fs.Sync(f); e != OK {
					t.Fatalf("%v %s seed %d: retry %v", prof, name, seed, e)
				}
				fs.Crash()
				if got := fs.Dump()["a"]; got != cat(pageA, pageZ) {
					t.Fatalf("%v %s seed %d: after torn crash len %d, want 8192 (A, zeros), pages %q", prof, name, seed, len(got), pagePattern(got))
				}
			}
		}
	}
}

// A shrink after the failed append still persists: a truncate to 2048, a
// successful fsync and a crash keep the first 2048 B of A.
func TestFsyncErrRetryAfterShrink(t *testing.T) {
	for _, name := range linuxFsyncErrNames {
		fs, fail := failingFS(Mode{FsyncErr: fsyncErrMode(t, name)})
		f := failedAppend(t, fs, fail)
		if e := fs.Truncate(f, 2048); e != OK {
			t.Fatal(e)
		}
		if _, e := fs.Sync(f); e != OK {
			t.Fatalf("%s: fsync %v", name, e)
		}
		fs.Crash()
		if got := fs.Dump()["a"]; got != string(pageA[:2048]) {
			t.Fatalf("%s: after crash len %d, want 2048 (A), pages %q", name, len(got), pagePattern(got))
		}
	}
}
