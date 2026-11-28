// Command udpprobe exercises simnet's UDP PacketConn from a wasip1 guest
// (host/udp_test.go runs it, 3 nodes). Node 0 is the server, nodes 1 and 2
// are clients. Each case prints "OK <case> ..." or "FAIL <case>: ..." lines.
//
//	-case echo      clients send 5 datagrams each to 10.0.0.1:9000, node 0
//	                echoes them; clients print how many came back
//	-case order     node 1 sends 200 numbered datagrams of varying sizes in a
//	                burst to node 0, which prints ORDER got= dups= inv= bad=
//	-case semantics datagram boundaries and truncation, read deadlines, bind
//	                errors, ephemeral ports, loopback, TCP to an ip address
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"time"

	"go.escoza.com/mangosim/simnet"
)

var (
	id = flag.Int("id", 0, "node id")
	cs = flag.String("case", "echo", "echo | semantics")
)

func fail(c, f string, a ...any) { fmt.Printf("FAIL %s: %s\n", c, fmt.Sprintf(f, a...)) }

func must(err error) {
	if err != nil {
		fmt.Println("ERR", err)
		os.Exit(1)
	}
}

func main() {
	flag.Parse()
	n := simnet.Net{}
	switch *cs {
	case "echo":
		echo(n)
	case "semantics":
		semantics(n)
	case "order":
		order(n)
	default:
		fmt.Println("ERR unknown case", *cs)
		os.Exit(1)
	}
}

func echo(n simnet.Net) {
	if *id == 0 {
		pc, err := n.ListenPacket("udp", ":9000")
		must(err)
		buf := make([]byte, 2048)
		for {
			k, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			fmt.Printf("SERVER from %s %q\n", from, buf[:k])
			pc.WriteTo(buf[:k], from)
		}
	}
	time.Sleep(100 * time.Millisecond)
	pc, err := n.ListenPacket("udp", ":0")
	must(err)
	srv := &net.UDPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 9000}
	got := 0
	buf := make([]byte, 64)
	for i := 0; i < 5; i++ {
		_, err := pc.WriteTo([]byte(fmt.Sprintf("hello-%d-%d", *id, i)), srv)
		must(err)
		pc.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		k, from, err := pc.ReadFrom(buf)
		if err != nil {
			fmt.Printf("CLIENT %d msg %d: %v\n", *id, i, err)
			continue
		}
		got++
		time.Sleep(20 * time.Millisecond)
		fmt.Printf("CLIENT %d msg %d: %q from %s\n", *id, i, buf[:k], from)
	}
	fmt.Printf("DONE %d got=%d\n", *id, got)
}

func semantics(n simnet.Net) {
	switch *id {
	case 0:
		server(n)
	case 1:
		client(n)
	}
}

func server(n simnet.Net) {
	c := "semantics"
	l, err := n.Listen(7000)
	must(err)
	go func() {
		cn, err := l.Accept()
		if err != nil {
			return
		}
		io.Copy(cn, cn)
	}()
	pc, err := n.ListenPacket("udp", "0.0.0.0:9000")
	must(err)
	if _, err := n.ListenPacket("udp", ":9000"); !errors.Is(err, syscall.EADDRINUSE) {
		fail(c, "second bind: %v", err)
	}
	if _, err := n.ListenPacket("udp", "10.0.0.2:9001"); !errors.Is(err, syscall.EADDRNOTAVAIL) {
		fail(c, "bind to another node's address: %v", err)
	}
	e1, err := n.ListenPacket("udp", ":0")
	must(err)
	e2, err := n.ListenPacket("udp", ":0")
	must(err)
	if e1.LocalAddr().(*net.UDPAddr).Port == e2.LocalAddr().(*net.UDPAddr).Port {
		fail(c, "ephemeral ports collide")
	}
	if a := pc.LocalAddr().String(); a != "10.0.0.1:9000" {
		fail(c, "LocalAddr %s", a)
	}
	// loopback to ourselves
	lo, err := n.ListenPacket("udp", "127.0.0.1:9100")
	must(err)
	_, err = lo.WriteTo([]byte("self"), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9100})
	must(err)
	b := make([]byte, 16)
	k, from, err := lo.ReadFrom(b)
	if err != nil || string(b[:k]) != "self" || from.String() != "127.0.0.1:9100" {
		fail(c, "loopback: %q %v %v", b[:k], from, err)
	}
	// a datagram longer than the buffer is truncated and the rest is lost;
	// the next read gets the next datagram, not the tail
	small := make([]byte, 10)
	k, _, err = pc.ReadFrom(small)
	if err != nil || k != 10 || string(small) != "0123456789" {
		fail(c, "truncated read: %d %q %v", k, small[:k], err)
	}
	k, _, err = pc.ReadFrom(small)
	if err != nil || string(small[:k]) != "second" {
		fail(c, "datagram boundary: %q %v", small[:k], err)
	}
	// a read deadline expires in virtual time
	t0 := time.Now()
	pc.SetReadDeadline(t0.Add(250 * time.Millisecond))
	_, _, err = pc.ReadFrom(small)
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() || time.Since(t0) < 250*time.Millisecond {
		fail(c, "deadline: %v after %v", err, time.Since(t0))
	}
	// an oversized datagram is refused
	if _, err := pc.WriteTo(make([]byte, 70000), &net.UDPAddr{IP: net.IPv4(10, 0, 0, 2), Port: 1}); err == nil {
		fail(c, "70000B datagram accepted")
	}
	// an address outside the simulated network is unreachable
	if _, err := pc.WriteTo([]byte("x"), &net.UDPAddr{IP: net.IPv4(192, 168, 1, 1), Port: 1}); !errors.Is(err, syscall.EHOSTUNREACH) {
		fail(c, "unreachable: %v", err)
	}
	// Close unblocks a reader
	go func() {
		time.Sleep(50 * time.Millisecond)
		e1.Close()
	}()
	if _, _, err := e1.ReadFrom(b); !errors.Is(err, net.ErrClosed) {
		fail(c, "read after Close: %v", err)
	}
	// and frees the port
	if p, err := n.ListenPacket("udp", ":"+fmt.Sprint(e1.LocalAddr().(*net.UDPAddr).Port)); err != nil {
		fail(c, "rebind after Close: %v", err)
	} else {
		p.Close()
	}
	time.Sleep(time.Second)
	fmt.Println("OK semantics server")
}

func client(n simnet.Net) {
	c := "semantics"
	time.Sleep(100 * time.Millisecond)
	pc, err := n.ListenPacket("udp", ":0")
	must(err)
	srv := &net.UDPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 9000}
	_, err = pc.WriteTo([]byte("0123456789abcdef"), srv)
	must(err)
	_, err = pc.WriteTo([]byte("second"), srv)
	must(err)
	// TCP to the same ip address style
	cn, err := n.Dial(context.Background(), "tcp", "10.0.0.1:7000")
	if err != nil {
		fail(c, "tcp dial by ip: %v", err)
	} else {
		cn.Write([]byte("ping"))
		b := make([]byte, 4)
		if _, err := io.ReadFull(cn, b); err != nil || !strings.HasPrefix(string(b), "ping") {
			fail(c, "tcp echo: %q %v", b, err)
		}
		cn.Close()
	}
	fmt.Println("OK semantics client")
}

// order checks the datagram contract: boundaries and content are intact
// (bad), and arrival order and multiplicity are those of the network
// (inv: datagrams that arrived after a higher sequence number; dups: copies
// beyond the first).
func order(n simnet.Net) {
	const total = 200
	size := func(i int) int { return 8 + (i*37)%400 }
	if *id == 0 {
		pc, err := n.ListenPacket("udp", ":9000")
		must(err)
		buf := make([]byte, 2048)
		seen := map[int]int{}
		got, dups, inv, bad, max := 0, 0, 0, 0, -1
		for {
			pc.SetReadDeadline(time.Now().Add(2 * time.Second))
			k, _, err := pc.ReadFrom(buf)
			if err != nil {
				break
			}
			var seq int
			if _, e := fmt.Sscanf(string(buf[:k]), "%d:", &seq); e != nil || seq < 0 || seq >= total || k != size(seq) {
				bad++
				continue
			}
			for _, c := range buf[len(fmt.Sprint(seq))+1 : k] {
				if c != byte('a'+seq%26) {
					bad++
					break
				}
			}
			got++
			if seen[seq]++; seen[seq] > 1 {
				dups++
			}
			if seq < max {
				inv++
			}
			if seq > max {
				max = seq
			}
		}
		fmt.Printf("ORDER got=%d uniq=%d dups=%d inv=%d bad=%d\n", got, len(seen), dups, inv, bad)
		return
	}
	if *id != 1 {
		return
	}
	time.Sleep(100 * time.Millisecond)
	pc, err := n.ListenPacket("udp", ":0")
	must(err)
	srv := &net.UDPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 9000}
	for i := 0; i < total; i++ {
		p := []byte(fmt.Sprintf("%d:", i))
		for len(p) < size(i) {
			p = append(p, byte('a'+i%26))
		}
		_, err := pc.WriteTo(p[:size(i)], srv)
		must(err)
	}
	fmt.Println("SENT", total)
}
