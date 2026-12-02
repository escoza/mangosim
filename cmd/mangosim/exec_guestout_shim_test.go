package main

// newRecord is an execRecord holding g as its raw output.
func newRecord(g guestOut) execRecord {
	return execRecord{Test: "TestA", Class: "fail", out: g.plain(), rawOut: g}
}
