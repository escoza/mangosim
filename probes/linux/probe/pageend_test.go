package probe

import (
	"bytes"
	"testing"
)

func TestParsePageEnd(t *testing.T) {
	for _, a := range PageEndArms {
		for _, c := range PageEndCells {
			v := PageEndVariant(a, c[0], c[1])
			arm, s, n, ok := ParsePageEnd(v)
			if !ok || arm != a || s != c[0] || n != c[1] || !IsPageEnd(v) {
				t.Errorf("ParsePageEnd(%q) = %q %d %d %v", v, arm, s, n, ok)
			}
		}
	}
	for _, v := range []string{
		"", "pe_", "pe_self", "pe_self_57341", "pe_self_57341_127_1", "pe_selff_57341_127",
		"pe_self_0_127", "pe_self_57341_0", "pe_self_-1_127", "pe_self_57341_+127",
		"pe_self_057341_127", "pe_self_1048576_1", "l1_commit", "xpe_self_57341_127", "pe_self_a_127",
	} {
		if _, _, _, ok := ParsePageEnd(v); ok || IsPageEnd(v) {
			t.Errorf("ParsePageEnd(%q) accepted", v)
		}
	}
}

func TestPageEndCut(t *testing.T) {
	for _, tc := range []struct{ s, n, want int }{
		{57341, 127, 57344}, {57341, 6000, 57344}, {57250, 6000, 57344},
		{57344, 6000, 61440}, {53300, 3000, 54800}, {57343, 1, 57343}, {57343, 2, 57344},
	} {
		if got := PageEndCut(tc.s, tc.n); got != tc.want {
			t.Errorf("PageEndCut(%d, %d) = %d, want %d", tc.s, tc.n, got, tc.want)
		}
	}
}

func TestPageEndData(t *testing.T) {
	b := PageEndData(30, 5)
	if string(b) != "abcdefghijklmnopqrstuvwxyzabcdEFGHI" {
		t.Errorf("PageEndData(30, 5) = %q", b)
	}
}

func TestClassifyPageEnd(t *testing.T) {
	const s, n = 57341, 6000
	v := PageEndVariant("g", s, n)
	d := PageEndData(s, n)
	cut := func(k int) []byte { return append([]byte{}, d[:k]...) }
	zeroAt := func(b []byte, from, to int) []byte { copy(b[from:to], make([]byte, to-from)); return b }
	stale := cut(57344)
	stale[57342] = 'x'
	badPre := cut(s)
	badPre[10] = 0
	for _, tc := range []struct {
		name string
		b    []byte
		want string
	}{
		{"empty", nil, "empty"},
		{"short", cut(4096), "short"},
		{"old", cut(s), "old"},
		{"page data", cut(57344), "data"},
		{"page zero", zeroAt(cut(57344), s, 57344), "zero"},
		{"full data", cut(s + n), "data"},
		{"full zero", zeroAt(cut(s+n), s, s+n), "zero"},
		{"later mixed", zeroAt(cut(61440), 57344, 61440), "mixed"},
		{"tail other", stale, "other"},
		{"prefix hole", badPre, "badprefix"},
		{"prefix of zeros", make([]byte, s), "badprefix"},
		{"over", append(cut(s+n), 'Z'), "over"},
	} {
		if got := ClassifyPageEnd(v, tc.b); got != tc.want {
			t.Errorf("%s: ClassifyPageEnd = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := ClassifyPageEnd("l1_commit", d); got != "other" {
		t.Errorf("unknown variant: %q, want other", got)
	}
	if !bytes.Equal(d[:s], bytes.ToLower(d[:s])) || !bytes.Equal(d[s:], bytes.ToUpper(d[s:])) {
		t.Error("prefix must be lower case and the append upper case")
	}
}
