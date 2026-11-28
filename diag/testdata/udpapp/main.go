// Command udpapp uses UDP only through a dependency (the statsd case).
package main

import "udpdep"

func main() { _, _ = udpdep.Statsd("127.0.0.1:8125") }
