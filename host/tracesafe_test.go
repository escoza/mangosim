package host

import "testing"

// TestGuestStr: guest-controlled strings stay byte-identical when printable
// and are quoted when any rune could end or forge a trace line.
func TestGuestStr(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"n0:7000", "n0:7000"},
		{"/tmp/raft/log 1.db", "/tmp/raft/log 1.db"},
		{"/tmp/данные", "/tmp/данные"},
		{"n0:1\n0.000000000 n0.0  unsupported x", `"n0:1\n0.000000000 n0.0  unsupported x"`},
		{"a\rb", `"a\rb"`},
		{"a\tb", `"a\tb"`},
		{"a\x00b", `"a\x00b"`},
		{"a\u2028b", `"a\u2028b"`},
		{"a\xffb", `"a\xffb"`},
	} {
		if got := guestStr(c.in); got != c.want {
			t.Errorf("guestStr(%q) = %s, want %s", c.in, got, c.want)
		}
	}
}
