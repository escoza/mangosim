package mangosim

import (
	"strings"
	"testing"
	"time"
)

func TestFormat(t *testing.T) {
	for _, c := range []struct {
		kind string
		kv   []any
		want string
	}{
		{"effect", []any{"id", "pay-1"}, "EV effect id=pay-1"},
		{"lease.acquire", []any{"lease", "L", "ttl", 150 * time.Millisecond, "token", 7}, "EV lease.acquire lease=L ttl=150ms token=7"},
		{"x", nil, "EV x"},
		{"x", []any{"a", "b c", "d", `q"r`, "e", ""}, `EV x a="b c" d="q\"r" e=""`},
		{"x", []any{"odd"}, `EV x odd=""`},
		{"bad kind", []any{"a b", "v", "k=", 1}, "EV bad_kind a_b=v k_=1"},
		{"x", []any{"nl", "a\nb"}, `EV x nl="a\nb"`},
		{"", nil, "EV _"},
	} {
		if got := Format(c.kind, c.kv...); got != c.want {
			t.Errorf("Format(%q, %v) = %q, want %q", c.kind, c.kv, got, c.want)
		}
	}
}

// TestEventNativeNoMarker verifies that native (!wasip1) builds write plain
// "EV <kind> ...\n" with no record-separator marker byte.
func TestEventNativeNoMarker(t *testing.T) {
	for rep := 0; rep < 2; rep++ {
		got := stdout(t, func() { Event("effect", "id", "pay-1") })
		if want := "EV effect id=pay-1\n"; got != want {
			t.Errorf("rep %d: Event stdout = %q, want %q", rep, got, want)
		}
		if strings.Contains(got, "\x1e") {
			t.Errorf("rep %d: native Event wrote marker byte: %q", rep, got)
		}
	}
}
