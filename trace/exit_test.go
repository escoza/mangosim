package trace

import (
	"slices"
	"strings"
	"testing"
)

// TestExitLineShapes pins Exits' acceptance, line by line: an exit is a
// Host line whose who parses with ParseWho and whose message is `exit`
// followed by one space and a non-empty run of ASCII digits, with the time
// and who words copied as printed. Every other shape a malformed or edited
// trace can hold is no exit, including the shapes the pre-Parse regex
// reader guessed a time and a who out of (missing or extra pad, a tab gap,
// an out-of-range time or who); each one that IsExitLine calls
// exit-looking comes back in refused, as printed, so a caller cannot drop
// it in silence. Guest lines quoting an exit are neither.
func TestExitLineShapes(t *testing.T) {
	for _, c := range []struct {
		name string // the row's name
		tr   string // the trace
		want []Exit // the exits Exits must return (nil = none)
		ref  bool   // the trace's first line must come back refused, as the only refused line
	}{
		{"empty trace", "", nil, false},
		{"well-formed exit", "1.000000000 n0.0  exit 2\n",
			[]Exit{{At: "1.000000000", Who: "n0.0", Node: 0, Code: "2"}}, false},
		{"leading-zero seconds kept as printed", "01.000000000 n0.0  exit 2\n",
			[]Exit{{At: "01.000000000", Who: "n0.0", Node: 0, Code: "2"}}, false},
		{"who with a leading-zero inc kept as printed", "1.000000000 n0.007 exit 2\n",
			[]Exit{{At: "1.000000000", Who: "n0.007", Node: 0, Code: "2"}}, false},
		{"who of width 5 needs no pad (server)", "1.000000000 n0.10 exit 1\n",
			[]Exit{{At: "1.000000000", Who: "n0.10", Node: 0, Code: "1"}}, false},
		{"who of width 5 needs no pad (client)", "1.000000000 n12.0 exit 1\n",
			[]Exit{{At: "1.000000000", Who: "n12.0", Node: 12, Code: "1"}}, false},
		{"code 0 read as printed", "1.000000000 n0.0  exit 0\n",
			[]Exit{{At: "1.000000000", Who: "n0.0", Node: 0, Code: "0"}}, false},
		{"code 137 read as printed", "1.000000000 n0.0  exit 137\n",
			[]Exit{{At: "1.000000000", Who: "n0.0", Node: 0, Code: "137"}}, false},
		{"code 136 read as printed", "1.000000000 n0.0  exit 136\n",
			[]Exit{{At: "1.000000000", Who: "n0.0", Node: 0, Code: "136"}}, false},
		{"code 00 is 00, not 0", "1.000000000 n0.0  exit 00\n",
			[]Exit{{At: "1.000000000", Who: "n0.0", Node: 0, Code: "00"}}, false},
		{"non-exit host lines yield nothing", "1.000000000 n0.0  disk: ok\n1.000000000 n0.0  exit 3\n",
			[]Exit{{At: "1.000000000", Who: "n0.0", Node: 0, Code: "3"}}, false},
		// The digit guard's boundaries, {-1, 0, +1} on both conjuncts ('/' is
		// '0'-1, ':' is '9'+1), alone and inside a multi-digit code.
		{"code '/' ('0'-1) refused", "1.000000000 n0.0  exit /\n", nil, true},
		{"code '0' is the lower bound", "1.000000000 n0.0  exit 0\n",
			[]Exit{{At: "1.000000000", Who: "n0.0", Node: 0, Code: "0"}}, false},
		{"code '9' is the upper bound", "1.000000000 n0.0  exit 9\n",
			[]Exit{{At: "1.000000000", Who: "n0.0", Node: 0, Code: "9"}}, false},
		{"code ':' ('9'+1) refused", "1.000000000 n0.0  exit :\n", nil, true},
		{"code '1/' refused", "1.000000000 n0.0  exit 1/\n", nil, true},
		{"code '1:' refused", "1.000000000 n0.0  exit 1:\n", nil, true},
		{"code '/1' refused", "1.000000000 n0.0  exit /1\n", nil, true},
		{"code ':1' refused", "1.000000000 n0.0  exit :1\n", nil, true},
		{"code '10' and '19' read as printed", "1.000000000 n0.0  exit 10\n1.000000000 n0.0  exit 19\n",
			[]Exit{{At: "1.000000000", Who: "n0.0", Node: 0, Code: "10"}, {At: "1.000000000", Who: "n0.0", Node: 0, Code: "19"}}, false},
		{"signed code is no exit", "1.000000000 n0.0  exit +1\n", nil, true},
		{"negative code is no exit", "1.000000000 n0.0  exit -1\n", nil, true},
		{"empty code is no exit", "1.000000000 n0.0  exit \n", nil, true},
		{"trailing CR is no exit", "1.000000000 n0.0  exit 1\r\n", nil, true},
		{"trailing space is no exit", "1.000000000 n0.0  exit 1 \n", nil, true},
		{"comment after the code is no exit", "1.000000000 n0.0  exit 1 # x\n", nil, true},
		{"second word after the code is no exit", "1.000000000 n0.0  exit 1 extra\n", nil, true},
		{"double space before the code is no exit", "1.000000000 n0.0  exit  1\n", nil, true},
		{"guest line quoting exit is neither", "1.000000000 n0.0  | exit 1\n", nil, false},
		{"guest line quoting exit 0 is neither", "1.000000000 n0.0  | exit 0\n", nil, false},
		{"spawned child's line is no exit", "1.000000000 n0.0/p4 exit 1\n", nil, true},
		{"child who on a padded host line is no exit", "1.000000000 n0.0/p4  exit 1\n", nil, true},
		{"bare word and empty line are no exit", "exit 1\n\n", nil, true},
		{"time with 8 fraction digits is no exit", "1.00000000 n0.0  exit 1\n", nil, true},
		{"missing pad refused", "1.000000000 n0.0 exit 1\n", nil, true},
		{"extra pad refused", "1.000000000 n0.0   exit 1\n", nil, true},
		{"tab gap refused", "1.000000000 n0.0\t exit 1\n", nil, true},
		{"time past the int64 nanosecond range refused", "99999999999.000000000 n0.0  exit 2\n", nil, true},
		{"who past the int32 node range refused", "1.000000000 n3000000000.0  exit 2\n", nil, true},
		{"a refused line keeps its well-formed neighbours", "1.000000000 n0.0 exit 1\n1.000000000 n0.0  exit 2\n",
			[]Exit{{At: "1.000000000", Who: "n0.0", Node: 0, Code: "2"}}, true},
	} {
		var wantRef []string // the refused lines Exits must return (nil = none)
		if c.ref {
			first, _, _ := strings.Cut(c.tr, "\n")
			wantRef = []string{first}
		}
		got, ref := Exits([]byte(c.tr))
		if !slices.Equal(got, c.want) || !slices.Equal(ref, wantRef) {
			t.Errorf("%s: Exits(%q) = %v, refused %q; want %v, refused %q", c.name, c.tr, got, ref, c.want, wantRef)
		}
	}
	// The split itself, as a reader sees it: the who line alone is no exit
	// and not exit-looking; the exit word on the next line is refused.
	if got, ref := Exits([]byte("1.000000000 n0.0\nexit 1\n")); got != nil || !slices.Equal(ref, []string{"exit 1"}) {
		t.Errorf("newline split: Exits = %v, refused %q; want none, refused [\"exit 1\"]", got, ref)
	}
	// Every refused line comes back, in trace order (not only the first or
	// the last), around a taken exit.
	tr := "1.000000000 n0.0 exit 1\n1.000000000 n0.0  exit 2\n1.000000000 n1.0 exit 3\n"
	wantRef := []string{"1.000000000 n0.0 exit 1", "1.000000000 n1.0 exit 3"}
	if got, ref := Exits([]byte(tr)); len(got) != 1 || !slices.Equal(ref, wantRef) {
		t.Errorf("two refused lines: Exits = %v, refused %q; want one exit, refused %q", got, ref, wantRef)
	}
}

// TestIsExitLineShapes pins the exit-looking rule that Exits' refused list
// and checker's dump-failed excuse share: a field among the first three,
// before any "|", that starts with "exit".
func TestIsExitLineShapes(t *testing.T) {
	for _, c := range []struct {
		line string // the line
		want bool   // IsExitLine's answer
	}{
		{"1.000000000 n0.0  exit 1", true},
		{"exit 1", true},
		{"1.000000000 exit", true},
		{"1.000000000 n0.0  exited", true},
		{"1.000000000 n0.0  disk: exit", false}, // fourth field
		{"1.000000000 n0.0  | exit 1", false},   // guest text
		{"| exit 1", false},
		{"1.000000000 n0.0  disk: EIO", false},
		{"", false},
	} {
		if got := IsExitLine(c.line); got != c.want {
			t.Errorf("IsExitLine(%q) = %v, want %v", c.line, got, c.want)
		}
	}
}

// TestWhoLineShapes pins WhoLines' two kinds and refusals: a host line
// keeps its message, a guest line keeps the writer's "| " as part of the
// text, a child who is refused by name, and a malformed prefix yields
// nothing.
func TestWhoLineShapes(t *testing.T) {
	for _, c := range []struct {
		name string    // the row's name
		tr   string    // the trace
		want []WhoLine // the lines WhoLines must return (nil = none)
	}{
		{"empty trace", "", nil},
		{"host line keeps its message", "1.000000000 n0.0  disk: EIO\n",
			[]WhoLine{{At: "1.000000000", Who: "n0.0", Text: "disk: EIO"}}},
		{"guest line keeps the writer's bar", "1.000000000 n0.0  | FATAL: role lost\n",
			[]WhoLine{{At: "1.000000000", Who: "n0.0", Text: "| FATAL: role lost"}}},
		{"host exit line kept", "1.000000000 n0.0  exit 1\n",
			[]WhoLine{{At: "1.000000000", Who: "n0.0", Text: "exit 1"}}},
		{"non-node who refused", "1.000000000 client1 disk: EIO\n", nil},
		{"spawned child's line refused", "1.000000000 n0.0/p4 disk: EIO\n", nil},
		{"missing pad refused", "1.000000000 n0.0 disk: EIO\n", nil},
		{"untimed line yields nothing", "disk: EIO\n", nil},
	} {
		if got := WhoLines([]byte(c.tr)); !slices.Equal(got, c.want) {
			t.Errorf("%s: WhoLines(%q) = %v, want %v", c.name, c.tr, got, c.want)
		}
	}
}

// TestChildGuestLineShapes pins ChildGuestLine's acceptance, one conjunct
// at a time at {-1, 0, +1} around a well-formed child line: the field count
// (2, 3, 4), the third field being "|", the pid after "/p" (empty, one
// digit, two and three digits, the digit bounds and their neighbours '/'
// and ':', a non-digit), the who before "/p" (a node name or not) and the
// time word (as tracef prints it or not). It is the one refused-line path
// the paxi checker drops in silence, so every shape it is not sure is a
// child's guest output must come back false.
func TestChildGuestLineShapes(t *testing.T) {
	for _, c := range []struct {
		line  string // the line
		at    int64  // the time ChildGuestLine must return
		guest bool   // its answer
	}{
		{"1.000000000 n0.0/p4 | x", 1e9, true}, // the well-formed child line
		// the field count
		{"1.000000000 n0.0/p4", 0, false},
		{"1.000000000 n0.0/p4 |", 1e9, true},
		{"1.000000000 n0.0/p4 | x y", 1e9, true},
		{"", 0, false},
		// the third field is the bar
		{"1.000000000 n0.0/p4 x", 0, false},
		{"1.000000000 n0.0/p4 || x", 0, false},
		{"1.000000000 n0.0/p4 |x", 0, false},
		{"1.000000000 n0.0/p4 exit 0", 0, false}, // a child's host exit line is not its output
		// the pid
		{"1.000000000 n0.0/p | x", 0, false},
		{"1.000000000 n0.0/p0 | x", 1e9, true},
		{"1.000000000 n0.0/p9 | x", 1e9, true},
		{"1.000000000 n0.0/p12 | x", 1e9, true},
		{"1.000000000 n0.0/p123 | x", 1e9, true},
		{"1.000000000 n0.0/p/ | x", 0, false},
		{"1.000000000 n0.0/p: | x", 0, false},
		{"1.000000000 n0.0/p4x | x", 0, false},
		{"1.000000000 n0.0/px4 | x", 0, false},
		{"1.000000000 n0.0/p-4 | x", 0, false},
		{"1.000000000 n0.0 | x", 0, false}, // no "/p": a node's own line
		// the who
		{"1.000000000 n0/p4 | x", 0, false},
		{"1.000000000 x0.0/p4 | x", 0, false},
		{"1.000000000 /p4 | x", 0, false},
		{"1.000000000 n12.3/p4 | x", 1e9, true},
		{"1.000000000 n3000000000.0/p4 | x", 0, false},
		// the time
		{"1.00000000 n0.0/p4 | x", 0, false},
		{"1.0000000000 n0.0/p4 | x", 0, false},
		{"x n0.0/p4 | x", 0, false},
		{"12.000000005 n0.0/p4 | x", 12000000005, true},
	} {
		if at, guest := ChildGuestLine(c.line); at != c.at || guest != c.guest {
			t.Errorf("ChildGuestLine(%q) = (%d, %v), want (%d, %v)", c.line, at, guest, c.at, c.guest)
		}
	}
}
