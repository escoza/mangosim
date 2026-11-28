package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// D9: summary.jsonl labels each violating seed with its disk models
// (disk_model) and the strictness tags its crashes raised (strict_tags).
// The labels are metadata: a tagged seed is still a failing seed with its
// fail/ directory, and a clean seed carries no label. The planted nosync bug
// under power loss tears unsynced appends, so some violating seed raises
// torn-append-nonprefix. The tags are strict-model events, so the sweep
// names the strict model (-fs posix -fsyncerr posix; the default is
// ext4+linux since WP4).
func TestSweepStrictTags(t *testing.T) {
	wasmPath, _ := buildRaft(t)
	dir := t.TempDir()
	if rc, so, se := sweep(t, wasmPath, dir, "1:8", planted, "-no-relax-check", "-fs", "posix", "-fsyncerr", "posix"); rc != 0 {
		t.Fatalf("sweep rc=%d\n%s\n%s", rc, so, se)
	}
	shardDir := shardDirs(t, dir)[0]
	b, err := os.ReadFile(filepath.Join(shardDir, "summary.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	fails := failSeeds(t, shardDir)
	bad, tagged := 0, 0
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r struct {
			Seed       uint64   `json:"seed"`
			OK         bool     `json:"ok"`
			Violations int      `json:"violations"`
			DiskModel  string   `json:"disk_model"`
			StrictTags []string `json:"strict_tags"`
		}
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		if r.OK {
			if r.DiskModel != "" || r.StrictTags != nil {
				t.Errorf("clean seed %d labelled %q %v", r.Seed, r.DiskModel, r.StrictTags)
			}
			continue
		}
		bad++
		if r.Violations == 0 || !slices.Contains(fails, fmt.Sprint(r.Seed)) {
			t.Errorf("violating seed %d: violations %d, fail/ seeds %v", r.Seed, r.Violations, fails)
		}
		if r.DiskModel != "fsync=posix torn=posix" {
			t.Errorf("seed %d: disk_model %q", r.Seed, r.DiskModel)
		}
		for _, tag := range r.StrictTags {
			if !slices.Contains(disk.Tags, tag) {
				t.Errorf("seed %d: unknown tag %q", r.Seed, tag)
			}
		}
		if slices.Contains(r.StrictTags, disk.TagTornAppendNonprefix) {
			tagged++
		}
	}
	if bad == 0 || tagged == 0 || bad != len(fails) {
		t.Fatalf("bad %d, tagged %d, fail/ %v: want violating seeds, some tagged torn-append-nonprefix", bad, tagged, fails)
	}
}
