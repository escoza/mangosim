// Command linked is a guest that links package crashtest but never calls
// CrashRecover or Ack (crashtest TestEventOnlyGuestImportsNoCrash): it
// imports no crash call.
package main

import (
	"fmt"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

func main() {
	c := &crashtest.Crash{Dir: "/tmp"}
	fmt.Println(c.Dir, c.Crashed(), len(c.Acked()))
}
