// Command tcpgap is the Linux side of the one-way-cut TCP probe.
// Three roles share one binary so the guest ships one file:
//
//	tcpgap -role recv -addr :9000 -dir D -dur 6s            A: listen, read and discard, count
//	tcpgap -role send -addr 192.0.2.1:9000 -dir D -dur 6s    B: connect, write, count (-rate B/s paces)
//	tcpgap -role ctl -ns a -dev vA -warm 2s -cut 2s -tail 2s -dir D    cut A's egress, then heal
//	tcpgap -role sum -dir D1 -dir D2 ...                    one row per run directory
//
// recv and send write D/recv.txt and D/send.txt in the gap package's line format, one S
// line per 10 ms (time, cumulative bytes, send-queue depth). Sockets use the kernel defaults;
// the buffer sizes in use are logged as I and X lines. ctl cuts with tc netem loss 100% on the
// device's egress inside netns ns (run.sh builds the namespaces), or, with -nocut, runs the
// same exec with loss 0% (the baseline), and logs when each exec started and returned.
package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.escoza.com/mangosim/probes/linux/net/gap"
)

const (
	binMs      = 10 * time.Millisecond
	chunk      = 16 << 10
	blockedMin = 50 * time.Millisecond
	xEvery     = 100 * time.Millisecond
)

// dirList is a repeatable -dir flag.
type dirList []string

func (d *dirList) String() string     { return strings.Join(*d, ",") }
func (d *dirList) Set(s string) error { *d = append(*d, s); return nil }

// logger collects a role's log lines and writes them once at the end, so file I/O never
// competes with the sockets while they are measured.
type logger struct {
	mu    sync.Mutex // guards lines
	lines []string   // lines in print order, empty at start
}

func (l *logger) add(format string, a ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(format, a...))
	l.mu.Unlock()
}

func (l *logger) flush(path string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.WriteFile(path, []byte(strings.Join(l.lines, "\n")+"\n"), 0o644); err != nil {
		return fmt.Errorf("tcpgap: write %s: %w", path, err)
	}
	return nil
}

func main() {
	var dirs dirList
	role := flag.String("role", "", "recv, send, ctl or sum")
	addr := flag.String("addr", "192.0.2.1:9000", "recv: listen address; send: peer address")
	dur := flag.Duration("dur", 6*time.Second, "how long recv and send run")
	rate := flag.Int64("rate", 0, "send: bytes per second, 0 for as fast as the socket takes")
	ns := flag.String("ns", "a", "ctl: netns whose egress is cut")
	dev := flag.String("dev", "vA", "ctl: device whose egress is cut")
	warm := flag.Duration("warm", 2*time.Second, "ctl: time before the cut")
	cut := flag.Duration("cut", 2*time.Second, "ctl: length of the cut")
	tail := flag.Duration("tail", 2*time.Second, "ctl: time after the heal")
	nocut := flag.Bool("nocut", false, "ctl: baseline, the same execs with loss 0%")
	flag.Var(&dirs, "dir", "run directory (repeatable for sum)")
	flag.Parse()
	if len(dirs) == 0 {
		fatal(errors.New("tcpgap: -dir is required"))
	}
	var err error
	switch *role {
	case "recv":
		err = runRecv(*addr, dirs[0], *dur)
	case "send":
		err = runSend(*addr, dirs[0], *dur, *rate)
	case "ctl":
		err = runCtl(dirs[0], *ns, *dev, *warm, *cut, *tail, *nocut)
	case "sum":
		err = runSum(dirs)
	default:
		err = fmt.Errorf("tcpgap: unknown -role %q", *role)
	}
	if err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// sample logs one S line per bin until done is closed.
func sample(lg *logger, cum *atomic.Int64, q func() int64, done <-chan struct{}) {
	tk := time.NewTicker(binMs)
	defer tk.Stop()
	for {
		lg.add("S %d %d %d", time.Now().UnixNano(), cum.Load(), q())
		select {
		case <-done:
			return
		case <-tk.C:
		}
	}
}

func runRecv(addr, dir string, dur time.Duration) error {
	ln, err := listen(addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	c, err := ln.Accept()
	if err != nil {
		return fmt.Errorf("tcpgap: accept: %w", err)
	}
	defer c.Close()
	lg := &logger{}
	var cum atomic.Int64
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); sample(lg, &cum, func() int64 { return -1 }, done) }()
	go func() { defer wg.Done(); notes(lg, c, done) }()
	lg.add("I role=recv %s", bufInfo(c))
	buf := make([]byte, chunk)
	end := time.Now().Add(dur)
	for time.Now().Before(end) {
		c.SetReadDeadline(end)
		n, err := c.Read(buf)
		cum.Add(int64(n))
		if err != nil {
			break
		}
	}
	close(done)
	wg.Wait()
	lg.add("I %s", bufInfoKeyed(c, "end_"))
	return lg.flush(filepath.Join(dir, "recv.txt"))
}

func runSend(addr, dir string, dur time.Duration, rate int64) error {
	c, err := dial(addr)
	if err != nil {
		return err
	}
	defer c.Close()
	lg := &logger{}
	var cum atomic.Int64
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); sample(lg, &cum, func() int64 { return outq(c) }, done) }()
	go func() { defer wg.Done(); notes(lg, c, done) }()
	lg.add("I role=send rate=%d %s", rate, bufInfo(c))
	start := time.Now()
	end := start.Add(dur)
	buf := make([]byte, chunk)
	for time.Now().Before(end) {
		want := int64(len(buf))
		if rate > 0 {
			want = min(want, rate*time.Since(start).Nanoseconds()/1e9-cum.Load())
			if want <= 0 {
				time.Sleep(binMs / 2)
				continue
			}
		}
		if err := writeSome(c, buf[:want], &cum, lg, end); err != nil {
			lg.add("E werr %d", time.Now().UnixNano())
			break
		}
	}
	close(done)
	wg.Wait()
	lg.add("I %s", bufInfoKeyed(c, "end_"))
	return lg.flush(filepath.Join(dir, "send.txt"))
}

// writeSome writes b in one call, adding the bytes the call accepted to cum. A call that took
// longer than blockedMin logs one "E wblock" at the time it started: the write blocked.
func writeSome(c net.Conn, b []byte, cum *atomic.Int64, lg *logger, deadline time.Time) error {
	c.SetWriteDeadline(deadline)
	t0 := time.Now()
	n, err := c.Write(b)
	cum.Add(int64(n))
	if time.Since(t0) > blockedMin {
		lg.add("E wblock %d", t0.UnixNano())
	}
	return err
}

// notes logs an X line of TCP_INFO every xEvery.
func notes(lg *logger, c net.Conn, done <-chan struct{}) {
	tk := time.NewTicker(xEvery)
	defer tk.Stop()
	for {
		select {
		case <-done:
			return
		case <-tk.C:
			lg.add("X %d %s", time.Now().UnixNano(), tcpInfo(c))
		}
	}
}

func runCtl(dir, ns, dev string, warm, cut, tail time.Duration, nocut bool) error {
	lg := &logger{}
	mode, loss := "cut", 100
	if nocut {
		mode, loss = "base", 0
	}
	lg.add("I mode=%s warm=%s cut=%s tail=%s", mode, warm, cut, tail)
	start := time.Now()
	time.Sleep(warm)
	// cut_begin is before the exec, cut_done after it returned: the window opens at cut_done.
	lg.add("E cut_begin %d", time.Now().UnixNano())
	if err := netem(ns, dev, loss); err != nil {
		return err
	}
	lg.add("E cut_done %d", time.Now().UnixNano())
	time.Sleep(time.Until(start.Add(warm + cut)))
	lg.add("E heal_begin %d", time.Now().UnixNano())
	if err := netem(ns, dev, 0); err != nil {
		return err
	}
	lg.add("E heal_done %d", time.Now().UnixNano())
	time.Sleep(tail)
	return lg.flush(filepath.Join(dir, "ctl.txt"))
}

// netem sets the device's egress to 1 ms delay and the given loss percentage.
func netem(ns, dev string, loss int) error {
	out, err := exec.Command("ip", "netns", "exec", ns, "tc", "qdisc", "change", "dev", dev, "root",
		"netem", "delay", "1ms", "loss", fmt.Sprintf("%d%%", loss)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tcpgap: tc netem loss %d%% on %s: %w: %s", loss, dev, err, out)
	}
	return nil
}

func runSum(dirs []string) error {
	fmt.Println("dir\tmode\tread\twrote\tstall_ms\tstall_bytes\tblock_ms\tmaxq\tstalled\tblocked")
	var base, cuts []gap.Row
	for _, d := range dirs {
		row, mode, err := sumDir(d)
		if err != nil {
			return err
		}
		fmt.Printf("%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%v\t%v\n", d, mode, row.Read, row.Wrote,
			row.StallAfter/1e6, row.StallBytes, row.BlockAfter/1e6, row.MaxQ, row.StallOK, row.BlockOK)
		if row.Cut {
			cuts = append(cuts, row)
		} else {
			base = append(base, row)
		}
	}
	for i, c := range cuts {
		f, err := gap.Fraction(c, base)
		if err != nil {
			return err
		}
		fmt.Printf("cut run %d read %.4f of the mean baseline\n", i+1, f)
	}
	return nil
}

func sumDir(dir string) (gap.Row, string, error) {
	var logs [3]*gap.Log
	for i, n := range []string{"recv", "send", "ctl"} {
		f, err := os.Open(filepath.Join(dir, n+".txt"))
		if err != nil {
			return gap.Row{}, "", fmt.Errorf("tcpgap: %w", err)
		}
		logs[i], err = gap.Parse(f)
		f.Close()
		if err != nil {
			return gap.Row{}, "", fmt.Errorf("tcpgap: %s: %w", dir, err)
		}
	}
	ctl := logs[2]
	from, ok1 := ctl.First("cut_done", 0, 1<<62)
	to, ok2 := ctl.First("heal_begin", 0, 1<<62)
	mode := ctl.Info["mode"]
	if !ok1 || !ok2 || (mode != "cut" && mode != "base") {
		return gap.Row{}, "", fmt.Errorf("tcpgap: %s: ctl.txt lacks cut_done, heal_begin or mode", dir)
	}
	row, err := gap.Summarize(logs[0], logs[1], from, to, mode == "cut")
	if err != nil {
		return gap.Row{}, "", fmt.Errorf("tcpgap: %s: %w", dir, err)
	}
	return row, mode, nil
}
