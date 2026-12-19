// Package usname is a docs companion for the microsecond-name failure of
// docs/troubleshooting.md: a store that names files by the microsecond
// (time.Now().UnixNano()/1000), creates each with O_EXCL and writes some KB
// into it before naming the next one. Natively the calls in between take
// microseconds, so two names differ; with the exec disk-call latencies off
// (MANGOSIM_WRITE_LAT=0 MANGOSIM_OP_LAT=0) the clock moves 1 ns per read at
// the default MANGOSIM_CLOCK_STEP, a time.Now() is two reads, so the second
// file gets the first one's name until about 500 time.Now() calls separate
// them; the defaults (a write waits 8us and a metadata call 2us) separate
// every name. It has no non-test code and one planted bug behind
// MANGOSIM_DEMO_BUG (TestUsNamesDup chooses the same microsecond twice on
// purpose, so a run with the switch on fails at the O_EXCL refusal whatever
// the latencies do, and runs a one-create control with it off); the two
// tests without the switch are the whole point, and README.md quotes the
// runs under each setting.
package usname

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The shape of the store: usNameFiles files in a row, each named by the
// microsecond of a clock read and created with O_EXCL, usNameBytes written
// into it with no fsync, then the next one named.
const (
	usNameFiles = 100
	usNameBytes = 64 << 10
)

// TestUsNamesBuffered writes each file as a 4 KiB buffered writer would, in
// 16 writes of 4 KiB. The verdict under each setting is README.md's table.
func TestUsNamesBuffered(t *testing.T) {
	writeUsNames(t, 4<<10)
}

// TestUsNamesOneWrite writes each file in one write, as a snapshot written
// whole: the least a store does between two names. The verdict under each
// setting is README.md's table.
func TestUsNamesOneWrite(t *testing.T) {
	writeUsNames(t, usNameBytes)
}

// TestUsNamesDup is the defaults' adversarial control: a real collision must
// stay a failure. With MANGOSIM_DEMO_BUG unset it is the control — one
// create, which must succeed whatever the clock and the latencies do — and
// passes; with the switch (the examples' bug variable, the one environment
// variable that reaches the guest) it plants the bug: the same name created
// again on purpose, so O_EXCL refuses the second create and the run fails
// naming it, with the defaults on as without them, since no latency can
// excuse a name the store chose twice. The exec-side row is
// TestUsNamesDupCaught in cmd/mangosim.
func TestUsNamesDup(t *testing.T) {
	dir := t.TempDir()
	name := fmt.Sprint(time.Now().UnixNano() / 1000)
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatalf("create %s with O_EXCL: %v", name, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if os.Getenv("MANGOSIM_DEMO_BUG") == "" {
		return
	}
	// The bug: the same microsecond again, on purpose. A store that reuses a
	// name is broken whatever the clock does, and O_EXCL is what shows it.
	f, err = os.OpenFile(filepath.Join(dir, name), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatalf("file 2: create %s with O_EXCL: %v (a real collision, not the clock)", name, err)
	}
	f.Close()
	t.Fatalf("file 2: create %s twice with O_EXCL succeeded twice: the disk allowed a duplicate name", name)
}

// writeUsNames is the store's shape: name a file by the microsecond, create
// it with O_EXCL, write usNameBytes in chunk-sized writes with no fsync,
// close it, and repeat usNameFiles times. A name that repeats is the
// failure, and O_EXCL is what shows it: the create refuses the name, as a
// store that creates its files this way refuses (or, without O_EXCL,
// overwrites) its own file. seen only names the earlier file in the message.
func writeUsNames(t *testing.T, chunk int) {
	t.Helper()
	dir := t.TempDir()
	buf := bytes.Repeat([]byte{'u'}, chunk)
	seen := map[string]int{} // each file's name and its number
	for i := 1; i <= usNameFiles; i++ {
		name := fmt.Sprint(time.Now().UnixNano() / 1000)
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			t.Fatalf("file %d: create %s with O_EXCL: %v (file %d was named %s; %d-byte writes)",
				i, name, err, seen[name], name, chunk)
		}
		seen[name] = i
		for n := 0; n < usNameBytes; n += chunk {
			if _, err := f.Write(buf); err != nil {
				t.Fatalf("file %d: write: %v", i, err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatalf("file %d: close: %v", i, err)
		}
	}
}
