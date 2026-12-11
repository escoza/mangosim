package host

import (
	"context"
	"testing"
	"time"
)

// wallCtx is one operation's wall deadline. Every Run, TakeSnapshot and
// fork gets its own: a deadline created once per test and shared by
// several calls gives the later ones whatever the earlier ones left of it,
// and on a loaded box that is nothing, so the later run dies at virtual
// time 0 with "context deadline exceeded" (R25). Watchdog tests also use it
// to bound a run, so a watchdog that never fires fails the test instead of
// hanging it (this is the package's one helper of that shape; it replaced
// wdCtx). t.Cleanup releases it.
func wallCtx(t *testing.T, d time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

// TestWallCtxHasDeadline pins the one thing wallCtx promises: a deadline.
// A WithCancel in its place would still return a context that runs and
// cancels, so every test that uses it passes; only the unbounded run
// differs, and that shows up as the test binary's own -timeout, not as a
// verdict.
func TestWallCtxHasDeadline(t *testing.T) {
	ctx := wallCtx(t, time.Minute)
	if _, ok := ctx.Deadline(); !ok {
		t.Fatal("wallCtx returned a context with no deadline: an unbounded run is not bounded by its test (R25)")
	}
}
