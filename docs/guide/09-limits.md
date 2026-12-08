<!-- doccheck: start=scratch -->
# What mangosim cannot tell you

At the end of this chapter you will know where the walls are, in the order you reach them: what stops a build, what a run cannot do, what a result does not prove, and which commands work on which kind of run. Each limit gets two sentences and a link to its entry.

The first wall most people meet is a build that stops. This is what a library that calls `syscall.Mmap` prints:

```text
mangosim: 1 package fails to build for GOOS=wasip1 GOARCH=wasm

[mmap] example.com/mine/badguest
  at:  badguest/main.go:7:17
  msg: undefined: syscall.Mmap
  fix: wasip1 has no mmap; use plain file reads and writes or memory, or guard the mmap code with //go:build !wasip1
  doc: https://github.com/escoza/mangosim/blob/main/docs/troubleshooting.md#mmap
```

Every class has an entry: [the guest does not build](../troubleshooting.md#the-guest-does-not-build-for-wasip1).

## When you build

- **No cgo.** `import "C"` does not build, so libraries built on cgo are out and a pure-Go replacement is needed. See [cgo](../troubleshooting.md#cgo).
- **Library gaps on wasip1.** Code that calls `syscall` or `golang.org/x/sys/unix` directly may not compile, and the report names the class and the fix. See [mmap](../troubleshooting.md#mmap), [flock](../troubleshooting.md#flock) and [the platform limits](../concepts.md#limits-of-the-platform).
- **No DNS, and stock UDP reaches no one.** There is no resolver, so address nodes by name. Under `mangosim test`, a guest whose own module calls the standard UDP functions is refused unless you pass `-allow-udp`, because those packets would go nowhere. Under `mangosim exec`, the packets are lost without an error. Use TCP, or UDP through `simnet.ListenPacket`. See [udp](../troubleshooting.md#udp).
- **Only wasm children.** `os/exec` can start a wasm program, such as your own test binary as a helper. A shell, `git` or `docker` cannot run. See [exec](../troubleshooting.md#exec).
- **The first run is slow.** The first compile of a guest takes seconds and every new process pays it again. See [the first run is slow](../troubleshooting.md#the-first-run-is-slow).

## When you run

- **One thread.** `GOMAXPROCS` stays at one, so a bug that needs two threads at the same instant cannot happen, and there is no `-race`. See [the platform limits](../concepts.md#limits-of-the-platform).
- **A busy loop hangs its node.** There is no preemption, so a goroutine that spins never lets the simulator go on; sleeps, channel operations and I/O are fine. See [a run hangs or times out](../troubleshooting.md#a-run-hangs-or-times-out).
- **Stock `net` reaches loopback only.** An address outside the simulation is not reached. See [the platform limits](../concepts.md#limits-of-the-platform) and [net in guest is fake](../troubleshooting.md#mangosim-exec-shows-net-in-guest-fake-no-faults).
- **Goroutine order is Go's unless you opt in.** The seed picks which node runs, not which goroutine runs inside it, so an order bug can survive a plain sweep. To let the seed pick the goroutine too, build with the `sched` standard-library set (`mangosim env -std fastpath,net,exec,syscall,sched`). See [schedule exploration](../concepts.md#schedule-exploration).
- **Under `mangosim exec`, a test runs in a sandbox.** It sees limited files, a fixed environment and its own processes, so a test that passes natively can fail on every seed. See [limits of exec mode](../exec.md#limits-of-exec-mode) and [a test passes natively but fails](../troubleshooting.md#a-test-passes-natively-but-stable-fails-under-mangosim-exec).

## When you read a result

- **No violation is not a proof.** A clean sweep says that no sampled run broke your checks, and only a planted bug that the same options find shows it can see that kind of bug. See [what a result does not say](../compatibility.md#what-a-result-does-not-say) and [is a clean sweep meaningful](../writing-tests.md#my-sweep-is-clean-is-that-meaningful).
- **Slower than native.** A guest runs about 5x to 36x slower than native Go, depending on the workload and the machine; hashing, crypto and JSON are hit hardest. See [the platform limits](../concepts.md#limits-of-the-platform).
- **Most flaky tests do not reproduce.** Most depend on real parallelism or on how long code takes, and mangosim runs one thread. What it gives every test is replay of a failure it does find. See [the platform limits](../concepts.md#limits-of-the-platform).
- **Your checks see text.** They read what the nodes print and the host's result fields. For common properties a guest emits structured events with `mangosim.Event`, which the invariant kit checks without a check of yours. See [structured events](../writing-tests.md#emitting-events-and-invariants).
- **`mangosim view` draws the built-in raft checks only.** For your own service the invariant boxes say "NOT CHECKED: no raft events in this trace", and your own violations are in `report.txt` and the trace lines. See [view](../cli.md#mangosim-view).
- **The disk is a model.** It is measured against real Linux only where the grounding page says so, so a fault the model does not draw is not tested. See [grounding](../grounding.md) and [the simulated disk](../concepts.md#the-simulated-disk).

## When you replay

- **A seed names one run, not your source.** It replays the same guest under the same mangosim and Go toolchain, so keep all three. See [what a seed covers](../concepts.md#what-a-seed-covers).
- **Host-side code is outside the simulation.** If your `Check` or `Tune` functions read the clock or the environment, two runs of one seed can differ. See [what a seed does not cover](../concepts.md#what-a-seed-does-not-cover).
- **A fixed bug refuses its old trace.** A fix is a new build, so keep the seed as a regression test. See [replay](../concepts.md#replay) and [a replay is refused](../troubleshooting.md#a-replay-is-refused).

## Which command works on which run

Not every action works on every kind of run today. `mangosim test` runs your own scenario, `mangosim exec` runs an existing test suite, and the raft target is the built-in one:

| Action | `mangosim test` | `mangosim exec` | raft target |
|---|---|---|---|
| Replay | yes | yes | yes |
| Shrink | `-sim` | under faults, with `mangosim shrink -exec` | yes |
| Resume and fork | no | no | yes |
| View: invariant boxes | NOT CHECKED | NOT CHECKED | checked |

- **Shrink.** A `mangosim test` trace shrinks with `mangosim shrink -sim` and is refused by `-exec`. A `mangosim exec` test that failed under faults shrinks with `mangosim shrink -exec`. Of the built-in targets only raft has a shrinker, and the others are refused. See [shrink](../concepts.md#shrink).
- **Resume and fork.** Only raft traces can be resumed or forked. See [resuming and forking a run](../concepts.md#resuming-and-forking-a-run).
- **Disk defaults differ by entry point.** The built-in commands start with torn crashes on, and `mangosim test` and `mangosim exec` start with the strict profile, so compare runs only from one entry point. See [the simulated disk](../concepts.md#the-simulated-disk).

Next: [crash recovery](10-crash-recovery.md), the last chapter. Reference: [concepts](../concepts.md#limits-of-the-platform), [compatibility](../compatibility.md#what-a-result-does-not-say), [troubleshooting](../troubleshooting.md).
