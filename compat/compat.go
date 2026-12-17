// Package compat makes third-party modules build for wasip1 under mangosim with
// `go build -overlay`, without forking them.
//
// Each supported module version has three kinds of edits, pinned to the
// upstream bytes:
//
//   - Add: a new file (bbolt's bolt_wasip1.go on the mangosim mapping
//     registry, its per-arch sizes for wasm).
//   - Retag: an upstream file whose build constraint wrongly includes
//     wasip1 gets "&& !wasip1" appended; nothing else in it changes, and the
//     file's sha256 is checked first, so a different upstream version is
//     refused instead of silently mis-patched.
//   - Replace: a whole upstream file swapped for ours (etcd fileutil's
//     lock_flock.go, the one-file flock overlay).
//
// Write resolves the modules in a build list (go.mod or a -modfile) and
// writes a modfile and an overlay JSON for `go build -modfile -overlay`.
// The overlay sources live in _overlay/<module>@<version>/ (ignored by the
// go command as a package).
//
// The design of the host side is host/MMAP.md.
//
// What must stay true of this package: SPEC.md in this directory.
package compat

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

//go:embed _overlay
var files embed.FS

// overlayFiles is where writeFound reads the _overlay files: files, which a
// test layers its own entries' files over (export_test.go).
var overlayFiles fs.FS = files

// forcePkgs makes resolve read every build list the second way (from the
// packages the build needs), even where `go list -m all` works, so a test can
// compare the two ways where both work. Set only by WithPkgsList (export_test.go).
var forcePkgs = false

// Retag appends "&& !wasip1" to an upstream file's build constraint. On a
// file with no constraint at all (an untagged one, an assembly file the go
// command feeds to the assembler for every GOARCH), Line is "" and the
// constraint "//go:build !wasip1" is prepended instead: the bytes are
// otherwise upstream's.
type Retag struct {
	SHA256 string // of the upstream file
	Line   string // the constraint line as upstream has it; "" for a file with none
	Test   bool   // a _test.go file: only needed for `go test`
}

// Module is one supported module version.
type Module struct {
	Path    string            // module path, as in go.mod
	Version string            // module version the entry matches; "" for an AnyVersion entry
	Add     []string          // files under _overlay/<path>@<version>/, added at the same relative path
	Replace map[string]string // upstream relative path -> sha256 of the upstream file; ours is under _overlay
	Retag   map[string]Retag  // upstream relative path

	// X7 provenance: Kind is the scope rule the entry follows ("stub",
	// "route", "retag" or "add"), Census names the census.csv rows (owner/repo)
	// whose build it unblocks, and Note says what the entry does and
	// which upstream file it mirrors. The diff against upstream is in
	// X7.md.
	Kind   string   // scope rule: stub, route, retag or add
	Census []string // census.csv rows (owner/repo) whose build the entry unblocks
	Note   string   // what the entry does and which upstream file it mirrors

	// Pin lists upstream files, relative to the module, that an Add file
	// is a copy of: their sha256 is checked like a Replace's, so that an
	// upstream change to the original is noticed instead of the copy
	// silently going stale.
	Pin map[string]string

	// Share names the version whose _overlay directory holds this entry's
	// files, when several versions of a module have byte-identical upstream
	// files and take the same edits (their pins still differ per entry).
	Share string

	// AnyVersion makes the entry match the module at every version of the
	// build list, instead of at Version (which it leaves empty), for an
	// overlay that copies nothing from upstream and so has no Pin: its
	// files live in the one directory _overlay/<path>@any/. Guard, which
	// such an entry must have, checks in the module directory the version
	// resolved to the structural fact the overlay relies on (for example,
	// that no upstream file of a package builds for wasip1) and returns why
	// it does not hold, or "". An entry whose guard fails is not applied:
	// it is reported in Skipped with the reason, and the build goes on
	// without it. A pinned entry for the same path and version outranks an
	// AnyVersion one.
	AnyVersion bool  // match the module at every version of the build list
	Guard      Guard // AnyVersion check on the module dir, for the build's -tags; nil on a guarded entry = never applied

	// required is set on a copy of the entry (replacedBy) applied to a
	// module that a replace directive swaps for the same module at Version:
	// the version the build list selects, which the overlay's own replace
	// directive names so that it outranks the build list's. "" = Version.
	required string

	// main is set on the copy of an entry that mainMatch applied to the
	// module under test. writeFound then overlays its files where the module
	// is, its _test.go retags included, and writes no replace directive for
	// it. false = a dependency's entry.
	main bool

	// dir is set on the copy of an entry that treeMatch applied to the
	// directory a replace directive swaps a dependency for (dirReplaced), and
	// never with main. In the copies layouts writeFound overlays its files
	// where the directory is, with no copy and no replace directive of its
	// own; in the virtual layout it is mapped under VirtualRoot like any
	// other dependency.
	dir *dirReplace
}

// req is the version of the build list that the overlay's replace directive
// for m names.
func (m *Module) req() string {
	if m.required != "" {
		return m.required
	}
	return m.Version
}

// anyDir is the version part of the _overlay directory of an AnyVersion entry.
const anyDir = "any"

// src is the _overlay directory of the module's files.
func (m *Module) src() string {
	switch {
	case m.AnyVersion:
		return m.Path + "@" + anyDir
	case m.Share != "":
		return m.Path + "@" + m.Share
	}
	return m.Path + "@" + m.Version
}

// at is the entry that applies to the module at version: m itself for a
// pinned entry, and for an AnyVersion one a copy of m with Version set to
// version (the build list's), which is what the overlay's paths and Explain
// name.
func (m *Module) at(version string) *Module {
	if !m.AnyVersion {
		return m
	}
	c := *m
	c.Version = version
	return &c
}

// lookup is the entry of Modules for the module path at version, a pinned one
// first, and whether Modules has any entry for path. It is an error for
// Modules to have two AnyVersion entries for path: which one applies would
// be a matter of order.
func lookup(path, version string) (m *Module, known bool, err error) {
	var anyv *Module
	var pinned *Module
	for i := range Modules {
		e := &Modules[i]
		if e.Path != path {
			continue
		}
		known = true
		switch {
		case e.AnyVersion:
			if anyv != nil {
				return nil, true, fmt.Errorf("compat: two any-version entries for %s", path)
			}
			anyv = e
		case e.Version == version && pinned == nil:
			pinned = e
		}
	}
	switch {
	case pinned != nil:
		return pinned, true, nil
	case anyv != nil:
		return anyv.at(version), true, nil
	}
	return nil, known, nil
}

// Modules is every module version compat knows how to build for wasip1.
var Modules = []Module{
	{
		Path: "go.etcd.io/bbolt", Version: "v1.5.0",
		Add: []string{"bolt_wasip1.go", "internal/common/bolt_wasm.go"},
		Retag: map[string]Retag{
			"bolt_unix.go":  {SHA256: "80b2f1b8c1798a11457d5d21dff4c25130fe60e1c80d6af1db645834b6056647", Line: "//go:build !windows && !plan9 && !solaris && !aix && !android"},
			"mlock_unix.go": {SHA256: "1b9fb9fd28f13a3a4ff9be1aa5160cd8f9ddc11b80b53509ac4c976b360b81d9", Line: "//go:build !windows"},
			"unix_test.go":  {SHA256: "b1d6f1d141c9e8c73776076637cdb08615cefa9aa151d0c354ae95ce55e5a0b9", Line: "//go:build !windows", Test: true},
		},
	},
	// bbolt v1.5.1 (etcd at upstream HEAD f889d44fa pins it): the three
	// retagged files are byte-identical to v1.5.0's; the other changes (log
	// format strings in db.go and tx.go, a DeleteBucket cursor fix in
	// bucket.go, a bolt_sparc64.go in internal/common) touch no file the
	// entry reads, so it shares that entry's overlay directory and pins.
	{
		Path: "go.etcd.io/bbolt", Version: "v1.5.1", Share: "v1.5.0",
		Add: []string{"bolt_wasip1.go", "internal/common/bolt_wasm.go"},
		Retag: map[string]Retag{
			"bolt_unix.go":  {SHA256: "80b2f1b8c1798a11457d5d21dff4c25130fe60e1c80d6af1db645834b6056647", Line: "//go:build !windows && !plan9 && !solaris && !aix && !android"},
			"mlock_unix.go": {SHA256: "1b9fb9fd28f13a3a4ff9be1aa5160cd8f9ddc11b80b53509ac4c976b360b81d9", Line: "//go:build !windows"},
			"unix_test.go":  {SHA256: "b1d6f1d141c9e8c73776076637cdb08615cefa9aa151d0c354ae95ce55e5a0b9", Line: "//go:build !windows", Test: true},
		},
		Kind:   "add",
		Note:   "the v1.5.0 entry's files (upstream's three retagged files are byte-identical): bolt_wasip1.go and internal/common/bolt_wasm.go (MaxMapSize, MaxAllocSize); bolt_unix.go and mlock_unix.go retagged",
		Census: []string{"etcd-io/etcd"},
	},
	// bbolt v1.4.1, v1.4.2 and v1.4.3 (openGemini pins v1.4.2, liftbridge
	// v1.4.3; no census repo pins v1.4.1, which completes the line between
	// bleve's v1.4.0 and openGemini's v1.4.2): the three retagged files are
	// byte-identical to v1.5.0's, and internal/common holds the per-arch
	// sizes as v1.5.0's does (their go.mod says go 1.23 and x/sys v0.29.0,
	// against go 1.25.0 and v0.45.0 in v1.5.0). The other changes upstream
	// touch no file the entry reads: v1.4.2 rewrote bolt_aix.go,
	// bolt_android.go and bolt_solaris.go for common.MaxMapSize and gave
	// tx.go's writeMeta a metalock around the meta-page write; v1.4.3 changed
	// tx.go's WriteTo, which reuses the transaction's opened file and checks
	// device and inode when WriteFlag makes it reopen.
	{
		Path: "go.etcd.io/bbolt", Version: "v1.4.1", Share: "v1.5.0",
		Add: []string{"bolt_wasip1.go", "internal/common/bolt_wasm.go"},
		Retag: map[string]Retag{
			"bolt_unix.go":  {SHA256: "80b2f1b8c1798a11457d5d21dff4c25130fe60e1c80d6af1db645834b6056647", Line: "//go:build !windows && !plan9 && !solaris && !aix && !android"},
			"mlock_unix.go": {SHA256: "1b9fb9fd28f13a3a4ff9be1aa5160cd8f9ddc11b80b53509ac4c976b360b81d9", Line: "//go:build !windows"},
			"unix_test.go":  {SHA256: "b1d6f1d141c9e8c73776076637cdb08615cefa9aa151d0c354ae95ce55e5a0b9", Line: "//go:build !windows", Test: true},
		},
		Kind:   "add",
		Note:   "the v1.5.0 entry's files (upstream's three retagged files are byte-identical): bolt_wasip1.go and internal/common/bolt_wasm.go (MaxMapSize, MaxAllocSize); bolt_unix.go and mlock_unix.go retagged",
		Census: []string{"openGemini/openGemini", "liftbridge-io/liftbridge"},
	},
	{
		Path: "go.etcd.io/bbolt", Version: "v1.4.2", Share: "v1.5.0",
		Add: []string{"bolt_wasip1.go", "internal/common/bolt_wasm.go"},
		Retag: map[string]Retag{
			"bolt_unix.go":  {SHA256: "80b2f1b8c1798a11457d5d21dff4c25130fe60e1c80d6af1db645834b6056647", Line: "//go:build !windows && !plan9 && !solaris && !aix && !android"},
			"mlock_unix.go": {SHA256: "1b9fb9fd28f13a3a4ff9be1aa5160cd8f9ddc11b80b53509ac4c976b360b81d9", Line: "//go:build !windows"},
			"unix_test.go":  {SHA256: "b1d6f1d141c9e8c73776076637cdb08615cefa9aa151d0c354ae95ce55e5a0b9", Line: "//go:build !windows", Test: true},
		},
		Kind:   "add",
		Note:   "the v1.5.0 entry's files (upstream's three retagged files are byte-identical): bolt_wasip1.go and internal/common/bolt_wasm.go (MaxMapSize, MaxAllocSize); bolt_unix.go and mlock_unix.go retagged",
		Census: []string{"openGemini/openGemini"},
	},
	{
		Path: "go.etcd.io/bbolt", Version: "v1.4.3", Share: "v1.5.0",
		Add: []string{"bolt_wasip1.go", "internal/common/bolt_wasm.go"},
		Retag: map[string]Retag{
			"bolt_unix.go":  {SHA256: "80b2f1b8c1798a11457d5d21dff4c25130fe60e1c80d6af1db645834b6056647", Line: "//go:build !windows && !plan9 && !solaris && !aix && !android"},
			"mlock_unix.go": {SHA256: "1b9fb9fd28f13a3a4ff9be1aa5160cd8f9ddc11b80b53509ac4c976b360b81d9", Line: "//go:build !windows"},
			"unix_test.go":  {SHA256: "b1d6f1d141c9e8c73776076637cdb08615cefa9aa151d0c354ae95ce55e5a0b9", Line: "//go:build !windows", Test: true},
		},
		Kind:   "add",
		Note:   "the v1.5.0 entry's files (upstream's three retagged files are byte-identical): bolt_wasip1.go and internal/common/bolt_wasm.go (MaxMapSize, MaxAllocSize); bolt_unix.go and mlock_unix.go retagged",
		Census: []string{"liftbridge-io/liftbridge"},
	},
	// bbolt v1.4.0 and v1.3.12 (bleve and easegress pin them): the v1.5.0
	// entry's OS layer, where the sizes are the package's own consts (v1.5.0
	// moved them to internal/common) and upstream's bolt_<arch>.go files are
	// chosen by GOARCH, which names no wasm. v1.3.12 has no errors package
	// (ErrTimeout is its own) and its three retagged files keep a "// +build"
	// line under the "//go:build" one: retag rewrites the latter, which the go
	// command reads, and the file is left out of the wasip1 build anyway.
	{
		Path: "go.etcd.io/bbolt", Version: "v1.4.0",
		Add: []string{"bolt_wasip1.go", "bolt_wasm.go"},
		Retag: map[string]Retag{
			"bolt_unix.go":  {SHA256: "6b0b784b73a4aaf965df93d37e6123160b47a5bfc1267cf9f03faaea8d6ffc5d", Line: "//go:build !windows && !plan9 && !solaris && !aix && !android"},
			"mlock_unix.go": {SHA256: "1b9fb9fd28f13a3a4ff9be1aa5160cd8f9ddc11b80b53509ac4c976b360b81d9", Line: "//go:build !windows"},
			"unix_test.go":  {SHA256: "b1d6f1d141c9e8c73776076637cdb08615cefa9aa151d0c354ae95ce55e5a0b9", Line: "//go:build !windows", Test: true},
		},
		Kind:   "add",
		Note:   "bolt_wasip1.go (the v1.5.0 file, maxMapSize for common.MaxMapSize) and bolt_wasm.go (maxMapSize, maxAllocSize: upstream's bolt_<arch>.go files name no wasm); bolt_unix.go and mlock_unix.go retagged",
		Census: []string{"blevesearch/bleve"},
	},
	{
		Path: "go.etcd.io/bbolt", Version: "v1.3.12",
		Add: []string{"bolt_wasip1.go", "bolt_wasm.go"},
		Retag: map[string]Retag{
			"bolt_unix.go":  {SHA256: "afd70596af6f1d37b68e02eecabda77dfc160c023dc7bf07123b3d60340009c7", Line: "//go:build !windows && !plan9 && !solaris && !aix"},
			"mlock_unix.go": {SHA256: "5323153b5536a1e2cbc206c1d78961c21fee047cc1ce8424dfe7b0274554471c", Line: "//go:build !windows"},
			"unix_test.go":  {SHA256: "f5a97bb53a730d8ced002d0f98ab779a6b31ebd58aebb83c896d4b8d6cf39af0", Line: "//go:build !windows", Test: true},
		},
		Kind:   "add",
		Note:   "bolt_wasip1.go (the v1.5.0 file, maxMapSize for common.MaxMapSize and ErrTimeout for errors.ErrTimeout) and bolt_wasm.go (maxMapSize, maxAllocSize); bolt_unix.go and mlock_unix.go retagged",
		Census: []string{"easegress-io/easegress"},
	},
	{
		Path: "github.com/boltdb/bolt", Version: "v1.3.1",
		Add: []string{"bolt_wasip1.go", "bolt_wasm.go"},
		Retag: map[string]Retag{
			"bolt_unix.go": {SHA256: "81d378dfeda1c70089e81648b07fd143104105dc247cda808856b0cd3b4d8cee", Line: "// +build !windows,!plan9,!solaris"},
		},
	},
	{
		Path: "go.etcd.io/etcd/client/pkg/v3", Version: "v3.6.4",
		Replace: map[string]string{"fileutil/lock_flock.go": "9e8689903a374cab4fe2f42e6547acaf8abe107c4b748986b8c3795336415e69"},
	},
	// etcd v3.6.12 (the conch harness):
	// upstream lock_flock.go is byte-identical to v3.6.4's, so is ours. The
	// syscall std set alone also builds it (syscall.Flock on the same flock
	// table); this entry is for builds without that set.
	{
		Path: "go.etcd.io/etcd/client/pkg/v3", Version: "v3.6.12", Share: "v3.6.4",
		Replace: map[string]string{"fileutil/lock_flock.go": "9e8689903a374cab4fe2f42e6547acaf8abe107c4b748986b8c3795336415e69"},
		Kind:    "route",
		Note:    "fileutil/lock_flock.go with syscall.Flock replaced by the host's mangosim.flock (same file as the v3.6.4 entry)",
		Census:  []string{"alien43/conch", "alien43/pagurus"},
	},
	// etcd client/pkg/v3 v3.7.3 (raft-wal at upstream HEAD 8f01f25 pins it):
	// upstream lock_flock.go is byte-identical to v3.6.4's, so is ours;
	// transport ships its own sockopt_wasm.go, as v3.6 does.
	{
		Path: "go.etcd.io/etcd/client/pkg/v3", Version: "v3.7.3", Share: "v3.6.4",
		Replace: map[string]string{"fileutil/lock_flock.go": "9e8689903a374cab4fe2f42e6547acaf8abe107c4b748986b8c3795336415e69"},
		Kind:    "route",
		Note:    "fileutil/lock_flock.go with syscall.Flock replaced by the host's mangosim.flock (same file as the v3.6.4 entry)",
		Census:  []string{"hashicorp/raft-wal"},
	},
	{
		Path: "github.com/coreos/go-systemd/v22", Version: "v22.5.0",
		Add:  []string{"journal/journal_wasip1.go"},
		Kind: "stub",
		Note: "no journald socket: journal_windows.go for wasip1 (Enabled false, Send fails); journal_unix.go retagged",
		Pin:  map[string]string{"journal/journal_windows.go": "abe7a1abd5aa35e02c10ad1e6ee4f5d8d03855ff0d838b4a406507fac2435b93"},
		Retag: map[string]Retag{
			"journal/journal_unix.go": {SHA256: "dce5b87167f98bcc23d994af820ab04c2b8cc8ddabb3b52eed8f1ea4ca0a2ac5", Line: "//go:build !windows"},
		},
		Census: []string{"alien43/conch", "alien43/pagurus"},
	},
	// go-systemd v22.7.0 (etcd at upstream HEAD f889d44fa pins it): upstream
	// journal_windows.go is byte-identical to v22.5.0's, so the overlay file
	// is the same; journal_unix.go changed below its constraint (ioutil ->
	// os.CreateTemp, Errorf's %v -> %w), so its retag pins those bytes.
	{
		Path: "github.com/coreos/go-systemd/v22", Version: "v22.7.0", Share: "v22.5.0",
		Add:  []string{"journal/journal_wasip1.go"},
		Kind: "stub",
		Note: "no journald socket: journal_windows.go for wasip1 (Enabled false, Send fails); journal_unix.go retagged (the v22.5.0 entry's file; upstream's journal_windows.go is byte-identical)",
		Pin:  map[string]string{"journal/journal_windows.go": "abe7a1abd5aa35e02c10ad1e6ee4f5d8d03855ff0d838b4a406507fac2435b93"},
		Retag: map[string]Retag{
			"journal/journal_unix.go": {SHA256: "dfa7cfe912169126d561ec546fe52d8e3d13bbc9f6ff8c6a369743df32e9b2f2", Line: "//go:build !windows"},
		},
		Census: []string{"etcd-io/etcd"},
	},
	// raft-wal v0.4.0 (targets/raft/modfiles/raft-wal040.mod, the pre-fix pin of the raft-wal
	// campaign, the research notes) imports the old etcd tree's
	// fileutil, which logs through capnslog.
	{
		Path: "github.com/coreos/etcd", Version: "v3.3.27+incompatible",
		Replace: map[string]string{"pkg/fileutil/lock_flock.go": "606926673007700fe6e064a0bd2c871395f44682c84f9b28e5b986bfe260c6cf"},
	},
	{
		Path: "github.com/coreos/pkg", Version: "v0.0.0-20220810130054-c7d1c02cb6cf",
		Add: []string{"capnslog/init_wasip1.go"},
		Pin: map[string]string{"capnslog/init_windows.go": "2dfa18d4acdf1129bdad2a6fc8967d1c520ebecb00a1e919e955688c47776946"},
		Retag: map[string]Retag{
			"capnslog/init.go":               {SHA256: "9a61acd476433dca09107784152e959b30822bfa2473c160672d33eab54eec35", Line: "//go:build !windows"},
			"capnslog/journald_formatter.go": {SHA256: "91d6a90b5aa24a0ff51ffb4d5c468dc5deebe0022fdfbbbe0e04bb54ca46952b", Line: "//go:build !windows"},
		},
	},

	// X7 dependency overlays (the plan document 3.3; each entry's
	// upstream version, mirrored file and diff are in X7.md).
	{
		Path: "github.com/hashicorp/go-sockaddr", Version: "v1.0.7",
		Add:     []string{"route_info_wasip1.go", "ifaddrs_wasip1.go", "ifaddrs_other.go"},
		Replace: map[string]string{"ifaddrs.go": "69d92dce7cb9059ed8cba28b8ed596111b44105b7447125f8f1acf944b3e4ca2"},
		Kind:    "route",
		Note:    "the node's simulated interfaces and default route via mangosim.node_addrs (X3); v1 of this entry was the route_info_default.go stub",
		Pin:     map[string]string{"route_info_default.go": "ac9172bebcdc7827ef7e87ebe1e4a6ff1202863ea06a79cb04f0d98875eff061"},
		Census: []string{"hashicorp/memberlist", "olric-data/olric", "tektoncd/pipeline", "external-secrets/external-secrets",
			"dkron-io/dkron", "hashicorp/serf", "oklog/oklog", "dgraph-io/dgraph", "prometheus-operator/prometheus-operator"},
	},
	{
		Path: "github.com/hashicorp/go-sockaddr", Version: "v1.0.0",
		Add:    []string{"route_info_wasip1.go"},
		Kind:   "stub",
		Note:   "no routing table: routeInfo and NewRouteInfo answering as route_info_default.go does",
		Pin:    map[string]string{"route_info_default.go": "caed665d5cde7969703d184364ec5b57cb70095f82dcc1c1826ebf87498c50bc"},
		Census: []string{"DrmagicE/gmqtt"},
	},

	// logrus: v1.10.2 builds for wasip1 as upstream ships it (its
	// terminal_check_no_terminal.go has wasip1); the earlier releases do not.
	{
		Path: "github.com/sirupsen/logrus", Version: "v1.4.0",
		Add:  []string{"terminal_check_wasip1.go"},
		Kind: "stub",
		Note: "no terminal: terminal_check_js.go for wasip1; terminal_check_notappengine.go retagged",
		Pin:  map[string]string{"terminal_check_js.go": "3c8ffbe3ba0c3aa7b0fbeb9fbe074e0e3a295f3827ab84d1ded8e78684c5ff7e"},
		Retag: map[string]Retag{
			"terminal_check_notappengine.go": {SHA256: "dae974a49f8c1da0cf1e8ba8a7c3bd57c37d712ff7d9df01c7886633213dc99f", Line: "// +build !appengine,!js,!windows,!aix"},
		},
		Census: []string{"apache/rocketmq-client-go"},
	},
	logrus("v1.8.3", "dolthub/go-mysql-server", "uber/kraken"),
	logrus("v1.9.0", "superstreamlabs/memphis"),
	logrus("v1.9.2", "mailgun/groupcache"),
	logrus("v1.9.3", "cadence-workflow/cadence", "knative/serving", "cometbft/cometbft"),

	// goleveldb file storage: the three releases census repos pin have
	// byte-identical file_storage_unix.go.
	goleveldb("v1.0.0", "lovoo/goka"),
	goleveldb("v1.0.1-0.20210819022825-2ae1ddf74ef7", "cometbft/cometbft"),
	goleveldb("v1.0.1-0.20190318030020-c3a204f8e965", "seaweedfs/seaweedfs"),

	// Terminal libraries (X8 blocker 3).
	// golang.org/x/term and mattn/go-isatty need no entry: their fallback
	// files already build for wasip1 (IsTerminal false, ReadPassword an error).
	{
		Path: "github.com/bgentry/speakeasy", Version: "v0.2.0",
		Add:    []string{"speakeasy_wasip1.go"},
		Kind:   "stub",
		Note:   "no stty: getPassword returns the error speakeasy_unix.go returns when stty is not in $PATH",
		Pin:    map[string]string{"speakeasy_unix.go": "8c629957b2e4649c8f15e1b69a0e5ccc618f29dc529f84cb55bc08cd0ecfbc0b"},
		Census: []string{"cosmos/cosmos-sdk", "etcd-io/etcd"},
	},
	{
		Path: "github.com/bgentry/speakeasy", Version: "v0.1.0",
		Add:    []string{"speakeasy_wasip1.go"},
		Kind:   "stub",
		Note:   "no /bin/stty: getPassword returns the error speakeasy_unix.go returns when /bin/stty cannot be started; in go-sockaddr v1.0.7's build list (mitchellh/cli)",
		Pin:    map[string]string{"speakeasy_unix.go": "39bc8e73f3aa7260f7d66b137bf624e985740b0513dc2689b50f069106dc2759"},
		Census: []string{"hashicorp/go-sockaddr"},
	},
	{
		Path: "github.com/go-kit/log", Version: "v0.2.1",
		Add:    []string{"term/terminal_wasip1.go"},
		Kind:   "stub",
		Note:   "no terminal: term/terminal_stub.go for wasip1",
		Pin:    map[string]string{"term/terminal_stub.go": "dffccee8b5611016a87515293e0a89be633825867b293a7c44d7ae3a32500ff1"},
		Census: []string{"cosmos/cosmos-sdk"},
	},

	// The rest of the terminal libraries (X8 blocker 3 continued: the
	// ten-session debugging study; the census rows below are the ones whose
	// build lists carry these modules). x/term, mattn/go-isatty and
	// containerd/console need no entry: their fallback files already build
	// for wasip1.
	{
		Path: "github.com/atotto/clipboard", Version: "v0.1.4",
		Add:  []string{"clipboard_wasip1.go"},
		Kind: "stub",
		Note: "no clipboard: readAll and writeAll return missingCommands, clipboard_unix.go's error for a machine with no clipboard tool; from the ten-session debugging study (no census row carries this module)",
		Pin:  map[string]string{"clipboard_unix.go": "c3c123edf5697462020b0c4fb8613657f36824d3bbb7f49d307de20b12f99f4a"},
	},
	clipboard("v0.1.3", "0a68f34fa3287385c7a2a4cdd72aec45a46e3d4d0f28c983f39dcd75d648c268"),
	clipboard("v0.1.2", "0a68f34fa3287385c7a2a4cdd72aec45a46e3d4d0f28c983f39dcd75d648c268"),

	// termenv: a simulated node is a Linux machine, so ColorProfile is
	// upstream's termenv_unix.go (isTTY first: Ascii when the output is not
	// a terminal, then GOOGLE_CLOUD_SHELL, COLORTERM and TERM as Linux reads
	// them). The unix file differs between v0.16.0 and v0.15.2 (its TERM
	// switch), so each release has its own overlay directory; the three
	// functions after it are termenv_other.go's (byte-identical at the two
	// releases), the defaults of a platform with no terminal to ask.
	// v0.11.0's API is package-level functions and upstream's own
	// ColorProfile checks isTTY there before it calls the overlay's
	// colorProfile, so its answer is termenv_js.go's as it is.
	{
		Path: "github.com/muesli/termenv", Version: "v0.16.0",
		Add:    []string{"termenv_wasip1.go"},
		Kind:   "stub",
		Note:   "no terminal: termenv_unix.go's ColorProfile for wasip1 (its body, byte for byte below the constraint: isTTY first, Ascii when the output is not a terminal, then GOOGLE_CLOUD_SHELL, COLORTERM and TERM as Linux reads them), termenv_other.go's foreground gray, background black and EnableVirtualTerminalProcessing a no-op",
		Pin:    map[string]string{"termenv_other.go": "588465e5e4d62a40d7ff6f9911149bb95f17d07a5079fd6935647508493e4146", "termenv_unix.go": "839457e5779118df7a919a7c5067e91f98e81f9f08b7fd482e31aabbb8f3a3a9"},
		Census: []string{"minio/minio"},
	},
	termenv("v0.15.2", "588465e5e4d62a40d7ff6f9911149bb95f17d07a5079fd6935647508493e4146", "4697812c96f426c8c41ef8a51f8b088b364368707e3c2e4f40cab50f0ae77189"),
	{
		Path: "github.com/muesli/termenv", Version: "v0.11.0",
		Add:    []string{"termenv_wasip1.go"},
		Kind:   "stub",
		Note:   "no terminal: termenv_js.go for wasip1 (byte for byte below the constraint; at this release the profile functions are package-level)",
		Pin:    map[string]string{"termenv_js.go": "af57f729ad1ee9ce79a0a4e852cfaeb3766e87f8fa33d8564cf17d210a91befb"},
		Census: []string{"minio/minio"},
	},

	// bubbletea v1: tty_unix.go and signals_unix.go (initInput, openInputTTY,
	// suspendSupported, suspendProcess, listenForResize) are byte-identical
	// at the three releases, so one overlay directory serves them.
	{
		Path: "github.com/charmbracelet/bubbletea", Version: "v1.3.11",
		Add:    []string{"tty_wasip1.go", "signals_wasip1.go"},
		Kind:   "stub",
		Note:   "no terminal: tty_unix.go's initInput and openInputTTY for wasip1 (nothing is a terminal, so no raw mode; /dev/tty fails with the open error), tty_windows.go's suspend answer (suspendSupported false, suspendProcess a no-op), signals_windows.go's listenForResize (closes done: no signals)",
		Pin:    map[string]string{"tty_unix.go": "1206fdac0fc2d6940ec957f4c530638df2b6611de4a123cfdb99375bd7545f3f", "signals_unix.go": "3954426922ae0a399a29769ed8e85ace7c451f33bb835b7009336ed086e65bf3"},
		Census: []string{"minio/minio", "cockroachdb/cockroach"},
	},
	bubbletea("v1.1.0"),
	bubbletea("v1.0.0"),

	// ristretto v0.x z/simd at the one version whose assembly has no build
	// constraint: v0.0.4-0.20201205013540-bafef7527542, which badger v3.2011.0
	// pins. Its z/simd/search.s carries no constraint, so wasm feeds it to the
	// assembler, which rejects every amd64 instruction ("unrecognized
	// instruction CMPQ"); and z/simd/stub_search.go declares Search without a
	// body for every GOARCH. The retags (untagged files: the constraint is
	// prepended) keep them off wasip1, and z/simd/search_wasip1.go adds the
	// pure-Go Search upstream itself wrote for the next pseudo-version, where
	// the file was renamed search_amd64.s and its stub stub_search_amd64.go.
	// z/rtutil.s — empty, there only so rtutil.go's linknamed functions may
	// have no body — is retagged like the v2.2.0 entry's replace says: a
	// package whose assembly builds for wasip1 makes the guest layout run asm
	// in a package directory that is not on disk. That rename is why the entry
	// covers only this one version: from
	// v0.0.4-0.20210122082011-bb5d392ed82d (badger v3.2011.1) on, no ristretto
	// ships an untagged .s file, and the v0.0.3 of badger v2 has no z/simd at
	// all. compat pins versions, not ranges.
	{
		Path: "github.com/dgraph-io/ristretto", Version: "v0.0.4-0.20201205013540-bafef7527542",
		Add: []string{"z/simd/search_wasip1.go"},
		Retag: map[string]Retag{
			"z/rtutil.s":            {SHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
			"z/simd/search.s":       {SHA256: "25cd9d15dbb9565a4d95ccee517cd0880975cada7bf784e771fcdabc7d89d4be"},
			"z/simd/stub_search.go": {SHA256: "58faaf9a733e13daa3feceacffefd2b9b3c9ea9556027b2981f06cc65084fd1c"},
		},
		Kind:   "retag",
		Note:   "z/simd/search.s and z/simd/stub_search.go retagged (untagged upstream files: //go:build !wasip1 prepended, so the amd64 assembly is off wasip1) and z/rtutil.s (empty, rtutil.go's linknamed functions need no body) like the v2.2.0 entry says; z/simd/search_wasip1.go added, upstream's own pure-Go Search as the next pseudo-version's z/simd/search.go has it",
		Census: []string{"dgraph-io/badger"},
	},

	// ristretto/v2 z: builds for wasip1 as upstream ships it, but its
	// mmap_wasip1.go answers ENOSYS, so badger.Open fails at its first
	// memtable. badger v4.8.0 and v4.9.6 both require v2.2.0. The empty
	// z/rtutil.s is replaced by one that excludes wasip1: a guest build's
	// VirtualRoot layout has no package directory for asm to run in.
	{
		Path: "github.com/dgraph-io/ristretto/v2", Version: "v2.2.0",
		Replace: map[string]string{
			"z/mmap_wasip1.go": "496099ad9767bf75bf32d979dceeb706fef1ed4130c4c0d0f2b1a7c19e8d6665",
			"z/rtutil.s":       "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		},
		Kind:   "route",
		Note:   "z/mmap_wasip1.go replaced: mmap, munmap and msync on the host's mapping registry (mangosim.mmap, munmap, msync) instead of ENOSYS, madvise a no-op; the empty z/rtutil.s excluded on wasip1",
		Census: []string{"dgraph-io/badger", "dgraph-io/ristretto"},
	},

	// pebble/v2 vfs and rawalloc: vfs has no default FS for wasip1 (its
	// file_lock_generic.go names a defFS type that no longer exists) and
	// rawalloc's arch list lacks wasm. The C5 spike's design
	// (the research notes, entry A): default_unix.go,
	// errors_unix.go and file_lock_unix.go copied for wasip1 (the lock by
	// flock instead of fcntl), GetDiskUsage unsupported, and maxArrayLen
	// for wasm. What pebble then gets from the host, against Linux, is in
	// adapters/README-pebble-fidelity.md.
	{
		Path: "github.com/cockroachdb/pebble/v2", Version: "v2.1.7",
		Add: []string{"vfs/default_wasip1.go", "vfs/errors_wasip1.go", "vfs/disk_usage_wasip1.go", "vfs/file_lock_wasip1.go", "internal/rawalloc/rawalloc_wasm.go"},
		Pin: map[string]string{
			"vfs/default_unix.go":                 "eddb79c38f11844c43d0c8bbfbd62e88f0c31a4b8534d26060a2ee13d1a1b2d8",
			"vfs/errors_unix.go":                  "312ebd9f8abd6ed622379a39c249e206832b51073c49a24f5e5da790bc081160",
			"vfs/file_lock_unix.go":               "bafe7df6bbebfca6903d85ede25d310113efc3c94ab698e429f912fd73deff30",
			"internal/rawalloc/rawalloc_64bit.go": "4337fe806a984999c1dcc8e3896df7069966cf4a189fcd8fd08f09edde300380",
		},
		Retag: map[string]Retag{
			"vfs/file_lock_generic.go": {SHA256: "10eec0ccec1b81b7d4d36001629e76bbb7619671074cd5c1a52b7a0ba787e6e7", Line: "//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris && !windows"},
		},
		Kind:   "add",
		Note:   "vfs: default_unix.go, errors_unix.go and file_lock_unix.go (flock for fcntl F_SETLK) for wasip1, GetDiskUsage ErrUnsupported, file_lock_generic.go retagged; internal/rawalloc: maxArrayLen for wasm",
		Census: []string{"cockroachdb/pebble"},
	},
	// pebble/v2 v2.1.4 (inngest vendors it): the five pinned upstream files
	// are byte-identical to v2.1.7's, so it shares that entry's overlay
	// directory and pins.
	{
		Path: "github.com/cockroachdb/pebble/v2", Version: "v2.1.4", Share: "v2.1.7",
		Add: []string{"vfs/default_wasip1.go", "vfs/errors_wasip1.go", "vfs/disk_usage_wasip1.go", "vfs/file_lock_wasip1.go", "internal/rawalloc/rawalloc_wasm.go"},
		Pin: map[string]string{
			"vfs/default_unix.go":                 "eddb79c38f11844c43d0c8bbfbd62e88f0c31a4b8534d26060a2ee13d1a1b2d8",
			"vfs/errors_unix.go":                  "312ebd9f8abd6ed622379a39c249e206832b51073c49a24f5e5da790bc081160",
			"vfs/file_lock_unix.go":               "bafe7df6bbebfca6903d85ede25d310113efc3c94ab698e429f912fd73deff30",
			"internal/rawalloc/rawalloc_64bit.go": "4337fe806a984999c1dcc8e3896df7069966cf4a189fcd8fd08f09edde300380",
		},
		Retag: map[string]Retag{
			"vfs/file_lock_generic.go": {SHA256: "10eec0ccec1b81b7d4d36001629e76bbb7619671074cd5c1a52b7a0ba787e6e7", Line: "//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris && !windows"},
		},
		Kind:   "add",
		Note:   "the v2.1.7 entry's files (upstream's five pinned files are byte-identical): vfs default, errors, file lock and disk usage for wasip1, file_lock_generic.go retagged; internal/rawalloc maxArrayLen for wasm",
		Census: []string{"inngest/inngest"},
	},
	// pebble v1, the module before /v2 (tidb pins v1.1.4-0.20250120151818-5dd133a1e6fb,
	// cosmos-sdk v1.1.5): the same edits as the v2.1.7 entry on v1's files, whose
	// five pinned ones are byte-identical between the two releases. v1's
	// default_unix.go has neither the Stat wrapper nor deviceIDFromFileInfo
	// that v2 has, so its overlay has its own directory. v1's internal/manual
	// has the arch list too (v2's has no such constant), which the census
	// first error, rawalloc's, hid: internal/cache failed on MaxArrayLen next.
	{
		Path: "github.com/cockroachdb/pebble", Version: "v1.1.5",
		Add: []string{"vfs/default_wasip1.go", "vfs/errors_wasip1.go", "vfs/disk_usage_wasip1.go", "vfs/file_lock_wasip1.go", "internal/rawalloc/rawalloc_wasm.go", "internal/manual/manual_wasm.go"},
		Pin: map[string]string{
			"vfs/default_unix.go":                 "149b5c5b3fd868f39c74d96c98c90506f604f6e87eaf1a260136453aea174fb8",
			"vfs/errors_unix.go":                  "fe1876ab5c0f77ffee294e658dfefe4c638d10c2c15b09615989aca8c375b777",
			"vfs/file_lock_unix.go":               "a378481a76eb8894d3bbcdff33d1dc73c4d526adcc2779e6d66c07abf8f35032",
			"internal/rawalloc/rawalloc_64bit.go": "a99977fe51d70bb6103de834ee41a2627ebb37954e42f06412314a3a3fd6cdef",
			"internal/manual/manual_64bit.go":     "37505fce7424317d03d3e8718359151342bdc5d723eb75d23b077f9cecd8dc78",
		},
		Retag: map[string]Retag{
			"vfs/file_lock_generic.go": {SHA256: "adffa8f43ae9609037c5fd6e325f96b933b78f909e8625e822b1c7c08d24ebd6", Line: "//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris && !windows"},
		},
		Kind:   "add",
		Note:   "the v2.1.7 entry's edits on v1's files: vfs: default_unix.go, errors_unix.go and file_lock_unix.go (flock for fcntl F_SETLK) for wasip1, GetDiskUsage ErrUnsupported, file_lock_generic.go retagged; internal/rawalloc and internal/manual: maxArrayLen and MaxArrayLen for wasm",
		Census: []string{"cosmos/cosmos-sdk"},
	},
	{
		Path: "github.com/cockroachdb/pebble", Version: "v1.1.4-0.20250120151818-5dd133a1e6fb", Share: "v1.1.5",
		Add: []string{"vfs/default_wasip1.go", "vfs/errors_wasip1.go", "vfs/disk_usage_wasip1.go", "vfs/file_lock_wasip1.go", "internal/rawalloc/rawalloc_wasm.go", "internal/manual/manual_wasm.go"},
		Pin: map[string]string{
			"vfs/default_unix.go":                 "149b5c5b3fd868f39c74d96c98c90506f604f6e87eaf1a260136453aea174fb8",
			"vfs/errors_unix.go":                  "fe1876ab5c0f77ffee294e658dfefe4c638d10c2c15b09615989aca8c375b777",
			"vfs/file_lock_unix.go":               "a378481a76eb8894d3bbcdff33d1dc73c4d526adcc2779e6d66c07abf8f35032",
			"internal/rawalloc/rawalloc_64bit.go": "a99977fe51d70bb6103de834ee41a2627ebb37954e42f06412314a3a3fd6cdef",
			"internal/manual/manual_64bit.go":     "37505fce7424317d03d3e8718359151342bdc5d723eb75d23b077f9cecd8dc78",
		},
		Retag: map[string]Retag{
			"vfs/file_lock_generic.go": {SHA256: "adffa8f43ae9609037c5fd6e325f96b933b78f909e8625e822b1c7c08d24ebd6", Line: "//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris && !windows"},
		},
		Kind:   "add",
		Note:   "the v1.1.5 entry's files (upstream's six pinned files are byte-identical): vfs default, errors, file lock and disk usage for wasip1, file_lock_generic.go retagged; internal/rawalloc and internal/manual maxArrayLen for wasm",
		Census: []string{"pingcap/tidb"},
	},

	// prometheus/prometheus v0.309.1 (cortex vendors it): tsdb/fileutil's
	// flock_unix.go is constrained to the unixes, so newLock has no
	// definition on wasip1.
	{
		Path: "github.com/prometheus/prometheus", Version: "v0.309.1",
		Add:    []string{"tsdb/fileutil/flock_wasip1.go"},
		Pin:    map[string]string{"tsdb/fileutil/flock_unix.go": "93c9e0037e25b1c03dec0d10fd73b6e76c7234725d57a4635b6fd4a7da730ad7"},
		Kind:   "route",
		Note:   "tsdb/fileutil/flock_unix.go for wasip1, its syscall.Flock call on the mangosim flock table",
		Census: []string{"cortexproject/cortex"},
	},

	// Reach fix C: the next first errors after fix B.
	//
	// etcd client/pkg/v3 v3.5.x (easegress pins v3.5.27, cortex vendors
	// v3.5.17, tidb pins v3.5.33): transport/sockopt_unix.go names every OS but Windows and
	// Solaris, so it builds for wasip1 and needs syscall.SOL_SOCKET and
	// unix.SO_REUSEPORT, which wasip1 has no number for. v3.6 answers wasm
	// with transport/sockopt_wasm.go ("not supported on WASM"), which v3.5.x
	// lacks: that file is added and sockopt_unix.go retagged. The two
	// three releases' pinned files are byte-identical, so v3.5.17 and
	// v3.5.33 share the directory. fileutil/lock_flock.go is replaced as the v3.6.4 entry
	// replaces it (same file: upstream's differs from v3.6.4's only in its
	// "// +build" line and its EWOULDBLOCK comparison), so that transport,
	// which imports fileutil, builds without the syscall std set.
	{
		Path: "go.etcd.io/etcd/client/pkg/v3", Version: "v3.5.27",
		Add:     []string{"transport/sockopt_wasm.go"},
		Replace: map[string]string{"fileutil/lock_flock.go": "f756de0a86bf181e4c69f5c4c0e5b7464449f873e07c2a24209330ff7a75c5ec"},
		Retag: map[string]Retag{
			"transport/sockopt_unix.go": {SHA256: "e79f5f44e2112124cf52a896612f6e19469e5e7fb704aad777441018cbb6c679", Line: "//go:build !windows && !solaris"},
		},
		Kind:   "stub",
		Note:   "transport/sockopt_wasm.go (upstream v3.6's file: setReusePort and setReuseAddress fail \"not supported on WASM\"), transport/sockopt_unix.go retagged; fileutil/lock_flock.go replaced by the v3.6.4 entry's file (syscall.Flock on the mangosim flock table), as transport imports fileutil",
		Census: []string{"easegress-io/easegress"},
	},
	{
		Path: "go.etcd.io/etcd/client/pkg/v3", Version: "v3.5.17", Share: "v3.5.27",
		Add:     []string{"transport/sockopt_wasm.go"},
		Replace: map[string]string{"fileutil/lock_flock.go": "f756de0a86bf181e4c69f5c4c0e5b7464449f873e07c2a24209330ff7a75c5ec"},
		Retag: map[string]Retag{
			"transport/sockopt_unix.go": {SHA256: "e79f5f44e2112124cf52a896612f6e19469e5e7fb704aad777441018cbb6c679", Line: "//go:build !windows && !solaris"},
		},
		Kind:   "stub",
		Note:   "the v3.5.27 entry's files (upstream's three pinned files are byte-identical): transport/sockopt_wasm.go for wasip1, sockopt_unix.go retagged; fileutil/lock_flock.go replaced by the v3.6.4 entry's file",
		Census: []string{"cortexproject/cortex"},
	},
	{
		Path: "go.etcd.io/etcd/client/pkg/v3", Version: "v3.5.33", Share: "v3.5.27",
		Add:     []string{"transport/sockopt_wasm.go"},
		Replace: map[string]string{"fileutil/lock_flock.go": "f756de0a86bf181e4c69f5c4c0e5b7464449f873e07c2a24209330ff7a75c5ec"},
		Retag: map[string]Retag{
			"transport/sockopt_unix.go": {SHA256: "e79f5f44e2112124cf52a896612f6e19469e5e7fb704aad777441018cbb6c679", Line: "//go:build !windows && !solaris"},
		},
		Kind:   "stub",
		Note:   "the v3.5.27 entry's files (upstream's three pinned files are byte-identical): transport/sockopt_wasm.go for wasip1, sockopt_unix.go retagged; fileutil/lock_flock.go replaced by the v3.6.4 entry's file",
		Census: []string{"pingcap/tidb"},
	},
	// bbolt v1.3.10 (tidb pins it): the three retagged files, and the files
	// bolt_wasip1.go and bolt_wasm.go stand in for (bolt_unix.go, the per-arch
	// sizes), are byte-identical to v1.3.12's; db.go and tx.go differ in error
	// texts and gofail lines only. It shares that overlay directory.
	{
		Path: "go.etcd.io/bbolt", Version: "v1.3.10", Share: "v1.3.12",
		Add: []string{"bolt_wasip1.go", "bolt_wasm.go"},
		Retag: map[string]Retag{
			"bolt_unix.go":  {SHA256: "afd70596af6f1d37b68e02eecabda77dfc160c023dc7bf07123b3d60340009c7", Line: "//go:build !windows && !plan9 && !solaris && !aix"},
			"mlock_unix.go": {SHA256: "5323153b5536a1e2cbc206c1d78961c21fee047cc1ce8424dfe7b0274554471c", Line: "//go:build !windows"},
			"unix_test.go":  {SHA256: "f5a97bb53a730d8ced002d0f98ab779a6b31ebd58aebb83c896d4b8d6cf39af0", Line: "//go:build !windows", Test: true},
		},
		Kind:   "add",
		Note:   "the v1.3.12 entry's files (upstream's three retagged files are byte-identical): bolt_wasip1.go (ErrTimeout) and bolt_wasm.go (maxMapSize, maxAllocSize); bolt_unix.go and mlock_unix.go retagged",
		Census: []string{"pingcap/tidb"},
	},
	// cheggaaa/pb v3.0.8 (tidb): termutil has a file per OS and none for
	// wasip1, so term.go's lockEcho, unlockEcho and unlockSignals have no
	// definition.
	{
		Path: "github.com/cheggaaa/pb/v3", Version: "v3.0.8",
		Add:    []string{"termutil/term_wasip1.go"},
		Kind:   "stub",
		Note:   "no terminal: term_appengine.go's answer (TerminalWidth fails \"Not supported\"), lockEcho failing the same way so RawModeOn never claims a raw mode it did not set, unlockSignals as term_x.go lists it",
		Pin:    map[string]string{"termutil/term_appengine.go": "e8d3c41ee69194c909fb7b291af30a8f035acc7fd077046e0bbe00239ae386c7"},
		Census: []string{"pingcap/tidb"},
	},
	// blevesearch/mmap-go v1.2.0 (bleve): builds for wasip1 as upstream ships
	// it, but its mmap_wasm.go (chosen by GOARCH) answers ENOTSUP, so scorch
	// cannot open a segment.
	{
		Path: "github.com/blevesearch/mmap-go", Version: "v1.2.0",
		Replace: map[string]string{"mmap_wasm.go": "092d8a755c0b133019f53b7753bc920bd93b8c6df4a3902a7a1dd6af1c0f6f4e"},
		Pin:     map[string]string{"mmap_unix.go": "682578ab2f3ccaba5cd9f09ac1a11f02ec059d52d38cc6f526590598a3a1f703"},
		Kind:    "route",
		Note:    "mmap_wasm.go replaced: mmap_unix.go for wasip1, on the x/sys overlay's Mmap, Msync, Mlock, Munlock and Munmap (the host's mapping registry, host/MMAP.md) instead of ENOTSUP",
		Census:  []string{"blevesearch/bleve"},
	},
	// blevesearch/mmap-go v1.0.2 (blast), v1.0.4 (zincsearch) and v1.0.3
	// between them: mmap_unix.go names the unixes and there is no file for
	// wasip1. The file is byte-identical in the three.
	{
		Path: "github.com/blevesearch/mmap-go", Version: "v1.0.4",
		Add:    []string{"mmap_wasip1.go"},
		Kind:   "route",
		Note:   "mmap_wasip1.go: mmap_unix.go for wasip1, on the x/sys overlay's Mmap, Msync, Mlock, Munlock and Munmap (the host's mapping registry, host/MMAP.md)",
		Pin:    map[string]string{"mmap_unix.go": "0318525e43872f42dfdd0b55e9bb7f4a8625192ef40a01f14e6c52f3da8d395b"},
		Census: []string{"zincsearch/zincsearch"},
	},
	{
		Path: "github.com/blevesearch/mmap-go", Version: "v1.0.3", Share: "v1.0.4",
		Add:    []string{"mmap_wasip1.go"},
		Kind:   "route",
		Note:   "mmap_wasip1.go: mmap_unix.go for wasip1, on the x/sys overlay's Mmap, Msync, Mlock, Munlock and Munmap (the host's mapping registry, host/MMAP.md)",
		Pin:    map[string]string{"mmap_unix.go": "0318525e43872f42dfdd0b55e9bb7f4a8625192ef40a01f14e6c52f3da8d395b"},
		Census: []string{"mosuka/blast"},
	},
	{
		Path: "github.com/blevesearch/mmap-go", Version: "v1.0.2", Share: "v1.0.4",
		Add:    []string{"mmap_wasip1.go"},
		Kind:   "route",
		Note:   "mmap_wasip1.go: mmap_unix.go for wasip1, on the x/sys overlay's Mmap, Msync, Mlock, Munlock and Munmap (the host's mapping registry, host/MMAP.md)",
		Pin:    map[string]string{"mmap_unix.go": "0318525e43872f42dfdd0b55e9bb7f4a8625192ef40a01f14e6c52f3da8d395b"},
		Census: []string{"mosuka/blast"},
	},
	// edsrzf/mmap-go v1.0.0 (cockroach) and v1.1.0 (cubefs, lindb): the same
	// mmap_unix.go as blevesearch's v1.0.x, and no file for wasip1.
	{
		Path: "github.com/edsrzf/mmap-go", Version: "v1.0.0",
		Add:    []string{"mmap_wasip1.go"},
		Kind:   "route",
		Note:   "mmap_wasip1.go: mmap_unix.go for wasip1, on the x/sys overlay's Mmap, Msync, Mlock, Munlock and Munmap (the host's mapping registry, host/MMAP.md)",
		Pin:    map[string]string{"mmap_unix.go": "0318525e43872f42dfdd0b55e9bb7f4a8625192ef40a01f14e6c52f3da8d395b"},
		Census: []string{"cockroachdb/cockroach"},
	},
	{
		Path: "github.com/edsrzf/mmap-go", Version: "v1.1.0", Share: "v1.0.0",
		Add:    []string{"mmap_wasip1.go"},
		Kind:   "route",
		Note:   "mmap_wasip1.go: mmap_unix.go for wasip1, on the x/sys overlay's Mmap, Msync, Mlock, Munlock and Munmap (the host's mapping registry, host/MMAP.md)",
		Pin:    map[string]string{"mmap_unix.go": "0318525e43872f42dfdd0b55e9bb7f4a8625192ef40a01f14e6c52f3da8d395b"},
		Census: []string{"cubefs/cubefs"},
	},
	// edsrzf/mmap-go at the 2017 commit ledisdb pins: no file for wasip1, and
	// the functions take an address and a length and call syscall.Syscall.
	{
		Path: "github.com/edsrzf/mmap-go", Version: "v0.0.0-20170320065105-0bce6a688712",
		Add:    []string{"mmap_wasip1.go"},
		Kind:   "route",
		Note:   "mmap_wasip1.go: mmap_unix.go's five functions on the host's mapping registry itself (host/MMAP.md), since this release calls syscall and not x/sys",
		Pin:    map[string]string{"mmap_unix.go": "ba6d5a2944340cc050049ba934be23501c4ae3aa9f179947a2cd7e2fb809dd24", "msync_unix.go": "04f362cf13d7511cc48a3b71ed26623199e1e6582205a91640a2cbc43dca9521"},
		Census: []string{"ledisdb/ledisdb"},
	},
	// edsrzf/mmap-go v1.2.0 and the commit after it that prometheus, loki and
	// openGemini pin (its mmap_unix.go also names aix): they build for wasip1
	// as upstream ships them, and mmap_wasm.go (chosen by GOARCH) answers
	// ENOTSUP, as blevesearch's v1.2.0 does.
	{
		Path: "github.com/edsrzf/mmap-go", Version: "v1.2.0",
		Replace: map[string]string{"mmap_wasm.go": "092d8a755c0b133019f53b7753bc920bd93b8c6df4a3902a7a1dd6af1c0f6f4e"},
		Pin:     map[string]string{"mmap_unix.go": "0318525e43872f42dfdd0b55e9bb7f4a8625192ef40a01f14e6c52f3da8d395b"},
		Kind:    "route",
		Note:    "mmap_wasm.go replaced: mmap_unix.go for wasip1, on the x/sys overlay's Mmap, Msync, Mlock, Munlock and Munmap (the host's mapping registry, host/MMAP.md) instead of ENOTSUP",
		Census:  []string{"openGemini/openGemini"},
	},
	{
		Path: "github.com/edsrzf/mmap-go", Version: "v1.2.1-0.20241212181136-fad1cd13edbd", Share: "v1.2.0",
		Replace: map[string]string{"mmap_wasm.go": "092d8a755c0b133019f53b7753bc920bd93b8c6df4a3902a7a1dd6af1c0f6f4e"},
		Pin:     map[string]string{"mmap_unix.go": "bd11e950f0462389bba9dabebfd79039a45a5edd96ce6d8b2946a9c28d3e603f"},
		Kind:    "route",
		Note:    "mmap_wasm.go replaced: mmap_unix.go for wasip1, on the x/sys overlay's Mmap, Msync, Mlock, Munlock and Munmap (the host's mapping registry, host/MMAP.md) instead of ENOTSUP",
		Census:  []string{"openGemini/openGemini"},
	},
	// goleveldb v1.0.1-0.20220721030215-126854af5e6d (crossplane pins it):
	// file_storage_unix.go is the v1.0.0 file with a "//go:build" line
	// added, so it shares that overlay directory and takes the same edit.
	{
		Path: "github.com/syndtr/goleveldb", Version: "v1.0.1-0.20220721030215-126854af5e6d", Share: "v1.0.0",
		Add:    []string{"leveldb/storage/file_storage_wasip1.go"},
		Kind:   "route",
		Note:   "file_storage_unix.go for wasip1 (the v1.0.0 entry's file), its Flock call on the mangosim flock table",
		Pin:    map[string]string{"leveldb/storage/file_storage_unix.go": "a882255471f591b5cae07a3950f67dbc08592192efb7905e84e04d87495aa7c2"},
		Census: []string{"crossplane/crossplane"},
	},
	// moby/sys/user v0.4.0 (lakeFS pins it): lookup_unix.go names the unixes,
	// so idtools_unix.go (!windows) has no LookupUser on wasip1.
	{
		Path: "github.com/moby/sys/user", Version: "v0.4.0",
		Add:    []string{"lookup_wasip1.go"},
		Kind:   "add",
		Note:   "lookup_unix.go for wasip1: the lookups open /etc/passwd and /etc/group through os and fail with the open error where the node has no such file",
		Pin:    map[string]string{"lookup_unix.go": "6b9caaf7be4a17bc7b24c601f7237145cf18410e1ee3b293846a5d2b31affdee"},
		Census: []string{"treeverse/lakeFS"},
	},
	// moby/sys/user v0.4.1 (moby/go-archive v0.3.0 needs it, through its
	// idtools): lookup_unix.go is the v0.4.0 one with the old "// +build"
	// line dropped, so it shares that overlay directory and takes the same
	// edit.
	{
		Path: "github.com/moby/sys/user", Version: "v0.4.1", Share: "v0.4.0",
		Add:    []string{"lookup_wasip1.go"},
		Kind:   "add",
		Note:   "lookup_unix.go for wasip1 (the v0.4.0 entry's file): the lookups open /etc/passwd and /etc/group through os and fail with the open error where the node has no such file",
		Pin:    map[string]string{"lookup_unix.go": "f70dab20902073f80aff86179c8b8bc460c8135978148dfa0d50d6a2d7a60196"},
		Census: []string{"redpanda-data/connect", "weaviate/weaviate"},
	},

	// prometheus/procfs v0.10.1 (pebble/v2 v2.1.7 pins it, through
	// client_golang): fs_statfs_type.go builds for wasip1 and needs
	// syscall.Statfs_t. Upstream's fs_statfs_notype.go for wasip1, the type
	// file retagged (C5 entry B).
	{
		Path: "github.com/prometheus/procfs", Version: "v0.10.1",
		Add: []string{"fs_statfs_wasip1.go"},
		Pin: map[string]string{"fs_statfs_notype.go": "be00f8b235a4936744ae1618b71f560865b7eeef943d4444e33febc14e018b01"},
		Retag: map[string]Retag{
			"fs_statfs_type.go": {SHA256: "231faf8feeb243a9dc51a6351f3739e000d912d9228c0ae7b63a885c53f4d062", Line: "//go:build !netbsd && !openbsd && !solaris && !windows"},
		},
		Kind:   "retag",
		Note:   "fs_statfs_notype.go for wasip1 (isRealProc true, no statfs); fs_statfs_type.go retagged",
		Census: []string{"cockroachdb/pebble"},
	},

	// azblob internal/shared (reach fix E, syscall coverage round 2): mmf_unix.go
	// names the unixes, mmf_windows.go is chosen by file name and, from
	// v1.8.1, mmf_js.go wants js, so Mmb has no definition on wasip1 and
	// buffer_manager.go does not build. The four releases the census repos
	// pin have byte-identical mmf_unix.go and buffer_manager.go, so they
	// share one overlay directory.
	azblob("v1.6.4", "dolthub/dolt", "juicedata/juicefs"),
	azblob("v1.7.0", "velero-io/velero"),
	azblob("v1.8.2", "redpanda-data/connect"),
	azblob("v1.8.3", "kedacore/keda"),

	// Reach fix F (syscall coverage round 2, PR 3): upstream's own answer for
	// wasip1, in the three census repos this round clears.
	//
	// go-secure-stdlib/mlock v0.1.3 (openbao): mlock_unavail.go is upstream's
	// own answer for a platform without Mlockall (Supported false, LockMemory
	// nil). Its only constraint is `// +build darwin nacl netbsd plan9
	// windows`, the platforms without Mlockall: an explicit list wasip1 is not
	// on, and retag only appends !wasip1 to a constraint — compat has no edit
	// that adds a platform to one — so the file joins the wasip1 build as the
	// overlay copy mlock_unavail_wasip1.go (the azblob note's "Why not a
	// retag"). Giving wasip1 mlock_unix.go instead would set supported true and
	// make LockMemory call the x/sys overlay's no-op Mlockall: a lock nobody
	// holds (the plan's rejected alternative; TestRetagMutants plants it).
	{
		Path: "github.com/hashicorp/go-secure-stdlib/mlock", Version: "v0.1.3",
		Add:    []string{"mlock_unavail_wasip1.go"},
		Kind:   "add",
		Note:   "mlock_unavail.go for wasip1, as the overlay copy mlock_unavail_wasip1.go (upstream's own answer for a platform without Mlockall: Supported false, LockMemory nil; its constraint is // +build darwin nacl netbsd plan9 windows, the platforms without Mlockall, and retag only appends !wasip1 to a constraint)",
		Pin:    map[string]string{"mlock_unavail.go": "4d16f82abeca1f97e3fda9c29f07052cb30068ae80dd4961b5612f6678e50b0b"},
		Census: []string{"openbao/openbao"},
	},
	// adrg/xdg v0.4.0 (pachyderm): the base-directory tables are per platform,
	// paths_unix.go and internal/pathutil/pathutil_unix.go are the unix ones,
	// and neither names wasip1, so homeDir, initDirs, Exists and ExpandHome
	// (the census errors, in pathutil.go's callers) have no definition; and a
	// retag cannot join them, it only removes wasip1 from a constraint. They
	// join as the overlay copies paths_wasip1.go and
	// internal/pathutil/pathutil_wasip1.go.
	{
		Path: "github.com/adrg/xdg", Version: "v0.4.0",
		Add:    []string{"paths_wasip1.go", "internal/pathutil/pathutil_wasip1.go"},
		Kind:   "add",
		Note:   "paths_unix.go and internal/pathutil/pathutil_unix.go for wasip1, as the overlay copies paths_wasip1.go and internal/pathutil/pathutil_wasip1.go (the XDG base-directory tables from $XDG_CONFIG_HOME, $XDG_DATA_HOME and $HOME, and Exists and ExpandHome from os.Stat; neither names wasip1 and retag only removes it from a constraint)",
		Pin:    map[string]string{"paths_unix.go": "3f442df0cb70e09d2be8c20ff7f0350c65a1d78948bc67625a8b688de6adc77b", "internal/pathutil/pathutil_unix.go": "3a257f9fb21312accfd879a5109141da9f1a725348595e821f7ba50d285cdffa"},
		Census: []string{"pachyderm/pachyderm"},
	},
	// prometheus/client_golang v1.21.0 (temporal): the process collector is
	// declared per platform, and upstream's own wasip1 file of v1.21.0,
	// process_collector_wasip1_js.go, is kept out of wasip1 builds by its
	// _js file-name suffix (it asks for GOARCH=js), so canCollectProcess,
	// processCollect and describe have no definition. v1.21.1 renamed it to
	// process_collector_not_supported.go, whose name carries no suffix; that
	// file is added for wasip1, pinned at the v1.21.0 file it mirrors.
	{
		Path: "github.com/prometheus/client_golang", Version: "v1.21.0",
		Add:    []string{"prometheus/process_collector_not_supported.go"},
		Pin:    map[string]string{"prometheus/process_collector_wasip1_js.go": "50ee937889697018164411b68822bd206139767e70dab1cbf3fb069dda0438dd"},
		Kind:   "add",
		Note:   "prometheus/process_collector_not_supported.go for wasip1 (v1.21.1's file, byte for byte: canCollectProcess false, the collector answers \"process metrics not supported on this platform\"), pinned at v1.21.0's process_collector_wasip1_js.go, whose _js name suffix keeps it out of wasip1 builds",
		Census: []string{"temporalio/temporal"},
	},

	// Reach fix G (syscall coverage round 2, PR 7): gosigar and theine-go.
	// Their constructors and what each entry mirrors are in reachg.go.
	gosigar("v1.3.6", "pingcap/tidb"),
	theine("v0.6.2", "openfga/openfga"),

	// golang.org/x/sys/unix, every version: upstream has no wasip1 file in
	// unix/, so no importer builds. One declarations file (the plan document,
	// part B); the guard refuses a version whose unix/
	// gained a wasip1 file, other than the vgetrandom_unsupported.go that
	// v0.31.0 and later ship (it declares one unexported function, which the
	// overlay does not).
	{
		Path: "golang.org/x/sys", AnyVersion: true,
		Guard: NoWasip1Files("unix", "vgetrandom_unsupported.go"),
		Add:   []string{"unix/mangosim_wasip1.go"},
		Kind:  "add",
		Note:  "unix/ has no wasip1 file upstream: unix/mangosim_wasip1.go declares the errnos (aliases of syscall's), types and constants the census imports, and the plain syscall delegations",
		Census: []string{
			"otoolep/hraftd", "nats-io/nats-streaming-server", "lotusdblabs/lotusdb",
			"kubemq-io/kubemq-community", "polarismesh/polaris", "lindb/lindb",
			"cayleygraph/cayley", "FeatureBaseDB/featurebase", "openkruise/kruise",
			"dgraph-io/badger", "dgraph-io/ristretto", "lxc/incus",
		},
	},
	// gofrs/flock v0.8.1 (rosedb's lock): upstream's flock_unix.go has no
	// wasip1 file and calls syscall.Flock, LOCK_EX, LOCK_SH, LOCK_NB and
	// LOCK_UN, which stock wasip1 Go lacks. The locks are real: each one is
	// the host's flock table (host/MMAP.md), so a second Flock on the file
	// is refused while the first holds it.
	{
		Path:    "github.com/gofrs/flock",
		Version: "v0.8.1",
		Replace: map[string]string{"flock_unix.go": "bc464288a5bc3368a3b7639500a0f5e495b5443d30c63078b8da4c7a9d0b9f13"},
		Kind:    "route",
		Census:  []string{"rosedblabs/rosedb"},
		Note:    "flock_unix.go with syscall.Flock replaced by the host's mangosim.flock (SH, EX, NB and UN on the flock table; Lock and RLock retry every virtual millisecond)",
	},
}

// logrus is the entry for a release from v1.8.3 to v1.9.3, whose
// terminal_check_*.go files are byte-identical.
func logrus(version string, census ...string) Module {
	return Module{
		Path: "github.com/sirupsen/logrus", Version: version, Share: "v1.9.3",
		Add:  []string{"terminal_check_wasip1.go"},
		Kind: "stub",
		Note: "no terminal: terminal_check_no_terminal.go for wasip1; terminal_check_notappengine.go retagged",
		Pin:  map[string]string{"terminal_check_no_terminal.go": "3dc42eb54664ce50d5e3fbfd0766905158dabb671354ef8312bf4f3c73d5039c"},
		Retag: map[string]Retag{
			"terminal_check_notappengine.go": {SHA256: "7a9c6f07aff2ab6bafc003ce9ec2619a383ec8bbbdfc80fa38697a29ee149fce", Line: "// +build !appengine,!js,!windows,!nacl,!plan9"},
		},
		Census: census,
	}
}

// goleveldb is the leveldb/storage entry for a release whose
// file_storage_unix.go is the 0f750b7b... one.
func goleveldb(version string, census ...string) Module {
	return Module{
		Path: "github.com/syndtr/goleveldb", Version: version, Share: "v1.0.0",
		Add:    []string{"leveldb/storage/file_storage_wasip1.go"},
		Kind:   "route",
		Note:   "file_storage_unix.go for wasip1, its Flock call on the mangosim flock table",
		Census: census,
		Pin:    map[string]string{"leveldb/storage/file_storage_unix.go": "0f750b7bb6522fff64a859f0b9c9b0ce8de7710139dff58e1ee16addac035b07"},
	}
}

// azblob is the internal/shared entry for a release whose mmf_unix.go is the
// d5518562... one.
func azblob(version string, census ...string) Module {
	return Module{
		Path: "github.com/Azure/azure-sdk-for-go/sdk/storage/azblob", Version: version, Share: "v1.8.3",
		Add:    []string{"internal/shared/mmf_wasip1.go"},
		Kind:   "add",
		Note:   "internal/shared/mmf_wasip1.go for wasip1: Mmb, NewMMB (size zero bytes, a negative size EINVAL) and Delete (the buffer set to nil), the heap answer upstream gives js",
		Pin:    map[string]string{"internal/shared/mmf_unix.go": "d5518562d80bc073e13e3c7dda2fc3451a60fc34d7375cd5bd3e5fc7dde21e79"},
		Census: census,
	}
}

// clipboard is the entry for a release whose clipboard_unix.go is the sha
// given (v0.1.2 and v0.1.3 are byte-identical; v0.1.4's adds the powershell
// and trimDos bits). All take the same overlay file. No census.csv row
// carries this module; the entries come from the ten-session debugging
// study, which x7_test.go's studyEntries names.
func clipboard(version, unixSha string) Module {
	return Module{
		Path: "github.com/atotto/clipboard", Version: version, Share: "v0.1.4",
		Add:  []string{"clipboard_wasip1.go"},
		Kind: "stub",
		Note: "no clipboard: readAll and writeAll return missingCommands, clipboard_unix.go's error for a machine with no clipboard tool; from the ten-session debugging study (no census row carries this module)",
		Pin:  map[string]string{"clipboard_unix.go": unixSha},
	}
}

// termenv is the entry for a release whose termenv_other.go and
// termenv_unix.go are the shas given. The two releases share
// termenv_other.go's bytes, but their unix ColorProfile bodies differ (the
// TERM switch), so each has its own overlay directory.
func termenv(version, otherSha, unixSha string) Module {
	return Module{
		Path: "github.com/muesli/termenv", Version: version,
		Add:    []string{"termenv_wasip1.go"},
		Kind:   "stub",
		Note:   "no terminal: termenv_unix.go's ColorProfile for wasip1 (its body, byte for byte below the constraint: isTTY first, Ascii when the output is not a terminal, then GOOGLE_CLOUD_SHELL, COLORTERM and TERM as Linux reads them), termenv_other.go's foreground gray, background black and EnableVirtualTerminalProcessing a no-op",
		Pin:    map[string]string{"termenv_other.go": otherSha, "termenv_unix.go": unixSha},
		Census: []string{"minio/minio"},
	}
}

// bubbletea is the entry for a v1 release; tty_unix.go and signals_unix.go
// are byte-identical from v1.0.0 to v1.3.11, so all three share one overlay
// directory and one pin set.
func bubbletea(version string) Module {
	return Module{
		Path: "github.com/charmbracelet/bubbletea", Version: version, Share: "v1.3.11",
		Add:    []string{"tty_wasip1.go", "signals_wasip1.go"},
		Kind:   "stub",
		Note:   "the v1.3.11 entry's files (upstream's two pinned files are byte-identical): tty_unix.go's initInput and openInputTTY, tty_windows.go's suspend answer, signals_windows.go's listenForResize",
		Pin:    map[string]string{"tty_unix.go": "1206fdac0fc2d6940ec957f4c530638df2b6611de4a123cfdb99375bd7545f3f", "signals_unix.go": "3954426922ae0a399a29769ed8e85ace7c451f33bb835b7009336ed086e65bf3"},
		Census: []string{"minio/minio", "cockroachdb/cockroach"},
	}
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// retag rewrites the constraint line. A "// +build" line becomes a
// "//go:build" line (the go command then ignores the old form).
func retag(src []byte, rt Retag) ([]byte, error) {
	if rt.Line == "" {
		// An untagged upstream file: the retag is the constraint itself,
		// prepended where the go command reads one, so the file stops
		// building for wasip1. The bytes below are upstream's, unchanged.
		return append([]byte("//go:build !wasip1\n\n"), src...), nil
	}
	lines := strings.SplitAfter(string(src), "\n")
	for i, l := range lines {
		if strings.TrimRight(l, "\r\n") != rt.Line {
			continue
		}
		expr := strings.TrimPrefix(rt.Line, "//go:build ")
		if strings.HasPrefix(rt.Line, "// +build ") {
			// "// +build a,b,c" is a single AND term
			expr = strings.Join(strings.Split(strings.TrimPrefix(rt.Line, "// +build "), ","), " && ")
		}
		lines[i] = "//go:build (" + expr + ") && !wasip1\n"
		return []byte(strings.Join(lines, "")), nil
	}
	return nil, fmt.Errorf("constraint line %q not found", rt.Line)
}

// x7Only reports whether every entry for the module path is an X7 one. An X2
// module (bbolt, raft-wal) at an unknown version is an error of the strict
// Resolve, because the raft campaign cannot build without it. An X7 one only
// matters to the modules that fail without it, and a build list often holds
// it at a version nobody pinned (logrus in raft's), so it is skipped and
// reported instead.
func x7Only(path string) bool {
	n := 0
	for i := range Modules {
		if Modules[i].Path == path {
			if Modules[i].Kind == "" {
				return false
			}
			n++
		}
	}
	return n > 0
}

// listed is one module of a build list, as `go list -m -json` prints it.
type listed struct {
	Path    string  // module path
	Version string  // module version; "" for the main module
	Dir     string  // directory of the module on disk; "" if not downloaded
	Main    bool    // the module being built
	Replace *listed // module this one is replaced by; nil = no replace directive
}

// Resolve lists the build list of the module in dir (with modfile, if not
// empty) and returns the supported modules in it, with their directories in
// the module cache (downloading them if needed). A module in the build list
// at a version compat does not support is an error.
func Resolve(goCmd, dir, modfile string) (map[*Module]string, error) {
	found, _, _, _, err := resolve(goCmd, dir, modfile, true, Settings{}, Scope{})
	return found, err
}

// dirRepl is a module of the build list that a replace directive swaps for
// a directory named by an absolute path (Dir). The go command records that
// path in the binary's build info, so for a guest build (the virtual layout)
// writeFound points the replacement at a directory under VirtualRoot instead.
type dirRepl struct {
	Path    string // module path that a replace directive swaps
	Version string // version being replaced; "" = any
	Dir     string // absolute directory it is replaced with
}

// Skipped is a module of the build list that compat has an entry for, but
// does not overlay: it is at another version than the entries' (Version), it
// is the module being built and the entry's structural check failed on its
// tree (Main, Note), a replace directive swaps it for another module, a
// version or a directory (Target), or the Guard of its AnyVersion entry
// failed on the module directory (Note).
type Skipped struct {
	Path      string // module path
	Version   string // version in the build list; "" for the main module
	Supported string // version compat has an entry for
	Main      bool   // the module being built
	Target    string // what the build list replaces Path with, "" if nothing
	Note      string // why the AnyVersion entry's guard refused this version, why a vendor tree has none of the entry's directories, (with Target) why no entry applies to the replacement, or (with Main) why the entry's structural check failed on the module under test; "" if none
}

// dirEnv returns os.Environ() with PWD set to the absolute path of dir,
// followed by extra. os/exec updates PWD to cmd.Dir only when cmd.Env is nil;
// with a non-nil cmd.Env and a stale inherited PWD, the go command falls back
// to the kernel's symlink-resolved directory and reports resolved module paths
// that miss overlay keys under a symlinked path (such as macOS's /var).
func dirEnv(dir string, extra ...string) []string {
	env := os.Environ()
	if abs, err := filepath.Abs(dir); err == nil {
		env = append(env, "PWD="+abs)
	}
	return append(env, extra...)
}

// resolve is Resolve. Strict makes a known module at an unknown version an
// error (the X2 behaviour); otherwise it is reported in skipped and the other
// modules are still resolved, which is what `mangosim build` wants: it patches
// what it can and still explains the rest.
//
// dirs are the modules that a replace directive swaps for a directory given
// by an absolute path, whether compat knows them or not. env is added to the
// go commands' environment (GOWORK=off for a workspace, see workOff). s are
// the build's settings, whose -tags the structural check of the module under
// test and the AnyVersion guard read as the go command does. sc is the build
// whose packages the second way lists when the first cannot read the build
// list. list is why the build list was read the second way (pkgsNote plus the
// first line of the failure; "" = `go list -m all` read it).
// An entry whose overlay imports a package of a module compat has an entry
// for is applied only when that module's entry is applied too
// (withoutUnmet).
func resolve(goCmd, dir, modfile string, strict bool, s Settings, sc Scope, env ...string) (found map[*Module]string, skipped []Skipped, dirs []dirRepl, list string, err error) {
	cmdEnv := append(dirEnv(dir, "GOOS=", "GOARCH=", "GOFLAGS=-mod=mod"), env...)
	ms, dirs, stderr, err := listAll(goCmd, dir, modfile, cmdEnv)
	if err != nil || forcePkgs {
		// the caller's extra environment only (GOWORK=off): listPkgs sets the
		// platform of each of its listings itself, and a GOOS or GOARCH here
		// would come after its own and win, making both listings native
		pms, pdirs, perr := listPkgs(goCmd, dir, modfile, sc, env)
		if perr != nil {
			if err != nil {
				return nil, nil, nil, "", bothWaysFail(err, perr)
			}
			return nil, nil, nil, "", perr
		}
		ms, dirs = pms, pdirs
		if err != nil {
			list = pkgsNote + firstReason(stderr, err)
		}
	}
	found = map[*Module]string{}
	for _, m := range ms {
		match, known, err := lookup(m.Path, m.Version)
		if err != nil {
			return nil, nil, nil, "", err
		}
		if !known {
			continue
		}
		if r := m.Replace; r != nil && !m.Main {
			// A fork, a local path or another version of the module is built
			// instead of the one the build list selects. The same module at
			// a version with an entry is overlaid as that version (replacedBy);
			// a directory is overlaid in place when it is the module, at a
			// version an entry covers (dirReplaced); anything else never is,
			// and upstream is never fetched for it: the overlay's own
			// replace (to a copy of upstream) would outrank the fork's.
			if r.Version == "" {
				dm, rDir, why := dirReplaced(goCmd, dir, &m, s)
				if dm == nil {
					if strict && !x7Only(m.Path) {
						return nil, nil, nil, "", fmt.Errorf("compat: %s is replaced by %s in go.mod; overlay not applied: %s", m.Path, r.Path, why)
					}
					skipped = append(skipped, Skipped{Path: m.Path, Version: m.Version, Supported: supported(m.Path), Target: r.Path, Note: why})
					continue
				}
				found[dm] = rDir
				continue
			}
			rm, why, err := replacedBy(m.Path, m.Version, r.Path, r.Version)
			if err != nil {
				return nil, nil, nil, "", err
			}
			if rm == nil {
				target := r.Path
				if r.Version != "" {
					target += "@" + r.Version
				}
				if strict && !x7Only(m.Path) {
					return nil, nil, nil, "", fmt.Errorf("compat: %s is replaced by %s in go.mod; overlay not applied", m.Path, target)
				}
				skipped = append(skipped, Skipped{Path: m.Path, Version: m.Version, Supported: supported(m.Path), Target: target, Note: why})
				continue
			}
			// the replacement is the module the build uses: its version
			// and directory are what the entry's pins are checked against
			match = rm
			m.Version, m.Dir = r.Version, r.Dir
		}
		if m.Main {
			// The module under test has no version to pin. An entry for its
			// path applies when the tree is the one it was written for
			// (mainMatch, which fails closed), in place and only through
			// the overlay; the Prep carries it as MainOverlay.
			mm, _, why := mainMatch(m.Path, m.Dir, s)
			if mm == nil {
				skipped = append(skipped, Skipped{Path: m.Path, Supported: supported(m.Path), Main: true, Note: why})
				continue
			}
			found[mm] = m.Dir
			continue
		}
		if match == nil {
			if strict && !x7Only(m.Path) {
				return nil, nil, nil, "", fmt.Errorf("%s@%s: no wasip1 overlay for this version (supported: %s)", m.Path, m.Version, supported(m.Path))
			}
			skipped = append(skipped, Skipped{Path: m.Path, Version: m.Version, Supported: supported(m.Path)})
			continue
		}
		if m.Dir == "" {
			dl := exec.Command(goCmd, "mod", "download", "-json", m.Path+"@"+m.Version)
			dl.Dir = dir
			dl.Env = cmdEnv
			b, err := dl.Output()
			if err != nil {
				return nil, nil, nil, "", fmt.Errorf("go mod download %s@%s: %v", m.Path, m.Version, err)
			}
			var d listed
			if err := json.Unmarshal(b, &d); err != nil {
				return nil, nil, nil, "", err
			}
			m.Dir = d.Dir
		}
		if why := match.guard(m.Dir, s); why != "" {
			if strict && !x7Only(m.Path) {
				return nil, nil, nil, "", fmt.Errorf("%s@%s: overlay not applied: %s", m.Path, m.Version, why)
			}
			skipped = append(skipped, Skipped{Path: m.Path, Version: m.Version, Supported: supported(m.Path), Note: why})
			continue
		}
		found[match] = m.Dir
	}
	// An overlay whose import of a module compat knows is not answered by
	// that module's own overlay would fail a build that works without it.
	why := func(path string) string {
		for _, s := range skipped {
			if s.Path != path {
				continue
			}
			switch {
			case s.Target != "":
				return s.Path + "@" + s.Version + " is replaced by " + s.Target + " in the build list: " + s.Note
			case s.Note != "":
				return s.Note
			}
			return s.Path + " at " + s.Version + ", which has no entry; supported: " + s.Supported
		}
		return path + " is not in the build list"
	}
	if err := withoutUnmet(found, &skipped, strict, why); err != nil {
		return nil, nil, nil, "", err
	}
	dirs = slices.DeleteFunc(dirs, func(d dirRepl) bool { return inPlacePath(found, d.Path) })
	return found, skipped, dirs, list, nil
}

// listAll is the build list of the module in dir, the way resolve reads it
// first: `go list -m -json all` (with modfile instead of go.mod when not
// empty), in the order the go command prints it: the main module first, then
// the others in path order. dirs are the modules that a replace directive
// swaps for a directory named by an absolute path, whether compat knows them
// or not. stderr is the go command's stderr, for the error a build list that
// cannot be read either way reports. env is the command's environment; the
// caller computes it once, so both ways run in the same one.
func listAll(goCmd, dir, modfile string, env []string) (ms []listed, dirs []dirRepl, stderr string, err error) {
	args := []string{"list", "-m", "-json"}
	if modfile != "" {
		args = append(args, "-modfile="+modfile)
	}
	args = append(args, "all")
	cmd := exec.Command(goCmd, args...)
	cmd.Dir = dir
	cmd.Env = env
	var se bytes.Buffer
	cmd.Stderr = &se
	out, err := cmd.Output()
	stderr = strings.TrimSpace(se.String())
	if err != nil {
		if stderr != "" {
			return nil, nil, stderr, fmt.Errorf("go list -m all: %v: %s", err, stderr)
		}
		return nil, nil, stderr, fmt.Errorf("go list -m all: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var m listed
		if derr := dec.Decode(&m); derr != nil {
			return nil, nil, stderr, derr
		}
		if r := m.Replace; r != nil && r.Version == "" && filepath.IsAbs(r.Path) && !m.Main {
			d := r.Dir
			if d == "" {
				d = r.Path
			}
			dirs = append(dirs, dirRepl{Path: m.Path, Version: m.Version, Dir: d})
		}
		ms = append(ms, m)
	}
	return ms, dirs, stderr, nil
}

// supported lists the versions Modules has entries for, "any version" for an
// AnyVersion one.
func supported(p string) string {
	var vs []string
	for _, m := range Modules {
		if m.Path == p {
			if m.AnyVersion {
				vs = append(vs, "any version")
			} else {
				vs = append(vs, m.Version)
			}
		}
	}
	return strings.Join(vs, ", ")
}

// KeyFormat is part of every cache key over what this package writes (mangosim
// env's compat directory): bump it when the code that writes an overlay
// changes in a way SourcesHash does not see.
const KeyFormat = "compat-7" // 2: a module replaced by itself at a version with an entry is overlaid; 3: the module under test is overlaid in place when its entry's structural check passes; 4: vendor mode is decided as the go command does (never in workspace mode, --mod= and quoted GOFLAGS read), an overlay whose import needs another entry is applied only with it, and the structural check reads the build's -tags; 5: the mangosim env key covers the build's -tags and -mod (one Settings value), so a dependency's guard verdict is not reused across tags; 6: go subprocesses in resolve and workOff carry PWD=dir, so a module reached through a symlink gets overlay keys matching the go command's path spelling; 7: a local-path directory replace whose tree matches an entry (mainMatch) is overlaid in place

// SourcesHash is the sha256 of what the overlays are made of: every file of
// the _overlay tree (as writeFound reads it) and every entry of Modules with
// its pins. Two mangosim versions with the same SourcesHash and KeyFormat write
// the same overlay for the same build list.
func SourcesHash() string {
	h := sha256.New()
	err := fs.WalkDir(overlayFiles, "_overlay", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(overlayFiles, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "file %s %d\n", p, len(b))
		h.Write(b)
		return nil
	})
	if err != nil {
		fmt.Fprintf(h, "walk error %v\n", err)
	}
	for i := range Modules {
		m := &Modules[i]
		// fmt prints maps in key order; a Guard is code, which KeyFormat covers
		fmt.Fprintf(h, "entry %q %q %q %v %v %v %q %v %q %v\n", m.Path, m.Version, m.Add, m.Replace, m.Retag, m.Pin, m.Share, m.AnyVersion, m.Kind, m.Guard != nil)
	}
	return hex.EncodeToString(h.Sum(nil))
}
