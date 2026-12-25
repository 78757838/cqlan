//go:build windows

// Probe for wintun + Windows forwarding (allow_lan spike).
// WinNAT objects are created/removed externally (New-NetNat / Remove-NetNat).
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/cqiot/cqlan/internal/wintun"
)

func checksum(b []byte) uint16 {
	var s uint32
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	if len(b)%2 == 1 {
		s += uint32(b[len(b)-1]) << 8
	}
	for s>>16 != 0 {
		s = (s & 0xffff) + (s >> 16)
	}
	return ^uint16(s)
}

func buildPing(src, dst net.IP, id, seq uint16) []byte {
	icmp := make([]byte, 8+16)
	icmp[0] = 8
	icmp[4] = byte(id >> 8)
	icmp[5] = byte(id)
	icmp[6] = byte(seq >> 8)
	icmp[7] = byte(seq)
	copy(icmp[8:], []byte("CQLAN-LAN-PROBE"))
	binary.BigEndian.PutUint16(icmp[2:4], checksum(icmp))
	h := make([]byte, 20)
	h[0] = 0x45
	h[1] = 0
	binary.BigEndian.PutUint16(h[2:4], uint16(20+len(icmp)))
	binary.BigEndian.PutUint16(h[4:6], 0x5555)
	h[8] = 64
	h[9] = 1
	copy(h[12:16], src.To4())
	copy(h[16:20], dst.To4())
	binary.BigEndian.PutUint16(h[10:12], checksum(h))
	return append(h, icmp...)
}

func buildTCP(src, dst net.IP, sport, dport uint16) []byte {
	tcp := make([]byte, 20)
	binary.BigEndian.PutUint16(tcp[0:2], sport)
	binary.BigEndian.PutUint16(tcp[2:4], dport)
	binary.BigEndian.PutUint32(tcp[4:8], 0x11223344)
	binary.BigEndian.PutUint32(tcp[8:12], 0)
	tcp[12] = 0x50 // data offset 5
	tcp[13] = 0x02 // SYN
	binary.BigEndian.PutUint16(tcp[14:16], 65535)
	pseudo := make([]byte, 12+len(tcp))
	copy(pseudo[0:4], src.To4())
	copy(pseudo[4:8], dst.To4())
	pseudo[8] = 0
	pseudo[9] = 6
	binary.BigEndian.PutUint16(pseudo[10:12], uint16(len(tcp)))
	copy(pseudo[12:], tcp)
	binary.BigEndian.PutUint16(tcp[16:18], checksum(pseudo))
	h := make([]byte, 20)
	h[0] = 0x45
	binary.BigEndian.PutUint16(h[2:4], uint16(20+len(tcp)))
	binary.BigEndian.PutUint16(h[4:6], 0x6666)
	h[8] = 64
	h[9] = 6
	copy(h[12:16], src.To4())
	copy(h[16:20], dst.To4())
	binary.BigEndian.PutUint16(h[10:12], checksum(h))
	return append(h, tcp...)
}

func buildUDP(src, dst net.IP, sport, dport uint16, payload []byte) []byte {
	udp := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint16(udp[0:2], sport)
	binary.BigEndian.PutUint16(udp[2:4], dport)
	binary.BigEndian.PutUint16(udp[4:6], uint16(len(udp)))
	copy(udp[8:], payload)
	pseudo := make([]byte, 12+len(udp))
	copy(pseudo[0:4], src.To4())
	copy(pseudo[4:8], dst.To4())
	pseudo[8] = 0
	pseudo[9] = 17
	binary.BigEndian.PutUint16(pseudo[10:12], uint16(len(udp)))
	copy(pseudo[12:], udp)
	binary.BigEndian.PutUint16(udp[6:8], checksum(pseudo))
	h := make([]byte, 20)
	h[0] = 0x45
	binary.BigEndian.PutUint16(h[2:4], uint16(20+len(udp)))
	binary.BigEndian.PutUint16(h[4:6], 0x7777)
	h[8] = 64
	h[9] = 17
	copy(h[12:16], src.To4())
	copy(h[16:20], dst.To4())
	binary.BigEndian.PutUint16(h[10:12], checksum(h))
	return append(h, udp...)
}

func run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func lanInterface() (string, string, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return "", "", err
	}
	for _, in := range ifs {
		if in.Flags&net.FlagUp == 0 || in.Flags&net.FlagLoopback != 0 || in.Name == "CQ-TEST" {
			continue
		}
		addrs, _ := in.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil {
				continue
			}
			v4 := ipn.IP.To4()
			if v4[0] == 192 && v4[1] == 168 {
				return in.Name, ipn.String(), nil
			}
		}
	}
	return "", "", fmt.Errorf("no private LAN interface found")
}

func ensureAdapter() (*wintun.Adapter, error) {
	if ad, err := wintun.OpenAdapter("CQ-TEST"); err == nil {
		return ad, nil
	}
	return wintun.CreateAdapter("CQ-TEST", "CQ-LAN", nil)
}

func main() {
	dll := os.Getenv("WINTUN_DLL")
	if dll == "" {
		dll = `E:\tool\PVE\clients\windows-client\dist\CQ-LAN\core\wintun.dll`
	}
	mode := flag.String("mode", "inject", "inject|forward|hold")
	doForward := flag.Bool("forward", false, "enable forwarding on CQ-TEST and LAN iface")
	cleanup := flag.Bool("cleanup", false, "disable forwarding after test")
	flag.Parse()
	if err := wintun.Load(dll); err != nil {
		fmt.Println("load:", err)
		os.Exit(1)
	}
	lan, lanIP, lanErr := lanInterface()
	fmt.Printf("lan iface: [%s] %s err=%v\n", lan, lanIP, lanErr)

	switch *mode {
	case "forward":
		onoff := "enabled"
		if flag.NArg() > 0 {
			onoff = flag.Arg(0)
		}
		for _, n := range []string{"CQ-TEST", lan} {
			if n == "" {
				continue
			}
			out, err := run("netsh", "interface", "ipv4", "set", "interface", n, "forwarding="+onoff)
			fmt.Printf("forward %s [%s]: out=%q err=%v\n", onoff, n, out, err)
		}
	case "hold", "inject":
		ad, err := ensureAdapter()
		if err != nil {
			fmt.Println("adapter:", err)
			os.Exit(1)
		}
		defer ad.Close()
		idx, _ := ad.Index()
		fmt.Printf("adapter open luid=%x idx=%d\n", ad.LUID(), idx)
		var out string
		if os.Getenv("PROBE_32") != "" {
			out, err = run("netsh", "interface", "ipv4", "set", "address", "name=CQ-TEST", "source=static", "address=100.100.100.13/32", "gateway=none")
			fmt.Printf("set addr /32: out=%q err=%v\n", out, err)
			out, err = run("netsh", "interface", "ipv4", "add", "route", "prefix=100.100.100.0/24", "interface=CQ-TEST", "nexthop=0.0.0.0", "metric=5", "store=active")
			fmt.Printf("add route: out=%q err=%v\n", out, err)
			for _, c := range strings.Split(os.Getenv("PROBE_ROUTES"), ",") {
				c = strings.TrimSpace(c)
				if c == "" {
					continue
				}
				out, err = run("netsh", "interface", "ipv4", "add", "route", "prefix="+c, "interface=CQ-TEST", "nexthop=0.0.0.0", "metric=5", "store=active")
				fmt.Printf("add route %s: out=%q err=%v\n", c, out, err)
			}
		} else {
			out, err = run("netsh", "interface", "ipv4", "set", "address", "name=CQ-TEST", "static", "100.100.100.13", "255.255.255.0", "gateway=none")
			fmt.Printf("set addr: out=%q err=%v\n", out, err)
		}
		_, _ = run("netsh", "interface", "ipv4", "set", "interface", "name=CQ-TEST", "metric=5000")
		if os.Getenv("PROBE_WEAK") != "" {
			for _, n := range []string{"CQ-TEST", lan} {
				out, err := run("netsh", "interface", "ipv4", "set", "interface", n, "weakhostreceive=enabled", "weakhostsend=enabled")
				fmt.Printf("weakhost [%s]: out=%q err=%v\n", n, out, err)
			}
		}
		time.Sleep(4 * time.Second)
		if in, e := net.InterfaceByName("CQ-TEST"); e == nil {
			as, _ := in.Addrs()
			fmt.Println("CQ-TEST addrs:", as, "mtu:", in.MTU)
		} else {
			fmt.Println("InterfaceByName CQ-TEST:", e)
		}
		if os.Getenv("PROBE_NEIGH") != "" {
			out, err := run("netsh", "interface", "ipv4", "add", "neighbors", "CQ-TEST", os.Getenv("PROBE_NEIGH"), "00-00-00-00-00-01")
			fmt.Printf("add neighbor %s: out=%q err=%v\n", os.Getenv("PROBE_NEIGH"), out, err)
		}
		if *mode == "hold" {
			if v := os.Getenv("PROBE_READ"); v != "" {
				sec := 20
				fmt.Sscanf(v, "%d", &sec)
				sess, err := ad.StartSession()
				if err != nil {
					fmt.Println("session:", err)
					return
				}
				fmt.Println("reading session for", sec, "s")
				deadline := time.Now().Add(time.Duration(sec) * time.Second)
				for time.Now().Before(deadline) {
					p, err := sess.Receive(300 * time.Millisecond)
					if err != nil || p == nil || len(p) < 20 || p[0]>>4 != 4 {
						continue
					}
					ihl := int(p[0]&0x0f) * 4
					if ihl < 20 || len(p) < ihl {
						continue
					}
					dip := net.IP(p[16:20])
					if p[9] != 1 && (dip.IsMulticast() || dip.Equal(net.IPv4bcast)) {
						continue
					}
					fmt.Printf("RX proto=%d %s -> %s len=%d\n", p[9], net.IP(p[12:16]), dip, len(p))
				}
				sess.End()
				return
			}
			time.Sleep(25 * time.Second)
			return
		}
		if *doForward {
			for _, n := range []string{"CQ-TEST", lan} {
				if n == "" {
					continue
				}
				out, err := run("netsh", "interface", "ipv4", "set", "interface", n, "forwarding=enabled")
				fmt.Printf("forward on [%s]: out=%q err=%v\n", n, out, err)
			}
		}

		sess, err := ad.StartSession()
		if err != nil {
			fmt.Println("session:", err)
			os.Exit(1)
		}
		defer sess.End()
		time.Sleep(500 * time.Millisecond)
		dst := net.ParseIP("192.168.200.254")
		if flag.NArg() > 0 {
			dst = net.ParseIP(flag.Arg(0))
		}
		src := net.ParseIP("100.100.100.1")
		if len(os.Getenv("PROBE_SRC")) > 0 {
			src = net.ParseIP(os.Getenv("PROBE_SRC"))
		}
		if os.Getenv("PROBE_UDPLISTEN") != "" {
			pc, err := net.ListenPacket("udp4", os.Getenv("PROBE_UDPLISTEN"))
			if err != nil {
				fmt.Println("udp listen err:", err)
			} else {
				go func() {
					buf := make([]byte, 2048)
					for {
						n, addr, err := pc.ReadFrom(buf)
						if err != nil {
							return
						}
						fmt.Println("UDP LISTENER GOT", addr, string(buf[:n]))
					}
				}()
				fmt.Println("udp listening on", os.Getenv("PROBE_UDPLISTEN"))
			}
		}
		if os.Getenv("PROBE_LISTEN") != "" {
			ln, err := net.Listen("tcp", os.Getenv("PROBE_LISTEN"))
			if err != nil {
				fmt.Println("listen err:", err)
			} else {
				go func() {
					for {
						c, err := ln.Accept()
						if err != nil {
							return
						}
						fmt.Println("LISTENER ACCEPTED", c.RemoteAddr(), "->", c.LocalAddr())
						c.Close()
					}
				}()
				fmt.Println("listening on", os.Getenv("PROBE_LISTEN"))
			}
		}
		var pkt []byte
		if os.Getenv("PROBE_UDP") != "" {
			dport := uint16(8088)
			fmt.Sscanf(os.Getenv("PROBE_DPORT"), "%d", &dport)
			pkt = buildUDP(src, dst, 40000, dport, []byte("CQLAN-UDP-PROBE"))
		} else if os.Getenv("PROBE_TCP") != "" {
			dport := uint16(445)
			fmt.Sscanf(os.Getenv("PROBE_DPORT"), "%d", &dport)
			pkt = buildTCP(src, dst, 40123, dport)
		} else {
			pkt = buildPing(src, dst, 0x1234, 1)
		}
		fmt.Printf("injecting %d bytes src=%s dst=%s hex=%x\n", len(pkt), src, dst, pkt)
		if err := sess.Send(pkt); err != nil {
			fmt.Println("send:", err)
			os.Exit(1)
		}
		if v := os.Getenv("PROBE_SLEEP"); v != "" {
			var sec int
			fmt.Sscanf(v, "%d", &sec)
			fmt.Println("reading after inject for", sec, "s")
			until := time.Now().Add(time.Duration(sec) * time.Second)
			for time.Now().Before(until) {
				p, err := sess.Receive(300 * time.Millisecond)
				if err != nil || len(p) < 20 || p[0]>>4 != 4 {
					continue
				}
				ihl := int(p[0]&0x0f) * 4
				if ihl < 20 || len(p) < ihl {
					continue
				}
				dip := net.IP(p[16:20])
				sip := net.IP(p[12:16])
				if p[9] == 17 && (dip.IsMulticast() || sip.Equal(net.IPv4bcast) || dip.Equal(net.IPv4bcast) || dip.Equal(net.IPv4(100, 100, 100, 255))) {
					continue
				}
				extra := ""
				if p[9] == 1 && len(p) > ihl+8 {
					extra = fmt.Sprintf(" icmp type=%d id=%x seq=%d", p[ihl], binary.BigEndian.Uint16(p[ihl+4:ihl+6]), binary.BigEndian.Uint16(p[ihl+6:ihl+8]))
				}
				fmt.Printf("LATE RX len=%d proto=%d %s -> %s%s\n", len(p), p[9], sip, dip, extra)
			}
		}
		deadline := time.Now().Add(5 * time.Second)
		got := 0
		for time.Now().Before(deadline) {
			p, err := sess.Receive(300 * time.Millisecond)
			if err != nil {
				fmt.Println("recv err:", err)
				break
			}
			if p == nil || len(p) < 20 || p[0]>>4 != 4 {
				continue
			}
			ihl := int(p[0]&0x0f) * 4
			if ihl < 20 || len(p) < ihl {
				continue
			}
			dstIP := net.IP(p[16:20])
			if p[9] != 1 && (dstIP.IsMulticast() || dstIP.Equal(net.IPv4bcast)) {
				continue
			}
			got++
			fmt.Printf("recv len=%d proto=%d %s -> %s", len(p), p[9], net.IP(p[12:16]), net.IP(p[16:20]))
			if p[9] == 1 && len(p) > ihl+8 {
				fmt.Printf(" icmp type=%d id=%x seq=%d payload=%q", p[ihl], binary.BigEndian.Uint16(p[ihl+4:ihl+6]), binary.BigEndian.Uint16(p[ihl+6:ihl+8]), p[ihl+8:])
			}
			if p[9] == 6 && len(p) > ihl+14 {
				fmt.Printf(" tcp flags=%02x", p[ihl+13])
			}
			fmt.Println()
			if (p[9] == 1 && p[ihl] == 0) || p[9] == 6 {
				fmt.Println("RESPONSE RECEIVED")
				got = 100
				break
			}
		}
		fmt.Println("total ipv4 packets:", got)
		if *cleanup {
			for _, n := range []string{"CQ-TEST", lan} {
				if n != "" {
					_, _ = run("netsh", "interface", "ipv4", "set", "interface", n, "forwarding=disabled")
				}
			}
			fmt.Println("forwarding disabled")
		}
	}
}
