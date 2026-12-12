package mangosim

import (
	"io"
	"os"
	"strings"
	"sync"
	"testing"
)

// stdout runs f with os.Stdout replaced by a pipe and returns what it wrote.
// os.Stdout is put back however f ends; a goroutine drains the pipe so writes
// larger than the OS pipe buffer never block.
func stdout(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	type readRes struct {
		b   []byte // bytes read from the pipe
		err error  // read error, if any
	}
	ch := make(chan readRes, 1)
	go func() {
		b, err := io.ReadAll(r)
		ch <- readRes{b, err}
	}()
	f()
	w.Close()
	os.Stdout = old
	res := <-ch
	r.Close()
	if res.err != nil {
		t.Fatal(res.err)
	}
	return string(res.b)
}

// The markers are Event lines, compared whole: Op writes op.begin and, once
// only however many times its end is called, op.end; Begin, End and Want
// write one line each. A name Event quotes is quoted on both of Op's lines.
func TestPairMarkerLines(t *testing.T) {
	end := func(n int) func() {
		return func() {
			e := Op("Put")
			for i := 0; i < n; i++ {
				e()
			}
		}
	}
	for _, c := range []struct {
		mark func() // the marker call under test
		want string // the lines it writes, newlines included
	}{
		{end(1), "EV op.begin name=Put\nEV op.end name=Put\n"},
		{end(2), "EV op.begin name=Put\nEV op.end name=Put\n"},
		{end(0), "EV op.begin name=Put\n"},
		{func() { Begin("flush") }, "EV bg.begin name=flush\n"},
		{func() { End("flush") }, "EV bg.end name=flush\n"},
		{func() { Want("Put", "flush") }, "EV pair.want op=Put bg=flush\n"},
		{func() { e := Op("a b"); e() }, "EV op.begin name=\"a b\"\nEV op.end name=\"a b\"\n"},
		{func() { e := Op(""); e() }, "EV op.begin name=\"\"\nEV op.end name=\"\"\n"},
	} {
		if got := stdout(t, c.mark); got != c.want {
			t.Errorf("lines %q, want %q", got, c.want)
		}
	}
}

// Op's end is once for the operation, not once per caller: eight goroutines
// ending one operation at once still write one op.end line.
func TestPairOpEndOnce(t *testing.T) {
	got := stdout(t, func() {
		e := Op("Put")
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				e()
			}()
		}
		wg.Wait()
	})
	if want := "EV op.begin name=Put\nEV op.end name=Put\n"; got != want {
		t.Fatalf("%d op.end lines (%q), want %q", strings.Count(got, "op.end"), got, want)
	}
}
