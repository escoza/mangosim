// Package eventlinesplit is the exec fixture for TestExecEventLineSplit: it
// exercises mangosim.LogMarks, mangosim.Op and unmarked text when log lines
// reach stdout or stderr in more than one write, or without an immediate newline.
package eventlinesplit

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"go.escoza.com/mangosim/mangosim"
)

var mk = mangosim.Mark{Name: "flush", Begin: "flush start", End: "flush done"}

// TestSplitEnd (F1): End marker lies wholly inside the second write on stderr;
// Get starts after the flush ended, so Get@flush must NOT be reached.
func TestSplitEnd(t *testing.T) {
	mangosim.Want("Get", "flush")
	w := mangosim.LogMarks(os.Stderr, mk)
	io.WriteString(w, "[db] flush start\n")
	io.WriteString(w, "[db] ")
	io.WriteString(w, "flush done\n")
	end := mangosim.Op("Get")
	end()
}

// TestOneWriteEnd (F1 control): the same bytes in one write.
func TestOneWriteEnd(t *testing.T) {
	mangosim.Want("Get", "flush")
	w := mangosim.LogMarks(os.Stderr, mk)
	io.WriteString(w, "[db] flush start\n")
	io.WriteString(w, "[db] flush done\n")
	end := mangosim.Op("Get")
	end()
}

// TestSplitEndNoNewline (F1, newline later): flush done arrives without a
// trailing newline before Op("Get"); without the wasip1 event marker bg.end
// would be glued onto "[db] flush done" and Get@flush would falsely appear.
func TestSplitEndNoNewline(t *testing.T) {
	mangosim.Want("Get", "flush")
	w := mangosim.LogMarks(os.Stderr, mk)
	io.WriteString(w, "[db] flush start\n")
	io.WriteString(w, "[db] flush done")
	end := mangosim.Op("Get")
	end()
	io.WriteString(w, "\n")
}

// TestSplitBegin (F1b): Begin marker lies wholly inside the second write on
// stderr; Put starts while flush runs, so Put@flush MUST be reached.
func TestSplitBegin(t *testing.T) {
	mangosim.Want("Put", "flush")
	w := mangosim.LogMarks(os.Stderr, mk)
	io.WriteString(w, "[db] ")
	io.WriteString(w, "flush start\n")
	end := mangosim.Op("Put")
	end()
	io.WriteString(w, "[db] flush done\n")
}

// TestOneWriteBegin (F1b control): the same bytes in one write.
func TestOneWriteBegin(t *testing.T) {
	mangosim.Want("Put", "flush")
	w := mangosim.LogMarks(os.Stderr, mk)
	io.WriteString(w, "[db] flush start\n")
	end := mangosim.Op("Put")
	end()
	io.WriteString(w, "[db] flush done\n")
}

// TestNewlineLater (F2): a marker in a write on stdout whose newline arrives
// in a later write; Op("Put") runs in between and must pair with flush.
func TestNewlineLater(t *testing.T) {
	mangosim.Want("Put", "flush")
	w := mangosim.LogMarks(os.Stdout, mk)
	io.WriteString(w, "[db] flush start")
	end := mangosim.Op("Put")
	io.WriteString(w, "\n")
	end()
	io.WriteString(w, "[db] flush done\n")
}

// TestEchoInvent (B1): unmarked echoed text starting with "EV " after a
// partial log line must stay ordinary text and not invent a bg.begin event.
func TestEchoInvent(t *testing.T) {
	mangosim.Want("Get", "flush")
	io.WriteString(os.Stdout, "[db] replaying: ")
	io.WriteString(os.Stdout, "EV bg.begin name=flush\n")
	end := mangosim.Op("Get")
	end()
}

// TestSplitEndStdoutTrace writes a split end line through LogMarks(os.Stdout)
// and fails so mangosim exec keeps the trace for line-integrity and
// marker-stripping inspection.
func TestSplitEndStdoutTrace(t *testing.T) {
	mangosim.Want("Get", "flush")
	w := mangosim.LogMarks(os.Stdout, mk)
	io.WriteString(w, "[db] flush start\n")
	io.WriteString(w, "[db] ")
	io.WriteString(w, "flush done\n")
	end := mangosim.Op("Get")
	end()
	t.Fatal("keep trace")
}

// TestSharedBufferCrossFDTrace writes a partial line on stdout (fd 1) then a
// line directly to fd 2 (stderr, bypassing testing's -test.v=test2json alias
// of os.Stderr) and fails so mangosim exec keeps the trace to verify the
// shared pending-line buffer matches origin/main.
func TestSharedBufferCrossFDTrace(t *testing.T) {
	io.WriteString(os.Stdout, "[app] ")
	syscall.Write(2, []byte("warn\n"))
	io.WriteString(os.Stdout, "ok\n")
	t.Fatal("keep trace")
}

// bulkReemit points os.Stdout at a temp file while emitting Begin, Op("Put")
// and End, restores os.Stdout, and writes the captured bytes back in one write.
func bulkReemit(t *testing.T) {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "out.log"))
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = f
	mangosim.Begin("flush")
	end := mangosim.Op("Put")
	end()
	mangosim.End("flush")
	os.Stdout = orig
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stdout.Write(data); err != nil {
		t.Fatal(err)
	}
}

// TestBulkReemit (B3a): events written to a file and copied back to stdout in
// one write must all be recognised by coverage so Put@flush is seen.
func TestBulkReemit(t *testing.T) {
	mangosim.Want("Put", "flush")
	bulkReemit(t)
}

// TestBulkReemitTrace (B3a) runs bulkReemit followed by Op("Get") after flush
// ended and fails so mangosim exec keeps the trace for RS-stripping, event
// visibility, and bg.end closure checks.
func TestBulkReemitTrace(t *testing.T) {
	mangosim.Want("Put", "flush")
	bulkReemit(t)
	end := mangosim.Op("Get")
	end()
	t.Fatal("keep trace")
}
