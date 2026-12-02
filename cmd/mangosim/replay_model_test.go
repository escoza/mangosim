package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// parseHeader is the header of a trace file whose header line is the JSON
// object j, read as every replay site reads it (host.ReadTraceFile).
func parseHeader(t *testing.T, j string) host.Header {
	t.Helper()
	const body = "0.000000000 sim x\n"
	sum := sha256.Sum256([]byte(body)) // every writer records it; the parser checks it
	j = `{"trace_sha256":"` + hex.EncodeToString(sum[:]) + `",` + strings.TrimPrefix(j, "{")
	h, _, err := host.ReadTraceFile([]byte("# mangosim-trace-header "+j+"\n"+body), host.TraceForView)
	if err != nil {
		t.Fatalf("ReadTraceFile(%s): %v", j, err)
	}
	return h
}

// The disk model of a raft replay (mangosim replay, -from, fork replays, the
// nightly's confirmations: all build options in optionsFromHeader): seeded
// from the header (absent = strict, never the default), then the fault
// plan's args, then the trace's args on top (R4: a recorded flag wins, in
// both spellings).
func TestReplayOptionsDiskModel(t *testing.T) {
	const base = `"guest_sha256":"g","host":"h","go":"go1","seed":2`
	const fork = `,"fork":{"base":2,"at":"2s","seed":102}`
	for _, c := range []struct {
		name, j string
		want    disk.Model
	}{
		{"absent, no flags: strict", `{` + base + `,"args":["-seed","2"]}`, disk.Strict},
		{"recorded ext4+linux, no flags", `{` + base + `,"args":["-seed","2"],"disk":"ext4+linux"}`, disk.Linux},
		// btrfs is an alias of linux (disk.ParseFsyncErr): an old trace
		// recorded with it replays under linux.
		{"recorded xfs+btrfs, no flags", `{` + base + `,"args":["-seed","2"],"disk":"xfs+btrfs"}`, disk.Model{FS: disk.FSXFS, FsyncErr: disk.FsyncErrLinux}},
		{"recorded ext4+btrfs, no flags", `{` + base + `,"args":["-seed","2"],"disk":"ext4+btrfs"}`, disk.Linux},
		{"fork trace, recorded ext4+linux", `{` + base + `,"args":["-seed","102","-branch","2s","-base","2"],"disk":"ext4+linux"` + fork + `}`, disk.Linux},
		{"fork trace, absent", `{` + base + `,"args":["-seed","102","-branch","2s","-base","2"]` + fork + `}`, disk.Strict},
		{"args -fs win over the header", `{` + base + `,"args":["-seed","2","-fs","xfs"],"disk":"posix+posix"}`, disk.Model{FS: disk.FSXFS}},
		{"args -fs=posix -fsyncerr=posix win", `{` + base + `,"args":["-seed","2","-fs=posix","-fsyncerr=posix"],"disk":"ext4+linux"}`, disk.Strict},
		{"args -fsyncerr win, fs from the header", `{` + base + `,"args":["-seed","2","-fsyncerr","posix"],"disk":"ext4+linux"}`, disk.Model{FS: disk.FSExt4}},
		{"absent, old -swarm trace's drawn -fsyncerr linux", `{` + base + `,"args":["-seed","2","-fsyncerr","linux"]}`, disk.Model{FsyncErr: disk.FsyncErrLinux}},
		{"plan args over the header", `{` + base + `,"args":["-seed","2"],"disk":"ext4+linux","plan":{"format":"mangosim-fault-plan","version":1,"seed":2,"args":["-fsyncerr","posix"],"faults":[]}}`, disk.Model{FS: disk.FSExt4}},
		{"old plan args -fsyncerr btrfs over the header", `{` + base + `,"args":["-seed","2"],"disk":"posix+posix","plan":{"format":"mangosim-fault-plan","version":1,"seed":2,"args":["-fsyncerr","btrfs"],"faults":[]}}`, disk.Model{FsyncErr: disk.FsyncErrLinux}},
		{"trace args over plan args", `{` + base + `,"args":["-seed","2","-fsyncerr","linux"],"disk":"ext4+posix","plan":{"format":"mangosim-fault-plan","version":1,"seed":2,"args":["-fsyncerr","posix"],"faults":[]}}`, disk.Linux},
	} {
		ho, err := optionsFromHeader(parseHeader(t, c.j), io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := (disk.Model{FS: ho.o.FS, FsyncErr: ho.o.FsyncErr}); got != c.want {
			t.Errorf("%s: replay runs %v, want %v", c.name, got, c.want)
		}
	}
}
