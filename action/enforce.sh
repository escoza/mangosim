#!/usr/bin/env bash
# Step "enforce": the exit policy. FAILED and REASON come from the collect
# step. Runs after the artefacts are uploaded, so a failing job still has them.
set -uo pipefail

if [ "${FAILED:-}" = true ]; then
  echo "mangosim action: failing the job: ${REASON:-exit policy}" >&2
  exit 1
fi
if [ -z "${FAILED:-}" ]; then
  echo "mangosim action: the collect step did not run or gave no verdict" >&2
  exit 1
fi
echo "mangosim action: exit policy satisfied"
