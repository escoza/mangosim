package mangosim

import (
	"bytes"
	"errors"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
)

// compaction is the mark the MarkLine rows use unless the row says otherwise.
var compaction = Mark{Name: "compaction", Begin: "compaction started", End: "compaction done"}

// flush is the second mark of the two-mark rows.
var flush = Mark{Name: "flush", Begin: "flush started", End: "flush done"}

// MarkLine writes one Begin line or End line per mark whose substring the
// line holds, in mark order, and a mark's Begin before its End when the line
// holds both. The whole captured stdout is compared for each row.
func TestMarkLine(t *testing.T) {
	for _, c := range []struct {
		name  string // the form of the line and marks
		line  string // the log line MarkLine reads
		marks []Mark // the marks MarkLine is given
		want  string // the lines it writes, newlines included
	}{
		{"begin text only", "compaction started", []Mark{compaction}, "EV bg.begin name=compaction\n"},
		{"end text only", "compaction done", []Mark{compaction}, "EV bg.end name=compaction\n"},
		{"neither text", "compaction idle", []Mark{compaction}, ""},
		{"empty line", "", []Mark{compaction}, ""},
		{"both texts", "compaction started then compaction done", []Mark{compaction}, "EV bg.begin name=compaction\nEV bg.end name=compaction\n"},
		{"two marks", "flush started compaction started", []Mark{flush, compaction}, "EV bg.begin name=flush\nEV bg.begin name=compaction\n"},
		{"empty substrings", "anything", []Mark{{Name: "x", Begin: "", End: ""}}, ""},
		{"no marks", "compaction started", nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := stdout(t, func() { MarkLine(c.line, c.marks...) }); got != c.want {
				t.Errorf("MarkLine(%q, %v) = %q, want %q", c.line, c.marks, got, c.want)
			}
		})
	}
}

// errWriter is the failing writer of the R-err row: every write returns a
// short count and errX, so a LogMarks Write that returned len(p), nil fails.
type errWriter struct{}

// errX is the error errWriter returns.
var errX = errors.New("write failed")

// Write returns a short count and errX without writing anything.
func (errWriter) Write(p []byte) (int, error) { return 3, errX }

// LogMarks passes a logger's write to the wrapped writer unchanged and returns
// that writer's result, while emitting the markers each newline-separated line
// of the write names, in line order.
func TestLogMarks(t *testing.T) {
	t.Run("logger write passes through", func(t *testing.T) {
		var buf bytes.Buffer
		out := stdout(t, func() {
			log.New(LogMarks(&buf, compaction), "", 0).Print("compaction started")
		})
		if want := "compaction started\n"; buf.String() != want {
			t.Errorf("log output = %q, want %q", buf.String(), want)
		}
		if want := "EV bg.begin name=compaction\n"; out != want {
			t.Errorf("markers = %q, want %q", out, want)
		}
	})
	t.Run("wrapped writer result", func(t *testing.T) {
		var n int
		var err error
		out := stdout(t, func() {
			n, err = LogMarks(errWriter{}, compaction).Write([]byte("compaction started"))
		})
		if n != 3 || err != errX {
			t.Fatalf("Write = %d, %v; want 3, %v", n, err, errX)
		}
		if want := "EV bg.begin name=compaction\n"; out != want {
			t.Errorf("markers = %q, want %q", out, want)
		}
	})
	t.Run("reversed order in one write", func(t *testing.T) {
		var buf bytes.Buffer
		out := stdout(t, func() {
			LogMarks(&buf, compaction).Write([]byte("compaction done\ncompaction started"))
		})
		if want := "compaction done\ncompaction started"; buf.String() != want {
			t.Errorf("write passed through = %q, want %q", buf.String(), want)
		}
		if want := "EV bg.end name=compaction\nEV bg.begin name=compaction\n"; out != want {
			t.Errorf("markers = %q, want %q", out, want)
		}
	})
	t.Run("two marks interleaved in one write", func(t *testing.T) {
		var buf bytes.Buffer
		out := stdout(t, func() {
			LogMarks(&buf, flush, compaction).Write([]byte("flush started\ncompaction started\nflush done\ncompaction done"))
		})
		if want := "EV bg.begin name=flush\nEV bg.begin name=compaction\nEV bg.end name=flush\nEV bg.end name=compaction\n"; out != want {
			t.Errorf("markers = %q, want %q", out, want)
		}
	})
	t.Run("last line without newline", func(t *testing.T) {
		var buf bytes.Buffer
		out := stdout(t, func() {
			LogMarks(&buf, compaction).Write([]byte("compaction started\ncompaction done"))
		})
		if want := "compaction started\ncompaction done"; buf.String() != want {
			t.Errorf("write passed through = %q, want %q", buf.String(), want)
		}
		if want := "EV bg.begin name=compaction\nEV bg.end name=compaction\n"; out != want {
			t.Errorf("markers = %q, want %q", out, want)
		}
	})
	t.Run("logger multi-line write", func(t *testing.T) {
		var buf bytes.Buffer
		out := stdout(t, func() {
			log.New(LogMarks(&buf, compaction), "", 0).Print("compaction done\ncompaction started")
		})
		if want := "compaction done\ncompaction started\n"; buf.String() != want {
			t.Errorf("log output = %q, want %q", buf.String(), want)
		}
		if want := "EV bg.end name=compaction\nEV bg.begin name=compaction\n"; out != want {
			t.Errorf("markers = %q, want %q", out, want)
		}
	})
	t.Run("caller's marks are copied", func(t *testing.T) {
		ms := []Mark{compaction}
		var buf bytes.Buffer
		out := stdout(t, func() {
			w := LogMarks(&buf, ms...)
			ms[0] = flush // the writer must hold its own copy, not the caller's slice
			w.Write([]byte("compaction started"))
		})
		if want := "EV bg.begin name=compaction\n"; out != want {
			t.Errorf("markers = %q, want %q", out, want)
		}
	})
}

// TestLogMarksSplitWrite: when a log line reaches LogMarks(os.Stdout, ...) in
// two writes, a marker that lies wholly in the second write is matched and its
// EV line lands on its own fresh line after the completed log line, never
// glued onto the first write's prefix. A marker split across the two writes is
// not matched. Each row runs twice and gives the same output both times.
func TestLogMarksSplitWrite(t *testing.T) {
	rows := []struct {
		name   string   // case name
		writes []string // successive writes to LogMarks(os.Stdout, flush)
		want   string   // exact stdout bytes expected
	}{
		{
			name:   "split end on stdout",
			writes: []string{"[db] ", "flush done\n"},
			want:   "[db] flush done\nEV bg.end name=flush\n",
		},
		{
			name:   "split begin on stdout",
			writes: []string{"[db] ", "flush started\n"},
			want:   "[db] flush started\nEV bg.begin name=flush\n",
		},
		{
			name:   "marker split across writes not matched",
			writes: []string{"[db] flush ", "started\n"},
			want:   "[db] flush started\n",
		},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			var first string
			for rep := 0; rep < 2; rep++ {
				got := stdout(t, func() {
					w := LogMarks(os.Stdout, flush)
					for _, s := range r.writes {
						io.WriteString(w, s)
					}
				})
				if got != r.want {
					t.Errorf("rep %d: stdout = %q, want %q", rep, got, r.want)
				}
				if rep == 0 {
					first = got
				} else if got != first {
					t.Errorf("rep %d differed from rep 0: %q vs %q", rep, got, first)
				}
			}
		})
	}
}

// TestLogMarksEdges covers CRLF, EOF without newline, empty writes, newline
// runs, long lines, unicode markers, both markers on one line, CR-only
// separators and concurrent writers.
func TestLogMarksEdges(t *testing.T) {
	mk := Mark{Name: "flüsh", Begin: "start ✓", End: "done"}
	const (
		evBegin = "EV bg.begin name=flüsh\n"
		evEnd   = "EV bg.end name=flüsh\n"
	)
	cases := []struct {
		name string // case name
		in   string // single write passed to LogMarks(io.Discard, mk)
		want string // exact EV lines emitted on stdout
	}{
		{"crlf", "start ✓\r\ndone\r\n", evBegin + evEnd},
		{"eof-no-newline", "x\nstart ✓", evBegin},
		{"empty", "", ""},
		{"only-newlines", "\n\n\n", ""},
		{"long", strings.Repeat("a", 64<<10) + "start ✓" + strings.Repeat("b", 64<<10) + "\n", evBegin},
		{"both-one-line", "start ✓ then done\n", evBegin + evEnd},
		{"cr-only", "start ✓\rdone\r", evBegin + evEnd},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := stdout(t, func() { io.WriteString(LogMarks(io.Discard, mk), c.in) })
			if got != c.want {
				t.Errorf("stdout = %q, want %q", got, c.want)
			}
		})
	}
	t.Run("concurrent writers", func(t *testing.T) {
		out := stdout(t, func() {
			w := LogMarks(io.Discard, mk)
			var wg sync.WaitGroup
			for g := 0; g < 8; g++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := 0; i < 100; i++ {
						io.WriteString(w, "start ✓\ndone\n")
					}
				}()
			}
			wg.Wait()
		})
		lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		begins, ends, bad := 0, 0, 0
		for _, l := range lines {
			switch l {
			case "EV bg.begin name=flüsh":
				begins++
			case "EV bg.end name=flüsh":
				ends++
			default:
				bad++
			}
		}
		if begins != 800 || ends != 800 || bad != 0 {
			t.Errorf("concurrent: begins=%d ends=%d bad=%d, want 800, 800, 0", begins, ends, bad)
		}
	})
}
