package crashtest

import (
	"errors"
	"fmt"
	"math/rand/v2"
)

// The queue workload's generator: a seeded sequence of pushes, pops and
// Syncs, recorded in the queue model (queue_model.go). The workload runs
// pushes and pops on one goroutine in the seeded order; a separate pusher
// and popper goroutine, as KV's clients have, come later. RunQueue builds
// on this half.

// queueClientStream is the PCG stream of queueGenerate: the queue has one
// workload goroutine, so one stream.
const queueClientStream = 0x7175657565776b31 // "queuewk1"

// queueMix is generator version kvGen's op mix: the kinds in the order a
// kind draw indexes them, with their weights. opSync is left out for a store
// with no Sync. A change here is a change of kvGen.
var queueMix = [...]struct {
	kind   opKind // what the drawn operation does
	weight int    // its share of the draws
}{{opPush, 6}, {opPop, 3}, {opSync, 1}}

// queueInput is what the user's QueueWorkload says, as queueConfigOf reads
// it: RunQueue fills it from the exported type.
type queueInput struct {
	open       bool   // the user's Open is set
	ops        int    // generated operations; 0 means 200
	maxValue   int    // the largest message in bytes; 0 means 512, and any value below kvMinValue is raised to kvMinValue
	seed       uint64 // the workload seed; 0 means the seed is drawn
	durablePop bool   // a pop that returns nil is durable when it returns
	sync       bool   // the store has Sync
}

// queueConfig is a queueInput with its defaults resolved and its seed drawn.
type queueConfig struct {
	seed       uint64 // the workload seed
	ops        int    // generated operations
	maxValue   int    // the largest message in bytes, at least kvMinValue
	sync       bool   // the store has Sync: the mix draws Syncs and a final Sync acks the tail
	durablePop bool   // a pop that returns nil is durable when it returns
}

// queueConfigOf checks w and resolves its defaults; it calls seed only when
// w.seed is 0, and only once w is valid.
func queueConfigOf(w queueInput, seed func() uint64) (queueConfig, error) {
	switch {
	case !w.open:
		return queueConfig{}, errors.New("crashtest: QueueWorkload.Open is nil")
	case w.ops < 0 || w.maxValue < 0:
		return queueConfig{}, fmt.Errorf("crashtest: QueueWorkload Ops %d, MaxValue %d: none may be negative", w.ops, w.maxValue)
	case w.ops > kvMaxOps:
		return queueConfig{}, fmt.Errorf("crashtest: QueueWorkload.Ops %d is above %d, the most operations", w.ops, int(kvMaxOps))
	case w.maxValue > kvMaxValue:
		return queueConfig{}, fmt.Errorf("crashtest: QueueWorkload.MaxValue %d is above %d, the largest record", w.maxValue, int(kvMaxValue))
	}
	c := queueConfig{seed: w.seed, ops: w.ops, maxValue: w.maxValue, sync: w.sync, durablePop: w.durablePop}
	c.ops = cmpOr(c.ops, kvDefaultOps)
	c.maxValue = cmpOr(c.maxValue, kvDefaultMaxValue)
	c.maxValue = max(c.maxValue, kvMinValue) // the model's own floor
	if c.seed == 0 {
		c.seed = seed()
	}
	return c, nil
}

// queueGenOp is one generated operation.
type queueGenOp struct {
	kind opKind // opPush, opPop or opSync
	size int    // opPush: the message's length; 0 for opPop and opSync
}

// String names g for the golden file and a message.
func (g queueGenOp) String() string {
	switch g.kind {
	case opPush:
		return fmt.Sprintf("push %d", g.size)
	case opPop:
		return "pop"
	}
	return "sync"
}

// queueGenerate is the operation list for c: per operation a kind draw from
// the client's stream, then, for a push only, a size draw. With Sync a final
// Sync follows, so a correct store acks its tail.
func queueGenerate(c queueConfig) []queueGenOp {
	r := rand.New(rand.NewPCG(c.seed, queueClientStream))
	total := 0
	for _, m := range queueMix {
		if m.kind != opSync || c.sync {
			total += m.weight
		}
	}
	ops := make([]queueGenOp, 0, c.ops+1)
	for range c.ops {
		w := r.IntN(total)
		var g queueGenOp
		for _, m := range queueMix {
			if w < m.weight {
				g.kind = m.kind
				break
			}
			w -= m.weight
		}
		if g.kind == opPush {
			g.size = kvMinValue + r.IntN(c.maxValue-kvMinValue+1)
		}
		ops = append(ops, g)
	}
	if c.sync {
		ops = append(ops, queueGenOp{kind: opSync})
	}
	return ops
}
