package mangosim

import (
	"io"
	"strings"
)

// Experimental: Mark names one background activity that the library under
// test reports only in its own log lines: a flush, a compaction. Begin and End
// name the activity for the pair coverage (coverage.Analyze); MarkLine and
// LogMarks call them when a log line holds Begin or End. May change in any 0.x
// release.
type Mark struct {
	Name  string // the activity, as Begin and End take it
	Begin string // a substring of the log line that says the activity started; "" never matches
	End   string // a substring of the log line that says the activity ended; "" never matches
}

// Experimental: MarkLine derives the pair coverage markers from one log line:
// for each mark in order it calls Begin(m.Name) when m.Begin occurs in line,
// then End(m.Name) when m.End occurs in line. Every mark is checked, so one
// line can start or end several activities, and a mark's Begin comes before its
// End when the line holds both. May change in any 0.x release.
func MarkLine(line string, marks ...Mark) {
	for _, m := range marks {
		if m.Begin != "" && strings.Contains(line, m.Begin) {
			Begin(m.Name)
		}
		if m.End != "" && strings.Contains(line, m.End) {
			End(m.Name)
		}
	}
}

// Experimental: LogMarks returns an io.Writer that passes each write to w
// unchanged and returns w's (n, err), after calling MarkLine on each
// newline-separated line of the write, a last line with no trailing newline
// included, in line order. A line split across two writes is not matched: each
// write is marked as its own lines alone. May change in any 0.x release.
func LogMarks(w io.Writer, marks ...Mark) io.Writer {
	return &markWriter{w: w, marks: append([]Mark(nil), marks...)}
}

// markWriter is the io.Writer LogMarks returns: it marks each newline-separated
// line of each write and then passes the write to the wrapped writer.
type markWriter struct {
	w     io.Writer // the writer each write goes to unchanged
	marks []Mark    // a copy of the caller's marks; nil matches nothing
}

// Write marks each newline-separated line of p in order, a last line with no
// trailing newline included, then writes p to the wrapped writer unchanged.
func (m *markWriter) Write(p []byte) (int, error) {
	for _, line := range strings.Split(string(p), "\n") {
		MarkLine(line, m.marks...)
	}
	return m.w.Write(p)
}
