package host

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// ReadTraceFile refuses a body whose sha256 is not the header's
// trace_sha256 (R1 of the 11-25 replay hunt): a damaged file was replayed
// and reported as "not deterministic" with two equal hashes. Every writer
// sets trace_sha256 (Header.Marshal), so a header without it is refused too.
func TestReadTraceFileBodyCheck(t *testing.T) {
	var body []byte
	for i := range 300 {
		body = fmt.Appendf(body, "%d.%09d n0.0 step\n", i/100, i)
	}
	good := NewHeader([]byte("w"), 1, []string{"-seed", "1"}, disk.Strict).Marshal(body)
	line, _, _ := bytes.Cut(good, []byte("\n"))
	h, _, err := ReadTraceFile(good, TraceForRerun)
	if err != nil {
		t.Fatalf("intact file refused: %v", err)
	}
	noSHA := bytes.Replace(good, []byte(`"trace_sha256":"`+h.TraceSHA256+`",`), nil, 1)
	if bytes.Equal(noSHA, good) {
		t.Fatalf("the header has no trace_sha256 key to drop: %s", line)
	}
	flip := bytes.Clone(good)
	flip[len(line)+1+5] ^= 1
	head200 := good[:len(line)+1]
	for i, rest := 0, good[len(line)+1:]; i < 200; i++ {
		l, r, _ := bytes.Cut(rest, []byte("\n"))
		head200 = append(bytes.Clone(head200), append(l, '\n')...)
		rest = r
	}
	const refused = "trace body does not match its header (edited or truncated)"
	for _, tc := range []struct {
		name string
		file []byte
		want string // "" = accepted, else a substring of the error
	}{
		{"intact", good, ""},
		{"intact, empty body", NewHeader([]byte("w"), 1, nil, disk.Strict).Marshal(nil), ""},
		{"one byte flipped", flip, refused},
		{"CRLF", bytes.ReplaceAll(good, []byte("\n"), []byte("\r\n")), refused},
		{"CRLF body only", append(append(bytes.Clone(line), '\n'), bytes.ReplaceAll(body, []byte("\n"), []byte("\r\n"))...), refused},
		{"truncated (head -n 200)", head200, refused},
		{"truncated mid-line", good[:len(good)-3], refused},
		{"last newline dropped", good[:len(good)-1], refused},
		{"body dropped", good[:len(line)+1], refused},
		{"extra trailing line", append(bytes.Clone(good), "9.000000000 sim x\n"...), refused},
		{"extra trailing newline", append(bytes.Clone(good), '\n'), refused},
		{"header without trace_sha256", noSHA, "trace header has no trace_sha256"},
		{"header trace_sha256 not the body's", bytes.Replace(good, []byte(h.TraceSHA256), []byte(strings.Repeat("0", 64)), 1), refused},
	} {
		_, _, err := ReadTraceFile(tc.file, TraceForRerun)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v, want accepted", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}
