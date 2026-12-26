//go:build windows

package winclient

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

// Minimal Winsock raw socket wrapper (Go's syscall.Sendto/Recvfrom are not
// implemented on Windows).
var (
	ws2            = syscall.NewLazyDLL("ws2_32.dll")
	procWSAStartup = ws2.NewProc("WSAStartup")
	procSocket     = ws2.NewProc("socket")
	procSetsockopt = ws2.NewProc("setsockopt")
	procSendto     = ws2.NewProc("sendto")
	procRecvfrom   = ws2.NewProc("recvfrom")
	procClose      = ws2.NewProc("closesocket")
	procLastErr    = ws2.NewProc("WSAGetLastError")
)

type wsaData struct {
	Version     uint16
	HighVersion uint16
	Description [257]byte
	SystemStat  [129]byte
}

type rawSockaddr struct {
	Family uint16
	Port   uint16
	Addr   [4]byte
	Zero   [8]byte
}

type rawConn struct {
	s uintptr
}

var errRawTimeout = errors.New("raw recv timeout")

func openRawGRE() (*rawConn, error) {
	var data wsaData
	r, _, _ := procWSAStartup.Call(0x0202, uintptr(unsafe.Pointer(&data)))
	if r != 0 {
		return nil, fmt.Errorf("WSAStartup failed: %d", r)
	}
	s, _, err := procSocket.Call(2 /*AF_INET*/, 3 /*SOCK_RAW*/, ipProtoGre)
	if s == ^uintptr(0) || s == 0 {
		return nil, fmt.Errorf("socket(AF_INET, SOCK_RAW, 47) 失败: %v", err)
	}
	rc := &rawConn{s: s}
	one := int32(1)
	if r1, _, e := procSetsockopt.Call(s, 0 /*IPPROTO_IP*/, ipHeaderIncl, uintptr(unsafe.Pointer(&one)), 4); r1 != 0 {
		rc.Close()
		return nil, fmt.Errorf("设置 IP_HDRINCL 失败: %v", e)
	}
	buf := int32(4 * 1024 * 1024)
	_, _, _ = procSetsockopt.Call(s, 0xffff /*SOL_SOCKET*/, 0x1002 /*SO_RCVBUF*/, uintptr(unsafe.Pointer(&buf)), 4)
	_, _, _ = procSetsockopt.Call(s, 0xffff, 0x1001 /*SO_SNDBUF*/, uintptr(unsafe.Pointer(&buf)), 4)
	to := uint32(400)
	_, _, _ = procSetsockopt.Call(s, 0xffff, 0x1006 /*SO_RCVTIMEO*/, uintptr(unsafe.Pointer(&to)), 4)
	return rc, nil
}

func (c *rawConn) Close() {
	if c != nil && c.s != 0 {
		_, _, _ = procClose.Call(c.s)
		c.s = 0
	}
}

func (c *rawConn) Send(pkt []byte, dst [4]byte) error {
	sa := rawSockaddr{Family: 2, Addr: dst}
	var p uintptr
	if len(pkt) > 0 {
		p = uintptr(unsafe.Pointer(&pkt[0]))
	}
	r, _, _ := procSendto.Call(c.s, p, uintptr(len(pkt)), 0, uintptr(unsafe.Pointer(&sa)), uintptr(unsafe.Sizeof(sa)))
	if int32(r) == -1 {
		le, _, _ := procLastErr.Call()
		return fmt.Errorf("sendto WSA error %d", int32(le))
	}
	return nil
}

// Recv waits up to the socket timeout (400ms). On timeout or transient error
// it returns errRawTimeout (WSAGetLastError is unreliable across Go's syscall
// wrapper here); the caller simply loops.
func (c *rawConn) Recv(buf []byte) (int, [4]byte, error) {
	var from rawSockaddr
	fl := int32(unsafe.Sizeof(from))
	r, _, _ := procRecvfrom.Call(c.s, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, uintptr(unsafe.Pointer(&from)), uintptr(unsafe.Pointer(&fl)))
	if int32(r) == -1 {
		return 0, from.Addr, errRawTimeout
	}
	return int(int32(r)), from.Addr, nil
}
