package checker

// kitRule is one invariant of the kit: a stable name, a one-line doc and the
// check. CheckKit runs kitRules in table order and appends each rule's
// violations and warnings to the report, so the table order is the order of
// lines in KitReport (the viewer and golden files show it). The table is
// append-only. No rule draws from a random stream, so the order is not a
// simulation trace contract; it is a verdict-text contract.
//
// A new rule is one file rule_<name>.go with its check function and test,
// and one line in kitRules (TestKitRulesTable enforces the table, the docs
// and the SPEC.md Covers entry).
type kitRule struct {
	// Name is the stable rule name, listed in SPEC.md "Covers". Unique,
	// lower-case, words joined by "-".
	Name string
	// Doc is a one-line statement of the invariant.
	Doc string
	// Check returns the rule's violations and warnings for the events in
	// trace order. It is a pure function of evs and cfg. It may set the
	// rule-specific fields of r (Linearizable and KVOps for "kv-linearizable");
	// it must not append to r.Violations or r.Warnings, CheckKit does.
	Check func(evs []KitEvent, cfg KitConfig, r *KitReport) (violations []Violation, warnings []string)
}

// kitRules are all the kit's rules, in the order CheckKit runs them.
var kitRules = []kitRule{
	{
		Name: "at-most-once",
		Doc:  "each (scope, id) has at most one effect event over the whole run",
		Check: func(evs []KitEvent, _ KitConfig, _ *KitReport) ([]Violation, []string) {
			return AtMostOnce(evs)
		},
	},
	{
		Name: "ack-has-effect",
		Doc:  "every acknowledged (scope, id) has an effect event somewhere in the run",
		Check: func(evs []KitEvent, _ KitConfig, r *KitReport) ([]Violation, []string) {
			return ackHasEffect(evs, r.lastInc, r.backed, r.serversDown, r.unreadable, r.eioMark)
		},
	},
	{
		Name: "lease-exclusivity",
		Doc:  "no two holders of the same lease overlap in virtual time",
		Check: func(evs []KitEvent, _ KitConfig, _ *KitReport) ([]Violation, []string) {
			return LeaseExclusivity(evs)
		},
	},
	{
		Name: "fencing",
		Doc:  "fencing tokens never decrease; a resource never accepts a stale token",
		Check: func(evs []KitEvent, _ KitConfig, _ *KitReport) ([]Violation, []string) {
			return Fencing(evs)
		},
	},
	{
		Name: "convergence",
		Doc:  "after the configured quiescence time, replicas agree on their reported state",
		Check: func(evs []KitEvent, cfg KitConfig, _ *KitReport) ([]Violation, []string) {
			return Convergence(evs, cfg.Converge)
		},
	},
	{
		Name: "kv-linearizable",
		Doc:  "the kv.* operation history is linearizable (porcupine, partitioned by key)",
		Check: func(evs []KitEvent, cfg KitConfig, r *KitReport) ([]Violation, []string) {
			v, w, res, n := kvLinearizable(evs, cfg.LinTimeout)
			r.Linearizable, r.KVOps = res, n
			return v, w
		},
	},
	{
		Name: "progress",
		Doc:  "at least Min events of the progress kind (default ack) at or after the liveness time",
		Check: func(evs []KitEvent, cfg KitConfig, _ *KitReport) ([]Violation, []string) {
			return Progress(evs, cfg.Progress)
		},
	},
}
