// Command guest is one node of the kv cluster. Build it twice:
//
//	GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -o guest.wasm ./guest   (simulated)
//	go build -o guest-native ./guest                          (native baseline)
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"go.escoza.com/mangosim/kv"
)

func main() {
	id := flag.Int("id", 0, "node id")
	fixed := flag.Bool("fixed", false, "use the version check (no planted bug)")
	mode := flag.String("mode", "kv", "kv | bench | cpu")
	puts := flag.Int("puts", 6, "puts per node")
	keys := flag.Int("keys", 2, "key space")
	gap := flag.Duration("gap", 300*time.Millisecond, "max think time between puts")
	dump := flag.Duration("dump", 8*time.Second, "when to print FINAL")
	bench := flag.Int("bench", 2000, "bench requests")
	exit := flag.Bool("exit", false, "exit after FINAL / bench")
	flag.Parse()

	cfg := kv.Config{
		ID: *id, N: 3, Fixed: *fixed, Puts: *puts, Keys: *keys, Gap: *gap,
		DumpAt: *dump, Mode: *mode, Bench: *bench, ExitAfterDump: *exit,
		Logf: func(f string, a ...any) { fmt.Fprintf(os.Stdout, f+"\n", a...) },
	}
	ctx := context.Background()
	if *exit {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		if *mode == "bench" && *id != 1 {
			// non-driver nodes just serve until killed
			ctx = context.Background()
		}
	}
	if err := kv.Run(ctx, cfg, newNet(*id)); err != nil {
		fmt.Fprintln(os.Stderr, "run:", err)
		os.Exit(1)
	}
}

func newNet(id int) kv.Net { return mkNet(id) }
