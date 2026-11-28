package disk

import (
	"math/rand/v2"
	"testing"
	"time"
)

// TestScaledLat is the product of scaledLat's two conjuncts (scale > 1, lat
// == 0) with each side of both: lat -1ns, 0, 1ns, 1ms by scale 0, 1, 2, 5.
// A slow window (scale > 1) floors a lat of 0 to 1 ms (slow-disk's rule,
// now slow-io's too) and multiplies; scale <= 1 leaves lat as is.
func TestScaledLat(t *testing.T) {
	ms := time.Millisecond
	for _, c := range []struct {
		lat   time.Duration
		scale int
		want  time.Duration
	}{
		{-1, 0, -1}, {-1, 1, -1}, {-1, 2, -2}, {-1, 5, -5},
		{0, 0, 0}, {0, 1, 0}, {0, 2, 2 * ms}, {0, 5, 5 * ms},
		{1, 0, 1}, {1, 1, 1}, {1, 2, 2}, {1, 5, 5},
		{ms, 0, ms}, {ms, 1, ms}, {ms, 2, 2 * ms}, {ms, 5, 5 * ms},
	} {
		if got := scaledLat(c.lat, c.scale); got != c.want {
			t.Errorf("scaledLat(%v, %d) = %v, want %v", c.lat, c.scale, got, c.want)
		}
	}
}

// TestCallDelayScaleDraws: CallDelay draws nothing at lat 0 and scale 1 (the
// pre-slow-io stream), one draw in [l/2, 3l/2) for l = scaledLat otherwise,
// and syncDelay is the same function of FsyncLat.
func TestCallDelayScaleDraws(t *testing.T) {
	ms := time.Millisecond
	for _, c := range []struct {
		lat     time.Duration
		scale   int
		lo, hi  time.Duration
		advance bool // the call consumed a draw
	}{
		{0, 1, 0, 0, false},
		{0, 0, 0, 0, false},
		{-ms, 3, 0, 0, false},
		{0, 2, ms, 3 * ms, true},
		{2 * ms, 1, ms, 3 * ms, true},
		{2 * ms, 3, 3 * ms, 9 * ms, true},
	} {
		a := New(Mode{FsyncLat: c.lat}, rand.New(rand.NewPCG(1, 2)))
		b := New(Mode{FsyncLat: c.lat}, rand.New(rand.NewPCG(1, 2)))
		d := a.CallDelay(c.lat, c.scale)
		if d < c.lo || (c.advance && d >= c.hi) || (!c.advance && d != 0) {
			t.Errorf("CallDelay(%v, %d) = %v, want in [%v, %v)", c.lat, c.scale, d, c.lo, c.hi)
		}
		if s := b.syncDelay(c.scale); s != d {
			t.Errorf("syncDelay(%d) at FsyncLat %v = %v, CallDelay %v", c.scale, c.lat, s, d)
		}
		// whether a draw was consumed shows in the next draw
		x, y := a.CallDelay(time.Second, 1), New(Mode{}, rand.New(rand.NewPCG(1, 2))).CallDelay(time.Second, 1)
		if (x != y) != c.advance {
			t.Errorf("CallDelay(%v, %d): draw consumed = %v, want %v", c.lat, c.scale, x != y, c.advance)
		}
	}
}
