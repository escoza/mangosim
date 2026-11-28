package host

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/internal/exporttree"
	"go.escoza.com/mangosim/trace"
)

// The step-10 differential guard: FaultLines reads every line through
// trace.Parse (the strict reader of the shapes host/sim.go tracef prints),
// as shard.Analyze did in step 10a; faultLinesFields below is the previous
// reader, which split each line with strings.SplitN(l, " ", 3) and kept the
// time and who words as printed. The two must agree on every real recorded
// trace (they do: the host prints every line either in the exact shape
// trace.Parse accepts — whose message Parse keeps as printed, so the
// normalised line is byte-for-byte the old one — or as the output of a
// spawned child, "<node>/p<pid> | message" (host/proc.go:420), which Parse
// refuses and matched no fault arm before either), and they differ by
// design on malformed lines, which the hand rows in
// TestFaultLinesLineShapes pin: a malformed line yields nothing under the
// new reader, where the old split guessed a time and a who out of it.

// faultLinesFields is FaultLines as it was before it read through
// trace.Parse: the strings.SplitN reader, kept only for the differential
// tests below. The differential checks how a line is split, not which
// kinds count, so its arms follow FaultLines' (plan.go): kinds added after
// step 10d (SLOW IO, CROSS-FILE, the deferred-kill variants) are kept here too.
func faultLinesFields(tr []byte) []string {
	var out []string
	for _, l := range strings.Split(string(tr), "\n") {
		f := strings.SplitN(l, " ", 3)
		if len(f) < 3 {
			continue
		}
		at, who, msg := f[0], f[1], strings.TrimLeft(f[2], " ")
		switch {
		case who == "sim" && strings.HasPrefix(msg, "plan "):
		case who == "sim" && strings.HasPrefix(msg, "isolate-leader"):
			msg = "isolate-leader"
		case who == "sim":
			continue
		case trace.IsKillDeferred(msg):
			msg = "KILL" // the kill's instant; whether it found the guest in a disk wait, and which, depends on the build
		case msg == "spawn", msg == "KILL", msg == "KILL (power loss)", msg == "KILL (power loss, process down)",
			strings.HasPrefix(msg, "PAUSE until "), strings.HasPrefix(msg, "CLOCK STEP "), strings.HasPrefix(msg, "SLOW DISK "),
			strings.HasPrefix(msg, "DISK FULL "), strings.HasPrefix(msg, "BAD RANGE "), strings.HasPrefix(msg, "FS READ-ONLY "),
			strings.HasPrefix(msg, "FS SHUTDOWN "), strings.HasPrefix(msg, "SLOW IO "), strings.HasPrefix(msg, trace.CrossFileWord+" "):
		default:
			continue
		}
		out = append(out, at+" "+who+" "+msg)
	}
	return out
}

// traceFiles is every recorded trace under the repo's testdata: the corpus
// traces and every *.trace, *.trace.gz and *.txt.gz under a testdata
// directory (the adapters' and targets' recorded runs). Copied from
// shard/faults_diff_test.go (step 10a): a _test.go helper is not importable
// across packages, so the walk lives once per ported reader.
func traceFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		dir, base := filepath.Split(p)
		if !strings.Contains(filepath.ToSlash(dir), "/testdata/") {
			return nil
		}
		for _, suf := range []string{".trace", ".trace.gz", ".txt.gz"} {
			if strings.HasSuffix(base, suf) {
				out = append(out, p)
				return nil
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The export (scripts/export.sh) ships 51 of the traces (it denies the
	// held findings' traces), so it has its own floor.
	exporttree.Floor(t, len(out), 80, 45, "trace files under testdata")
	return out
}

// readTraceFile decompresses .gz trace files and reads the rest as-is.
// Copied from shard/faults_diff_test.go with traceFiles.
func readTraceFile(t *testing.T, p string) []byte {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(p, ".gz") {
		return raw
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// parsesAnyLine reports whether any line of tr parses as a Guest or Host
// line: the vacuous-run guard of TestFaultLinesMatchesFieldsReaderOnTestdata
// (a trace that decodes to nothing — a .gz read raw — agrees with itself).
// Copied from shard/faults_diff_test.go with traceFiles.
func parsesAnyLine(tr []byte) bool {
	for _, l := range strings.Split(string(tr), "\n") {
		switch trace.Parse(l).Kind {
		case trace.Guest, trace.Host:
			return true
		}
	}
	return false
}

// firstDifferingLine is the first line the two readers normalise
// differently, "" when there is none.
func firstDifferingLine(tr []byte) string {
	old, newc := faultLinesFields(tr), FaultLines(tr)
	for i := 0; i < max(len(old), len(newc)); i++ {
		var o, n string
		if i < len(old) {
			o = old[i]
		}
		if i < len(newc) {
			n = newc[i]
		}
		if o != n {
			return o + " ||| " + n
		}
	}
	return ""
}

// The new FaultLines (trace.Parse per line) and the old SplitN-based reader
// agree on every recorded trace in the repo's testdata, line for line. A
// difference here means a real host line shape the strict reader refuses:
// report the file and the line, do not adjust either reader to hide it.
// Every file must also decode to a real trace — at least one Guest or Host
// line — so a trace read as raw bytes (a .gz that was not decompressed)
// cannot pass vacuously, and the two readers must together have normalised
// a real number of fault lines, so a reader that returns nothing cannot
// agree with itself into a pass.
func TestFaultLinesMatchesFieldsReaderOnTestdata(t *testing.T) {
	files := traceFiles(t)
	normalised := 0
	for _, p := range files {
		tr := readTraceFile(t, p)
		if !parsesAnyLine(tr) {
			t.Errorf("%s: no Guest or Host line in %d bytes of trace; the file did not decode", p, len(tr))
			return
		}
		old, newc := faultLinesFields(tr), FaultLines(tr)
		normalised += len(old)
		if !slices.Equal(old, newc) {
			t.Errorf("%s: SplitN reader %q, trace.Parse %q; first differing line %q",
				p, old, newc, firstDifferingLine(tr))
			return
		}
	}
	if normalised < 50 {
		t.Fatalf("the two readers together normalised only %d fault lines over %d traces; the corpus walk or the readers are broken", normalised, len(files))
	}
	t.Logf("%d trace files, all equal; %d fault lines normalised", len(files), normalised)
}

// The line shapes where the strict reader and the SplitN reader meet or
// differ: a line whose prefix is not exactly as tracef prints it (" | " one
// byte off, padding of the wrong width, a time with another fraction width)
// is refused, so it normalises to nothing, where the old split guessed a
// time and a who out of it — fail-closed: an edited trace cannot claim a
// fault with a guessed prefix. A well-formed line's message is kept as
// printed, double spaces, tabs and a trailing \r included, so the
// normalised line is byte-for-byte the old one. diff names the designed
// difference; an empty diff means the row must read the same both ways.
func TestFaultLinesLineShapes(t *testing.T) {
	for _, c := range []struct {
		name string   // the row's name
		tr   string   // the trace
		want []string // what the new reader must return
		diff string   // "" = the SplitN reader returns the same; else the designed difference
	}{
		{"empty trace", "", nil, ""},
		{"plan line kept as printed", "1.000000000 sim   plan slow-disk n0 x57 at 3.612435573s for 3.985344811s\n",
			[]string{"1.000000000 sim plan slow-disk n0 x57 at 3.612435573s for 3.985344811s"}, ""},
		{"isolate-leader collapsed to its verb", "1.000000000 sim   isolate-leader oneway=false 4.590177252s..5.368592116s\n",
			[]string{"1.000000000 sim isolate-leader"}, ""},
		{"isolate-leader: spelling collapses too", "1.000000000 sim   isolate-leader: n0\n",
			[]string{"1.000000000 sim isolate-leader"}, ""},
		{"other sim line skipped", "1.000000000 sim   run begin\n", nil, ""},
		{"sim who, non-sim message skipped", "1.000000000 sim   KILL\n", nil, ""},
		{"kill kept", "1.000000000 n0.0  KILL\n", []string{"1.000000000 n0.0 KILL"}, ""},
		{"deferred kill mapped to KILL", "1.000000000 n0.0  KILL (deferred: fsync in progress)\n",
			[]string{"1.000000000 n0.0 KILL"}, ""},
		{"power-loss spellings kept", "1.000000000 n0.0  KILL (power loss)\n2.000000000 n1.0  KILL (power loss, process down)\n",
			[]string{"1.000000000 n0.0 KILL (power loss)", "2.000000000 n1.0 KILL (power loss, process down)"}, ""},
		{"bare spawn kept (sim.go's restart)", "1.000000000 n0.0  spawn\n", []string{"1.000000000 n0.0 spawn"}, ""},
		{"spawn by line matched no arm before either", "1.000000000 n0.0  spawn by n1.0: sh -c a | b\n", nil, ""},
		{"window faults kept", "1.000000000 n0.0  PAUSE until 5\n2.000000000 n0.0  CLOCK STEP +2s\n3.000000000 n0.0  SLOW DISK 2s\n" +
			"4.000000000 n0.0  DISK FULL until 9\n5.000000000 n0.0  BAD RANGE ino=7 [a,b) until 9\n" +
			"6.000000000 n0.0  FS READ-ONLY until 9\n7.000000000 n0.0  FS SHUTDOWN until 9\n",
			[]string{"1.000000000 n0.0 PAUSE until 5", "2.000000000 n0.0 CLOCK STEP +2s", "3.000000000 n0.0 SLOW DISK 2s",
				"4.000000000 n0.0 DISK FULL until 9", "5.000000000 n0.0 BAD RANGE ino=7 [a,b) until 9",
				"6.000000000 n0.0 FS READ-ONLY until 9", "7.000000000 n0.0 FS SHUTDOWN until 9"}, ""},
		{"net line matched no arm before either", "1.000000000 net   conn=1 DROP seg (partition)\n", nil, ""},
		{"guest line skipped", "1.000000000 n1.0  | put k0\n", nil, ""},
		{"guest line quoting a fault word skipped", "1.000000000 n1.0  | KILL\n", nil, ""},
		{"child process line skipped as before", "1.000000000 n0.0/p4 | FINAL from-a-child\n", nil, ""},
		{"child who on a host line reads the same", "1.000000000 n0.0/p4 KILL\n",
			[]string{"1.000000000 n0.0/p4 KILL"}, ""},
		{"message kept as printed (double space)", "1.000000000 n0.0  SLOW DISK  2s\n",
			[]string{"1.000000000 n0.0 SLOW DISK  2s"}, ""},
		{"message kept as printed (tab)", "1.000000000 n0.0  PAUSE until 5\twanted\n",
			[]string{"1.000000000 n0.0 PAUSE until 5\twanted"}, ""},
		{"message kept as printed (trailing CR)", "1.000000000 n0.0  PAUSE until 5\r\n",
			[]string{"1.000000000 n0.0 PAUSE until 5\r"}, ""},
		{"who of width 5 needs no pad", "1.000000000 n12.0 KILL\n", []string{"1.000000000 n12.0 KILL"}, ""},
		// ParseTime accepts a leading-zero seconds field (its decimal() allows
		// leading zeros; the fraction is pinned to exactly 9 digits, so no
		// fraction spelling is accepted that a re-format would print
		// differently). A time re-formatted from Pre.T ("‹sec›.‹frac zero-padded
		// to 9›") would drop the zero: "01.000000000" → "1.000000000". The rows
		// pin the output time token byte-identical to the input's.
		{"leading-zero seconds kept as printed", "01.000000000 n0.0  KILL\n",
			[]string{"01.000000000 n0.0 KILL"}, ""},
		{"two leading-zero seconds kept as printed", "007.123456789 n0.0  SLOW DISK 2s\n",
			[]string{"007.123456789 n0.0 SLOW DISK 2s"}, ""},
		{"fewer than three words skipped", "KILL\nn0.0 KILL\n\n", nil, ""},
		{"trailing space matched no arm before either", "1.000000000 n0.0  KILL \n", nil, ""},
		{"word prefix of a host word matched no arm", "1.000000000 n0.0  KILLS\n", nil, ""},
		{"trailing comment matched no arm before either", "1.000000000 n0.0  KILL # note\n", nil, ""},
		{"untimed line with three words skipped", "seed 7 args x\n", nil, ""},
		{"trace header line skipped", "# mangosim-trace-header {\"seed\":7}\n", nil, ""},
		{"time fraction of 8 digits refused", "1.20000000 n0.0  KILL\n", nil,
			"the SplitN reader guesses the loose time: 1.2 n0.0 KILL"},
		{"who pad short refused", "1.000000000 n0.0 KILL\n", nil,
			"the SplitN reader accepts the missing pad: 1.000000000 n0.0 KILL"},
		{"who pad long refused", "1.000000000 n0.0   KILL\n", nil,
			"the SplitN reader trims the extra pad: 1.000000000 n0.0 KILL"},
		{"two-byte first word with a bar refused", "1.000000000 n0.0  FS READ-ONLY until 5 | note\n", nil,
			"the SplitN reader accepts the quoted bar: 1.000000000 n0.0 FS READ-ONLY until 5 | note"},
	} {
		got := FaultLines([]byte(c.tr))
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		if (c.diff == "") != slices.Equal(got, faultLinesFields([]byte(c.tr))) {
			if c.diff == "" {
				t.Errorf("%s: the SplitN reader disagrees (%q) where the two agree by design", c.name, faultLinesFields([]byte(c.tr)))
			} else {
				t.Errorf("%s: the SplitN reader agrees (%q) where the row says the readers differ: %s", c.name, faultLinesFields([]byte(c.tr)), c.diff)
			}
		}
	}
}
