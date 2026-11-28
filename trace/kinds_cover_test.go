package trace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const (
	// tkGoldenDir holds host's TestTraceKindsGolden files: re-run traces,
	// one per family.
	tkGoldenDir = "../host/testdata/tracekinds"
	// uncoveredFile lists the host kinds no golden line covers yet: a
	// ratchet that may only shrink.
	uncoveredFile = "testdata/kinds-uncovered.txt"
)

// hostKind is one host tracef format, as a line matcher.
type hostKind struct {
	format string         // the tracef format
	re     *regexp.Regexp // matches a host line's text from its first word
	lit    int            // the format's literal bytes (verbs left out)
	sample string         // the format with each verb filled ("1" for %d and %x, "x" otherwise)
}

// verbRE is one fmt verb: flags, width, precision, verb letter.
var verbRE = regexp.MustCompile(`%[-+# 0]*[0-9]*(?:\.[0-9]*)?[a-zA-Z%]`)

// newHostKind builds the matcher of format: its literal parts quoted, %d
// as an optionally padded signed decimal, %x as padded hex, any other verb
// as any text, anchored at both ends.
func newHostKind(format string) hostKind {
	k := hostKind{format: format}
	var re, sample strings.Builder
	re.WriteByte('^')
	lit := func(s string) {
		re.WriteString(regexp.QuoteMeta(s))
		sample.WriteString(s)
		k.lit += len(s)
	}
	i := 0
	for _, m := range verbRE.FindAllStringIndex(format, -1) {
		lit(format[i:m[0]])
		switch format[m[1]-1] {
		case '%':
			lit("%")
		case 'd':
			re.WriteString(` *-?[0-9]+`)
			sample.WriteString("1")
		case 'x':
			re.WriteString(` *[0-9a-f]+`)
			sample.WriteString("1")
		default:
			re.WriteString(`.*`)
			sample.WriteString("x")
		}
		i = m[1]
	}
	lit(format[i:])
	re.WriteByte('$')
	k.re, k.sample = regexp.MustCompile(re.String()), sample.String()
	return k
}

// hostKinds is one hostKind per distinct host tracef format but the guest
// writer's "| %s", sorted by format.
func hostKinds(t *testing.T) []hostKind {
	t.Helper()
	seen := map[string]bool{}
	var ks []hostKind
	for _, s := range tracefSites(t) {
		if s.Format == "| %s" || seen[s.Format] {
			continue
		}
		seen[s.Format] = true
		ks = append(ks, newHostKind(s.Format))
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i].format < ks[j].format })
	return ks
}

// attribute is the kind that owns host line text msg: the matching kind
// with the most literal bytes, so a specific format's line never counts
// for a generic one. ok is false when no kind matches or two tie.
func attribute(ks []hostKind, msg string) (k string, ok bool) {
	best, tie := -1, false
	for _, c := range ks {
		if !c.re.MatchString(msg) {
			continue
		}
		switch {
		case c.lit > best:
			best, k, tie = c.lit, c.format, false
		case c.lit == best:
			tie = true
		}
	}
	return k, best >= 0 && !tie
}

// countKinds reads one tracekinds golden file's text and adds each host
// line to its kind's count. A line is a "== <run>" header, a host line
// that attribute gives one kind, or a guest line (at most one per run);
// anything else is an error naming the line.
func countKinds(ks []hostKind, name, text string, counts map[string]int) error {
	if !strings.HasSuffix(text, "\n") {
		return fmt.Errorf("%s: empty, or no final newline", name)
	}
	guests, runs := 0, 0
	for i, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if r, isHeader := strings.CutPrefix(l, "== "); isHeader && r != "" && strings.TrimSpace(r) == r {
			guests, runs = 0, runs+1
			continue
		}
		if runs == 0 {
			return fmt.Errorf("%s:%d: a line before the first \"== <run>\" header: %q", name, i+1, l)
		}
		switch p := Parse(l); p.Kind {
		case Host:
			k, ok := attribute(ks, p.Msg)
			if !ok {
				return fmt.Errorf("%s:%d: host line no single kind owns: %q", name, i+1, l)
			}
			counts[k]++
		case Guest:
			if guests++; guests > 1 {
				return fmt.Errorf("%s:%d: a second guest line in one run: %q", name, i+1, l)
			}
		default:
			return fmt.Errorf("%s:%d: neither a header, a host line nor a guest line: %q", name, i+1, l)
		}
	}
	return nil
}

// parseUncovered reads kinds-uncovered.txt: one Go-quoted host format per
// line, exactly as strconv.Quote writes it, in sorted order, no
// duplicates; a line starting with "#" is a comment (the "# why:" a kind
// that cannot be reached keeps). Every entry must be a host format
// (known). An empty line, any other text around the quoted string, a
// format that is not a host format, and a directory are errors.
func parseUncovered(b []byte, known map[string]bool) ([]string, error) {
	if len(b) > 0 && !strings.HasSuffix(string(b), "\n") {
		return nil, errors.New("no final newline")
	}
	var out []string
	for i, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if len(b) == 0 {
			break
		}
		if strings.HasPrefix(l, "#") {
			continue
		}
		f, err := strconv.Unquote(l)
		if err != nil || strconv.Quote(f) != l {
			return nil, fmt.Errorf("line %d: %q is not one Go-quoted format", i+1, l)
		}
		if !known[f] {
			return nil, fmt.Errorf("line %d: %q is not a host tracef format", i+1, f)
		}
		if n := len(out); n > 0 && out[n-1] >= f {
			return nil, fmt.Errorf("line %d: %q is a duplicate or out of order (after %q)", i+1, f, out[n-1])
		}
		out = append(out, f)
	}
	return out, nil
}

// readUncovered is parseUncovered of the file at p.
func readUncovered(p string, known map[string]bool) ([]string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	return parseUncovered(b, known)
}

// overlapPairs is every (specific, generic) pair of kinds whose generic
// matcher also matches the specific's sample: the lines attribute must
// split by literal bytes.
func overlapPairs(ks []hostKind) []string {
	var out []string
	for _, a := range ks {
		for _, b := range ks {
			if a.format != b.format && b.re.MatchString(a.sample) {
				out = append(out, strconv.Quote(a.format)+" < "+strconv.Quote(b.format))
			}
		}
	}
	return out
}

// wantOverlaps are the overlapping pairs the refactor step 11 spike found
// (the plan document section 9), pinned: a new format
// that another one also matches fails here until it is added, so its lines
// are attributed by intent, not by accident.
var wantOverlaps = []string{
	`"LIVENESS cancel restart n%d at %v" < "LIVENESS %s n%d at %v"`,
	`"LIVENESS end slow-disk %d n%d" < "LIVENESS end %s %d n%d"`,
	`"LIVENESS end slow-io %d n%d" < "LIVENESS end %s %d n%d"`,
	`"LIVENESS heal partition id=%d %v, hold %v until %v" < "LIVENESS heal partition id=%d %v"`,
	`"conn=%d DROP %dB n%d->n%d (RTO resend across partition: %s gives up)" < "conn=%d DROP %dB n%d->n%d (%s)"`,
	`"conn=%d DROP %dB n%d->n%d (RTO resend of a gone socket: %s)" < "conn=%d DROP %dB n%d->n%d (%s)"`,
	`"plan pause n%d at %v for %v" < "plan %s %v%s at %v for %v"`,
	`"plan slow-disk n%d x%d at %v for %v" < "plan %s %v%s at %v for %v"`,
	`"plan slow-io n%d x%d at %v for %v" < "plan %s %v%s at %v for %v"`,
}

// TestTraceKindsCovered: every host tracef kind owns at least one line of
// host's re-run golden traces, or is listed in kinds-uncovered.txt, never
// both; every golden line is a header, a host line one kind owns, or a
// run's one guest line; each kind's own sample line is attributed to it;
// the overlapping pairs are wantOverlaps.
//
// Attribution is by text, not by site: a kind is a distinct format, and
// two sites that print the same text count as one. "covered" means a line
// of this shape exists in a golden, not that a given site fired. For
// example, livePending's "LIVENESS %s n%d at %v" (host/liveness.go) with
// %s = "cancel restart" prints the same text as restartHeld's "LIVENESS
// cancel restart n%d at %v" (host/supervisor.go), so that line goes to
// restartHeld's kind (more literal bytes) whichever site wrote it.
// Layer 1 (TestTracefSitesGolden) still pins every site's format and
// arguments.
func TestTraceKindsCovered(t *testing.T) {
	ks := hostKinds(t)
	known := map[string]bool{}
	for _, k := range ks {
		known[k.format] = true
		if got, ok := attribute(ks, k.sample); !ok || got != k.format {
			t.Errorf("kind %q: its own line %q is attributed to %q (unique %v)", k.format, k.sample, got, ok)
		}
	}
	if got := overlapPairs(ks); strings.Join(got, "\n") != strings.Join(wantOverlaps, "\n") {
		t.Errorf("overlapping kinds moved:\n got %q\nwant %q", got, wantOverlaps)
	}
	counts, files, err := readGoldens(ks, tkGoldenDir)
	if err != nil {
		t.Fatal(err)
	}
	unc, err := readUncovered(uncoveredFile, known)
	if err != nil {
		t.Fatalf("%s: %v", uncoveredFile, err)
	}
	nowCovered, missing := ratchetDiff(ks, counts, unc)
	if len(nowCovered) > 0 {
		t.Errorf("%s lists kinds a golden line now covers; delete these lines:\n%s", uncoveredFile, strings.Join(nowCovered, "\n"))
	}
	if len(missing) > 0 {
		t.Errorf("host kinds no golden line covers; add a host/tracekinds_test.go run that writes each (or, if none can, list it in %s with a # why: line):\n%s", uncoveredFile, strings.Join(missing, "\n"))
	}
	t.Logf("%d kinds, %d covered, %d listed uncovered, %d golden files", len(ks), len(ks)-len(unc), len(unc), files)
}

// readGoldens is countKinds over every dir/*.golden: the lines per kind and
// the number of files. No file, an unreadable one, or one countKinds
// refuses is an error.
func readGoldens(ks []hostKind, dir string) (map[string]int, int, error) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.golden"))
	if len(files) == 0 {
		return nil, 0, fmt.Errorf("no %s/*.golden", dir)
	}
	counts := map[string]int{}
	var errs []error
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err == nil {
			err = countKinds(ks, filepath.Base(p), string(b), counts)
		}
		errs = append(errs, err)
	}
	return counts, len(files), errors.Join(errs...)
}

// ratchetDiff compares the covered kinds with the uncovered list: the
// listed kinds a line covers (nowCovered) and the unlisted kinds no line
// covers (missing), each Go-quoted, in ks's order.
func ratchetDiff(ks []hostKind, counts map[string]int, unc []string) (nowCovered, missing []string) {
	listed := map[string]bool{}
	for _, f := range unc {
		listed[f] = true
	}
	for _, k := range ks {
		switch c := counts[k.format]; {
		case c > 0 && listed[k.format]:
			nowCovered = append(nowCovered, strconv.Quote(k.format))
		case c == 0 && !listed[k.format]:
			missing = append(missing, strconv.Quote(k.format))
		}
	}
	return nowCovered, missing
}

// TestRatchetDiff: a listed kind that is covered and an unlisted kind that
// is not are each reported; listed-uncovered and unlisted-covered are fine.
func TestRatchetDiff(t *testing.T) {
	ks := []hostKind{newHostKind("a"), newHostKind("b"), newHostKind("c"), newHostKind("d")}
	counts := map[string]int{"a": 1, "b": 1}
	now, miss := ratchetDiff(ks, counts, []string{"b", "c"})
	if fmt.Sprint(now) != `["b"]` || fmt.Sprint(miss) != `["d"]` {
		t.Errorf("ratchetDiff = %q, %q; want [\"b\"], [\"d\"]", now, miss)
	}
	if now, miss := ratchetDiff(ks, counts, []string{"c", "d"}); len(now)+len(miss) != 0 {
		t.Errorf("a consistent list reported %q, %q", now, miss)
	}
}

// TestReadGoldens: an empty directory, a directory named *.golden and a
// refused file are errors; good files count.
func TestReadGoldens(t *testing.T) {
	ks := []hostKind{newHostKind("exit %d")}
	empty := t.TempDir()
	if _, _, err := readGoldens(ks, empty); err == nil {
		t.Error("an empty directory read as goldens")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.golden"), []byte("== a\n1.000000000 n0.0  exit 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c, n, err := readGoldens(ks, dir); err != nil || n != 1 || c["exit %d"] != 1 {
		t.Errorf("one good file: %v %d %v", c, n, err)
	}
	if err := os.Mkdir(filepath.Join(dir, "b.golden"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readGoldens(ks, dir); err == nil {
		t.Error("a directory named b.golden read as a golden")
	}
	if err := os.Remove(filepath.Join(dir, "b.golden")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "c.golden"), []byte("== c\nstop\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readGoldens(ks, dir); err == nil {
		t.Error("a refused line read as a golden")
	}
}

// TestNewHostKind pins the matcher: verbs, padding, %% and the literal count.
func TestNewHostKind(t *testing.T) {
	for _, c := range []struct {
		format, line string
		match        bool
		lit          int
	}{
		{"exit %d", "exit 137", true, 5},
		{"exit %d", "exit -1", true, 5},
		{"exit %d", "exit x", false, 5},
		{"exit %d", "exit 1 ", false, 5},
		{"exit %d", "xexit 1", false, 5},
		{"exit %d", " exit 1", false, 5},
		{"conn=%d deliver %dB %08x to %s", "conn=3 deliver 5B 0a0b0c0d to n1.0", true, 20},
		{"conn=%d deliver %dB %08x to %s", "conn=3 deliver 5B zz to n1.0", false, 20},
		{"%5d%%", "   12%", true, 1},
		{"spinyield %v", "spinyield 10ms", true, 10},
		{"plan clock-step n%d at %v mono+%v real%+v", "plan clock-step n0 at 1s mono+1ms real-2s", true, 32},
		{"a.b", "axb", false, 3},
	} {
		k := newHostKind(c.format)
		if got := k.re.MatchString(c.line); got != c.match || k.lit != c.lit {
			t.Errorf("%q on %q: match %v lit %d, want %v %d", c.format, c.line, got, k.lit, c.match, c.lit)
		}
	}
}

// TestParseUncovered: the ratchet file's malformed shapes are refused.
func TestParseUncovered(t *testing.T) {
	known := map[string]bool{"dial %s refused": true, "exit %d": true, "stop": true}
	for _, c := range []struct {
		name, in string
		want     []string
		err      bool
	}{
		{"empty file", "", nil, false},
		{"one", "\"stop\"\n", []string{"stop"}, false},
		{"sorted with a comment", "# why: never reached\n\"dial %s refused\"\n\"exit %d\"\n", []string{"dial %s refused", "exit %d"}, false},
		{"out of order", "\"exit %d\"\n\"dial %s refused\"\n", nil, true},
		{"duplicate", "\"stop\"\n\"stop\"\n", nil, true},
		{"CRLF", "\"stop\"\r\n", nil, true},
		{"trailing space", "\"stop\" \n", nil, true},
		{"trailing comment", "\"stop\" # why\n", nil, true},
		{"empty line", "\"exit %d\"\n\n\"stop\"\n", nil, true},
		{"prefix of a format", "\"dial %s\"\n", nil, true},
		{"extension of a format", "\"stop now\"\n", nil, true},
		{"two words", "\"exit %d\" \"stop\"\n", nil, true},
		{"unquoted", "stop\n", nil, true},
		{"backquoted", "`stop`\n", nil, true},
		{"not as strconv.Quote writes it", "\"\\x73top\"\n", nil, true},
		{"no final newline", "\"stop\"", nil, true},
		{"leading space", " \"stop\"\n", nil, true},
	} {
		got, err := parseUncovered([]byte(c.in), known)
		if (err != nil) != c.err || strings.Join(got, "\n") != strings.Join(c.want, "\n") {
			t.Errorf("%s: got %q, %v; want %q, error %v", c.name, got, err, c.want, c.err)
		}
	}
	if _, err := readUncovered(t.TempDir(), known); err == nil {
		t.Error("a directory read as the uncovered file")
	}
}

// TestCountKinds: a golden file's malformed shapes are refused, and each
// host line counts for its most literal kind.
func TestCountKinds(t *testing.T) {
	ks := []hostKind{newHostKind("exit %d"), newHostKind("LIVENESS %s n%d at %v"), newHostKind("LIVENESS cancel restart n%d at %v")}
	const host, cancel, guest = "1.000000000 n0.0  exit 0\n", "1.000000000 sim   LIVENESS cancel restart n2 at 2.3s\n", "1.000000000 n0.0  | READY\n"
	for _, c := range []struct {
		name, in string
		want     map[string]int
		err      bool
	}{
		{"ok", "== a\n" + guest + host + cancel + "== b\n" + guest + host, map[string]int{"exit %d": 2, "LIVENESS cancel restart n%d at %v": 1}, false},
		{"empty", "", nil, true},
		{"no header", host, nil, true},
		{"empty header", "== \n" + host, nil, true},
		{"header with trailing space", "== a \n" + host, nil, true},
		{"two guest lines in a run", "== a\n" + guest + guest, nil, true},
		{"unowned host line", "== a\n1.000000000 sim   stop\n", nil, true},
		{"untimed line", "== a\nstop\n", nil, true},
		{"refused line", "== a\n1.000000000 n0.0 exit 0\n", nil, true},
		{"CRLF", "== a\r\n" + host, nil, true},
		{"empty line", "== a\n\n" + host, nil, true},
		{"no final newline", "== a\n" + strings.TrimSuffix(host, "\n"), nil, true},
	} {
		got := map[string]int{}
		err := countKinds(ks, c.name, c.in, got)
		if (err != nil) != c.err || (!c.err && fmt.Sprint(got) != fmt.Sprint(c.want)) {
			t.Errorf("%s: got %v, %v; want %v, error %v", c.name, got, err, c.want, c.err)
		}
	}
}

// TestAttributeTies: two matching kinds with the same literal bytes own no
// line, and a line no kind matches is owned by none.
func TestAttributeTies(t *testing.T) {
	ks := []hostKind{newHostKind("a %s"), newHostKind("%s b")}
	if k, ok := attribute(ks, "a b"); ok {
		t.Errorf("tie attributed to %q", k)
	}
	if k, ok := attribute(ks, "a x"); !ok || k != "a %s" {
		t.Errorf("single match: %q %v", k, ok)
	}
	if k, ok := attribute(ks, "zzz"); ok {
		t.Errorf("no match attributed to %q", k)
	}
}
