#!/usr/bin/env bash
# Step "install": build mangosim from a checkout (INPUT_MANGOSIM_PATH, default: the
# mangosim directory this action lives in) at an optional ref (INPUT_MANGOSIM_REF)
# into $RUNNER_TEMP/mangosim-bin and put that directory on PATH for later steps.
# Nothing is built from a registry: the source is a checkout that already exists,
# and a ref that is not in it is fetched from its origin, one commit deep.
set -euo pipefail

src="${INPUT_MANGOSIM_PATH:-}"
if [ -z "$src" ]; then
  src="$(cd "${GITHUB_ACTION_PATH:?GITHUB_ACTION_PATH is not set}/.." && pwd)"
fi
[ -f "$src/cmd/mangosim/main.go" ] || { echo "mangosim action: $src is not a module root (no cmd/mangosim)" >&2; exit 2; }

ref="${INPUT_MANGOSIM_REF:-}"
if [ -n "$ref" ]; then
  # A separate worktree of the same repository, so the caller's checkout is
  # untouched.
  cd "$src"
  prefix="$(git rev-parse --show-prefix)"
  at="$ref"
  if ! git rev-parse --verify -q --end-of-options "$ref^{commit}" >/dev/null; then
    # Not in this checkout: actions/checkout fetches one commit and no tags
    # by default. Fetch that one commit from origin.
    if ! git fetch --depth=1 --no-tags --end-of-options origin "$ref" >&2; then
      echo "mangosim action: ref $ref is not in this checkout, and fetching it from origin failed (actions/checkout fetches one commit and no tags by default: set fetch-depth: 0)" >&2
      exit 2
    fi
    at=FETCH_HEAD
  fi
  wt="${RUNNER_TEMP:?}/mangosim-src"
  rm -rf "$wt"
  git worktree prune
  git worktree add --detach "$wt" "$at" >&2
  src="$wt/${prefix%/}"
fi

bin="${RUNNER_TEMP:?}/mangosim-bin"
mkdir -p "$bin"
(cd "$src" && GOBIN="$bin" go install ./cmd/mangosim)
echo "$bin" >> "${GITHUB_PATH:?}"
echo "mangosim action: installed $bin/mangosim from $src${ref:+ at $ref}"
