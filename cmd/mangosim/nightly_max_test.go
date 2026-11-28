package main

import (
	"math"
	"testing"
)

// shardEnd and plannedSeeds must not wrap at the top of the uint64 range
// (review 472 N5): `-seeds a:max` used to loop for ever, and a+size wrapped.
func TestShardEndNoWrap(t *testing.T) {
	const max = math.MaxUint64
	for _, c := range []struct{ a, to, size, want uint64 }{
		{1, 10, 4, 4},
		{5, 10, 4, 8},
		{9, 10, 4, 10},
		{10, 10, 4, 10},
		{1, 10, 0, 10},
		{1, 10, 100, 10},
		{max - 1, max, 1, max - 1},
		{max, max, 1, max},
		{max - 5, max, 100, max},
		{max - 5, max, 6, max},
		{max - 5, max, 5, max - 1},
		{0, max, 1 << 20, 1<<20 - 1},
		{0, max, max, max - 1},
	} {
		if got := shardEnd(c.a, c.to, c.size); got != c.want {
			t.Errorf("shardEnd(%d, %d, %d) = %d, want %d", c.a, c.to, c.size, got, c.want)
		}
	}
}

func TestPlannedSeedsNoWrap(t *testing.T) {
	const max = math.MaxUint64
	for _, c := range []struct {
		from, to uint64
		want     int
	}{
		{1, 10, 10},
		{7, 7, 1},
		{max, max, 1},
		{max - 1, max, 2},
		{0, max, math.MaxInt}, // 2^64 seeds: n wraps to 0
		{1, max, math.MaxInt}, // 2^64-1 seeds: more than an int holds
	} {
		if got := plannedSeeds(c.from, c.to); got != c.want {
			t.Errorf("plannedSeeds(%d, %d) = %d, want %d", c.from, c.to, got, c.want)
		}
	}
}

// Walking shards the way the nightly loop does ends at `to`, even when `to`
// is MaxUint64, and visits every seed once.
func TestShardWalkEndsAtMax(t *testing.T) {
	const max = math.MaxUint64
	from, to, size := uint64(max-9), uint64(max), uint64(4)
	var ends []uint64
	for a, steps := from, 0; ; steps++ {
		if steps > 10 {
			t.Fatal("shard walk does not end")
		}
		b := shardEnd(a, to, size)
		ends = append(ends, b)
		if b == to {
			break
		}
		a = b + 1
	}
	want := []uint64{max - 6, max - 2, max}
	if len(ends) != len(want) {
		t.Fatalf("ends %v, want %v", ends, want)
	}
	for i := range want {
		if ends[i] != want[i] {
			t.Fatalf("ends %v, want %v", ends, want)
		}
	}
}
