package shard

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// SeedRange is an inclusive seed range as parsed from a flag or env value.
// The parsers check syntax only: First may be 0 and Last may be below First;
// every caller keeps its own checks for zero, order and count limits.
type SeedRange struct {
	First uint64 // first seed, inclusive; 0 is a valid seed
	Last  uint64 // last seed, inclusive; below First means an empty range
}

// ParseSeeds reads a seed range in either flag syntax: a bare "N" means 1:N
// and "a:b" means a:b. It checks syntax only — decimal digits, one colon,
// uint64 range — and does not reject 0 or an inverted range; see
// ParseSeedRange for the strict "a:b" form.
func ParseSeeds(s string) (SeedRange, error) {
	a, b, hasColon := strings.Cut(s, ":")
	if !hasColon {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return SeedRange{}, fmt.Errorf("bad seed range %q (want N or a:b)", s)
		}
		return SeedRange{First: 1, Last: n}, nil
	}
	first, err := strconv.ParseUint(a, 10, 64)
	if err != nil {
		return SeedRange{}, fmt.Errorf("bad seed range %q (want a:b)", s)
	}
	last, err := strconv.ParseUint(b, 10, 64)
	if err != nil {
		return SeedRange{}, fmt.Errorf("bad seed range %q (want a:b)", s)
	}
	return SeedRange{First: first, Last: last}, nil
}

// ParseSeedRange reads a strict "a:b" seed range and refuses the bare "N"
// form. Syntax only, like ParseSeeds.
func ParseSeedRange(s string) (SeedRange, error) {
	if _, _, ok := strings.Cut(s, ":"); !ok {
		return SeedRange{}, fmt.Errorf("bad seed range %q (want a:b)", s)
	}
	return ParseSeeds(s)
}

// Count is the number of seeds in the range. A range with Last below First
// counts 0; a range wider than an int saturates at MaxInt.
func (r SeedRange) Count() int {
	if r.Last < r.First {
		return 0
	}
	if r.Last-r.First >= uint64(math.MaxInt) {
		return math.MaxInt
	}
	return int(r.Last - r.First + 1)
}
