# go-diskqueue#50 crash-recovery example

Re-finds [nsqio/go-diskqueue#50](https://github.com/nsqio/go-diskqueue/issues/50)
with `crashtest.CrashRecover` under `go test -exec 'mangosim exec'`.

## The bug

When `diskqueue.New` opens a queue whose `<name>.diskqueue.meta.dat` does not
exist, `retrieveMetaData` returns `os.ErrNotExist` and `New` ignores it
(`diskqueue.go:131-133`, `458-461` in `v1.1.0`): the queue starts at
`depth = 0`, `readPos = 0`, `writePos = 0` even when
`<name>.diskqueue.000000.dat` already holds fsynced messages, and the next
write overwrites them at offset 0. A `meta.dat` that exists but is stale is
salvaged (`diskqueue.go:476-497`: a `writePos` below the file size moves
writes to a new file and the reader drains the old one), so only a missing
one loses messages.

## The workload

A topic queue and a channel queue in one directory. For each of six
messages (`Transfer` in `diskqueue50.go`):

1. **Topic**: `Put` and wait for the topic's sync (`syncEvery = 1`, one fsync
   per message, then the `meta.dat` rename). On the first message a directory
   fsync makes that first rename durable (`persistMetaData` never fsyncs the
   directory). Only then is the message acknowledged; the topic's `Close`
   afterwards persists the metadata again.
2. The topic is reopened and the message read. Its read position moves in
   memory only: this topic instance never syncs on its own.
3. **Channel**: `Put`, then the caller fsyncs the channel's data file and the
   directory, so the message is durable in the channel before the topic's
   read position can be. The channel's own sync is left to its `Close` after
   the last message.
4. The topic's `Close` persists its read position past the message.

The handoff is crash-safe on the caller's side: at every crash point an
acknowledged message is durable in the topic or in the channel's data file.
From step 4 on it lives only in the channel's data file, which a missing
`meta.dat` makes invisible. That is the only way left to lose one.

Why the caller fsyncs the channel's data file itself: `sync` always pairs
the data fsync with the `meta.dat` rename (`diskqueue.go:432-450`), and the
topic's next persist (its temp-file fsync commits the journal) would make
that rename durable. With `syncEvery = 1` on both queues a crash-safe caller
cannot reach the window. A topic-to-channel workload at that setting on both
queues does fail after a crash, but not only through this bug: with the
channel's `meta.dat` created up front it still loses messages, because the
topic persists its read position while the channel's data is not durable
yet.

## Arms

`github.com/nsqio/go-diskqueue v1.1.0` is the newest release, and there is no
upstream fix yet (`v1.1.1-0.20250912154844-ff2a02e5299f` on `master` leaves
`retrieveMetaData` unchanged). The two arms run the same workload on `v1.1.0`
and differ in one step:

- **`MANGOSIM_DEMO_BUG=1`** (bug arm): the channel's `meta.dat` is first
  written at the channel's `Close`, after the last message. A power loss from
  the first message's step 4 to that `Close` finds no channel `meta.dat`, and
  every acknowledged message whose topic read position is durable is lost.
- **Unset** (after arm, default): an empty `channel.diskqueue.meta.dat` (an
  open and a `Close` of the channel queue) is created and dir-synced before
  the loop. `retrieveMetaData` reads it as stale and salvages the data file,
  so the same crash points lose nothing.

## Run

Install `mangosim` from the repository root (`go install ./cmd/mangosim`),
then inside this directory:

```sh
eval "$(mangosim env)"

# Bug arm (loses acknowledged messages):
MANGOSIM_DEMO_BUG=1 MANGOSIM_SEEDS=1:200 go test -count=1 -timeout 0 -exec 'mangosim exec' .

# After arm (the same workload with the channel's meta.dat created first):
MANGOSIM_SEEDS=1:1000 go test -count=1 -timeout 0 -exec 'mangosim exec' .
```

Any failing seed prints a `mangosim replay <trace>` command (the trace header
records `MANGOSIM_DEMO_BUG=1`) that re-runs that exact crash point byte for
byte.

Without `mangosim` there is no power loss and both arms pass natively
(`go test ./...`), as does the workload run by hand:

```sh
go run ./guest        # after arm
go run ./guest -bug   # bug arm
```

Both print `ok <arm> arm: 6 acknowledged messages recovered`: nothing is lost
without a power loss.
