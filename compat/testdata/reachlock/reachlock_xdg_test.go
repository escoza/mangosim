// reachlock_xdg_test.go is the guest test of the adrg/xdg v0.4.0 adds
// (upstream's paths_unix.go and internal/pathutil/pathutil_unix.go for
// wasip1, as paths_wasip1.go and internal/pathutil/pathutil_wasip1.go):
// TestRetagUnderHost copies it into a probe module over the package's API.
// ConfigHome is $XDG_CONFIG_HOME where the host's env passes one, else
// $HOME/.config from the HOME it passes, and a $HOME-prefixed value reaches
// pathutil's ExpandHome through xdgPath (the census errors were ExpandHome
// and Exists in internal/pathutil, with the path tables gone with them;
// Exists os.Stats the base dirs at init, and Unique filters by it).

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/adrg/xdg"
)

func TestReachXdg(t *testing.T) {
	home := xdg.Home
	if home == "" {
		t.Fatal("xdg.Home is empty: HOME did not reach the guest")
	}
	want := os.Getenv("XDG_CONFIG_HOME")
	if want == "" {
		want = filepath.Join(home, ".config")
	}
	if want[0] == '$' {
		// pathutil.ExpandHome, through xdgPath: a value starting in ~ or
		// $HOME is expanded against Home.
		want = filepath.Join(home, want[5:])
	}
	if xdg.ConfigHome != want {
		t.Errorf("ConfigHome = %q, want %q", xdg.ConfigHome, want)
	}
	fmt.Printf("REACH XDG home=%s confighome=%s\n", home, xdg.ConfigHome)
}
