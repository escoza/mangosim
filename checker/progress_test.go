package checker

import (
	"testing"
	"time"
)

func TestProgress(t *testing.T) {
	n := 0
	ack := func(x *tr, at time.Duration) {
		n++
		x.ev(at, 3, "effect", "id", n).ev(at, 3, "ack", "id", n)
	}
	t.Run("zero config is off", func(t *testing.T) {
		wantViol(t, (&tr{}).kit(KitConfig{}))
		v, w := Progress(nil, ProgressConfig{})
		if len(v) != 0 || len(w) != 0 {
			t.Fatalf("off rule reported %q %q", Texts(v), w)
		}
	})
	t.Run("no events with the rule on is a violation", func(t *testing.T) {
		wantViol(t, (&tr{}).kit(KitConfig{Progress: ProgressConfig{After: time.Second, Min: 1}}),
			`liveness: no progress: 0 "ack" events at or after 1s, want at least 1`)
	})
	t.Run("default kind is ack and Min is 1", func(t *testing.T) {
		var x tr
		ack(&x, 2*time.Second)
		wantViol(t, x.kit(KitConfig{Progress: ProgressConfig{After: time.Second, Kind: "ack"}}))
	})
	t.Run("events before After do not count", func(t *testing.T) {
		var x tr
		ack(&x, 500*ms)
		wantViol(t, x.kit(KitConfig{Progress: ProgressConfig{After: time.Second, Min: 1}}), "liveness: no progress: 0")
		ack(&x, time.Second) // exactly At counts
		wantViol(t, x.kit(KitConfig{Progress: ProgressConfig{After: time.Second, Min: 1}}))
	})
	t.Run("Min is a floor", func(t *testing.T) {
		var x tr
		ack(&x, 2*time.Second)
		cfg := KitConfig{Progress: ProgressConfig{Min: 2}}
		wantViol(t, x.kit(cfg), `liveness: no progress: 1 "ack" events`)
		ack(&x, 3*time.Second)
		wantViol(t, x.kit(cfg))
	})
	t.Run("only the configured kind counts", func(t *testing.T) {
		var x tr
		x.ev(2*time.Second, 3, "commit", "id", 1)
		wantViol(t, x.kit(KitConfig{Progress: ProgressConfig{Min: 1}}), "liveness: no progress")
		wantViol(t, x.kit(KitConfig{Progress: ProgressConfig{Kind: "commit"}}))
	})
	t.Run("a liveness violation has the liveness class", func(t *testing.T) {
		r := (&tr{}).kit(KitConfig{Progress: ProgressConfig{Min: 1}})
		if len(r.Violations) != 1 || r.Violations[0].Class() != "liveness" {
			t.Fatalf("got %q", Texts(r.Violations))
		}
	})
}

func TestConvergeOnly(t *testing.T) {
	var x tr
	state(&x, 10*ms, 0, "n0", "", "d1")
	state(&x, 10*ms, 1, "n1", "", "d1")
	state(&x, 10*ms, 2, "n2", "", "d9") // diverged, outside the core
	t.Run("without Only the outsider is a disagreement", func(t *testing.T) {
		wantViol(t, x.kit(KitConfig{}), "replicas disagree")
	})
	t.Run("Only ignores replicas outside the list", func(t *testing.T) {
		wantViol(t, x.kit(KitConfig{Converge: ConvergeConfig{Only: []string{"n0", "n1"}}}))
	})
	t.Run("a disagreement inside Only is still caught", func(t *testing.T) {
		wantViol(t, x.kit(KitConfig{Converge: ConvergeConfig{Only: []string{"n0", "n2"}}}), "replicas disagree")
	})
	t.Run("a listed replica that never reports is a violation", func(t *testing.T) {
		wantViol(t, x.kit(KitConfig{Converge: ConvergeConfig{Only: []string{"n0", "n7"}}}),
			"replica n7 reported no state at or after 0s")
		wantViol(t, (&tr{}).kit(KitConfig{Converge: ConvergeConfig{Only: []string{"n0"}}}),
			"replica n0 reported no state")
	})
}
