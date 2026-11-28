package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A trace from a newer release (header version 2) is refused on each of
// the command's reading paths, with a message that says so: mangosim replay
// exits 2, MANGOSIM_REPLAY under mangosim exec exits 2 (replay's code), and mangosim
// view exits 1 and writes no page. A version 1 copy of the same file is
// not refused by view.
func TestNewerTraceRefused(t *testing.T) {
	const newer = "recorded by a newer mangosim (header version 2, this one reads up to 1)"
	dir := t.TempDir()
	hdr := `{"guest_sha256":"g","host":"h1","go":"go1","seed":1,"args":null,"target":"exec:TestX","disk":"posix+posix"}`
	body := "0.000000000 n0.0  spawn\n1.000000000 sim   stop\n"
	write := func(name, h string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("# mangosim-trace-header "+h+"\n"+body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	v2 := write("v2.txt", strings.Replace(hdr, "{", `{"version":2,`, 1))

	var out, errb bytes.Buffer
	if code := replayCmd([]string{v2}, &out, &errb); code != 2 || !strings.Contains(errb.String(), newer) {
		t.Errorf("replay: exit %d, stderr %q", code, errb.String())
	}

	out.Reset()
	errb.Reset()
	getenv := func(k string) string {
		if k == "MANGOSIM_REPLAY" {
			return v2
		}
		return ""
	}
	if code := execMain(nil, getenv, &out, &errb); code != 2 || !strings.Contains(errb.String(), newer) {
		t.Errorf("MANGOSIM_REPLAY exec: exit %d, stderr %q", code, errb.String())
	}

	out.Reset()
	errb.Reset()
	html := filepath.Join(dir, "v2.html")
	if code := viewCmd([]string{v2}, &out, &errb); code != 1 || !strings.Contains(errb.String(), newer) {
		t.Errorf("view: exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	if _, err := os.Stat(html); err == nil {
		t.Error("view wrote a page for a refused trace")
	}

	out.Reset()
	errb.Reset()
	v1 := write("v1.txt", strings.Replace(hdr, "{", `{"version":1,`, 1))
	if code := viewCmd([]string{v1}, &out, &errb); code != 0 || !strings.Contains(out.String(), "2 trace lines") {
		t.Errorf("view of version 1: exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
}
