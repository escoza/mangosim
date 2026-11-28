// Package symlink is the fixture of TestExecSymlinkFixture (bug hunt
// 2026-11-03, BH9): fixtures reached through symlinks inside the package
// directory. testdata/ holds (committed symlinks):
//
//	link.txt   -> real.txt        a file link: copied
//	dirlink    -> sub             a directory link: copied
//	loop       -> .               a cycle (testdata itself): skipped, warned
//	escape.txt -> ../../tz/tz_test.go  outside the package: skipped, warned
//	broken.txt -> missing.txt     a broken link: skipped, warned
package symlink

import (
	"os"
	"testing"
)

func TestReadLink(t *testing.T) {
	for _, f := range []string{"testdata/link.txt", "testdata/dirlink/f.txt", "testdata/sub/f.txt"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != "hello\n" {
			t.Fatalf("%s: got %q", f, b)
		}
	}
}
