# compat: building third-party modules for wasip1 with an overlay

Status: pilot spec (Code of Code section D, an experiment). Read this before
changing `compat.go`, `prepare.go` or an entry of `Modules`; update it in the
same PR as any behaviour change. The per-entry provenance and diffs against
upstream stay in `X7.md` (see Entries below).

## Purpose

Make a third-party module that does not build for `GOOS=wasip1` build under
mangosim, without forking it: `go build -overlay` plus a generated modfile. Each
supported module version has edits pinned to the exact upstream bytes (a
different upstream file is refused, never silently mis-patched). The module
under test gets the overlay of the entry for its path the same way, when a
structural check shows the tree is the one the entry was written for; it is
never copied, never given a replace directive, and no file of it changes on
disk. `Prepare*` is what `mangosim build` / `mangosim exec` call; it must never
fail a build that works without it, and must say why a package still fails
(`Explain`).

## Interface

- `Modules []Module`: the table of supported modules. An entry has `Path`,
  `Version`, and any of `Add` (new files from `_overlay/<path>@<version>/`),
  `Retag` (append `&& !wasip1` to a constraint, `Retag.SHA256` pinning the
  upstream file; on a file with no constraint at all — an untagged assembly
  file — `Retag.Line` is empty and the constraint `//go:build !wasip1` is
  prepended instead), `Replace` (a whole upstream file swapped, sha256-pinned),
  `Pin` (upstream files an `Add` file copies), `Share` (reuse another
  version's `_overlay` directory), and for X7 `Kind`, `Census`, `Note`.
  `AnyVersion` + `Guard` make an entry that copies nothing from upstream and
  applies at every version whose module directory passes the guard
  (`NoWasip1Files`, used by the `golang.org/x/sys` entry; a `Guard` reads
  the build's `-tags`, as the go command does when it picks a package's files).
- `Resolve(goCmd, dir, modfile)`: the supported modules of the build list with
  their module-cache directories; an unknown version of a known module is an
  error (strict, the X2 behaviour). The non-strict `resolve` reports
  `[]Skipped` instead. Both are taken over the module in dir as the go
  command builds it: a vendor tree only when the go command reads one (a
  `vendor/modules.txt`, no go.work in effect, and `-mod` unset or `vendor`,
  read as the go command reads GOFLAGS); with a go.work the workspace is set
  aside only when that builds the same program (invariant 3a). The build
  list is read with `go list -m all`; when that command fails, resolve reads
  the modules from the packages the build needs instead (invariant 11), and
  `PkgsMods` reports which way that is and what the second one finds, for a
  caller that keys a cache on it
  (`PkgMod`: path, version, replacement path and version — no directory, a
  module cache path being absolute).
- `Write` / `WriteGuest` / `Prepare` / `PrepareAt` / `PrepareGuest`: write
  `mod/<module>@<version>/` (pristine copies), `files/` (our versions),
  `overlay.json` and `mangosim.mod`/`mangosim.sum` under `out`, and return a `Build`
  (`Overlay`, `Modfile`). `Prepare*` return a `Prep` (`Build`, `Applied`,
  `Skipped`, `Note`, `List`, `MainOverlay`); `Prep.Flags()` gives the go build flags;
  `Prep.Explain(pkg)` explains a failing package. A `Scope` carries the
  build's `-tags` (and package patterns) into `Scope.Prepare`,
  `Scope.PrepareGuest`, `Scope.PrepareAt` and `Scope.CheckWorkspace` (which runs
  the workspace set-aside proof without writing an overlay, returning `""` when
  agreed or outside workspace mode and `Prep.Note` otherwise); without a `Scope` the `-tags`
  of the caller's GOFLAGS are read, quoted and `--tags` alike (GOFLAGS is
  split as the go command splits it). A `-tags` value is split as the go
  command's `tagsFlag` splits it: at commas, or at white space when the value
  has a space or a single quote (go 1.12's `-tags 'a b'` spelling). The
  `Scope`'s patterns are also what the second way of reading a build list
  takes the build's modules from (invariant 11).
- The module under test: `MainOverlay` (`Path`, `Matched`, `Files`,
  `Pins`) and its `OverlayFile` (`Action`, `Path`) are plain records of the
  overlay applied in place to the main module through `-overlay` (in
  `Prep.MainOverlay`, `source.json` and the exec report); `Known(path)` says
  whether `Modules` has an entry for the path; `MainFingerprint(dir, path, tags)`
  hashes what the structural check reads in the module, for the `mangosim env`
  cache key; `FormatOverlayFiles` prints the files as
  `<action> <path>, ...`.
- Layouts (`copies`, `virtual`, `vendored`): copies under `out` (every go
  command works, the binary depends on `out`); `VirtualRoot`
  (`/mangosim-compat-virtual`), for a guest's `go build`, whose bytes do not
  depend on `out` (only go build/list can use it); vendored (edit the vendor
  tree in place, no modfile).
- `MergeOverlays(out, in...)`: union of overlay JSON files; the same file
  replaced two different ways is an error.
- `SourcesHash()`, `KeyFormat` and `WorkspaceFiles(goCmd, dir)`: the cache-key
  parts for the `mangosim env` compat directory (`cmd/mangosim/env_compat.go`).
  `WorkspaceFiles` lists the files of an active `go.work` workspace that decide
  a build, absolute and sorted (`go.work`, `go.work.sum` when present, and each
  used module's `go.mod` and `go.sum` when present, from `go list -m`), or nil
  outside workspace mode.

## Invariants

1. **A pinned edit checks its upstream first.** `Retag`, `Replace` and `Pin`
   compare the sha256 of the upstream file (and, for Retag, its constraint
   line) and refuse a mismatch instead of patching; `Prepare` reports it in
   `Prep.Note` and the build goes on without the overlay. Tests:
   `TestX7PinMismatchRefused`, `TestX7UnpinnedVersionRefused`,
   `TestRistrettoPinMismatchRefused` (each of an entry's two Replace pins),
   `TestRistrettoSimdEntry` (each Retag of the v0.x simd entry refuses a wrong
   upstream file, and each retag dropped fails the guest build, the two
   `z/simd` ones the copies build too),
   `TestPebblePinMismatchRefused` (each Pin and Retag of the pebble and
   procfs entries), `TestReachFixBEntries` (each Pin and Retag of the bbolt
   v1.3.12/v1.4.0, pebble v1 and v2.1.4 and prometheus entries),
   `TestReachFixCEntries` (each Pin, Replace and Retag of the etcd client/pkg
   v3.5 (three releases), bbolt v1.3.10, pb, mmap-go, goleveldb and
   moby/sys/user entries), `TestReachFixDEntries` (goleveldb at seaweedfs's
   version, moby/sys/user at v0.4.1), `TestReachFixEEntries` and `TestAzblobPin` (azblob at its four
   pinned releases, naming `internal/shared/mmf_unix.go` and its sha
   independently of `Modules`), `TestReachFixFEntries` (the mlock, adrg/xdg
   and client_golang entries: every pin refuses a wrong upstream file),
   `TestReachFixGEntries` and `TestReachFixGPins` (the gosigar and
   theine-go entries: the theine-go replace refuses a wrong upstream file and
   names `internal/xruntime/xruntime.go` at its sha independently of
   `Modules`; gosigar copies nothing and has no pin), and
   `TestCompatVersionsEntries` (the 2026-12-15 version lines, etcd client/pkg
   v3.7.3, go-systemd v22.7.0 and bbolt v1.5.1, v1.4.1, v1.4.2 and v1.4.3:
   each applies in both layouts at the bytes its mirror entry pins, and every
   pin, replace and retag refuses a wrong upstream file).
2. **Strict `Resolve`, lenient `Prepare`.** An unsupported version of a known
   module is an error from `Resolve`/`Write`, and a `Skipped` entry (with
   `Supported`, `Target`, `Main`, `Note`) from `Prepare*`. A main module whose
   entry's structural check fails is `Skipped` (with `Main` and the reason in
   `Note`) in both, never an error. `Prepare` never fails the build and never
   touches the module's go.mod or go.sum. Tests:
   `TestX7UnpinnedVersionRefused`, `TestX7ReplacedModuleNotOverlaid`,
   `TestX7ReplacedX2ModuleRefused`, `TestX7ForkVersionNotOverlaid`,
   `TestExplain`, `TestMainOverlaySkips`.
3. **A module the build list replaces is overlaid only as the upstream
   module it is replaced with.** A `replace` by the same module at another
   version gets the entry of the replacement's version (`replacedBy`), its
   pins checked against the replacement's bytes, and the overlay's own
   replace names the version the build list selects so that it outranks the
   directive; the same holds in a vendor tree (`vendor/modules.txt`). A
   `replace` by a local directory is overlaid in place through `-overlay`
   (recorded in `Prep.DirOverlays`) when `dirReplaced` proves the directory's
   `go.mod` declares the replaced module path and `treeMatch` matches a
   covered version (or in a vendor tree, `treeMatch` on the vendored files);
   otherwise it is `Skipped` with a reason naming the module, the replace
   directive and the workaround. A replace by another module (a fork) or by
   a version without an entry are `Skipped`, and `Prep.Warn` names the
   module, the selected version and the replacement (the entry of the
   selected version is never put on the replacement's source; the module
   under test is invariant 3b). Only an unoverlaid replace to a directory by
   absolute path gets a virtual mapping in the guest layout (an overlaid
   directory replace is mapped under `mod/` in the virtual layout). Tests:
   the three `TestX7Replaced*`/`TestX7Fork*` above,
   `TestReplacedByEntryVersionApplies`, `TestReplacedWithoutEntryWarns`,
   `TestVendorReplaced`, `TestDirReplaceApplies`, `TestDirReplaceRefused`,
   `TestDirReplaceAnyVersion`, `TestVendorDirReplace`,
   `TestAbsoluteReplaceSameBytes`, `TestMainOverlayFork`.
3a. **A go.work is set aside only when that builds the same program.** In
   workspace mode `-modfile` is refused, so `Prepare` builds with
   `GOWORK=off` (`Prep.Env`, `Prep.Workspace`, a one-line `Prep.Warn`)
   only when, for the build the flags are for (`Scope`: its package
   patterns and `-tags`, plus the user's GOFLAGS, for wasip1), every module
   providing one of its packages (in either mode) resolves to the same
   version, replacement or directory with and without the workspace (a
   module in one build list only does not), the patterns match the same
   packages in both modes (`all` matches every package of every workspace
   module with the go.work, only those the module imports without it),
   every package of the patterns has the same `DefaultGODEBUG` (which the go.work's `go` and `godebug`
   lines set in workspace mode), and `go env GOVERSION` is the same
   (`workOff`). Otherwise, or when a go command fails, nothing is applied,
   `Prep.Note` says why, and `Prep.Warn` does too if the workspace has a
   module compat knows. `mangosim build` passes its `-tags` and packages as
   the `Scope`, and `mangosim env` sets a `go.work` aside with `GOWORK=off`
   through `Scope.PrepareAt` (scope `./...` of the module, hashing
   `WorkspaceFiles` into its cache key and `source.json`, re-running
   `Scope.CheckWorkspace` on every eval including cache hits so a cached
   set-aside is reused only when the proof still agrees, and exporting
   `MANGOSIM_ENV_USER_GOWORK` to restore the caller's `GOWORK` on re-eval).
   Tests: `TestWorkspaceSetAside` (which also compares
   `DefaultGODEBUG` with the go.work and with the overlay),
   `TestWorkspaceNotSetAside`, `TestWorkspaceBuildScope`,
   `TestWorkspaceToolchainDiffers`, `TestWorkspaceFiles`,
   `TestCheckWorkspace`, `TestBuildCompatWorkspace`, and in `cmd/mangosim`,
   `TestEnvCompatWorkspaceSetAside`, `TestEnvCompatWorkspaceRefused`,
   `TestEnvCompatWorkspaceKey`, `TestEnvCompatWorkspaceCacheReproves`,
   `TestEnvCompatVendorGoworkOff`, `TestEnvCompatWorkspaceGoEnvModMod`,
   `TestEnvReevalWorkspace` and `TestEnvWorkspaceApplied`. The package
   set is not only the upstream import graph: a module that the overlay of a
   used module imports counts as used (invariant 3d), so a go.work that
   replaces `golang.org/x/sys` is not set aside for mmap-go, whose overlay
   file imports it. Tests: `TestOverlayImportsNeedTheirOverlay`; a vendor
   directory in a module of the workspace is not read (the go command reads
   none in workspace mode): `TestWorkspaceVendorTreeIsNotVendorMode`. Outside
   a workspace the vendor layout is taken only where the go command takes it
   (`--mod=mod`, `'-mod=mod'` and `-mod=readonly` build from the module
   graph): `TestVendorModeReadsGOFLAGS`. A fork whose directory is not one
   of the go.work's modules is in workspace mode as far as the go command is
   concerned (it refuses to build there), and compat overlays nothing:
   `TestForkBesideGoWorkIsNotOverlaid`. `workOff`, `WorkspaceFiles` and
   `resolve` run their `go` commands with `PWD` set to the module directory
   (`dirEnv`), so a workspace or module reached through a symlink is checked,
   listed and resolved under the go command's spelling; `workOff` compares
   directory sources canonically (`sameSource`, `os.SameFile`) so a symlinked
   spelling in `go.work` or `go.mod` matches its target while distinct or
   missing directories fail closed: `TestWorkspaceSymlinkGuards`,
   `TestWorkspaceFilesAndCheckSymlink`, `TestSameSource`.
3b. **The module under test is overlaid only as its entry was written for it,
   in place.** For the main module of a build list (no version to pin, in the
   user's tree) `mainMatch` runs `mainCheck` on every entry of `Modules` for
   its path, and fails closed: an `AnyVersion` entry needs a `Guard` that
   holds, a pinned one at least one of `Pin`, `Replace`, `Retag`; every
   `Pin`, `Replace` and `Retag` file must be there as a regular file with the
   entry's sha256, and a `Retag` file must still carry its constraint line
   (for an untagged one, `Line` empty: none at all) and
   build for wasip1 (`go/build`); every `Add` file must be absent while its
   package directory is there, declares the overlay file's package, and has no
   file that builds for wasip1 (other than one the entry itself retags or
   replaces) in another package or declaring what the overlay file declares
   (`go/parser`; an unreadable or unparseable file is a failure). The files
   of the package the check reads are those of the overlay file's test-ness
   and those go test compiles with them: an internal test file beside a
   non-test overlay file, a non-test file beside a test overlay file (an
   external test file is another package; of the other test-ness a file the
   go command leaves out of the wasip1 build is not read). The check reads
   the build's `-tags` as the go command does: a file behind
   `//go:build customlock` is of the build with `-tags customlock`, and its
   declarations collide then. Exactly one
   entry must pass: several that pass with the same overlay are one, several
   with different ones are refused. A matched entry is overlaid through
   `-overlay` only, where the module is, in every layout: no copy, no virtual
   mapping, no replace directive, no modfile when it is alone, and its
   `_test.go` retags are always written. Nothing on disk changes, and
   `Prep.MainOverlay` records the files; a refusal is `Skipped` with `Main`
   and the first failing check of the closest entry in `Note`, and
   `Prep.Warn` has a line either way. A fork under its own module path is not
   a module compat knows and gets nothing. Tests: `TestMainOverlayApplies`
   (a byte-for-byte snapshot of the module before and after),
   `TestMainOverlaySkips` (every check), `TestMainOverlaySeveralEntries`,
   `TestMainOverlayAnyVersion`, `TestMainOverlayFork`,
   `TestMainOverlayRealModules` (bbolt v1.5.0 and goleveldb as the module
   under test), `TestMainOverlayTestFileCollisions` (each direction, with
   the controls), `TestMainOverlayReadsTags` (a Scope's tags, GOFLAGS' tags,
   both together, an any-version guard's), and `TestMainOverlaySymlink`
   (every in-place overlay key uses the go command's path spelling, both when
   the module directory itself is a symlink and when a symlink is in the middle
   of the path).
3c. **`MainFingerprint` reads what the check reads.** It is stable, empty for
   a module without an entry, and changes with any file the structural check
   looks at (the pinned files, the `Add` targets, every file of an `Add`
   package that builds for wasip1 or fails to parse, the internal test files
   of an `Add` package, the build's `-tags`, and for an `AnyVersion` entry
   the verdict of its guard) and with nothing else, so a cache keyed on it
   never serves an overlay the check would now refuse. The module path it is
   keyed on is the one the go command reads in the modfile. The `mangosim env`
   key also covers the build's `-tags` and `-mod` directly (as one `Settings`
   value carried with the build), because a dependency's `AnyVersion` guard
   reads the tags even when the module under test has no entry (mmap-go's
   overlay applies only where the x/sys guard holds). Tests:
   `TestMainFingerprint`; in `cmd/mangosim`,
   `TestEnvMainOverlayModfileModuleForms`, `TestEnvMainOverlayCacheInvalidation`
   and `TestEnvCompatKeyReadsGOFLAGSTags`.
3d. **An overlay that imports a module compat has an entry for is applied
   only with that module's overlay.** The `Add` and `Replace` files of an
   entry import packages (`overlayImports`); when one is of a module of
   `Modules` whose own entry is not applied in the same build (replaced by a
   directory or a fork, at a version without an entry, its guard refusing,
   absent from the vendor tree), the entry is `Skipped` with a note naming
   the module and why its overlay is not applied, in both layouts, and again
   while that leaves another entry without a module its overlay imports
   (`withoutUnmet`); strict `Resolve` makes it an error. A module's overlay
   that imports one of its own packages is met by its own entry, which is in
   the found set before its imports are checked (bbolt's `bolt_wasip1.go`
   imports `go.etcd.io/bbolt/errors`). Upstream's own imports of that module
   stay what they are: only the overlay's are refused. Tests:
   `TestOverlayImportsNeedTheirOverlay`, `TestMainOverlayVendorSelfImport`,
   `TestWithoutUnmetFixpoint`.
4. **The guest layout is path independent.** For `PrepareGuest`/`WriteGuest`,
   the same build list gives the same guest bytes for any `out`, checkout path
   and module cache location (the paths the guest records are under
   `VirtualRoot`; `VirtualRoot` existing on disk is an error). Tests:
   `TestGuestSameBytesForAnyOverlayDir`, `TestAbsoluteReplaceSameBytes`,
   `TestXsysGuestSameBytes`, `TestAnyVersionGuestSameBytes`.
5. **Upstream bytes are never edited except in a vendor tree.** The build
   sees pristine copies (module cache untouched); every edit goes through the
   overlay. The vendored layout edits the vendor tree's own files in place and
   writes no modfile. Tests: `TestX7Vendor`, `TestAnyVersionVendor`,
   `TestXsysVendor`, `TestReachFixBEntries` (the pebble/v2 v2.1.4 and
   prometheus v0.309.1 entries, which inngest and cortex build from a vendor
   tree), `TestReachFixCEntries` (the etcd client/pkg v3.5.17 entry, which
   cortex builds from a vendor tree).
5a. **A vendor tree drops only what it does not compile.** `go mod vendor`
   leaves out the packages nothing imports, so an entry's `Add`, `Pin`,
   `Replace` or `Retag` file whose directory does not exist in the vendored
   module is dropped (`vendoredPart`), and an entry left with no file is
   `Skipped` with a `Note` that names the module and says "not vendored";
   the other entries still apply. A missing file in a directory that exists,
   and a file with other bytes than its pin, still refuse the overlay as in
   invariant 1. The module-cache layouts drop nothing. Tests:
   `TestVendorPrunedPackage`, `TestVendoredPartCounts`,
   `TestVendorPrunedKeepsFailClosed`, `TestModCacheDropsNothing`,
   `TestVendorPrunedGoKitLog`.
6. **An `AnyVersion` entry applies only when its guard holds.** The guard
   (`NoWasip1Files`) fails closed: an unreadable or unparseable upstream
   file, a missing directory, or an upstream file that builds for wasip1 and is
   not in `allow` skips the entry with the reason in `Skipped.Note`. A pinned
   entry for the same path and version outranks an any-version one; two
   any-version entries for one path are an error. Tests:
   `TestAnyVersionGuardRealXsys`, `TestAnyVersionGuardPlanted`,
   `TestAnyVersionGuardAllowlist`, `TestAnyVersionGuardFailsClosed`,
   `TestAnyVersionGuardSkips`, `TestAnyVersionPinnedOutranks`,
   `TestAnyVersionDuplicateEntries`, `TestAnyVersionMatches`.
7. **Every X7 entry builds.** Each `Modules` entry with a `Kind` is built (and,
   where the entry says so, its tests are vetted) against its real upstream
   version, in both layouts (copies and `VirtualRoot`). Tests:
   `TestX7EntriesBuild`, `TestX7GoleveldbStorageTests`,
   `TestBboltUnitTests`, `TestRaftX2Builds`, `TestXsysBuilds`, `TestXsysVet`, `TestTerminalEntriesUnderHost`,
   `TestGoTestVetsPackageImportingCompatModule`. An entry whose module
   builds for wasip1 as upstream ships it and fails at run time (ristretto's
   ENOSYS mmap, mmap-go's ENOTSUP; `upstreamBuilds` in `x7_test.go`) must
   build without the overlay too, and a guest test shows the failure without
   it and the fix with it: `TestRistrettoEntry`, `TestRistrettoMmapErrnos`,
   `TestRistrettoBadgerUnderHost`, `TestRistrettoBadgerCrash`,
   `TestReachMmapGo`, `TestReachMmapGoFlush` (the route's Flush
   makes a store through the mapping durable across a power loss, as
   `TestRistrettoBadgerCrash` shows for badger), `TestReachMmapGoFlushErr`
   (a failed write-back's error is returned) and `TestReachMmapGoCycle`
   (Unmap releases the mapping and its slice over 200 cycles),
   each on every mmap-go overlay file, with `TestReachMmapGoRefused` (a
   private or anonymous mapping is an error) and `TestMmapGoEntries` (every
   entry of both modules but blevesearch's v1.2.0, which is in
   `TestReachFixCEntries`). The pebble
   entry's guest test runs the built guest under the host (`-fs ext4`
   disk mode): `TestPebbleEntries`, `TestPebbleUnderHost`,
   `TestPebbleCrash`. The azblob entries' guest test,
   `TestAzblobMmbUnderHost`, runs a test of upstream's `internal/shared`
   (the package the entry patches; internal, so the test file goes into the
   overlay beside the entry's) under the host at each pinned version:
   `NewMMB` returns `size` zero bytes, a negative size is `EINVAL`, `Delete`
   leaves nil, and upstream's buffer pool grows, releases and frees over it.
   The reach fix F entries' guest test, `TestRetagUnderHost`, runs the three
   under the host — `mlock.Supported()` false and `LockMemory()` nil,
   `xdg.ConfigHome` following `$XDG_CONFIG_HOME` and `$HOME`, a client_golang
   registry with the process collector gathering without error and with no
   process metrics — and `TestRetagMutants` plants one wrong version of each
   entry (the mlock add naming the other file of its package, the plan's
   rejected silent-success mlock add, the xdg add with one of its two files
   dropped, a pin at another version's file), each caught. The reach fix G
   entries' guest test, `TestReachFixGUnderHost`, runs gosigar's seven
   methods (each returns `ErrNotImplemented`) and a theine-go cache's Set/Get
   round trip under the host, `TestReachFixGPins` checks the theine-go
   replace against the module cache and the added file's `Parallelism`
   against upstream's, and `TestReachFixGMutants` plants one
   wrong version of each entry (gosigar's methods returning nil, the
   theine-go replaced file without its `//go:build !wasip1`, a version pin
   moved off the pinned release), each caught.
8. **The x/sys overlay behaves like the host maps it.** Errnos, stat file
   types, flock/mmap under the host and the disk states, and the same seed
   giving the same trace; `FcntlInt` answers as Linux does wherever the
   host models the flag, and `EINVAL` (never a silent success) where it does
   not. Tests: `TestXsysErrnos`, `TestXsysStatMapsEveryFiletype`,
   `TestXsysFcntlUnderHost`, `TestXsysFcntlNative`,
   `TestXsysStubsUnderHost`, `TestXsysStubsStrict`, `TestXsysMmapFlockUnderHost`,
   `TestXsysDiskStates`, `TestXsysSameSeedSameTrace`, `TestXsysOverlaySource`,
   `TestXsysOverlayGo116`, `TestXsysEntry`; and, for the device numbers and
   the process umask, `TestXsysDevUnderHost` (a guest under the host:
   `Mkdev(Major(d), Minor(d))` is `d` for Linux's known numbers, every one of
   the 64 single bits and the majors 2048-4095, and `Umask`
   returns the old mask from a `0o022` default, keeping only `mask & 0777` of
   what it is set to, as Linux's kernel does).
9. **`MergeOverlays` is conflict-free or fails.** Test: `TestMergeOverlays`.

10. **`SourcesHash` and `KeyFormat` are cache-key parts.** `SourcesHash` is
    stable across calls and changes when an `_overlay` file's bytes, name or
    directory change, when a file is added, or when a `Modules` entry's
    version, kind, share or any-version flag changes (restoring the entry
    restores the hash); a hash that stays put would serve a stale overlay from
    the `cmd/mangosim` cache. `KeyFormat` is `compat-<n>`; that it is bumped when
    writer code changes is by hand and no test can check it. Tests:
    `TestSourcesHashStable`, `TestSourcesHashTracksOverlay`,
    `TestSourcesHashTracksEntries`, `TestKeyFormat`.

11. **The build list is read the second way only when the first cannot.**
    `resolve` reads the build list with `go list -m all` (listAll). When that
    fails, and only then, it reads the modules from the packages the build
    needs instead (listPkgs): `go list -deps -test -e` over the `Scope`'s
    patterns, for wasip1 and for the platform the go command picks itself,
    with the build's `-modfile`, `-tags` and environment — offline, the cache
    of a build and its tests holds no go.mod for the modules that only the
    graph names, although the build needs none of them. A module that no
    needed package comes from cannot matter to the build and is not overlaid
    by the second way, where the first would overlay it: the ways differ
    exactly there, and a cache keyed for one way must never serve the other
    (`PkgsMods` tells a caller which way a build list is read; the second
    way is refused when a package of the wasip1 listing does not read and its
    module is not on disk — a module the cache lacks, or a module graph the
    go command cannot read — and then the error names both failures, the
    first line of each, and the way out; the native listing only adds
    modules, and one it cannot place costs the wasip1 build nothing (a
    package only a native file imports, from a module the cache lacks).
    Where both ways work they resolve every module with an overlay
    entry to the same version and the same directory, a replaced module as
    the replacement. `Prep.List` and one `Prep.Warn` line say the second way
    was used, and why. The way and what it found are cache-key inputs: the
    second way's key covers the modules its listings found (`PkgsMods` —
    path, version, replacement; which modules those are follows the build's
    imports, which nothing else in the key covers, so an import added between
    two evals is another key though go.mod did not change), and the first
    way's key covers no listing; a caller that keeps the other way's
    directory beside its own can know it only where the key covers no module
    list. Tests: `TestOfflineOverlayApplied`,
    `TestOfflineWaysAgree`, `TestOfflineUnusedEntry`, `TestOfflineModuleMissing`,
    `TestOfflineWasip1OnlyImport`, `TestOfflineNativeOnlyMissingModule`,
    `TestOfflineWaysNotUsed`, `TestOfflineVendorUnchanged`,
    `TestOfflineWorkspaceUnchanged`, and in `cmd/mangosim`,
    `TestEnvOfflineCompatOverlay`, `TestEnvOfflineImportChangesKey`,
    `TestEnvOfflineModuleMissing`, `TestEnvOfflineVendored`.

## Determinism and trace obligations

- Compat runs before the sim and draws from no stream; it has no trace line.
  What it must preserve is the guest's bytes: the same build list, the same
  Go version and the same `_overlay` give the same guest (invariant 4), which
  is what `GuestSHA256` in the trace header and `hashcheck.sh` rely on.
- Output order is fixed: modules are written in `Path` order
  (`sort.Slice(mods, ...)` in `writeFound`), and `SourcesHash` walks the
  embedded tree in `fs.WalkDir` (lexical) order and prints maps in key order.
  A new map-ordered loop in the writers would break guest bytes and the cache
  key without any test here noticing.
- Anything that changes what is written for an existing build list must change
  `SourcesHash` (automatic when `_overlay` or `Modules` change) or bump
  `KeyFormat` (when only the writer code changes).
- Only deterministic inputs: the module cache contents, `go list -m -json` and
  the Go toolchain. No wall clock, no environment other than
  `GOFLAGS`/`GOWORK` read through `goEnv`.

## Non-goals

- Does not make an overlay apply where the go command would not read what
  it edits: a vendor tree under a go.work or with `-mod=mod` is left to the
  build the go command makes of it.
- Not a general porting layer: an entry exists only for a module the census
  shows blocked by a wasip1 constraint, and
  follows the scope rule of its `Kind` ("stub", "route", "retag", "add").
- Does not overlay the module under test under a module path `Modules` has
  no entry for (a new entry is a change to the table, not a behaviour of the
  check), nor a tree the entry's pins and package shapes do not recognise
  (invariant 3b): both are left as they are, and the second is reported.
- Does not make a module correct under the simulation; the host mappings
  (`host/MMAP.md`) and the guest's own behaviour do that.
- Does not support `go test` on a `VirtualRoot` build, a build in workspace
  mode that `GOWORK=off` would change (invariant 3a; `prepare` applies
  nothing and sets `Prep.Note`, and `mangosim env` exports no `GOWORK=off` and
  reports `Prep.Note`), or a module whose upstream file differs from the pin;
  these are reported, not worked around. The `workOff` package set is the
  upstream import graph of the `Scope`: a package that only an overlay file
  imports is not in it, and `Prepare`/`PrepareGuest` without a `Scope`
  check `./...` without `-tags`.
- The `VirtualRoot` layout cannot build a package of an overlaid module
  that has an assembly file for wasip1: the go command runs `asm` in the
  package directory, which is not on disk (`chdir ...: no such file or
  directory`). An entry for such a module has to exclude the file on wasip1
  (ristretto's empty `z/rtutil.s`). `TestX7EntriesBuild` builds every entry
  in this layout, so a new entry that needs this fails there. A module the
  build list replaces with a directory goes through the same layout, so the
  same should hold for it (not tested); no writer check reports it.
- Does not fork or vendor-modify upstream in the user's tree outside the
  vendored layout.

## Entries

The table in `Modules` is the list of supported versions. Provenance, the
upstream file each entry mirrors and the diffs live in:

- `X7.md`: one row per census-driven entry (go-sockaddr, logrus, goleveldb,
  golang.org/x/sys/unix, and the X8 terminal stubs speakeasy and go-kit/log), its `Kind`, the pinned upstream file it mirrors and
  the census rows it unblocks. The pebble/v2 v2.1.7 and procfs v0.10.1
  rows (C5 entries A and B) also link
  `adapters/README-pebble-fidelity.md`: what pebble gets from the
  host against Linux, row by row, with its grounding. X8 blocker 3's
  terminal libraries continued (2026-12-16): `atotto/clipboard`
  v0.1.2-v0.1.4, `muesli/termenv` v0.11.0/v0.15.2/v0.16.0 and
  `charmbracelet/bubbletea` v1.0.0/v1.1.0/v1.3.11 take stub entries
  (clipboard's carry no census row: no census repo requires that module,
  the entries come from the ten-session debugging study, and
  `TestX7EntriesBuild` names them); `charmbracelet/x/term`,
  `mattn/go-isatty` and `containerd/console` need no entry — all three
  build for wasip1 as upstream ships them.
- `X4.md`: sqlite (`ncruces/go-sqlite3`), which needs no overlay; it is listed
  here only because it is the stock-driver counterpart of these entries.
- The X2 entries (bbolt, boltdb/bolt, etcd client/pkg, coreos/etcd and pkg)
  have no section of their own; their design is `host/MMAP.md`.

Adding or changing an entry: update `Modules`, its `_overlay/<path>@<version>/`
files and pins, the matching section in `X7.md`, and run
`TestX7EntriesBuild` (or the entry's own test) on the build box.

## Covers

- `Modules`, `Module`, `Retag`, `Guard`, `Skipped`, `Build`, `Prep`, `Place`, `Scope`,
  `Settings`, `MainOverlay`, `OverlayFile`, `DirOverlay`, `PkgMod`
- `Resolve`, `Write`, `WriteGuest`, `Prepare`, `PrepareAt`, `PrepareGuest`,
  `Scope.Prepare`, `Scope.PrepareGuest`, `Scope.PrepareAt`, `Scope.CheckWorkspace`
- `Prep.Flags`, `Prep.Env`, `Prep.Explain`, `MergeOverlays`
- `NoWasip1Files`, `VirtualRoot`, `KeyFormat`, `SourcesHash`, `WorkspaceFiles`,
  `Known`, `MainFingerprint`, `FormatOverlayFiles`, `PkgsMods`
- `lookup`, `dirEnv`, `resolve`, `listAll`, `listPkgs`, `readPkgs`, `sameListed`,
  `firstLine`, `firstReason`, `bothWaysFail`, `pkgsNote`,
  `writeFound`, `writeEdits`, `retag`, `anyDir`, `replacedBy`,
  `workOff`, `workspaceRefusal`, `sourceDir`, `sameSource`, `source`,
  `replaceWarnings`, `vendorReplace`, `mainMatch`, `replacedBy`, `dirReplaced`, `treeMatch`,
  `dirReplaceNote`, `inPlacePath`, `modModulePath`,
  `mainCheck`, `checkAddPackage`, `addPackageNames`, `checkAcrossTestness`,
  `collisions`, `parseDecls`, `overlayIdentity`,
  `mainOverlayFiles`, `mainOverlay`, `mainWarnings`, `mainVendor`,
  `overlayImports`, `withoutUnmet`, `knownModule`, `vendorMode`, `Scope.patterns`
