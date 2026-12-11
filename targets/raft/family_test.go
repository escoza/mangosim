package raft

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

// flagText is what a target's Flags register, as Go lists it: every flag's
// name, default and usage, in lexical order.
func flagText(tg sim.Target) string {
	var fs flag.FlagSet
	tg.Flags(&fs)
	var b bytes.Buffer
	fs.VisitAll(func(f *flag.Flag) { fmt.Fprintf(&b, "-%s=%s (%s)\n", f.Name, f.DefValue, f.Usage) })
	return b.String()
}

// TestFamilyTargets pins the family entries (Families): each is a registry
// name that resolves to the raft runner under that name, with a wasm and a
// guest package of its own and the raft target's flags; its runner reports
// the name everywhere a run is named (Name, the trace header, the record a
// shard writes, the shard's own directory) and is the raft runner in every
// other field, so a family seed and the raft seed from the same guest and
// options have the same run id and the same trace. A family's fault plan is
// the raft run's: it names raft, the target whose scenario replays and
// shrinks it.
func TestFamilyTargets(t *testing.T) {
	if len(Families) == 0 {
		t.Fatal("Families is empty: badger and rosedb are the raft runner's family targets")
	}
	if Target.Family != "" {
		t.Errorf("Target.Family %q: the raft target is no other target's family", Target.Family)
	}
	// familyGuests pins each family's guest package (Guest): the guest a
	// sweep of the family builds and runs under its own name, never the
	// raft guest and never another family's. A new family adds its row here.
	familyGuests := map[string]string{
		"badger": "./adapters/badger/guest",
		"rosedb": "./adapters/rosedb/guest",
	}
	var names, guests []string
	for _, tg := range Families {
		t.Run(tg.Name, func(t *testing.T) {
			if tg.Name == Target.Name || slices.Contains(names, tg.Name) {
				t.Fatalf("family name %q is raft's or repeats another family's", tg.Name)
			}
			names = append(names, tg.Name)
			if tg.Family != Target.Name {
				t.Errorf("family %q: Family %q, want the raft target's name %q", tg.Name, tg.Family, Target.Name)
			}
			if tg.Seed == nil || tg.Flags == nil {
				t.Fatalf("family %q: Seed and Flags must be set (Seed nil %v, Flags nil %v)", tg.Name, tg.Seed == nil, tg.Flags == nil)
			}
			if want := tg.Name + ".wasm"; tg.WASM != want {
				t.Errorf("family %q: WASM %q, want its own guest %q", tg.Name, tg.WASM, want)
			}
			// The guest package of its own: the golden row, never the raft
			// target's and never an earlier family's.
			if want, ok := familyGuests[tg.Name]; !ok {
				t.Errorf("family %q: no golden row in familyGuests: add one naming its guest package", tg.Name)
			} else if tg.Guest != want {
				t.Errorf("family %q: Guest %q, want %q", tg.Name, tg.Guest, want)
			}
			if tg.Guest == Target.Guest || slices.Contains(guests, tg.Guest) {
				t.Errorf("family %q: Guest %q is the raft target's or repeats an earlier family's", tg.Name, tg.Guest)
			}
			guests = append(guests, tg.Guest)
			if a, b := flagText(tg), flagText(Target); a != b {
				t.Errorf("family %q registers other flags than the raft target:\n%s\n%s", tg.Name, a, b)
			}

			spec := sim.SeedSpec{Wasm: []byte("not a real guest"), O: sim.Defaults()}
			fam, plain := tg.Seed(spec).(*target), New(spec).(*target)
			if fam == nil || plain == nil {
				t.Fatalf("family %q: Seed and New must build a *target", tg.Name)
			}
			if fam.name != tg.Name || fam.Name() != tg.Name {
				t.Errorf("family %q: its runner reports name %q, Name() %q", tg.Name, fam.name, fam.Name())
			}
			// The same runner under another name: nothing else differs, so the
			// two read the same guest, options and bounds and draw one trace.
			a, b := *fam, *plain
			a.name, b.name = "", ""
			if !reflect.DeepEqual(a, b) {
				t.Errorf("family %q: its runner differs from the raft runner beyond the name:\n%+v\n%+v", tg.Name, a, b)
			}
			if !bytes.Equal(fam.Options(), plain.Options()) {
				t.Errorf("family %q: run id %s differs from the raft run's %s", tg.Name, fam.Options(), plain.Options())
			}

			// The trace header carries the family's name; the plan is the raft
			// run's and names raft.
			out := &shard.Outcome{Trace: []byte("0.000000000 sim x\n")}
			files, rfiles := fam.Artifacts(7, out), plain.Artifacts(7, out)
			h, _, err := host.ReadTraceFile(files["trace.txt"], host.TraceForView)
			if err != nil {
				t.Fatalf("family %q: Artifacts trace: %v", tg.Name, err)
			}
			if h.Target != tg.Name {
				t.Errorf("family %q: trace header Target %q, want the family name", tg.Name, h.Target)
			}
			var p host.Plan
			if err := json.Unmarshal(files["faults.json"], &p); err != nil {
				t.Fatalf("family %q: faults.json %s: %v", tg.Name, files["faults.json"], err)
			}
			if p.Target != Target.Name {
				t.Errorf("family %q: faults.json names target %q, want %q (the target whose scenario replays and shrinks the plan)", tg.Name, p.Target, Target.Name)
			}
			if !bytes.Equal(files["faults.json"], rfiles["faults.json"]) {
				t.Errorf("family %q: faults.json differs from the raft run's", tg.Name)
			}

			// The record a shard writes names the family, and the shard is
			// keyed under that name: the same run id as the raft shard's (it
			// hashes the options and the seed range, not the name), so a root
			// holds a family's shard beside, never over, a raft shard's. The
			// bogus guest errors the seed: an errored seed is a record, not a
			// failed shard.
			be := shard.DirBackend{Root: t.TempDir()}
			sp := shard.Spec{Target: fam, Jobs: 1, A: 1, B: 1, Identity: shard.Identity{Image: "i", GuestSHA256: "g"}}
			rp := shard.Spec{Target: plain, Jobs: 1, A: 1, B: 1, Identity: shard.Identity{Image: "i", GuestSHA256: "g"}}
			if sp.RunID() != rp.RunID() {
				t.Errorf("family %q: shard run id %s differs from the raft shard's %s", tg.Name, sp.RunID(), rp.RunID())
			}
			if want := tg.Name + "/i/" + sp.ShardID() + "/"; sp.Prefix() != want {
				t.Errorf("family %q: shard prefix %q, want %q", tg.Name, sp.Prefix(), want)
			}
			_, _ = shard.Run(context.Background(), sp, be)
			data, err := be.Get(context.Background(), sp.Prefix()+"summary.jsonl")
			if err != nil {
				t.Fatalf("family %q: the shard wrote no summary.jsonl under its prefix: %v", tg.Name, err)
			}
			recs, err := shard.ReadSummary(data)
			if err != nil || len(recs) != 1 {
				t.Fatalf("family %q: summary.jsonl holds %d records (%v), want 1", tg.Name, len(recs), err)
			}
			if recs[0].Target != tg.Name {
				t.Errorf("family %q: record target %q, want the family name", tg.Name, recs[0].Target)
			}
			if recs[0].Error == "" {
				t.Errorf("family %q: the bogus guest produced a record with no error: %s", tg.Name, recs[0].Summary)
			}
		})
	}
	if len(familyGuests) != len(Families) {
		t.Errorf("familyGuests holds %d rows for %d families: a stale row names a family Families no longer has", len(familyGuests), len(Families))
	}
}
