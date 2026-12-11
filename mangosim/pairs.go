package mangosim

import "sync"

// Experimental: KindOpBegin is the kind of the line that says an operation
// started. Op writes it as "EV op.begin name=<operation>", and
// coverage.Analyze pairs the operation with each background activity that
// runs on the node at that moment. May change in any 0.x release.
const KindOpBegin = "op.begin"

// Experimental: KindOpEnd is the kind of the line that says an operation
// ended: "EV op.end name=<operation>", the line the end of Op writes. May
// change in any 0.x release.
const KindOpEnd = "op.end"

// Experimental: KindBgBegin is the kind of the line that says a background
// activity started. Begin writes it as "EV bg.begin name=<activity>". May
// change in any 0.x release.
const KindBgBegin = "bg.begin"

// Experimental: KindBgEnd is the kind of the line that says a background
// activity ended: "EV bg.end name=<activity>", the line End writes. May
// change in any 0.x release.
const KindBgEnd = "bg.end"

// Experimental: KindPairWant is the kind of the line that declares a pair a
// test means to reach. Want writes it as "EV pair.want op=<operation>
// bg=<activity>", and coverage.Wants reads it. May change in any 0.x release.
const KindPairWant = "pair.want"

// Experimental: Op marks the operation name as running, from this call until
// the returned end is called, for the pair coverage (coverage.Analyze): an
// operation that starts while a background activity runs (Begin, End) on the
// same node is a pair, a pr:<operation>@<activity> key. The usual shape
// defers the end:
//
//	func put(k, v []byte) error {
//		defer mangosim.Op("Put")()
//		return db.Put(k, v)
//	}
//
// Op writes one op.begin line and end one op.end line. End may be called
// from any goroutine and more than once: a second call writes nothing.
// May change in any 0.x release.
func Op(name string) (end func()) {
	Event(KindOpBegin, "name", name)
	var once sync.Once
	return func() { once.Do(func() { Event(KindOpEnd, "name", name) }) }
}

// Experimental: Begin marks the start of the background activity name: work
// the library under test runs on its own, beside the operations a test calls
// (a flush, a compaction). With End it frames the activity for the pair
// coverage (coverage.Analyze): an operation that starts between the two
// lines pairs with it. May change in any 0.x release.
func Begin(activity string) { Event(KindBgBegin, "name", activity) }

// Experimental: End marks the end of the background activity name that Begin
// started. An End with no Begin before it counts for nothing. May change in
// any 0.x release.
func End(activity string) { Event(KindBgEnd, "name", activity) }

// Experimental: Want declares that the test is there to reach one pair: the
// operation op started while the background activity bg ran. It writes one
// pair.want line, which coverage.Wants lists; whether a run reached the pair
// is the pr:<op>@<bg> key of coverage.Analyze. May change in any 0.x release.
func Want(op, activity string) {
	Event(KindPairWant, "op", op, "bg", activity)
}
