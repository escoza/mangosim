// Command evguest emits invariant-kit events for the sim tests. -mode picks
// what: ok (a clean history), malformed (an event line the kit cannot parse),
// slowlin (a kv history porcupine cannot decide quickly), dup (a duplicate
// effect and a malformed line: a violation wins), hog (a clean history, then
// 64 MiB kept live: past a 32 MiB -mem cap the guest dies out of memory),
// crash (a clean history, then a panic: exit 2 under any cap).
package main

import (
	"flag"
	"fmt"
	"os"

	"go.escoza.com/mangosim/mangosim"
)

func main() {
	mode := flag.String("mode", "ok", "ok, malformed, slowlin, dup, hog or crash")
	flag.Parse()
	switch *mode {
	case "ok":
		mangosim.Event("effect", "id", "a")
		mangosim.Event("ack", "id", "a")
	case "malformed":
		mangosim.Event("effect", "id", "a")
		fmt.Fprintln(os.Stdout, "EV effect id")
	case "dup":
		mangosim.Event("effect", "id", "a")
		mangosim.Event("effect", "id", "a")
		fmt.Fprintln(os.Stdout, "EV effect id")
	case "slowlin":
		for i := 0; i < 40; i++ {
			mangosim.Event("kv.inv", "id", fmt.Sprint("p", i), "op", "put", "key", "k", "val", fmt.Sprint("v", i))
		}
		mangosim.Event("kv.inv", "id", "r1", "op", "get", "key", "k")
		mangosim.Event("kv.ok", "id", "r1", "val", "v3")
		mangosim.Event("kv.inv", "id", "r2", "op", "get", "key", "k")
		mangosim.Event("kv.ok", "id", "r2", "val", "v7")
		for i := 0; i < 40; i++ {
			mangosim.Event("kv.ok", "id", fmt.Sprint("p", i))
		}
		mangosim.Event("kv.inv", "id", "r3", "op", "get", "key", "k")
		mangosim.Event("kv.ok", "id", "r3", "val", "nope")
	case "hog":
		mangosim.Event("effect", "id", "a")
		mangosim.Event("ack", "id", "a")
		keep := make([][]byte, 64)
		for i := range keep {
			keep[i] = make([]byte, 1<<20)
			for j := 0; j < len(keep[i]); j += 4096 {
				keep[i][j] = byte(i)
			}
		}
		fmt.Println("HOGGED", len(keep), len(keep[63]))
	case "crash":
		mangosim.Event("effect", "id", "b")
		mangosim.Event("ack", "id", "b")
		panic("evguest crash") // exit 2, well under any cap the tests set
	}
}
