# mangosim exec: go.escoza.com/mangosim/cmd/mangosim/testdata/exec/faults

seeds 1:6, faults net, wall timeout 1m0s, guest $EXEC_GUEST12, net: in-guest fake, no faults, exit 1

std overlay: none

sched: none

compat overlay: none

| test | class | failing seeds | reason | replay | view |
|---|---|---|---|---|---|
| TestNoIO | stable-pass |  |  |  |  |

fault-surfaced: 1 tests failed only on an injected error their own check reported (net-drop, net-loss, net-reset): TestTCPEcho [1 2 4 5 6]
