package probe

import (
	"bytes"
	"slices"
	"sort"
	"strings"
	"testing"
)

func TestEmitParseRoundTrip(t *testing.T) {
	var b bytes.Buffer
	EmitTo(&b, "d2", "variant", "newfile_fsync", "mark", "n5", "path", "a b", "q", `x="y"`, "empty", "")
	b.WriteString("noise line\nPROBE d2 OK\nPROBE d2 FAIL \"boom here\"\n")
	obs, err := Parse(&b)
	if err != nil {
		t.Fatal(err)
	}
	if len(obs) != 3 {
		t.Fatalf("got %d obs: %+v", len(obs), obs)
	}
	want := map[string]string{"variant": "newfile_fsync", "mark": "n5", "path": "a b", "q": `x="y"`, "empty": ""}
	for k, v := range want {
		if got, ok := obs[0].KV[k]; !ok || got != v {
			t.Errorf("key %s = %q ok=%v, want %q", k, got, ok, v)
		}
	}
	if obs[1].Status != "OK" || obs[2].Status != "FAIL" || obs[2].KV["reason"] != "boom here" {
		t.Errorf("terminal lines: %+v %+v", obs[1], obs[2])
	}
}

func TestParseFailsClosed(t *testing.T) {
	for _, bad := range []string{
		"PROBE \n", "PROBE d2 novalue\n", "PROBE d2 a=1 a=2\n", "PROBE d2 a=\"unterminated\n", "PROBE d2 =x\n",
	} {
		if _, err := Parse(strings.NewReader(bad)); err == nil {
			t.Errorf("Parse(%q) accepted a malformed line", bad)
		}
	}
}

func TestEmitPanicsOnMisuse(t *testing.T) {
	for _, c := range [][]any{{"k"}, {1, "v"}, {"a b", "v"}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("EmitTo(%v) did not panic", c)
				}
			}()
			EmitTo(&bytes.Buffer{}, "d2", c...)
		}()
	}
}

// The settings a fixture must record are pinned here as a literal allowlist: a
// key dropped from RequiredEnv (or added without being listed here) fails, so
// a fixture can't silently stop recording a setting its timings depend on.
func TestRequiredEnvPinned(t *testing.T) {
	common := []string{
		"uname_v", "proc_mounts",
		"vm.dirty_expire_centisecs", "vm.dirty_writeback_centisecs", "vm.dirty_ratio", "vm.dirty_background_ratio",
		"vm.dirty_bytes", "vm.dirty_background_bytes",
		"write_cache.dm", "write_cache.data_loop", "write_cache.log_loop", "fua.dm",
	}
	for fs, extra := range map[string][]string{
		"ext4": {"ext4_options", "dumpe2fs_h"},
		"xfs":  {"fs.xfs.xfssyncd_centisecs", "xfs_info"},
	} {
		want := append(append([]string{}, common...), extra...)
		got, err := RequiredEnv(fs)
		if err != nil {
			t.Fatal(err)
		}
		sort.Strings(want)
		sort.Strings(got)
		if !slices.Equal(got, want) {
			t.Errorf("RequiredEnv(%q) = %v, want %v", fs, got, want)
		}
	}
}

func TestFixtureValidate(t *testing.T) {
	good := func() Fixture {
		env, err := RequiredEnv("ext4")
		if err != nil {
			t.Fatal(err)
		}
		f := Fixture{Row: "D1", FS: "ext4", Kernel: "6.1", Mkfs: "mkfs", Mount: "rw", Tool: "t", Date: "2026-11-04",
			Env: map[string]string{},
			Obs: []Obs{{ID: "d2", KV: map[string]string{"a": "b"}}, {ID: "d2", Status: "OK"}}}
		for _, k := range env {
			f.Env[k] = "v"
		}
		return f
	}
	if err := good().Validate(); err != nil {
		t.Fatalf("good fixture rejected: %v", err)
	}
	for name, mut := range map[string]func(*Fixture){
		"empty row":          func(f *Fixture) { f.Row = "" },
		"blank fs":           func(f *Fixture) { f.FS = "  " },
		"empty kernel":       func(f *Fixture) { f.Kernel = "" },
		"empty mkfs":         func(f *Fixture) { f.Mkfs = "" },
		"empty mount":        func(f *Fixture) { f.Mount = "" },
		"empty date":         func(f *Fixture) { f.Date = "" },
		"no observation":     func(f *Fixture) { f.Obs = nil },
		"no env":             func(f *Fixture) { f.Env = nil },
		"unknown fs":         func(f *Fixture) { f.FS = "btrfs" },
		"no ext4 options":    func(f *Fixture) { delete(f.Env, "ext4_options") },
		"blank dirty expire": func(f *Fixture) { f.Env["vm.dirty_expire_centisecs"] = " " },
		"no write cache":     func(f *Fixture) { delete(f.Env, "write_cache.dm") },
		"xfs without xfssyncd": func(f *Fixture) {
			f.FS = "xfs"
			f.Env["xfs_info"] = "v"
		},
		"FAIL line": func(f *Fixture) {
			f.Obs = append(f.Obs, Obs{ID: "d2", Status: "FAIL", KV: map[string]string{"reason": "x"}})
		},
		"unknown status": func(f *Fixture) { f.Obs = append(f.Obs, Obs{ID: "d2", Status: "MAYBE"}) },
		"missing OK":     func(f *Fixture) { f.Obs = f.Obs[:1] },
		"OK for other id": func(f *Fixture) {
			f.Obs = []Obs{{ID: "d2", KV: map[string]string{"a": "b"}}, {ID: "other", Status: "OK"}}
		},
	} {
		f := good()
		mut(&f)
		if err := f.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
