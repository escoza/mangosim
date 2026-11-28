package main

import (
	"os"

	"go.escoza.com/mangosim/mangosim/mmap"
)

// flock is mangosim's flock(2) (the mangosim.flock import).
func flock(f *os.File, how int) error { return mmap.Flock(f, how) }
