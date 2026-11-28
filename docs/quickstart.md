# Quickstart

Install `mangosim`, find a planted bug, replay the failing run and view its trace.

The output below is one run on Linux (amd64) with Go 1.27.3, trimmed with `...`. Another Go gives other seeds ([why](concepts.md#what-a-seed-covers)); use the seeds in your own output.

## 1. Install

You need Linux (amd64 or arm64) and Go 1.26 or newer ([platforms and Go versions](compatibility.md#platforms-and-go-versions)). The example in step 2 lives in the repository, so clone it first (`git clone https://github.com/escoza/mangosim`), then, in the directory of the checkout that holds `go.mod`:

```sh doccheck
go install ./cmd/mangosim
```

Put the install directory first on `PATH`, so an older `mangosim` cannot win, and check which one the shell finds:

```sh doccheck
bin="$(go env GOBIN)"; export PATH="${bin:-$(go env GOPATH)/bin}:$PATH"
command -v mangosim
```

Stay in this directory.

Without a checkout you can install with `go install go.escoza.com/mangosim/cmd/mangosim@latest`, or take a binary for Linux or macOS from a [release](https://github.com/escoza/mangosim/releases). You still need the checkout for the example below.

## 2. Run the example

`examples/httpretry` is a payment service whose clients retry a charge on timeout; a retried charge must take effect only once. Every run injects a network partition and a client restart.

```sh doccheck
mangosim test ./examples/httpretry -seeds 1:50 -j 2
```

```
mangosim: go test -count=1 -p 1 -timeout 0 ./examples/httpretry  (seeds 1:50, -j 2, out mangosim-out)
ok  	go.escoza.com/mangosim/examples/httpretry	43.607s
mangosim: results in mangosim-out
  (violating: a check failed. inconclusive: no violation, but a check could not decide; never a pass, fails the run. errored: no verdict, e.g. a timeout)
  httpretry-fixed          50 seeds 1:50  0 violating  0 inconclusive  0 errored  3.0s
    seeds where each fault hit during the workload (of 50): partition 38 (held traffic 38, dropped traffic 0), message lost 0, kill 50, power loss 0, disk error 0; workload window (first to last line a guest printed) starts 0s..0s, ends 788ms..2.828s
```

Exit code 0: 50 seeds, no violation. A seed is one number that decides every random choice in a run. The first run spends most of its time compiling; the seeds themselves took 3.0 s ([why](troubleshooting.md#the-first-run-is-slow)).

## 3. Find the bug

Turn the bug on:

```sh
MANGOSIM_DEMO_BUG=1 mangosim test ./examples/httpretry -seeds 1:50 -j 2
```

Exit code 1. The summary at the end:

```
mangosim: results in mangosim-out
  (violating: a check failed. inconclusive: no violation, but a check could not decide; never a pass, fails the run. errored: no verdict, e.g. a timeout)
  httpretry-buggy          50 seeds 1:50  13 violating  0 inconclusive  0 errored  3.4s
    seeds where each fault hit during the workload (of 50): partition 38 (held traffic 38, dropped traffic 0), message lost 0, kill 50, power loss 0, disk error 0; workload window (first to last line a guest printed) starts 0s..0s, ends 788ms..2.828s
    seed 2: at-most-once: effect "c1-pay-2" applied 4 times (n0.0@1.412216504s, n0.0@1.412882266s, n0.0@1.414110612s, n0.0@1.41778405s)
      replay: cd /home/you/mangosim && MANGOSIM_REPLAY=/home/you/mangosim/mangosim-out/httpretry-buggy/fail/2/trace.txt go test ./examples/httpretry -run '^TestIdempotencyDemoBug$' -count=1
      view:   mangosim view mangosim-out/httpretry-buggy/fail/2/trace.txt
    seed 4: at-most-once: effect "c1-pay-2" applied 3 times (n0.0@651.126832ms, n0.0@654.3285ms, n0.0@659.233538ms)
    ...
    ... and 8 more under mangosim-out/httpretry-buggy/fail/
  httpretry-fixed          50 seeds 1:50  0 violating  0 inconclusive  0 errored  3.2s
    ...
```

13 seeds are **violating**: a payment was charged more than once. In seed 2 a partition delayed a client, which retried; when it healed, four copies of the request arrived within 6 ms and the buggy handler charged all four ([the trace shows it](writing-tests.md#reading-the-results)).

## 4. Replay the failing run

Run the `replay:` line of your first violating seed. For seed 2:

```sh
cd /home/you/mangosim && MANGOSIM_REPLAY=/home/you/mangosim/mangosim-out/httpretry-buggy/fail/2/trace.txt go test ./examples/httpretry -run '^TestIdempotencyDemoBug$' -count=1
```

```
--- FAIL: TestIdempotencyDemoBug (0.67s)
    httpretry_test.go:141: mangosim: replay of seed 2 reproduces /home/you/mangosim/mangosim-out/httpretry-buggy/fail/2/trace.txt exactly (trace sha256 ec368249db4395caa422c5733d59aaa0d2d0aabeef551b6e0e25414421f32e1d, 192 lines)
    httpretry_test.go:141: mangosim: replay REPRODUCED the failure: seed 2 is byte-identical to the recording and violates, as it did then (the expected outcome of replaying a failing seed; go test reports it as FAIL):
          at-most-once: effect "c1-pay-2" applied 4 times (n0.0@1.412216504s, n0.0@1.412882266s, n0.0@1.414110612s, n0.0@1.41778405s)
FAIL
FAIL	go.escoza.com/mangosim/examples/httpretry	0.670s
FAIL
```

Exit code 1: **a replay that reproduces the failure fails the test again**. "reproduces ... exactly" means the same trace, byte for byte. If it says "DIFFERS" or "refusing to replay", see [a replay is refused](troubleshooting.md#a-replay-is-refused).

## 5. View the trace

```sh
mangosim view mangosim-out/httpretry-buggy/fail/2/trace.txt
```

```
wrote mangosim-out/httpretry-buggy/fail/2/trace.html (36209 bytes, 192 trace lines)
```

Open `trace.html` in a browser: one lane per node, with the messages and faults between them. Your own checks are not drawn yet; see `report.txt`.

## Next

The [guide](README.md#guide) goes on from here: [test your own service](guide/01-test-your-service.md) or [run your existing tests](guide/02-run-existing-tests.md).
