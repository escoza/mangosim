package check

import "go.escoza.com/mangosim/checker"

// ClassInfo is one row of Classes: a class name the checker prints (the text
// before the first colon of a violation or warning, checker.Class), and
// whether it is a warning class.
type ClassInfo struct {
	Name string // the class as checker.Class returns it; non-empty, unique
	Warn bool   // an inconclusive-warning class (Report.Warnings), not a violation class
}

// Classes is the table of every class this package's own literals (and the
// readBeforeSyncReason constant a "%s: ..." format renders) print. It
// is append only, because the known-bug registry (knownbug,
// bugs.json) names classes and scenario/knownbug_test.go validates every pebble
// row's class against ClassKnown. A new class literal is one line here;
// TestClassesComplete fails until it is. The kit's classes (Check passes
// checker.CheckKit's lines through) are checker.KitClasses, which ClassKnown
// also reads, so they are not copied here.
var Classes = []ClassInfo{
	{Name: "vacuous run"},
	{Name: "client crash"},
	{Name: "open-teardown-panic"},
	{Name: "restart failure"},
	{Name: "harness-incomplete"},
	{Name: "batch-atomicity"},
	{Name: "read before WAL sync, lost at power loss", Warn: true},
}

// ClassKnown reports whether name is a class of Classes or of
// checker.KitClasses, and whether it is a warning class there. A name in
// neither is not known: fail closed.
func ClassKnown(name string) (known, warn bool) {
	for _, c := range Classes {
		if c.Name == name {
			return true, c.Warn
		}
	}
	for _, k := range checker.KitClasses {
		if k.Name == name {
			return true, k.Warn
		}
	}
	return false, false
}
