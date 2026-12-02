package scenario

import (
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/sim"
)

// TestTagsNeverInTrace (D9): the strictness tags are metadata. Each case is
// a violating raft seed whose crashes raise a tag. No tag name is in its
// trace, a re-run of the seed gives the same trace and the same tags, and
// the tags never change the verdict: every case is still a violation, and
// ModelTags names the model and the tag. The re-run shows determinism
// only: a side effect of recording the tags would be deterministic too and
// pass it. That recording the tags draws
// nothing is the disk-level A/B (disk.TestStrictTagsDrawNothing: tagging
// on vs erased, same draws and state); that no trace byte moved is
// hashcheck.sh against main. No trace hash is pinned here, so a guest or
// host change cannot turn this test red (the #218/#238 failure class).
func TestTagsNeverInTrace(t *testing.T) {
	cases := []struct {
		seed  uint64
		set   func(*sim.RaftOptions)
		tag   string
		model string
	}{
		// Seed 4 (4 at stream layout 2, 1 before it): the lowest of 1-20
		// that violates and raises the tag at layout 3 (job
		// streams4-c1-search2). Seed 71 (7 at layout 2, 5 before it): no
		// seed of 1-20 raises needs-dir-fsync at layout 3, and 71 is the
		// lowest of 21-400 that does (job streams4-c2-scan).
		{4, func(o *sim.RaftOptions) { o.Bugs = "nosync" }, disk.TagTornAppendNonprefix, "fsync=posix torn=posix"},
		{71, func(o *sim.RaftOptions) { o.Bugs = "nodirsync" }, disk.TagNeedsDirFsync, "fsync=posix torn=posix"},
		// Seed 64 (310 at stream layout 2, 1 before it): the lowest of
		// 1-400 that violates and raises the tag at layout 3; 64, 193, 296
		// and 342 do (job streams4-c1-search2).
		{64, func(o *sim.RaftOptions) { o.LostFsync = 0.05 }, disk.TagLostFsync, "fsync=posix torn=posix lostfsync"},
	}
	for _, c := range cases {
		o := sim.Defaults()
		ApplyModel(&o, disk.Strict) // the tags are strict-model events
		c.set(&o)
		out := run(t, c.seed, o)
		if again := run(t, c.seed, o); again.Result.TraceHash != out.Result.TraceHash || !slices.Equal(again.Result.StrictTags, out.Result.StrictTags) {
			t.Errorf("seed %d %s: re-run trace %s tags %v, first %s %v", c.seed, c.tag, again.Result.TraceHash, again.Result.StrictTags, out.Result.TraceHash, out.Result.StrictTags)
		}
		if !slices.Contains(out.Result.StrictTags, c.tag) || out.Result.DiskModel != c.model {
			t.Errorf("seed %d: model %q tags %v, want %q with %s", c.seed, out.Result.DiskModel, out.Result.StrictTags, c.model, c.tag)
		}
		if !out.Bad() {
			t.Errorf("seed %d %s: not a violation", c.seed, c.tag)
		}
		if mt := out.ModelTags(); !strings.Contains(mt, `model="`+c.model+`"`) || !strings.Contains(mt, c.tag) {
			t.Errorf("seed %d: ModelTags %q", c.seed, mt)
		}
		for _, line := range strings.Split(string(out.Result.Trace), "\n") {
			for _, tag := range disk.Tags {
				if strings.Contains(line, tag) {
					t.Fatalf("seed %d: tag %s in the trace: %q", c.seed, tag, line)
				}
			}
		}
	}
}

// A run with no strict event says so: tags=none, and the model it ran: the
// strict model under -fs posix -fsyncerr posix, ext4+linux by default.
func TestModelTagsNone(t *testing.T) {
	o := sim.Defaults()
	o.Faults = 0
	if got := run(t, 1, o).ModelTags(); got != `model="fsync=linux torn=ordered fs=ext4" tags=none` {
		t.Fatalf("default: %q", got)
	}
	ApplyModel(&o, disk.Strict)
	out := run(t, 1, o)
	if out.Result.StrictTags != nil || out.ModelTags() != `model="fsync=posix torn=posix" tags=none` {
		t.Fatalf("%q %v", out.ModelTags(), out.Result.StrictTags)
	}
	o.FsyncErr, o.TornProfile = disk.FsyncErrLinux, disk.TornOrdered
	if got := run(t, 1, o).Result.DiskModel; got != "fsync=linux torn=ordered" {
		t.Fatalf("knobs: %q", got)
	}
}
