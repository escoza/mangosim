package host

// opKind is one row of opKinds: one op fault kind (a plan event with an Op
// index instead of a time window, injected through Config.Arm; arm.go),
// with everything the per-kind switches knew.
type opKind struct {
	kind string // the FaultEvent.Kind string (the F* constant, arm.go)
	// stream is the arm stream that numbers the kind's ops (armKey.stream):
	// 0 disk ops, 1 TCP data segments, 2 UDP datagrams, 3 SYNs, 4 FINs,
	// 5 accepts; -1 when no arm stream numbers them (armInit keys no such event).
	stream int
	// noun is what Op counts, for FaultEvent.String: "<node> <noun> #<op>".
	noun string
	// since is the first plan version that can hold the kind: Config.checkArm
	// refuses it in an older plan, which no host could have recorded it in.
	since int
	// check, when set, is the kind's own Plan.Validate rule (validateOpFault)
	// in place of the default, which refuses only a negative Op.
	check func(e FaultEvent, bad func(string, ...any))
}

// opKinds is the op-kind table (A2), one row per op fault kind. It is read
// by IsOpFault, armInit's plan keys, Plan.Validate (validateOpFault),
// FaultEvent.String (describeOp) and Config.checkArm, so a new op kind is
// one row here plus its engine effect. The order is table order only: no
// draw, number or trace line depends on it. The disk pick (FDiskPick,
// pick.go) is not a row: it picks an outcome rather than injecting a fault,
// and keeps its own arm in validateOpFault and describeOp.
var opKinds = []opKind{
	{FDiskEIO, 0, "disk op", 1, nil},
	{FDiskENOSPC, 0, "disk op", 1, nil},
	{FNetDrop, 1, "segment", 1, nil},
	{FNetReset, 1, "segment", 1, nil},
	{FNetLoss, 1, "segment", 1, nil},
	{FUDPLoss, 2, "datagram", 1, nil},
	{FUDPReorder, 2, "datagram", 1, nil},
	{FUDPDup, 2, "datagram", 1, nil},
	{FSYNDrop, 3, "SYN", ctlPlanVersion, nil},
	{FFINDrop, 4, "FIN", ctlPlanVersion, nil},
	{FNetProbe, 5, "accept", ctlPlanVersion, nil},
	{FNetHalfOpen, 1, "segment", ctlPlanVersion, nil},
	// A crash-point is numbered among the crash scope's candidates
	// (crashscope.go), which Config.Arm does not count: no stream.
	{FCrashPoint, -1, "power loss after crash-scope disk op", 1, checkCrashPoint},
}

// checkCrashPoint is the crash-point row's Plan.Validate rule: one node, and
// the Op of a candidate, which are numbered from 1.
func checkCrashPoint(e FaultEvent, bad func(string, ...any)) {
	if len(e.Nodes) != 1 {
		bad("want exactly one node, have %v", e.Nodes)
	}
	if e.Op < 1 {
		bad("crash-point op %d: candidates are numbered from 1", e.Op)
	}
}

// opRow returns the table row of kind, or nil when kind is not an op fault
// kind.
func opRow(kind string) *opKind {
	for i := range opKinds {
		if opKinds[i].kind == kind {
			return &opKinds[i]
		}
	}
	return nil
}
