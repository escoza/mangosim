// Command probeguest exercises the simulated disk through the stock os
// package on wasip1: MkdirAll, ReadFile, ReadDir, OpenFile, Truncate, Seek,
// Write, Sync (file and directory), Rename, Stat, Remove. It appends
// numbered records, acknowledging each only after fsync (unless -nosync),
// and on start recovers the valid prefix of the log.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

func must(err error) {
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
}

func syncDir(p string) {
	d, err := os.Open(p)
	must(err)
	must(d.Sync())
	d.Close()
}

func main() {
	nosync := flag.Bool("nosync", false, "acknowledge records without fsync")
	osync := flag.Bool("osync", false, "open the log and the config tmp file with O_SYNC instead of calling fsync")
	flag.Parse()
	must(os.MkdirAll("/data/sub", 0o755))
	syncDir("/")
	syncDir("/data")

	b, _ := os.ReadFile("/data/log")
	n, valid := 0, 0
	for {
		want := fmt.Sprintf("rec %d\n", n)
		if !bytes.HasPrefix(b[valid:], []byte(want)) {
			break
		}
		valid += len(want)
		n++
	}
	cfg, _ := os.ReadFile("/data/cfg")
	var names []string
	ents, err := os.ReadDir("/data")
	must(err)
	for _, e := range ents {
		names = append(names, e.Name())
	}
	fmt.Printf("RECOVER %d torn=%d cfg=%q dir=%s\n", n, len(b)-valid, cfg, strings.Join(names, ","))

	f, err := os.OpenFile("/data/log", os.O_RDWR|os.O_CREATE, 0o644)
	must(err)
	must(f.Truncate(int64(valid)))
	_, err = f.Seek(int64(valid), 0)
	must(err)
	must(f.Sync())
	syncDir("/data")
	if *osync {
		// O_SYNC: every write is durable when it returns; no fsync calls.
		// The config uses nats-server's writeAtomically: an O_SYNC tmp file,
		// rename, then a directory fsync.
		f.Close()
		f, err = os.OpenFile("/data/log", os.O_RDWR|os.O_SYNC|os.O_APPEND, 0o644)
		must(err)
	}
	for i := n; ; i++ {
		_, err := f.Write([]byte(fmt.Sprintf("rec %d\n", i)))
		must(err)
		if !*nosync && !*osync {
			must(f.Sync())
		}
		fmt.Println("ACK", i)
		if i%5 == 0 && *osync {
			t, err := os.OpenFile("/data/cfg.tmp", os.O_CREATE|os.O_WRONLY|os.O_TRUNC|os.O_SYNC, 0o644)
			must(err)
			_, err = t.Write([]byte(fmt.Sprintf("cfg %d", i)))
			must(err)
			t.Close()
			must(os.Rename("/data/cfg.tmp", "/data/cfg"))
			syncDir("/data")
			fmt.Println("CFGACK", i)
		} else if i%5 == 0 {
			// atomic config replace: write tmp, fsync, rename, fsync dir
			must(os.WriteFile("/data/cfg.tmp", []byte(fmt.Sprintf("cfg %d", i)), 0o644))
			t, err := os.OpenFile("/data/cfg.tmp", os.O_RDWR, 0)
			must(err)
			if !*nosync {
				must(t.Sync())
			}
			t.Close()
			must(os.Rename("/data/cfg.tmp", "/data/cfg"))
			if !*nosync {
				syncDir("/data")
			}
			fmt.Println("CFGACK", i)
			st, err := os.Stat("/data/cfg")
			must(err)
			if st.Size() == 0 || st.IsDir() {
				fmt.Println("ERR stat", st.Size())
			}
		}
		if i%7 == 0 {
			must(os.WriteFile("/data/sub/junk", []byte("x"), 0o644))
			must(os.Remove("/data/sub/junk"))
		}
		time.Sleep(10 * time.Millisecond)
	}
}
