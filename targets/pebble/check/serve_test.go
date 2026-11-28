package check

// Seed 844682's two gaps in the read-before-sync excuse (linexcuse.go): the
// pre-kill re-check left out a write an earlier incarnation served whose
// record survived (recoveredBefore), and lostWrites charged a write to the
// power loss of an incarnation that had not listened yet (powerLoss.listen).

import (
	"slices"
	"testing"
	"time"
)

// recTr is the recovered-write shape: c8-1 acked; W = c9-0 of k9 invoked in
// n0.0 (or, with off set, off from n0.1's first line, the spawn), ended
// status ("" = pending) and in the dump unless lost; n0.0 killed -9; n0.1
// spawned, listening 1 ms later; old reads c8-1 after the listen line, and
// early is invoked before it and returns c8-1 after it (completion bound); g0
// reads W's value (got); c9-1 pending, read by g1, lost at n0.1's power loss;
// with acked, a9 is acked on k9 after g0 and lost (no effect, no ack line).
type recRow struct {
	status, got string
	off         *time.Duration
	lost, old   bool
	early       bool
	acked       bool
}

func recTr(o recRow) []byte {
	ms := time.Millisecond
	r := newRV().ack("c8-1", "k9", false)
	w := func() {
		r.put("c9-0", "k9", false)
		if o.status != "" {
			r.after(0).end("c9-0", o.status)
		}
	}
	if o.off == nil {
		w()
	}
	r.killed("n0.0", "KILL")
	r.inc, r.restarted = 1, true
	switch {
	case o.off == nil:
		r.raw("n0.1", "spawn")
	case *o.off < 0:
		w()
		r.after(-*o.off).raw("n0.1", "spawn")
	default:
		r.raw("n0.1", "spawn")
		r.after(*o.off)
		w()
	}
	if o.early {
		r.inv("g-early", "k9")
	}
	r.after(ms).say("n0.1", "SERVER up nosync false")
	if o.early {
		r.ok("g-early", "c8-1")
	}
	if o.old {
		r.read("g-old", "k9", "c8-1")
	}
	r.read("g0", "k9", o.got)
	if o.acked {
		r.ack("a9", "k9", false)
		r.ackIDs = slices.DeleteFunc(r.ackIDs, func(id string) bool { return id == "a9" })
	}
	r.put("c9-1", "k9", false).read("g1", "k9", "c9-1").kill()
	if !o.lost {
		r.survive("c9-0")
	}
	if o.acked {
		r.last["k9"] = "c9-0"
	}
	return r.done()
}

// Defect 1: the pre-kill re-check keeps a write an earlier incarnation served
// whose record survived (kv.info or pending, in the dump), completed at the
// killed incarnation's first line; never one invoked at or after that
// incarnation's first line, a failed or lost one, and never past an acked
// write the dump lost or a value no put wrote.
func TestReadBeforeSyncRecoveredWrite(t *testing.T) {
	ns := time.Nanosecond
	at := func(d time.Duration) *time.Duration { return &d }
	ex := "1 pending put(s) and the 1 get(s)"
	runRV(t, map[string]rvRow{
		"W kv.info at a kill -9, in the dump, read in the next incarnation":         {tr: recTr(recRow{status: "info", got: "c9-0"}), excused: true, counts: ex},
		"W pending, in the dump, read in the next incarnation":                      {tr: recTr(recRow{got: "c9-0"}), excused: true, counts: ex},
		"W invoked 1 ns before the next incarnation's first line":                   {tr: recTr(recRow{status: "info", got: "c9-0", off: at(-ns)}), excused: true, counts: ex},
		"W invoked at the next incarnation's first-line instant":                    {tr: recTr(recRow{status: "info", got: "c9-0", off: at(0)}), only: true},
		"W invoked 1 ns after the next incarnation's first line":                    {tr: recTr(recRow{status: "info", got: "c9-0", off: at(ns)}), only: true},
		"W kv.info and lost at the kill -9":                                         {tr: recTr(recRow{status: "info", got: "c9-0", lost: true}), only: true},
		"W kv.fail, its effect in the dump":                                         {tr: recTr(recRow{status: "fail", got: "c9-0"})},
		"W recovered, a read of the value before it after the listen line":          {tr: recTr(recRow{status: "info", got: "c9-0", old: true}), only: true},
		"W recovered, a read invoked before the listen line of the value before it": {tr: recTr(recRow{status: "info", got: "c9-0", early: true}), only: true},
		"negative: W recovered, then an acked write the dump lost":                  {tr: recTr(recRow{status: "info", got: "c9-0", acked: true})},
		"negative: W recovered, a read of a value no put wrote":                     {tr: recTr(recRow{status: "info", got: "zz"})},
	})
}

// preKillTr is the recovered-write shape with a get of the old value around
// the killed incarnation's first line: W = c9-0 of k9 invoked in n0.0 (kv.info
// at its own invoke, in the dump); n0.0 killed -9; g-pre reads c8-1 (the value
// before W), invoked inv from n0.1's first line (inv < 0: at the kill -9's
// instant, after n0.0's exit 137 line — a downtime invoke, before n0.1's
// first line and after W's invoke, so W is still open there in the pre-kill
// history — with the spawn 1 ns later, so the invoke is 1 ns before the first
// line); n0.1's SERVER up marker listen off
// the first line; the get's kv.ok at least MinLat after its invoke; g0 reads
// W's value; c9-1 pending, read by g1, lost at n0.1's power loss.
func preKillTr(inv, listen time.Duration) []byte {
	ns, ms := time.Nanosecond, time.Millisecond
	r := newRV().ack("c8-1", "k9", false)
	r.put("c9-0", "k9", false).after(0).end("c9-0", "info")
	r.killed("n0.0", "KILL")
	r.inc, r.restarted = 1, true
	if inv < 0 {
		// The get is invoked at the kill -9's instant, after n0.0's exit 137
		// line (killed writes the kill line and the exit at one instant
		// before it): a downtime invoke, before n0.1's first line and after
		// W's invoke, so W is still open there in the pre-kill history; the
		// spawn follows 1 ns later, so the invoke is 1 ns before the first
		// line, and the response, already in flight, is delivered after the
		// listen marker.
		r.after(0).inv("g-pre", "k9")
		r.after(ns).raw("n0.1", "spawn")
		r.after(listen).say("n0.1", "SERVER up nosync false")
		r.ok("g-pre", "c8-1")
	} else {
		r.raw("n0.1", "spawn")
		if listen <= inv {
			r.after(listen).say("n0.1", "SERVER up nosync false")
			r.after(inv-listen).inv("g-pre", "k9")
		} else {
			r.after(inv).inv("g-pre", "k9")
			r.after(listen-inv).say("n0.1", "SERVER up nosync false")
		}
		d := ms
		if inv < listen {
			d += inv - listen
		}
		r.after(d).ok("g-pre", "c8-1")
	}
	r.read("g0", "k9", "c9-0")
	r.put("c9-1", "k9", false).read("g1", "k9", "c9-1").kill()
	r.survive("c9-0")
	return r.done()
}

// preKillInTr is preKillTr's in-lifetime shape: the get of the old value runs
// entirely inside n0.0's life, invoked 1 ns after W's invoke (c9-0, whose
// kv.info is a tie with it) and returned MinLat later, both before the kill
// line, so the incarnation that served it completed it; the spawn follows the
// kill 1 ns later, so the invoke is far before n0.1's first line. The rest is
// preKillTr's shape: n0.1's SERVER up marker listen off the spawn, g0 reads
// W's value, c9-1 pending, read by g1, lost at n0.1's power loss.
func preKillInTr(listen time.Duration) []byte {
	ns := time.Nanosecond
	r := newRV().ack("c8-1", "k9", false)
	r.put("c9-0", "k9", false).after(0).end("c9-0", "info")
	r.after(ns).inv("g-pre", "k9")
	r.ok("g-pre", "c8-1")
	r.killed("n0.0", "KILL")
	r.inc, r.restarted = 1, true
	r.after(ns).raw("n0.1", "spawn")
	r.after(listen).say("n0.1", "SERVER up nosync false")
	r.read("g0", "k9", "c9-0")
	r.put("c9-1", "k9", false).read("g1", "k9", "c9-1").kill()
	r.survive("c9-0")
	return r.done()
}

// The pre-kill re-check completes the recovered write W at the killed
// incarnation K's first line (max(2*p.first, call(W)), linexcuse.go), so a get
// of the value before W is judged by its invoke against that instant: invoked
// at or after K.first it must see W (not excused), invoked before K.first it
// is concurrent with W in the earlier incarnation (excused). The product of
// the invoke at K.first-1ns / K.first / K.first+1ns with K's listen marker at
// K.first and at K.first+1ms; the -1ns rows are the review's earlier-
// incarnation row (invoked after W's invoke, at the kill -9's instant, with
// the spawn 1 ns later): W is pending there, so the get may precede it. The
// in-lifetime row (preKillInTr) is the same class with the get inside n0.0's
// life, the review's follow-up: invoked and returned between W's invoke and
// the kill line, so nothing about it is a downtime or a straddle.
func TestReadBeforeSyncRecoveredWriteFirstLine(t *testing.T) {
	ns, ms := time.Nanosecond, time.Millisecond
	ex := "1 pending put(s) and the 1 get(s)"
	runRV(t, map[string]rvRow{
		"the old value read at the kill -9's instant, 1 ns before the first line (a downtime get at the kill instant, after W's invoke: concurrent with W), the listen marker at the first line":         {tr: preKillTr(-ns, 0), excused: true, counts: ex},
		"the old value read at the kill -9's instant, 1 ns before the first line (a downtime get at the kill instant, after W's invoke: concurrent with W), the listen marker 1 ms after the first line": {tr: preKillTr(-ns, ms), excused: true, counts: ex},
		"the old value read inside n0.0's life (invoked after W's invoke, returned before the kill line: an earlier-incarnation get concurrent with W), the listen marker at the first line":             {tr: preKillInTr(0), excused: true, counts: ex},
		"the old value read at the first-line instant (W is done there: the get must see it), the listen marker at the first line":                                                                       {tr: preKillTr(0, 0), only: true},
		"the old value read at the first-line instant (W is done there: the get must see it), the listen marker 1 ms after the first line":                                                               {tr: preKillTr(0, ms), only: true},
		"the old value read 1 ns after the first line (after W's completion: the get must see it), the listen marker at the first line":                                                                  {tr: preKillTr(ns, 0), only: true},
		"the old value read 1 ns after the first line (after W's completion: the get must see it), the listen marker 1 ms after the first line":                                                          {tr: preKillTr(ns, ms), only: true},
	})
}

// listenTr: c8-1 acked; n0.0's power loss; n0.1 spawned; c9-1 invoked off
// from n0.1's listen marker, read by g, lost at n0.1's power loss. The
// marker by mode: "host", the host's listen line (the guest's SERVER up 1 ms
// after the put); "guest", the guest's SERVER up alone (traces from before
// the host wrote its line); "none", neither (a guest line that reads like
// the host's, and another SERVER line): n0.1 served nothing.
func listenTr(off time.Duration, mode string) []byte {
	ms := time.Millisecond
	r := newRV().ack("c8-1", "k9", false).kill()
	r.inc, r.restarted = 1, true
	r.raw("n0.1", "spawn")
	marker := func() {
		switch mode {
		case "host":
			r.raw("n0.1", "listen n0:8080 fd=20")
		case "guest":
			r.raw("n0.1", "| SERVER up nosync false")
		default:
			r.raw("n0.1", "| listen n0:8080 fd=20").after(0).raw("n0.1", "| SERVER upnosync false")
		}
	}
	if off < 0 {
		r.after(ms).put("c9-1", "k9", false)
		r.after(-off)
		marker()
	} else {
		r.after(ms)
		marker()
		r.after(off).put("c9-1", "k9", false)
	}
	if mode == "host" {
		r.raw("n0.1", "| SERVER up nosync false")
	}
	return r.read("g", "k9", "c9-1").kill().done()
}

// refusedTr is the 844682 attribution shape: d5 (a delete of k5) refused
// between n0.1's spawn and its listen line (kv.info at once); h5 reads k5
// absent; x5 pending and in the dump, read by gx (got); c9-1 pending, read by
// g9, lost at n0.1's power loss. Charged to that power loss, d5 pulled k5
// into the pre-kill re-check, which leaves the straddling x5 out. With
// acked, a5 is acked on k5 after gx and lost.
func refusedTr(got string, acked bool) []byte {
	r := newRV().ack("c8-1", "k9", false).kill()
	r.inc, r.restarted = 1, true
	r.raw("n0.1", "spawn")
	r.put("d5", "k5", true).after(0).end("d5", "info")
	r.say("n0.1", "SERVER up nosync false")
	r.read("h5", "k5", "").put("x5", "k5", false).read("gx", "k5", got)
	if acked {
		r.ack("a5", "k5", false)
		r.ackIDs = slices.DeleteFunc(r.ackIDs, func(id string) bool { return id == "a5" })
	}
	r.put("c9-1", "k9", false).read("g9", "k9", "c9-1").kill()
	r.survive("x5")
	return r.done()
}

// Defect 2: an incarnation serves from its listen line (both ends of the
// bound, for each marker, and one with neither serves nothing); a write refused
// before it is no power loss's, so it pulls no key into the pre-kill
// re-check; an acked write the dump lost, or a value no put wrote, is still
// not excused.
func TestReadBeforeSyncServeWindow(t *testing.T) {
	ns := time.Nanosecond
	ex := "1 pending put(s) and the 1 get(s)"
	runRV(t, map[string]rvRow{
		"host: a lost write 1 ns before the listen marker":   {tr: listenTr(-ns, "host"), only: true},
		"host: a lost write at the listen marker's instant":  {tr: listenTr(0, "host"), excused: true, counts: ex},
		"host: a lost write 1 ns after the listen marker":    {tr: listenTr(ns, "host"), excused: true, counts: ex},
		"guest: a lost write 1 ns before the listen marker":  {tr: listenTr(-ns, "guest"), only: true},
		"guest: a lost write at the listen marker's instant": {tr: listenTr(0, "guest"), excused: true, counts: ex},
		"guest: a lost write 1 ns after the listen marker":   {tr: listenTr(ns, "guest"), excused: true, counts: ex},
		"no listen marker: the incarnation served nothing":   {tr: listenTr(ns, "none")},
		"a delete refused before the listen line":            {tr: refusedTr("x5", false), excused: true, counts: ex},
		"negative: a refused delete, an acked write lost":    {tr: refusedTr("x5", true)},
		"negative: a refused delete, a value no put wrote":   {tr: refusedTr("zz", false)},
	})
}
