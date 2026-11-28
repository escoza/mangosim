package main

// A $ZONEINFO that names a readable file which is not a zip archive is
// refused, not mounted (follow-up "A $ZONEINFO naming a readable non-zip file
// is still mounted"): time reads $ZONEINFO as a zip (time/zoneinfo_read.go),
// so the mount would leave the guest with no zones at all and no error.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecZoneinfoNotZip(t *testing.T) {
	out, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	goroot := strings.TrimSpace(string(out))
	zip := filepath.Join(goroot, "lib", "time", "zoneinfo.zip")
	if !regularFile(zip) {
		t.Skipf("no %s", zip)
	}
	wasm := buildTestWasm(t, tzDir)
	env := func(z string) map[string]string {
		return map[string]string{"MANGOSIM_SEEDS": "1:1", "MANGOSIM_OUT": t.TempDir(), "GOROOT": goroot, "ZONEINFO": z}
	}
	// Every readable non-zip shape: text, empty, and one with the local file
	// header magic but no central directory. All refused with the variable,
	// the path and the reason, before anything runs (no fallback warning, no
	// output, exit 2 like any other runner refusal).
	for _, c := range []struct {
		name string
		data []byte
	}{
		{"text", []byte("this is not a zip archive\n")},
		{"empty", nil},
		{"local header only", []byte("PK\x03\x04trailing bytes, but no end-of-central-directory record")},
	} {
		t.Run(c.name, func(t *testing.T) {
			z := filepath.Join(t.TempDir(), "zoneinfo")
			if err := os.WriteFile(z, c.data, 0o644); err != nil {
				t.Fatal(err)
			}
			rc, so, se := execMainIn(t, tzDir, wasm, env(z), "-test.run=^TestZone$")
			if rc != 2 || so != "" {
				t.Errorf("ZONEINFO=%s: exit %d with stdout %q, want the refusal exit 2 and no output:\n%s", z, rc, so, se)
			}
			for _, w := range []string{`mangosim exec: ZONEINFO="` + z + `"`, z, "is not a zip time zone database"} {
				if !strings.Contains(se, w) {
					t.Errorf("ZONEINFO=%s: stderr does not name it (%q):\n%s", z, w, se)
				}
			}
			if strings.Contains(se, "using $GOROOT/lib/time/zoneinfo.zip") {
				t.Errorf("ZONEINFO=%s: fell back to $GOROOT's database instead of refusing:\n%s", z, se)
			}
		})
	}
	// Control: a real zip is still accepted and really mounted (TestZone
	// loads CET from it, so exit 0).
	alt := filepath.Join(t.TempDir(), "alt.zip")
	zb, err := os.ReadFile(zip)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(alt, zb, 0o644); err != nil {
		t.Fatal(err)
	}
	rc, so, se := execMainIn(t, tzDir, wasm, env(alt), "-test.run=^TestZone$")
	if rc != 0 {
		t.Errorf("ZONEINFO=%s: exit %d, want 0 (a real zip is still mounted)\n%s", alt, rc, so)
	}
	if strings.Contains(se, "mangosim exec: warning: ZONEINFO=") {
		t.Errorf("ZONEINFO=%s: warned about a good zip:\n%s", alt, se)
	}
}
