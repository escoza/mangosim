package shard

import (
	"math"
	"testing"
)

func TestParseSeeds(t *testing.T) {
	parses := []struct {
		in   string    // the flag value as written
		want SeedRange // the range as parsed, with no zero or order check applied
	}{
		// bare N means 1:N
		{"5", SeedRange{1, 5}},
		{"300", SeedRange{1, 300}},
		{"3:7", SeedRange{3, 7}},
		// inverted range is the caller's check
		{"7:3", SeedRange{7, 3}},
		// 0 is the caller's check
		{"0:3", SeedRange{0, 3}},
		{"0:0", SeedRange{0, 0}},
		// leading zeros
		{"05:07", SeedRange{5, 7}},
		{"1:18446744073709551615", SeedRange{1, math.MaxUint64}},
		{"18446744073709551615:18446744073709551615", SeedRange{math.MaxUint64, math.MaxUint64}},
	}
	for _, c := range parses {
		got, err := ParseSeeds(c.in)
		if err != nil || got != c.want {
			t.Errorf("ParseSeeds(%q) = %v, %v; want %v, nil", c.in, got, err, c.want)
		}
	}
	// Spaces, signs, other bases, underscores, overflow, a missing or repeated
	// half and trailing text are refused: none of them is a seed range.
	refused := []string{
		"", "a", "a:b", "1:", ":2", ":", "1:2:3",
		"5:7x", "5:7:9", "05x:1",
		" 5:7", "5: 7", "5:7 ", "5:7\t", "\t5:7",
		"+5:7", "-5:7", "+5", " 5",
		"0x10:2", "1_0:2",
		"99999999999999999999999:1", "18446744073709551616:1",
	}
	for _, s := range refused {
		if r, err := ParseSeeds(s); err == nil {
			t.Errorf("ParseSeeds(%q) accepted %v", s, r)
		}
	}
}

func TestParseSeedRange(t *testing.T) {
	parses := []struct {
		in   string    // the flag value as written
		want SeedRange // the range as parsed, with no zero or order check applied
	}{
		{"3:7", SeedRange{3, 7}},
		// inverted range is the caller's check
		{"7:3", SeedRange{7, 3}},
		// 0 is the caller's check
		{"0:3", SeedRange{0, 3}},
		{"0:0", SeedRange{0, 0}},
		// leading zeros
		{"05:07", SeedRange{5, 7}},
		{"18446744073709551615:18446744073709551615", SeedRange{math.MaxUint64, math.MaxUint64}},
	}
	for _, c := range parses {
		got, err := ParseSeedRange(c.in)
		if err != nil || got != c.want {
			t.Errorf("ParseSeedRange(%q) = %v, %v; want %v, nil", c.in, got, err, c.want)
		}
	}
	// The strict form additionally refuses the bare "N" form that ParseSeeds
	// takes for 1:N.
	for _, s := range []string{"5", "300", "+5", " 5"} {
		if r, err := ParseSeedRange(s); err == nil {
			t.Errorf("ParseSeedRange(%q) accepted the bare N form as %v", s, r)
		}
	}
}

func TestSeedRangeCount(t *testing.T) {
	tests := []struct {
		r    SeedRange // the range to count
		want int       // its seed count; an inverted range counts 0, one wider than an int saturates at MaxInt
	}{
		{SeedRange{3, 7}, 5},
		{SeedRange{1, 5}, 5},
		{SeedRange{0, 3}, 4},
		{SeedRange{0, 0}, 1},
		{SeedRange{math.MaxUint64, math.MaxUint64}, 1},
		{SeedRange{math.MaxUint64 - 1, math.MaxUint64}, 2},
		// inverted range
		{SeedRange{7, 3}, 0},
		// full uint64 interval saturates
		{SeedRange{0, math.MaxUint64}, math.MaxInt},
		// exact fit: MaxInt seeds, one under the saturation edge
		{SeedRange{1, math.MaxInt}, math.MaxInt},
		// one wider than the exact fit saturates too
		{SeedRange{0, math.MaxInt}, math.MaxInt},
	}
	for _, c := range tests {
		if got := c.r.Count(); got != c.want {
			t.Errorf("%d:%d Count() = %d; want %d", c.r.First, c.r.Last, got, c.want)
		}
	}
}
