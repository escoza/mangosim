// Command fastbench times fastpath/testguest's -mode bench rows (SHA-256 and
// CRC-32 per input size) for several builds of the guest under the host, and
// natively, interleaved A/B per round, keeping the best of the rounds. It
// is how the size thresholds in ../SPEC.md were chosen:
//
//	fastbench -reps 5 off=tg-off.wasm on=tg-on.wasm all=tg-hostmin1.wasm native=./tg-native
//
// A label "native" runs the path as a native binary (GOMAXPROCS=1).
package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"go.escoza.com/mangosim/host"
)

type key struct {
	op string // benchmark operation name
	n  int    // size parameter of the BENCH row
}

func parse(out []byte, best map[key]float64) error {
	sc := bufio.NewScanner(bytes.NewReader(out))
	found := 0
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		i := 0
		for i < len(f) && f[i] != "BENCH" {
			i++
		}
		if len(f)-i != 4 {
			continue
		}
		n, err1 := strconv.Atoi(f[i+2])
		ns, err2 := strconv.ParseFloat(f[i+3], 64)
		if err1 != nil || err2 != nil {
			return fmt.Errorf("bad line %q", sc.Text())
		}
		k := key{f[i+1], n}
		if v, ok := best[k]; !ok || ns < v {
			best[k] = ns
		}
		found++
	}
	if found == 0 {
		return fmt.Errorf("no BENCH lines in %q", out)
	}
	return nil
}

func main() {
	reps := flag.Int("reps", 3, "rounds (best of)")
	flag.Parse()
	var labels, paths []string
	for _, a := range flag.Args() {
		l, p, ok := strings.Cut(a, "=")
		if !ok {
			fmt.Fprintln(os.Stderr, "usage: fastbench [-reps N] label=path ...")
			os.Exit(2)
		}
		labels, paths = append(labels, l), append(paths, p)
	}
	best := make([]map[key]float64, len(labels))
	wasm := make([][]byte, len(labels))
	for i := range labels {
		best[i] = map[key]float64{}
		if labels[i] != "native" {
			b, err := os.ReadFile(paths[i])
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			wasm[i] = b
		}
	}
	load := func() string {
		b, _ := os.ReadFile("/proc/loadavg")
		return strings.Join(strings.Fields(string(b))[:3], " ")
	}
	fmt.Printf("fastbench: %d rounds, load %s\n", *reps, load())
	for r := 0; r < *reps; r++ {
		for i := range labels {
			var out []byte
			if labels[i] == "native" {
				c := exec.Command(paths[i], "-mode", "bench")
				c.Env = append(os.Environ(), "GOMAXPROCS=1")
				var err error
				if out, err = c.Output(); err != nil {
					fmt.Fprintln(os.Stderr, labels[i], err)
					os.Exit(1)
				}
			} else {
				res, err := host.Run(wasm[i], host.Config{
					RunSpec: host.RunSpec{
						Crash:  host.CrashOff,
						Seed:   1,
						Nodes:  1,
						StopAt: 1000 * time.Second,
						Net:    host.DefaultNet(),
						Args:   func(int) []string { return []string{"-mode", "bench"} },
					},
					Harness: host.Harness{
						Fast:          true,
						WallClockLeak: true,
					},
				})
				if err != nil {
					fmt.Fprintln(os.Stderr, labels[i], err)
					os.Exit(1)
				}
				out = res.Trace
				fmt.Printf("round %d %s: %d fast-path calls, %d MiB through them\n", r+1, labels[i], res.FastCalls, res.FastBytes>>20)
			}
			if err := parse(out, best[i]); err != nil {
				fmt.Fprintln(os.Stderr, labels[i], err)
				os.Exit(1)
			}
		}
	}
	var keys []key
	for k := range best[0] {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].op != keys[b].op {
			return keys[a].op < keys[b].op
		}
		return keys[a].n < keys[b].n
	})
	tw := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintf(tw, "op\tbytes\t")
	for _, l := range labels {
		fmt.Fprintf(tw, "%s ns\t%s MB/s\t", l, l)
	}
	if len(labels) > 1 {
		fmt.Fprintf(tw, "%s/%s\t", labels[0], labels[1])
	}
	fmt.Fprintln(tw)
	for _, k := range keys {
		fmt.Fprintf(tw, "%s\t%d\t", k.op, k.n)
		for i := range labels {
			ns := best[i][k]
			fmt.Fprintf(tw, "%.0f\t%.0f\t", ns, float64(k.n)/ns*1e3)
		}
		if len(labels) > 1 {
			fmt.Fprintf(tw, "%.2fx\t", best[0][k]/best[1][k])
		}
		fmt.Fprintln(tw)
	}
	tw.Flush()
	fmt.Printf("load after: %s\n", load())
}
