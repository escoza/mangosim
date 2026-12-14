//go:build unix

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestInitAgentsWriteFailureCleanup: a write that fails after CreateTemp
// returns the error, leaves no .AGENTS.md.* temp file and keeps the original
// AGENTS.md bytes. The write fails because RLIMIT_FSIZE is 1 byte and SIGXFSZ
// is ignored. The limit is set in a child process only: this test binary again
// with MANGOSIM_TEST_INIT_RLIMIT holding the package directory, which prints
// the error or "no error". A limit on the test process would also cover the
// testing package's own testlog writes (one such write failed a unit-gate
// shard on 2026-12-13), so the parent never changes its rlimit and checks it.
func TestInitAgentsWriteFailureCleanup(t *testing.T) {
	if dir := os.Getenv("MANGOSIM_TEST_INIT_RLIMIT"); dir != "" {
		p := initPlanFor(t, dir)
		signal.Ignore(syscall.SIGXFSZ)
		var lim syscall.Rlimit
		initMust(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &lim))
		lim.Cur = 1
		initMust(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &lim))
		if err := initWriteAgents(p); err != nil {
			fmt.Println(err)
		} else {
			fmt.Println("no error")
		}
		return
	}
	root, dirs := initModuleDir(t, "pkg")
	ap := filepath.Join(root, "AGENTS.md")
	const old = "# A\nkeep\n"
	initMust(t, os.WriteFile(ap, []byte(old), 0o644))

	var before syscall.Rlimit
	initMust(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &before))
	cmd := exec.Command(os.Args[0], "-test.run=^TestInitAgentsWriteFailureCleanup$", "-test.count=1")
	cmd.Env = append(os.Environ(), "MANGOSIM_TEST_INIT_RLIMIT="+dirs[0])
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	var after syscall.Rlimit
	initMust(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &after))
	if after != before {
		t.Errorf("this process's RLIMIT_FSIZE moved from %+v to %+v", before, after)
	}
	if err != nil {
		t.Fatalf("child: %v\n%s%s", err, se.String(), so.String())
	}
	errText, _, _ := strings.Cut(so.String(), "\n")
	if errText == "no error" {
		t.Fatalf("initWriteAgents under RLIMIT_FSIZE=1: no error")
	}
	if !strings.Contains(errText, ap) {
		t.Errorf("error %q does not name %s", errText, ap)
	}
	ents, rerr := os.ReadDir(root)
	if rerr != nil {
		t.Fatal(rerr)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".AGENTS.md.") {
			t.Errorf("failed write left the temp file %s", e.Name())
		}
	}
	if b, rerr := os.ReadFile(ap); rerr != nil || string(b) != old {
		t.Errorf("%s holds %q (read error %v), want unchanged %q", ap, b, rerr, old)
	}
}
