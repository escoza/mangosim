package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// TestExecCallLatOptions: MANGOSIM_READ_LAT, MANGOSIM_WRITE_LAT and MANGOSIM_OP_LAT
// are durations >= 0. Unset is READ_LAT's 0 (no default) and the other two's
// exec defaults (execWriteLatDefault 8us, execOpLatDefault 2us);
// 0 and (for a duration, an empty string) are off, every value on.
// Boundary rows at the parse: absent, 0, 0s, 1ns (the least on value), a
// typical value, and the malformed shapes (negative, no unit, garbage,
// trailing space, trailing carriage return, a unit without a number).
func TestExecCallLatOptions(t *testing.T) {
	for _, env := range []string{"MANGOSIM_READ_LAT", "MANGOSIM_WRITE_LAT", "MANGOSIM_OP_LAT"} {
		unset := time.Duration(0)
		if env != "MANGOSIM_READ_LAT" {
			unset = execWriteLatDefault
			if env == "MANGOSIM_OP_LAT" {
				unset = execOpLatDefault
			}
		}
		for v, want := range map[string]time.Duration{"": unset, "0": 0, "0s": 0, "1ns": time.Nanosecond, "2ms": 2 * time.Millisecond, "2ms2ms": 4 * time.Millisecond} { // "2ms2ms" is valid Go: ParseDuration sums the pairs
			o, err := execOptions(func(k string) string {
				if k == env {
					return v
				}
				return ""
			})
			if err != nil || o.callLat(env) != want {
				t.Errorf("%s=%q: %v, %v; want %v", env, v, o.callLat(env), err, want)
			}
		}
		for _, v := range []string{"-1ns", "-2ms", "fast", "5", "2ms ", "2ms\r", "ms", "2 m s", "2msms"} {
			o, err := execOptions(func(k string) string {
				if k == env {
					return v
				}
				return ""
			})
			if err == nil || !strings.Contains(err.Error(), env) {
				t.Errorf("%s=%q: %v, %v; want a %s error", env, v, o.callLat(env), err, env)
			}
		}
	}
}

// callLat returns the exec option env names one latency: the test maps an
// env name to its field without reaching into execOpts' privates by index.
func (o *execOpts) callLat(env string) time.Duration {
	switch env {
	case "MANGOSIM_READ_LAT":
		return o.readLat
	case "MANGOSIM_WRITE_LAT":
		return o.writeLat
	case "MANGOSIM_OP_LAT":
		return o.opLat
	}
	panic("bad env " + env)
}

// TestExecCallLatHeaderReadback: the re-run side's own parse (headerCallLat,
// exec_shrink.go) reads the three latencies back; absent is 0 (an old trace
// replays with the knobs off, as it was recorded), a present value must be a
// positive duration, and a malformed one is refused (fail closed).
func TestExecCallLatHeaderReadback(t *testing.T) {
	h := host.Header{Exec: map[string]string{}}
	r, w, op, err := headerCallLat(h)
	if r != 0 || w != 0 || op != 0 || err != nil {
		t.Fatalf("absent: %v %v %v, %v; want all 0, no error", r, w, op, err)
	}
	h.Exec = map[string]string{"read_lat": "2ms", "write_lat": "1ns", "op_lat": "1h"}
	if r, w, op, err = headerCallLat(h); r != 2*time.Millisecond || w != time.Nanosecond || op != time.Hour || err != nil {
		t.Fatalf("present: %v %v %v, %v", r, w, op, err)
	}
	for _, v := range []string{"0", "-2ms", "fast", "2ms ", "2ms\r", "5", "2msms"} {
		h.Exec = map[string]string{"read_lat": v}
		if r, w, op, err = headerCallLat(h); err == nil {
			t.Errorf("read_lat=%q: %v %v %v, want an error", v, r, w, op)
		}
	}
	for _, key := range []string{"read_lat ", "read_lat2", "READ_LAT"} { // a misspelled key is absent: off, not an error
		h.Exec = map[string]string{key: "2ms"}
		if r, w, op, err = headerCallLat(h); r != 0 || w != 0 || op != 0 || err != nil {
			t.Errorf("key %q: %v %v %v, %v; want all 0, no error", key, r, w, op, err)
		}
	}
	h.Exec = nil
	if _, _, _, err = headerCallLat(h); err != nil {
		t.Fatalf("nil Exec: %v", err)
	}
}

// TestExecCallLatHeader: the trace header records each latency only when it
// is on, and a replay reads it back. The guest (testdata/exec/disklat)
// does disk I/O and prints how long it took, so each knob alone changes the
// trace (its "disk calls took" line differs from the knob-off one), and the
// replay must be the identical trace, which a replay that ignored the
// header's key (or a run that recorded it when off) would not be. Every row
// but the defaults names its knob alone: the other two latencies are 0 (the
// knob-off row) or held at their default (the defaults row records
// write_lat and op_lat and no read_lat, the run `mangosim exec` makes).
func TestExecCallLatHeader(t *testing.T) {
	wasm := buildTestWasm(t, filepath.Join(testWd, disklatDir))
	var offTook string // the knob-off run's disk time; the first row
	for _, row := range []struct {
		name          string
		env           map[string]string // nil map entries are the run's own defaults
		wantKeys      []string          // the latency keys the header must record, and no other
		wantDifferent bool              // the guest's disk time must differ from the knob-off one
	}{
		{"off", map[string]string{"MANGOSIM_WRITE_LAT": "0", "MANGOSIM_OP_LAT": "0"}, nil, false},
		{"defaults", nil, []string{"write_lat", "op_lat"}, true},
		{"read", map[string]string{"MANGOSIM_READ_LAT": "2ms", "MANGOSIM_WRITE_LAT": "0", "MANGOSIM_OP_LAT": "0"}, []string{"read_lat"}, true},
		{"write", map[string]string{"MANGOSIM_WRITE_LAT": "2ms", "MANGOSIM_OP_LAT": "0"}, []string{"write_lat"}, true},
		{"op", map[string]string{"MANGOSIM_WRITE_LAT": "0", "MANGOSIM_OP_LAT": "2ms"}, []string{"op_lat"}, true},
	} {
		e := map[string]string{"MANGOSIM_SEEDS": "1:3", "MANGOSIM_J": "2"}
		for k, v := range row.env {
			e[k] = v
		}
		_, out, rep := runExec(t, disklatDir, wasm, e)
		tt := testByName(rep, "TestDiskLat")
		if tt == nil || tt.Rollup != rollStableFail || tt.Seeds[0].Trace == "" {
			t.Fatalf("%s: %+v\n%s", row.name, tt, out)
		}
		rec := tt.Seeds[0]
		b, err := os.ReadFile(rec.Trace)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"read_lat", "write_lat", "op_lat"} {
			want := slices.Contains(row.wantKeys, key)
			if got := strings.Contains(string(b), key); got != want {
				t.Fatalf("%s: header mentions %s = %v, want %v", row.name, key, got, want)
			}
		}
		if row.name == "defaults" && !strings.Contains(string(b), `"write_lat":"`+execWriteLatDefault.String()+`"`) {
			t.Fatalf("defaults: header lacks write_lat at its default:\n%s", b)
		}
		took := diskTook(b)
		if took == "" {
			t.Fatalf("%s: no disk calls took line:\n%s", row.name, b)
		}
		if row.name == "off" {
			offTook = took
		} else if row.wantDifferent && took == offTook {
			t.Fatalf("%s: the guest's disk time %q is the knob-off one: the knob did not reach the run", row.name, took)
		}
		var so, se bytes.Buffer
		if _, _ = replayFile(rec.Trace, "", "", &so, &se); !strings.Contains(so.String(), "identical trace "+rec.TraceSHA256) {
			t.Fatalf("%s: replay is not the identical trace:\n%s%s", row.name, so.String(), se.String())
		}
	}
}

// disklatDir is TestExecCallLatHeader's guest: disk I/O whose virtual time
// the trace prints.
const disklatDir = "testdata/exec/disklat"

// diskTook is the "disk calls took <d>" text of a disklat trace, or "".
func diskTook(b []byte) string {
	_, after, ok := bytes.Cut(b, []byte("disk calls took "))
	if !ok {
		return ""
	}
	d, _, _ := bytes.Cut(after, []byte("\n"))
	return string(d)
}
