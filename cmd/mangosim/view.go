package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"go.escoza.com/mangosim/host"
	"go.escoza.com/mangosim/viewer"
)

// viewCmd implements `mangosim view [-o out.html] trace.txt`. It returns the
// process exit code.
func viewCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("view", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("o", "", "output file (default: the trace path with .html)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: mangosim view [-o out.html] trace.txt")
		fs.PrintDefaults()
	}
	// Accept the trace path before or after the flags.
	var rest []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		rest = append(rest, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(rest) != 1 {
		fs.Usage()
		return 2
	}
	in := rest[0]
	trace, err := os.ReadFile(in)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if line, _, _ := bytes.Cut(trace, []byte("\n")); host.HasTraceHeader(line) {
		if err := host.CheckTraceVersion(line); err != nil {
			fmt.Fprintf(stderr, "mangosim view: %s: %v\n", in, err)
			return 1
		}
	}
	dst := *out
	if dst == "" {
		dst = strings.TrimSuffix(in, filepath.Ext(in)) + ".html"
	}
	if same(in, dst) {
		fmt.Fprintf(stderr, "refusing to overwrite the input trace %s; pass a different -o\n", in)
		return 2
	}
	rec, err := readRecorded(filepath.Dir(in), trace)
	if err != nil {
		fmt.Fprintf(stderr, "mangosim view: %v\n", err)
		return 1
	}
	var buf bytes.Buffer
	if err := viewer.Render(&buf, trace, filepath.Base(in), rec); err != nil {
		fmt.Fprintf(stderr, "mangosim view: %s: %v\n", in, err)
		return 1
	}
	if err := os.WriteFile(dst, buf.Bytes(), 0o644); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	n := bytes.Count(trace, []byte("\n"))
	if host.HasTraceHeader(trace) {
		n-- // the header is not a trace line
	}
	fmt.Fprintf(stdout, "wrote %s (%d bytes, %d trace lines)\n", dst, buf.Len(), n)
	return 0
}

// same reports whether a and b name the same file, or the same path when one
// of them does not exist yet.
func same(a, b string) bool {
	if fa, err := os.Stat(a); err == nil {
		if fb, err := os.Stat(b); err == nil && os.SameFile(fa, fb) {
			return true
		}
	}
	pa, err1 := filepath.Abs(a)
	pb, err2 := filepath.Abs(b)
	return err1 == nil && err2 == nil && pa == pb
}
