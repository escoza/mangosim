package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/host"
)

// A trace from a newer release (header version host.HeaderVersion+1) is
// refused on each of the command's reading paths, with a message that says
// so: mangosim replay exits 2, MANGOSIM_REPLAY under mangosim exec exits 2
// (replay's code), and mangosim view exits 1 and writes no page. A current
// version (HeaderVersion) and one older are not refused by view, which pins
// the check's > boundary: a >= there would refuse the current version too.
// The newer version is computed, so a HeaderVersion bump cannot turn the
// "newer" file into a current one.
func TestNewerTraceRefused(t *testing.T) {
	newerV := host.HeaderVersion + 1
	wantMsg := fmt.Sprintf("recorded by a newer mangosim (header version %d, this one reads up to %d)", newerV, host.HeaderVersion)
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
	newerTrace := write("newer.txt", strings.Replace(hdr, "{", fmt.Sprintf(`{"version":%d,`, newerV), 1))

	var out, errb bytes.Buffer
	if code := replayCmd([]string{newerTrace}, &out, &errb); code != 2 || !strings.Contains(errb.String(), wantMsg) {
		t.Errorf("replay: exit %d, stderr %q", code, errb.String())
	}

	out.Reset()
	errb.Reset()
	getenv := func(k string) string {
		if k == "MANGOSIM_REPLAY" {
			return newerTrace
		}
		return ""
	}
	if code := execMain(nil, getenv, &out, &errb); code != 2 || !strings.Contains(errb.String(), wantMsg) {
		t.Errorf("MANGOSIM_REPLAY exec: exit %d, stderr %q", code, errb.String())
	}

	out.Reset()
	errb.Reset()
	html := filepath.Join(dir, "newer.html")
	if code := viewCmd([]string{newerTrace}, &out, &errb); code != 1 || !strings.Contains(errb.String(), wantMsg) {
		t.Errorf("view: exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	if _, err := os.Stat(html); err == nil {
		t.Error("view wrote a page for a refused trace")
	}

	out.Reset()
	errb.Reset()
	currentV := host.HeaderVersion
	currentTrace := write("current.txt", strings.Replace(hdr, "{", fmt.Sprintf(`{"version":%d,`, currentV), 1))
	currentHTML := filepath.Join(dir, "current.html")
	if code := viewCmd([]string{currentTrace}, &out, &errb); code != 0 || !strings.Contains(out.String(), "2 trace lines") {
		t.Errorf("view of the current version %d: exit %d, stdout %q, stderr %q", currentV, code, out.String(), errb.String())
	}
	if _, err := os.Stat(currentHTML); err != nil {
		t.Errorf("view of the current version %d wrote no page: %v", currentV, err)
	}

	out.Reset()
	errb.Reset()
	olderV := host.HeaderVersion - 1
	v1 := write("v1.txt", strings.Replace(hdr, "{", fmt.Sprintf(`{"version":%d,`, olderV), 1))
	if code := viewCmd([]string{v1}, &out, &errb); code != 0 || !strings.Contains(out.String(), "2 trace lines") {
		t.Errorf("view of version %d: exit %d, stdout %q, stderr %q", olderV, code, out.String(), errb.String())
	}
}
