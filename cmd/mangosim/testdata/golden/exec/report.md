# mangosim exec: go.escoza.com/mangosim/cmd/mangosim/testdata/exec/faults

seeds 1:6, faults net, wall timeout 1m0s, guest $EXEC_GUEST12, net: in-guest fake, no faults, exit 1

std overlay: none

sched: none

compat overlay: none

| test | class | failing seeds | reason | replay | view |
|---|---|---|---|---|---|
| TestNoIO | stable-pass |  |  |  |  |

fault-surfaced: 1 tests failed only on an injected error their own check reported (net-drop, net-loss, net-reset): TestTCPEcho [1 2 4 5 6]

mangosim exec: 5 of 6 seeds of TestTCPEcho stopped on an injected error the test itself reported; if that is while it sets up, wrap the setup in crashtest.Setup so faults start after it (docs/exec.md#faults-after-setup)
