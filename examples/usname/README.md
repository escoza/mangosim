# usname: files named by the microsecond

A common store shape names a new file (a segment, a log, a snapshot) by the
microsecond, `fmt.Sprint(time.Now().UnixNano()/1000)`, creates it with
`O_EXCL`, writes some KB into it with no fsync, and names the next one the same
way. Natively the calls in between take microseconds, so two names never match.
With the disk-call latencies off (`MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0`)
under `go test -exec 'mangosim exec'` virtual time is frozen while the guest
computes: each clock read moves the clock 1 ns (the `MANGOSIM_CLOCK_STEP`
default) and a `time.Now()` is two reads, so the second file gets the first
one's name and `O_EXCL` refuses it (a store that creates without `O_EXCL`
overwrites its own file instead), and a crash test reports a false alarm. The
exec disk-call defaults are what fix that: a write waits 8us and a metadata
call 2us, so one call of the shape always lands the clock in a later
microsecond and both tests pass with the defaults. They were chosen for this
shape: the write default is the bench's measured write p50, the metadata-call
default the least value whose lowest draw is one microsecond (a latency draw
is half to one-and-a-half times the value, so a 1us call can leave the clock
in the same microsecond and a call of 2us or more never does).

The two tests are the same shape with the file written two ways:
`TestUsNamesBuffered` writes 64 KiB in 16 writes of 4 KiB (a 4 KiB buffered
writer), `TestUsNamesOneWrite` writes it in one write (a snapshot written
whole). Each creates 100 files in a row and fails at the first name that is
taken, naming the file and its number. `TestUsNamesDup` is the defaults'
adversarial control: with `MANGOSIM_DEMO_BUG` unset it is a one-create
control that passes, and with the switch it chooses the same microsecond
twice on purpose, so a run with it on fails at the O_EXCL refusal whatever
the latencies do — a real collision is never excused. The package has no
non-test code; it is a docs companion for
[docs/troubleshooting.md](../../docs/troubleshooting.md), beside
[boundary](../boundary), and not inside [flaky](../flaky), whose every test
must keep its historic verdict. Run it natively, then under mangosim with
the defaults and with one setting at a time (from `gosim2/`, in one shell):

```
go build -o /tmp/mangosim ./cmd/mangosim
examples/usname/measure.sh /tmp/mangosim "$PWD/mangosim-out/usname" 1:20
```

`measure.sh` runs the two tests (and the control) natively and then under
`mangosim exec` on seeds 1:20 with the defaults and with each of the settings
below alone — alone means the other latencies are 0, since
`MANGOSIM_WRITE_LAT` and `MANGOSIM_OP_LAT` default on — and prints one line
per (setting, test): the roll-up over the seeds, the failing seeds, the wall
time of the test's runs and the virtual clock at the run's end, then how many
runs first met a taken name at file k. The measured table, job
`clockus-exec2-measure2` (box vm, this tree, seeds 1:20, 20 seeds per row):

| setting (alone) | TestUsNamesBuffered | TestUsNamesOneWrite | virtual end B / OW |
|---|---|---|---|
| native (`env -u GOOS -u GOARCH -u GOFLAGS go test -count=1`) | pass | pass | — |
| defaults (write 8us, metadata call 2us) | stable-pass | stable-pass | 13.347ms / 1.271ms |
| both latencies 0 (`nolat`) | stable-fail, every seed, at file 2 | stable-fail, every seed, at file 2 | 0.000ms |
| `MANGOSIM_CLOCK_STEP=50ns` | stable-fail, every seed, at file 2 | stable-fail, every seed, at file 2 | 0.000ms |
| `MANGOSIM_CLOCK_STEP=500ns` | stable-pass | stable-pass | 0.000ms |
| `MANGOSIM_CLOCK_STEP=1us` | stable-pass | stable-pass | 0.000ms |
| `MANGOSIM_CLOCK_CHARGE=1us` | stable-fail, every seed, at file 19 | stable-fail, every seed, at file 19 | 0.000ms |
| `MANGOSIM_CLOCK_CHARGE=20us` | stable-pass | stable-pass | 0.000ms |
| `MANGOSIM_WRITE_LAT=1us` | stable-pass | stable-fail, every seed, at file 2 | 1.618ms / 0.022ms |
| `MANGOSIM_WRITE_LAT=2us` | stable-pass | stable-pass | 3.237ms / 0.208ms |
| `MANGOSIM_WRITE_LAT=10us` | stable-pass | stable-pass | 16.186ms / 1.043ms |
| `MANGOSIM_OP_LAT=1us` | stable-fail, every seed, at file 4 | stable-fail, every seed, at file 4 | 0.076ms |
| `MANGOSIM_OP_LAT=2us` | stable-pass | stable-pass | 0.435ms |
| `MANGOSIM_OP_LAT=10us` | stable-pass | stable-pass | 2.177ms |

`TestUsNamesDup` is stable-pass in every row: the control passes whatever the
setting, and only `MANGOSIM_DEMO_BUG=1` fails it, at the O_EXCL refusal.

The rows read the shape's call counts. With a write latency alone the two
tests end at different clocks, because sixteen 4 KiB writes and one 64 KiB
write are sixteen calls and one; with a call latency alone at the same one,
because create and close are the same two calls whatever the write size; and
`MANGOSIM_WRITE_LAT=1us` passes `TestUsNamesBuffered` and fails
`TestUsNamesOneWrite` because sixteen draws of at least half a microsecond
always sum past the next microsecond where one draw can stay inside it. A
charge is a seeded draw per read, so its verdict belongs to the seed (a
`flaky` roll-up would be the fixture's finding, not its flakiness). The
native bench behind the write default: 2000 files of 64 KiB created with
`O_EXCL`, one write, a `Stat`, a close each, three runs on the bench box
(pg, AMD Ryzen 7 8845HS, the job directory on btrfs over a loop device;
provisional until a bench box is named) measured a write p50 of
8.075/7.654/8.195us over the three runs — the default — and pooled metadata
(create, stat, close) p50 of 1.152/0.991/1.162us, under the 2us the
metadata-call default keeps; the create alone measured 19.8/18.2/19.7us p50,
which one value for all metadata calls cannot hold.
