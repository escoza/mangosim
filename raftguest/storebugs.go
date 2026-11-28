package main

import "fmt"

// fileOnlyBugs are the planted bugs that only the file store implements:
// bbolt and raft-wal have no stable-store or directory fsync to skip.
var fileOnlyBugs = []string{"nostablesync", "nodirsync"}

// checkStoreBugs refuses a planted bug the store kind cannot plant, so a
// calibration run never passes because its bug was silently dropped. The
// refusal is a guest FATAL at first boot, and the checker's guestFatalRules
// turns that into a violation, so every run, sweep and replay is bad
// (scenario's TestX2StoreBugRefusalIsBad runs the guest end to end). It has
// no build tag so the default build's tests cover it; only store_x2.go
// (-store bolt|wal) calls it.
func checkStoreBugs(kind string, o opts) error {
	if kind == "file" {
		return nil
	}
	for _, b := range fileOnlyBugs {
		if hasBug(o, b) {
			return fmt.Errorf("-bug %s needs -store file: the %s store cannot plant it", b, kind)
		}
	}
	return nil
}
