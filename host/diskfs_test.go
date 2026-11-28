package host

import (
	"bytes"
	"regexp"
	"strconv"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
)

var (
	reRecoverN   = regexp.MustCompile(`(?m)^\S+ n0\.1 +\| RECOVER (\d+) .*$`)
	reCrashLines = regexp.MustCompile(`(?m)^.*(RECOVER|disk crash|ERR).*$`)
)

// The host gives each disk the sim clock (disk.FS.Clock), so a Mode.FS
// profile commits un-fsynced data on virtual time (rows D2, P2): the probe
// guest appends a record every 10 ms and acknowledges it with no fsync
// (-nosync), and a power loss at 35 s keeps what the writebacks that landed
// before it persisted. The profiles draw each writeback timer's delay (disk
// fsProfiles: ext4 30 s, early 5 s or late 35 s, XFS 30 or 60 s). ext4: a
// 30 s draw persists the whole log at 30 s (2900-3001 records). The late
// draw lands at 35 s plus a phase in [0, 5 s) (disk fsProfile.late: the
// kupdate pass), so a first timer that drew it has written nothing back at
// the power loss: the size 0 that 6.18 and 7.2 gave at 35.028 s
// (disk/testdata/conform-table.txt, b5 ext4 n35: empty on every kernel,
// full on 6.1.190 only). The early draw on the log, whose appends run past
// its durable end's page, lands at the jbd2 commit 5 s after the flusher
// wakeup and carries only the data dirty at the wakeup (disk
// fsProfile.mapCommit, Inode.wbSnap); the rest re-arms at the landing. So
// a first early timer keeps the records written by its 5 s wakeup (501,
// the write at the wakeup's instant included) at 10 s, and a chain of them
// 1501 (wakeup 15 s, landing 20 s) or 2501 (25 s, 30 s). No timer keeps the
// last 5 s before the power loss. That is the sim's mechanism, not a kernel
// property (6.1 kept chunks written 3 s before its 30 s mark,
// probes/linux/testdata/kernel-sets.txt, ext4 append_nofsync n30:
// prefix:24-28; 6.18 and 7.2 kept none): a 30 s landing re-arms at 30 s,
// and an early draw then crosses the log's page before 35 s and moves its
// landing to 40 s. Over seeds 1..8 each profile
// gives the cases its first need entries name and nothing off its want
// set: ext4 its 30 s writeback, its idle-kernel case (none by 35 s: the
// phased late landing, so a sim without the phase fails here) and the map
// landings at 10 and 20 s (a sim that lands an early draw at its wakeup
// keeps whole multiples of 500 records there, 3500 among them, never 501
// or 1501, and fails here); XFS none by 35 s and its 30 s writeback; posix
// none.
func TestDiskFSProfileCommitsOnVirtualTime(t *testing.T) {
	wasm := buildWasm(t, "../disk/probeguest")
	for _, tc := range []struct {
		fs   disk.FSProfile
		want [][2]int // recovered-record ranges: nothing outside them
		need int      // want[:need] each seen over the seeds
	}{
		{disk.FSPosix, [][2]int{{0, 0}}, 1},
		{disk.FSExt4, [][2]int{{2900, 3001}, {0, 0}, {501, 501}, {1501, 1501}, {2501, 2501}}, 4},
		{disk.FSXFS, [][2]int{{0, 0}, {2900, 3001}}, 2},
	} {
		t.Run(tc.fs.String(), func(t *testing.T) {
			seen := make([]bool, len(tc.want))
			var got []int
			for seed := uint64(1); seed <= 8; seed++ {
				c := Config{
					RunSpec: RunSpec{
						Seed:   seed,
						Nodes:  1,
						StopAt: 36 * time.Second,
						Net:    DefaultNet(),
						Disk:   disk.Mode{FS: tc.fs},
						Kills:  []Kill{{Node: 0, At: 35 * time.Second, RestartAt: 35*time.Second + 100*time.Millisecond, PowerLoss: true}},
						Args:   func(int) []string { return []string{"-nosync"} },
					},
				}
				r, err := Run(wasm, c)
				if err != nil {
					t.Fatal(err)
				}
				// The config file may be zeros under ext4 (a committed name
				// whose data is not written back), so only the record count
				// is matched.
				m := reRecoverN.FindSubmatch(r.Trace)
				if m == nil || bytes.Contains(r.Trace, []byte("| ERR")) {
					t.Fatalf("seed %d: no clean recovery:\n%s", seed, reCrashLines.FindAll(r.Trace, -1))
				}
				rec, _ := strconv.Atoi(string(m[1]))
				got = append(got, rec)
				in := false
				for i, w := range tc.want {
					if w[0] <= rec && rec <= w[1] {
						seen[i], in = true, true
					}
				}
				if acked := lastInt(reAck, r.Trace, 3); !in || acked < 3400 {
					t.Errorf("-fs %v seed %d: recovered %d of %d acked records, want one of %v", tc.fs, seed, rec, acked, tc.want)
				}
				if want := tc.fs != disk.FSPosix; bytes.Contains(r.Trace, []byte(" fs="+tc.fs.String())) != want {
					t.Errorf("-fs %v: crash line names the profile = %v, want %v", tc.fs, !want, want)
				}
			}
			for i, w := range tc.want[:tc.need] { // ext4's longest map chain (2501) need not occur
				if !seen[i] {
					t.Errorf("-fs %v: no seed of 1..8 recovered %d..%d records (recovered %v)", tc.fs, w[0], w[1], got)
				}
			}
		})
	}
}
