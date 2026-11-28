package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestViewCmd(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "t.txt")
	trace := "0.000000000 n0.0  spawn\n0.500000000 n0.0  | LEADER 2\n1.000000000 sim   stop\n"
	if err := os.WriteFile(in, []byte(trace), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{in}, {"-o", filepath.Join(dir, "t.html"), in}, {in, "-o", filepath.Join(dir, "t.html")}} {
		os.Remove(filepath.Join(dir, "t.html"))
		var out, errb bytes.Buffer
		if code := viewCmd(args, &out, &errb); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errb.String())
		}
		b, err := os.ReadFile(filepath.Join(dir, "t.html"))
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(string(b), "<canvas") || !strings.Contains(out.String(), "t.html") {
			t.Errorf("%v: bad output", args)
		}
	}
	var out, errb bytes.Buffer
	if code := viewCmd(nil, &out, &errb); code != 2 || !strings.Contains(errb.String(), "usage") {
		t.Errorf("no args: exit %d %q", code, errb.String())
	}
	if code := viewCmd([]string{filepath.Join(dir, "missing.txt")}, &out, &errb); code != 2 {
		t.Errorf("missing file: exit %d", code)
	}
}

// The output must never be the input: `mangosim view t.html` would destroy it.
func TestViewRefusesToOverwriteInput(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "t.html")
	if err := os.WriteFile(in, []byte("0.000000000 n0.0  spawn\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{in}, {"-o", in, in}, {"-o", filepath.Join(dir, ".", "t.html"), in}} {
		var out, errb bytes.Buffer
		if code := viewCmd(args, &out, &errb); code != 2 || !strings.Contains(errb.String(), "refusing") {
			t.Errorf("%v: exit %d %q", args, code, errb.String())
		}
	}
	if b, _ := os.ReadFile(in); string(b) != "0.000000000 n0.0  spawn\n" {
		t.Errorf("input was modified: %q", b)
	}
}

// The line count printed does not include the header line.
func TestViewCountsBodyLines(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "t.txt")
	hdr := `# mangosim-trace-header {"seed":1}` + "\n"
	if err := os.WriteFile(in, []byte(hdr+"0.000000000 n0.0  spawn\n1.000000000 sim   stop\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := viewCmd([]string{in}, &out, &errb); code != 0 || !strings.Contains(out.String(), "2 trace lines") {
		t.Errorf("exit %d out %q err %q", code, out.String(), errb.String())
	}
}
