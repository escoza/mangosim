package tz

import (
	"testing"
	"time"
)

// TestZone passes only if the guest has a time zone database (mangosim exec
// mounts one at the guest's $GOROOT/lib/time/zoneinfo.zip).
func TestZone(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	if name, off := time.Date(2026, 1, 1, 12, 0, 0, 0, loc).Zone(); name != "EST" || off != -5*3600 {
		t.Fatalf("America/New_York in January: %s %d, want EST -18000", name, off)
	}
	if name, _ := time.Date(2026, 7, 1, 12, 0, 0, 0, loc).Zone(); name != "EDT" {
		t.Fatalf("America/New_York in July: %s, want EDT", name)
	}
}

// TestZoneThenFail loads a zone and then fails on purpose, so the run
// leaves a trace to replay.
func TestZoneThenFail(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	name, _ := time.Date(2026, 1, 1, 12, 0, 0, 0, loc).Zone()
	t.Fatalf("loaded %s", name)
}
