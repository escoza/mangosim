package coverage

import (
	"slices"
	"testing"
)

// TestSetPairs: Set.Pairs returns the pair keys without the pr: prefix,
// sorted, each once; a key of another class is not a pair, and a set with no
// pair key gives nil.
func TestSetPairs(t *testing.T) {
	rows := []struct {
		name string
		set  Set
		want []string
	}{
		{"nil", nil, nil},
		{"no pairs", Set{"ev:op.begin": {}, "mk:flush": {}}, nil},
		{"sorted and stripped", Set{"pr:b@x": {}, "ev:op.begin": {}, "pr:a@y": {}}, []string{"a@y", "b@x"}},
		{"prefix alone", Set{"pr:": {}}, []string{""}},
		{"empty operation and activity", Set{"pr:@": {}}, []string{"@"}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			if got := r.set.Pairs(); !slices.Equal(got, r.want) {
				t.Errorf("Pairs() = %q, want %q", got, r.want)
			}
		})
	}
}
