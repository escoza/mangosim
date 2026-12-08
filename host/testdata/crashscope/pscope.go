package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"go.escoza.com/mangosim/mangosim/mmap"
)

// pscope is the two-scope mode of the plan-equals-seeded test
// (TestCrashScopePlanImageEqualsSeeded) and the no-live-effect test
// (TestCrashScopeNoLiveEffect). Scope 1 (/tmp/s) maps the synced file m
// twice (a, b) and stores through both, one store stored back between two
// candidates, and writes w unsynced; after each candidate it notes what b
// and a hold before any host call on m (o1: only the host's own pull at a
// candidate can change them), then msyncs and unmaps both. Between the
// scopes /tmp/s is removed durably, so the disk outside scope 2 is the same
// whether or not scope 1 crashed. Scope 2 (/tmp/t) maps the synced file n, stores, and writes u
// unsynced. Each digest lists the scope directory after its crash_end
// (dig).
func pscope() {
	armOK("/tmp/s")
	syncFile("/tmp/s/m", string(make([]byte, 4096)))
	syncDir("/tmp/s")
	f, err := os.OpenFile("/tmp/s/m", os.O_RDWR, 0)
	must(err)
	a, err := mmap.Map(f, 0, 4096, true)
	must(err)
	b, err := mmap.Map(f, 0, 4096, true)
	must(err)
	var o1 []string
	see := func() { o1 = append(o1, fmt.Sprintf("%d.%d.%d.%d", b[0], b[1000], a[1000], b[2000])) }
	a[0] = 'A'
	b[1000] = 'B'
	a[1000] = 'C' // both mappings stored to byte 1000: the first mapping's wins at a pull
	must(os.Mkdir("/tmp/s/d0", 0o755))
	see()
	a[2000] = 'S'
	must(os.Mkdir("/tmp/s/d1", 0o755))
	see()
	a[2000] = 0 // stored back: a pull between the two stores dirties its sector
	must(os.Mkdir("/tmp/s/d2", 0o755))
	see()
	must(os.WriteFile("/tmp/s/w", bytes.Repeat([]byte("w"), 1500), 0o644))
	must(os.Mkdir("/tmp/s/d3", 0o755))
	see()
	must(mmap.Sync(a))
	must(mmap.Sync(b))
	must(mmap.Unmap(a))
	must(mmap.Unmap(b))
	must(f.Close())
	k1 := crashEnd()
	s := dig("/tmp/s")
	// Scope 2's image is the whole disk, and its crash draws over every
	// unsynced sector of it, scope 1's leftovers included: scope 1's grafted
	// tree when it crashed, its live tree when it did not. Removing /tmp/s
	// durably makes the disk outside scope 2 the same either way, which
	// TestCrashScopePlanImageEqualsSeeded's "only scope 2's point" row needs
	// (it fails if this guest keeps /tmp/s). The msyncs above are not needed
	// for that.
	must(os.RemoveAll("/tmp/s"))
	syncDir("/tmp")

	armOK("/tmp/t")
	syncFile("/tmp/t/n", string(make([]byte, 4096)))
	syncDir("/tmp/t")
	g, err := os.OpenFile("/tmp/t/n", os.O_RDWR, 0)
	must(err)
	c, err := mmap.Map(g, 0, 4096, true)
	must(err)
	var o2 []string
	c[100] = 'C'
	must(os.Mkdir("/tmp/t/d0", 0o755))
	o2 = append(o2, fmt.Sprintf("%d", c[100]))
	c[3000] = 'D'
	must(os.WriteFile("/tmp/t/u", bytes.Repeat([]byte("u"), 1500), 0o644))
	must(os.Mkdir("/tmp/t/d1", 0o755))
	o2 = append(o2, fmt.Sprintf("%d", c[3000]))
	k2 := crashEnd()
	fmt.Printf("RESULT k1=%d s=%s o1=%s k2=%d t=%s o2=%s\n", k1, s, strings.Join(o1, ","), k2, dig("/tmp/t"), strings.Join(o2, ","))
}

// noarm never opens a scope: it writes and syncs f, maps it, stores, writes
// g unsynced and makes a directory: "RESULT f=<digest of /tmp/s>".
func noarm() {
	must(os.MkdirAll("/tmp/s", 0o755))
	syncFile("/tmp/s/f", string(make([]byte, 4096)))
	f, err := os.OpenFile("/tmp/s/f", os.O_RDWR, 0)
	must(err)
	a, err := mmap.Map(f, 0, 4096, true)
	must(err)
	a[0] = 'A'
	must(os.WriteFile("/tmp/s/g", []byte("gggg"), 0o644))
	must(os.Mkdir("/tmp/s/d", 0o755))
	fmt.Printf("RESULT f=%s\n", dig("/tmp/s"))
}

// dig is dir's entries in order, each "name:len:sum:pos" (sum: the bytes'
// sum; pos: the offsets of the nonzero bytes, summed mod 4099), or "name/"
// for a directory, ";"-joined; "-" when dir is missing.
func dig(dir string) string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "-"
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, e.Name()+"/")
			continue
		}
		bs, err := os.ReadFile(dir + "/" + e.Name())
		must(err)
		var sum, pos int
		for i, x := range bs {
			sum += int(x)
			if x != 0 {
				pos = (pos + i + 1) % 4099
			}
		}
		out = append(out, fmt.Sprintf("%s:%d:%d:%d", e.Name(), len(bs), sum, pos))
	}
	return strings.Join(out, ";")
}

// pkid is the child-mapping mode (the exec build): it arms /tmp/s, syncs
// m, runs a child (kidmap) that maps m, stores 'K' at byte 0 and never
// syncs, makes 5 directories (candidates), then reads m's byte 0 while the
// child lives and before any crash: "RESULT read=<byte> k=<k>". Only the
// host's own pull of the child's mapping can show 'K' to that read.
func pkid(mode string) {
	if mode == "kidmap" {
		f, err := os.OpenFile("/tmp/s/m", os.O_RDWR, 0)
		must(err)
		mp, err := mmap.Map(f, 0, 4096, true)
		must(err)
		mp[0] = 'K'
		fmt.Println("mapped")
		time.Sleep(10 * time.Second)
		return
	}
	armOK("/tmp/s")
	syncFile("/tmp/s/m", string(make([]byte, 4096)))
	syncDir("/tmp/s")
	c := exec.Command(os.Args[0], "-mode", "kidmap")
	out, err := c.StdoutPipe()
	must(err)
	must(c.Start())
	line, err := bufio.NewReader(out).ReadString('\n')
	must(err)
	if line != "mapped\n" {
		must(fmt.Errorf("child said %q", line))
	}
	for i := range 5 {
		must(os.Mkdir(fmt.Sprintf("/tmp/s/d%d", i), 0o755))
	}
	bs, err := os.ReadFile("/tmp/s/m")
	must(err)
	must(c.Process.Kill())
	_ = c.Wait()
	fmt.Printf("RESULT read=%d k=%d\n", bs[0], crashEnd())
}
