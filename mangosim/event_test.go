package mangosim

import (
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
