//go:build windows

// Package wintun is a minimal pure-Go binding for the signed wintun.dll
// (WireGuard LLC, https://www.wintun.net/). It only implements the calls used
// by the CQ-LAN Windows client; wintun.dll is loaded at runtime from a path
// supplied by the caller and distributed unmodified.
package wintun

import (
	"errors"
	"fmt"
	"io"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

const (
	ringCapacity = 0x400000 // 4 MiB, matches wireguard-go

	waitObject0   = 0x00000000
	waitTimeout   = 0x102
	waitFailed    = 0xFFFFFFFF
	infinite      = 0xFFFFFFFF
	errorNoMore   = 259 // ERROR_NO_MORE_ITEMS
	errorIOpend   = 997
	maxPacketSize = 65535
)

var (
	dll                *syscall.LazyDLL
	procCreateAdapter  *syscall.LazyProc
	procOpenAdapter    *syscall.LazyProc
	procCloseAdapter   *syscall.LazyProc
	procStartSession   *syscall.LazyProc
	procEndSession     *syscall.LazyProc
	procGetReadWait    *syscall.LazyProc
	procReceivePacket  *syscall.LazyProc
	procReleasePacket  *syscall.LazyProc
	procAllocSend      *syscall.LazyProc
	procSendPacket     *syscall.LazyProc
	procGetAdapterLUID *syscall.LazyProc
	procGetDriverVer   *syscall.LazyProc
	kernel32           = syscall.NewLazyDLL("kernel32.dll")
	procWaitSingle     = kernel32.NewProc("WaitForSingleObject")
)

// Load loads wintun.dll from path. Must be called before any other function.
func Load(path string) error {
	if dll != nil {
		return nil
	}
	d := syscall.NewLazyDLL(path)
	if err := d.Load(); err != nil {
		return fmt.Errorf("load wintun dll %q: %w", path, err)
	}
	procs := map[string]**syscall.LazyProc{
		"WintunCreateAdapter":        &procCreateAdapter,
		"WintunOpenAdapter":          &procOpenAdapter,
		"WintunCloseAdapter":         &procCloseAdapter,
		"WintunStartSession":         &procStartSession,
		"WintunEndSession":           &procEndSession,
		"WintunGetReadWaitEvent":     &procGetReadWait,
		"WintunReceivePacket":        &procReceivePacket,
		"WintunReleaseReceivePacket": &procReleasePacket,
		"WintunAllocateSendPacket":   &procAllocSend,
		"WintunSendPacket":           &procSendPacket,
		"WintunGetAdapterLUID":       &procGetAdapterLUID,
	}
	for name, p := range procs {
		pr := d.NewProc(name)
		if pr.Find() != nil {
			return fmt.Errorf("wintun dll missing export %s", name)
		}
		*p = pr
	}
	procGetDriverVer = d.NewProc("WintunGetRunningDriverVersion")
	dll = d
	return nil
}

// DriverVersion returns the running wintun driver version (e.g. 0x000e0000).
func DriverVersion() uint32 {
	if dll == nil || procGetDriverVer.Find() != nil {
		return 0
	}
	r, _, _ := procGetDriverVer.Call()
	return uint32(r)
}

type Adapter struct {
	handle uintptr
	name   string
}

type Session struct {
	adapter *Adapter
	handle  uintptr
	readEvt uintptr
	closed  bool
}

func (a *Adapter) Name() string { return a.name }

// CreateAdapter creates (or opens) a Wintun adapter with the given name.
// tunnelType is the adapter's description prefix (e.g. "CQ-LAN").
func CreateAdapter(name, tunnelType string, guid *GUID) (*Adapter, error) {
	if dll == nil {
		return nil, errors.New("wintun: Load not called")
	}
	n, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	t, err := syscall.UTF16PtrFromString(tunnelType)
	if err != nil {
		return nil, err
	}
	var g *GUID
	if guid != nil {
		g = guid
	}
	h, _, errno := procCreateAdapter.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(g)))
	if h == 0 {
		return nil, fmt.Errorf("WintunCreateAdapter(%s): %v", name, errno)
	}
	return &Adapter{handle: h, name: name}, nil
}

// OpenAdapter opens an existing adapter by name.
func OpenAdapter(name string) (*Adapter, error) {
	if dll == nil {
		return nil, errors.New("wintun: Load not called")
	}
	n, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, _, errno := procOpenAdapter.Call(uintptr(unsafe.Pointer(n)))
	if h == 0 {
		return nil, fmt.Errorf("WintunOpenAdapter(%s): %v", name, errno)
	}
	return &Adapter{handle: h, name: name}, nil
}

// Close releases the adapter handle (the adapter persists until deleted by
// wintun or system shutdown; use DeleteAdapter on cleanup).
func (a *Adapter) Close() error {
	if a == nil || a.handle == 0 {
		return nil
	}
	procCloseAdapter.Call(a.handle)
	a.handle = 0
	return nil
}

// LUID returns the adapter's NET_LUID (64-bit).
func (a *Adapter) LUID() uint64 {
	var luid uint64
	procGetAdapterLUID.Call(a.handle, uintptr(unsafe.Pointer(&luid)))
	return luid
}

// Index converts the adapter LUID to an interface index via iphlpapi.
func (a *Adapter) Index() (uint32, error) {
	luid := a.LUID()
	iphlpapi := syscall.NewLazyDLL("iphlpapi.dll")
	proc := iphlpapi.NewProc("ConvertInterfaceLuidToIndex")
	var idx uint32
	r, _, errno := proc.Call(uintptr(unsafe.Pointer(&luid)), uintptr(unsafe.Pointer(&idx)))
	if r != 0 {
		return 0, fmt.Errorf("ConvertInterfaceLuidToIndex: %v (errno=%v)", syscall.Errno(r), errno)
	}
	return idx, nil
}

// StartSession opens a packet ring session on the adapter.
func (a *Adapter) StartSession() (*Session, error) {
	h, _, errno := procStartSession.Call(a.handle, uintptr(ringCapacity))
	if h == 0 {
		return nil, fmt.Errorf("WintunStartSession: %v", errno)
	}
	evt, _, _ := procGetReadWait.Call(h)
	if evt == 0 {
		procEndSession.Call(h)
		return nil, errors.New("WintunGetReadWaitEvent returned 0")
	}
	return &Session{adapter: a, handle: h, readEvt: evt}, nil
}

// End closes the session.
func (s *Session) End() {
	if s == nil || s.closed {
		return
	}
	s.closed = true
	procEndSession.Call(s.handle)
}

// Receive returns the next packet the OS is sending out through the adapter.
// It blocks until a packet is available or timeout elapses. If timeout < 0 it
// waits indefinitely. Returns (nil, nil, nil) on timeout.
func (s *Session) Receive(timeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	for {
		pkt, size, err := s.tryReceive()
		if err != nil {
			return nil, err
		}
		if pkt != nil {
			out := make([]byte, size)
			copy(out, unsafe.Slice((*byte)(pkt), size))
			procReleasePacket.Call(s.handle, uintptr(pkt))
			return out, nil
		}
		if timeout >= 0 && time.Now().After(deadline) {
			return nil, nil
		}
		waitMs := uint32(infinite)
		if timeout >= 0 {
			left := time.Until(deadline)
			if left <= 0 {
				return nil, nil
			}
			waitMs = uint32(left / time.Millisecond)
		}
		r, _, _ := procWaitSingle.Call(s.readEvt, uintptr(waitMs))
		switch r {
		case waitObject0:
			continue
		case waitTimeout:
			if timeout >= 0 {
				return nil, nil
			}
		default:
			return nil, fmt.Errorf("WaitForSingleObject: %d", r)
		}
	}
}

func (s *Session) tryReceive() (unsafe.Pointer, int, error) {
	var size uint32
	pkt, _, _ := procReceivePacket.Call(s.handle, uintptr(unsafe.Pointer(&size)))
	runtime.KeepAlive(s)
	if pkt == 0 {
		// WintunReceivePacket returns NULL when no packet currently available
		// (or ring closed); distinguish via GetLastError is racy, treat as empty.
		return nil, 0, nil
	}
	return unsafe.Pointer(pkt), int(size), nil
}

// Send injects a raw IP packet into the adapter as if received from the tunnel.
func (s *Session) Send(pkt []byte) error {
	if len(pkt) == 0 || len(pkt) > maxPacketSize {
		return fmt.Errorf("wintun: bad packet size %d", len(pkt))
	}
	ptr, _, errno := procAllocSend.Call(s.handle, uintptr(len(pkt)))
	if ptr == 0 {
		return fmt.Errorf("WintunAllocateSendPacket: %v", errno)
	}
	dst := unsafe.Slice((*byte)(unsafe.Pointer(ptr)), len(pkt))
	copy(dst, pkt)
	procSendPacket.Call(s.handle, ptr)
	return nil
}

// Read is an io.Reader adapter over Receive (blocks indefinitely).
func (s *Session) Read(buf []byte) (int, error) {
	for {
		pkt, err := s.Receive(-1)
		if err != nil {
			return 0, err
		}
		if pkt == nil {
			continue
		}
		if len(pkt) > len(buf) {
			// oversized packet dropped to mirror TUN semantics
			continue
		}
		return copy(buf, pkt), nil
	}
}

var _ io.Reader = (*Session)(nil)
