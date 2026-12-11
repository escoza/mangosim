package mangosim

import (
	"bytes"
	"errors"
	"log"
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
