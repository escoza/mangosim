// Command mkoverlay writes the wasip1 build overlay (package compat) for a
// module's build list and prints the go flags that use it:
//
//	go run ./compat/mkoverlay -modfile targets/raft/modfiles/raft-x2.mod -o /tmp/x2ov
//	  -> -modfile=/tmp/x2ov/mangosim.mod -overlay=/tmp/x2ov/overlay.json
//	GOOS=wasip1 GOARCH=wasm go build $(that) -trimpath -buildvcs=false -tags mangosim_x2 -o raft-x2.wasm ./raftguest
//
// -tests adds the edits that `go test` of the overlaid modules needs.
//
// By default the overlay patches copies of the modules under -o
// (compat.Write), which every go command can use, go test and go vet
// included; a binary's build info names the copies, so the binary depends on
// -o. -guest is for a guest's `go build -trimpath` only (compat.WriteGuest):
// the patched modules, and those the modfile replaces by absolute path, sit
// at fixed virtual paths (compat.VirtualRoot), so the wasm does not depend on
// -o, on the checkout path or on the module cache location. go test and go
// vet cannot use -guest flags. Rerun mkoverlay -guest after adding or
// removing a file in a directory that the modfile replaces by absolute path.
package main

import (
	"flag"
	"fmt"
	"os"

	"go.escoza.com/mangosim/compat"
	"go.escoza.com/mangosim/internal/goenv"
)

func main() {
	modfile := flag.String("modfile", "", "modfile of the build (default go.mod)")
	out := flag.String("o", "mangosim-overlay", "output directory")
	tests := flag.Bool("tests", false, "include the edits for testing the overlaid modules themselves")
	guest := flag.Bool("guest", false, "for a guest's go build only: fixed virtual module paths, so the wasm does not depend on -o or the checkout path (go test and go vet cannot use the flags)")
	flag.Parse()
	gocmd, err := goenv.Tool()
	if err != nil {
		fmt.Fprintln(os.Stderr, "mkoverlay:", err)
		os.Exit(1)
	}
	write := compat.Write
	if *guest {
		write = compat.WriteGuest
	}
	bd, err := write(gocmd, ".", *modfile, *out, *tests)
	if err != nil {
		fmt.Fprintln(os.Stderr, "mkoverlay:", err)
		os.Exit(1)
	}
	fmt.Printf("-modfile=%s -overlay=%s\n", bd.Modfile, bd.Overlay)
}
