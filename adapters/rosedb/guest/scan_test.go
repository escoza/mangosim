package main

// Unit tests of the dump's torn-batch scan and of the dump decision, on
// hand-built key sets (harness checklist item 14). No sweep seed plants a torn
// batch, because rosedb's own recovery discards an incomplete one, so the
// scan's two detections (promise P1, batch atomicity) are tested here: a put
// batch [k, w/id, x/id] and a delete batch [x/target, d/op].

import (
	"errors"
	"reflect"
	"testing"
)

// tornIDs are the ids of the harness "torn-" acks the scan emits; every ack the
// scan emits must be one (the data-scope acks come from the client, not here).
func tornIDs(t *testing.T, evs []scanEv) (ids []string) {
	t.Helper()
	for _, e := range evs {
		if e.Kind != "ack" {
			continue
		}
		if e.Scope != "harness" || e.Msg == "" {
			t.Fatalf("ack from the scan that is not a harness torn-batch ack: %+v", e)
		}
		ids = append(ids, e.ID)
	}
	return ids
}

func TestScanJournal(t *testing.T) {
	for _, c := range []struct {
		name       string
		keys       []string          // sorted, as the dump sorts them
		notes      map[string]string // op -> target of every d/ key
		wantTorn   []string
		wantN      int
		wantScopes []string // scope of each effect, in order
	}{
		{"whole put batch", []string{"k0", "w/a", "x/a"}, nil, nil, 1, []string{scopePut}},
		{"put batch without its marker", []string{"k0", "w/a"}, nil, []string{"torn-a"}, 1, []string{scopePut}},
		{"put batch deleted whole", []string{"d/o", "w/a"}, map[string]string{"o": "a"}, nil, 2, []string{scopeDel, scopePut}},
		{"whole delete batch", []string{"d/o", "w/a", "w/b", "x/b"}, map[string]string{"o": "a"}, nil, 3, []string{scopeDel, scopePut, scopePut}},
		{"delete note with its target still there", []string{"d/o", "w/a", "x/a"}, map[string]string{"o": "a"}, []string{"torn-o"}, 2, []string{scopeDel, scopePut}},
		{"both torn", []string{"d/o", "w/a", "w/b", "x/a"}, map[string]string{"o": "a"}, []string{"torn-o", "torn-b"}, 3, []string{scopeDel, scopePut, scopePut}},
		{"empty", nil, nil, nil, 0, nil},
	} {
		evs, n := scanJournal(c.keys, c.notes)
		if got := tornIDs(t, evs); !reflect.DeepEqual(got, c.wantTorn) || n != c.wantN {
			t.Errorf("%s: torn %v n %d, want torn %v n %d", c.name, got, n, c.wantTorn, c.wantN)
		}
		var scopes []string
		for _, e := range evs {
			if e.Kind == "effect" {
				scopes = append(scopes, e.Scope)
			}
		}
		if !reflect.DeepEqual(scopes, c.wantScopes) {
			t.Errorf("%s: effect scopes %v, want %v", c.name, scopes, c.wantScopes)
		}
	}
}

// Only a 200 with no transport error is a dump; a 500 (the reopen failed while
// the server was up) and every error are not.
func TestDumpAnswered(t *testing.T) {
	err := errors.New("dial")
	for _, c := range []struct {
		code int
		err  error
		want bool
	}{{200, nil, true}, {500, nil, false}, {404, nil, false}, {0, err, false}, {200, err, false}} {
		if got := dumpAnswered(c.code, c.err); got != c.want {
			t.Errorf("dumpAnswered(%d, %v) = %v, want %v", c.code, c.err, got, c.want)
		}
	}
}
