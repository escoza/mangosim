package diag

import (
	"fmt"
	"sort"
	"strings"
)

// DocsFile is the repository path of the page every doc link points into.
// Tests read the page at this path; what is printed is DocsURL, since the
// path exists only inside a checkout.
const DocsFile = "docs/troubleshooting.md"

// DocsBase is the URL of the repository's files on its default branch. Every
// doc link mangosim prints is DocsBase plus a repository path, so the link
// resolves for a user who has no checkout (a user module that depends on
// mangosim).
const DocsBase = "https://github.com/escoza/mangosim/blob/main/"

// DocsURL is the address of DocsFile: where every printed doc link points.
const DocsURL = DocsBase + DocsFile

// classRow is one row of the class table: everything the report says about a
// class besides the compiler's own message.
type classRow struct {
	class  Class  // the class this row describes
	anchor string // heading anchor in DocsFile that explains the class
	fix    string // one-line known fix or workaround
	limit  bool   // a limit of wasip1 or mangosim, not a problem that also fails natively; picks wording only, never an exit code (Compare decides that)
}

// classes is the class table: one row per Class constant (TestClassTable).
// Several fixes are "no fix today": the features that would remove the
// failure (mangosim plan X2 to X5) are not built, and the text says so.
var classes = []classRow{
	{CGO, "cgo", "cgo cannot work on wasm; use a pure-Go library, or put the cgo files behind //go:build cgo with a pure-Go fallback", true},
	{Mmap, "mmap", "wasip1 has no mmap; use plain file reads and writes or memory, or guard the mmap code with //go:build !wasip1", true},
	{Flock, "flock", "wasip1 has no flock; a simulated node is one process, so drop the lock or guard it with //go:build !wasip1", true},
	{UDP, "udp", "builds and does not fail, but Go's wasip1 net is an in-process fake: UDP packets from net.ListenUDP, DialUDP or net.Dial never reach another node; open the socket with simnet.ListenPacket (go.escoza.com/mangosim/simnet) behind a transport interface, or use TCP", true},
	{Exec, "exec", "builds, but a guest cannot start a process (exec: executable file not found); put the exec call behind an interface and stub it in the simulated build", true},
	{Syscall, "syscall", "only the calls WASI preview 1 provides exist; guard the call with //go:build !wasip1 or find a pure-Go path", true},
	{NoPort, "noport", "modernc.org/libc and modernc.org/memory are C transpiled to pure Go with per-OS/arch files and no wasip1/wasm port; this is not cgo and CGO_ENABLED does not help; for SQLite use github.com/ncruces/go-sqlite3 v0.36.0 or later, which builds for wasip1 unchanged: see go.escoza.com/mangosim/compat/X4.md (build tag sqlite3_dotlk, delete a stale <db>.lock at startup, journal_mode=TRUNCATE, synchronous=FULL); for anything else keep it behind your own interface and use a file or in-memory store in the simulated build", true},
	{Arch, "arch", "the name is declared only in files for listed processor types (GOARCH), and wasm is not one of them; add a file for wasm (often a copy of the 64-bit one), or keep the package out of the simulated build", true},
	{OSHelper, "oshelper", "the name is declared only in files for listed operating systems, and wasip1 is not one of them; add a file for wasip1 (often a copy of the generic or unix one), or keep the package out of the simulated build", true},
	{Pattern, "pattern", "not a wasip1 problem: go could not find the package or pattern; check the path, the directory and go.mod (go's message is above)", false},
	{Vet, "vet", "go vet's finding, on which go test fails with or without mangosim; fix the code it points at (or give go test -vet=off)", false},
	{Other, "other", "see the compiler message; the package probably has no wasip1 support (check its build tags)", true},
}

// row is the class table's row for c; a class without a row reads as Other.
func row(c Class) classRow {
	for _, r := range classes {
		if r.class == c {
			return r
		}
	}
	return row(Other)
}

// Doc is the link to the section of DocsURL that explains class c.
func Doc(c Class) string { return DocsURL + "#" + row(c).anchor }

// Fix is the one-line known fix or workaround for a class in a package.
func Fix(c Class, pkg string) string {
	if strings.HasPrefix(pkg, "go.etcd.io/bbolt") || strings.HasPrefix(pkg, "github.com/hashicorp/raft-boltdb") {
		return "bbolt needs mmap and flock, which wasip1 lacks; use a store without mmap (a file-based or in-memory log and stable store) in the simulated build"
	}
	if c == CGO {
		// the fix names the module: the build can fail on a dependency the
		// caller never wrote (DataDog/zstd under old badger), and "cgo cannot
		// work on wasm" alone does not say which module is the one to replace
		return pkg + " needs cgo, which wasip1 lacks; use a pure-Go library, or put the cgo files behind //go:build cgo with a pure-Go fallback"
	}
	return row(c).fix
}

// String prints the report: failures first, then run-time warnings. verbose
// appends the raw go build output.
func (r *Report) Format(verbose bool) string {
	var b strings.Builder
	if len(r.Failures) > 0 {
		fmt.Fprintf(&b, "mangosim: %d package%s fail%s to build for GOOS=wasip1 GOARCH=wasm\n", len(r.Failures), plural(len(r.Failures)), map[bool]string{true: "", false: "s"}[len(r.Failures) != 1])
		writeGroups(&b, r.Failures)
	}
	if r.Unparsed != "" {
		fmt.Fprintf(&b, "mangosim: go build failed and no package could be blamed; raw output:\n%s", r.Unparsed)
	}
	if len(r.Warnings) > 0 {
		fmt.Fprintf(&b, "\nmangosim: %d warning%s: builds, but fails or does nothing useful when run\n", len(r.Warnings), plural(len(r.Warnings)))
		writeGroups(&b, r.Warnings)
	}
	if verbose && r.Stderr != "" {
		fmt.Fprintf(&b, "\n--- go list stderr ---\n%s", r.Stderr)
	}
	if verbose && r.Raw != "" {
		fmt.Fprintf(&b, "\n--- raw go build output ---\n%s", r.Raw)
		if !strings.HasSuffix(r.Raw, "\n") {
			b.WriteString("\n")
		}
	}
	return strings.TrimPrefix(b.String(), "\n")
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// writeGroups prints findings sorted by class, then package, and the fix and
// docs link once after each run of findings that share them.
func writeGroups(b *strings.Builder, fs []Finding) {
	fs = append([]Finding(nil), fs...)
	sort.SliceStable(fs, func(i, j int) bool {
		if fs[i].Class != fs[j].Class {
			return fs[i].Class < fs[j].Class
		}
		return fs[i].Package < fs[j].Package
	})
	for i, f := range fs {
		fmt.Fprintf(b, "\n[%s] %s\n", f.Class, f.Package)
		if f.Pos != "" {
			fmt.Fprintf(b, "  at:  %s\n", f.Pos)
		}
		for j, m := range f.Msgs {
			if j == 3 {
				fmt.Fprintf(b, "  ... and %d more\n", len(f.Msgs)-3)
				break
			}
			fmt.Fprintf(b, "  msg: %s\n", m)
		}
		if len(f.Via) > 0 {
			fmt.Fprintf(b, "  via: %s\n", strings.Join(f.Via, " -> "))
		}
		if i+1 == len(fs) || fs[i+1].Class != f.Class || fs[i+1].Fix != f.Fix {
			fmt.Fprintf(b, "  fix: %s\n  doc: %s\n", f.Fix, Doc(f.Class))
		}
	}
}
