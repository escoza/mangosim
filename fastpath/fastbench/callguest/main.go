// Command callguest measures what a host fast path could save on other
// candidates (SPEC.md in fastpath): the cost of one host call
// (mangosim.crc32_update with zero bytes), bulk copy and clear, FNV-1a, HMAC
// over SHA-256, json.Marshal, and hashicorp/raft's msgpack encoding of an
// AppendEntries request. With -mode bench it prints "BENCH <op> <size>
// <ns/op>" lines for fastbench; built natively, the host call row is a
// plain function call.
package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"os"
	"time"

	"github.com/hashicorp/go-msgpack/v2/codec"
	"github.com/hashicorp/raft"
)

var sink uint64

func row(op string, n, reps int, f func()) {
	t0 := time.Now()
	for i := 0; i < reps; i++ {
		f()
	}
	fmt.Printf("BENCH %s %d %.1f\n", op, n, float64(time.Since(t0).Nanoseconds())/float64(reps))
}

func main() {
	flag.String("mode", "bench", "bench (the only mode)")
	flag.Parse()
	time.Sleep(time.Millisecond)
	buf := make([]byte, 1<<20)
	dst := make([]byte, 1<<20)
	for i := range buf {
		buf[i] = byte(i * 7)
	}
	row("hostcall", 0, 1000000, func() { sink += uint64(hostCall()) })
	for _, n := range []int{16, 64, 256, 1024, 4096, 65536, 1 << 20} {
		reps := max(20, (32<<20)/n)
		reps = min(reps, 1000000)
		row("copy", n, reps, func() { copy(dst[:n], buf[:n]) })
		row("clear", n, reps, func() { clear(dst[:n]) })
		row("fnv1a32", n, max(20, reps/8), func() { h := fnv.New32a(); h.Write(buf[:n]); sink += uint64(h.Sum32()) })
		row("hmacsha256", n, max(20, reps/16), func() { m := hmac.New(sha256.New, buf[:32]); m.Write(buf[:n]); sink += uint64(m.Sum(nil)[0]) })
	}
	row("json", 0, 50000, func() {
		js, _ := json.Marshal(map[string]any{"i": 1, "k": "1", "v": []int{1, 2, 3}})
		sink += uint64(len(js))
	})
	// raft's net transport encodes every RPC with go-msgpack's reflection
	// codec; an AppendEntries with 4 entries of 100 bytes is a typical one.
	req := &raft.AppendEntriesRequest{RPCHeader: raft.RPCHeader{ID: []byte("n0"), Addr: []byte("n0:8300")}, Term: 4, PrevLogEntry: 61, PrevLogTerm: 4, LeaderCommitIndex: 60}
	for i := 0; i < 4; i++ {
		req.Entries = append(req.Entries, &raft.Log{Index: uint64(62 + i), Term: 4, Type: raft.LogCommand, Data: buf[:100]})
	}
	var w bytes.Buffer
	h := &codec.MsgpackHandle{}
	row("msgpack-enc", 4, 20000, func() {
		w.Reset()
		if err := codec.NewEncoder(&w, h).Encode(req); err != nil {
			panic(err)
		}
	})
	enc := append([]byte(nil), w.Bytes()...)
	row("msgpack-dec", 4, 20000, func() {
		var out raft.AppendEntriesRequest
		if err := codec.NewDecoderBytes(enc, h).Decode(&out); err != nil {
			panic(err)
		}
	})
	fmt.Fprintln(os.Stderr, sink, len(enc))
}
