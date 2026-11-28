//go:build !linux

package main

import "fmt"

// spaceFull is the spc_* variants' ops (row D10); they need Linux's pwrite and statfs.
func spaceFull(base, variant string) error {
	return fmt.Errorf("spc_* variants need linux: no spaceFull on this platform")
}
