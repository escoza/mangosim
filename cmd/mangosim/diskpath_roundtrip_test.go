package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/checker"
	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
	nsqcheck "go.escoza.com/mangosim/targets/nsq/check"
	pebblecheck "go.escoza.com/mangosim/targets/pebble/check"
	"go.escoza.com/mangosim/trace"
)

const diskPathGuestSrc = `package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func main() {
	mode := flag.String("mode", "", "")
	path := flag.String("path", "", "")
	unlink := flag.Bool("unlink", false, "")
	flag.Parse()

	if *mode == "badrange" {
		time.Sleep(400 * time.Millisecond)
		return
	}
	if dir := filepath.Dir(*path); dir != "/" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			panic(err)
		}
	}
	f1, err := os.OpenFile(*path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		panic(err)
	}
	defer f1.Close()

	var f2 *os.File
	if *mode == "fsync-pending" {
		f2, err = os.OpenFile(*path, os.O_RDWR, 0)
		if err != nil {
			panic(err)
		}
		defer f2.Close()
	}
	if *mode != "read-eio" {
		if _, err := f1.WriteAt([]byte("0123456789abcdef"), 0); err != nil {
			panic(err)
		}
	}
	if *unlink {
		if err := os.Remove(*path); err != nil {
			panic(err)
		}
	}
	fmt.Println("ARM")
	switch *mode {
	case "read-eio":
		time.Sleep(100 * time.Millisecond)
		buf := make([]byte, 4096)
		_, _ = f1.ReadAt(buf, 8192)
	case "fsync-eio", "fsync-lost":
		_ = f1.Sync()
	case "fsync-pending":
		_ = f1.Sync()
		_ = f2.Sync()
	}
}
`

func buildDiskPathGuest(t *testing.T) []byte {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module diskpathguest\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(diskPathGuestSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "guest.wasm")
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-o", out, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build diskpath guest: %v\n%s", err, b)
	}
	wasm, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return wasm
}

func readGzipLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gr.Close()
	b, err := io.ReadAll(gr)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// extractHostMsg finds the first host trace line in tr whose message contains
// substr and returns its message text.
func extractHostMsg(t *testing.T, tr []byte, substr string) string {
	t.Helper()
	for _, raw := range strings.Split(string(tr), "\n") {
		l := trace.Parse(raw)
		if l.Kind == trace.Host && strings.Contains(l.Msg, substr) {
			return l.Msg
		}
	}
	t.Fatalf("trace lacks host line holding %q:\n%s", substr, tr)
	return ""
}

func replaceLineContaining(t *testing.T, lines []string, match, replacement string) []byte {
	t.Helper()
	out := make([]string, len(lines))
	found := false
	for i, l := range lines {
		if !found && strings.Contains(l, match) {
			f := strings.Fields(l)
			out[i] = f[0] + " " + f[1] + "  " + replacement
			found = true
			continue
		}
		out[i] = l
	}
	if !found {
		t.Fatalf("fixture lacks line holding %q", match)
	}
	return []byte(strings.Join(out, "\n") + "\n")
}

// TestDiskFaultPathEmissionRoundTrip runs a real wasip1 guest through host.Run
// to emit disk-fault and BAD RANGE trace lines with plain, unlinked-while-open
// (the inode's last live path), and quoted (space + keyword) paths, then feeds
// those emitted lines back into every PR 1 reader (disk.IsFaultTrace/IsErrorTrace,
// checker, nsq/check, pebble/check, shard.Analyze), which must count the fault.
// Fails on origin/main because the emitted lines lack path=<p>. A line with no
// path at all (path="") cannot come out of a guest run: a power loss is what
// forgets an unlinked inode's path, and it ends the process holding the fd, so
// that cell is the host package's TestDiskErrorTracePaths (unlinked-no-path).
func TestDiskFaultPathEmissionRoundTrip(t *testing.T) {
	wasm := buildDiskPathGuest(t)

	type shape struct {
		name     string // subtest label
		relPath  string // relative path on the simulated disk
		unlink   bool   // unlink the file while open before triggering the fault
		wantPath string // raw path expected in path=<FormatPath(wantPath)>
	}
	shapes := []shape{
		{"plain", "data/plain.log", false, "data/plain.log"},
		{"unlinked-while-open", "data/unlinked.log", true, "data/unlinked.log"},
		{"quoted-space-keyword", "data/my log until LOST.db", false, "data/my log until LOST.db"},
	}

	runGuest := func(t *testing.T, mode string, sh shape, arm *host.Arm, diskMode disk.Mode, diskFaults []host.DiskFault) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		args := []string{"-mode", mode, "-path", "/" + sh.relPath}
		if sh.unlink {
			args = append(args, "-unlink")
		}
		files := []host.File{
			{Path: sh.relPath, Data: bytes.Repeat([]byte("A"), 16384)},
		}
		cfg := host.Config{
			RunSpec: host.RunSpec{
				Seed:       1,
				Nodes:      1,
				StopAt:     time.Second,
				Net:        host.DefaultNet(),
				Disk:       diskMode,
				Arm:        arm,
				DiskFaults: diskFaults,
				Files:      files,
				Args:       func(int) []string { return args },
			},
		}
		cfg.Ctx = ctx
		res, err := host.Run(wasm, cfg)
		if err != nil {
			t.Fatalf("host.Run(%s, %s): %v", mode, sh.name, err)
		}
		return res.Trace
	}

	etcdAmnesia := readGzipLines(t, filepath.Join("..", "..", "testdata", "corpus", "traces", "etcdraft-s26973.trace.gz"))
	nsqRead := readGzipLines(t, filepath.Join("..", "..", "targets", "nsq", "testdata", "read-eio-100617.trace.gz"))
	nsqPower := readGzipLines(t, filepath.Join("..", "..", "targets", "nsq", "testdata", "power-loss.trace.gz"))
	pebbleMarker := readGzipLines(t, filepath.Join("..", "..", "targets", "pebble", "testdata", "marker-move-eio-seed1134.txt.gz"))

	for _, sh := range shapes {
		t.Run(sh.name, func(t *testing.T) {
			wantTail := " path=" + trace.FormatPath(sh.wantPath)

			// 1. Emit real read EIO, fsync EIO, fsync LOST, fsync pending-errseq.
			readTrace := runGuest(t, "read-eio", sh, nil, disk.Mode{}, []host.DiskFault{{
				Node: 0,
				Kind: host.FFSShutdown,
				At:   50 * time.Millisecond,
			}})
			readMsg := extractHostMsg(t, readTrace, "disk: EIO read ino=")
			if !strings.HasSuffix(readMsg, wantTail) {
				t.Errorf("emitted read EIO %q lacks suffix %q", readMsg, wantTail)
			}

			fsyncTrace := runGuest(t, "fsync-eio", sh, &host.Arm{On: "ARM", Disk: disk.Mode{EIOProb: 1}}, disk.Mode{}, nil)
			fsyncMsg := extractHostMsg(t, fsyncTrace, "disk: EIO fsync ino=")
			if !strings.HasSuffix(fsyncMsg, wantTail) {
				t.Errorf("emitted fsync EIO %q lacks suffix %q", fsyncMsg, wantTail)
			}

			lostTrace := runGuest(t, "fsync-lost", sh, &host.Arm{On: "ARM", Disk: disk.Mode{LostFsyncProb: 1}}, disk.Mode{}, nil)
			lostMsg := extractHostMsg(t, lostTrace, "disk: fsync ino=")
			if !strings.Contains(lostMsg, " LOST"+wantTail) || !strings.HasSuffix(lostMsg, wantTail) {
				t.Errorf("emitted fsync LOST %q lacks %q", lostMsg, " LOST"+wantTail)
			}

			pendTrace := runGuest(t, "fsync-pending", sh, &host.Arm{
				On:         "ARM",
				Disk:       disk.Mode{FsyncErr: disk.FsyncErrLinux},
				Ops:        []host.FaultEvent{{Kind: host.FDiskEIO, Op: 0}},
				OpsVersion: host.PlanVersion,
			}, disk.Mode{FsyncErr: disk.FsyncErrLinux}, nil)
			pendMsg := extractHostMsg(t, pendTrace, "EIO (pending errseq)")
			if !strings.HasSuffix(pendMsg, wantTail) {
				t.Errorf("emitted pending errseq %q lacks suffix %q", pendMsg, wantTail)
			}

			// 2. Round-trip through disk.IsFaultTrace and disk.IsErrorTrace.
			for _, tc := range []struct {
				msg     string // emitted host message
				wantErr bool   // expected disk.IsErrorTrace result
			}{
				{readMsg, true},
				{fsyncMsg, true},
				{lostMsg, false},
				{pendMsg, true},
			} {
				if !disk.IsFaultTrace(tc.msg) {
					t.Errorf("disk.IsFaultTrace(%q) = false, want true", tc.msg)
				}
				if got := disk.IsErrorTrace(tc.msg); got != tc.wantErr {
					t.Errorf("disk.IsErrorTrace(%q) = %v, want %v", tc.msg, got, tc.wantErr)
				}
			}

			// 3. Round-trip through shard.Analyze on real emitted traces (disk errors + BAD RANGE).
			for _, tr := range []struct {
				name string // label
				raw  []byte // emitted trace bytes
			}{
				{"read-eio", readTrace},
				{"fsync-eio", fsyncTrace},
				{"fsync-lost", lostTrace},
				{"fsync-pending", pendTrace},
			} {
				c := shard.Analyze(tr.raw)
				if !slices.Contains(c.Kinds, shard.FaultDiskErr) && !slices.Contains(c.Kinds, shard.FaultOutsidePrefix+shard.FaultDiskErr) {
					t.Errorf("shard.Analyze(%s): missing %q in %+v", tr.name, shard.FaultDiskErr, c)
				}
			}
			if !sh.unlink {
				badTrace := runGuest(t, "badrange", sh, nil, disk.Mode{}, []host.DiskFault{{
					Node: 0,
					Kind: host.FBadRange,
					At:   50 * time.Millisecond,
					Dur:  100 * time.Millisecond,
					Path: sh.relPath,
					From: 0,
					To:   512,
				}})
				untilMsg := extractHostMsg(t, badTrace, "BAD RANGE ino=")
				if !strings.Contains(untilMsg, " path="+trace.FormatPath(sh.wantPath)+" [0,512) until ") {
					t.Errorf("emitted BAD RANGE until = %q, want path=%s", untilMsg, trace.FormatPath(sh.wantPath))
				}
				clearedMsg := extractHostMsg(t, badTrace, " cleared")
				if !strings.Contains(clearedMsg, " path="+trace.FormatPath(sh.wantPath)+" [0,512) cleared") {
					t.Errorf("emitted BAD RANGE cleared = %q, want path=%s", clearedMsg, trace.FormatPath(sh.wantPath))
				}
				if c := shard.Analyze(badTrace); !slices.Contains(c.Kinds, shard.FaultBadRange) {
					t.Errorf("shard.Analyze(badTrace): missing %q in %+v", shard.FaultBadRange, c)
				}
				// Cleared line alone (even with " until " in quoted path) must NOT count FaultBadRange.
				if c := shard.Analyze([]byte("0.150000000 n0.0  " + clearedMsg + "\n")); slices.Contains(c.Kinds, shard.FaultBadRange) {
					t.Errorf("shard.Analyze(cleared %q): falsely counted %q (%+v)", clearedMsg, shard.FaultBadRange, c)
				}
			}

			// 4. Round-trip through checker.Check (amnesia lost fsync).
			amnesiaBytes := replaceLineContaining(t, etcdAmnesia, "disk: fsync ino=3 LOST", lostMsg)
			cr := checker.Check(amnesiaBytes, 3)
			if len(cr.Amnesia) == 0 || !strings.Contains(cr.Amnesia[0], lostMsg) {
				t.Errorf("checker.Check amnesia = %q, want entry holding %q", cr.Amnesia, lostMsg)
			}

			// 5. Round-trip through nsq/check (read EIO + fsync EIO).
			nsqReadBytes := replaceLineContaining(t, nsqRead, "disk: EIO read ino=4 off=8192", readMsg)
			nr := nsqcheck.Check(nsqReadBytes, nsqcheck.Config{Servers: 1})
			if !nr.OK() || len(nr.Excused) == 0 {
				t.Errorf("nsq/check read EIO (%q): OK=%v excused=%d viol=%v", readMsg, nr.OK(), len(nr.Excused), nr.Violations)
			}
			// Build the B2 fsync-EIO shape on real power-loss.trace.gz with the emitted fsyncMsg.
			var b2 []string
			const b2At = "5.690518650 net   conn=1 deliver 15B 80122ef8 to n0.0"
			const b2Late = "6.914073838 net   conn=1 deliver 15B f80cdbb2"
			const b2Chn = "12.699772118 n0.2  | nsqd INFO: TOPIC(t): new channel(ch)"
			const f0 = "/data/t.diskqueue.000000.dat"
			for _, l := range nsqPower {
				if strings.Contains(l, "failed to put msg") {
					continue
				}
				b2 = append(b2, l)
				switch {
				case l == b2At:
					b2 = append(b2,
						"5.690518650 n0.0  "+fsyncMsg,
						"5.690518650 n0.0  | nsqd ERROR: DISKQUEUE(t) failed to sync - sync "+f0+": input/output error",
					)
				case strings.Contains(l, b2Late):
					b2 = append(b2, "7.000000000 n0.0  KILL", "7.000000000 n0.0  exit 137", "7.100000000 n0.1  spawn")
				case l == b2Chn:
					b2 = append(b2,
						"12.699772118 n0.2  | nsqd ERROR: DISKQUEUE(t) reading at 4065 of "+f0+" - invalid message read size (0)",
						"12.699772118 n0.2  | nsqd WARNING: DISKQUEUE(t) jump to next file and saving bad file as "+f0+".bad",
						"12.699772118 n0.2  | nsqd ERROR: DISKQUEUE(t) positive depth at tail (1), data loss, resetting 0...",
					)
				}
			}
			nfr := nsqcheck.Check([]byte(strings.Join(b2, "\n")+"\n"), nsqcheck.Config{Servers: 1})
			if !nfr.OK() || len(nfr.Excused) != 1 {
				t.Errorf("nsq/check fsync EIO (%q): OK=%v excused=%v viol=%v", fsyncMsg, nfr.OK(), nfr.Excused, nfr.Violations)
			}

			// 6. Round-trip through pebble/check (fsync EIO + pending-errseq EIO).
			for _, msg := range []string{fsyncMsg, pendMsg} {
				pbBytes := replaceLineContaining(t, pebbleMarker, "disk: EIO fsync ino=2", msg)
				pr := pebblecheck.Check(pbBytes, pebblecheck.Config{Servers: 1})
				if !pr.OK() || pr.Stats.FailStops != 1 {
					t.Errorf("pebble/check (%q): OK=%v FailStops=%d viol=%v", msg, pr.OK(), pr.Stats.FailStops, pr.Violations)
				}
			}
		})
	}
}
