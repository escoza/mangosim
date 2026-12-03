// reachlock_mobyuser_test.go is the guest test of the moby/sys/user v0.4.0
// lookup overlay (lookup_wasip1.go, upstream's lookup_unix.go for wasip1):
// TestReachFixCStubs copies it into a probe module over the package's API.
// The node has no /etc/passwd or /etc/group, so every lookup fails with the
// open error, as the module does on any system without the files, and none
// reports a user or group; with the files planted, the lookups read them.

package main

import (
	"errors"
	"os"
	"syscall"
	"testing"

	"github.com/moby/sys/user"
)

func TestReachMobyUserLookup(t *testing.T) {
	lookups := []struct {
		name string
		call func() error
	}{
		{"LookupUser", func() error { _, err := user.LookupUser("root"); return err }},
		{"LookupUid", func() error { _, err := user.LookupUid(0); return err }},
		{"CurrentUser", func() error { _, err := user.CurrentUser(); return err }},
		{"LookupGroup", func() error { _, err := user.LookupGroup("root"); return err }},
		{"LookupGid", func() error { _, err := user.LookupGid(0); return err }},
		{"CurrentGroup", func() error { _, err := user.CurrentGroup(); return err }},
	}
	for _, l := range lookups {
		err := l.call()
		if err == nil {
			t.Errorf("%s succeeded on a node with no passwd or group file", l.name)
		}
		if !errors.Is(err, syscall.ENOENT) {
			t.Errorf("%s without the file: %v, want ENOENT", l.name, err)
		}
	}
	if err := os.MkdirAll("/etc", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("/etc/passwd", []byte("root:x:0:0:root:/root:/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("/etc/group", []byte("root:x:0:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	u, err := user.LookupUser("root")
	if err != nil || u.Uid != 0 || u.Name != "root" {
		t.Errorf("LookupUser with /etc/passwd planted: %+v, %v", u, err)
	}
	if _, err := user.LookupUid(0); err != nil {
		t.Errorf("LookupUid(0) with /etc/passwd planted: %v", err)
	}
	if _, err := user.LookupUser("nobody"); err != user.ErrNoPasswdEntries {
		t.Errorf("LookupUser of a user the file lacks: %v, want ErrNoPasswdEntries", err)
	}
	if g, err := user.LookupGid(0); err != nil || g.Name != "root" {
		t.Errorf("LookupGid(0) with /etc/group planted: %+v, %v", g, err)
	}
}
