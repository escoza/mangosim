package checker

import (
	"slices"
	"strings"
	"testing"
)

// The "store unreadable" lines (SPEC.md invariant 25). The fixtures copy the
// shapes of recorded kit runs: a fsync EIO, a kill, then every restart prints
// "FATAL open /data: <the store's own error>" and exits 1 at that instant; and
// rosedb seed 200 (Sync off: a power loss, then "FATAL open /data: invalid
// crc, the data may be corrupted" with no disk error in the run).

// suBase is the restart form: n0 is the server, n1 the client.
var suBase = []string{
	"0.000000000 n0.0  spawn",
	"0.000000000 n1.0  spawn",
	"0.000000000 n1.0  | EV ack scope=harness id=dump-undecided",
	"0.011000000 n0.0  | SERVER up sync true memtable 1048576",
	"1.000000000 n1.0  | EV ack scope=kv id=c0-1",
	"1.000000000 n0.0  | EV effect scope=kv id=c0-1",
	"2.000000000 n0.0  KILL",
	"2.000000000 n0.0  exit 137",
	"2.300000000 n0.1  spawn",
	"2.310000000 n0.1  disk: EIO fsync ino=4",
	"2.312000000 n0.1  disk: fsync ino=4 EIO (pending errseq)",
	"2.500000000 n0.1  | SERVER up sync true memtable 1048576",
	"5.000000000 n0.1  KILL",
	"5.000000000 n0.1  exit 137",
	"7.000000000 n0.2  spawn",
	"7.001000000 n0.2  | FATAL open /data: store table 1 is missing",
	"7.001000000 n0.2  exit 1",
	"19.000000000 n1.0  | EV ack scope=harness id=dump-failed",
	"19.000000000 n1.0  | EV effect scope=harness id=dump-undecided",
	"19.000000000 n1.0  exit 0",
}

const suWant = "store unreadable: n0.2 could not open its store at 7.001000000 (restart): open /data: store table 1 is missing (the last injected disk error on n0 before it was EIO at 2.312000000)"

// suDump is the dump form: the server is up and its dump reopen fails.
var suDump = []string{
	"0.000000000 n0.0  spawn",
	"0.000000000 n1.0  spawn",
	"0.000000000 n1.0  | EV ack scope=harness id=dump-undecided",
	"0.011000000 n0.0  | SERVER up sync true memtable 1048576",
	"1.000000000 n1.0  | EV ack scope=kv id=c0-1",
	"1.000000000 n0.0  | EV effect scope=kv id=c0-1",
	"18.000000000 n0.0  | DUMPERR open /data: store table 4 is missing",
	"19.000000000 n1.0  | EV ack scope=harness id=dump-failed",
	"19.000000000 n1.0  | EV effect scope=harness id=dump-undecided",
}

const suDumpWant = "store unreadable: n0.0 could not open its store at 18.000000000 (dump reopen): open /data: store table 4 is missing (no disk error injected on n0 before it)"

// suEdit returns base with the line holding old replaced by repl (none: the
// line removed), and add appended before the dump-failed ack.
func suEdit(base []string, old string, repl []string, add ...string) []byte {
	var out []string
	for _, l := range base {
		switch {
		case old != "" && strings.Contains(l, old):
			out = append(out, repl...)
			continue
		case strings.Contains(l, "id=dump-failed"):
			out = append(out, add...)
		}
		out = append(out, l)
	}
	return []byte(strings.Join(out, "\n") + "\n")
}

func suLines(r *KitReport) []string {
	var out []string
	for _, v := range r.Violations {
		if v.Class() == "store unreadable" {
			out = append(out, v.Text())
		}
	}
	return out
}

func TestStoreUnreadableRestart(t *testing.T) {
	r := CheckKit(suEdit(suBase, "", nil), KitConfig{})
	got := Texts(r.Violations)
	want := []string{`ack-without-effect: "dump-failed" (scope "harness") acknowledged by n1.0@19s but no effect was ever recorded`, suWant}
	if !slices.Equal(got, want) {
		t.Fatalf("violations\n%q\nwant\n%q", got, want)
	}
	// rosedb seed 200's text, with no disk error in the run.
	tr := suEdit(suBase, "", nil)
	tr = []byte(strings.NewReplacer("store table 1 is missing", "invalid crc, the data may be corrupted",
		"2.310000000 n0.1  disk: EIO fsync ino=4\n", "", "2.312000000 n0.1  disk: fsync ino=4 EIO (pending errseq)\n", "").Replace(string(tr)))
	w := "store unreadable: n0.2 could not open its store at 7.001000000 (restart): open /data: invalid crc, the data may be corrupted (no disk error injected on n0 before it)"
	if got := suLines(CheckKit(tr, KitConfig{})); !slices.Equal(got, []string{w}) {
		t.Fatalf("rosedb shape: %q, want %q", got, w)
	}
}

func TestStoreUnreadableDumpReopen(t *testing.T) {
	r := CheckKit(suEdit(suDump, "", nil), KitConfig{})
	got := Texts(r.Violations)
	want := []string{`ack-without-effect: "dump-failed" (scope "harness") acknowledged by n1.0@19s but no effect was ever recorded`, suDumpWant}
	if !slices.Equal(got, want) {
		t.Fatalf("violations\n%q\nwant\n%q", got, want)
	}
}

// TestStoreUnreadableMatrix: each leg, the in-force rule and the tie, one row
// per way to fail. want is the class lines expected (nil: none).
func TestStoreUnreadableMatrix(t *testing.T) {
	fatal := "7.001000000 n0.2  | FATAL open /data: store table 1 is missing"
	exit := "7.001000000 n0.2  exit 1"
	restartWith := func(text string) []byte {
		return suEdit(suBase, "| FATAL open", []string{"7.001000000 n0.2  | FATAL open /data: " + text})
	}
	dumpWith := func(lines ...string) []byte {
		return suEdit(suDump, "| DUMPERR", lines)
	}
	rows := []struct {
		name string
		tr   []byte
		want []string
	}{
		{"restart own text", suEdit(suBase, "", nil), []string{suWant}},
		{"text EIO linux", restartWith("write MANIFEST: input/output error"), nil},
		{"text EIO wasip1", restartWith("sync: I/O error"), nil},
		{"text ENOSPC", restartWith("write: No space left on device"), nil},
		{"text EROFS", restartWith("create: read-only file system"), nil},
		{"disk EIO at the instant", suEdit(suBase, exit, []string{exit, "7.001000000 n0.2  disk: EIO read ino=4"}), nil},
		{"disk ENOSPC at the instant", suEdit(suBase, exit, []string{exit, "7.001000000 n0.2  disk: ENOSPC write ino=4"}), nil},
		{"disk pending errseq at the instant", suEdit(suBase, exit, []string{exit, "7.001000000 n0.2  disk: fsync ino=4 EIO (pending errseq)"}), nil},
		{"disk lost fsync at the instant", suEdit(suBase, exit, []string{exit, "7.001000000 n0.2  disk: fsync ino=4 LOST"}),
			[]string{suWant}},
		{"disk error at the instant on another node", suEdit(suBase, exit, []string{exit, "7.001000000 n2.0  disk: EIO read ino=4"}), []string{suWant}},
		{"exit at another instant", suEdit(suBase, exit, []string{"7.002000000 n0.2  exit 1"}), nil},
		{"exit 2", suEdit(suBase, exit, []string{"7.001000000 n0.2  exit 2"}), nil},
		{"served before it", suEdit(suBase, fatal, []string{"7.000500000 n0.2  | SERVER up sync true memtable 1048576", fatal}), nil},
		{"served at its instant", suEdit(suBase, fatal, []string{"7.001000000 n0.2  | SERVER up sync true memtable 1048576", fatal}), nil},
		{"served after it", suEdit(suBase, exit, []string{exit, "7.500000000 n0.2  | SERVER up sync true memtable 1048576"}), nil},
		{"later incarnation up", suEdit(suBase, "", nil, "8.000000000 n0.3  spawn", "8.100000000 n0.3  | SERVER up sync true memtable 1048576"), nil},
		// Ties at the ack, one row per guard that compares with its instant:
		// an exit at the ack is not down ("tie at the ack"), a ready line at
		// the ack is up (this row), a line at the ack does not make its
		// incarnation the latest for the dump form ("later incarnation's
		// first line at the ack"), and a DUMPERR at the ack is not in force
		// ("dump open at the ack").
		{"later incarnation up at the ack", suEdit(suBase, "", nil, "8.000000000 n0.3  spawn", "19.000000000 n0.3  | SERVER up sync true memtable 1048576"), nil},
		{"later incarnation only spawned", suEdit(suBase, "", nil, "8.000000000 n0.3  spawn"), []string{suWant}},
		{"later incarnation also fails", suEdit(suBase, "", nil, "8.000000000 n0.3  spawn",
			"8.001000000 n0.3  | FATAL open /data: store table 1 is missing", "8.001000000 n0.3  exit 1"),
			[]string{strings.Replace(strings.Replace(suWant, "n0.2", "n0.3", 1), "7.001000000", "8.001000000", 1)}},
		{"restart-failed ack, unbacked", suEdit(suBase, exit, []string{exit, "7.001000000 n0.2  | EV ack scope=harness id=restart-failed-eio"}), nil},
		{"restart-failed ack, backed", suEdit(suBase, exit, []string{exit, "7.001000000 n0.2  disk: EIO read ino=4", "7.001000000 n0.2  | EV ack scope=harness id=restart-failed-eio"}), nil},
		{"restart-failed ack of another incarnation", suEdit(suBase, "", nil, "8.000000000 n0.3  spawn", "8.001000000 n0.3  | EV ack scope=harness id=restart-failed-x"), []string{suWant}},
		{"tie at the ack", suEdit(suBase, "7.001000000 n0.2", nil,
			"19.000000000 n0.2  | FATAL open /data: store table 1 is missing", "19.000000000 n0.2  exit 1"), nil},
		{"just before the ack", suEdit(suBase, "7.001000000 n0.2", nil,
			"18.999999999 n0.2  | FATAL open /data: store table 1 is missing", "18.999999999 n0.2  exit 1"),
			[]string{strings.ReplaceAll(suWant, "7.001000000", "18.999999999")}},
		{"FATAL not open", suEdit(suBase, fatal, []string{"7.001000000 n0.2  | FATAL replay /data: store table 1 is missing"}), nil},
		{"dump-failed has an effect", suEdit(suBase, "", nil, "18.000000000 n1.0  | EV effect scope=harness id=dump-failed"), nil},
		{"client's own open failure", suEdit(suDump, "| DUMPERR", []string{"3.000000000 n1.0  | FATAL open /data: x", "3.000000000 n1.0  exit 1"}), nil},
		{"refused line", suEdit(suBase, fatal, []string{"7.001000000 n0.2 | FATAL open /data: store table 1 is missing"}), nil},
		{"dump reopen", dumpWith("18.000000000 n0.0  | DUMPERR open /data: store table 4 is missing"), []string{suDumpWant}},
		{"dump close", dumpWith("18.000000000 n0.0  | DUMPERR close: file does not exist"), nil},
		{"dump read journal", dumpWith("18.000000000 n0.0  | DUMPERR read journal: x"), nil},
		{"dump open then close", dumpWith("17.000000000 n0.0  | DUMPERR open /data: store table 4 is missing", "18.000000000 n0.0  | DUMPERR close: x"), nil},
		{"dump close then open", dumpWith("17.000000000 n0.0  | DUMPERR close: x", "18.000000000 n0.0  | DUMPERR open /data: store table 4 is missing"), []string{suDumpWant}},
		{"later incarnation's first line at the ack", dumpWith("18.000000000 n0.0  | DUMPERR open /data: store table 4 is missing", "19.000000000 n0.1  spawn"), []string{suDumpWant}},
		{"dump open at the ack", dumpWith("19.000000000 n0.0  | DUMPERR open /data: store table 4 is missing"), nil},
		{"dump open EIO text", dumpWith("18.000000000 n0.0  | DUMPERR open /data: input/output error"), nil},
		{"dump open with disk error at it", dumpWith("18.000000000 n0.0  | DUMPERR open /data: store table 4 is missing", "18.000000000 n0.0  disk: EIO read ino=2"), nil},
		{"dump open of an earlier incarnation", dumpWith("17.000000000 n0.0  | DUMPERR open /data: store table 4 is missing",
			"17.500000000 n0.0  KILL", "17.500000000 n0.0  exit 137", "18.000000000 n0.1  spawn"), nil},
		{"two servers, node order", suEdit(suBase, "", nil, "8.000000000 n2.0  spawn",
			"8.001000000 n2.0  | FATAL open /data: invalid crc", "8.001000000 n2.0  exit 1"),
			[]string{suWant, "store unreadable: n2.0 could not open its store at 8.001000000 (restart): open /data: invalid crc (no disk error injected on n2 before it)"}},
	}
	if !refusedGuest("7.001000000 n0.2 | FATAL open /data: store table 1 is missing") {
		t.Fatal("the refused-line row's line is not refused by trace.Parse")
	}
	for _, row := range rows {
		if got := suLines(CheckKit(row.tr, KitConfig{})); !slices.Equal(got, row.want) {
			t.Errorf("%s: store unreadable lines\n%q\nwant\n%q", row.name, got, row.want)
		}
	}
}

// TestStoreUnreadableHistory: the clause names the last injected disk error
// of the server's node strictly before the record, any incarnation.
func TestStoreUnreadableHistory(t *testing.T) {
	noErr := func(l string) bool { return strings.Contains(l, "disk:") }
	var clean []string
	for _, l := range suBase {
		if !noErr(l) {
			clean = append(clean, l)
		}
	}
	tail := func(tr []byte) string {
		got := suLines(CheckKit(tr, KitConfig{}))
		if len(got) != 1 {
			t.Fatalf("want one line, got %q", got)
		}
		return got[0][strings.LastIndex(got[0], " ("):]
	}
	cases := []struct {
		name string
		tr   []byte
		want string
	}{
		{"none", suEdit(clean, "", nil), " (no disk error injected on n0 before it)"},
		{"pending errseq last", suEdit(suBase, "", nil), " (the last injected disk error on n0 before it was EIO at 2.312000000)"},
		{"error after it only", suEdit(clean, "", nil, "8.000000000 n0.2  disk: EIO read ino=4"), " (no disk error injected on n0 before it)"},
		{"error on another node", suEdit(clean, "7.000000000 n0.2  spawn", []string{"6.000000000 n2.0  disk: EIO read ino=4", "7.000000000 n0.2  spawn"}), " (no disk error injected on n0 before it)"},
		{"lost fsync is not an error", suEdit(clean, "7.000000000 n0.2  spawn", []string{"6.000000000 n0.1  disk: fsync ino=4 LOST", "7.000000000 n0.2  spawn"}), " (no disk error injected on n0 before it)"},
		{"ENOSPC after the EIO", suEdit(suBase, "7.000000000 n0.2  spawn", []string{"6.500000000 n0.1  disk: ENOSPC write ino=9", "7.000000000 n0.2  spawn"}), " (the last injected disk error on n0 before it was ENOSPC at 6.500000000)"},
	}
	for _, c := range cases {
		if got := tail(c.tr); got != c.want {
			t.Errorf("%s: clause %q, want %q", c.name, got, c.want)
		}
	}
}

// TestStoreUnreadableNeverAlone: the class only adds lines. Removing them
// from CheckKit's violations leaves exactly what ackHasEffect prints without
// them, and every class line follows the dump-failed violation or another
// class line. Over every fixture of this file, plus the excused shapes: an
// unacked run with every server down (dumpNeverRanUnacked) and a backed
// restart-failed ack of the last incarnation.
func TestStoreUnreadableNeverAlone(t *testing.T) {
	fixtures := [][]byte{
		suEdit(suBase, "", nil), suEdit(suDump, "", nil),
		suEdit(suBase, "", nil),
		suEdit(suBase, "7.001000000 n0.2  exit 1", []string{"7.001000000 n0.2  exit 1", "7.001000000 n0.2  disk: EIO read ino=4", "7.001000000 n0.2  | EV ack scope=harness id=restart-failed-eio"}),
		suEdit(suBase, "", nil, "8.000000000 n2.0  spawn", "8.001000000 n2.0  | FATAL open /data: invalid crc", "8.001000000 n2.0  exit 1"),
		suEdit(suBase, "1.000000000 n0.0  | EV effect scope=kv id=c0-1", nil),
		suEdit(suNoReady, "", nil), // no ready line: n0.1 read up, so the dump-failed line is printed
	}
	for i, tr := range fixtures {
		r := CheckKit(tr, KitConfig{})
		evs, _ := ParseEvents(tr)
		base, _ := ackHasEffect(evs, lastIncarnations(tr), restartBacked(tr), dumpExcuseBlocker(tr, evs) == "", nil, nil)
		var kept []string
		prev := ""
		for _, v := range r.Violations {
			if v.Class() == "store unreadable" {
				if !strings.HasPrefix(prev, `ack-without-effect: "dump-failed" (scope "harness")`) && !strings.HasPrefix(prev, "store unreadable:") {
					t.Errorf("fixture %d: %q follows %q", i, v.Text(), prev)
				}
			} else {
				kept = append(kept, v.Text())
			}
			prev = v.Text()
		}
		var want []string
		for _, rule := range kitRules {
			if rule.Name == "ack-has-effect" {
				want = append(want, Texts(base)...)
				continue
			}
			v, _ := rule.Check(evs, KitConfig{}, r)
			want = append(want, Texts(v)...)
		}
		if !slices.Equal(kept, want) {
			t.Errorf("fixture %d: without the class\n%q\nwant\n%q", i, kept, want)
		}
	}
	// Unacked, every server down: the inconclusive excuse, no class line.
	unacked := suEdit(suBase, "1.000000000 n1.0  | EV ack scope=kv id=c0-1", nil)
	unacked = []byte(strings.Replace(string(unacked), "7.001000000 n0.2  exit 1\n", "7.001000000 n0.2  exit 1\n7.001000000 n0.2  disk: EIO read ino=4\n", 1))
	if r := CheckKit(unacked, KitConfig{}); len(r.Violations) != 0 || len(r.Warnings) == 0 {
		t.Errorf("unacked run with every server down: violations %q warnings %q", Texts(r.Violations), r.Warnings)
	}
}

// suNoReady is the restart form on a trace with no ready line anywhere: the
// guest prints none while it serves (as nsq's, dumpfailed.go serverNotDown)
// and fails its open with "FATAL open" and exit 1. n0.0 fails; n0.1 is
// spawned before the ack and, in the base, hangs past it.
var suNoReady = []string{
	"0.000000000 n0.0  spawn",
	"0.000000000 n1.0  spawn",
	"0.000000000 n1.0  | EV ack scope=harness id=dump-undecided",
	"0.011000000 n0.0  | FATAL open /data: store table 1 is missing",
	"0.011000000 n0.0  exit 1",
	"0.311000000 n0.1  spawn",
	"19.000000000 n1.0  | EV ack scope=harness id=dump-failed",
	"19.000000000 n1.0  | EV effect scope=harness id=dump-undecided",
	"19.000000000 n1.0  exit 0",
}

const suNoReadyWant = "store unreadable: n0.0 could not open its store at 0.011000000 (restart): open /data: store table 1 is missing (no disk error injected on n0 before it)"

// TestStoreUnreadableNoReadyLine: a server with no ready line anywhere. The
// class has no serverNotDown fallback to the last incarnation: it reads the
// latest incarnation that exited strictly before the ack, so the two readings
// differ wherever a later incarnation has no exit line before the ack. up is
// the server serverNotDown names at the ack ("" when it shows every server
// down); want, the class lines (nil: none).
func TestStoreUnreadableNoReadyLine(t *testing.T) {
	const fatal1 = "| FATAL open /data: store table 1 is missing"
	const want1 = "store unreadable: n0.1 could not open its store at 7.001000000 (restart): open /data: store table 1 is missing (no disk error injected on n0 before it)"
	rows := []struct {
		name string
		tr   []byte
		up   string
		want []string
	}{
		// n0.1 only spawned, hung in its open: serverNotDown names n0.1 up
		// (its fallback), but the class still names n0.0's exit 1.
		{"later incarnation only spawned", suEdit(suNoReady, "", nil), "n0.1", []string{suNoReadyWant}},
		// n0.1 ready before the ack: the node now has a ready line, n0.1 is
		// the latest one up and not a failed open: no record.
		{"later incarnation ready", suEdit(suNoReady, "", nil, "7.000000000 n0.1  | SERVER up sync true memtable 1048576"), "n0.1", nil},
		// n0.1's own failed open before the ack: it is the latest exit, so
		// its record replaces n0.0's.
		{"later incarnation also fails", suEdit(suNoReady, "", nil, "7.001000000 n0.1  "+fatal1, "7.001000000 n0.1  exit 1"), "", []string{want1}},
		// n0.1's failed open at the ack's own instant is not strictly before
		// it: n0.0's record stays in force (the tie fails closed).
		{"later incarnation fails at the ack", suEdit(suNoReady, "", nil, "19.000000000 n0.1  "+fatal1, "19.000000000 n0.1  exit 1"), "n0.1", []string{suNoReadyWant}},
		// n0.1's failed open after the ack: nothing after the ack counts.
		{"later incarnation fails after the ack", suEdit(suNoReady, "n1.0  exit 0", []string{"19.000000000 n1.0  exit 0", "25.000000000 n0.1  " + fatal1, "25.000000000 n0.1  exit 1"}), "n0.1", []string{suNoReadyWant}},
		// n0.1 exits 0 before the ack: its exit line makes it the one read,
		// and it is no failed open: no record, not n0.0's.
		{"later incarnation exits 0", suEdit(suNoReady, "", nil, "7.001000000 n0.1  exit 0"), "n0.1", nil},
	}
	for _, row := range rows {
		evs, _ := ParseEvents(row.tr)
		dump, _ := dumpFailedAck(evs)
		if got := serverNotDown(row.tr, dump); got != row.up {
			t.Errorf("%s: serverNotDown %q, want %q", row.name, got, row.up)
		}
		if got := suLines(CheckKit(row.tr, KitConfig{})); !slices.Equal(got, row.want) {
			t.Errorf("%s: store unreadable lines\n%q\nwant\n%q", row.name, got, row.want)
		}
	}
}
