package main

// Native unit tests of the consume phase's decision (the guest is package main
// and also builds natively: mangosim.Event only writes a line).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nsqio/go-nsq"
	"github.com/nsqio/nsq/nsqd"
)

func parseStats(t *testing.T, body string) *stats {
	t.Helper()
	var s stats
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

// The /stats request asks nsqd to leave out the runtime memory stats and the
// client lists. The guest decodes neither, so the body carries only what it
// reads; the request stops carrying the heap numbers that moved with the
// guest module's heap layout. The pin still moves with the binary's layout
// (the guest's goroutine scheduling order changes with it), so this is
// request hygiene, not a layout fix. The client's dialer sends the guest's
// fixed server address to an httptest server, which records the query
// getStats actually sent.
func TestGetStatsAsksForNoMemoryOrClients(t *testing.T) {
	queries := make(chan url.Values, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.Query()
		io.WriteString(w, `{"start_time":1,"topics":[]}`)
	}))
	defer srv.Close()
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}}
	if _, err := getStats(hc); err != nil {
		t.Fatalf("getStats: %v", err)
	}
	q := <-queries
	for _, c := range []struct{ name, want string }{
		{"format", "json"},
		{"topic", topicName},
		{"include_mem", "false"},
		{"include_clients", "false"},
	} {
		if got := q.Get(c.name); got != c.want {
			t.Errorf("%s = %q, want %q (query %q)", c.name, got, c.want, q.Encode())
		}
	}
}

// empty is true only when the topic and our channel are listed and hold
// nothing. A topic or channel missing from the stats is the subscription not
// up yet after a restart (b7f26c32), never "empty".
func TestStatsEmpty(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"topic and channel drained", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"ch"}]}]}`, true},
		{"no topic (nsqd restarted, not subscribed)", `{"topics":[]}`, false},
		{"topic without channels (channel not created yet)", `{"topics":[{"topic_name":"t","depth":0,"channels":[]}]}`, false},
		{"only another channel", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"other"}]}]}`, false},
		{"only another topic has our channel", `{"topics":[{"topic_name":"u","depth":0,"channels":[{"channel_name":"ch"}]}]}`, false},
		{"topic depth left", `{"topics":[{"topic_name":"t","depth":2,"channels":[{"channel_name":"ch"}]}]}`, false},
		{"channel depth left", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"ch","depth":1}]}]}`, false},
		{"message in flight", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"ch","in_flight_count":1}]}]}`, false},
		{"message deferred", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"ch","deferred_count":1}]}]}`, false},
		// Every topic and channel is looked at, not the first or last only.
		{"our topic after another topic", `{"topics":[{"topic_name":"u","depth":5,"channels":[]},{"topic_name":"t","depth":0,"channels":[{"channel_name":"ch"}]}]}`, true},
		{"our topic before another topic", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"ch"}]},{"topic_name":"u","depth":5,"channels":[]}]}`, true},
		{"our channel after another channel", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"other"},{"channel_name":"ch"}]}]}`, true},
		{"our channel before another channel", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"ch"},{"channel_name":"other"}]}]}`, true},
		{"another channel after ours holds messages", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"ch"},{"channel_name":"other","depth":1}]}]}`, false},
		{"another channel before ours holds messages", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"other","in_flight_count":1},{"channel_name":"ch"}]}]}`, false},
	}
	for _, c := range cases {
		if got := parseStats(t, c.body).empty(); got != c.want {
			t.Errorf("%s: empty() = %v, want %v", c.name, got, c.want)
		}
	}
}

// The consume decides when nothing is missing, or after emptyPollsToDecide
// (3) empty polls in a row; a non-empty poll or a reset starts the count over.
func TestDrainDecision(t *testing.T) {
	type step struct {
		empty   bool
		missing int
		reset   bool // d.reset() before this poll
		decided bool
	}
	cases := []struct {
		name  string
		steps []step
	}{
		{"nothing missing decides at once", []step{{false, 0, false, true}}},
		{"one or two empty polls are not a loss", []step{{true, 1, false, false}, {true, 1, false, false}, {true, 1, false, true}}},
		{"a non-empty poll restarts the count", []step{{true, 1, false, false}, {true, 1, false, false}, {false, 1, false, false}, {true, 1, false, false}, {true, 1, false, false}, {true, 1, false, true}}},
		{"a reset restarts the count", []step{{true, 1, false, false}, {true, 1, false, false}, {true, 1, true, false}, {true, 1, false, false}, {true, 1, false, true}}},
	}
	for _, c := range cases {
		var d drain
		for i, s := range c.steps {
			if s.reset {
				d.reset()
			}
			if got := d.poll(s.empty, s.missing); got != s.decided {
				t.Errorf("%s: poll %d decided = %v, want %v", c.name, i, got, s.decided)
				break
			}
		}
	}
}

// step is the consume loop's per-iteration decision: nothing missing decides
// without a poll; a loss needs a connected, successful, empty poll three times
// in a row; a stuck backlog needs the same polls' backlog to hold non-zero and
// unmoving for stuckWindow; a failed stats call, a restart or a poll that is
// not connected starts every count over.
func TestDrainStep(t *testing.T) {
	type step struct {
		statsErr, restarted, connected, empty bool   // the poll's inputs: the stats call failed, nsqd restarted since the last poll, the consumer is connected, the stats read the topic and channel empty
		backlog                               int64  // the poll's backlog (stats.backlog)
		missing, got                          int    // acked messages not yet received, messages received so far
		want                                  string // the decision step must return
	}
	ok := step{connected: true, empty: true, missing: 1} // a connected empty poll
	with := func(s step, f func(*step)) step { f(&s); return s }
	off := func(s *step) { s.connected = false }
	decided := func(s *step) { s.want = "drained" }
	cases := []struct {
		name  string
		steps []step
	}{
		{"nothing missing decides although not connected", []step{{missing: 0, want: "drained"}}},
		{"nothing missing decides although the stats call failed", []step{{statsErr: true, missing: 0, want: "drained"}}},
		{"empty polls while not connected never decide", []step{with(ok, off), with(ok, off), with(ok, off), with(ok, off)}},
		{"three connected empty polls decide", []step{ok, ok, with(ok, decided)}},
		{"a poll that is not connected restarts the empty count", []step{ok, ok, with(ok, off), ok, ok, with(ok, decided)}},
		{"a failed stats call restarts the count", []step{ok, ok, {statsErr: true, connected: true, empty: true, missing: 1}, ok, ok, with(ok, decided)}},
		{"an nsqd restart restarts the count", []step{ok, ok, {restarted: true, empty: true, missing: 1}, ok, ok, with(ok, decided)}},
	}
	t0 := time.Now()
	for _, c := range cases {
		var d drain
		for i, s := range c.steps {
			if got := d.step(s.statsErr, s.restarted, s.connected, t0.Add(time.Duration(i)*time.Second), 0, s.empty, s.backlog, s.missing, s.got); got != s.want {
				t.Errorf("%s: step %d decided %q, want %q", c.name, i, got, s.want)
				break
			}
		}
	}
}

// The stuck decision at its boundaries, in virtual time (the consume polls
// every 200 ms): the same non-zero backlog, nothing new received and no
// connection change decides stuck once stuckWindow (2.2 s = 2 × (1 s
// MsgTimeout + 100 ms nsqd queue scan), longer than any live server's requeue
// path) has passed; a hold shorter than that — the transient hold of a
// message still on its requeue path — must not decide stuck, and neither must
// a backlog that moves, a message received, a zero backlog (that is the loss
// decision's ground), a disconnect, a reconnect, a failed stats poll or an
// nsqd restart. A backlog of exactly 1 (one message in flight, the shape that
// fooled the poll-count watch) decides stuck like any other non-zero backlog.
func TestDrainStuck(t *testing.T) {
	const pollEvery = 200 * time.Millisecond
	t0 := time.Unix(12, 0) // any base; only differences matter
	type step struct {
		statsErr, restarted, connected, empty bool          // the poll's inputs: the stats call failed, nsqd restarted since the last poll, the consumer is connected, the stats read the topic and channel empty
		at                                    time.Duration // the poll's virtual time, from t0
		gen                                   int           // the connection generation consume carries (connGen)
		backlog                               int64         // the poll's backlog (stats.backlog)
		missing, got                          int           // acked messages not yet received, messages received so far
		want                                  string        // the decision step must return
	}
	// A connected poll at t0+at, generation gen, reading the given backlog
	// with one message missing; empty() is false for every non-zero backlog,
	// so a poll with backlog > 0 never feeds the loss decision.
	poll := func(at time.Duration, gen int, backlog int64, got int) step {
		return step{connected: true, at: at, gen: gen, missing: 1, backlog: backlog, got: got}
	}
	// The same, with the topic and channel empty (backlog zero).
	emptyPoll := func(at time.Duration, gen int, got int) step {
		return step{connected: true, at: at, gen: gen, empty: true, missing: 1, backlog: 0, got: got}
	}
	// n connected polls every pollEvery from t0+at, all reading the same
	// backlog; markStuck expects the last to decide stuck.
	hold := func(at time.Duration, n, gen int, backlog int64, got int) []step {
		var out []step
		for i := 0; i < n; i++ {
			out = append(out, poll(at+time.Duration(i)*pollEvery, gen, backlog, got))
		}
		return out
	}
	markStuck := func(ss []step) []step {
		ss[len(ss)-1].want = "stuck"
		return ss
	}
	// stuckWindow is 11 polls; a hold of 12 decides on its last poll.
	withSteps := func(parts ...[]step) []step {
		var out []step
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	cases := []struct {
		name  string // the case's label, printed on the first step that decides wrong
		steps []step // the polls fed to one fresh drain, in virtual-time order, each with the decision it must return
	}{
		{"a backlog held for stuckWindow decides stuck", markStuck(hold(0, 12, 0, 50, 516))},
		{"a backlog held for stuckWindow less one poll does not", hold(0, 11, 0, 50, 516)},
		// The review's transient hold (backlogs 1,1,1,0,0,0 with missing=1):
		// the message was on its requeue path, the backlog drains, and the
		// loss decision — not stuck — names it.
		{"a transient hold then empty polls decides drained, never stuck", withSteps(hold(0, 3, 0, 1, 516), []step{emptyPoll(3*pollEvery, 0, 516), emptyPoll(4*pollEvery, 0, 516), {connected: true, at: 5 * pollEvery, gen: 0, empty: true, missing: 1, backlog: 0, got: 516, want: "drained"}})},
		{"a backlog of exactly 1 decides stuck", markStuck(hold(0, 12, 0, 1, 516))},
		{"a backlog that moves re-arms the watch", withSteps(hold(0, 6, 0, 50, 516), markStuck(hold(6*pollEvery, 12, 0, 40, 516)))},
		{"a message received re-arms the watch", withSteps(hold(0, 6, 0, 50, 516), markStuck(hold(6*pollEvery, 12, 0, 50, 517)))},
		// The zero polls turn the watch off: the backlog is back to 50 at
		// 2.6 s, but the watch arms afresh there and decides at 4.8 s, not at
		// 2.2 s (which a watch that never turned off would).
		{"a zero backlog turns the watch off", withSteps(hold(0, 11, 0, 50, 516), []step{emptyPoll(11*pollEvery, 0, 516), emptyPoll(12*pollEvery, 0, 516)}, markStuck(hold(13*pollEvery, 12, 0, 50, 516)))},
		// A stats body without the topic reads a zero backlog and is not
		// empty (empty() needs the topic and channel listed), so neither
		// decision may fire however long it lasts.
		{"a stats body without the topic decides nothing", hold(0, 13, 0, 0, 516)},
		{"a poll that is not connected turns the watch off", withSteps(hold(0, 11, 0, 50, 516), []step{{at: 11 * pollEvery, gen: 0, missing: 1, backlog: 50, got: 516}}, markStuck(hold(12*pollEvery, 12, 0, 50, 516)))},
		// The disconnect and reconnect land inside one tick: only the
		// generation change (2.2 s) marks it. The re-armed watch decides at
		// 4.4 s; a watch that ignored the generation would decide at 2.2 s.
		{"a reconnect inside one tick re-arms the watch", withSteps(hold(0, 11, 0, 50, 516), markStuck(hold(11*pollEvery, 12, 1, 50, 516)))},
		{"a failed stats poll re-arms the watch", withSteps(hold(0, 11, 0, 50, 516), []step{{statsErr: true, at: 11 * pollEvery, gen: 0, missing: 1, backlog: 50, got: 516}}, markStuck(hold(12*pollEvery, 12, 0, 50, 516)))},
		// The restart poll itself re-arms the watch (as it restarts the
		// empty-poll count, TestDrainStep), so the decision comes one window
		// after the restart poll, at 2.2 s + stuckWindow = 4.4 s. The row is
		// restart-only — the same generation and connection still up — so it
		// pins step's own restarted reset; on the real path consume always
		// pairs a detected restart with connected=false (the next iteration
		// redials and bumps the generation), so the reset there fires twice.
		{"an nsqd restart re-arms the watch", withSteps(hold(0, 11, 0, 50, 516), []step{{restarted: true, connected: true, at: 11 * pollEvery, gen: 0, missing: 1, backlog: 50, got: 516}}, markStuck(hold(12*pollEvery, 11, 0, 50, 516)))},
		// The same restart as consume reports it: not connected, the
		// connection generation unchanged until the next iteration's redial.
		{"an nsqd restart as consume reports it re-arms the watch", withSteps(hold(0, 11, 0, 50, 516), []step{{restarted: true, connected: false, at: 11 * pollEvery, gen: 0, missing: 1, backlog: 50, got: 516}}, markStuck(hold(12*pollEvery, 12, 0, 50, 516)))},
		{"nothing missing drains although the backlog is held", []step{{connected: true, at: 0, gen: 0, backlog: 50, missing: 0, got: 517, want: "drained"}}},
		// The last message of a held backlog arrives: drained decides before
		// the stuck watch could, never after it.
		{"the last message arriving decides drained, not stuck", withSteps(hold(0, 11, 0, 50, 516), []step{{connected: true, at: 11 * pollEvery, gen: 0, backlog: 50, missing: 0, got: 517, want: "drained"}})},
	}
	for _, c := range cases {
		var d drain
		for i, s := range c.steps {
			if got := d.step(s.statsErr, s.restarted, s.connected, t0.Add(s.at), s.gen, s.empty, s.backlog, s.missing, s.got); got != s.want {
				t.Errorf("%s: step %d decided %q, want %q", c.name, i, got, s.want)
				break
			}
		}
	}
}

// connGen is consume's per-iteration connection bookkeeping: an observed zero
// connection count is a disconnect, a successful redial a (re)connect, and
// each bumps the generation — so a disconnect and a redial that land inside
// one iteration leave connected true with gen two higher, the only mark of a
// reconnect inside one tick (the stuck watch re-arms on it, pollStuck).
func TestConnGen(t *testing.T) {
	cases := []struct {
		name         string // the iteration's shape
		connected    bool   // connected entering the iteration
		gen          int    // the generation entering it
		conns        int    // the live connection count the iteration observed
		redial       bool   // the iteration's own ConnectToNSQd succeeded
		wantConnect  bool   // connected leaving the iteration
		wantGen      int    // the generation leaving it
		wantGenMoved bool   // whether the generation changed at all
	}{
		{"first connect succeeds", false, 0, 0, true, true, 1, true},
		{"first connect fails", false, 0, 0, false, false, 0, false},
		{"a steady connection changes nothing", true, 3, 1, false, true, 3, false},
		{"a disconnect observed", true, 3, 0, false, false, 4, true},
		{"a disconnect and a redial inside one tick", true, 3, 0, true, true, 5, true},
		{"still disconnected, the redial fails", false, 4, 0, false, false, 4, false},
		{"still disconnected, the redial succeeds", false, 4, 0, true, true, 5, true},
		// consume clears connected itself when it detects a restart, while the
		// connection count may still show the dead connection; the next
		// iteration's own redial then bumps the generation.
		{"a restart cleared connected over a stale count", false, 5, 1, true, true, 6, true},
		{"a restart cleared connected, redial not yet run", false, 5, 1, false, false, 5, false},
	}
	for _, c := range cases {
		gotConn, gotGen := connGen(c.connected, c.gen, c.conns, c.redial)
		if gotConn != c.wantConnect || gotGen != c.wantGen {
			t.Errorf("%s: connGen = (%v, %d), want (%v, %d)", c.name, gotConn, gotGen, c.wantConnect, c.wantGen)
		}
		if moved := gotGen != c.gen; moved != c.wantGenMoved {
			t.Errorf("%s: generation moved = %v, want %v", c.name, moved, c.wantGenMoved)
		}
	}
}

// fakeConsumer is TestConnStep's stand-in for the far side of the consumer
// seam (go-nsq's *nsq.Consumer): Stats answers the per-iteration read with
// conns and the live-connection check's read, the one after a redial attempt,
// with after, and ConnectToNSQD returns the row's error and counts the
// attempts. Each row drives one iteration on a fresh fake, so connects > 0
// marks exactly the follow-up read.
type fakeConsumer struct {
	conns      int   // the Connections count the iteration's Stats read reports
	after      int   // the Connections count the read after a redial attempt reports (the live-connection check)
	connectErr error // what ConnectToNSQD returns; nil is a successful redial
	connects   int   // ConnectToNSQD calls so far, the redials the decision attempted
	reads      int   // Stats calls so far
}

// Stats answers the per-iteration read before any redial and the
// live-connection check's read after one (connStep reads at most one of each
// per iteration).
func (f *fakeConsumer) Stats() *nsq.ConsumerStats {
	n := f.conns
	if f.connects > 0 {
		n = f.after
	}
	f.reads++
	return &nsq.ConsumerStats{Connections: n}
}

// ConnectToNSQD records the redial attempt and answers with the row's error.
func (f *fakeConsumer) ConnectToNSQD(string) error {
	f.connects++
	return f.connectErr
}

// TestConnStep drives connStep, consume's per-iteration redial decision
// through the consumer seam: read the live count, redial when the loop is not
// connected or the count read zero, and let connGen keep connected and the
// generation in step.
// The rows cover what connStep reads: the current count (0, 1 or 2) and
// connected or not, never a previous count, which connStep does not keep.
// A zero count or a cleared connected flag redials, each with a redial that
// succeeds, one that fails leaving nothing live, and one that errors but
// leaves a live connection. Connected over a live count (one or two), no
// row redials, whatever ConnectToNSQD would answer: that outcome is never
// read.
func TestConnStep(t *testing.T) {
	errDial := errors.New("dial failed")
	cases := []struct {
		name         string // the iteration's shape: connected or not, the count the iteration reads, and the redial's outcome
		connected    bool   // connected entering the iteration (false before the loop's first connect and after a detected nsqd restart)
		gen          int    // the connection generation entering the iteration (connGen)
		conns        int    // the live connection count the iteration's Stats read reports
		after        int    // the count the read after a redial attempt reports; read only when the attempt returned an error
		err          error  // what ConnectToNSQD returns when the iteration redials; nil is a successful redial
		wantConnects int    // how many ConnectToNSQD calls the iteration must make: redial itself, or leave the consumer alone
		wantConnect  bool   // connected leaving the iteration
		wantGen      int    // the generation leaving the iteration
	}{
		{"not yet connected, the count reads zero: the first connect succeeds", false, 0, 0, 1, nil, 1, true, 1},
		{"not yet connected, the count reads zero: the first connect fails, nothing live left", false, 0, 0, 0, errDial, 1, false, 0},
		{"not yet connected, the count reads zero: the connect errors but leaves a live connection", false, 0, 0, 1, errDial, 1, true, 1},
		{"not yet connected, the count reads zero: the connect succeeds though the follow-up count reads zero", false, 0, 0, 0, nil, 1, true, 1},
		{"connected over a live count of one: no redial though it would succeed", true, 3, 1, 0, nil, 0, true, 3},
		{"connected over a live count of one: no redial though it would fail", true, 3, 1, 0, errDial, 0, true, 3},
		{"connected over a live count of two at generation 4: no redial though it would fail", true, 4, 2, 0, errDial, 0, true, 4},
		{"connected over a live count of two: no redial though it would succeed", true, 3, 2, 0, nil, 0, true, 3},
		{"connected over a live count of two: no redial though it would fail", true, 3, 2, 0, errDial, 0, true, 3},
		{"connected but the count reads zero: the loop redials itself and succeeds", true, 3, 0, 1, nil, 1, true, 5},
		{"connected but the count reads zero: the loop redials itself and the redial fails", true, 3, 0, 0, errDial, 1, false, 4},
		{"connected but the count reads zero: the redial errors but leaves a live connection", true, 3, 0, 1, errDial, 1, true, 5},
		{"disconnected, the count reads zero: the redial succeeds", false, 4, 0, 1, nil, 1, true, 5},
		{"disconnected, the count reads zero: the redial fails", false, 4, 0, 0, errDial, 1, false, 4},
		{"a restart cleared connected over a live count: the loop redials anyway", false, 5, 1, 1, nil, 1, true, 6},
		{"a restart cleared connected over a live count: the redial fails", false, 5, 1, 0, errDial, 1, false, 5},
		{"a restart cleared connected while go-nsq reconnected by itself", false, 5, 2, 2, errDial, 1, true, 6},
	}
	for _, c := range cases {
		f := &fakeConsumer{conns: c.conns, after: c.after, connectErr: c.err}
		gotConn, gotGen := connStep(f, "nsqd.test:4150", c.connected, c.gen)
		if gotConn != c.wantConnect || gotGen != c.wantGen {
			t.Errorf("%s: connStep = (%v, %d), want (%v, %d)", c.name, gotConn, gotGen, c.wantConnect, c.wantGen)
		}
		// The seam must redial exactly when the decision says (never on a
		// live, connected count), and read Stats once per iteration plus once
		// for the live-connection check — and only when the redial errored:
		// a nil error short-circuits that read.
		wantReads := 1
		if c.wantConnects > 0 && c.err != nil {
			wantReads = 2
		}
		if f.connects != c.wantConnects || f.reads != wantReads {
			t.Errorf("%s: %d connect(s), %d stats read(s); want %d, %d", c.name, f.connects, f.reads, c.wantConnects, wantReads)
		}
	}
}

// The stuck watch as a state machine over generated event sequences. For
// every (state, event) cell — OFF and ARMED (fresh, ripe: held nearly
// stuckWindow, and re-armed after a change) × the same, changed or zero
// backlog, a message received, a disconnect, a reconnect inside one tick (one
// consume iteration through connGen, the generation bumped by the bookkeeping
// itself), an nsqd restart and the deadline's tick — a sequence is generated
// that reaches the state and then applies the event, and the decision at
// every step must equal the independent model's, as must the watch's own
// state (off, or armed at the run's first poll with its backlog). The model
// keeps the run of polls and decides from it: stuck iff every poll since the
// last break (a zero backlog, a reset, or any change of backlog, received
// count or generation) read the same non-zero backlog and counts, and
// stuckWindow passed since the run's first poll.
func TestDrainStuckStateMachine(t *testing.T) {
	const pollEvery = 200 * time.Millisecond
	t0 := time.Unix(12, 0)

	// The event kinds, one per cell.
	const (
		evSame = iota
		evMove
		evZero
		evGot
		evDisc
		evReconn
		evRestart
		evDeadline
	)
	evNames := []string{
		"the same backlog", "a changed backlog", "a zero backlog", "a message received",
		"a disconnect", "a reconnect inside one tick", "an nsqd restart", "the deadline's tick",
	}

	// runPoll is one poll of the model's history.
	type runPoll struct {
		backlog int64     // the poll's backlog
		got     int       // messages received so far
		gen     int       // the connection generation
		at      time.Time // the poll's virtual time
	}
	// watchModel is the model's stuck watch, a run of polls.
	type watchModel struct {
		run []runPoll // the unbroken run of same-valued polls, first element the arm
	}
	// poll records one connected poll and decides: false when the run breaks
	// or is too young, true once stuckWindow passed over an unbroken run.
	pollW := func(w *watchModel, backlog int64, got, gen int, at time.Time) bool {
		if backlog <= 0 {
			w.run = w.run[:0]
			return false
		}
		h := len(w.run) > 0 && w.run[len(w.run)-1].backlog == backlog && w.run[len(w.run)-1].got == got && w.run[len(w.run)-1].gen == gen
		if !h {
			w.run = append(w.run[:0], runPoll{backlog, got, gen, at})
			return false
		}
		w.run = append(w.run, runPoll{backlog, got, gen, at})
		return at.Sub(w.run[0].at) >= stuckWindow
	}

	// stepModel is the model of the whole step decision: the watch beside the
	// empty-poll loss count.
	type stepModel struct {
		watch   watchModel // the stuck watch
		empties int        // connected polls in a row that read the queues empty
	}
	stepM := func(m *stepModel, statsErr, restarted, connected, empty bool, backlog int64, missing, got, gen int, at time.Time) string {
		if statsErr || restarted || !connected {
			m.watch.run = m.watch.run[:0]
			m.empties = 0
		}
		if missing == 0 {
			return "drained"
		}
		if statsErr || !connected {
			return ""
		}
		if empty {
			m.empties++
		} else {
			m.empties = 0
		}
		if m.empties >= emptyPollsToDecide {
			return "drained"
		}
		if pollW(&m.watch, backlog, got, gen, at) {
			return "stuck"
		}
		return ""
	}

	// driver holds the code under test beside the running inputs consume
	// feeds it: the connection state and generation (connGen's), the received
	// count, the backlog and the clock.
	type driver struct {
		d         drain     // the code under test
		m         stepModel // the independent model
		connected bool      // the connection state (connGen's)
		gen       int       // the connection generation (connGen's)
		got       int       // messages received so far
		backlog   int64     // the last poll's backlog
		now       time.Time // the virtual clock
		log       []string  // the events applied so far, for the failure message
	}
	newDriver := func() *driver { return &driver{connected: true, backlog: 50, now: t0} }

	// onePoll feeds one poll to the code and the model and asserts both the
	// decision and the watch's own state agree.
	onePoll := func(t *testing.T, dr *driver, statsErr, restarted, connected, empty bool, backlog int64, dt time.Duration) string {
		dr.now = dr.now.Add(dt)
		dr.backlog = backlog
		code := dr.d.step(statsErr, restarted, connected, dr.now, dr.gen, empty, backlog, 1, dr.got)
		model := stepM(&dr.m, statsErr, restarted, connected, empty, backlog, 1, dr.got, dr.gen, dr.now)
		if code != model {
			t.Errorf("sequence %v: step = %q, model = %q", dr.log, code, model)
		}
		armed := !dr.d.stuckSince.IsZero()
		if armed != (len(dr.m.watch.run) > 0) {
			t.Errorf("sequence %v: watch armed = %v, model run = %d polls", dr.log, armed, len(dr.m.watch.run))
		}
		if armed {
			if dr.d.stuckSince != dr.m.watch.run[0].at || dr.d.backlog != dr.m.watch.run[0].backlog {
				t.Errorf("sequence %v: watch armed at %s backlog %d, model at %s backlog %d", dr.log, dr.d.stuckSince, dr.d.backlog, dr.m.watch.run[0].at, dr.m.watch.run[0].backlog)
			}
		}
		return code
	}

	// apply drives one event through the real inputs consume would produce.
	apply := func(t *testing.T, dr *driver, ev int) string {
		name := evNames[ev]
		dr.log = append(dr.log, name)
		switch ev {
		case evSame, evDeadline:
			dt := pollEvery
			if ev == evDeadline {
				dt = stuckWindow
			}
			return onePoll(t, dr, false, false, dr.connected, dr.backlog == 0, dr.backlog, dt)
		case evMove:
			backlog := int64(21)
			if dr.backlog != 50 {
				backlog = 50
			}
			return onePoll(t, dr, false, false, true, false, backlog, pollEvery)
		case evZero:
			return onePoll(t, dr, false, false, true, true, 0, pollEvery)
		case evGot:
			dr.got++
			return onePoll(t, dr, false, false, true, false, dr.backlog, pollEvery)
		case evDisc:
			// the iteration observes no live connection and its own redial
			// fails, exactly as connGen computes it
			dr.connected, dr.gen = connGen(dr.connected, dr.gen, 0, false)
			return onePoll(t, dr, false, false, dr.connected, dr.backlog == 0, dr.backlog, pollEvery)
		case evReconn:
			// one consume iteration: the connection drops and the iteration's
			// own redial succeeds inside the same tick, so the generation is
			// bumped by the bookkeeping itself
			dr.connected, dr.gen = connGen(dr.connected, dr.gen, 0, true)
			return onePoll(t, dr, false, false, dr.connected, false, dr.backlog, pollEvery)
		case evRestart:
			// as consume reports a restart: the count differs, the consumer
			// marked not connected; the generation moves on the next
			// iteration's redial, not here
			dr.connected = false
			return onePoll(t, dr, false, true, false, dr.backlog == 0, dr.backlog, pollEvery)
		}
		t.Fatalf("unknown event %d", ev)
		return ""
	}

	// run walks a sequence: the reacher events, the cell's event, then same
	// polls until a decision (the consume returns at the first decision, so
	// the sequence ends there) or the tail runs out.
	run := func(t *testing.T, reach []int, ev int) {
		dr := newDriver()
		for _, r := range reach {
			if got := apply(t, dr, r); got != "" {
				t.Fatalf("the reacher %v decided %q; the state is not reachable", dr.log, got)
			}
		}
		if got := apply(t, dr, ev); got != "" {
			return // the event itself decided
		}
		for i := 0; i < 14; i++ {
			if got := apply(t, dr, evSame); got != "" {
				return
			}
		}
	}

	// The states the watch can be in when an event lands, and the events that
	// reach each one (none of which may decide on the way).
	reachers := []struct {
		state string // the state's name, for the subtest
		reach []int  // the events that reach it
	}{
		{"OFF (never armed)", nil},
		{"OFF (a zero backlog)", []int{evSame, evZero}},
		{"OFF (a disconnect)", []int{evSame, evDisc}},
		{"OFF (an nsqd restart)", []int{evSame, evRestart}},
		{"ARMED (fresh)", []int{evSame}},
		{"ARMED (ripe, 2.0 s)", []int{evSame, evSame, evSame, evSame, evSame, evSame, evSame, evSame, evSame, evSame, evSame}},
		{"ARMED (re-armed)", []int{evSame, evSame, evSame, evMove}},
	}
	for _, st := range reachers {
		for ev := range evNames {
			t.Run(st.state+" × "+evNames[ev], func(t *testing.T) {
				run(t, st.reach, ev)
			})
		}
	}

	// A deterministic walk over interleavings the cells miss: every sequence
	// of events the seeded source produces must keep code and model equal.
	rnd := rand.New(rand.NewSource(20261109))
	for seq := 0; seq < 200; seq++ {
		dr := newDriver()
		for i := 0; i < 60; i++ {
			if got := apply(t, dr, rnd.Intn(len(evNames))); got != "" {
				break
			}
		}
	}
}

// pollStuck arms the watch at the first non-zero poll: the backlog it then
// reports stuck (d.backlog) is the value every poll read, and a watch that
// re-arms after a change reports the new value.
func TestDrainStuckDepth(t *testing.T) {
	const pollEvery = 200 * time.Millisecond
	t0 := time.Now()
	var d drain
	for i, s := range []struct {
		backlog int64 // the poll's backlog (stats.backlog)
		got     int   // messages received so far
		stuck   bool  // the decision pollStuck must return
	}{
		{50, 100, false},
		{50, 100, false},
	} {
		if got := d.pollStuck(s.backlog, s.got, t0.Add(time.Duration(i)*pollEvery), 0); got != s.stuck {
			t.Fatalf("pollStuck(%d, %d) = %v, want %v", s.backlog, s.got, got, s.stuck)
		}
	}
	if !d.pollStuck(50, 100, t0.Add(stuckWindow), 0) {
		t.Fatal("pollStuck(50, 100, +stuckWindow) = false, want true")
	}
	if d.backlog != 50 {
		t.Errorf("stuck backlog = %d, want 50", d.backlog)
	}
	// The backlog moved at stuckWindow+pollEvery: the watch re-arms there and
	// reports the new value once it decides again.
	d.pollStuck(40, 100, t0.Add(stuckWindow+pollEvery), 0)
	for i, s := range []struct {
		backlog int64 // the poll's backlog (stats.backlog)
		got     int   // messages received so far
		stuck   bool  // the decision pollStuck must return
	}{
		{40, 100, false},
		{40, 100, false},
	} {
		if got := d.pollStuck(s.backlog, s.got, t0.Add(stuckWindow+pollEvery+time.Duration(i)*pollEvery), 0); got != s.stuck {
			t.Fatalf("pollStuck(%d, %d) = %v, want %v", s.backlog, s.got, got, s.stuck)
		}
	}
	if !d.pollStuck(40, 100, t0.Add(2*(stuckWindow+pollEvery)), 0) {
		t.Fatal("pollStuck(40, 100) after the re-arm window = false, want true")
	}
	if d.backlog != 40 {
		t.Errorf("stuck backlog after the change = %d, want 40", d.backlog)
	}
}

// backlog is everything the stats report as not yet delivered: the topic's
// depth plus every channel's depth, in-flight and deferred counts; without
// the topic it reads zero.
func TestStatsBacklog(t *testing.T) {
	cases := []struct {
		name string // the stats shape the row names
		body string // the /stats body
		want int64  // the backlog the body must read
	}{
		{"nothing left", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"ch"}]}]}`, 0},
		{"no topic", `{"topics":[]}`, 0},
		{"topic depth", `{"topics":[{"topic_name":"t","depth":3,"channels":[{"channel_name":"ch"}]}]}`, 3},
		{"channel depth", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"ch","depth":2}]}]}`, 2},
		{"message in flight (the shape a wedged channel shows: seed 1977, before the disk's early writeback, pinned its channel at exactly MaxInFlight)", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"ch","in_flight_count":50}]}]}`, 50},
		{"message deferred", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"ch","deferred_count":1}]}]}`, 1},
		{"every part adds up", `{"topics":[{"topic_name":"t","depth":1,"channels":[{"channel_name":"ch","depth":2,"in_flight_count":3,"deferred_count":4}]}]}`, 10},
		{"another topic is not ours", `{"topics":[{"topic_name":"u","depth":5,"channels":[]},{"topic_name":"t","depth":1,"channels":[]}]}`, 1},
		{"another topic after ours is not ours either", `{"topics":[{"topic_name":"t","depth":1,"channels":[]},{"topic_name":"u","depth":5,"channels":[]}]}`, 1},
		{"another channel of our topic counts", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"other","depth":7},{"channel_name":"ch"}]}]}`, 7},
		{"another channel after ours counts", `{"topics":[{"topic_name":"t","depth":0,"channels":[{"channel_name":"ch"},{"channel_name":"other","depth":7}]}]}`, 7},
	}
	for _, c := range cases {
		if got := parseStats(t, c.body).backlog(); got != c.want {
			t.Errorf("%s: backlog() = %d, want %d", c.name, got, c.want)
		}
	}
}

// nativeOpts is the guest server's options for a native nsqd in dir, on
// loopback ports the OS picks.
func nativeOpts(dir string) *nsqd.Options {
	o := nsqd.NewOptions()
	o.ID = 1
	o.DataPath = dir
	o.TCPAddress = "127.0.0.1:0"
	o.HTTPAddress = "127.0.0.1:0"
	o.HTTPSAddress = ""
	o.MemQueueSize = 0
	o.SyncEvery = 1
	o.Logger = log.New(io.Discard, "", 0)
	return o
}

// start is apps/nsqd's startup: a fresh nsqd writes nsqd.dat at once
// (PersistMetadata), and a restarted one has the topic and channel its last
// run persisted before any client publishes or subscribes (LoadMetadata, then
// PersistMetadata). On the guest before this change (nsqd.New only) both
// checks fail.
func TestStartLoadsAndPersistsMetadata(t *testing.T) {
	dir := t.TempDir()
	d, err := start(nativeOpts(dir))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "nsqd.dat")); err != nil {
		d.Exit()
		t.Fatalf("a fresh start wrote no nsqd.dat (PersistMetadata): %v", err)
	}
	d.GetTopic(topicName).GetChannel(chanName)
	d.Exit() // persists t and ch, as the running nsqd's notify does
	if d, err = start(nativeOpts(dir)); err != nil {
		t.Fatal(err)
	}
	defer d.Exit()
	tp, err := d.GetExistingTopic(topicName)
	if err != nil {
		t.Fatalf("restart without a client: topic %q missing (LoadMetadata): %v", topicName, err)
	}
	if _, err := tp.GetExistingChannel(chanName); err != nil {
		t.Fatalf("restart without a client: channel %q missing (LoadMetadata): %v", chanName, err)
	}
}

// A metadata file nsqd cannot parse is fatal, as in apps/nsqd ("failed to
// load metadata"), never a silent empty start.
func TestStartFailsOnBadMetadata(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nsqd.dat"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := start(nativeOpts(dir))
	if err == nil {
		d.Exit()
		t.Fatal("start accepted an unparsable nsqd.dat")
	}
	if !strings.Contains(err.Error(), "failed to load metadata") {
		t.Fatalf("start: %v, want a load-metadata error", err)
	}
}
