# mangosim exec: go.escoza.com/mangosim/cmd/mangosim/testdata/exec/faults

seeds 1:6, faults net, wall timeout 1m0s, guest $EXEC_GUEST12, net: in-guest fake, no faults, exit 1

std overlay: none

sched: none

compat overlay: none

| test | class | failing seeds | reason | replay |
|---|---|---|---|---|
| TestNoIO | stable-pass |  |  |  |
| TestTCPEcho | fault-fail (fault-surfaced) | 1 2 4 5 6 | 5 of 6 seeds fail only under faults: fails under faults (7 net-drop, 1 net-reset injected), passes with faults off at this seed | mangosim replay $SCRATCH/exec/go.escoza.com/mangosim/cmd/mangosim/testdata/exec/faults/TestTCPEcho/1/trace.txt |
