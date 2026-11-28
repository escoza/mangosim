package pebble

// The arms runner: one fault arm over a seed range through the real path (the
// built guest, scenario.Run, check.Check), with one line per seed and a total
// by class. It does nothing unless PEBBLE_ARM is set:
//
//	PEBBLE_ARM=ext4 PEBBLE_SEEDS=1:50 PEBBLE_J=4 go test -run TestArm -v .
//
// The arms are the pre-flight's (faults0, ext4, xfs, canary) and the C5
// baseline's (README "C5 baseline"): power loss on the posix model without
// torn writes, with posix torn writes and with ordered torn writes, kill -9
// only, lost fsync, EIO and ENOSPC.

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/raftguest/scenario"
	"go.escoza.com/mangosim/sim"

	"go.escoza.com/mangosim/targets/pebble/check"
)

// targetEIO is the target line's -eio (README "Sweep target").
const targetEIO = 0.00005

// arm is the options of one named arm.
func arm(t *testing.T, name string) sim.RaftOptions {
	t.Helper()
	posix := func(mix string) sim.RaftOptions {
		o := opts(t, 3, mix)
		o.FS, o.FsyncErr, o.Torn, o.TornProfile = disk.FSPosix, disk.FsyncErrPosix, false, disk.TornPosix
		return o
	}
	switch name {
	case "faults0":
		return opts(t, 0, "")
	case "ext4", "xfs", "canary":
		o := opts(t, 4, fullMix)
		o.EIO = targetEIO
		if name == "xfs" {
			o.FS = disk.FSXFS
		}
		if name == "canary" {
			o.Bugs = "nosync"
		}
		return o
	case "sweep":
		// The sweep target line (scripts/sweep_lib.sh's pebble row): the ext4
		// arm plus the supervisor's restart-on-exit, as systemd would.
		o := opts(t, 4, fullMix)
		o.EIO, o.RestartOnExit, o.RestartMax = targetEIO, true, 3
		return o
	case "c5-drop":
		return posix("power=1")
	case "c5-torn-posix":
		o := posix("power=1")
		o.Torn = true
		return o
	case "c5-torn-ordered":
		o := posix("power=1")
		o.Torn, o.TornProfile = true, disk.TornOrdered
		return o
	case "c5-kill":
		return posix("kill=1")
	case "c5-lostfsync":
		o := posix("power=1")
		o.Torn, o.TornProfile, o.LostFsync = true, disk.TornOrdered, 0.05
		return o
	case "c5-eio":
		o := posix("power=1")
		o.Torn, o.TornProfile, o.EIO, o.FsyncErr = true, disk.TornOrdered, 0.002, disk.FsyncErrLinux
		return o
	case "c5-enospc":
		o := posix("power=1")
		o.Torn, o.TornProfile, o.ENOSPC = true, disk.TornOrdered, 0.002
		return o
	}
	t.Fatalf("unknown arm %q", name)
	return sim.RaftOptions{}
}

func TestArm(t *testing.T) {
	name := os.Getenv("PEBBLE_ARM")
	if name == "" {
		t.Skip("set PEBBLE_ARM (and PEBBLE_SEEDS a:b, PEBBLE_J) to run an arm")
	}
	o := arm(t, name)
	warm(t, o) // before the workers: each seed's 120 s deadline excludes the compile
	// PEBBLE_SEEDS is a:b, or a list n,m,... of single seeds.
	var list []uint64
	if l := os.Getenv("PEBBLE_SEEDS"); strings.Contains(l, ",") {
		for _, f := range strings.Split(l, ",") {
			n, err := strconv.ParseUint(f, 10, 64)
			if err != nil {
				t.Fatalf("PEBBLE_SEEDS %q: %v", l, err)
			}
			list = append(list, n)
		}
		os.Setenv("PEBBLE_SEEDS", "1:1")
	}
	a, b, ok := strings.Cut(os.Getenv("PEBBLE_SEEDS"), ":")
	lo, err1 := strconv.ParseUint(a, 10, 64)
	hi, err2 := strconv.ParseUint(b, 10, 64)
	if !ok || err1 != nil || err2 != nil || hi < lo {
		t.Fatalf("PEBBLE_SEEDS %q: want a:b", os.Getenv("PEBBLE_SEEDS"))
	}
	j, _ := strconv.Atoi(os.Getenv("PEBBLE_J"))
	j = max(j, 1)
	type res struct {
		seed    uint64
		verdict string // clean, bad, inconclusive
		classes []string
		ops     int
		kitBad  bool
		line    string
	}
	seeds := make(chan uint64)
	out := make(chan res)
	var wg sync.WaitGroup
	for range j {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for s := range seeds {
				ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
				oc := o
				oc.Ctx = ctx
				so, err := scenario.Run(wasm, s, oc)
				cancel()
				if err != nil {
					out <- res{seed: s, verdict: "errored", line: err.Error()}
					continue
				}
				r := check.Check(so.Result.Trace, check.Config{Servers: 1})
				v := "clean"
				switch {
				case !r.OK():
					v = "bad"
				case len(r.Warnings) > 0:
					v = "inconclusive"
				}
				line := r.Summary()
				if v != "clean" {
					line += fmt.Sprintf(" violations=%q warnings=%q", r.Violations[:min(len(r.Violations), 4)], r.Warnings)
				}
				if dir := os.Getenv("PEBBLE_TRACES"); dir != "" && v != "clean" {
					os.WriteFile(fmt.Sprintf("%s/%s-%d.trace", dir, name, s), so.Result.Trace, 0o644)
				}
				out <- res{s, v, r.Classes(), r.Stats.AckedSeen + r.Stats.Gets, so.Bad(), line}
			}
		}()
	}
	go func() {
		if list == nil {
			for s := lo; s <= hi; s++ {
				list = append(list, s)
			}
		}
		for _, s := range list {
			seeds <- s
		}
		close(seeds)
		wg.Wait()
		close(out)
	}()
	count := map[string]int{}
	classes := map[string][]uint64{}
	minOps, n, noops := -1, 0, 0
	for r := range out {
		n++
		count[r.verdict]++
		for _, c := range r.classes {
			classes[c] = append(classes[c], r.seed)
		}
		if r.ops == 0 {
			noops++
		}
		if minOps < 0 || r.ops < minOps {
			minOps = r.ops
		}
		fmt.Printf("SEED %d arm=%s verdict=%s kitbad=%v ops=%d %s\n", r.seed, name, r.verdict, r.kitBad, r.ops, r.line)
	}
	var cs []string
	for c, ss := range classes {
		sort.Slice(ss, func(i, k int) bool { return ss[i] < ss[k] })
		cs = append(cs, fmt.Sprintf("%q=%d %v", c, len(ss), ss[:min(len(ss), 8)]))
	}
	sort.Strings(cs)
	fmt.Printf("ARM %s seeds=%d clean=%d bad=%d inconclusive=%d errored=%d ops0=%d minops=%d classes: %s\n",
		name, n, count["clean"], count["bad"], count["inconclusive"], count["errored"], noops, minOps, strings.Join(cs, "; "))
}
