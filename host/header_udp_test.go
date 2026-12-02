package host

import (
	"testing"

	"go.escoza.com/mangosim/disk"
)

// The UDP mark survives a trace file round trip and does not affect replay
// identity (Diff).
func TestHeaderUDPMark(t *testing.T) {
	h := NewHeader([]byte("w"), 3, nil, disk.Strict)
	h.UDP = "guest"
	got, _, err := ReadTraceFile(h.Marshal([]byte("0.000000000 sim x\n")), TraceForRerun)
	if err != nil || got.UDP != "guest" {
		t.Fatalf("udp mark lost: %+v %v", got, err)
	}
	if d := got.Diff(NewHeader([]byte("w"), 3, nil, disk.Strict)); len(d) != 0 {
		t.Fatalf("UDP mark changed replay identity: %v", d)
	}
}
