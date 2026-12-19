package host

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// diskPathHarness holds one minimal single-node Sim for driving the host's
// disk-fault trace sites directly with no wasm guest.
type diskPathHarness struct {
	sim  *Sim     // minimal Sim capturing trace lines and injected disk faults
	node *node    // node n0.0 backed by fs
	mod  stubMod  // stub api.Module resolving to node
	fs   *disk.FS // node's simulated filesystem
}

// newDiskPathHarness creates a fresh single-node harness with mode m.
func newDiskPathHarness(m disk.Mode) *diskPathHarness {
	fs := disk.New(m, rand.New(rand.NewPCG(1, 2)))
	s := &Sim{
		disks: []*disk.FS{fs},
	}
	n := &node{
		sim:  s,
		id:   0,
		name: "n0.0",
		fs:   fs,
		fds:  map[int32]*fdEntry{preopenFD: {f: &fileFD{in: fs.Root()}}},
	}
	s.nodes = []*node{n}
	s.byName = map[string]*node{n.name: n}
	return &diskPathHarness{
		sim:  s,
		node: n,
		mod:  stubMod{name: n.name, mem: stubMem{b: make([]byte, 4096)}},
		fs:   fs,
	}
}

// resetTrace clears the harness's trace buffer and recorded disk faults.
func (h *diskPathHarness) resetTrace() {
	h.sim.trace.Reset()
	h.sim.diskFaults = nil
}

// openFD installs file descriptor 4 for in on the harness node and then
// runs pc's after-open hook, so a fault traced later must name the inode's
// path at that time, not the one it had when the descriptor was made.
func (h *diskPathHarness) openFD(t *testing.T, pc pathCase, in *disk.Inode) {
	t.Helper()
	h.node.fds[4] = &fdEntry{f: newFileFD(h.node, in, 0)}
	if pc.afterOpen != nil {
		pc.afterOpen(t, h.fs)
	}
}

// traceMessages parses every traced line from h and returns its host message
// text (the part after the who column).
func (h *diskPathHarness) traceMessages(t *testing.T) []string {
	t.Helper()
	var msgs []string
	for _, raw := range strings.Split(strings.TrimSuffix(h.sim.trace.String(), "\n"), "\n") {
		if raw == "" {
			continue
		}
		l := trace.Parse(raw)
		if l.Kind != trace.Host {
			t.Fatalf("expected host trace line, got %v: %q", l.Kind, raw)
		}
		msgs = append(msgs, l.Msg)
	}
	return msgs
}

// assertDiskLine checks that h emitted exactly one host line equal to wantMsg,
// that disk.IsFaultTrace/IsErrorTrace classify it as expected, and that
// trace.CutPath recovers wantPath from its trailing path= token.
func (h *diskPathHarness) assertDiskLine(t *testing.T, wantMsg, wantPath string, wantErr, checkInjected bool) {
	t.Helper()
	msgs := h.traceMessages(t)
	if len(msgs) != 1 {
		t.Fatalf("got %d trace lines %q, want 1 (%q)", len(msgs), msgs, wantMsg)
	}
	got := msgs[0]
	if got != wantMsg {
		t.Fatalf("trace = %q, want %q", got, wantMsg)
	}
	if !disk.IsFaultTrace(got) {
		t.Fatalf("disk.IsFaultTrace(%q) = false, want true", got)
	}
	if disk.IsErrorTrace(got) != wantErr {
		t.Fatalf("disk.IsErrorTrace(%q) = %v, want %v", got, !wantErr, wantErr)
	}
	wantTok := trace.FormatPath(wantPath)
	i := strings.LastIndex(got, " path=")
	if i < 0 {
		t.Fatalf("trace %q lacks path= token", got)
	}
	p, rest, ok := trace.CutPath(got[i+len(" path="):])
	if !ok || rest != "" || p != wantPath {
		t.Fatalf("CutPath(%q) = (%q, %q, %v), want (%q, \"\", true)", got[i+len(" path="):], p, rest, ok, wantPath)
	}
	if checkInjected {
		if len(h.sim.diskFaults) != 1 {
			t.Fatalf("diskFaults = %v, want 1 entry", h.sim.diskFaults)
		}
		if !strings.HasSuffix(h.sim.diskFaults[0].What, " path="+wantTok) {
			t.Fatalf("InjectedFault.What = %q, want suffix %q", h.sim.diskFaults[0].What, " path="+wantTok)
		}
	}
}

// pathCase describes one inode lifecycle / path-shape cell.
type pathCase struct {
	name      string                                      // subtest name
	setup     func(t *testing.T, fs *disk.FS) *disk.Inode // creates and positions the inode on fs
	afterOpen func(t *testing.T, fs *disk.FS)             // runs once the inode is open or mapped: a rename the fault line must follow (nil: nothing)
	wantPath  string                                      // expected raw path from fs.Path(in)
}

func filePathCases() []pathCase {
	return []pathCase{
		{
			name: "linked",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				if e := fs.Mkdir(fs.Root(), "data"); e != disk.OK {
					t.Fatalf("Mkdir: %v", e)
				}
				d, _ := fs.Lookup(fs.Root(), "data")
				in, e := fs.Open(d, "f.db", disk.OpenFlags{Create: true, Write: true})
				if e != disk.OK {
					t.Fatalf("Open: %v", e)
				}
				fs.WriteAt(in, []byte("hello world"), 0)
				return in
			},
			wantPath: "data/f.db",
		},
		{
			name: "renamed",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				if e := fs.Mkdir(fs.Root(), "data"); e != disk.OK {
					t.Fatalf("Mkdir: %v", e)
				}
				d, _ := fs.Lookup(fs.Root(), "data")
				in, e := fs.Open(d, "old.db", disk.OpenFlags{Create: true, Write: true})
				if e != disk.OK {
					t.Fatalf("Open: %v", e)
				}
				fs.WriteAt(in, []byte("hello world"), 0)
				if e := fs.Rename(d, "old.db", d, "new.db"); e != disk.OK {
					t.Fatalf("Rename: %v", e)
				}
				return in
			},
			wantPath: "data/new.db",
		},
		{
			// The path is read when the fault is traced, not when the file
			// was opened: a rename after the open shows the new name.
			name: "renamed-after-open",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				if e := fs.Mkdir(fs.Root(), "data"); e != disk.OK {
					t.Fatalf("Mkdir: %v", e)
				}
				d, _ := fs.Lookup(fs.Root(), "data")
				in, e := fs.Open(d, "old.db", disk.OpenFlags{Create: true, Write: true})
				if e != disk.OK {
					t.Fatalf("Open: %v", e)
				}
				fs.WriteAt(in, []byte("hello world"), 0)
				return in
			},
			afterOpen: func(t *testing.T, fs *disk.FS) {
				t.Helper()
				d, _ := fs.Lookup(fs.Root(), "data")
				if e := fs.Rename(d, "old.db", d, "new.db"); e != disk.OK {
					t.Fatalf("Rename: %v", e)
				}
			},
			wantPath: "data/new.db",
		},
		{
			// The parent directory is renamed after the open: the child's
			// live path follows it.
			name: "parent-renamed-after-open",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				if e := fs.Mkdir(fs.Root(), "data"); e != disk.OK {
					t.Fatalf("Mkdir: %v", e)
				}
				d, _ := fs.Lookup(fs.Root(), "data")
				in, e := fs.Open(d, "f.db", disk.OpenFlags{Create: true, Write: true})
				if e != disk.OK {
					t.Fatalf("Open: %v", e)
				}
				fs.WriteAt(in, []byte("hello world"), 0)
				return in
			},
			afterOpen: func(t *testing.T, fs *disk.FS) {
				t.Helper()
				if e := fs.Rename(fs.Root(), "data", fs.Root(), "data2"); e != disk.OK {
					t.Fatalf("Rename: %v", e)
				}
			},
			wantPath: "data2/f.db",
		},
		{
			name: "unlinked-while-open",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				if e := fs.Mkdir(fs.Root(), "data"); e != disk.OK {
					t.Fatalf("Mkdir: %v", e)
				}
				d, _ := fs.Lookup(fs.Root(), "data")
				in, e := fs.Open(d, "gone.db", disk.OpenFlags{Create: true, Write: true})
				if e != disk.OK {
					t.Fatalf("Open: %v", e)
				}
				fs.WriteAt(in, []byte("hello world"), 0)
				if e := fs.Unlink(d, "gone.db"); e != disk.OK {
					t.Fatalf("Unlink: %v", e)
				}
				return in
			},
			wantPath: "data/gone.db",
		},
		{
			name: "unlinked-no-path",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				in, e := fs.Open(fs.Root(), "ephemeral.db", disk.OpenFlags{Create: true, Write: true})
				if e != disk.OK {
					t.Fatalf("Open: %v", e)
				}
				fs.WriteAt(in, []byte("hello world"), 0)
				fs.Unlink(fs.Root(), "ephemeral.db")
				// Crash clears unlinkedPath, yielding an unreachable inode with empty FS.Path.
				fs.Crash()
				return in
			},
			wantPath: "",
		},
		{
			name: "space-in-name",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				if e := fs.Mkdir(fs.Root(), "dir"); e != disk.OK {
					t.Fatalf("Mkdir: %v", e)
				}
				d, _ := fs.Lookup(fs.Root(), "dir")
				in, e := fs.Open(d, "my log 1.db", disk.OpenFlags{Create: true, Write: true})
				if e != disk.OK {
					t.Fatalf("Open: %v", e)
				}
				fs.WriteAt(in, []byte("hello world"), 0)
				return in
			},
			wantPath: "dir/my log 1.db",
		},
		{
			name: "quote-in-name",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				in, e := fs.Open(fs.Root(), `a"b.db`, disk.OpenFlags{Create: true, Write: true})
				if e != disk.OK {
					t.Fatalf("Open: %v", e)
				}
				fs.WriteAt(in, []byte("hello world"), 0)
				return in
			},
			wantPath: `a"b.db`,
		},
		{
			name: "keyword-in-name",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				in, e := fs.Open(fs.Root(), "fake until LOST", disk.OpenFlags{Create: true, Write: true})
				if e != disk.OK {
					t.Fatalf("Open: %v", e)
				}
				fs.WriteAt(in, []byte("hello world"), 0)
				return in
			},
			wantPath: "fake until LOST",
		},
	}
}

func dirPathCases() []pathCase {
	return []pathCase{
		{
			name: "root",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				return fs.Root()
			},
			wantPath: "/",
		},
		{
			name: "linked-dir",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				if e := fs.Mkdir(fs.Root(), "sub"); e != disk.OK {
					t.Fatalf("Mkdir: %v", e)
				}
				d, _ := fs.Lookup(fs.Root(), "sub")
				return d
			},
			wantPath: "sub",
		},
		{
			name: "renamed-dir",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				if e := fs.Mkdir(fs.Root(), "olddir"); e != disk.OK {
					t.Fatalf("Mkdir: %v", e)
				}
				d, _ := fs.Lookup(fs.Root(), "olddir")
				if e := fs.Rename(fs.Root(), "olddir", fs.Root(), "newdir"); e != disk.OK {
					t.Fatalf("Rename: %v", e)
				}
				return d
			},
			wantPath: "newdir",
		},
		{
			name: "unlinked-dir",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				if e := fs.Mkdir(fs.Root(), "gone"); e != disk.OK {
					t.Fatalf("Mkdir: %v", e)
				}
				d, _ := fs.Lookup(fs.Root(), "gone")
				if e := fs.Rmdir(fs.Root(), "gone"); e != disk.OK {
					t.Fatalf("Rmdir: %v", e)
				}
				return d
			},
			wantPath: "gone",
		},
		{
			name: "space-dir",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				if e := fs.Mkdir(fs.Root(), "my dir"); e != disk.OK {
					t.Fatalf("Mkdir: %v", e)
				}
				d, _ := fs.Lookup(fs.Root(), "my dir")
				return d
			},
			wantPath: "my dir",
		},
		{
			// Crash clears the directory's last live path: an open handle to
			// it has no path at all, so the line carries the quoted empty token.
			name: "unlinked-dir-no-path",
			setup: func(t *testing.T, fs *disk.FS) *disk.Inode {
				t.Helper()
				if e := fs.Mkdir(fs.Root(), "gone"); e != disk.OK {
					t.Fatalf("Mkdir: %v", e)
				}
				d, _ := fs.Lookup(fs.Root(), "gone")
				if e := fs.Rmdir(fs.Root(), "gone"); e != disk.OK {
					t.Fatalf("Rmdir: %v", e)
				}
				fs.Crash()
				return d
			},
			wantPath: "",
		},
	}
}

// TestDiskErrorTracePaths covers every host disk-fault and BAD RANGE emission
// site across linked, renamed (before and after the open, and through a parent
// directory), unlinked-while-open, empty-path, space-in-name, quote-in-name,
// and keyword-in-name cells: each of the 12 sites emits with a path and with
// a path that needs quoting, and the 11 inode sites also with no path (a
// BAD RANGE on an inode without a live path is refused before a range exists).
func TestDiskErrorTracePaths(t *testing.T) {
	ctx := context.Background()

	// 1. readdir (derr under shutdown EIO) over directory cells.
	t.Run("readdir", func(t *testing.T) {
		for _, pc := range dirPathCases() {
			t.Run(pc.name, func(t *testing.T) {
				h := newDiskPathHarness(disk.Mode{})
				dir := pc.setup(t, h.fs)
				h.node.fds[4] = &fdEntry{f: newFileFD(h.node, dir, 0)}
				h.fs.SetShutdown(true)
				st := []uint64{4, 0, 64, 0, 128}
				h.sim.fdReaddir(ctx, h.mod, st)
				if st[0] != uint64(disk.EIO) {
					t.Fatalf("fdReaddir errno = %d, want EIO", st[0])
				}
				want := fmt.Sprintf("disk: EIO readdir ino=%d path=%s", dir.Ino, trace.FormatPath(pc.wantPath))
				h.assertDiskLine(t, want, pc.wantPath, true, false)
			})
		}
	})

	// 2. All regular-file derr sites + TraceFsyncLost + TraceFsyncPendingEIO + mangosimMsync.
	for _, pc := range filePathCases() {
		t.Run(pc.name, func(t *testing.T) {
			tok := trace.FormatPath(pc.wantPath)

			t.Run("fstat-EIO", func(t *testing.T) {
				h := newDiskPathHarness(disk.Mode{})
				in := pc.setup(t, h.fs)
				h.openFD(t, pc, in)
				h.fs.SetShutdown(true)
				st := []uint64{4, 0}
				h.sim.fdFilestatGet(ctx, h.mod, st)
				if st[0] != uint64(disk.EIO) {
					t.Fatalf("fdFilestatGet errno = %d, want EIO", st[0])
				}
				h.assertDiskLine(t, fmt.Sprintf("disk: EIO fstat ino=%d path=%s", in.Ino, tok), pc.wantPath, true, false)
			})

			t.Run("seek-EIO", func(t *testing.T) {
				h := newDiskPathHarness(disk.Mode{})
				in := pc.setup(t, h.fs)
				h.openFD(t, pc, in)
				h.fs.SetShutdown(true)
				st := []uint64{4, 0, 0, 0}
				h.sim.fdSeek(ctx, h.mod, st)
				if st[0] != uint64(disk.EIO) {
					t.Fatalf("fdSeek errno = %d, want EIO", st[0])
				}
				h.assertDiskLine(t, fmt.Sprintf("disk: EIO seek ino=%d path=%s", in.Ino, tok), pc.wantPath, true, false)
			})

			t.Run("read-EIO", func(t *testing.T) {
				h := newDiskPathHarness(disk.Mode{})
				in := pc.setup(t, h.fs)
				f := newFileFD(h.node, in, 0)
				if pc.afterOpen != nil {
					pc.afterOpen(t, h.fs)
				}
				h.fs.SetShutdown(true)
				_, we := h.sim.fileRead(h.node, f, [][]byte{make([]byte, 4)}, 0, false)
				if we != uint32(disk.EIO) {
					t.Fatalf("fileRead errno = %d, want EIO", we)
				}
				h.assertDiskLine(t, fmt.Sprintf("disk: EIO read ino=%d off=0 path=%s", in.Ino, tok), pc.wantPath, true, false)
			})

			for _, ec := range []struct {
				name   string         // subtest label
				setup  func(*disk.FS) // triggers the errno
				want   disk.Errno     // expected WASI errno
				word   string         // trace errno word
				inject bool           // true when injected via Hook (recorded in diskFaults)
			}{
				{"write-EIO", func(fs *disk.FS) {
					fs.Hook = func(disk.Errno, bool, bool) disk.Errno { return disk.EIO }
				}, disk.EIO, "EIO", true},
				{"write-ENOSPC", func(fs *disk.FS) {
					fs.Hook = func(disk.Errno, bool, bool) disk.Errno { return disk.ENOSPC }
				}, disk.ENOSPC, "ENOSPC", true},
				{"write-EROFS", func(fs *disk.FS) {
					fs.SetReadonly(true)
				}, disk.EROFS, "EROFS", false},
			} {
				t.Run(ec.name, func(t *testing.T) {
					h := newDiskPathHarness(disk.Mode{})
					in := pc.setup(t, h.fs)
					f := newFileFD(h.node, in, 0)
					if pc.afterOpen != nil {
						pc.afterOpen(t, h.fs)
					}
					ec.setup(h.fs)
					landed, we := h.sim.fileWrite(h.node, f, [][]byte{[]byte("abcd")}, 8192, false)
					if we != uint32(ec.want) {
						t.Fatalf("fileWrite errno = %d, want %d", we, ec.want)
					}
					want := fmt.Sprintf("disk: %s write ino=%d off=8192 len=4 landed=%d path=%s", ec.word, in.Ino, landed, tok)
					h.assertDiskLine(t, want, pc.wantPath, true, ec.inject)
				})
			}

			for _, ec := range []struct {
				name   string         // subtest label
				setup  func(*disk.FS) // triggers the errno
				want   disk.Errno     // expected WASI errno
				word   string         // trace errno word
				inject bool           // true when injected via Hook
			}{
				{"fsync-EIO", func(fs *disk.FS) {
					fs.Hook = func(disk.Errno, bool, bool) disk.Errno { return disk.EIO }
				}, disk.EIO, "EIO", true},
				{"fsync-EROFS", func(fs *disk.FS) {
					fs.SetReadonly(true)
				}, disk.EROFS, "EROFS", false},
			} {
				t.Run(ec.name, func(t *testing.T) {
					h := newDiskPathHarness(disk.Mode{})
					in := pc.setup(t, h.fs)
					h.openFD(t, pc, in)
					ec.setup(h.fs)
					st := []uint64{4}
					h.sim.fdSync(ctx, h.mod, st)
					if st[0] != uint64(ec.want) {
						t.Fatalf("fdSync errno = %d, want %d", st[0], ec.want)
					}
					want := fmt.Sprintf("disk: %s fsync ino=%d path=%s", ec.word, in.Ino, tok)
					h.assertDiskLine(t, want, pc.wantPath, true, ec.inject)
				})
			}

			for _, ec := range []struct {
				name   string         // subtest label
				setup  func(*disk.FS) // triggers the errno
				want   disk.Errno     // expected WASI errno
				word   string         // trace errno word
				inject bool           // true when injected via Hook
			}{
				{"allocate-EIO", func(fs *disk.FS) {
					fs.Hook = func(disk.Errno, bool, bool) disk.Errno { return disk.EIO }
				}, disk.EIO, "EIO", true},
				{"allocate-ENOSPC", func(fs *disk.FS) {
					fs.Hook = func(disk.Errno, bool, bool) disk.Errno { return disk.ENOSPC }
				}, disk.ENOSPC, "ENOSPC", true},
				{"allocate-EROFS", func(fs *disk.FS) {
					fs.SetReadonly(true)
				}, disk.EROFS, "EROFS", false},
			} {
				t.Run(ec.name, func(t *testing.T) {
					h := newDiskPathHarness(disk.Mode{})
					in := pc.setup(t, h.fs)
					h.openFD(t, pc, in)
					ec.setup(h.fs)
					st := []uint64{4, 0, 8192}
					h.sim.fdAllocate(ctx, h.mod, st)
					if st[0] != uint64(ec.want) {
						t.Fatalf("fdAllocate errno = %d, want %d", st[0], ec.want)
					}
					want := fmt.Sprintf("disk: %s allocate ino=%d off=0 len=8192 path=%s", ec.word, in.Ino, tok)
					h.assertDiskLine(t, want, pc.wantPath, true, ec.inject)
				})
			}

			for _, ec := range []struct {
				name   string         // subtest label
				setup  func(*disk.FS) // triggers the errno
				want   disk.Errno     // expected WASI errno
				word   string         // trace errno word
				inject bool           // true when injected via Hook
			}{
				{"truncate-EIO", func(fs *disk.FS) {
					fs.Hook = func(disk.Errno, bool, bool) disk.Errno { return disk.EIO }
				}, disk.EIO, "EIO", true},
				{"truncate-EROFS", func(fs *disk.FS) {
					fs.SetReadonly(true)
				}, disk.EROFS, "EROFS", false},
			} {
				t.Run(ec.name, func(t *testing.T) {
					h := newDiskPathHarness(disk.Mode{})
					in := pc.setup(t, h.fs)
					h.openFD(t, pc, in)
					ec.setup(h.fs)
					st := []uint64{4, 32}
					h.sim.fdFilestatSetSize(ctx, h.mod, st)
					if st[0] != uint64(ec.want) {
						t.Fatalf("fdFilestatSetSize errno = %d, want %d", st[0], ec.want)
					}
					want := fmt.Sprintf("disk: %s truncate ino=%d size=32 path=%s", ec.word, in.Ino, tok)
					h.assertDiskLine(t, want, pc.wantPath, true, ec.inject)
				})
			}

			for _, ec := range []struct {
				name  string         // subtest label
				setup func(*disk.FS) // triggers the errno
				want  disk.Errno     // expected WASI errno
				word  string         // trace errno word
			}{
				{"futimes-EIO", func(fs *disk.FS) { fs.SetShutdown(true) }, disk.EIO, "EIO"},
				{"futimes-EROFS", func(fs *disk.FS) { fs.SetReadonly(true) }, disk.EROFS, "EROFS"},
			} {
				t.Run(ec.name, func(t *testing.T) {
					h := newDiskPathHarness(disk.Mode{})
					in := pc.setup(t, h.fs)
					h.openFD(t, pc, in)
					ec.setup(h.fs)
					st := []uint64{4, 0, 0, 0}
					h.sim.fdFilestatSetTimes(ctx, h.mod, st)
					if st[0] != uint64(ec.want) {
						t.Fatalf("fdFilestatSetTimes errno = %d, want %d", st[0], ec.want)
					}
					want := fmt.Sprintf("disk: %s futimes ino=%d path=%s", ec.word, in.Ino, tok)
					h.assertDiskLine(t, want, pc.wantPath, true, false)
				})
			}

			t.Run("fsync-LOST", func(t *testing.T) {
				h := newDiskPathHarness(disk.Mode{LostFsyncProb: 1})
				in := pc.setup(t, h.fs)
				h.openFD(t, pc, in)
				st := []uint64{4}
				h.sim.fdSync(ctx, h.mod, st)
				if st[0] != 0 {
					t.Fatalf("fdSync LOST errno = %d, want 0", st[0])
				}
				want := fmt.Sprintf("disk: fsync ino=%d LOST path=%s", in.Ino, tok)
				h.assertDiskLine(t, want, pc.wantPath, false, false)
			})

			t.Run("fsync-pending-errseq", func(t *testing.T) {
				h := newDiskPathHarness(disk.Mode{FsyncErr: disk.FsyncErrLinux})
				in := pc.setup(t, h.fs)
				fdA := newFileFD(h.node, in, 0)
				fdB := newFileFD(h.node, in, 0)
				if pc.afterOpen != nil {
					pc.afterOpen(t, h.fs)
				}
				h.node.fds[4] = &fdEntry{f: fdA}
				h.node.fds[5] = &fdEntry{f: fdB}
				h.fs.WriteAt(in, []byte("dirty"), 0)
				failOnce := true
				h.fs.Hook = func(drawn disk.Errno, _, _ bool) disk.Errno {
					if failOnce {
						failOnce = false
						return disk.EIO
					}
					return drawn
				}
				st := []uint64{4}
				h.sim.fdSync(ctx, h.mod, st)
				if st[0] != uint64(disk.EIO) {
					t.Fatalf("fdA sync errno = %d, want EIO", st[0])
				}
				h.resetTrace()
				st = []uint64{5}
				h.sim.fdSync(ctx, h.mod, st)
				if st[0] != uint64(disk.EIO) {
					t.Fatalf("fdB pending sync errno = %d, want EIO", st[0])
				}
				want := fmt.Sprintf("disk: fsync ino=%d EIO (pending errseq) path=%s", in.Ino, tok)
				h.assertDiskLine(t, want, pc.wantPath, true, false)
			})

			// Non-error allocate, truncate, futimes emit zero trace lines.
			t.Run("non-error-silent", func(t *testing.T) {
				h := newDiskPathHarness(disk.Mode{})
				in := pc.setup(t, h.fs)
				h.openFD(t, pc, in)
				st := []uint64{4, 0, 16}
				h.sim.fdAllocate(ctx, h.mod, st)
				if st[0] != 0 {
					t.Fatalf("fdAllocate ok errno = %d", st[0])
				}
				st = []uint64{4, 16}
				h.sim.fdFilestatSetSize(ctx, h.mod, st)
				if st[0] != 0 {
					t.Fatalf("fdFilestatSetSize ok errno = %d", st[0])
				}
				st = []uint64{4, 0, 0, 0}
				h.sim.fdFilestatSetTimes(ctx, h.mod, st)
				if st[0] != 0 {
					t.Fatalf("fdFilestatSetTimes ok errno = %d", st[0])
				}
				if got := h.sim.trace.String(); got != "" {
					t.Fatalf("non-error calls traced %q", got)
				}
			})
		})
	}

	// 3. mangosimMsync after fd_close, after rename, after unlink, and with empty path.
	t.Run("msync", func(t *testing.T) {
		for _, pc := range filePathCases() {
			t.Run(pc.name, func(t *testing.T) {
				h := newDiskPathHarness(disk.Mode{})
				in := pc.setup(t, h.fs)
				// Mapping holds only *disk.Inode, with no open fileFD (fd_close already ran).
				h.node.maps = []*mapping{{in: in, ptr: 64, len: 16, write: true}}
				if pc.afterOpen != nil {
					pc.afterOpen(t, h.fs)
				}
				h.fs.Hook = func(disk.Errno, bool, bool) disk.Errno { return disk.EIO }
				st := []uint64{64, 16}
				h.sim.mangosimMsync(ctx, h.mod, st)
				if st[0] != uint64(disk.EIO) {
					t.Fatalf("mangosimMsync errno = %d, want EIO", st[0])
				}
				want := fmt.Sprintf("disk: EIO fsync ino=%d path=%s", in.Ino, trace.FormatPath(pc.wantPath))
				h.assertDiskLine(t, want, pc.wantPath, true, true)
			})
		}
	})

	// 4. FBadRange explicit and empty Path (including space + "until" keyword), start and cleared.
	t.Run("bad-range", func(t *testing.T) {
		for _, tc := range []struct {
			name     string // subtest name
			filePath string // file created on disk
			cfgPath  string // DiskFault.Path ("" picks largest file)
			from     int64  // range start
			to       int64  // range end (0 = end)
			unlink   bool   // unlink the file before the fault fires: its path then names no file
		}{
			{"explicit-plain", "data/MANIFEST", "data/MANIFEST", 0, 4096, false},
			{"empty-picks-plain", "data/MANIFEST", "", 512, 0, false},
			{"explicit-space-until", "dir/a until b.db", "dir/a until b.db", 0, 1024, false},
			{"empty-picks-space-until", "dir/a until b.db", "", 0, 0, false},
			// An unlinked inode has no live path, so the fault is refused
			// before any range exists: the ignored line names the configured
			// path, and no "BAD RANGE ino=" line is traced at all.
			{"unlinked-refused", "data/gone.db", "data/gone.db", 0, 4096, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newDiskPathHarness(disk.Mode{})
				dir := h.fs.Root()
				parts := strings.Split(tc.filePath, "/")
				for _, seg := range parts[:len(parts)-1] {
					if e := h.fs.Mkdir(dir, seg); e != disk.OK {
						t.Fatalf("Mkdir %q: %v", seg, e)
					}
					dir, _ = h.fs.Lookup(dir, seg)
				}
				in, e := h.fs.Open(dir, parts[len(parts)-1], disk.OpenFlags{Create: true, Write: true})
				if e != disk.OK {
					t.Fatalf("Open %q: %v", tc.filePath, e)
				}
				h.fs.WriteAt(in, make([]byte, 4096), 0)
				if tc.unlink {
					if e := h.fs.Unlink(dir, parts[len(parts)-1]); e != disk.OK {
						t.Fatalf("Unlink %q: %v", tc.filePath, e)
					}
				}
				h.sim.cfg.DiskFaults = []DiskFault{{
					Node: 0,
					Kind: FBadRange,
					At:   100 * time.Millisecond,
					Dur:  200 * time.Millisecond,
					Path: tc.cfgPath,
					From: tc.from,
					To:   tc.to,
				}}
				h.sim.fireDisk(0, true)
				h.sim.fireDisk(0, false)
				msgs := h.traceMessages(t)
				if tc.unlink {
					// guestStr is the no-file line's own quoting of the configured path.
					want := "BAD RANGE path=" + guestStr(tc.cfgPath) + ": no such regular file, ignored"
					if len(msgs) != 1 || msgs[0] != want {
						t.Fatalf("BAD RANGE on an unlinked file = %q, want only %q", msgs, want)
					}
					return
				}
				rngStr := fmt.Sprintf("[%d,end)", tc.from)
				if tc.to > 0 {
					rngStr = fmt.Sprintf("[%d,%d)", tc.from, tc.to)
				}
				wantStart := fmt.Sprintf("BAD RANGE ino=%d path=%s %s until 300ms", in.Ino, trace.FormatPath(tc.filePath), rngStr)
				wantEnd := fmt.Sprintf("BAD RANGE ino=%d path=%s %s cleared", in.Ino, trace.FormatPath(tc.filePath), rngStr)
				if len(msgs) != 2 || msgs[0] != wantStart || msgs[1] != wantEnd {
					t.Fatalf("BAD RANGE lines =\n  %q\nwant:\n  %q\n  %q", msgs, wantStart, wantEnd)
				}
			})
		}
	})

	// 5. Two FBadRange faults on different files, fired and cleared
	// interleaved: every start and cleared line must carry the resolved
	// path of its own fault index, not of another (earlier) fault.
	t.Run("bad-range-two-faults", func(t *testing.T) {
		h := newDiskPathHarness(disk.Mode{})
		if e := h.fs.Mkdir(h.fs.Root(), "data"); e != disk.OK {
			t.Fatalf("Mkdir: %v", e)
		}
		d, _ := h.fs.Lookup(h.fs.Root(), "data")
		var ins []*disk.Inode
		for _, name := range []string{"a.db", "b.db"} {
			in, e := h.fs.Open(d, name, disk.OpenFlags{Create: true, Write: true})
			if e != disk.OK {
				t.Fatalf("Open %q: %v", name, e)
			}
			h.fs.WriteAt(in, make([]byte, 4096), 0)
			ins = append(ins, in)
		}
		h.sim.cfg.DiskFaults = []DiskFault{
			{Node: 0, Kind: FBadRange, At: 100 * time.Millisecond, Dur: 200 * time.Millisecond, Path: "data/a.db", From: 0, To: 4096},
			{Node: 0, Kind: FBadRange, At: 100 * time.Millisecond, Dur: 300 * time.Millisecond, Path: "data/b.db", From: 512, To: 0},
		}
		h.sim.fireDisk(0, true)
		h.sim.fireDisk(1, true)
		h.sim.fireDisk(0, false)
		h.sim.fireDisk(1, false)
		want := []string{
			fmt.Sprintf("BAD RANGE ino=%d path=%s [0,4096) until 300ms", ins[0].Ino, trace.FormatPath("data/a.db")),
			fmt.Sprintf("BAD RANGE ino=%d path=%s [512,end) until 400ms", ins[1].Ino, trace.FormatPath("data/b.db")),
			fmt.Sprintf("BAD RANGE ino=%d path=%s [0,4096) cleared", ins[0].Ino, trace.FormatPath("data/a.db")),
			fmt.Sprintf("BAD RANGE ino=%d path=%s [512,end) cleared", ins[1].Ino, trace.FormatPath("data/b.db")),
		}
		msgs := h.traceMessages(t)
		if len(msgs) != len(want) {
			t.Fatalf("BAD RANGE lines =\n  %q\nwant %d lines:\n  %q", msgs, len(want), want)
		}
		for i, w := range want {
			if msgs[i] != w {
				t.Fatalf("BAD RANGE line %d = %q, want %q", i, msgs[i], w)
			}
		}
	})
}

// TestDiskErrorTracePathsNoPathWorkOnOK pins the hot-path rule (H2, B2): a
// non-error allocate, truncate, set-times or utimes call formats no path. A
// path is a walk of every live entry, so the three fd calls must allocate the
// same on a directory of 4 files as on one of 2000, and the utimes call no
// more than its own path read and lookup. The first measurement shows the
// walk itself grows with the tree, so the instrument can see an unguarded
// format: the eager form (the format evaluated before the error check) costs
// that walk on every call.
func TestDiskErrorTracePathsNoPathWorkOnOK(t *testing.T) {
	ctx := context.Background()
	const name = "data/f00000.db"
	const small, large = 4, 2000

	// tree builds a harness whose data/ directory holds n files, with fd 4
	// and guest memory (at offset 64) both naming the first file.
	tree := func(t *testing.T, n int) (*diskPathHarness, *disk.Inode) {
		t.Helper()
		h := newDiskPathHarness(disk.Mode{})
		if e := h.fs.Mkdir(h.fs.Root(), "data"); e != disk.OK {
			t.Fatalf("Mkdir: %v", e)
		}
		d, _ := h.fs.Lookup(h.fs.Root(), "data")
		var first *disk.Inode
		for i := 0; i < n; i++ {
			in, e := h.fs.Open(d, fmt.Sprintf("f%05d.db", i), disk.OpenFlags{Create: true, Write: true})
			if e != disk.OK {
				t.Fatalf("Open %d: %v", i, e)
			}
			if i == 0 {
				first = in
			}
		}
		h.openFD(t, pathCase{}, first)
		copy(h.mod.mem.b[64:], name)
		return h, first
	}
	allocs := func(f func()) float64 { return testing.AllocsPerRun(20, f) }

	hs, inS := tree(t, small)
	hl, inL := tree(t, large)
	walkSmall := allocs(func() { trace.FormatPath(hs.fs.Path(inS)) })
	walkLarge := allocs(func() { trace.FormatPath(hl.fs.Path(inL)) })
	if walkLarge < walkSmall+500 {
		t.Fatalf("the path walk does not grow with the tree (%v allocs on %d files, %v on %d), so this test cannot see an unguarded format", walkSmall, small, walkLarge, large)
	}

	for _, c := range []struct {
		name string                                // subtest name
		st   func() []uint64                       // a fresh stack for one call: fd 4 and the call's own arguments
		run  func(h *diskPathHarness, st []uint64) // the host call
	}{
		{"allocate", func() []uint64 { return []uint64{4, 0, 16} }, func(h *diskPathHarness, st []uint64) { h.sim.fdAllocate(ctx, h.mod, st) }},
		{"truncate", func() []uint64 { return []uint64{4, 32} }, func(h *diskPathHarness, st []uint64) { h.sim.fdFilestatSetSize(ctx, h.mod, st) }},
		{"futimes", func() []uint64 { return []uint64{4, 0, 0, 0} }, func(h *diskPathHarness, st []uint64) { h.sim.fdFilestatSetTimes(ctx, h.mod, st) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			one := func(h *diskPathHarness) float64 {
				return allocs(func() {
					st := c.st()
					c.run(h, st)
					if st[0] != 0 {
						t.Fatalf("%s errno = %d, want 0", c.name, st[0])
					}
				})
			}
			a, b := one(hs), one(hl)
			if b > a+8 {
				t.Fatalf("%s allocates %v on %d files but %v on %d: the path is formatted on the non-error path", c.name, a, small, b, large)
			}
			if got := hs.sim.trace.String() + hl.sim.trace.String(); got != "" {
				t.Fatalf("non-error %s calls traced %q", c.name, got)
			}
		})
	}

	// utimes takes a path, not an fd: its own read of the path and the
	// lookup are all it may allocate on a non-error call. The frame is the
	// call's seven arguments (fd, lookup flags, path, length, atim, mtim,
	// fstflags), which the served call stores through.
	t.Run("utimes", func(t *testing.T) {
		const ptr = 64
		read := allocs(func() { readStr(hs.mod, ptr, uint64(len(name))) })
		lookup := allocs(func() {
			if _, e := hs.fs.Lookup(hs.fs.Root(), name); e != disk.OK {
				t.Fatalf("Lookup: %v", e)
			}
		})
		st := []uint64{preopenFD, 0, ptr, uint64(len(name)), 0, 0, setAtimFlag | setMtimFlag}
		call := allocs(func() {
			st[0], st[1], st[2], st[3] = preopenFD, 0, ptr, uint64(len(name))
			st[4], st[5], st[6] = 100, 200, setAtimFlag|setMtimFlag
			hs.sim.pathFilestatSetTimes(ctx, hs.mod, st)
			if st[0] != 0 {
				t.Fatalf("utimes errno = %d, want 0", st[0])
			}
		})
		if call > read+lookup {
			t.Fatalf("a non-error utimes allocates %v, more than its path read (%v) and lookup (%v): something is formatted before the error check", call, read, lookup)
		}
		if got := hs.sim.trace.String(); got != "" {
			t.Fatalf("non-error utimes calls traced %q", got)
		}
	})
}
