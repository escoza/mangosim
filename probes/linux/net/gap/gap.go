// Package gap reads and summarises the sample logs of the one-way-cut TCP probe.
// B streams bytes to A over one TCP connection, the
// A->B direction is cut for a window, and each end logs a cumulative byte counter every
// 10 ms. The same line format comes from the Linux probe (probes/linux/net/tcpgap) and
// from the gVisor and simnet guests (lab/probes/gvisornet), so one summary serves every cell.
package gap

import (
	"bufio"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// Sample is one 10 ms bin boundary of a byte counter.
type Sample struct {
	// T is the sample's time in ns on the run's clock (unix ns on Linux, virtual ns in the sims).
	T int64
	// Cum is the bytes counted so far: the bytes A's app has read, or the bytes B's write calls accepted.
	Cum int64
	// Q is the send-queue depth in bytes (TIOCOUTQ) at B, or -1 where unreadable.
	Q int64
}

// Log is one endpoint's parsed log.
type Log struct {
	// Samples are the S lines in file order, T and Cum nondecreasing.
	Samples []Sample
	// Events maps an E line's name to its times in ns, in file order.
	Events map[string][]int64
	// Info maps an I line's key to its value (buffer sizes, TCP_INFO fields).
	Info map[string]string
	// Ext are the X lines (a time and free-form key=value text, e.g. TCP_INFO snapshots), kept
	// verbatim for the report; the summary does not read them.
	Ext []Note
}

// Note is one X line.
type Note struct {
	// T is the line's time in ns.
	T int64
	// KV is the rest of the line.
	KV string
}

// Parse reads a log: "S <t> <cum> <q>", "E <name> <t>", "X <t> <text>" and "I <key>=<value>" lines, blank
// lines ignored. Any other line, a malformed field, or a counter that goes backwards is an
// error (a log that cannot be trusted must not summarise).
func Parse(r io.Reader) (*Log, error) {
	l := &Log{Events: map[string][]int64{}, Info: map[string]string{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<16), 1<<20)
	for n := 1; sc.Scan(); n++ {
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		if err := l.add(f); err != nil {
			return nil, fmt.Errorf("gap: line %d %q: %w", n, sc.Text(), err)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("gap: read: %w", err)
	}
	return l, nil
}

func (l *Log) add(f []string) error {
	switch f[0] {
	case "S":
		return l.addSample(f)
	case "E":
		if len(f) != 3 {
			return fmt.Errorf("E wants 2 fields")
		}
		t, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil {
			return fmt.Errorf("E time: %w", err)
		}
		l.Events[f[1]] = append(l.Events[f[1]], t)
	case "X":
		if len(f) < 3 {
			return fmt.Errorf("X wants a time and text")
		}
		t, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			return fmt.Errorf("X time: %w", err)
		}
		l.Ext = append(l.Ext, Note{T: t, KV: strings.Join(f[2:], " ")})
	case "I":
		for _, kv := range f[1:] {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return fmt.Errorf("I field %q is not key=value", kv)
			}
			l.Info[k] = v
		}
	default:
		return fmt.Errorf("unknown line kind %q", f[0])
	}
	return nil
}

func (l *Log) addSample(f []string) error {
	if len(f) != 4 {
		return fmt.Errorf("S wants 3 fields")
	}
	var v [3]int64
	for i := range v {
		x, err := strconv.ParseInt(f[i+1], 10, 64)
		if err != nil {
			return fmt.Errorf("S field %d: %w", i+1, err)
		}
		v[i] = x
	}
	if v[1] < 0 {
		return fmt.Errorf("negative counter")
	}
	if n := len(l.Samples); n > 0 && (v[0] < l.Samples[n-1].T || v[1] < l.Samples[n-1].Cum) {
		return fmt.Errorf("time or counter went backwards")
	}
	l.Samples = append(l.Samples, Sample{T: v[0], Cum: v[1], Q: v[2]})
	return nil
}

// At is the counter at time t: the last sample at or before t (0 before the first sample).
func (l *Log) At(t int64) int64 {
	i := sort.Search(len(l.Samples), func(i int) bool { return l.Samples[i].T > t })
	if i == 0 {
		return 0
	}
	return l.Samples[i-1].Cum
}

// Stall is the first bin after from in which the counter did not grow: its start (ns after
// from, never negative) and the bytes counted from from to that start. ok is false when every
// bin up to to grew the counter. Two samples at one time (a duplicate timestamp) are not a
// bin: the counter cannot grow in no time, so the next bin is measured from the later sample.
func (l *Log) Stall(from, to int64) (after, bytes int64, ok bool) {
	for i := 1; i < len(l.Samples); i++ {
		s, p := l.Samples[i], l.Samples[i-1]
		if s.T <= from || s.T > to || s.T == p.T {
			continue
		}
		if s.Cum == p.Cum {
			start := max(p.T, from)
			return start - from, l.At(start) - l.At(from), true
		}
	}
	return 0, 0, false
}

// First is the earliest time of event name within [from, to].
func (l *Log) First(name string, from, to int64) (int64, bool) {
	for _, t := range l.Events[name] {
		if t >= from && t <= to {
			return t, true
		}
	}
	return 0, false
}

// MaxQ is the largest queue depth sampled in [from, to], or -1 when none was readable.
func (l *Log) MaxQ(from, to int64) int64 {
	m := int64(-1)
	for _, s := range l.Samples {
		if s.T >= from && s.T <= to {
			m = max(m, s.Q)
		}
	}
	return m
}

// Row is the summary of one run over its cut window.
type Row struct {
	// Cut is whether the A->B direction was cut in the window (false: the baseline).
	Cut bool
	// Read is the bytes A's app read in the window.
	Read int64
	// Wrote is the bytes B's write calls accepted in the window.
	Wrote int64
	// StallOK is whether A's reads stalled (a 10 ms bin with no bytes) in the window.
	StallOK bool
	// StallAfter is ns from the window's start to the first stalled bin.
	StallAfter int64
	// StallBytes is the bytes A read from the window's start to that stall.
	StallBytes int64
	// BlockOK is whether a B write call blocked (the probe logs an E wblock event for a call that took over 50 ms) in the window.
	BlockOK bool
	// BlockAfter is ns from the window's start to the start of that write call.
	BlockAfter int64
	// MaxQ is B's deepest send queue in the window, -1 when unreadable.
	MaxQ int64
}

// Summarize is the row for one run: recv is A's log, send is B's, [from, to] the window.
// It fails on an empty log or a window the logs do not cover (a first sample after from or a
// last sample before to), so a run that ended before the window closed, or whose sampler
// started after it opened, cannot read as "A stalled" or "A read nothing".
func Summarize(recv, send *Log, from, to int64, cut bool) (Row, error) {
	if len(recv.Samples) == 0 || len(send.Samples) == 0 {
		return Row{}, fmt.Errorf("gap: empty sample log (recv %d, send %d samples)", len(recv.Samples), len(send.Samples))
	}
	if from >= to {
		return Row{}, fmt.Errorf("gap: window [%d,%d] is empty", from, to)
	}
	for _, e := range []struct {
		name string // log name for the error text
		l    *Log   // the log to check
	}{{"recv", recv}, {"send", send}} {
		if first := e.l.Samples[0].T; first > from {
			return Row{}, fmt.Errorf("gap: %s log starts at %d, after the window start %d", e.name, first, from)
		}
		if last := e.l.Samples[len(e.l.Samples)-1].T; last < to {
			return Row{}, fmt.Errorf("gap: %s log ends at %d, before the window end %d", e.name, last, to)
		}
	}
	r := Row{Cut: cut, Read: recv.At(to) - recv.At(from), Wrote: send.At(to) - send.At(from), MaxQ: send.MaxQ(from, to)}
	r.StallAfter, r.StallBytes, r.StallOK = recv.Stall(from, to)
	if t, ok := send.First("wblock", from, to); ok {
		r.BlockOK, r.BlockAfter = true, t-from
	}
	return r, nil
}

// Fraction is the bytes a cut run read as a fraction of the mean baseline read; the
// baseline must be non-empty and read something.
func Fraction(cut Row, base []Row) (float64, error) {
	var sum int64
	for _, b := range base {
		sum += b.Read
	}
	if len(base) == 0 || sum == 0 {
		return 0, fmt.Errorf("gap: no baseline bytes to compare with")
	}
	return float64(cut.Read) / (float64(sum) / float64(len(base))), nil
}
