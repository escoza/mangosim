// Command probes reports what works in a GOOS=wasip1 guest under the mangosim
// host. Run: mangosim -nodes 1 -wasm probes.wasm -stop 5s -trace t.txt
package main

import (
	"context"
	crand "crypto/rand"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

func probe(name string, f func() (string, error)) {
	out, err := f()
	if err != nil {
		fmt.Printf("PROBE %-28s FAIL %v\n", name, err)
		return
	}
	fmt.Printf("PROBE %-28s OK   %s\n", name, out)
}

func main() {
	probe("GOMAXPROCS(8)", func() (string, error) {
		prev := runtime.GOMAXPROCS(8)
		return fmt.Sprintf("prev=%d now=%d NumCPU=%d", prev, runtime.GOMAXPROCS(0), runtime.NumCPU()), nil
	})
	probe("goroutines+atomics", func() (string, error) {
		var n atomic.Int64
		var wg sync.WaitGroup
		for i := 0; i < 1000; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); n.Add(1); runtime.Gosched() }()
		}
		wg.Wait()
		return fmt.Sprint(n.Load()), nil
	})
	probe("time.Now/Sleep", func() (string, error) {
		t0 := time.Now()
		time.Sleep(1500 * time.Millisecond)
		return fmt.Sprintf("now=%s slept=%v", t0.UTC().Format(time.RFC3339Nano), time.Since(t0)), nil
	})
	probe("crypto/rand", func() (string, error) {
		b := make([]byte, 8)
		_, err := crand.Read(b)
		return fmt.Sprintf("%x", b), err
	})
	probe("map iteration order", func() (string, error) {
		m := map[int]bool{}
		for i := 0; i < 16; i++ {
			m[i] = true
		}
		s := ""
		for k := range m {
			s += fmt.Sprint(k, ",")
		}
		return s, nil
	})
	probe("os/exec", func() (string, error) {
		out, err := exec.Command("/bin/echo", "hi").Output()
		return string(out), err
	})
	probe("os.Getpid/Hostname", func() (string, error) {
		h, err := os.Hostname()
		return fmt.Sprintf("pid=%d host=%q", os.Getpid(), h), err
	})
	probe("os.ReadFile(/etc/hosts)", func() (string, error) {
		b, err := os.ReadFile("/etc/hosts")
		return fmt.Sprintf("%d bytes", len(b)), err
	})
	probe("os.WriteFile(/tmp/x)", func() (string, error) {
		return "", os.WriteFile("/tmp/x", []byte("x"), 0o644)
	})
	probe("signal.Notify", func() (string, error) {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt)
		return "registered (never fires)", nil
	})
	probe("net.Listen+Dial (in-guest fake)", func() (string, error) {
		l, err := net.Listen("tcp", "127.0.0.1:9000")
		if err != nil {
			return "", err
		}
		defer l.Close()
		go http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "pong") }))
		resp, err := http.Get("http://127.0.0.1:9000/")
		if err != nil {
			return "", err
		}
		resp.Body.Close()
		return "status " + resp.Status + " (Go's in-process fake network; never leaves the guest)", nil
	})
	probe("net.Dial external", func() (string, error) {
		c, err := net.DialTimeout("tcp", "10.0.0.1:80", time.Second)
		if err == nil {
			c.Close()
		}
		return "connected?!", err
	})
	probe("net.LookupHost", func() (string, error) {
		a, err := net.DefaultResolver.LookupHost(context.Background(), "example.com")
		return fmt.Sprint(a), err
	})
	probe("net.ListenUDP", func() (string, error) {
		c, err := net.ListenPacket("udp", "127.0.0.1:9001")
		if err != nil {
			return "", err
		}
		c.Close()
		return "in-guest fake only", nil
	})
	probe("net.Interfaces", func() (string, error) {
		i, err := net.Interfaces()
		return fmt.Sprint(len(i)), err
	})
	if len(os.Args) > 1 && os.Args[1] == "busy" {
		fmt.Println("PROBE busy loop: starting (hangs if there is no preemption)")
		probe("busy goroutine preemption", func() (string, error) {
			// Without threads or signals, is a tight loop preempted so another
			// goroutine can run? (cooperative only at function prologues)
			var stop atomic.Bool
			done := make(chan struct{})
			go func() {
				x := 0
				for !stop.Load() {
					x++
				}
				close(done)
			}()
			time.Sleep(time.Millisecond)
			stop.Store(true)
			<-done
			return "loop was preempted / sleeper ran", nil
		})
	}
	fmt.Println("PROBES DONE")
}
