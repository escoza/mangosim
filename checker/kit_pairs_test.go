package checker

import (
	"fmt"
	"testing"

	"go.escoza.com/mangosim/mangosim"
)

// TestCheckKitPairKinds: the five event kinds of the pair coverage
// (mangosim.Want, Begin, End and Op) are events the kit reads and no rule
// judges. A trace that holds them and nothing else gets no warning and no
// violation. The kit's only "unknown event kind" warning sits inside its kv.
// filter, so these kinds stay silent by their kind; each is counted here, so
// the silence is over lines the kit did read. The lines are Format's own, as
// a guest writes them.
func TestCheckKitPairKinds(t *testing.T) {
	events := []string{
		mangosim.Format(mangosim.KindPairWant, "op", "Put", "bg", "flush"),
		mangosim.Format(mangosim.KindBgBegin, "name", "flush"),
		mangosim.Format(mangosim.KindOpBegin, "name", "Put"),
		mangosim.Format(mangosim.KindOpEnd, "name", "Put"),
		mangosim.Format(mangosim.KindBgEnd, "name", "flush"),
	}
	var trace []byte
	for i, e := range events {
		trace = append(trace, fmt.Sprintf("%d.000000000 n1.0  | %s\n", i+1, e)...)
	}
	r := CheckKit(trace, KitConfig{})
	if len(r.Warnings) != 0 || len(r.Violations) != 0 {
		t.Fatalf("warnings %q, violations %v: want none", r.Warnings, r.Violations)
	}
	if r.Events != len(events) {
		t.Errorf("%d events read, want %d", r.Events, len(events))
	}
	for _, k := range []string{mangosim.KindOpBegin, mangosim.KindOpEnd, mangosim.KindBgBegin, mangosim.KindBgEnd, mangosim.KindPairWant} {
		if r.Kinds[k] != 1 {
			t.Errorf("kind %s counted %d times, want 1", k, r.Kinds[k])
		}
	}
}
