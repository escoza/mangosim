// Command linked is a guest that links package crashtest but never calls
// CrashRecover, Ack or RunKV, though it builds the kit's values
// (crashtest TestEventOnlyGuestImportsNoCrash): it imports no crash call.
package main

import (
	"fmt"

	"go.escoza.com/mangosim/mangosim/crashtest"
)

func main() {
	c := &crashtest.Crash{Dir: "/tmp"}
	fmt.Println(c.Dir, c.Crashed(), len(c.Acked()))
	w := crashtest.KVWorkload{Ops: 1, Open: func(string) (crashtest.KVStore, error) { return crashtest.KVStore{}, nil }}
	fmt.Println(w.Ops, w.Open != nil, crashtest.RuleAckedSurvives)
}
