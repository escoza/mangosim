package shard

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/internal/exporttree"
	"go.escoza.com/mangosim/trace"
)

// The step-10 differential guard: Analyze reads every line through
// trace.Parse (the strict reader of the shapes host/sim.go tracef prints);
// analyzeFields below is the previous reader, which split lines with
// strings.Fields and took any third field "|" as the guest separator. The
// two must agree on every real recorded trace (they do: the host prints
// every line either in the exact shape trace.Parse accepts, or as the
// output of a spawned child, "<node>/p<pid> | message" (host/proc.go:420),
// which Parse refuses and Analyze counts for the window through
// trace.ChildGuestLine), and they differ by design on malformed lines, which the
// hand rows in TestAnalyzeLineShapes pin: a malformed line counts for
// neither the window nor a fault under the new reader.

// parseAtFields is the old parseAt, Analyze's previous time parse: any
// "<int>.<int>", whatever the fraction's width.
func parseAtFields(s string) (time.Duration, bool) {
	sec, ns, ok := strings.Cut(s, ".")
	if !ok {
		return 0, false
	}
	a, err1 := strconv.ParseInt(sec, 10, 64)
	b, err2 := strconv.ParseInt(ns, 10, 64)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return time.Duration(a)*time.Second + time.Duration(b), true
}

// fieldsFaults is the old reader's fault switch: the kinds one host line
// claims, by who and the message re-joined from fields. Its arms are
// origin/main's Analyze arms as of #927 (the disk-state windows included),
// so the differential test compares only how a line is read.
func fieldsFaults(who, msg string) []string {
	node := strings.HasPrefix(who, "n") && who != "net"
	add := func(ks ...string) []string { return ks }
	switch {
	case who == "net" && strings.HasPrefix(msg, "held ") && strings.Contains(msg, " by partition"):
		return add(FaultHeld)
	case who == "net" && strings.HasPrefix(msg, "conn=") && strings.Contains(msg, " DROP ") &&
		(strings.HasSuffix(msg, "(partition)") || strings.HasSuffix(msg, "(partition, in flight)")):
		return add(FaultDropped)
	case who == "net" && strings.HasPrefix(msg, "conn=") && strings.Contains(msg, " DROP ") &&
		strings.Contains(msg, "(RTO resend across partition: ") && strings.HasSuffix(msg, " gives up)"):
		return add(FaultDropped, FaultMsgLost)
	case who == "net" && strings.HasPrefix(msg, "conn=") && (strings.Contains(msg, " LOST ") || strings.HasSuffix(msg, " RESET fault")):
		return add(FaultMsgLost)
	case node && (msg == "KILL" || msg == "KILL (deferred: fsync in progress)"):
		return add(FaultKill)
	case node && (msg == "KILL (power loss)" || msg == "KILL (power loss, process down)"):
		return add(FaultPowerLoss)
	case node && disk.IsFaultTrace(msg):
		return add(FaultDiskErr)
	case node && strings.HasPrefix(msg, "PAUSE until"):
		return add(FaultPause)
	case node && strings.HasPrefix(msg, "CLOCK STEP"):
		return add(FaultClock)
	case node && strings.HasPrefix(msg, "SLOW DISK"):
		return add(FaultSlowDisk)
	case node && strings.HasPrefix(msg, "SLOW IO "):
		return add(FaultSlowIO)
	case node && strings.HasPrefix(msg, "DISK FULL until "):
		return add(FaultDiskFull)
	case node && strings.HasPrefix(msg, "FS READ-ONLY until "):
		return add(FaultFSRO)
	case node && strings.HasPrefix(msg, "FS SHUTDOWN until "):
		return add(FaultFSShut)
	case node && strings.HasPrefix(msg, "BAD RANGE ") && strings.Contains(msg, " until "):
		return add(FaultBadRange)
	case node && strings.HasPrefix(msg, "CROSS-FILE ") && strings.Contains(msg, ", b data "):
		return add(FaultCrossFile)
	}
	return nil
}

// analyzeFields is Analyze as it was before it read through trace.Parse:
// the strings.Fields reader, kept only for the differential tests below.
func analyzeFields(tr []byte) Coverage {
	type hit struct {
		kind string        // fault kind constant that fired
		at   time.Duration // virtual time of the hit (ns since sim start)
	}
	var hits []hit
	var c Coverage
	for _, l := range bytes.Split(tr, []byte("\n")) {
		f := strings.Fields(string(l))
		if len(f) < 3 {
			continue
		}
		at, ok := parseAtFields(f[0])
		if !ok {
			continue
		}
		if f[2] == "|" {
			if !c.Window {
				c.From, c.Window = at, true
			}
			c.To = at
			continue
		}
		for _, k := range fieldsFaults(f[1], strings.Join(f[2:], " ")) {
			hits = append(hits, hit{k, at})
		}
	}
	seen := map[string]bool{}
	for _, h := range hits {
		inside := !c.Window || (h.at >= c.From && h.at <= c.To)
		if !inside {
			seen[FaultOutsidePrefix+h.kind] = true
			continue
		}
		seen[h.kind] = true
	}
	if seen[FaultHeld] || seen[FaultDropped] {
		seen[FaultPartition] = true
	}
	if seen[FaultMsgLost] || seen[FaultKill] || seen[FaultPowerLoss] {
		seen[FaultDestructive] = true
	}
	if !c.Window {
		seen[FaultNoWindow] = true
	}
	c.Kinds = make([]string, 0, len(seen))
	for k := range seen {
		c.Kinds = append(c.Kinds, k)
	}
	slices.Sort(c.Kinds)
	return c
}

// sameCoverage is full equality of two Coverage values: the window, and the
// sorted kind list (nil vs empty matters: Kinds is never nil).
func sameCoverage(a, b Coverage) bool {
	return a.Window == b.Window && a.From == b.From && a.To == b.To && slices.Equal(a.Kinds, b.Kinds)
}

// traceFiles is every recorded trace under the repo's testdata: the corpus
// traces and every *.trace, *.trace.gz and *.txt.gz under a testdata
// directory (the adapters' and targets' recorded runs).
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

// oneLine is what one line contributes: a window event (at >= 0 means it
// opened or extended the window to at) and the fault kinds it claims.
type oneLine struct {
	at    int64    // the window time it sets, ns; -1 = it sets none
	kinds []string // the fault kinds it claims; nil = none
}

// fieldsLine is the old reader's reading of one line.
func fieldsLine(l string) oneLine {
	f := strings.Fields(l)
	if len(f) < 3 {
		return oneLine{at: -1}
	}
	at, ok := parseAtFields(f[0])
	if !ok {
		return oneLine{at: -1}
	}
	if f[2] == "|" {
		return oneLine{at: int64(at)}
	}
	return oneLine{at: -1, kinds: fieldsFaults(f[1], strings.Join(f[2:], " "))}
}

// parseLine is the new reader's reading of one line (the fault switch is
// fieldsFaults', Analyze's own conditions, fed the strict reader's who and
// message; diagnostic only, the assertions run Analyze itself).
func parseLine(l string) oneLine {
	ln := trace.Parse(l)
	switch ln.Kind {
	case trace.Guest:
		return oneLine{at: ln.Pre.T}
	case trace.Host:
		return oneLine{at: -1, kinds: fieldsFaults(ln.Pre.Who, ln.Msg)}
	}
	if at, ok := trace.ChildGuestLine(l); ok {
		return oneLine{at: at}
	}
	return oneLine{at: -1}
}

// parsesAnyLine reports whether any line of tr parses as a Guest or Host
// line: the vacuous-run guard of TestAnalyzeMatchesFieldsReaderOnTestdata
// (a trace that decodes to nothing — a .gz read raw — agrees with itself).
func parsesAnyLine(tr []byte) bool {
	for _, l := range bytes.Split(tr, []byte("\n")) {
		switch trace.Parse(string(l)).Kind {
		case trace.Guest, trace.Host:
			return true
		}
	}
	return false
}

// firstDifferingLine is the first line the two readers read differently,
// "" when there is none.
func firstDifferingLine(tr []byte) string {
	for _, l := range bytes.Split(tr, []byte("\n")) {
		o, n := fieldsLine(string(l)), parseLine(string(l))
		if o.at != n.at || !slices.Equal(o.kinds, n.kinds) {
			return string(l)
		}
	}
	return ""
}

// The new Analyze (trace.Parse per line) and the old fields-based reader
// agree on every recorded trace in the repo's testdata: same kinds, same
// workload window. A difference here means a real host line shape the
// strict reader refuses: report the file and the line, do not adjust
// either reader to hide it. Every file must also decode to a real trace —
// at least one Guest or Host line, or a workload window — so a trace read
// as raw bytes (a .gz that was not decompressed) cannot pass vacuously.
func TestAnalyzeMatchesFieldsReaderOnTestdata(t *testing.T) {
	files := traceFiles(t)
	windows := 0
	for _, p := range files {
		tr := readTraceFile(t, p)
		old, newc := analyzeFields(tr), Analyze(tr)
		if !newc.Window {
			if !parsesAnyLine(tr) {
				t.Errorf("%s: no Guest or Host line in %d bytes of trace; the file did not decode", p, len(tr))
				return
			}
		} else {
			windows++
		}
		if !sameCoverage(old, newc) {
			t.Errorf("%s: fields reader %+v, trace.Parse %+v; first differing line %q",
				p, old, newc, firstDifferingLine(tr))
			return
		}
	}
	t.Logf("%d trace files, all equal; %d with a workload window", len(files), windows)
}

// The line shapes where the strict reader and the fields reader differ by
// design: a line whose prefix is not exactly as tracef prints it (" | "
// one byte off, padding of the wrong width, a who that is not a node
// name, a time with another fraction width) is refused, so it opens no
// window and claims no fault; and a host line's message is read as
// printed, not re-joined from fields. diff names the designed difference;
// an empty diff means the row must read the same both ways.
func TestAnalyzeLineShapes(t *testing.T) {
	for _, c := range []struct {
		name  string   // the row's name
		lines []string // the trace's lines
		want  Coverage // what the new reader must return (Kinds in Analyze's sorted order)
		diff  string   // "" = the fields reader returns the same; else the designed difference
	}{
		{"guest, empty message", []string{"1.000000000 n1.0  | "}, Coverage{Kinds: []string{}, From: time.Second, To: time.Second, Window: true}, ""},
		{"guest opens and extends the window", []string{
			"1.000000000 n1.0  | put k0", "2.000000000 n1.0  | put k1", "3.000000000 n2.0  | ok",
		}, Coverage{Kinds: []string{}, From: time.Second, To: 3 * time.Second, Window: true}, ""},
		{"guest message holds a bar", []string{"1.000000000 n1.0  | a | b"}, Coverage{Kinds: []string{}, From: time.Second, To: time.Second, Window: true}, ""},
		{"host line keeps the window closed", []string{"1.000000000 n0.0  KILL"},
			Coverage{Kinds: []string{FaultDestructive, FaultKill, FaultNoWindow}, Window: false}, ""},
		{"host line quotes a bar", []string{"1.300000000 n1.0  spawn by n0.0: sh -c a | b"},
			Coverage{Kinds: []string{FaultNoWindow}, Window: false}, ""},
		{"untimed line", []string{"seed 7"}, Coverage{Kinds: []string{FaultNoWindow}, Window: false}, ""},
		{"separator one byte off (pad short)", []string{"17.000000000 n3.0 | CLIENT DONE ops=40"},
			Coverage{Kinds: []string{FaultNoWindow}, Window: false}, "the fields reader opens the window: 17s..17s"},
		{"separator one byte off (pad long)", []string{"17.000000000 n3.0   | CLIENT DONE ops=40"},
			Coverage{Kinds: []string{FaultNoWindow}, Window: false}, "the fields reader opens the window: 17s..17s"},
		{"child process output counts for the window", []string{"1.000000000 n0.0/p4 | FINAL from-a-child"},
			Coverage{Kinds: []string{}, From: time.Second, To: time.Second, Window: true}, ""},
		{"child who but no bar (not traced output)", []string{"1.000000000 n0.0/p4 xyz"},
			Coverage{Kinds: []string{FaultNoWindow}, Window: false}, ""},
		{"who with a slash but not a node", []string{"1.000000000 x/p4 | m"},
			Coverage{Kinds: []string{FaultNoWindow}, Window: false}, "the fields reader opens the window: 1s..1s"},
		{"child line, time fraction of 8 digits", []string{"1.20000000 n0.0/p4 | x"},
			Coverage{Kinds: []string{FaultNoWindow}, Window: false}, "the fields reader reads the loose time: 1.02s..1.02s"},
		{"who not a node name or child", []string{"1.000000000 sim   | x"},
			Coverage{Kinds: []string{FaultNoWindow}, Window: false}, "the fields reader opens the window: 1s..1s"},
		{"time fraction of 8 digits", []string{"1.20000000 n3.0  | x"},
			Coverage{Kinds: []string{FaultNoWindow}, Window: false}, "the fields reader reads the loose time: 1.02s..1.02s"},
		{"host fault message read as printed (trailing space)", []string{"1.000000000 net   conn=1 DROP seg (partition) "},
			Coverage{Kinds: []string{FaultNoWindow}, Window: false}, "the fields reader re-joins and drops the space: partition counted"},
		{"host fault message with a double space", []string{"1.000000000 net   held  seg by partition"},
			Coverage{Kinds: []string{FaultNoWindow, FaultPartition, FaultHeld}, Window: false}, ""},
		{"kill inside the window", []string{
			"1.000000000 n1.0  | put k0", "2.000000000 n0.0  KILL", "3.000000000 n1.0  | ok",
		}, Coverage{Kinds: []string{FaultDestructive, FaultKill}, From: time.Second, To: 3 * time.Second, Window: true}, ""},
		{"kill outside the window", []string{
			"2.000000000 n0.0  KILL", "5.000000000 n1.0  | put k0", "6.000000000 n1.0  | ok",
		}, Coverage{Kinds: []string{FaultOutsidePrefix + FaultKill}, From: 5 * time.Second, To: 6 * time.Second, Window: true}, ""},
	} {
		tr := []byte(strings.Join(c.lines, "\n") + "\n")
		got := Analyze(tr)
		if !sameCoverage(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
		if (c.diff == "") != sameCoverage(got, analyzeFields(tr)) {
			if c.diff == "" {
				t.Errorf("%s: the fields reader disagrees (%+v) where the two agree by design", c.name, analyzeFields(tr))
			} else {
				t.Errorf("%s: the fields reader agrees (%+v) where the row says the readers differ: %s", c.name, analyzeFields(tr), c.diff)
			}
		}
	}
}

// A child process's output line ("<node>/p<pid> | message", host/proc.go:420
// and the fixture in host/hostbughunt_test.go) extends the workload window
// and so keeps a fault between the guest lines inside it: the guest prints
// at 1 s, the KILL at 2 s, the child at 3 s, so the kill counts as
// destructive. This is what origin/main's fields reader did; dropping the
// child line (trace.Parse refuses it) would close the window at 1 s and
// push the kill outside it.
func TestAnalyzeChildProcessOutput(t *testing.T) {
	tr := []byte("1.000000000 n1.0  | put k0\n" +
		"2.000000000 n0.0  KILL\n" +
		"3.000000000 n0.0/p4 | FINAL from-a-child\n")
	want := Coverage{Kinds: []string{FaultDestructive, FaultKill}, From: time.Second, To: 3 * time.Second, Window: true}
	if got := Analyze(tr); !sameCoverage(got, want) {
		t.Fatalf("Analyze = %+v, want %+v", got, want)
	}
	if got := analyzeFields(tr); !sameCoverage(got, want) {
		t.Fatalf("the old fields reader = %+v, want the same %+v (the child line must extend the window as it did)", got, want)
	}
}
