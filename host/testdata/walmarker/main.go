// Command walmarker is the cross-file positive control's guest
// (host/crossfile_test.go, plan fault-kinds-1120 (c)): a log A (/data/a)
// and markers B (/data/marker-<n>). It recovers first: A's records are
// read in order up to the first that is not record n+1, the markers are
// listed, and it prints "state b=<n|absent> a=<records>", b the largest
// marker present. The invariant is "B present => record in A": a line
// with b=<n> and a < n is a hit (the record the present marker names is
// missing). It then cuts A to its intact records, removes every marker
// and scratch file and syncs both, so the next crash judges only what this run adds, and
// loops -rounds times: append record n to A, create -scratch empty files,
// create marker-<n>, sleep -period; every -sync rounds (0 = never) fsync
// A, never the directory. Then "DONE".
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const recLen = 16 // "rec 000001", spaces, "\n"

func record(n int) []byte {
	r := []byte(fmt.Sprintf("rec %06d", n))
	r = append(r, bytes.Repeat([]byte(" "), recLen-1-len(r))...)
	return append(r, '\n')
}

func main() {
	rounds := flag.Int("rounds", 400, "records to append")
	period := flag.Duration("period", 10*time.Millisecond, "sleep after each record and marker")
	sync := flag.Int("sync", 0, "fsync A (never the directory) every this many rounds (0 = never)")
	scratch := flag.Int("scratch", 0, "empty files created after each record, before its marker")
	flag.Parse()
	if err := os.MkdirAll("/data", 0o755); err != nil {
		fmt.Println("ERR mkdir:", err)
		return
	}
	data, _ := os.ReadFile("/data/a")
	a := 0
	for len(data) >= recLen && bytes.Equal(data[:recLen], record(a+1)) {
		a, data = a+1, data[recLen:]
	}
	ents, err := os.ReadDir("/data")
	if err != nil {
		fmt.Println("ERR readdir:", err)
		return
	}
	b := -1
	for _, e := range ents {
		if s, ok := strings.CutPrefix(e.Name(), "marker-"); ok {
			if n, err := strconv.Atoi(s); err == nil && n > b {
				b = n
			}
		}
	}
	bs := "absent"
	if b >= 0 {
		bs = strconv.Itoa(b)
	}
	fmt.Printf("state b=%s a=%d\n", bs, a)
	f, err := os.OpenFile("/data/a", os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		fmt.Println("ERR open:", err)
		return
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "marker-") || strings.HasPrefix(e.Name(), "s-") {
			os.Remove("/data/" + e.Name())
		}
	}
	if err := f.Truncate(int64(a * recLen)); err != nil {
		fmt.Println("ERR truncate:", err)
		return
	}
	d, err := os.Open("/data")
	if err != nil {
		fmt.Println("ERR open dir:", err)
		return
	}
	if f.Sync() != nil || d.Sync() != nil {
		fmt.Println("ERR sync")
		return
	}
	for n := a + 1; n <= a+*rounds; n++ {
		if _, err := f.WriteAt(record(n), int64((n-1)*recLen)); err != nil {
			fmt.Println("ERR append:", err)
			return
		}
		for i := 0; i < *scratch; i++ {
			s, err := os.Create(fmt.Sprintf("/data/s-%d-%d", n, i))
			if err != nil {
				fmt.Println("ERR scratch:", err)
				return
			}
			s.Close()
		}
		m, err := os.Create(fmt.Sprintf("/data/marker-%d", n))
		if err != nil {
			fmt.Println("ERR marker:", err)
			return
		}
		m.Close()
		time.Sleep(*period)
		if *sync > 0 && (n-a)%*sync == 0 && f.Sync() != nil {
			fmt.Println("ERR sync")
			return
		}
	}
	fmt.Println("DONE")
}
