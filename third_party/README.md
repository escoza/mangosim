# third_party: upstream licence texts for the overlay files

Files under `compat/_overlay` and `stdoverlay/_overlay` are copies or
adaptations of upstream source. This directory holds the upstream licence
texts (and NOTICE, PATENTS and LICENSE_WINDOWS files where upstream ships
them) for those files. Each text is byte for byte the file in the upstream
module (Go module cache) or, for the Go standard library, in the toolchain's
`GOROOT`. The Apache-2.0 text in `apache-2.0/` is from
<https://www.apache.org/licenses/LICENSE-2.0.txt>.

This is a record of what the files are, not legal advice.

## Files

Every file under `compat/_overlay` and `stdoverlay/_overlay` is in exactly one
of the three tables below. Paths are relative to the module root. The first table
lists the derived files that carry a `Copyright` or `SPDX` line, the second the
derived files that name an upstream file or module in their header but carry
no such line, and the third mangosim's own files and the short fragments that
`stdoverlay` splices into Go runtime files. `internal/codecheck`
(`TestThirdPartyReadme`) checks that:

- the files in the tables are exactly the files in the two overlay trees;
- a file is in the first table if and only if it has a `Copyright` or `SPDX`
  line;
- each row's licence is the licence of the directory it names, every
  directory holds a `LICENSE`, and every directory under `third_party/` is
  named by a row;
- each `NOTICE` is carried below, in the block labelled with its path;
- the Exhibit A list under "MPL-2.0 files" is exactly the `MPL-2.0` rows.

A new overlay file therefore fails the test until it is put in one of the
tables.

Where two versions of one upstream ship the same text, one directory serves
both and the versions are listed in the row. The two go-sockaddr versions
differ, so each has its own directory.

### Derived files with a copyright line

| File | Upstream module and version | Licence (SPDX) | Directory |
|---|---|---|---|
| `stdoverlay/_overlay/exec/os/exec/lp_wasm.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.3 | BSD-3-Clause | `go-stdlib` |
| `stdoverlay/_overlay/exec/os/executable_wasm.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.0, go1.27.3 | BSD-3-Clause | `go-stdlib` |
| `stdoverlay/_overlay/exec/os/pipe_wasm.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.3 | BSD-3-Clause | `go-stdlib` |
| `stdoverlay/_overlay/exec/os/wait_unimp.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.3 | BSD-3-Clause | `go-stdlib` |
| `stdoverlay/_overlay/exec/syscall/syscall_wasip1.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.3 | BSD-3-Clause | `go-stdlib` |
| `stdoverlay/_overlay/fastpath/crypto/internal/fips140/sha256/sha256block_noasm.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.3 | BSD-3-Clause | `go-stdlib` |
| `stdoverlay/_overlay/fastpath/hash/crc32/crc32_otherarch.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.3 | BSD-3-Clause | `go-stdlib` |
| `stdoverlay/_overlay/leak/os/proc.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.0 and go1.27.3 (one file in all five, plus the leak set's os.Exit hook) | BSD-3-Clause | `go-stdlib` |
| `stdoverlay/_overlay/net/net/fd_fake.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.3 | BSD-3-Clause | `go-stdlib` |
| `stdoverlay/_overlay/net/net/interface_stub.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.3 | BSD-3-Clause | `go-stdlib` |
| `stdoverlay/_overlay/net/net/net_fake.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.3 | BSD-3-Clause | `go-stdlib` |
| `stdoverlay/_overlay/net/net/sockopt_fake.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.3 | BSD-3-Clause | `go-stdlib` |
| `stdoverlay/_overlay/net/net/tcpsockopt_stub.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.3 | BSD-3-Clause | `go-stdlib` |
| `stdoverlay/_overlay/syscall/syscall/tables_wasip1.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.3 | BSD-3-Clause | `go-stdlib` |
| `compat/_overlay/github.com/boltdb/bolt@v1.3.1/bolt_wasip1.go` | github.com/boltdb/bolt v1.3.1 | MIT | `bolt` |
| `compat/_overlay/github.com/prometheus/client_golang@v1.21.0/prometheus/process_collector_not_supported.go` | github.com/prometheus/client_golang v1.21.0 (the file is v1.21.1's process_collector_not_supported.go, byte for byte below the comment; client_golang's LICENSE is byte for byte this directory's, and its NOTICE is carried below) | Apache-2.0 | `client-golang` |
| `compat/_overlay/go.etcd.io/bbolt@v1.5.0/bolt_wasip1.go` | go.etcd.io/bbolt v1.5.0 | MIT | `bbolt` |
| `compat/_overlay/go.etcd.io/bbolt@v1.4.0/bolt_wasip1.go` | go.etcd.io/bbolt v1.4.0 | MIT | `bbolt` |
| `compat/_overlay/go.etcd.io/bbolt@v1.3.12/bolt_wasip1.go` | go.etcd.io/bbolt v1.3.12 | MIT | `bbolt` |
| `compat/_overlay/github.com/cockroachdb/pebble@v1.1.5/internal/rawalloc/rawalloc_wasm.go` | github.com/cockroachdb/pebble v1.1.5 and v1.1.4-0.20250120151818-5dd133a1e6fb (one overlay directory for both) | Apache-2.0 | `apache-2.0` |
| `compat/_overlay/github.com/cockroachdb/pebble@v1.1.5/internal/manual/manual_wasm.go` | github.com/cockroachdb/pebble v1.1.5 and v1.1.4-0.20250120151818-5dd133a1e6fb (one overlay directory for both) | BSD-3-Clause | `pebble` |
| `compat/_overlay/github.com/cockroachdb/pebble@v1.1.5/vfs/default_wasip1.go` | github.com/cockroachdb/pebble v1.1.5 and v1.1.4-0.20250120151818-5dd133a1e6fb (one overlay directory for both) | BSD-3-Clause | `pebble` |
| `compat/_overlay/github.com/cockroachdb/pebble@v1.1.5/vfs/errors_wasip1.go` | github.com/cockroachdb/pebble v1.1.5 and v1.1.4-0.20250120151818-5dd133a1e6fb (one overlay directory for both) | BSD-3-Clause | `pebble` |
| `compat/_overlay/github.com/cockroachdb/pebble@v1.1.5/vfs/file_lock_wasip1.go` | github.com/cockroachdb/pebble v1.1.5 and v1.1.4-0.20250120151818-5dd133a1e6fb (one overlay directory for both) | BSD-3-Clause | `pebble` |
| `compat/_overlay/github.com/cockroachdb/pebble/v2@v2.1.7/internal/rawalloc/rawalloc_wasm.go` | github.com/cockroachdb/pebble/v2 v2.1.7 | Apache-2.0 | `apache-2.0` |
| `compat/_overlay/github.com/cockroachdb/pebble/v2@v2.1.7/vfs/default_wasip1.go` | github.com/cockroachdb/pebble/v2 v2.1.7 | BSD-3-Clause | `pebble` |
| `compat/_overlay/github.com/cockroachdb/pebble/v2@v2.1.7/vfs/errors_wasip1.go` | github.com/cockroachdb/pebble/v2 v2.1.7 | BSD-3-Clause | `pebble` |
| `compat/_overlay/github.com/cockroachdb/pebble/v2@v2.1.7/vfs/file_lock_wasip1.go` | github.com/cockroachdb/pebble/v2 v2.1.7 | BSD-3-Clause | `pebble` |
| `compat/_overlay/github.com/coreos/etcd@v3.3.27+incompatible/pkg/fileutil/lock_flock.go` | github.com/coreos/etcd v3.3.27+incompatible | Apache-2.0 | `etcd-v3.3.27` |
| `compat/_overlay/go.etcd.io/etcd/client/pkg/v3@v3.6.4/fileutil/lock_flock.go` | go.etcd.io/etcd/client/pkg/v3 v3.6.4 and v3.6.12 (one overlay directory for both) | Apache-2.0 | `etcd-client-pkg` |
| `compat/_overlay/github.com/coreos/go-systemd/v22@v22.5.0/journal/journal_wasip1.go` | github.com/coreos/go-systemd/v22 v22.5.0 | Apache-2.0 | `go-systemd` |
| `compat/_overlay/github.com/coreos/pkg@v0.0.0-20220810130054-c7d1c02cb6cf/capnslog/init_wasip1.go` | github.com/coreos/pkg v0.0.0-20220810130054-c7d1c02cb6cf | Apache-2.0 | `coreos-pkg` |
| `compat/_overlay/github.com/dgraph-io/ristretto/v2@v2.2.0/z/mmap_wasip1.go` | github.com/dgraph-io/ristretto/v2 v2.2.0 | Apache-2.0 | `ristretto` |
| `compat/_overlay/github.com/dgraph-io/ristretto@v0.0.4-0.20201205013540-bafef7527542/z/simd/search_wasip1.go` | github.com/dgraph-io/ristretto v0.0.4-0.20201205013540-bafef7527542 (the body is upstream's own pure-Go Search, as the next pseudo-version's z/simd/search.go has it, below the comment) | Apache-2.0 | `ristretto` |
| `compat/_overlay/github.com/prometheus/prometheus@v0.309.1/tsdb/fileutil/flock_wasip1.go` | github.com/prometheus/prometheus v0.309.1 | Apache-2.0 | `prometheus` |
| `compat/_overlay/github.com/prometheus/procfs@v0.10.1/fs_statfs_wasip1.go` | github.com/prometheus/procfs v0.10.1 | Apache-2.0 | `procfs` |
| `compat/_overlay/github.com/syndtr/goleveldb@v1.0.0/leveldb/storage/file_storage_wasip1.go` | github.com/syndtr/goleveldb v1.0.0 | BSD-2-Clause | `goleveldb` |
| `compat/_overlay/go.etcd.io/etcd/client/pkg/v3@v3.5.27/transport/sockopt_wasm.go` | go.etcd.io/etcd/client/pkg/v3 v3.5.27, v3.5.17 and v3.5.33 (one overlay directory for all three; the file is v3.6.4's transport/sockopt_wasm.go) | Apache-2.0 | `etcd-client-pkg` |
| `compat/_overlay/go.etcd.io/etcd/client/pkg/v3@v3.5.27/fileutil/lock_flock.go` | go.etcd.io/etcd/client/pkg/v3 v3.5.27, v3.5.17 and v3.5.33 (one overlay directory for all three) | Apache-2.0 | `etcd-client-pkg` |
| `compat/_overlay/github.com/blevesearch/mmap-go@v1.2.0/mmap_wasm.go` | github.com/blevesearch/mmap-go v1.2.0 | BSD-3-Clause | `mmap-go` |
| `compat/_overlay/github.com/blevesearch/mmap-go@v1.0.4/mmap_wasip1.go` | github.com/blevesearch/mmap-go v1.0.4, v1.0.3 and v1.0.2 (one overlay directory for all three) | BSD-3-Clause | `mmap-go` |
| `compat/_overlay/github.com/edsrzf/mmap-go@v0.0.0-20170320065105-0bce6a688712/mmap_wasip1.go` | github.com/edsrzf/mmap-go v0.0.0-20170320065105-0bce6a688712 (the signatures and the license header are upstream's, the rest is new) | BSD-3-Clause | `mmap-go` |
| `compat/_overlay/github.com/edsrzf/mmap-go@v1.0.0/mmap_wasip1.go` | github.com/edsrzf/mmap-go v1.0.0 and v1.1.0 (one overlay directory for both) | BSD-3-Clause | `mmap-go` |
| `compat/_overlay/github.com/edsrzf/mmap-go@v1.2.0/mmap_wasm.go` | github.com/edsrzf/mmap-go v1.2.0 and v1.2.1-0.20241212181136-fad1cd13edbd (one overlay directory for both) | BSD-3-Clause | `mmap-go` |
| `compat/_overlay/github.com/Azure/azure-sdk-for-go/sdk/storage/azblob@v1.8.3/internal/shared/mmf_wasip1.go` | github.com/Azure/azure-sdk-for-go/sdk/storage/azblob v1.6.4, v1.7.0, v1.8.2 and v1.8.3 (one overlay directory for all four; the declarations are `internal/shared/mmf_unix.go`'s and the body `mmf_js.go`'s) | MIT | `azblob` |
| `compat/_overlay/github.com/hashicorp/go-secure-stdlib/mlock@v0.1.3/mlock_unavail_wasip1.go` | github.com/hashicorp/go-secure-stdlib/mlock v0.1.3 (the file is upstream's `mlock_unavail.go`, byte for byte below the header and build-constraint lines — upstream's `// +build darwin nacl netbsd plan9 windows`, the platforms without Mlockall, is replaced by `//go:build wasip1`) | MPL-2.0 | `mlock` |
| `compat/_overlay/github.com/Yiling-J/theine-go@v0.6.2/internal/xruntime/xruntime.go` | github.com/Yiling-J/theine-go v0.6.2 (the file is upstream's `internal/xruntime/xruntime.go`, byte for byte below the header and build constraint — `//go:build !wasip1` is added; the file's own header is Apache-2.0 and names Yiling-J (2024) and Alexey Mayshev (2023), though the module's `LICENSE` is MIT) | Apache-2.0 | `apache-2.0` |
| `compat/_overlay/github.com/Yiling-J/theine-go@v0.6.2/internal/xruntime/xruntime_wasip1.go` | github.com/Yiling-J/theine-go v0.6.2 (mangosim's file, carrying upstream's xruntime.go header unchanged — Yiling-J (2024) and Alexey Mayshev (2023), Apache-2.0 — above the overlay comment: `CacheLineSize` 64 for wasip1 is mangosim's answer and `Parallelism` is upstream's, byte for byte (`TestReachFixGPins` compares it)) | Apache-2.0 | `apache-2.0` |
| `compat/_overlay/github.com/gofrs/flock@v0.8.1/flock_unix.go` | github.com/gofrs/flock v0.8.1 | BSD-3-Clause | `gofrs-flock` |
| `compat/_overlay/github.com/atotto/clipboard@v0.1.4/clipboard_wasip1.go` | github.com/atotto/clipboard v0.1.4 (the licence header, the `missingCommands` error and the function signatures are `clipboard_unix.go`'s, the rest is new) | BSD-3-Clause | `clipboard` |

### Derived files without a copyright line

| File | Upstream module and version | Licence (SPDX) | Directory |
|---|---|---|---|
| `compat/_overlay/github.com/hashicorp/go-sockaddr@v1.0.7/ifaddrs.go` | github.com/hashicorp/go-sockaddr v1.0.7 | MPL-2.0 | `go-sockaddr-v1.0.7` |
| `compat/_overlay/github.com/hashicorp/go-sockaddr@v1.0.7/ifaddrs_other.go` | github.com/hashicorp/go-sockaddr v1.0.7 | MPL-2.0 | `go-sockaddr-v1.0.7` |
| `compat/_overlay/github.com/hashicorp/go-sockaddr@v1.0.7/ifaddrs_wasip1.go` | github.com/hashicorp/go-sockaddr v1.0.7 | MPL-2.0 | `go-sockaddr-v1.0.7` |
| `compat/_overlay/github.com/hashicorp/go-sockaddr@v1.0.7/route_info_wasip1.go` | github.com/hashicorp/go-sockaddr v1.0.7 | MPL-2.0 | `go-sockaddr-v1.0.7` |
| `compat/_overlay/github.com/hashicorp/go-sockaddr@v1.0.0/route_info_wasip1.go` | github.com/hashicorp/go-sockaddr v1.0.0 | MPL-2.0 | `go-sockaddr-v1.0.0` |
| `compat/_overlay/github.com/bgentry/speakeasy@v0.1.0/speakeasy_wasip1.go` | github.com/bgentry/speakeasy v0.1.0 and v0.2.0 | MIT | `speakeasy` |
| `compat/_overlay/github.com/bgentry/speakeasy@v0.2.0/speakeasy_wasip1.go` | github.com/bgentry/speakeasy v0.1.0 and v0.2.0 | MIT | `speakeasy` |
| `compat/_overlay/github.com/go-kit/log@v0.2.1/term/terminal_wasip1.go` | github.com/go-kit/log v0.2.1 | MIT | `go-kit-log` |
| `compat/_overlay/github.com/cheggaaa/pb/v3@v3.0.8/termutil/term_wasip1.go` | github.com/cheggaaa/pb/v3 v3.0.8 (mirrors term_appengine.go) | MIT | `pb` |
| `compat/_overlay/github.com/moby/sys/user@v0.4.0/lookup_wasip1.go` | github.com/moby/sys/user v0.4.0 and v0.4.1 (its LICENSE is the Apache-2.0 text, byte for byte `apache-2.0/LICENSE`) | Apache-2.0 | `apache-2.0` |
| `compat/_overlay/github.com/sirupsen/logrus@v1.4.0/terminal_check_wasip1.go` | github.com/sirupsen/logrus v1.4.0 and v1.9.3 | MIT | `logrus` |
| `compat/_overlay/github.com/sirupsen/logrus@v1.9.3/terminal_check_wasip1.go` | github.com/sirupsen/logrus v1.4.0 and v1.9.3 | MIT | `logrus` |
| `compat/_overlay/github.com/charmbracelet/bubbletea@v1.3.11/signals_wasip1.go` | github.com/charmbracelet/bubbletea v1.3.11 (the shape is `signals_windows.go`'s) | MIT | `bubbletea` |
| `compat/_overlay/github.com/charmbracelet/bubbletea@v1.3.11/tty_wasip1.go` | github.com/charmbracelet/bubbletea v1.3.11 (`initInput` and `openInputTTY` are `tty_unix.go`'s, the suspend pair `tty_windows.go`'s) | MIT | `bubbletea` |
| `compat/_overlay/github.com/muesli/termenv@v0.11.0/termenv_wasip1.go` | github.com/muesli/termenv v0.11.0 (`termenv_js.go`, byte for byte below the constraint) | MIT | `termenv` |
| `compat/_overlay/github.com/muesli/termenv@v0.15.2/termenv_wasip1.go` | github.com/muesli/termenv v0.15.2 (`ColorProfile` is `termenv_unix.go`'s, the rest `termenv_other.go`'s) | MIT | `termenv` |
| `compat/_overlay/github.com/muesli/termenv@v0.16.0/termenv_wasip1.go` | github.com/muesli/termenv v0.16.0 (`ColorProfile` is `termenv_unix.go`'s, the rest `termenv_other.go`'s) | MIT | `termenv` |
| `compat/_overlay/golang.org/x/sys@any/unix/mangosim_wasip1.go` | golang.org/x/sys v0.50.0 (mangosim's own file, written for that module path) | BSD-3-Clause | `x-sys` |
| `stdoverlay/_overlay/syscall/syscall/fs_wasip1.go` | Go standard library go1.24.4, go1.25.0, go1.26.10, go1.27.0, go1.27.3 (fragment: upstream's type Stat_t from syscall/fs_wasip1.go plus Rdev; not a file) | BSD-3-Clause | `go-stdlib` |
| `compat/_overlay/github.com/adrg/xdg@v0.4.0/paths_wasip1.go` | github.com/adrg/xdg v0.4.0 (the file is upstream's `paths_unix.go`, byte for byte below the header and build-constraint lines; upstream's constraint is replaced by `//go:build wasip1`) | MIT | `xdg` |
| `compat/_overlay/github.com/adrg/xdg@v0.4.0/internal/pathutil/pathutil_wasip1.go` | github.com/adrg/xdg v0.4.0 (the file is upstream's `internal/pathutil/pathutil_unix.go`, byte for byte below the header and build-constraint lines; upstream's constraint is replaced by `//go:build wasip1`) | MIT | `xdg` |

### mangosim's own files

| File | What it is |
|---|---|
| `compat/_overlay/github.com/boltdb/bolt@v1.3.1/bolt_wasm.go` | not an upstream file: bolt's per-arch sizes for wasm |
| `compat/_overlay/github.com/cockroachdb/pebble/v2@v2.1.7/vfs/disk_usage_wasip1.go` | mangosim's own code: GetDiskUsage for wasip1 |
| `compat/_overlay/github.com/cockroachdb/pebble@v1.1.5/vfs/disk_usage_wasip1.go` | mangosim's own code: the v2.1.7 file (GetDiskUsage for wasip1) |
| `compat/_overlay/github.com/dgraph-io/ristretto/v2@v2.2.0/z/rtutil.s` | replaces upstream's empty rtutil.s |
| `compat/_overlay/go.etcd.io/bbolt@v1.5.0/internal/common/bolt_wasm.go` | not an upstream file: bbolt's per-arch sizes for wasm |
| `compat/_overlay/go.etcd.io/bbolt@v1.4.0/bolt_wasm.go` | not an upstream file: bbolt's per-arch sizes for wasm, at the package root as v1.4.0 has them |
| `compat/_overlay/go.etcd.io/bbolt@v1.3.12/bolt_wasm.go` | not an upstream file: bolt's per-arch sizes for wasm, at the package root as v1.3.12 has them |
| `compat/_overlay/github.com/cloudfoundry/gosigar@v1.3.6/sigar_wasip1.go` | mangosim's own code: the seven methods the untagged files call return gosigar's `ErrNotImplemented`, as `sigar_windows.go` does for a platform with no sigar backend (upstream ships no such stub) |
| `stdoverlay/_overlay/cleanup/testing/mangosim_cleanup_other.go` | added to package testing by the cleanup set |
| `stdoverlay/_overlay/cleanup/testing/mangosim_cleanup_wasip1.go` | added to package testing by the cleanup set |
| `stdoverlay/_overlay/cleanup/testing/testing.go` | fragment the cleanup set puts over the TempDir cleanup closure of testing/testing.go; not a file |
| `stdoverlay/_overlay/leak/runtime/mangosim_leak_other.go` | added to package runtime by the leak set |
| `stdoverlay/_overlay/leak/runtime/mangosim_leak_wasip1.go` | added to package runtime by the leak set |
| `stdoverlay/_overlay/sched/runtime/mangosim_sched_other.go` | added to package runtime by the sched set |
| `stdoverlay/_overlay/sched/runtime/mangosim_sched_wasip1.go` | added to package runtime by the sched set |
| `stdoverlay/_overlay/sched/runtime/proc.go` | fragment the sched set splices into runqget; not a file |
| `stdoverlay/_overlay/syscall/runtime/runtime.go` | fragment that replaces syscall_Getpagesize; not a file |
| `stdoverlay/_overlay/syscall/syscall/mangosim_wasip1.go` | added to package syscall by the syscall set |
| `stdoverlay/_overlay/yield/runtime/chan.go` | one-line fragment the yield set inserts; not a file |
| `stdoverlay/_overlay/yield/runtime/mangosim_yield.go` | added to package runtime by the yield set |
| `stdoverlay/_overlay/yield/runtime/mangosim_yield_other.go` | added to package runtime by the yield set |
| `stdoverlay/_overlay/yield/runtime/mangosim_yield_wasip1.go` | added to package runtime by the yield set |
| `stdoverlay/_overlay/yield/runtime/select.go` | one-line fragment the yield set inserts; not a file |
| `stdoverlay/_overlay/yield/sync/mangosim_yield.go` | added to package sync by the yield set |
| `stdoverlay/_overlay/yield/sync/mutex.go` | one-line fragment the yield set inserts; not a file |
| `stdoverlay/_overlay/yield/sync/rwmutex.go` | one-line fragment the yield set inserts; not a file |
| `stdoverlay/_overlay/yield/time/mangosim_yield.go` | added to package time by the yield set |
| `stdoverlay/_overlay/yield/time/time.go` | one-line fragment the yield set inserts; not a file |

Directory contents (all upstream files, unchanged): `go-stdlib` and `x-sys`
hold `LICENSE` and `PATENTS`; `speakeasy` holds `LICENSE` and
`LICENSE_WINDOWS`; `etcd-v3.3.27`, `go-systemd`, `coreos-pkg`, `procfs`, `prometheus`
and `client-golang` hold `LICENSE` and `NOTICE`; the others (`pb`, `mmap-go`, `mlock`,
`xdg`, `clipboard`, `bubbletea` and `termenv` among them) hold `LICENSE`
only. moby/sys/user's LICENSE is the Apache-2.0 text itself, so its row names
`apache-2.0`; azblob's `LICENSE` is the module's `LICENSE.txt` (the module ships no
file named LICENSE). prometheus/prometheus's
LICENSE is procfs's text; its NOTICE is its own, so it has its own directory.
client_golang's LICENSE is byte for byte prometheus's text, but its NOTICE is its
own, so it has its own directory too. `go-stdlib`'s
texts are identical in go1.24.4, go1.25.0, go1.26.10 and go1.27.3. pebble's
`rawalloc` is Apache-2.0 but upstream ships no Apache text, so those files point
to `apache-2.0/LICENSE`.

## NOTICE texts

Apache-2.0 §4(d) asks for the NOTICE text of the upstream work to be carried
along. Each block below is the upstream NOTICE file unchanged.

etcd v3.3.27 (`etcd-v3.3.27/NOTICE`):

```
CoreOS Project
Copyright 2014 CoreOS, Inc

This product includes software developed at CoreOS, Inc.
(http://www.coreos.com/).
```

go-systemd v22.5.0 (`go-systemd/NOTICE`; the upstream file says 2018):

```
CoreOS Project
Copyright 2018 CoreOS, Inc

This product includes software developed at CoreOS, Inc.
(http://www.coreos.com/).
```

coreos/pkg (`coreos-pkg/NOTICE`):

```
CoreOS Project
Copyright 2014 CoreOS, Inc

This product includes software developed at CoreOS, Inc.
(http://www.coreos.com/).
```

prometheus/procfs v0.10.1 (`procfs/NOTICE`):

```
procfs provides functions to retrieve system, kernel and process
metrics from the pseudo-filesystem proc.

Copyright 2014-2015 The Prometheus Authors

This product includes software developed at
SoundCloud Ltd. (http://soundcloud.com/).
```

prometheus/prometheus v0.309.1 (`prometheus/NOTICE`):

```
The Prometheus systems and service monitoring server
Copyright 2012-2015 The Prometheus Authors

This product includes software developed at
SoundCloud Ltd. (https://soundcloud.com/).


The following components are included in this product:

Bootstrap
https://getbootstrap.com
Copyright 2011-2014 Twitter, Inc.
Licensed under the MIT License

bootstrap3-typeahead.js
https://github.com/bassjobsen/Bootstrap-3-Typeahead
Original written by @mdo and @fat
Copyright 2014 Bass Jobsen @bassjobsen
Licensed under the Apache License, Version 2.0

fuzzy
https://github.com/mattyork/fuzzy
Original written by @mattyork
Copyright 2012 Matt York
Licensed under the MIT License

bootstrap-datetimepicker.js
https://github.com/Eonasdan/bootstrap-datetimepicker
Copyright 2015 Jonathan Peterson (@Eonasdan)
Licensed under the MIT License

moment.js
https://github.com/moment/moment/
Copyright JS Foundation and other contributors
Licensed under the MIT License

Rickshaw
https://github.com/shutterstock/rickshaw
Copyright 2011-2014 by Shutterstock Images, LLC
See https://github.com/shutterstock/rickshaw/blob/master/LICENSE for license details

mustache.js
https://github.com/janl/mustache.js
Copyright 2009 Chris Wanstrath (Ruby)
Copyright 2010-2014 Jan Lehnardt (JavaScript)
Copyright 2010-2015 The mustache.js community
Licensed under the MIT License

jQuery
https://jquery.org
Copyright jQuery Foundation and other contributors
Licensed under the MIT License

Protocol Buffers for Go with Gadgets
https://github.com/gogo/protobuf/
Copyright (c) 2013, The GoGo Authors.
See source code for license details.

Go support for leveled logs, analogous to
https://code.google.com/p/google-glog/
Copyright 2013 Google Inc.
Licensed under the Apache License, Version 2.0

Support for streaming Protocol Buffer messages for the Go language (golang).
https://github.com/matttproud/golang_protobuf_extensions
Copyright 2013 Matt T. Proud
Licensed under the Apache License, Version 2.0

DNS library in Go
https://miek.nl/2014/august/16/go-dns-package/
Copyright 2009 The Go Authors, 2011 Miek Gieben
See https://github.com/miekg/dns/blob/master/LICENSE for license details.

LevelDB key/value database in Go
https://github.com/syndtr/goleveldb
Copyright 2012 Suryandaru Triandana
See https://github.com/syndtr/goleveldb/blob/master/LICENSE for license details.

gosnappy - a fork of code.google.com/p/snappy-go
https://github.com/syndtr/gosnappy
Copyright 2011 The Snappy-Go Authors
See https://github.com/syndtr/gosnappy/blob/master/LICENSE for license details.

go-zookeeper - Native ZooKeeper client for Go
https://github.com/samuel/go-zookeeper
Copyright (c) 2013, Samuel Stauffer <samuel@descolada.com>
See https://github.com/samuel/go-zookeeper/blob/master/LICENSE for license details.

Time series compression algorithm from Facebook's Gorilla paper
https://github.com/dgryski/go-tsz
Copyright (c) 2015,2016 Damian Gryski <damian@gryski.com>
See https://github.com/dgryski/go-tsz/blob/master/LICENSE for license details.

The Go programming language
https://go.dev/
Copyright (c) 2009 The Go Authors
See https://go.dev/LICENSE for license details.

The Codicon icon font from Microsoft
https://github.com/microsoft/vscode-codicons
Copyright (c) Microsoft Corporation and other contributors
See https://github.com/microsoft/vscode-codicons/blob/main/LICENSE for license details.

Mantine UI
https://github.com/mantinedev/mantine
Copyright (c) 2021 Vitaly Rtishchev
See https://github.com/mantinedev/mantine/blob/master/LICENSE for license details.

We also use code from a large number of npm packages. For details, see:
- https://github.com/prometheus/prometheus/blob/main/web/ui/react-app/package.json
- https://github.com/prometheus/prometheus/blob/main/web/ui/react-app/package-lock.json
- The individual package licenses as copied from the node_modules directory can be found in
  the npm_licenses.tar.bz2 archive in release tarballs and Docker images.
```

github.com/prometheus/client_golang v1.21.0 (`client-golang/NOTICE`):

```
Prometheus instrumentation library for Go applications
Copyright 2012-2015 The Prometheus Authors

This product includes software developed at
SoundCloud Ltd. (http://soundcloud.com/).


The following components are included in this product:

perks - a fork of https://github.com/bmizerany/perks
https://github.com/beorn7/perks
Copyright 2013-2015 Blake Mizerany, Björn Rabenstein
See https://github.com/beorn7/perks/blob/master/README.md for license details.

Go support for Protocol Buffers - Google's data interchange format
http://github.com/golang/protobuf/
Copyright 2010 The Go Authors
See source code for license details.
```

## MPL-2.0 files

The go-sockaddr and go-secure-stdlib/mlock overlay files are Mozilla Public
License 2.0 Source Code Form. The licence text is `go-sockaddr-v1.0.7/LICENSE`,
`go-sockaddr-v1.0.0/LICENSE` and `mlock/LICENSE`.
Exhibit A notice for these files:

> This Source Code Form is subject to the terms of the Mozilla Public License,
> v. 2.0. If a copy of the MPL was not distributed with this file, You can
> obtain one at https://mozilla.org/MPL/2.0/.

It covers:

- `compat/_overlay/github.com/hashicorp/go-sockaddr@v1.0.7/ifaddrs.go`
- `compat/_overlay/github.com/hashicorp/go-sockaddr@v1.0.7/ifaddrs_other.go`
- `compat/_overlay/github.com/hashicorp/go-sockaddr@v1.0.7/ifaddrs_wasip1.go`
- `compat/_overlay/github.com/hashicorp/go-sockaddr@v1.0.7/route_info_wasip1.go`
- `compat/_overlay/github.com/hashicorp/go-sockaddr@v1.0.0/route_info_wasip1.go`
- `compat/_overlay/github.com/hashicorp/go-secure-stdlib/mlock@v0.1.3/mlock_unavail_wasip1.go`

These files stay under MPL-2.0. The rest of the repository is not covered by it.

## Change notices (Apache-2.0 §4(b))

Apache-2.0 §4(b) asks that modified files carry a prominent notice that they
were changed. A modified file here carries one only if its header says so. Each
Apache-2.0-derived file in the first table starts with a "mangosim build
overlay" comment that names the change. Whether each of those comments is
prominent enough for §4(b) is not settled; see Follow-ups. The overlay files
are not edited for this: a comment change shifts guest line tables and the
pins (code rule H3).

## Follow-ups

- Decide whether the "mangosim build overlay" header of each Apache-2.0-derived
  file is a sufficiently prominent §4(b) change notice. If any file needs a
  fuller notice, add it together with the pin and line-table updates, not here.
- The fragments in the third table (`proc.go`, `runtime.go` and the `yield`
  one-liners) carry Go runtime file names but hold only mangosim's lines.
  Say so in the public NOTICE if they are judged to need an attribution.
