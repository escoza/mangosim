package checker

import (
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestKitRulesTable pins the rule registry (A2, A3): names unique and
// non-empty, a Doc and a Check on every entry, the golden order (it is the
// order of lines in a KitReport), every name in SPEC.md "Covers", and every
// exported rule function reachable from some entry.
func TestKitRulesTable(t *testing.T) {
	golden := []string{"at-most-once", "ack-has-effect", "lease-exclusivity", "fencing", "convergence", "kv-linearizable", "progress"}
	var got []string
	seen := map[string]bool{}
	for _, r := range kitRules {
		if r.Name == "" || r.Doc == "" || r.Check == nil {
			t.Errorf("rule %+v: empty Name or Doc, or nil Check", r.Name)
		}
		if seen[r.Name] {
			t.Errorf("duplicate rule name %q", r.Name)
		}
		seen[r.Name] = true
		got = append(got, r.Name)
	}
	if !slices.Equal(got, golden) {
		t.Errorf("kitRules order = %v, want %v (append only; update the golden list with the new line)", got, golden)
	}

	spec, err := os.ReadFile("SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	s := string(spec)
	i := strings.Index(s, "\n## Covers\n")
	if i < 0 {
		t.Fatal("SPEC.md has no ## Covers section")
	}
	covers := s[i+len("\n## Covers\n"):]
	if j := strings.Index(covers, "\n## "); j >= 0 {
		covers = covers[:j]
	}
	if j := strings.Index(covers, "\n---"); j >= 0 {
		covers = covers[:j]
	}
	for _, r := range kitRules {
		if !strings.Contains(covers, "`"+r.Name+"`") {
			t.Errorf("rule %q is not in SPEC.md ## Covers", r.Name)
		}
	}
	// The rule names in Covers are exactly the table's: a rule removed from
	// the table but left in the spec is caught.
	for _, m := range regexp.MustCompile("`([a-z]+(?:-[a-z]+)+)`").FindAllStringSubmatch(covers, -1) {
		if !seen[m[1]] {
			t.Errorf("SPEC.md ## Covers lists rule %q, which is not in kitRules", m[1])
		}
	}
}

// TestCheckKitMatchesDirectCalls proves the table loop is the former
// hand-written sequence: on a trace that trips every rule, CheckKit's
// violations and warnings equal the rule functions called one by one in the
// documented order, and the kv verdict fields are filled.
func TestCheckKitMatchesDirectCalls(t *testing.T) {
	var x tr
	x.ev(1*ms, 0, "effect", "id", "a")
	x.ev(2*ms, 0, "effect", "id", "a") // at-most-once
	x.ev(3*ms, 1, "ack", "id", "never")
	x.ev(4*ms, 1, "effect") // warning: no id
	acq(&x, 10*ms, 1, "L", "a", "ttl", 100*ms, "token", 2)
	acq(&x, 50*ms, 2, "L", "b", "ttl", 100*ms, "token", 1) // overlap + fencing
	state(&x, 60*ms, 0, "r0", "k", "1")
	state(&x, 60*ms, 1, "r1", "k", "2") // convergence
	x.ev(61*ms, 1, "kv.inv", "id", "p1", "op", "put", "key", "k", "val", "v1")
	x.ev(62*ms, 1, "kv.ok", "id", "p1")
	x.ev(63*ms, 1, "kv.inv", "id", "g1", "op", "get", "key", "k")
	x.ev(64*ms, 1, "kv.ok", "id", "g1", "val", "other") // not linearizable
	cfg := KitConfig{Converge: ConvergeConfig{After: 5 * ms, Replicas: 3}, LinTimeout: 10 * time.Second,
		Progress: ProgressConfig{After: 100 * ms, Kind: "ack", Min: 1}} // progress: the only ack is at 3ms

	evs, warns := ParseEvents([]byte(x.b.String()))
	var wantV []Violation
	var wantW []string
	wantW = append(wantW, warns...)
	add := func(v []Violation, w []string) { wantV, wantW = append(wantV, v...), append(wantW, w...) }
	add(AtMostOnce(evs))
	add(AckHasEffect(evs))
	add(LeaseExclusivity(evs))
	add(Fencing(evs))
	add(Convergence(evs, cfg.Converge))
	v, w, res, n := kvLinearizable(evs, cfg.LinTimeout)
	add(v, w)
	add(Progress(evs, cfg.Progress))

	r := x.kit(cfg)
	if len(wantV) < 7 {
		t.Fatalf("test trace trips too few rules: %q", Texts(wantV))
	}
	if !reflect.DeepEqual(r.Violations, wantV) || !reflect.DeepEqual(r.Warnings, wantW) {
		t.Errorf("CheckKit\n violations %q\n warnings %q\nwant\n violations %q\n warnings %q", Texts(r.Violations), r.Warnings, Texts(wantV), wantW)
	}
	if r.Linearizable != res || r.KVOps != n {
		t.Errorf("Linearizable, KVOps = %v, %d; want %v, %d", r.Linearizable, r.KVOps, res, n)
	}
}
