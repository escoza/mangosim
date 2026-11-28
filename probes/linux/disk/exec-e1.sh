#!/bin/bash
# E1: run the TestGrounding_* tests of disk and probes/linux under mangosim exec
# (go test -exec 'mangosim exec' with mangosim env), from mangosim/. TestGroundingComplete
# is native only: it reads ../../docs/grounding.md, outside the package dir
# that mangosim exec puts on the guest's disk.
#   exec-e1.sh <scratch dir>
set -u
S=${1:?scratch}
mkdir -p "$S" || exit 1
go build -o "$S/mangosim" ./cmd/mangosim || exit 1
export PATH=$S:$PATH
eval "$(mangosim env)" || exit 1
go test -count=1 -exec 'mangosim exec' -run 'TestGrounding_' ./disk/ ./probes/linux/
exit $?
