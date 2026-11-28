// Command diskstate is a test guest for the persistent disk fault kinds
// (host.DiskFault; host TestDiskStatesGuest*, shrink TestShrinkDiskStates).
//
// On boot it creates /data (4096 bytes) and /x durably if they are missing
// and prints READY. Then every 100 ms of virtual time it runs one step of
// ops and prints their results (ok, or the errno: ENOSPC, EIO, EROFS, ...):
//
//	STEP <i> w=<overwrite 8 bytes at 0 through the open file>
//	         t=<truncate the file to 8192 (then back to 4096)>
//	         s=<fsync the file>
//	         rd=<read 512 bytes at 2048 through a fresh read-only open>
//	         st=<stat /data> op=<open /data read-write>
//	         c=<create /new-<i>> m=<mkdir /dir-<i>> r=<rename /x to /x2 and back>
package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

func res(err error) string {
	if err == nil {
		return "ok"
	}
	for _, e := range []struct {
		n string
		e syscall.Errno
	}{{"ENOSPC", syscall.ENOSPC}, {"EIO", syscall.EIO}, {"EROFS", syscall.EROFS}, {"ENOENT", syscall.ENOENT}, {"EEXIST", syscall.EEXIST}} {
		if errors.Is(err, e.e) {
			return e.n
		}
	}
	return "other"
}

func must(err error) {
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
}

func syncDir() {
	d, err := os.Open("/")
	must(err)
	must(d.Sync())
	d.Close()
}

func main() {
	if _, err := os.Stat("/data"); err != nil {
		f, err := os.OpenFile("/data", os.O_CREATE|os.O_RDWR, 0o644)
		must(err)
		_, err = f.Write(make([]byte, 4096))
		must(err)
		must(f.Sync())
		f.Close()
		x, err := os.Create("/x")
		must(err)
		must(x.Sync())
		x.Close()
		syncDir()
	}
	f, err := os.OpenFile("/data", os.O_RDWR, 0)
	must(err)
	fmt.Println("READY")
	for i := 0; ; i++ {
		time.Sleep(100 * time.Millisecond)
		_, w := f.WriteAt([]byte(fmt.Sprintf("step%04d", i)), 0)
		t := f.Truncate(8192)
		if t == nil {
			f.Truncate(4096)
		}
		s := f.Sync()
		rd := func() error {
			g, err := os.Open("/data")
			if err != nil {
				return err
			}
			defer g.Close()
			_, err = g.ReadAt(make([]byte, 512), 2048)
			return err
		}()
		_, st := os.Stat("/data")
		op := func() error {
			g, err := os.OpenFile("/data", os.O_RDWR, 0)
			if err == nil {
				g.Close()
			}
			return err
		}()
		c := func() error {
			g, err := os.Create(fmt.Sprintf("/new-%d", i))
			if err == nil {
				g.Close()
			}
			return err
		}()
		m := os.Mkdir(fmt.Sprintf("/dir-%d", i), 0o755)
		r := os.Rename("/x", "/x2")
		if r == nil {
			r = os.Rename("/x2", "/x")
		}
		fmt.Printf("STEP %d w=%s t=%s s=%s rd=%s st=%s op=%s c=%s m=%s r=%s\n",
			i, res(w), res(t), res(s), res(rd), res(st), res(op), res(c), res(m), res(r))
	}
}
