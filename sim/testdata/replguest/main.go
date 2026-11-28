// Command replguest is a tiny replicated store for the fault-coverage tests:
// node 0 is the leader, nodes 1 and 2 are followers, node 3 is the client.
// The client PUTs ten keys and prints "ACK <key>" when the leader answers.
// A follower prints "APPLIED <key>" when a forwarded write reaches it.
//
// The planted bug (the default): the leader forwards fire-and-forget, with no
// retry, and acknowledges before any follower has the write. -fixed forwards
// synchronously with retry and acknowledges after both followers applied it.
//
// A partition that only holds segments cannot expose the bug: the forward is
// late, never lost. A dropped segment or a killed follower can.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"net"
	"time"

	"go.escoza.com/mangosim/simnet"
)

var nw = simnet.Net{}

func main() {
	id := flag.Int("id", 0, "node id")
	fixed := flag.Bool("fixed", false, "forward synchronously with retry")
	delay := flag.Duration("delay", 0, "client: wait this long before the first request (a service that waits for readiness)")
	flag.Parse()
	switch {
	case *id == 0:
		leader(*fixed)
	case *id <= 2:
		follower()
	default:
		time.Sleep(*delay)
		client()
	}
}

func follower() {
	ln, err := nw.Listen(9000)
	if err != nil {
		panic(err)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer c.Close()
			line, err := bufio.NewReader(c).ReadString('\n')
			if err != nil {
				return
			}
			var key string
			fmt.Sscanf(line, "PUT %s", &key)
			fmt.Println("APPLIED", key)
			fmt.Fprintln(c, "OK")
		}()
	}
}

func forward(to int, key string, wait time.Duration, sync bool) bool {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	c, err := nw.Dial(ctx, "tcp", fmt.Sprintf("n%d:9000", to))
	if err != nil {
		return false
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(wait))
	if _, err := fmt.Fprintf(c, "PUT %s\n", key); err != nil {
		return false
	}
	if sync { // wait for the follower's answer
		_, err = bufio.NewReader(c).ReadString('\n')
		return err == nil
	}
	return true
}

func leader(fixed bool) {
	ln, err := nw.Listen(8000)
	if err != nil {
		panic(err)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			continue
		}
		go func(c net.Conn) {
			defer c.Close()
			line, err := bufio.NewReader(c).ReadString('\n')
			if err != nil {
				return
			}
			var key string
			fmt.Sscanf(line, "PUT %s", &key)
			for _, f := range []int{1, 2} {
				if fixed {
					for !forward(f, key, 300*time.Millisecond, true) {
						time.Sleep(50 * time.Millisecond)
					}
				} else {
					go forward(f, key, 300*time.Millisecond, false) // fire and forget
				}
			}
			fmt.Fprintln(c, "OK")
		}(c)
	}
}

func client() {
	for i := 0; i < 10; i++ {
		key := fmt.Sprintf("k%d", i)
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			c, err := nw.Dial(ctx, "tcp", "n0:8000")
			ok := false
			if err == nil {
				c.SetDeadline(time.Now().Add(2 * time.Second))
				fmt.Fprintf(c, "PUT %s\n", key)
				_, err = bufio.NewReader(c).ReadString('\n')
				ok = err == nil
				c.Close()
			}
			cancel()
			if ok {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		fmt.Println("ACK", key)
		time.Sleep(150 * time.Millisecond)
	}
	fmt.Println("DONE")
	time.Sleep(time.Hour)
}
