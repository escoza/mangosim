// Command eventonly is a guest that uses only mangosim.Event
// (crashtest TestEventOnlyGuestImportsNoCrash): it imports no crash call.
package main

import "go.escoza.com/mangosim/mangosim"

func main() { mangosim.Event("hello", "n", 1) }
