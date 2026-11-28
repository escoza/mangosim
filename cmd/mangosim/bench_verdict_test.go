package main

import (
	"bytes"
	"strings"
	"testing"
)

// `mangosim bench -only raft,cpu` never runs the net row. Its bar must read
// NOT MEASURED, never "0.0x", which looks like a pass under "<=3x".
func TestVerdictsUnmeasuredNet(t *testing.T) {
	var b bytes.Buffer
	printVerdicts(&b, benchResults{J: 1, S1Raft: 1.36, Map: 6.6, JSON: 14.9, Sh: 35.9})
	out := b.String()
	if strings.Contains(out, "0.0x") {
		t.Fatalf("unmeasured value printed as 0.0x:\n%s", out)
	}
	want := map[string]string{
		"S1  raft >=0.5":               "MET",
		"S1  kv >=15":                  "NOT MEASURED",
		"S2  raft >=1.0":               "MET",
		"S2  kv >=25":                  "NOT MEASURED",
		"S2  net-bound slowdown <=3x":  "NOT MEASURED",
		"S2  cpu map slowdown <=3x":    "NOT MET",
		"S2  cpu json slowdown <=6x":   "NOT MET",
		"S2  cpu sha256 slowdown <=3x": "NOT MET",
	}
	for prefix, v := range want {
		found := false
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, prefix) {
				found = true
				if !strings.HasSuffix(l, v) {
					t.Errorf("%q: want verdict %q, got line %q", prefix, v, l)
				}
			}
		}
		if !found {
			t.Errorf("no line for %q in:\n%s", prefix, out)
		}
	}
}

func TestVerdictBars(t *testing.T) {
	for _, c := range []struct {
		v, bar  float64
		atLeast bool
		want    string
	}{
		{0, 3, false, "NOT MEASURED"}, {3, 3, false, "MET"}, {3.1, 3, false, "NOT MET"},
		{0.5, 0.5, true, "MET"}, {0.49, 0.5, true, "NOT MET"}, {0, 0.5, true, "NOT MEASURED"},
	} {
		if got := verdict(c.v, c.bar, c.atLeast); got != c.want {
			t.Errorf("verdict(%v,%v,%v) = %s, want %s", c.v, c.bar, c.atLeast, got, c.want)
		}
	}
}
