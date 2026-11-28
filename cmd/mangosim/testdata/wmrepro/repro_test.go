// Fixture for TestExecSchedWmrepro (cmd/mangosim/exec_sched_test.go), copied from
// the schedchaos prototype (probes/schedchaos/wmrepro, branch
// agent/u7-gap-analysis). Built with the stdoverlay sched set it fails on
// seed 25 with "expected [1 2 3], actual [2 3 1]"; built without it, every
// seed passes, because Go's wasm run queue is FIFO.
//
// Minimal standalone reproducer of watermill TestEventProcessor_handler_group
// at c6d49d0d (fixed upstream in 7ff9f492, PR #534). No dependencies.
//
// The shape, line for line with watermill:
//   - mockSubscriber.Subscribe (components/cqrs/command_processor_test.go:185)
//     pushes every message into an unbuffered channel from one goroutine,
//     without waiting for acks;
//   - handler.run (message/router.go:636-640) ranges over that channel and
//     starts `go h.handleMessage(msg, ...)` for each message;
//   - each handler appends to a shared, unlocked slice, and the test waits
//     for both acks and asserts the append order.
//
// Message 2's goroutine can run before message 1's, so the order is not
// guaranteed (and the appends are a data race: go test -race reports it).
package wmrepro

import (
	"runtime"
	"testing"
	"time"
)

type msg struct {
	id    int
	acked chan struct{}
}

func TestHandlerOrder(t *testing.T) {
	msgs := []*msg{{1, make(chan struct{})}, {2, make(chan struct{})}}

	out := make(chan *msg) // mockSubscriber.out
	go func() {
		for _, m := range msgs {
			out <- m
		}
	}()

	// In watermill the router subscribes (starting the goroutine above) and
	// does start-up work before it starts handler.run, so the subscriber is
	// already blocked on its first send when handler.run first receives.
	runtime.Gosched()

	var calls []int
	handle := func(m *msg) { // EventGroupProcessor handlers: 1 for msg 1, 2 and 3 for msg 2
		if m.id == 1 {
			calls = append(calls, 1)
		} else {
			calls = append(calls, 2)
			calls = append(calls, 3)
		}
		close(m.acked)
	}
	go func() { // router handler.run
		for m := range out {
			go handle(m)
		}
	}()

	for _, m := range msgs {
		select {
		case <-m.acked:
		case <-time.After(time.Second):
			t.Fatalf("message %d not acked", m.id)
		}
	}
	if len(calls) != 3 || calls[0] != 1 || calls[1] != 2 || calls[2] != 3 {
		t.Fatalf("expected [1 2 3], actual %v", calls)
	}
}
