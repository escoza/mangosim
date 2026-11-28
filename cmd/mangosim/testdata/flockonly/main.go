// Command flockonly calls syscall.Flock and no other name of the stdoverlay
// syscall set, so the only mangosim.* import its wasm has from that set's
// replacements is mangosim.flock (plus the set's marker; TestBuildStdSyscall).
package main

import (
	"fmt"
	"syscall"
)

func main() { fmt.Println(syscall.Flock(3, syscall.LOCK_EX|syscall.LOCK_NB)) }
