package host

import (
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/trace"
)

// outSim returns a minimal Sim and node wired for Sim.write and node.flushOut
// tests without compiling a guest module.
func outSim() (*Sim, *node) {
	s := &Sim{leader: -1, disks: make([]*disk.FS, 2)}
	n := &node{sim: s, id: 1, name: "n1.0", fds: map[int32]*fdEntry{}}
	return s, n
}

// guestOutLines parses every guest trace line recorded in s and returns its
// message in order.
func guestOutLines(t *testing.T, s *Sim) []string {
	t.Helper()
	raw := strings.TrimSuffix(s.trace.String(), "\n")
	if raw == "" {
		return nil
	}
	var out []string
	for _, l := range strings.Split(raw, "\n") {
		ln := trace.Parse(l)
		if ln.Kind == trace.Guest {
			out = append(out, ln.Msg)
		}
	}
	return out
}

// writeStep is one fd_write call against a node's stdout (1) or stderr (2).
type writeStep struct {
	fd   int32    // target descriptor: 1 (stdout) or 2 (stderr)
	bufs []string // iovec pieces passed in one Sim.write call
}

// outLineTap records every OutLine message DiskTap receives.
type outLineTap struct {
	lines []string // copies of each OutLine line seen, in order; nil = none
}

func (r *outLineTap) PowerLoss(int, string, int64, *disk.FS) {}
func (r *outLineTap) OutLine(_ int, _ string, _ int64, line []byte, _ *disk.FS) {
	r.lines = append(r.lines, string(line))
}
func (r *outLineTap) End([]string, int64, []*disk.FS) {}

// writeSteps replays steps against s and n through Sim.write.
func writeSteps(t *testing.T, s *Sim, n *node, steps []writeStep) {
	t.Helper()
	for _, st := range steps {
		iov := make([][]byte, len(st.bufs))
		for i, p := range st.bufs {
			iov[i] = []byte(p)
		}
		if _, errno := s.write(n, st.fd, iov); errno != 0 {
			t.Fatalf("write(%d, %q): errno %d", st.fd, st.bufs, errno)
		}
	}
}

// TestWriteOutSharedBuffer verifies that fd 1 and fd 2 share one pending-line
// buffer as on origin/main, so runs without marked Event writes keep identical
// cross-fd trace bytes and LEADER tracking.
func TestWriteOutSharedBuffer(t *testing.T) {
	rows := []struct {
		name       string      // case name
		steps      []writeStep // writes to replay in order
		flush      bool        // call flushOut after steps
		want       []string    // exact guest trace lines expected
		wantLeader int         // expected s.leader after replay (-1 = unchanged)
	}{
		{
			name: "stdout partial then stderr line matches origin/main",
			steps: []writeStep{
				{1, []string{"[app] "}},
				{2, []string{"warn\n"}},
				{1, []string{"ok\n"}},
			},
			want:       []string{"[app] warn", "ok"},
			wantLeader: -1,
		},
		{
			name: "stderr partial then stdout line matches origin/main",
			steps: []writeStep{
				{2, []string{"[db] "}},
				{1, []string{"hello\n"}},
				{2, []string{"done\n"}},
			},
			want:       []string{"[db] hello", "done"},
			wantLeader: -1,
		},
		{
			name: "stderr partial before stdout LEADER keeps origin/main behaviour",
			steps: []writeStep{
				{2, []string{"[db] "}},
				{1, []string{"LEADER 1\n"}},
				{2, []string{"done\n"}},
			},
			want:       []string{"[db] LEADER 1", "done"},
			wantLeader: -1,
		},
		{
			name: "flushOut drains shared buffer as one tail",
			steps: []writeStep{
				{2, []string{"err tail"}},
				{1, []string{"out tail"}},
			},
			flush:      true,
			want:       []string{"err tailout tail"},
			wantLeader: -1,
		},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			s, n := outSim()
			writeSteps(t, s, n, r.steps)
			if r.flush {
				n.flushOut()
				n.flushOut() // second flush is a no-op
			}
			if got := guestOutLines(t, s); !slices.Equal(got, r.want) {
				t.Errorf("guest lines = %q, want %q", got, r.want)
			}
			if s.leader != r.wantLeader {
				t.Errorf("leader = %d, want %d", s.leader, r.wantLeader)
			}
		})
	}
}

// TestWriteOutUnmarkedNotSplit checks that unmarked writes—including plain
// text starting with "EV " or "XV ", an iovec boundary inside one fd_write,
// look-alike control bytes adjacent to 0x1e, json-seq records, lone 0x1e bytes
// not followed by "EV ", and near-miss sequences for every byte of "\x1eEV "—
// keep their bytes unchanged and never end a pending partial line.
func TestWriteOutUnmarkedNotSplit(t *testing.T) {
	rows := []struct {
		name  string      // case name
		steps []writeStep // writes to replay in order
		flush bool        // call flushOut after steps
		want  []string    // exact guest trace lines expected
	}{
		{
			name:  "unmarked EV after partial line",
			steps: []writeStep{{1, []string{"[db] replaying: "}}, {1, []string{"EV bg.begin name=flush\n"}}},
			want:  []string{"[db] replaying: EV bg.begin name=flush"},
		},
		{
			name:  "unmarked EV at iovec boundary in one fd_write",
			steps: []writeStep{{1, []string{"[db] ", "EV bg.end name=flush\n"}}},
			want:  []string{"[db] EV bg.end name=flush"},
		},
		{
			name:  "unmarked XV after partial line",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{"XV bg.begin name=flush\n"}}},
			want:  []string{"[db] XV bg.begin name=flush"},
		},
		{
			name:  "look-alike 0x1d before EV",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{"\x1dEV bg.begin name=flush\n"}}},
			want:  []string{"[db] \x1dEV bg.begin name=flush"},
		},
		{
			name:  "look-alike 0x1f before EV",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{"\x1fEV bg.begin name=flush\n"}}},
			want:  []string{"[db] \x1fEV bg.begin name=flush"},
		},
		{
			name:  "json-seq record after partial line kept unchanged",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{"\x1e{\"a\":1}\n"}}},
			want:  []string{"[db] \x1e{\"a\":1}"},
		},
		{
			name:  "json-seq record at write start kept unchanged",
			steps: []writeStep{{1, []string{"\x1e{\"a\":1}\n"}}},
			want:  []string{"\x1e{\"a\":1}"},
		},
		{
			name:  "lone RS at write end followed by non-EV kept",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{"\x1e"}}, {1, []string{"x\n"}}},
			want:  []string{"[db] \x1ex"},
		},
		{
			name:  "lone RS on empty buffer followed by non-EV kept",
			steps: []writeStep{{1, []string{"\x1e"}}, {1, []string{"x\n"}}},
			want:  []string{"\x1ex"},
		},
		{
			name:  "lone RS at write end flushed verbatim at exit",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{"\x1e"}}},
			flush: true,
			want:  []string{"[db] \x1e"},
		},
		{
			name:  "look-alike RS+XV kept unchanged",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{"\x1eXV bg.begin name=flush\n"}}},
			want:  []string{"[db] \x1eXV bg.begin name=flush"},
		},
		{
			name:  "look-alike RS+eV kept unchanged",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{"\x1eeV bg.begin name=flush\n"}}},
			want:  []string{"[db] \x1eeV bg.begin name=flush"},
		},
		{
			name:  "look-alike RS+EX kept unchanged",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{"\x1eEX bg.begin name=flush\n"}}},
			want:  []string{"[db] \x1eEX bg.begin name=flush"},
		},
		{
			name:  "look-alike RS+Ev kept unchanged",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{"\x1eEv bg.begin name=flush\n"}}},
			want:  []string{"[db] \x1eEv bg.begin name=flush"},
		},
		{
			name:  "look-alike RS+EV+tab kept unchanged",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{"\x1eEV\tbg.begin name=flush\n"}}},
			want:  []string{"[db] \x1eEV\tbg.begin name=flush"},
		},
		{
			name:  "look-alike RS+EV+x kept unchanged",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{"\x1eEVx bg.begin name=flush\n"}}},
			want:  []string{"[db] \x1eEVx bg.begin name=flush"},
		},
		{
			name:  "look-alike RS+EV+newline kept unchanged",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{"\x1eEV\n"}}},
			want:  []string{"[db] \x1eEV"},
		},
		{
			name:  "split RS+E followed by non-V kept unchanged",
			steps: []writeStep{{1, []string{"[db] \x1eE"}}, {1, []string{"x\n"}}},
			want:  []string{"[db] \x1eEx"},
		},
		{
			name:  "split RS+EV followed by newline then space kept unchanged",
			steps: []writeStep{{1, []string{"[db] \x1eEV"}}, {1, []string{"\n"}}, {1, []string{" bg.begin\n"}}},
			want:  []string{"[db] \x1eEV", " bg.begin"},
		},
		{
			name:  "empty write between parts",
			steps: []writeStep{{1, []string{"[db] "}}, {1, []string{""}}, {1, []string{"done\n"}}},
			want:  []string{"[db] done"},
		},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			s, n := outSim()
			writeSteps(t, s, n, r.steps)
			if r.flush {
				n.flushOut()
			}
			if got := guestOutLines(t, s); !slices.Equal(got, r.want) {
				t.Errorf("guest lines = %q, want %q", got, r.want)
			}
		})
	}
}

// TestWriteOutMarkedEndsPartial verifies that the "\x1eEV " marker sequence—at
// write start, after a newline inside a bulk write, mid-write after a partial
// line, or split across writes at any byte boundary—strips only its RS byte,
// ends any pending partial line through the full per-line path (trace,
// armCheck, DiskTap.OutLine, LEADER), and never lets that RS byte appear in
// the trace or per-line handlers.
func TestWriteOutMarkedEndsPartial(t *testing.T) {
	rows := []struct {
		name       string      // case name
		steps      []writeStep // writes to replay in order
		want       []string    // exact guest trace lines expected
		wantLeader int         // expected s.leader after replay (-1 = unchanged)
	}{
		{
			name: "marked EV on empty buffer strips marker with no blank line",
			steps: []writeStep{
				{1, []string{"\x1eEV bg.begin name=flush\n"}},
			},
			want:       []string{"EV bg.begin name=flush"},
			wantLeader: -1,
		},
		{
			name: "stdout partial then marked EVs then newline",
			steps: []writeStep{
				{1, []string{"[db] flush start"}},
				{1, []string{"\x1eEV bg.begin name=flush\n"}},
				{1, []string{"\x1eEV op.begin name=Put\n"}},
				{1, []string{"\n"}},
			},
			want:       []string{"[db] flush start", "EV bg.begin name=flush", "EV op.begin name=Put", ""},
			wantLeader: -1,
		},
		{
			name: "stderr partial ended by marked stdout EV",
			steps: []writeStep{
				{2, []string{"[db] "}},
				{1, []string{"\x1eEV bg.end name=flush\n"}},
				{2, []string{"flush done\n"}},
			},
			want:       []string{"[db] ", "EV bg.end name=flush", "flush done"},
			wantLeader: -1,
		},
		{
			name: "marked EV at iovec boundary in one fd_write",
			steps: []writeStep{
				{1, []string{"[db] ", "\x1eEV bg.end name=flush\n"}},
			},
			want:       []string{"[db] ", "EV bg.end name=flush"},
			wantLeader: -1,
		},
		{
			name: "bulk write with multiple marked EVs after newlines",
			steps: []writeStep{
				{1, []string{"a\n\x1eEV bg.begin name=flush\n\x1eEV op.begin name=Put\n\x1eEV op.end name=Put\n\x1eEV bg.end name=flush\nb\n"}},
			},
			want: []string{
				"a",
				"EV bg.begin name=flush",
				"EV op.begin name=Put",
				"EV op.end name=Put",
				"EV bg.end name=flush",
				"b",
			},
			wantLeader: -1,
		},
		{
			name: "marked EV mid-write after partial line in one write",
			steps: []writeStep{
				{1, []string{"[db] partial\x1eEV bg.begin name=flush\n"}},
			},
			want:       []string{"[db] partial", "EV bg.begin name=flush"},
			wantLeader: -1,
		},
		{
			name: "marked EV mid-write after earlier partial write",
			steps: []writeStep{
				{1, []string{"[db] "}},
				{1, []string{"mid\x1eEV bg.begin name=flush\n"}},
			},
			want:       []string{"[db] mid", "EV bg.begin name=flush"},
			wantLeader: -1,
		},
		{
			name: "two marked EVs in one write without intervening newline",
			steps: []writeStep{
				{1, []string{"[db] \x1eEV bg.begin name=flush\x1eEV op.begin name=Put\n"}},
			},
			want:       []string{"[db] ", "EV bg.begin name=flush", "EV op.begin name=Put"},
			wantLeader: -1,
		},
		{
			name: "marker split after RS with partial line",
			steps: []writeStep{
				{1, []string{"[db] \x1e"}},
				{1, []string{"EV bg.begin name=flush\n"}},
			},
			want:       []string{"[db] ", "EV bg.begin name=flush"},
			wantLeader: -1,
		},
		{
			name: "marker split after E with partial line",
			steps: []writeStep{
				{1, []string{"[db] \x1eE"}},
				{1, []string{"V bg.begin name=flush\n"}},
			},
			want:       []string{"[db] ", "EV bg.begin name=flush"},
			wantLeader: -1,
		},
		{
			name: "marker split after V with partial line",
			steps: []writeStep{
				{1, []string{"[db] \x1eEV"}},
				{1, []string{" bg.begin name=flush\n"}},
			},
			want:       []string{"[db] ", "EV bg.begin name=flush"},
			wantLeader: -1,
		},
		{
			name: "marker split after RS on empty buffer",
			steps: []writeStep{
				{1, []string{"\x1e"}},
				{1, []string{"EV bg.begin name=flush\n"}},
			},
			want:       []string{"EV bg.begin name=flush"},
			wantLeader: -1,
		},
		{
			name: "marker split after E on empty buffer",
			steps: []writeStep{
				{1, []string{"\x1eE"}},
				{1, []string{"V bg.begin name=flush\n"}},
			},
			want:       []string{"EV bg.begin name=flush"},
			wantLeader: -1,
		},
		{
			name: "marker split after V on empty buffer",
			steps: []writeStep{
				{1, []string{"\x1eEV"}},
				{1, []string{" bg.begin name=flush\n"}},
			},
			want:       []string{"EV bg.begin name=flush"},
			wantLeader: -1,
		},
		{
			name: "marker split one byte per write across four writes",
			steps: []writeStep{
				{1, []string{"[db] "}},
				{1, []string{"\x1e"}},
				{1, []string{"E"}},
				{1, []string{"V"}},
				{1, []string{" bg.begin name=flush\n"}},
			},
			want:       []string{"[db] ", "EV bg.begin name=flush"},
			wantLeader: -1,
		},
		{
			name: "LEADER 1 without newline ended by marked EV sets leader",
			steps: []writeStep{
				{1, []string{"LEADER 1"}},
				{1, []string{"\x1eEV bg.begin name=flush\n"}},
			},
			want:       []string{"LEADER 1", "EV bg.begin name=flush"},
			wantLeader: 1,
		},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			s, n := outSim()
			writeSteps(t, s, n, r.steps)
			if strings.Contains(s.trace.String(), "\x1e") {
				t.Errorf("marker byte 0x1e appeared in trace:\n%q", s.trace.String())
			}
			if got := guestOutLines(t, s); !slices.Equal(got, r.want) {
				t.Errorf("guest lines = %q, want %q", got, r.want)
			}
			if s.leader != r.wantLeader {
				t.Errorf("leader = %d, want %d", s.leader, r.wantLeader)
			}
		})
	}

	t.Run("overlapping RS keeps non-EV RS and strips only EV marker RS", func(t *testing.T) {
		overlaps := []struct {
			name  string      // case name
			steps []writeStep // writes to replay in order
			want  []string    // exact guest trace lines expected
		}{
			{
				name:  "double RS before EV in one write",
				steps: []writeStep{{1, []string{"[db] \x1e\x1eEV bg.begin name=flush\n"}}},
				want:  []string{"[db] \x1e", "EV bg.begin name=flush"},
			},
			{
				name:  "pending RS+EV followed by real RS+EV across writes",
				steps: []writeStep{{1, []string{"[db] \x1eEV"}}, {1, []string{"\x1eEV bg.begin name=flush\n"}}},
				want:  []string{"[db] \x1eEV", "EV bg.begin name=flush"},
			},
			{
				name:  "double RS at empty buffer",
				steps: []writeStep{{1, []string{"\x1e\x1eEV bg.begin name=flush\n"}}},
				want:  []string{"\x1e", "EV bg.begin name=flush"},
			},
		}
		for _, r := range overlaps {
			t.Run(r.name, func(t *testing.T) {
				s, n := outSim()
				writeSteps(t, s, n, r.steps)
				if got := guestOutLines(t, s); !slices.Equal(got, r.want) {
					t.Errorf("guest lines = %q, want %q", got, r.want)
				}
			})
		}
	})

	t.Run("DiskTap receives early-ended partial line and stripped EV line", func(t *testing.T) {
		s, n := outSim()
		tap := &outLineTap{}
		s.cfg.DiskTap = tap
		writeSteps(t, s, n, []writeStep{
			{1, []string{"[db] partial"}},
			{1, []string{"\x1eEV bg.begin name=flush\n"}},
		})
		if want := []string{"[db] partial", "EV bg.begin name=flush"}; !slices.Equal(tap.lines, want) {
			t.Errorf("DiskTap.OutLine = %q, want %q", tap.lines, want)
		}
	})

	t.Run("armCheck sees early-ended partial line and framed banners", func(t *testing.T) {
		s := armSim(nil)
		n := &node{sim: s, id: 0, name: "n0.0", fds: map[int32]*fdEntry{}}
		writeSteps(t, s, n, []writeStep{
			{1, []string{"=== RUN TestFoo"}},
			{1, []string{"\x1eEV bg.begin name=flush\n"}},
		})
		if !s.arm.armed {
			t.Fatal("early-ended === RUN line did not arm fault window")
		}
		if strings.Contains(s.trace.String(), "\x1e") {
			t.Errorf("marker byte 0x1e appeared in trace:\n%q", s.trace.String())
		}

		// A pending "\x16=== RUN" without a newline ended by a marked EV did not
		// begin the write that completed it, so it must not mark the run framed.
		sp := armSim(nil)
		np := &node{sim: sp, id: 0, name: "n0.0", fds: map[int32]*fdEntry{}}
		writeSteps(t, sp, np, []writeStep{
			{1, []string{"\x16=== RUN   TestFoo"}},
			{1, []string{"\x1eEV bg.begin name=flush\n"}},
		})
		if !sp.arm.armed {
			t.Fatal("plain fallback did not arm on early-ended pending frame")
		}
		if sp.arm.framed {
			t.Fatal("early-ended pending frame wrongly marked window framed")
		}

		sf := armSim(verdictOf)
		nf := &node{sim: sf, id: 0, name: "n0.0", fds: map[int32]*fdEntry{}}
		writeSteps(t, sf, nf, []writeStep{
			{1, []string{"starting "}},
			{1, []string{"\x16=== RUN   TestFoo\n"}},
		})
		if !sf.arm.armed {
			t.Fatal("partial stdout banner stopped arm window from opening")
		}
		// Once framed, a pending "\x16--- PASS" from an earlier write ended by a
		// marked EV did not begin the write that ended it and must not disarm.
		writeSteps(t, sf, nf, []writeStep{
			{1, []string{"\x16--- PASS: TestFoo (0.00s)"}},
			{1, []string{"\x1eEV bg.begin name=flush\n"}},
		})
		if !sf.arm.armed {
			t.Fatal("early-ended pending framed PASS wrongly disarmed framed window")
		}
		writeSteps(t, sf, nf, []writeStep{
			{1, []string{"\x16--- PASS: TestFoo (0.00s)\n"}},
		})
		if sf.arm.armed {
			t.Fatal("framed PASS line failed to close arm window")
		}
	})
}

// TestWriteOutArmTailReset pins both tail = -1 resets in node.writeOut (after
// an eventMark strips RS and after a newline inside a write). Without either
// reset, a stale tail from a pending partial line matches a raw ^V frame byte
// at that offset on the next line emitted from the same write, wrongly arming
// or disarming the fault window. Each negative row is paired with a control
// whose ^V genuinely begins its own write at the same offset.
func TestWriteOutArmTailReset(t *testing.T) {
	rows := []struct {
		name       string      // case name
		steps      []writeStep // writes to replay in order; nil = none
		want       []string    // exact guest trace lines expected; nil = none
		wantArmed  bool        // expected s.arm.armed after replay; false = closed
		wantFramed bool        // expected s.arm.framed after replay; false = plain mode
		wantNoRS   bool        // raw trace must contain no 0x1e byte; false = not checked
	}{
		{
			name:       "event mark resets tail so frame in EV line does not arm",
			steps:      []writeStep{{1, []string{"abc"}}, {1, []string{"\x1eEV \x16=== RUN   TestFoo\n"}}},
			want:       []string{"abc", "EV \x16=== RUN   TestFoo"},
			wantArmed:  false,
			wantFramed: false,
			wantNoRS:   true,
		},
		{
			name:       "control: EV prefix then frame starting its own write arms",
			steps:      []writeStep{{1, []string{"EV "}}, {1, []string{"\x16=== RUN   TestFoo\n"}}},
			want:       []string{"EV \x16=== RUN   TestFoo"},
			wantArmed:  true,
			wantFramed: true,
		},
		{
			name:       "control: partial and marked EV in one write does not arm",
			steps:      []writeStep{{1, []string{"abc\x1eEV \x16=== RUN   TestFoo\n"}}},
			want:       []string{"abc", "EV \x16=== RUN   TestFoo"},
			wantArmed:  false,
			wantFramed: false,
			wantNoRS:   true,
		},
		{
			name:       "split event mark resets tail so frame in EV line does not arm",
			steps:      []writeStep{{1, []string{"\x1eEV"}}, {1, []string{" \x16=== RUN   TestFoo\n"}}},
			want:       []string{"EV \x16=== RUN   TestFoo"},
			wantArmed:  false,
			wantFramed: false,
			wantNoRS:   true,
		},
		{
			name:       "event mark resets tail so frame in EV line does not disarm framed window",
			steps:      []writeStep{{1, []string{"\x16=== RUN   TestFoo\n"}}, {1, []string{"abc"}}, {1, []string{"\x1eEV \x16--- PASS: TestFoo (0.00s)\n"}}},
			want:       []string{"\x16=== RUN   TestFoo", "abc", "EV \x16--- PASS: TestFoo (0.00s)"},
			wantArmed:  true,
			wantFramed: true,
			wantNoRS:   true,
		},
		{
			name:       "control: EV prefix then framed verdict starting its own write disarms",
			steps:      []writeStep{{1, []string{"\x16=== RUN   TestFoo\n"}}, {1, []string{"EV "}}, {1, []string{"\x16--- PASS: TestFoo (0.00s)\n"}}},
			want:       []string{"\x16=== RUN   TestFoo", "EV \x16--- PASS: TestFoo (0.00s)"},
			wantArmed:  false,
			wantFramed: true,
		},
		{
			name:       "newline resets tail so frame at stale offset on next line does not arm",
			steps:      []writeStep{{1, []string{"abc"}}, {1, []string{"\nxyz\x16=== RUN   TestFoo\n"}}},
			want:       []string{"abc", "xyz\x16=== RUN   TestFoo"},
			wantArmed:  false,
			wantFramed: false,
		},
		{
			name:       "control: prefix then frame starting its own write arms",
			steps:      []writeStep{{1, []string{"xyz"}}, {1, []string{"\x16=== RUN   TestFoo\n"}}},
			want:       []string{"xyz\x16=== RUN   TestFoo"},
			wantArmed:  true,
			wantFramed: true,
		},
		{
			name:       "control: partial and newline with frame in one write does not arm",
			steps:      []writeStep{{1, []string{"abc\nxyz\x16=== RUN   TestFoo\n"}}},
			want:       []string{"abc", "xyz\x16=== RUN   TestFoo"},
			wantArmed:  false,
			wantFramed: false,
		},
		{
			name:       "newline resets zero tail so echoed framed verdict in one write does not disarm",
			steps:      []writeStep{{1, []string{"\x16=== RUN   TestFoo\n"}}, {1, []string{"echo\n\x16--- PASS: TestFoo (0.00s)\n"}}},
			want:       []string{"\x16=== RUN   TestFoo", "echo", "\x16--- PASS: TestFoo (0.00s)"},
			wantArmed:  true,
			wantFramed: true,
		},
		{
			name:       "control: echoed line then framed verdict in its own write disarms",
			steps:      []writeStep{{1, []string{"\x16=== RUN   TestFoo\n"}}, {1, []string{"echo\n"}}, {1, []string{"\x16--- PASS: TestFoo (0.00s)\n"}}},
			want:       []string{"\x16=== RUN   TestFoo", "echo", "\x16--- PASS: TestFoo (0.00s)"},
			wantArmed:  false,
			wantFramed: true,
		},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			s := armSim(verdictOf)
			n := &node{sim: s, id: 0, name: "n0.0", fds: map[int32]*fdEntry{}}
			writeSteps(t, s, n, r.steps)
			if r.wantNoRS && strings.Contains(s.trace.String(), "\x1e") {
				t.Errorf("marker byte 0x1e appeared in trace:\n%q", s.trace.String())
			}
			if got := guestOutLines(t, s); !slices.Equal(got, r.want) {
				t.Errorf("guest lines = %q, want %q", got, r.want)
			}
			if s.arm.armed != r.wantArmed {
				t.Errorf("armed = %v, want %v", s.arm.armed, r.wantArmed)
			}
			if s.arm.framed != r.wantFramed {
				t.Errorf("framed = %v, want %v", s.arm.framed, r.wantFramed)
			}
		})
	}
}

// TestWriteOutMarkerAfterCompleteLines verifies that writeOut limits its
// "\x1eEV " search to the first line (before the first '\n') when one write
// contains complete lines ahead of a marker, so every line goes through
// outLine individually (trace prefix, LEADER detection, DiskTap.OutLine).
func TestWriteOutMarkerAfterCompleteLines(t *testing.T) {
	rows := []struct {
		name       string   // case name
		write      string   // single fd 1 write to replay
		want       []string // exact guest trace lines and DiskTap.OutLine lines expected
		wantLeader int      // expected s.leader after replay (-1 = unchanged)
		wantNoRS   bool     // raw trace must contain no 0x1e byte
	}{
		{
			name:       "two complete lines then marked EV at line start",
			write:      "a\nLEADER 1\n\x1eEV x\n",
			want:       []string{"a", "LEADER 1", "EV x"},
			wantLeader: 1,
			wantNoRS:   true,
		},
		{
			name:       "two complete lines then partial text and mid-line marked EV",
			write:      "a\nLEADER 1\nb\x1eEV x\n",
			want:       []string{"a", "LEADER 1", "b", "EV x"},
			wantLeader: 1,
			wantNoRS:   true,
		},
		{
			name:       "two complete lines then non-EV RS look-alike stays intact",
			write:      "a\nLEADER 1\nb\x1eEX x\n",
			want:       []string{"a", "LEADER 1", "b\x1eEX x"},
			wantLeader: 1,
			wantNoRS:   false,
		},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			s, n := outSim()
			tap := &outLineTap{}
			s.cfg.DiskTap = tap
			writeSteps(t, s, n, []writeStep{{1, []string{r.write}}})
			raw := s.trace.String()
			if r.wantNoRS && strings.Contains(raw, "\x1e") {
				t.Errorf("marker byte 0x1e appeared in trace:\n%q", raw)
			}
			trimmed := strings.TrimSuffix(raw, "\n")
			if trimmed == "" {
				t.Fatalf("trace is empty, want %q", r.want)
			}
			var got []string
			for _, l := range strings.Split(trimmed, "\n") {
				ln := trace.Parse(l)
				if ln.Kind != trace.Guest {
					t.Errorf("raw trace line is not a prefixed guest line (kind=%v): %q", ln.Kind, l)
					continue
				}
				got = append(got, ln.Msg)
			}
			if !slices.Equal(got, r.want) {
				t.Errorf("guest lines = %q, want %q", got, r.want)
			}
			if s.leader != r.wantLeader {
				t.Errorf("leader = %d, want %d", s.leader, r.wantLeader)
			}
			if !slices.Equal(tap.lines, r.want) {
				t.Errorf("DiskTap.OutLine = %q, want %q", tap.lines, r.want)
			}
		})
	}
}
