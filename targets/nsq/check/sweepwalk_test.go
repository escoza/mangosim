package check

// Re-check a sweep root's fail traces with this checker, for A/B between
// revisions (the sweep itself judged them with the nsq target and the config's
// Net; here Config{} fails the torn-phantom excuse closed, identically on
// both sides of a comparison). Off unless NSQ_SWEEP_DIR names a root, on a
// box that has one.

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestSweepFailTraces(t *testing.T) {
	root := os.Getenv("NSQ_SWEEP_DIR")
	if root == "" {
		t.Skip("NSQ_SWEEP_DIR not set")
	}
	n := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "trace.txt.gz" || !strings.Contains(path, "/fail/") {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		z, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		b, err := io.ReadAll(z)
		if err != nil {
			return err
		}
		if i := bytes.IndexByte(b, '\n'); i >= 0 && bytes.HasPrefix(b, []byte("#")) {
			b = b[i+1:] // the header line, not part of the body
		}
		seed, _ := strconv.Atoi(filepath.Base(filepath.Dir(path)))
		r := Check(b, Config{Servers: 1})
		fmt.Printf("seed=%d ok=%v violations=%d excused=%d classes=%s %s\n",
			seed, r.OK(), len(r.Violations), len(r.Excused), classes(r), r.Summary())
		n++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatalf("no fail traces under %s", root)
	}
	fmt.Printf("checked=%d\n", n)
}
