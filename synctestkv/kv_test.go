// Package synctestkv runs the same 3-node kv in ONE native process inside a
// testing/synctest bubble with a fake, seeded, delaying network, to measure
// how far synctest gets without wasm: virtual time yes, but is the trace a
// function of the seed?
package synctestkv

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.escoza.com/mangosim/kv"
)

// ---- fake network: net.Pipe pairs with a delaying relay in between ----

type fabric struct {
	mu  sync.Mutex
	rng *rand.Rand
	lis map[string]*listener
}

type listener struct {
	addr string
	ch   chan net.Conn
	done chan struct{}
	once sync.Once
}

func (l *listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *listener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *listener) Addr() net.Addr { return &net.TCPAddr{} }

func (f *fabric) lat() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := time.Millisecond + time.Duration(f.rng.Int64N(int64(9*time.Millisecond)))
	if f.rng.Float64() < 0.05 {
		d += 80 * time.Millisecond
	}
	return d
}

// relay copies src->dst, delaying each chunk by a seeded latency (FIFO).
func (f *fabric) relay(src, dst net.Conn) {
	type seg struct {
		at time.Time
		b  []byte
	}
	q := make(chan seg, 1024)
	go func() {
		for s := range q {
			time.Sleep(time.Until(s.at))
			if _, err := dst.Write(s.b); err != nil {
				break
			}
		}
		dst.Close()
	}()
	last := time.Now()
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			at := time.Now().Add(f.lat())
			if at.Before(last) {
				at = last
			}
			last = at
			q <- seg{at, append([]byte(nil), buf[:n]...)}
		}
		if err != nil {
			close(q)
			src.Close()
			return
		}
	}
}

type nodeNet struct {
	f  *fabric
	id int
}

func (n nodeNet) Listen(port int) (net.Listener, error) {
	addr := fmt.Sprintf("n%d:%d", n.id, port)
	l := &listener{addr: addr, ch: make(chan net.Conn, 64), done: make(chan struct{})}
	n.f.mu.Lock()
	n.f.lis[addr] = l
	n.f.mu.Unlock()
	return l, nil
}

func (n nodeNet) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	n.f.mu.Lock()
	l := n.f.lis[addr]
	n.f.mu.Unlock()
	if l == nil {
		return nil, errors.New("connection refused")
	}
	cli, a := net.Pipe()
	b, srv := net.Pipe()
	go n.f.relay(a, b)
	go n.f.relay(b, a)
	time.Sleep(n.f.lat()) // SYN
	select {
	case l.ch <- srv:
		return cli, nil
	case <-l.done:
		cli.Close()
		return nil, errors.New("connection refused")
	}
}

// ---- one simulated cluster run ----

type result struct {
	trace    string
	hash     string
	diverged bool
}

func runCluster(t *testing.T, seed uint64, fixed bool) result {
	var res result
	synctest.Test(t, func(t *testing.T) {
		f := &fabric{rng: rand.New(rand.NewPCG(seed, 2)), lis: map[string]*listener{}}
		var mu sync.Mutex
		var tr strings.Builder
		start := time.Now()
		finals := map[int]string{}
		var wg sync.WaitGroup
		for id := 0; id < 3; id++ {
			id := id
			cfg := kv.Config{
				ID: id, N: 3, Fixed: fixed, Puts: 6, Keys: 2, Gap: 300 * time.Millisecond,
				DumpAt: 8 * time.Second, ExitAfterDump: true,
				Rand: rand.New(rand.NewPCG(seed, uint64(100+id))),
				Logf: func(format string, a ...any) {
					line := fmt.Sprintf(format, a...)
					mu.Lock()
					fmt.Fprintf(&tr, "%v n%d %s\n", time.Since(start), id, line)
					if strings.HasPrefix(line, "FINAL ") {
						finals[id] = line
					}
					mu.Unlock()
				},
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := kv.Run(context.Background(), cfg, nodeNet{f, id}); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		// Close listeners so server goroutines exit and the bubble can end.
		for _, l := range f.lis {
			l.Close()
		}
		synctest.Wait()
		res.trace = tr.String()
		sum := sha256.Sum256([]byte(res.trace))
		res.hash = hex.EncodeToString(sum[:8])
		res.diverged = finals[0] != finals[1] || finals[0] != finals[2]
	})
	return res
}

// TestSynctestDeterminism runs each seed several times and counts distinct
// traces. Under the wasm host the answer is always 1.
func TestSynctestDeterminism(t *testing.T) {
	const reps = 8
	for _, procs := range []int{runtime.NumCPU(), 1} {
		prev := runtime.GOMAXPROCS(procs)
		distinct := 0
		outcomeFlips := 0
		for seed := uint64(1); seed <= 5; seed++ {
			hashes := map[string]int{}
			div := map[bool]int{}
			for r := 0; r < reps; r++ {
				res := runCluster(t, seed, false)
				hashes[res.hash]++
				div[res.diverged]++
			}
			distinct += len(hashes)
			if len(div) > 1 {
				outcomeFlips++
			}
			t.Logf("GOMAXPROCS=%d seed=%d: %d distinct traces in %d runs; diverged %d/%d", procs, seed, len(hashes), reps, div[true], reps)
		}
		t.Logf("GOMAXPROCS=%d SUMMARY: %d distinct traces over 5 seeds x %d reps (5 = deterministic); %d seeds changed bug outcome between reps", procs, distinct, reps, outcomeFlips)
		runtime.GOMAXPROCS(prev)
	}
}

// TestSynctestSweep: does a seed sweep at least find the bug?
func TestSynctestSweep(t *testing.T) {
	var bad []uint64
	const N, reps = 200, 20
	for seed := uint64(1); seed <= N; seed++ {
		if runCluster(t, seed, false).diverged {
			bad = append(bad, seed)
		}
	}
	t.Logf("synctest sweep: %d/%d diverged: %v", len(bad), N, bad)
	again, total := 0, 0
	for _, s := range bad {
		k := 0
		for r := 0; r < reps; r++ {
			if runCluster(t, s, false).diverged {
				k++
			}
		}
		t.Logf("  seed %d re-run %dx: diverged %d", s, reps, k)
		again += k
		total += reps
	}
	t.Logf("replay rate of failing seeds: %d/%d", again, total)
}
