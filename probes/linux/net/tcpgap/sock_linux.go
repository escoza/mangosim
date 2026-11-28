package main

import (
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

const (
	// TIOCOUTQ: bytes in the send queue not yet acked.
	tiocoutq = 0x5411
	// SIOCINQ: bytes in the receive queue not yet read.
	siocinq = 0x541B
	// SOL_TCP and TCP_INFO for getsockopt.
	solTCP     = 6
	optTCPInfo = 11
)

func listen(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("tcpgap: listen %s: %w", addr, err)
	}
	return ln, nil
}

func dial(addr string) (net.Conn, error) {
	c, err := net.Dial("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("tcpgap: dial %s: %w", addr, err)
	}
	return c, nil
}

// withFD runs f on the connection's file descriptor; ok is false when it cannot.
func withFD(c net.Conn, f func(fd uintptr)) bool {
	tc, ok := c.(*net.TCPConn)
	if !ok {
		return false
	}
	rc, err := tc.SyscallConn()
	if err != nil {
		return false
	}
	return rc.Control(f) == nil
}

func ioctlInt(fd uintptr, req uintptr) int64 {
	var v int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(unsafe.Pointer(&v))); e != 0 {
		return -1
	}
	return int64(v)
}

// outq is the send-queue depth (TIOCOUTQ), -1 when unreadable.
func outq(c net.Conn) int64 {
	q := int64(-1)
	withFD(c, func(fd uintptr) { q = ioctlInt(fd, tiocoutq) })
	return q
}

func sysctl(name string) string {
	b, err := os.ReadFile("/proc/sys/net/ipv4/" + name)
	if err != nil {
		return "na"
	}
	return strings.ReplaceAll(strings.TrimSpace(string(b)), "\t", ",")
}

// bufInfo is the socket buffer sizes in use (defaults, no socket options) and the sysctls
// that set them, as key=value text.
func bufInfo(c net.Conn) string { return bufInfoKeyed(c, "") }

func bufInfoKeyed(c net.Conn, pre string) string {
	snd, rcv := -1, -1
	withFD(c, func(fd uintptr) {
		snd, _ = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF)
		rcv, _ = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF)
	})
	s := fmt.Sprintf("%ssndbuf=%d %srcvbuf=%d", pre, snd, pre, rcv)
	if pre == "" {
		s += fmt.Sprintf(" tcp_rmem=%s tcp_wmem=%s", strings.ReplaceAll(sysctl("tcp_rmem"), " ", ","), strings.ReplaceAll(sysctl("tcp_wmem"), " ", ","))
		s += fmt.Sprintf(" tcp_moderate_rcvbuf=%s", sysctl("tcp_moderate_rcvbuf"))
	}
	return s
}

// infoFields are struct tcp_info's u32 fields as byte offsets (include/uapi/linux/tcp.h).
var infoFields = []struct {
	name string // key in the I line
	off  int    // byte offset of the u32 in struct tcp_info
}{
	{"rto", 8}, {"snd_mss", 16}, {"rcv_mss", 20}, {"unacked", 24}, {"retrans", 36},
	{"rtt", 68}, {"snd_ssthresh", 76}, {"cwnd", 80}, {"advmss", 84}, {"rcv_space", 96},
	{"total_retrans", 100},
}

// tcpInfo is a TCP_INFO snapshot as key=value text: the retransmit state, congestion window
// and the receive window the kernel has grown to (rcv_space), or na=1 where unreadable.
func tcpInfo(c net.Conn) string {
	var buf [256]byte
	n := uint32(len(buf))
	var errno syscall.Errno
	if !withFD(c, func(fd uintptr) {
		_, _, errno = syscall.Syscall6(syscall.SYS_GETSOCKOPT, fd, solTCP, optTCPInfo,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)), 0)
	}) || errno != 0 || n < 104 {
		return "na=1"
	}
	parts := []string{fmt.Sprintf("state=%d", buf[0]), fmt.Sprintf("ca_state=%d", buf[1]),
		fmt.Sprintf("retransmits=%d", buf[2]), fmt.Sprintf("backoff=%d", buf[4])}
	for _, f := range infoFields {
		parts = append(parts, fmt.Sprintf("%s=%d", f.name, binary.NativeEndian.Uint32(buf[f.off:])))
	}
	if q := ioctlRecvQ(c); q >= 0 {
		parts = append(parts, fmt.Sprintf("inq=%d", q))
	}
	return strings.Join(parts, " ")
}

func ioctlRecvQ(c net.Conn) int64 {
	q := int64(-1)
	withFD(c, func(fd uintptr) { q = ioctlInt(fd, siocinq) })
	return q
}
