package shrinkkey

// Under MANGOSIM_FAULTS=disk, TestTwoErrors fails two different ways: two or
// more disk errors end the process with os.Exit(1) and no file:line (as
// log.Fatal does), so mangosim shrink -exec keys it as the bare "fail";
// exactly one error is a t.Fatal at a location, "fail (a_test.go:N)".

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestTwoErrors(t *testing.T) {
	p := filepath.Join(t.TempDir(), "data")
	errs := 0
	for i := 0; i < 300; i++ {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			errs++
			continue
		}
		if _, err := f.Write([]byte("mango mango mango\n")); err != nil {
			errs++
		}
		if err := f.Sync(); err != nil {
			errs++
		}
		f.Close()
		if _, err := os.ReadFile(p); err != nil {
			errs++
		}
	}
	if errs >= 2 {
		fmt.Println("too many disk errors:", errs)
		os.Exit(1)
	}
	if errs == 1 {
		t.Fatal("exactly one disk error")
	}
}
