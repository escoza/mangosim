package knob

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.escoza.com/mangosim/mangosim"
)

// harness is a state built for one test, so that no test touches process:
// it reads MANGOSIM_KNOBS from value, counts the calls of its seed source,
// which answers seed, and keeps every event line as mangosim.Event writes it.
type harness struct {
	// st is the state under test.
	st *state
	// seeds counts the calls of st.seed; it changes under st.mu only.
	seeds int
	// events holds the lines st.emit wrote, in order; it changes under
	// st.mu only.
	events []string
}

// newHarness returns a harness whose state reads value and seeds from seed.
func newHarness(value string, seed uint64) *harness {
	h := &harness{}
	h.st = &state{
		getenv: func(string) string { return value },
		seed:   func() uint64 { h.seeds++; return seed },
	}
	h.st.emit = func(kind string, kv ...any) {
		h.events = append(h.events, mangosim.Format(kind, kv...))
	}
	return h
}

// wantPanic calls f and wants it to panic with a string that starts with
// want.
func wantPanic(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Errorf("no panic; want one starting %q", want)
			return
		}
		if msg, ok := r.(string); !ok || !strings.HasPrefix(msg, want) {
			t.Errorf("panic %v; want it to start %q", r, want)
		}
	}()
	f()
}

// TestKnobOff: with MANGOSIM_KNOBS unset ("") and with off, a knob is its
// default, nothing is written and the seed source is never called.
func TestKnobOff(t *testing.T) {
	for _, v := range []string{"", "off"} {
		h := newHarness(v, 9)
		if a, b := h.st.intOf("a", 1, 1000, 7), h.st.choiceOf("b", 3, 10, 20, 30); a != 7 || b != 3 {
			t.Errorf("MANGOSIM_KNOBS=%q: a=%d b=%d, want the defaults 7 and 3", v, a, b)
		}
		if h.seeds != 0 || len(h.events) != 0 {
			t.Errorf("MANGOSIM_KNOBS=%q: %d seed calls and the events %q; want none", v, h.seeds, h.events)
		}
	}
}

// TestKnobDrawRange: under draw, Int stays inside its range and reaches both
// ends, and Choice gives only listed values and reaches each, over 2000
// seeds.
func TestKnobDrawRange(t *testing.T) {
	seen := map[string]int{} // "<name>=<value>": the seeds that gave it
	for seed := uint64(1); seed <= 2000; seed++ {
		h := newHarness("draw", seed)
		a := h.st.intOf("a", 1, 4, 9)
		if a < 1 || a > 4 {
			t.Fatalf("seed %d: a=%d, want 1 to 4", seed, a)
		}
		b := h.st.choiceOf("b", 3, 10, 20, 30)
		if !slices.Contains([]int{10, 20, 30}, b) {
			t.Fatalf("seed %d: b=%d, want 10, 20 or 30", seed, b)
		}
		seen[fmt.Sprintf("a=%d", a)]++
		seen[fmt.Sprintf("b=%d", b)]++
	}
	for _, k := range []string{"a=1", "a=2", "a=3", "a=4", "b=10", "b=20", "b=30"} {
		if seen[k] == 0 {
			t.Errorf("%s in none of 2000 seeds", k)
		}
	}
}

// TestKnobPerName: every name has a stream of its own. A knob's value does
// not depend on which knobs were asked for before it (for seed 5, a is the
// same when two other knobs come first as when it is asked alone), and two
// knobs with one spec and two names do not draw one value: over 200 seeds,
// a and c (both 1 to 1000) are equal in a handful at most and b and d (both
// 10, 20 or 30) in about two thirds, never in every seed.
func TestKnobPerName(t *testing.T) {
	const seed = 5
	alone := newHarness("draw", seed).st.intOf("a", 1, 1000, 7)
	after := newHarness("draw", seed)
	after.st.choiceOf("b", 3, 10, 20, 30)
	after.st.intOf("c", 0, 9, 0)
	if got := after.st.intOf("a", 1, 1000, 7); got != alone {
		t.Errorf("seed %d: a after b and c is %d; alone it is %d", seed, got, alone)
	}
	if bAlone, bAfter := newHarness("draw", seed).st.choiceOf("b", 3, 10, 20, 30), after.st.choiceOf("b", 3, 10, 20, 30); bAlone != bAfter {
		t.Errorf("seed %d: b after a and c is %d; alone it is %d", seed, bAfter, bAlone)
	}
	rangeSame, choiceSame := 0, 0
	for seed := uint64(1); seed <= 200; seed++ {
		h := newHarness("draw", seed)
		if h.st.intOf("a", 1, 1000, 7) == h.st.intOf("c", 1, 1000, 7) {
			rangeSame++
		}
		if h.st.choiceOf("b", 3, 10, 20, 30) == h.st.choiceOf("d", 3, 10, 20, 30) {
			choiceSame++
		}
	}
	if rangeSame > 4 {
		t.Errorf("a and c, two names with one range, drew one value in %d of 200 seeds; two names share a stream", rangeSame)
	}
	if choiceSame > 170 {
		t.Errorf("b and d, two names with one choice list, drew one value in %d of 200 seeds; two names share a stream", choiceSame)
	}
}

// TestKnobMemo: a drawn name is drawn once. A second call gives the same
// value and writes nothing, three names cost one seed call and three
// events, and a name asked for again with another range, another choice
// list or as the other kind panics.
func TestKnobMemo(t *testing.T) {
	h := newHarness("draw", 5)
	first := h.st.intOf("a", 1, 1000, 7)
	h.st.intOf("c", 0, 9, 0)
	if again := h.st.intOf("a", 1, 1000, 7); again != first {
		t.Errorf("a is %d asked for again; the first time it was %d", again, first)
	}
	h.st.choiceOf("b", 3, 10, 20, 30)
	if h.seeds != 1 || len(h.events) != 3 {
		t.Errorf("%d seed calls and the events %q; want 1 seed call and one event per name", h.seeds, h.events)
	}
	const another = `knob: "a" asked again with another range`
	wantPanic(t, another, func() { h.st.intOf("a", 1, 2000, 7) })
	wantPanic(t, another, func() { h.st.intOf("a", 2, 1000, 7) })
	wantPanic(t, another, func() { h.st.choiceOf("a", 3, 7) })
	wantPanic(t, `knob: "b" asked again with another range`, func() { h.st.choiceOf("b", 3, 10, 20) })
	wantPanic(t, `knob: "b" asked again with another range`, func() { h.st.choiceOf("b", 3, 30, 20, 10) })
	if h.seeds != 1 || len(h.events) != 3 {
		t.Errorf("a refused call drew or wrote: %d seed calls and the events %q", h.seeds, h.events)
	}

	// A pinned name is kept the same way.
	p := newHarness("a=3", 5)
	if p.st.intOf("a", 1, 4, 9) != 3 || p.st.intOf("a", 1, 4, 9) != 3 {
		t.Errorf("a pinned to 3 did not give 3 twice")
	}
	if !slices.Equal(p.events, []string{"EV knob name=a value=3 from=pin"}) || p.seeds != 0 {
		t.Errorf("a pinned to 3 and asked for twice: %d seed calls and the events %q; want none and a's one line", p.seeds, p.events)
	}
	wantPanic(t, another, func() { p.st.intOf("a", 1, 5, 9) })
}

// TestKnobPins: a pin gives its value from=pin; under draw the other knobs
// are still drawn and the seed is drawn at the first resolution, a pin's
// included, so that pinning a knob moves no other; under a list alone the
// other knobs are their defaults. A pin that is no value of its knob, a
// name pinned twice and any other token panic before anything is drawn or
// written.
func TestKnobPins(t *testing.T) {
	h := newHarness("draw,a=3", 5)
	if a := h.st.intOf("a", 1, 4, 9); a != 3 || h.seeds != 1 {
		t.Errorf("a pinned to 3 under draw gave %d after %d seed calls; want 3 after 1", a, h.seeds)
	}
	if !slices.Equal(h.events, []string{"EV knob name=a value=3 from=pin"}) {
		t.Errorf("events %q, want a's pin alone", h.events)
	}
	b := h.st.choiceOf("b", 3, 10, 20, 30)
	if !slices.Contains([]int{10, 20, 30}, b) || len(h.events) != 2 || h.events[1] != fmt.Sprintf("EV knob name=b value=%d from=draw", b) || h.seeds != 1 {
		t.Errorf("b under draw,a=3: b=%d, %d seed calls, events %q; want a draw, one event for it and still one seed call", b, h.seeds, h.events)
	}

	p := newHarness("a=3", 5)
	if p.st.intOf("a", 1, 4, 9) != 3 || p.st.choiceOf("b", 3, 10, 20, 30) != 3 {
		t.Errorf("under a=3: a=%d b=%d, want the pin 3 and the default 3", p.st.intOf("a", 1, 4, 9), p.st.choiceOf("b", 3, 10, 20, 30))
	}
	if !slices.Equal(p.events, []string{"EV knob name=a value=3 from=pin"}) || p.seeds != 0 {
		t.Errorf("under a=3: %d seed calls and the events %q; want none and a's one line", p.seeds, p.events)
	}
	if z := newHarness("z=1,a=3", 5); z.st.intOf("a", 1, 4, 9) != 3 || len(z.events) != 1 {
		t.Errorf("a pin for a knob that is never asked for is not nothing: a=%d, events %q", z.st.intOf("a", 1, 4, 9), z.events)
	}

	askA := func(h *harness) { h.st.intOf("a", 1, 4, 9) }
	askB := func(h *harness) { h.st.choiceOf("b", 3, 10, 20, 30) }
	const bad = `knob: MANGOSIM_KNOBS: want off, draw or name=<int>:`
	for _, tc := range []struct {
		// what is refused.
		what string
		// knobs is MANGOSIM_KNOBS.
		knobs string
		// want is the start of the panic's message.
		want string
		// ask is the call that meets it.
		ask func(h *harness)
	}{
		{"a pin above the range", "a=5", `knob: MANGOSIM_KNOBS: a pinned to 5, outside its range [1, 4]`, askA},
		{"a pin below the range", "a=0", `knob: MANGOSIM_KNOBS: a pinned to 0, outside its range [1, 4]`, askA},
		{"a pin among no choice", "b=11", `knob: MANGOSIM_KNOBS: b pinned to 11, not one of its choices [10 20 30]`, askB},
		{"a name pinned twice", "a=3,a=4", `knob: MANGOSIM_KNOBS: a pinned twice, to 3 and 4`, askA},
		{"draw after a pin", "a=3,draw", `knob: MANGOSIM_KNOBS: draw comes first, before the pins: "a=3,draw"`, askA},
		{"draw twice", "draw,draw", `knob: MANGOSIM_KNOBS: draw comes first, before the pins: "draw,draw"`, askA},
		{"a word that is no setting", "bogus", bad + ` "bogus"`, askA},
		{"another case", "DRAW", bad + ` "DRAW"`, askA},
		{"off with a pin", "off,a=3", bad + ` "off,a=3"`, askA},
		{"a trailing comma", "draw,", bad + ` "draw,"`, askA},
		{"an empty pin", "a=3,,b=2", bad + ` "a=3,,b=2"`, askA},
		{"a pin with no value", "a=", bad + ` "a="`, askA},
		{"a pin with no number", "a=x", bad + ` "a=x"`, askA},
		{"a pin with no name", "=3", bad + ` "=3"`, askA},
		{"a pin with a number too large", "a=99999999999999999999", bad + ` "a=99999999999999999999"`, askA},
		{"a leading space", " a=3", bad + ` " a=3"`, askA},
		{"a trailing space", "a=3 ", bad + ` "a=3 "`, askA},
	} {
		t.Run(tc.what, func(t *testing.T) {
			h := newHarness(tc.knobs, 5)
			wantPanic(t, tc.want, func() { tc.ask(h) })
			if h.seeds != 0 || len(h.events) != 0 {
				t.Errorf("MANGOSIM_KNOBS=%q: a refused call drew or wrote: %d seed calls, events %q", tc.knobs, h.seeds, h.events)
			}
		})
	}
}

// TestKnobValidate: Validate accepts empty, off, draw and valid pin lists
// and refuses every malformed form with the exact message parseMode uses
// for a guest panic.
func TestKnobValidate(t *testing.T) {
	for _, tc := range []struct {
		v    string // MANGOSIM_KNOBS value passed to Validate
		want string // whole error string, or "" when accepted
	}{
		{"", ""},
		{"off", ""},
		{"draw", ""},
		{"a=3", ""},
		{"draw,a=3", ""},
		{"a=x", `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a=x"`},
		{"a", `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a"`},
		{"a=3,", `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a=3,"`},
		{"=3", `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "=3"`},
		{"draw,draw", `knob: MANGOSIM_KNOBS: draw comes first, before the pins: "draw,draw"`},
		{"a=3,a=4", `knob: MANGOSIM_KNOBS: a pinned twice, to 3 and 4`},
		{"a=3,draw", `knob: MANGOSIM_KNOBS: draw comes first, before the pins: "a=3,draw"`},
		{"a =3", `knob: MANGOSIM_KNOBS: want off, draw or name=<int>: "a =3"`},
	} {
		err := Validate(tc.v)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != tc.want {
			t.Errorf("Validate(%q) = %q, want %q", tc.v, got, tc.want)
		}
	}
}

// TestKnobEventLine: the line of a pinned knob and of a drawn one, whole.
func TestKnobEventLine(t *testing.T) {
	p := newHarness("a=3", 5)
	p.st.intOf("a", 1, 4, 9)
	if want := []string{"EV knob name=a value=3 from=pin"}; !slices.Equal(p.events, want) {
		t.Errorf("a pinned to 3 wrote %q, want %q", p.events, want)
	}
	d := newHarness("draw", 5)
	v := d.st.intOf("a", 1, 4, 9)
	if want := []string{fmt.Sprintf("EV knob name=a value=%d from=draw", v)}; !slices.Equal(d.events, want) {
		t.Errorf("a drawn as %d wrote %q, want %q", v, d.events, want)
	}
}

// TestKnobBadSpec: a range that is empty and a choice list that is empty
// are refused under off, under draw and under a pin alike, before anything
// is drawn or written.
func TestKnobBadSpec(t *testing.T) {
	for _, v := range []string{"", "draw", "a=3"} {
		h := newHarness(v, 5)
		wantPanic(t, `knob: Int("a"): low 2 above high 1`, func() { h.st.intOf("a", 2, 1, 9) })
		wantPanic(t, `knob: Choice("b"): no choice`, func() { h.st.choiceOf("b", 3) })
		wantPanic(t, `knob: Choice("b"): no choice`, func() { h.st.choiceOf("b", 3, []int{}...) })
		if h.seeds != 0 || len(h.events) != 0 {
			t.Errorf("MANGOSIM_KNOBS=%q: a refused spec drew or wrote: %d seed calls, events %q", v, h.seeds, h.events)
		}
	}
}

// TestKnobOneValueRange: a one-value range, lo == hi, is valid, and every
// draw returns that value with the draws off, on and pinned alike. A default
// outside the one-value range is still the value with the draws off (the
// default need not lie in the drawn range), and a pin of it is refused whole,
// as any out-of-range pin is. lo one above hi is the empty range, refused
// whole, as before.
func TestKnobOneValueRange(t *testing.T) {
	// lo == hi == default: the one value, from off, draw and pin alike.
	for _, tc := range []struct {
		what   string
		knobs  string
		seed   uint64
		want   int
		events []string
		seeds  int
	}{
		{"off", "", 9, 4, nil, 0},
		{"draw", "draw", 9, 4, []string{"EV knob name=a value=4 from=draw"}, 1},
		{"pin", "a=4", 9, 4, []string{"EV knob name=a value=4 from=pin"}, 0},
	} {
		t.Run("lo==hi==def/"+tc.what, func(t *testing.T) {
			h := newHarness(tc.knobs, tc.seed)
			if got := h.st.intOf("a", 4, 4, 4); got != tc.want {
				t.Errorf("Int(\"a\", 4, 4, 4) under %q gave %d, want %d", tc.knobs, got, tc.want)
			}
			if !slices.Equal(h.events, tc.events) || h.seeds != tc.seeds {
				t.Errorf("Int(\"a\", 4, 4, 4) under %q: %d seed calls, events %q; want %d and %q",
					tc.knobs, h.seeds, h.events, tc.seeds, tc.events)
			}
		})
	}

	// lo == hi != default: the one value is drawn; with the draws off the knob
	// is the default; a pin of that out-of-range default is refused whole.
	draw := newHarness("draw", 9)
	if got := draw.st.intOf("a", 4, 4, 9); got != 4 {
		t.Errorf("Int(\"a\", 4, 4, 9) under draw gave %d, want the one value 4", got)
	}
	off := newHarness("", 9)
	if got := off.st.intOf("a", 4, 4, 9); got != 9 || off.seeds != 0 || len(off.events) != 0 {
		t.Errorf("Int(\"a\", 4, 4, 9) with the draws off gave %d after %d seed calls and events %q; want the default 9 and nothing",
			got, off.seeds, off.events)
	}
	wantPanic(t, `knob: MANGOSIM_KNOBS: a pinned to 9, outside its range [4, 4]`, func() {
		newHarness("a=9", 9).st.intOf("a", 4, 4, 9)
	})

	// lo == hi+1: the empty range is refused whole under off, draw and a pin.
	for _, knobs := range []string{"", "draw", "a=4"} {
		wantPanic(t, `knob: Int("a"): low 5 above high 4`, func() {
			newHarness(knobs, 9).st.intOf("a", 5, 4, 9)
		})
	}
}

// TestKnobGolden: the drawn values of a fixed seed, as literals. The PCG
// stream is a trace contract (knobStream): a recorded seed's EV knob lines
// are what a rerun must reproduce, so a change to the stream, the name hash
// or the seed combination must fail here, not move a trace silently. Seed 5:
//
//	a = Int("a", 1, 1000, 7)        = 425
//	b = Choice("b", 3, 10, 20, 30)  = 20
//	e = Int("e", 100, 200, 150)     = 172
func TestKnobGolden(t *testing.T) {
	h := newHarness("draw", 5)
	a := h.st.intOf("a", 1, 1000, 7)
	b := h.st.choiceOf("b", 3, 10, 20, 30)
	e := h.st.intOf("e", 100, 200, 150)
	if a != 425 || b != 20 || e != 172 {
		t.Fatalf("seed 5 drew a=%d b=%d e=%d, want 425, 20 and 172: the knob stream moved", a, b, e)
	}
	want := []string{
		"EV knob name=a value=425 from=draw",
		"EV knob name=b value=20 from=draw",
		"EV knob name=e value=172 from=draw",
	}
	if !slices.Equal(h.events, want) {
		t.Errorf("seed 5 wrote %q, want %q", h.events, want)
	}
}

// TestKnobNameHash: a knob's stream is keyed by the 64-bit FNV-1a hash of
// its name, against the published vectors, so the variant cannot change
// unnoticed and with it every drawn value.
func TestKnobNameHash(t *testing.T) {
	for s, want := range map[string]uint64{"": 0xcbf29ce484222325, "a": 0xaf63dc4c8601ec8c, "b": 0xaf63df4c8601f1a5, "foobar": 0x85944171f73967e8} {
		if got := fnv64a(s); got != want {
			t.Errorf("fnv64a(%q) = %#x, want %#x", s, got, want)
		}
	}
}

// TestKnobConcurrent: knobs asked for from several goroutines at once are
// drawn once each, and every goroutine gets the same value.
func TestKnobConcurrent(t *testing.T) {
	h := newHarness("draw", 5)
	const goroutines = 16
	values := make([]int, goroutines)
	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			values[i] = h.st.intOf("a", 1, 1000, 7)
		}()
	}
	wg.Wait()
	for i, v := range values {
		if v != values[0] {
			t.Fatalf("goroutine %d got %d; the first got %d", i, v, values[0])
		}
	}
	if h.seeds != 1 || len(h.events) != 1 {
		t.Errorf("a asked for by %d goroutines: %d seed calls and the events %q; want 1 and one line", goroutines, h.seeds, h.events)
	}
}

// TestKnobLockHolds: the first resolution holds mu across getenv's parse,
// the seed draw and emit, so a second caller asking at the same time waits
// and sees the memo instead of drawing again. The harness's seed source is
// replaced with one that signals when the draw is running and then blocks
// until the test says go: goroutine 1 is held inside the draw, and mu is
// taken there — a resolve that lets mu go before the draw (or never takes
// it) lets the test take it from under the running draw.
func TestKnobLockHolds(t *testing.T) {
	h := newHarness("draw", 5)
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	h.st.seed = func() uint64 {
		h.seeds++
		entered <- struct{}{}
		<-release
		return 5
	}
	vals := make([]int, 2)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		vals[0] = h.st.intOf("a", 1, 1000, 7)
	}()
	<-entered // goroutine 1 is inside the seed source
	if h.st.mu.TryLock() {
		h.st.mu.Unlock()
		close(release)
		t.Fatalf("the test took mu while goroutine 1 was inside the seed source; resolve does not hold it across the first draw")
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		vals[1] = h.st.intOf("a", 1, 1000, 7)
	}()
	close(release)
	wg.Wait()
	if vals[0] != 425 || vals[1] != vals[0] {
		t.Errorf("a asked for by two goroutines at once: %d and %d; want one draw of 425 (the seed-5 value TestKnobGolden pins) for both", vals[0], vals[1])
	}
	if h.seeds != 1 || !slices.Equal(h.events, []string{"EV knob name=a value=425 from=draw"}) {
		t.Errorf("a asked for by two goroutines at once: %d seed calls and the events %q; want 1 seed call and a's one line", h.seeds, h.events)
	}
}

// TestKnobLockHeldThroughEmit: the first resolution holds mu not only across
// the seed draw but through the memo write and the emit call, so a second
// caller asking while the event line is written waits and sees the memo
// instead of drawing (or pinning) again and writing a second line for the
// name. The harness's emit is replaced with one that records the line,
// signals when it is running and then blocks until the test says go:
// goroutine 1 is held inside emit, and mu is taken there — a resolve that
// lets mu go before the emit (unlocking before the memo write, unlocking
// just before emit, or running emit after the unlock) lets the test take it
// from under the running emit. Two rows: the draw path, and MANGOSIM_KNOBS
// pinning a, whose path writes the memo and emits under the same lock.
func TestKnobLockHeldThroughEmit(t *testing.T) {
	for _, tc := range []struct {
		// what is run: the draw or the pin.
		what string
		// knobs is MANGOSIM_KNOBS.
		knobs string
		// want is the value both callers see.
		want int
		// wantEV is the one event line the two calls write.
		wantEV string
		// wantSeeds is the seed draws the two calls cost.
		wantSeeds int
	}{
		{"draw", "draw", 425, "EV knob name=a value=425 from=draw", 1},
		{"pin", "a=3", 3, "EV knob name=a value=3 from=pin", 0},
	} {
		t.Run(tc.what, func(t *testing.T) {
			h := newHarness(tc.knobs, 5)
			entered := make(chan struct{}, 2)
			release := make(chan struct{})
			h.st.emit = func(kind string, kv ...any) {
				h.events = append(h.events, mangosim.Format(kind, kv...))
				entered <- struct{}{}
				<-release
			}
			vals := make([]int, 2)
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				vals[0] = h.st.intOf("a", 1, 1000, 7)
			}()
			<-entered // goroutine 1 is inside emit
			if h.st.mu.TryLock() {
				h.st.mu.Unlock()
				close(release)
				t.Fatalf("the test took mu while goroutine 1 was inside emit; resolve does not hold it through the memo write and the event line")
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				vals[1] = h.st.intOf("a", 1, 1000, 7)
			}()
			close(release)
			wg.Wait()
			if vals[0] != tc.want || vals[1] != vals[0] {
				t.Errorf("a asked for by two goroutines at once under %q: %d and %d; want %d for both", tc.knobs, vals[0], vals[1], tc.want)
			}
			if h.seeds != tc.wantSeeds || !slices.Equal(h.events, []string{tc.wantEV}) {
				t.Errorf("a asked for by two goroutines at once under %q: %d seed calls and the events %q; want %d and %q", tc.knobs, h.seeds, h.events, tc.wantSeeds, tc.wantEV)
			}
		})
	}
}

// useProcess points Int and Choice at st for the test and puts back what
// they pointed at once it ends: the one way a test reaches the exported
// functions, which no main and no other test of the module calls
// (codecheck's TestDeadcode). The state the package starts with is never
// used by a test. A later install in one test replaces an earlier one, and
// each is undone in turn.
func useProcess(t *testing.T, st *state) {
	t.Helper()
	saved := process
	process = st
	t.Cleanup(func() { process = saved })
}

// TestExported: Int and Choice are intOf and choiceOf of the state they
// find, so with a test's state installed they draw what that state draws
// and write what it writes, and with its draws off they are the defaults.
func TestExported(t *testing.T) {
	h := newHarness("draw", 5)
	want := newHarness("draw", 5)
	useProcess(t, h.st)
	a, b := Int("a", 1, 1000, 7), Choice("b", 3, 10, 20, 30)
	if wa, wb := want.st.intOf("a", 1, 1000, 7), want.st.choiceOf("b", 3, 10, 20, 30); a != wa || b != wb {
		t.Errorf("Int and Choice gave a=%d b=%d; the same seed through the state gives %d and %d", a, b, wa, wb)
	}
	if !slices.Equal(h.events, want.events) || len(h.events) != 2 {
		t.Errorf("Int and Choice wrote %q; the same draws through the state write %q", h.events, want.events)
	}
	if Int("a", 1, 1000, 7) != a || len(h.events) != 2 {
		t.Errorf("Int asked for again moved a or wrote an event: %q", h.events)
	}
	useProcess(t, newHarness("", 5).st)
	if Int("c", 1, 1000, 7) != 7 || Choice("d", 3, 10, 20, 30) != 3 {
		t.Errorf("with the draws off Int and Choice are not the defaults")
	}
}
