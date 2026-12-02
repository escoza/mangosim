package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"go.escoza.com/mangosim/knownbug"
)

func runKnownbug(args ...string) (int, string, string) {
	var so, se bytes.Buffer
	rc := knownbugCmd(args, &so, &se)
	return rc, so.String(), se.String()
}

type kbRow struct {
	ID     string `json:"id"`
	Target string `json:"target"`
	Status string `json:"status"`
	Mask   string `json:"mask"`
	Rule   string `json:"rule"`
	Repro  struct {
		Seed uint64   `json:"seed"`
		Args []string `json:"args"`
	} `json:"repro"`
	Sig struct {
		Class    string `json:"class"`
		PreFault bool   `json:"prefault"`
	} `json:"sig"`
	Consequences []struct {
		Class  string `json:"class"`
		Detail string `json:"detail"`
	} `json:"consequences"`
}

// TestKnownbugCmd pins the three outputs of `mangosim knownbug` and that every
// bad invocation exits 2 with nothing on stdout.
func TestKnownbugCmd(t *testing.T) {
	t.Run("json", func(t *testing.T) {
		rc, out, errOut := runKnownbug("-json")
		if rc != 0 || errOut != "" {
			t.Fatalf("rc=%d stderr=%q", rc, errOut)
		}
		var rows []kbRow
		if err := json.Unmarshal([]byte(out), &rows); err != nil {
			t.Fatalf("not JSON: %v\n%s", err, out)
		}
		// Expected rows come from the registry itself, so adding a row never
		// breaks this test; a row dropped or reordered by the rendering does.
		reg, err := knownbug.Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if len(rows) != len(reg) {
			t.Fatalf("-json printed %d rows, registry has %d", len(rows), len(reg))
		}
		byID := map[string]kbRow{}
		for i, r := range rows {
			if r.ID != reg[i].ID || r.Target != reg[i].Target || r.Repro.Seed != reg[i].Repro.Seed {
				t.Errorf("row %d = %s/%s/seed %d, registry has %s/%s/seed %d", i, r.ID, r.Target, r.Repro.Seed, reg[i].ID, reg[i].Target, reg[i].Repro.Seed)
			}
			byID[r.ID] = r
			// The PreFault root and the consequences reach the readers of -json.
			if i < len(reg) {
				if r.Sig.Class != reg[i].Sig.Class || r.Sig.PreFault != reg[i].Sig.PreFault {
					t.Errorf("row %s: sig %+v, registry has class %q prefault %v", r.ID, r.Sig, reg[i].Sig.Class, reg[i].Sig.PreFault)
				}
				if len(r.Consequences) != len(reg[i].Consequences) {
					t.Errorf("row %s: %d consequences, registry has %d", r.ID, len(r.Consequences), len(reg[i].Consequences))
				} else {
					for j, c := range r.Consequences {
						if w := reg[i].Consequences[j]; c.Class != w.Class || c.Detail != w.Detail {
							t.Errorf("row %s consequence %d = %+v, registry has %+v", r.ID, j, c, w)
						}
					}
				}
			}
		}
		if rows[0].ID != "raft-695" {
			t.Errorf("first row = %q, want raft-695", rows[0].ID)
		}
		if r, ok := byID["raft-695"]; !ok || r.Repro.Seed != 415 {
			t.Errorf("raft-695 = %+v (found %v), want seed 415 (64 before the 1 ms fsync cost, 36 at stream layout 2, 109 before it)", r, ok)
		}
		if !strings.Contains(out, `"args": []`) {
			t.Errorf("raft-695 must print empty args as [], not null:\n%s", out)
		}
	})
	t.Run("masks", func(t *testing.T) {
		// Every target prints its registry masks, one per line in registry
		// order; raft has none yet.
		reg, err := knownbug.Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		want := map[string]string{}
		for _, ti := range knownbug.Targets {
			if m := reg.Masks(ti.Name); len(m) > 0 {
				want[ti.Name] = strings.Join(m, "\n") + "\n"
			} else {
				want[ti.Name] = ""
			}
		}
		if want["raft"] != "" {
			t.Errorf("Masks(raft) = %q, want none", want["raft"])
		}
		for target, want := range want {
			rc, out, errOut := runKnownbug("-masks", target)
			if rc != 0 || out != want || errOut != "" {
				t.Errorf("-masks %s: rc=%d stdout=%q stderr=%q, want stdout %q", target, rc, out, errOut, want)
			}
		}
	})
	t.Run("table", func(t *testing.T) {
		rc, out, _ := runKnownbug()
		reg, err := knownbug.Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if rc != 0 || strings.Count(out, "\n") != len(reg) || !strings.Contains(out, "raft-695 ") {
			t.Errorf("rc=%d, want %d lines (one per registry row), out=\n%s", rc, len(reg), out)
		}
		lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		for i, b := range reg {
			if i < len(lines) && !strings.HasPrefix(lines[i], b.ID+" ") {
				t.Errorf("line %d = %q, want row %s", i, lines[i], b.ID)
			}
		}
	})
	t.Run("bad invocations exit 2", func(t *testing.T) {
		for name, args := range map[string][]string{
			"unknown target": {"-masks", "etcd"},
			"both flags":     {"-json", "-masks", "raft"},
			"extra arg":      {"raft"},
			"unknown flag":   {"-nope"},
			"-masks no arg":  {"-masks"},
		} {
			rc, out, _ := runKnownbug(args...)
			if rc != 2 || out != "" {
				t.Errorf("%s: rc=%d stdout=%q", name, rc, out)
			}
		}
	})
}
