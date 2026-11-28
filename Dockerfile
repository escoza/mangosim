# Shard image for the raft target (W1): the static host binary, the guest wasm
# built from this tree, and a baked wazero compile cache. The image needs no
# Go toolchain to run.
#
#   podman build -t mangosim-raft -f Dockerfile .          # context: mangosim/
#   podman run --rm -v $PWD/out:/out mangosim-raft \
#       --shard sha256:<digest-of-this-image> --seeds 1:100 --out /out
#
# The image digest cannot be known while the image is being built, so it is an
# argument of `sweep --shard`, stamped on every record. Raft options
# (-servers, -faults, -mix, -bug, ...) follow the same flags as raftsim.
# RAFT_MODFILE=raft-4c8f61a.mod builds the guest against another raft pin.
#
# Replaying a failing seed (U1): the traces under fail/<seed>/ carry a header
# naming the host build. Pass --build-arg GIT_REV="$(git rev-parse HEAD)$(git diff --quiet HEAD || echo +dirty)" and the
# host build is that commit, so a mangosim built from the same commit anywhere
# (go build ./cmd/mangosim) replays the trace:
#   mangosim replay fail/<seed>/trace.txt -wasm raft.wasm
# Without GIT_REV the host is this binary's digest; replay it in the image:
#   podman run --rm -v $PWD/out:/out --entrypoint /mangosim mangosim-raft replay /out/<...>/fail/<seed>/trace.txt
ARG GO_VERSION=1.27.3

# Bases are pinned by digest (the guest sha depends on the toolchain image); bump both together.
FROM golang:${GO_VERSION}-bookworm@sha256:e482b31b5d30c31f9e495f4b8cbdf41429b2d74955dfbcd9c0a904483d738390 AS build
ARG RAFT_MODFILE=
ARG GIT_REV=
WORKDIR /src
COPY go.mod go.sum targets/raft/modfiles/raft-*.mod targets/raft/modfiles/raft-*.sum ./
RUN go mod download
COPY . .
# -trimpath -buildvcs=false: the same tree builds the same guest wasm anywhere.
RUN set -eu; \
    mf=""; [ -n "$RAFT_MODFILE" ] && mf="-modfile=$RAFT_MODFILE"; \
    GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false $mf -o /out/raft.wasm ./raftguest; \
    CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "-X go.escoza.com/mangosim/host.BuildRev=$GIT_REV" -o /out/mangosim ./cmd/mangosim
# Bake the compile cache: wazero compiles the guest once here, not once per shard. The two
# seeds must finish client ops (-stop 10s), else the sweep counts them vacuous and exits 2.
RUN mkdir -p /out/cache /tmp/warm && \
    /out/mangosim sweep --shard sha256:0000000000000000000000000000000000000000000000000000000000000000 --seeds 1:2 --out /tmp/warm -wasm /out/raft.wasm -cache /out/cache -j 2 -stop 10s

FROM gcr.io/distroless/static-debian12@sha256:6d635b323e6ab633016668144d38e368e2894bd824500369151573225078ee03
COPY --from=build /out/mangosim /mangosim
COPY --from=build /out/raft.wasm /raft.wasm
COPY --from=build /out/cache /cache
# The licence texts of the upstream files compiled into the binary.
COPY --from=build /src/LICENSE /src/NOTICE /usr/share/doc/mangosim/
COPY --from=build /src/third_party /usr/share/doc/mangosim/third_party
ENTRYPOINT ["/mangosim", "sweep", "-wasm", "/raft.wasm", "-cache", "/cache"]
