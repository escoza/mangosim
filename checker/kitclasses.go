package checker

// KitClass is one class CheckKit can print: the text before the first colon of
// a line in KitReport.Violations or KitReport.Warnings (see Class).
type KitClass struct {
	Name string // the class as it is printed; non-empty, unique
	Warn bool   // only ever a warning, never a violation
}

// KitClasses is every class CheckKit can print. Callers that name classes
// (an adapter's class table, the known-bug registry's checks) build on it
// instead of keeping their own copy of the kit's rules. It is append only.
// "kv linearizability" is both a violation and an inconclusive warning, so it
// is Warn false. TestKitClassesComplete keeps it equal to the literals in kit.go and
// storeunreadable.go.
var KitClasses = []KitClass{
	{Name: "at-most-once"},
	{Name: "ack-without-effect"},
	{Name: "inconclusive", Warn: true},
	{Name: "lease exclusivity"},
	{Name: "fencing"},
	{Name: "convergence"},
	{Name: "liveness"},
	{Name: "kv linearizability"},
	{Name: "store unreadable"},
}
