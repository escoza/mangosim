package raftcmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// `raftsim -replay` of a damaged trace body (C2 of the 11-25 replay hunt:
// `head -n 200`; also CRLF and an extra line) is refused with exit 2, never
// exit 1, which raftsim gives a DIFFERS or a violation. The trace is read
// before the guest, so the missing guest of the intact control is what that
// run refuses instead.
func TestRaftsimReplayRefusesDamagedBody(t *testing.T) {
	var body []byte
	for i := range 300 {
		body = fmt.Appendf(body, "0.%09d n0.0 step\n", i)
	}
	good := host.NewHeader([]byte("w"), 1, []string{"-seed", "1"}, disk.Strict).Marshal(body)
	dir := t.TempDir()
	noWasm := filepath.Join(dir, "missing.wasm")
	run := func(name string, file []byte) (int, string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, file, 0o644); err != nil {
			t.Fatal(err)
		}
		var so, se bytes.Buffer
		rc := Main([]string{"-wasm", noWasm, "-replay", p}, &so, &se)
		return rc, so.String() + se.String()
	}
	if rc, out := run("intact.txt", good); rc != 2 || strings.Contains(out, "trace body") || !strings.Contains(out, "missing.wasm") {
		t.Fatalf("intact trace: rc=%d, want 2 for the missing guest only\n%s", rc, out)
	}
	for name, file := range map[string][]byte{
		"head200.txt": good[:bytes.IndexByte(good, '\n')+1+199*len("0.000000000 n0.0 step\n")], // head -n 200: the header and 199 lines
		"crlf.txt":    bytes.ReplaceAll(good, []byte("\n"), []byte("\r\n")),
		"extra.txt":   append(bytes.Clone(good), "9.000000000 sim x\n"...),
	} {
		if rc, out := run(name, file); rc != 2 || !strings.Contains(out, "trace body does not match its header (edited or truncated)") {
			t.Errorf("%s: rc=%d, want 2 and the body refusal\n%s", name, rc, out)
		}
	}
}
