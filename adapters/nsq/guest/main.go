// Command nsq is the guest for github.com/nsqio/nsq (nsqd v1.3.0): one server
// (node 0) that is nsqd, listening on its own TCP port 4150 (and HTTP 4151), and
// one never-faulted client (node 1) that publishes messages with go-nsq and,
// at the end, consumes the topic and reports what it received as kit events.
// The flags are the ones the raftguest scenario passes every node (-id -n -read
// -role -getput -bug -client-stop -dump), so the unmodified `mangosim sweep` runs it
// with -servers 1.
//
// The oracle follows nsq's documented guarantee for --mem-queue-size=0 (see the
// README): every acknowledged PUB is on disk, so it survives a node failure.
// The server runs with MemQueueSize 0 and SyncEvery 1. The workload only
// publishes (no channel exists, so nsqd keeps the messages in the topic's
// diskqueue). At the dump the client creates the channel, consumes everything
// and emits one `effect` event per distinct message id it received; the kit's
// ack-has-effect rule then reads "acked, then never delivered after recovery".
// Duplicates are legal (at least once) and counted, never emitted twice.
//
// Seam: none. nsqd, go-diskqueue and go-nsq are not patched; the build goes
// through `mangosim build`, whose syscall overlay supplies the Flock that nsqd's
// data directory lock uses, and whose net overlay routes the stock net.Listen
// and net.Dial through simnet (node i is 10.0.0.(i+1)).
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/nsqio/go-nsq"
	"github.com/nsqio/nsq/nsqd"

	"go.escoza.com/mangosim/mangosim"

	"nsqadapter"
)

const (
	serverAddr = "10.0.0.1"
	tcpPort    = "4150"
	httpPort   = "4151"
	dataDir    = "/data"
	topicName  = "t"
	chanName   = "ch"
	scope      = "nsq"
	clients    = 3
	// dumpWindow bounds the dump phase: the client decides "drained", "stuck"
	// or "timeout" at most dumpWindow after the dump starts, so the outcome is
	// in the trace before the run's stop (targets/nsq's default -stop is
	// nsqadapter.StopFloor, the dump deadline plus a margin; a run that stops
	// earlier cuts the window and its seeds read undecided by construction).
	dumpWindow = nsqadapter.DumpWindow
)

func main() {
	id := flag.Int("id", 0, "node id (0 = server, 1 = client)")
	n := flag.Int("n", 1, "number of servers (must be 1)")
	role := flag.String("role", "server", "server or client")
	flag.String("read", "mix", "unused, passed by the scenario")
	flag.Bool("getput", false, "unused, passed by the scenario")
	bug := flag.String("bug", "", "planted bug: membuf (MemQueueSize 10000: acked PUBs sit in memory)")
	start := flag.Duration("client-start", 2*time.Second, "when the clients start")
	stop := flag.Duration("client-stop", 11*time.Second, "when the clients stop issuing")
	dump := flag.Duration("dump", nsqadapter.DumpAt, "when the client starts the consume phase")
	flag.Parse()
	if *n != 1 || (*role == "client") != (*id == *n) || (*bug != "" && *bug != "membuf") {
		// The sweep must be run with -servers 1; anything else is a usage error
		// that would make the run vacuous, so it is loud (guestFatalRules).
		fmt.Println("FATAL usage: want -servers 1, node 0 = server, node 1 = client, -bug membuf|empty:", os.Args[1:])
		os.Exit(2)
	}
	var err error
	if *role == "client" {
		err = runClient(*start, *stop, *dump)
	} else {
		err = runServer(*bug == "membuf")
	}
	if err != nil {
		fmt.Println("FATAL", err)
		os.Exit(1)
	}
}

// ---- server ----

func runServer(membuf bool) error {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}
	opts := nsqd.NewOptions()
	opts.ID = 1 // stable across restarts (v1.3.0's metadata file is nsqd.dat, whatever the id)
	opts.DataPath = dataDir
	opts.TCPAddress = "0.0.0.0:" + tcpPort
	opts.HTTPAddress = "0.0.0.0:" + httpPort
	opts.HTTPSAddress = ""
	opts.MemQueueSize = 0 // the documented way to ask for every message on disk
	opts.SyncEvery = 1    // diskqueue fsync per message
	if membuf {
		opts.MemQueueSize = 10000
	}
	opts.Logger = log.New(os.Stdout, "nsqd ", 0)
	d, err := start(opts)
	if err != nil {
		return err
	}
	if err := d.Main(); err != nil {
		return fmt.Errorf("nsqd.Main: %w", err)
	}
	// nsqd.Main returns nil only once the listeners are closed (nsqd.Exit),
	// that is after the server stopped: this line reports a stop, never
	// readiness, so the checker's ready line ("| SERVER up ",
	// checker/dumpfailed.go serverUpLine) must not match it. runServer never
	// calls nsqd.Exit, so no trace carries the line.
	fmt.Println("SERVER stopped (nsqd.Main returned) memqueue", opts.MemQueueSize, "syncevery", opts.SyncEvery)
	select {} // nsqd serves from its own goroutines; the host ends the process
}

// start is the stock nsqd binary's startup (nsq v1.3.0 apps/nsqd/main.go,
// program.Init and program.Start): nsqd.New, then LoadMetadata, which
// recreates and starts the topics and channels that nsqd.dat lists, then
// PersistMetadata, in that order and each fatal on error (apps/nsqd calls
// logFatal, exit 1; the guest returns the error to its FATAL exit 1). Before
// this a restarted guest nsqd had no topic or channel until a client published
// or subscribed, unlike the real binary.
func start(opts *nsqd.Options) (*nsqd.NSQD, error) {
	d, err := nsqd.New(opts)
	if err != nil {
		return nil, fmt.Errorf("failed to instantiate nsqd - %w", err)
	}
	if err := d.LoadMetadata(); err != nil {
		return nil, fmt.Errorf("failed to load metadata - %w", err)
	}
	if err := d.PersistMetadata(); err != nil {
		return nil, fmt.Errorf("failed to persist metadata - %w", err)
	}
	return d, nil
}

// ---- client ----

type recorder struct {
	mu    sync.Mutex      // guards the fields below
	puts  int             // publish op ids invoked
	acks  []string        // publish op ids acknowledged (OK from nsqd), in order; their kit acks are held until the dump
	seen  map[string]bool // message ids received at the dump
	dups  int             // deliveries of an id already seen (legal: at least once)
	other int             // deliveries whose body is not a published id
	pubd  map[string]bool // ids invoked
	nids  map[string]bool // nsqd message ids delivered at the dump, each reported once
}

func (r *recorder) HandleMessage(m *nsq.Message) error {
	id := string(m.Body)
	nid := string(m.ID[:])
	r.mu.Lock()
	defer r.mu.Unlock()
	// nsqd's own id of the message, once per id: the checker reads it so that a
	// "failed to put msg(<nid>)" line for a message that was delivered anyway
	// excuses no loss (check.putDrops).
	if !r.nids[nid] {
		r.nids[nid] = true
		mangosim.Event("recv", "nid", nid, "id", id)
	}
	if !r.pubd[id] {
		r.other++
	}
	if r.seen[id] {
		r.dups++
		return nil
	}
	r.seen[id] = true
	mangosim.Event("effect", "scope", scope, "id", id)
	return nil
}

func runClient(start, stop, dumpAt time.Duration) error {
	t0 := time.Now()
	cfg := nsq.NewConfig()
	cfg.HeartbeatInterval = time.Second
	cfg.ReadTimeout = 3 * time.Second
	cfg.WriteTimeout = time.Second
	cfg.DialTimeout = time.Second
	p, err := nsq.NewProducer(serverAddr+":"+tcpPort, cfg)
	if err != nil {
		return err
	}
	p.SetLoggerLevel(nsq.LogLevelWarning)
	rec := &recorder{seen: map[string]bool{}, pubd: map[string]bool{}, nids: map[string]bool{}}
	// The run is undecided from the first moment: this harness ack only gets its
	// effect once the dump has an outcome (all held acks released, or the named
	// "dump-failed"), so a run that stops anywhere before that is bad in the
	// kit, never ok with durability unobserved.
	mangosim.Event("ack", "scope", "harness", "id", "dump-undecided")
	time.Sleep(max(0, start-time.Since(t0)))
	var wg sync.WaitGroup
	for c := 0; c < clients; c++ {
		wg.Add(1)
		go func() { defer wg.Done(); rec.loop(p, c, t0, stop) }()
	}
	wg.Wait()
	time.Sleep(max(0, dumpAt-time.Since(t0)))

	// Consume phase. The kit acks are held back until the outcome is known, so a
	// server that is down at the dump is one named outcome, not one
	// ack-without-effect per acked publish. The outcomes:
	//   - dumped: every held ack is emitted and the kit matches it to a received
	//     message, then "dump-undecided" is closed;
	//   - failed: one harness ack "dump-failed" that never gets an effect, then
	//     "dump-undecided" is closed (the server was unreachable, did not drain
	//     within the window, or restarted while delivering: nsq's at-least-once
	//     "assumes that the given nsqd node does not fail", so that run cannot
	//     say anything about loss);
	//   - stuck: the same "dump-failed" accounting as failed, but its own state
	//     line ("CLIENT dump stuck depth=N missing=M"): a live, connected
	//     server whose backlog held non-zero and unmoving for stuckWindow with
	//     messages still missing (all four recorded stuck seeds: an injected
	//     EIO on the channel queue's write wedged nsqd's delivery at the dump,
	//     pinning the channel at the consumer's MaxInFlight, and the one
	//     missing id is the message that same EIO dropped at the put), so no
	//     window length would decide it. The checker reads the state line and
	//     makes the run inconclusive with its own class, never a loss;
	//   - undecided (the run stopped first): "dump-undecided" never gets its
	//     effect, so the run cannot pass without a result.
	rec.mu.Lock()
	puts, acked := rec.puts, len(rec.acks)
	held := append([]string(nil), rec.acks...)
	rec.mu.Unlock()
	// The checker bounds the put-drop excuse to the server lines between this
	// line and the "CLIENT dump <state>" decision below (check.putDrops).
	fmt.Println("CLIENT dump start acked", acked)
	state, detail := rec.consume(cfg, time.Now().Add(dumpWindow), acked)
	fmt.Println("CLIENT dump", state, detail)
	if state == "drained" {
		for _, id := range held {
			mangosim.Event("ack", "scope", scope, "id", id)
		}
	} else {
		fmt.Println("CLIENT dump FAILED puts", puts, "acked", acked)
		mangosim.Event("ack", "scope", "harness", "id", "dump-failed")
	}
	mangosim.Event("effect", "scope", "harness", "id", "dump-undecided")
	if acked == 0 {
		mangosim.Event("ack", "scope", "harness", "id", "no-acked-put")
	}
	rec.mu.Lock()
	recv, dups, other := len(rec.seen), rec.dups, rec.other
	rec.mu.Unlock()
	fmt.Println("CLIENT DONE puts", puts, "acked", acked, "recv", recv, "dups", dups, "other", other)
	return nil
}

// loop is one closed-loop publisher. A message keeps its id and is retried
// after an error until it is acknowledged or the stop time passes.
func (r *recorder) loop(p *nsq.Producer, c int, t0 time.Time, stop time.Duration) {
	for seq := 0; time.Since(t0) < stop; seq++ {
		id := fmt.Sprintf("c%d-%d", c, seq)
		r.mu.Lock()
		r.puts++
		r.pubd[id] = true
		r.mu.Unlock()
		mangosim.Event("pub.inv", "id", id)
		for done := false; !done && time.Since(t0) < stop; {
			if err := p.Publish(topicName, []byte(id)); err == nil {
				mangosim.Event("pub.ok", "id", id)
				r.mu.Lock()
				r.acks = append(r.acks, id)
				r.mu.Unlock()
				done = true
			} else {
				time.Sleep(100 * time.Millisecond)
			}
		}
		if rand.IntN(4) == 0 {
			time.Sleep(time.Duration(rand.IntN(20)) * time.Millisecond)
		}
	}
}

type chanStats struct {
	Name     string `json:"channel_name"`    // channel name
	Depth    int64  `json:"depth"`           // messages queued in the channel, count
	InFlight int    `json:"in_flight_count"` // messages delivered and not yet acked, count
	Deferred int    `json:"deferred_count"`  // messages deferred by a requeue delay, count
}

type topicStats struct {
	Name     string      `json:"topic_name"` // topic name
	Depth    int64       `json:"depth"`      // messages queued in the topic (memory plus disk), count
	Channels []chanStats `json:"channels"`   // channels of the topic, with their depths
}

type stats struct {
	StartTime int64        `json:"start_time"` // nsqd start time, unix seconds
	Topics    []topicStats `json:"topics"`     // topics reported by nsqd, one in this scenario
}

// statsQuery is the /stats query. include_mem=false and include_clients=false
// keep the runtime's heap numbers and the client lists out of the body (nsqd
// v1.3.0 nsqd/http.go doStats: both default true), which the guest never
// decodes. Request hygiene, not a layout fix: a data-layout change still
// moves the target pin, because the guest's goroutine scheduling order
// changes with the binary's layout (scripts/targethash.sh header).
const statsQuery = "/stats?format=json&topic=" + topicName + "&include_mem=false&include_clients=false"

func getStats(hc *http.Client) (*stats, error) {
	resp, err := hc.Get("http://" + serverAddr + ":" + httpPort + statsQuery)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var s stats
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("stats: %w: %.80s", err, b)
	}
	return &s, nil
}

// empty reports that the topic and the channel exist and nothing is left in
// them. A topic or channel missing from the stats is not empty: after a restart
// nsqd holds only the topics its metadata file lists (start loads them), and a
// topic or channel the file does not list yet comes back only when a consumer
// subscribes, so a missing channel means the subscription is not up yet (job
// nsq-15: three polls of a not yet subscribed nsqd read as "lost"
// while 434 acked messages sat on disk).
func (s *stats) empty() bool {
	found := false
	for _, t := range s.Topics {
		if t.Name != topicName {
			continue
		}
		if t.Depth != 0 {
			return false
		}
		for _, c := range t.Channels {
			if c.Depth != 0 || c.InFlight != 0 || c.Deferred != 0 {
				return false
			}
			found = found || c.Name == chanName
		}
	}
	return found
}

// backlog is everything the stats report as not yet delivered for the topic
// and its channels: the topic's depth plus every channel's depth, in-flight
// and deferred counts. It is the quantity empty() reads zero, so a backlog
// that stays non-zero is exactly what keeps the consume from deciding a loss;
// the consume phase watches it for a stuck server. A stats body without the
// topic (a restarted nsqd that is not subscribed again yet) reads zero.
func (s *stats) backlog() int64 {
	var n int64
	for _, t := range s.Topics {
		if t.Name != topicName {
			continue
		}
		n += t.Depth
		for _, c := range t.Channels {
			n += c.Depth + int64(c.InFlight) + int64(c.Deferred)
		}
	}
	return n
}

// consume subscribes to the topic and waits until every acknowledged id has
// been received, or the server reports an empty topic and channel on three
// connected polls in a row (the rest is then lost), or the backlog holds
// non-zero and unmoving for stuckWindow with messages still missing (a stuck
// server: nothing more will arrive), or the deadline passes. It returns
// "drained", "stuck" or the reason it could not decide.
func (r *recorder) consume(cfg *nsq.Config, deadline time.Time, acked int) (string, string) {
	ccfg := nsq.NewConfig()
	ccfg.MaxInFlight = 50
	ccfg.HeartbeatInterval = time.Second
	ccfg.ReadTimeout = 3 * time.Second
	ccfg.WriteTimeout = time.Second
	ccfg.DialTimeout = time.Second
	// nsqd keeps a delivered message in flight until the client FINs it or the
	// connection's msg timeout passes (60 s by default), and a closed connection
	// does not requeue it. A message delivered on a connection that a slow disk
	// or a kill then broke sat in flight past the dump window (seeds 1014,
	// 1084, 1098 of nsq-fb: one message missing to the end). consumeMsgTimeout
	// is the smallest timeout nsqd accepts in IDENTIFY; the handler only records
	// the delivery, so a live connection FINs well within it, and a redelivery
	// is a legal duplicate.
	ccfg.MsgTimeout = consumeMsgTimeout
	cons, err := nsq.NewConsumer(topicName, chanName, ccfg)
	if err != nil {
		return "failed", err.Error()
	}
	cons.SetLoggerLevel(nsq.LogLevelWarning)
	cons.AddHandler(r)
	defer cons.Stop()
	hc := &http.Client{Timeout: time.Second}
	var start0 int64
	var d drain
	connected, restarts, gen := false, 0, 0
	for time.Now().Before(deadline) {
		// The iteration's connection decision goes through the consumer seam:
		// read the live count, redial when not connected or the count read
		// zero (why, and the generation bookkeeping: connStep).
		connected, gen = connStep(cons, serverAddr+":"+tcpPort, connected, gen)
		st, err := getStats(hc)
		restarted := false
		switch {
		case err != nil:
		case start0 == 0:
			start0 = st.StartTime
		case st.StartTime != start0:
			// nsqd restarted while delivering (a fault in the plan overlapping the
			// dump): the old connection is dead and unacked messages are
			// redelivered (legal at-least-once). Reconnect and keep draining.
			start0, connected = st.StartTime, false
			restarted = true
			restarts++
		}
		r.mu.Lock()
		got, missing := len(r.seen), 0
		for _, id := range r.acks {
			if !r.seen[id] {
				missing++
			}
		}
		r.mu.Unlock()
		// Every acked message received decides at once, whatever the stats
		// poll did (seed 1098 with the 1 s MsgTimeout: all 476 received, but
		// the count was only looked at after a connected, successful poll, and
		// the window closed first). A loss needs connected, successful polls
		// that read empty; a stuck backlog needs such polls' backlog to hold
		// non-zero and unmoving for stuckWindow (drain.step).
		var backlog int64
		empty := err == nil && st.empty()
		if err == nil {
			backlog = st.backlog()
		}
		switch state := d.step(err != nil, restarted, connected, time.Now(), gen, empty, backlog, missing, got); state {
		case "drained":
			return "drained", fmt.Sprintf("recv=%d missing=%d acked=%d restarts=%d", got, missing, acked, restarts)
		case "stuck":
			// depth is the backlog that held non-zero and unmoving for the
			// stuck window (topic depth, channel depth, in-flight and
			// deferred, stats.backlog), not only the topic's own depth: a
			// wedged channel leaves messages in flight.
			return "stuck", fmt.Sprintf("depth=%d missing=%d", d.backlog, missing)
		}
		time.Sleep(200 * time.Millisecond)
	}
	return "timeout", fmt.Sprintf("connected=%v restarts=%d", connected, restarts)
}

// consumer is the seam between consume's loop and go-nsq's *nsq.Consumer: the
// two methods the loop's per-iteration connection decision (connStep) reads
// and redials through, nothing more. consume's one-time setup
// (SetLoggerLevel, AddHandler, Stop) stays on the concrete consumer; the
// decision's table test drives it with a fake (TestConnStep).
type consumer interface {
	Stats() *nsq.ConsumerStats
	ConnectToNSQD(addr string) error
}

var _ consumer = (*nsq.Consumer)(nil) // consume's consumer must fit the seam

// connStep is one consume-loop iteration's connection decision through the
// consumer seam: it reads the consumer's live connection count, redials when
// the loop is not connected or the count read zero, and hands the read and
// the redial's outcome to connGen, which keeps connected and the connection
// generation gen in step (gen changes on every observed disconnect and on
// every successful (re)connect, so a disconnect and a reconnect inside one
// poll also change it; the stuck watch uses it to restart on any connection
// change, drain.pollStuck).
//
// go-nsq redials a lost ConnectToNSQD address only after its own long delay
// (LookupdPollInterval, a minute), and a kill can land right after the first
// connect (a connection reset, then port 4150 quiet until the dump timed
// out): no live connection means not
// connected, so the iteration redials itself, in the same iteration that
// first sees no connection (go-nsq's own redial cannot land inside a 200 ms
// poll sleep).
func connStep(c consumer, addr string, connected bool, gen int) (bool, int) {
	conns := c.Stats().Connections
	redial := false
	if !connected || conns == 0 {
		if err := c.ConnectToNSQD(addr); err == nil || c.Stats().Connections > 0 {
			redial = true
		}
	}
	return connGen(connected, gen, conns, redial)
}

// connGen is one consume-loop iteration's connection bookkeeping: connected is
// whether the consumer was connected entering the iteration, conns the live
// connection count the iteration observed (connStep's Stats read) and
// redial whether the iteration's own ConnectToNSQd succeeded (a nil error, or
// a live connection left behind). An observed zero count is a disconnect; a
// successful redial is a (re)connect; each changes the connection generation
// gen, so a disconnect and a reconnect inside one iteration leave connected
// true with gen two higher — the only mark that iteration leaves, and what
// re-arms the stuck watch (drain.pollStuck).
func connGen(connected bool, gen, conns int, redial bool) (bool, int) {
	if conns == 0 {
		if connected {
			gen++
		}
		connected = false
	}
	if !connected && redial {
		connected = true
		gen++
	}
	return connected, gen
}

// consumeMsgTimeout is the consume connection's MsgTimeout: nsqd requeues a
// delivered message this long after its delivery when the connection never
// FINs it, whether the connection is slow or dead (IDENTIFY sets it in
// consume).
const consumeMsgTimeout = time.Second

// nsqdQueueScanInterval is nsqd's QueueScanInterval default (nsqd v1.3.0
// nsqd/options.go): the queue scan loop that requeues timed-out in-flight
// messages (queueScanLoop → processInFlightQueue) wakes at least this often.
const nsqdQueueScanInterval = 100 * time.Millisecond

// stuckWindow is how long the backlog must hold before the consume decides
// "stuck" (drain.pollStuck). A message in flight on a dead connection stays
// counted in the backlog until nsqd requeues it, which happens within
// consumeMsgTimeout plus one queue scan, and its redelivery then changes the
// received count or the backlog and restarts the watch. Twice that path
// bounds any live server's requeue, so a backlog that is non-zero, unmoving,
// with nothing new received for stuckWindow belongs to a server that stopped
// handing messages on: nothing more will arrive.
const stuckWindow = 2 * (consumeMsgTimeout + nsqdQueueScanInterval)

// emptyPollsToDecide is how many empty stats polls in a row decide that the
// missing messages are lost: one empty poll can fall between nsqd taking a
// message off its disk queue and delivering it.
const emptyPollsToDecide = 3

// drain is the consume phase's decision over its stats polls.
type drain struct {
	emptyPolls int // connected polls in a row that read the topic and channel empty (a poll that is not connected, a failed stats call or an nsqd restart zeroes it: drain.step)
	// The stuck watch is off while stuckSince is the zero time; a connected
	// poll with a non-zero backlog arms it, recording that backlog, the
	// received count and the connection generation. Every later connected
	// poll re-arms it unless the backlog, the received count and the
	// generation are all unchanged; the watch decides stuck once stuckWindow
	// of virtual time has passed since it last (re)armed.
	backlog    int64     // the backlog of the poll that last armed the watch (messages, not bytes)
	stuckSince time.Time // when the watch last (re)armed; the zero time means the watch is off
	stuckGot   int       // how many messages the consumer had received when the watch last (re)armed
	stuckGen   int       // the connection generation (consume's gen) when the watch last (re)armed
}

// poll records one connected stats poll (empty is st.empty()) while missing
// acked messages are not yet received, and reports whether the consume has
// decided: nothing is missing, or nsqd read empty emptyPollsToDecide times in
// a row (the rest is lost).
func (d *drain) poll(empty bool, missing int) bool {
	if empty {
		d.emptyPolls++
	} else {
		d.emptyPolls = 0
	}
	return missing == 0 || d.emptyPolls >= emptyPollsToDecide
}

// pollStuck records the same connected poll's backlog (stats.backlog), the
// messages received so far and the connection generation, and reports whether
// the server is stuck: the backlog held the same non-zero value for
// stuckWindow of virtual time while nothing new was received and the
// connection did not change. A backlog of zero (the queues drained, or a
// stats body that does not list the topic) turns the watch off, and any
// change of the backlog, of the received count or of the generation (a
// disconnect or a reconnect: the missing messages may be in flight on the new
// connection's requeue path) re-arms it at this poll, so only a server that
// stopped moving messages to a quiet, connected consumer decides stuck.
func (d *drain) pollStuck(backlog int64, got int, now time.Time, gen int) bool {
	if backlog <= 0 {
		d.stuckSince = time.Time{}
		return false
	}
	if d.stuckSince.IsZero() || backlog != d.backlog || got != d.stuckGot || gen != d.stuckGen {
		d.backlog, d.stuckGot, d.stuckGen, d.stuckSince = backlog, got, gen, now
	}
	return now.Sub(d.stuckSince) >= stuckWindow
}

// step is one consume iteration's decision, "" while the consume is still
// waiting: every acked message received decides "drained" at once, whatever
// the poll did; a loss needs a connected, successful poll that read empty,
// emptyPollsToDecide times in a row ("drained": the rest is lost); a backlog
// that holds the same non-zero value for stuckWindow over connected polls,
// with nothing new received and no connection change in between, is a server
// that stopped handing messages on ("stuck": nothing more will arrive, and
// the missing messages are not a loss the run can name). A failed stats call,
// an nsqd restart or a poll that is not connected restarts every count: it
// did not observe the same server the earlier polls did.
func (d *drain) step(statsErr, restarted, connected bool, now time.Time, gen int, empty bool, backlog int64, missing, got int) string {
	if statsErr || restarted || !connected {
		d.reset()
	}
	if missing == 0 {
		return "drained"
	}
	if statsErr || !connected {
		return ""
	}
	if d.poll(empty, missing) {
		return "drained"
	}
	if d.pollStuck(backlog, got, now, gen) {
		return "stuck"
	}
	return ""
}

// reset forgets the empty polls and turns the stuck watch off: the stats
// failed, nsqd restarted, or the consumer is not connected, so the next
// connected poll does not observe the same server state these did.
func (d *drain) reset() {
	d.emptyPolls = 0
	d.stuckSince = time.Time{}
}
