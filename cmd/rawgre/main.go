//go:build linux

// rawgre: minimal userspace IP-over-GRE(proto 47) tunnel for Linux.
// Creates a TUN interface and pumps IP packets over raw IPv4 protocol 47
// with AES-256-GCM encryption (PSK). Used between home OpenWrt (client)
// and CT 127 (server) where the 6 Mbps TCP/UDP throttle does not apply to GRE.
package main

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	magic         = "RGW1"
	magicKeep     = "RGK1"
	magicLen      = 4
	nonceLen      = 12
	gcmTagLen     = 16
	outerOverhead = 20 + magicLen + nonceLen + gcmTagLen
	tunDevicePath = "/dev/net/tun"
	tunSetIFF     = 0x400454ca
	iffTun        = 0x0001
	iffNoPI       = 0x1000
	ipProtoGre    = 47
	ipHeaderIncl  = 3
)

var (
	mode        = flag.String("mode", "client", "client or server")
	ifaceName   = flag.String("iface", "rawgre0", "TUN interface name")
	peerIPStr   = flag.String("peer", "", "server IPv4 or hostname (client mode)")
	dnsServer   = flag.String("dns-server", "", "DNS server IP[:port] for resolving -peer hostname; empty uses system resolver")
	keepalive   = flag.Duration("keepalive", 10*time.Second, "keepalive interval (0 disables)")
	srcIface    = flag.String("srcif", "pppoe-wan", "interface whose IPv4 is used as outer source")
	keyFile     = flag.String("key-file", "/etc/rawgre.key", "file containing hex 32-byte PSK")
	peersConfig = flag.String("peers-config", "", "server multi-peer config file: lines of <name> <keyfile> <cidr1,cidr2,...>")
	verifySrc   = flag.Bool("verify-src", true, "server: drop packets whose inner IPv4 source is outside the peer's tunnel IP / LAN CIDRs")
	mtu         = flag.Int("mtu", 1400, "TUN interface MTU hint (set via ip link externally)")
	verbose     = flag.Bool("v", false, "log packets/errors")
)

var (
	gcm      cipher.AEAD
	peerIP   atomic.Uint32 // client: server IP; server: learned client IP
	srcIP    atomic.Uint32
	ipID     atomic.Uint32
	statsIn  atomic.Uint64
	statsOut atomic.Uint64
	errCount atomic.Uint64
)

func ipToU32(ip net.IP) uint32 {
	v4 := ip.To4()
	if v4 == nil {
		return 0
	}
	return binary.BigEndian.Uint32(v4)
}

func u32ToIP(v uint32) net.IP {
	b := make(net.IP, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}

func resolvePeer(host, dns string) (net.IP, error) {
	if v4 := net.ParseIP(host).To4(); v4 != nil {
		return v4, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	res := net.DefaultResolver
	if dns != "" {
		server := dns
		if _, _, err := net.SplitHostPort(server); err != nil {
			server = net.JoinHostPort(server, "53")
		}
		res = &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				d := net.Dialer{Timeout: 3 * time.Second}
				return d.DialContext(ctx, "udp", server)
			},
		}
	}
	ips, err := res.LookupIP(ctx, "ip4", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no A record for %s", host)
	}
	return ips[0].To4(), nil
}

func resolvePeerLoop(host string) {
	for {
		ip, err := resolvePeer(host, *dnsServer)
		if err == nil {
			n := ipToU32(ip)
			old := peerIP.Load()
			if old != n {
				peerIP.Store(n)
				log.Printf("peer %s resolved -> %s", host, ip.String())
			}
			break
		}
		log.Printf("resolve peer %s: %v (retrying)", host, err)
		time.Sleep(2 * time.Second)
	}
	for {
		time.Sleep(60 * time.Second)
		ip, err := resolvePeer(host, *dnsServer)
		if err != nil {
			if *verbose {
				log.Printf("resolve peer %s: %v", host, err)
			}
			continue
		}
		n := ipToU32(ip)
		old := peerIP.Load()
		if old != n {
			peerIP.Store(n)
			log.Printf("peer %s changed %s -> %s", host, u32ToIP(old), ip.String())
		}
	}
}

func ifaceIPv4(name string) (net.IP, error) {
	ifi, err := net.InterfaceByName(name)
	if err != nil {
		return nil, err
	}
	addrs, err := ifi.Addrs()
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			if v4 := ipn.IP.To4(); v4 != nil {
				return v4, nil
			}
		}
	}
	return nil, fmt.Errorf("no IPv4 on %s", name)
}

func refreshSrcLoop() {
	for {
		ip, err := ifaceIPv4(*srcIface)
		if err == nil {
			cur := srcIP.Load()
			n := ipToU32(ip)
			if cur != n {
				srcIP.Store(n)
				log.Printf("outer src %s -> %s", u32ToIP(cur), ip.String())
			}
		} else if *verbose {
			log.Printf("src iface %s: %v", *srcIface, err)
		}
		time.Sleep(3 * time.Second)
	}
}

func openTun(name string) (int, error) {
	fd, err := syscall.Open(tunDevicePath, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	var ifr [40]byte
	copy(ifr[:16], []byte(name))
	flags := uint16(iffTun | iffNoPI)
	*(*uint16)(unsafe.Pointer(&ifr[16])) = flags
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(tunSetIFF), uintptr(unsafe.Pointer(&ifr[0])))
	if errno != 0 {
		syscall.Close(fd)
		return -1, fmt.Errorf("TUNSETIFF %s: %v", name, errno)
	}
	return fd, nil
}

func checksum(hdr []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(hdr); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(hdr[i:]))
	}
	if len(hdr)%2 == 1 {
		sum += uint32(hdr[len(hdr)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return ^uint16(sum)
}

func buildIPv4(src, dst uint32, payload []byte) []byte {
	pkt := make([]byte, 20+len(payload))
	h := pkt[:20]
	h[0] = 0x45
	h[1] = 0
	binary.BigEndian.PutUint16(h[2:4], uint16(len(pkt)))
	binary.BigEndian.PutUint16(h[4:6], uint16(ipID.Add(1)))
	binary.BigEndian.PutUint16(h[6:8], 0) // no DF, allow fragmentation
	h[8] = 64
	h[9] = ipProtoGre
	binary.BigEndian.PutUint32(h[12:16], src)
	binary.BigEndian.PutUint32(h[16:20], dst)
	binary.BigEndian.PutUint16(h[10:12], checksum(h[:20]))
	copy(pkt[20:], payload)
	return pkt
}

type serverPeer struct {
	name     string
	keyFile  string
	gcm      cipher.AEAD
	nets     []*net.IPNet
	endpoint atomic.Uint32
}

func loadServerPeers(path string) ([]*serverPeer, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var peers []*serverPeer
	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			return nil, fmt.Errorf("line %d: expected <name> <keyfile> <cidrs>", lineNo)
		}
		rawKey, err := os.ReadFile(fields[1])
		if err != nil {
			return nil, fmt.Errorf("line %d: %v", lineNo, err)
		}
		key, err := hex.DecodeString(strings.TrimSpace(string(rawKey)))
		if err != nil || len(key) != 32 {
			return nil, fmt.Errorf("line %d: key file must be 64 hex chars", lineNo)
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		p := &serverPeer{name: fields[0], keyFile: fields[1], gcm: aead}
		for _, spec := range strings.Split(fields[2], ",") {
			spec = strings.TrimSpace(spec)
			if spec == "" {
				continue
			}
			_, ipnet, err := net.ParseCIDR(spec)
			if err != nil {
				return nil, fmt.Errorf("line %d: bad cidr %q", lineNo, spec)
			}
			p.nets = append(p.nets, ipnet)
		}
		if len(p.nets) == 0 {
			return nil, fmt.Errorf("line %d: no destination cidrs for peer %s", lineNo, p.name)
		}
		peers = append(peers, p)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(peers) == 0 {
		return nil, fmt.Errorf("no peers configured")
	}
	return peers, nil
}

func sendSealedWith(rawFD int, aead cipher.AEAD, src, dst uint32, aad string, plain []byte) error {
	nonce := make([]byte, nonceLen)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return err
	}
	sealed := aead.Seal(nil, nonce, plain, []byte(aad))
	payload := make([]byte, 0, magicLen+nonceLen+len(sealed))
	payload = append(payload, aad...)
	payload = append(payload, nonce...)
	payload = append(payload, sealed...)
	pkt := buildIPv4(src, dst, payload)
	sa := &syscall.SockaddrInet4{Addr: [4]byte{u32ToIP(dst)[0], u32ToIP(dst)[1], u32ToIP(dst)[2], u32ToIP(dst)[3]}}
	return syscall.Sendto(rawFD, pkt, 0, sa)
}

func sendSealed(rawFD int, src, dst uint32, aad string, plain []byte) error {
	return sendSealedWith(rawFD, gcm, src, dst, aad, plain)
}

func runMultiServer() {
	peers, err := loadServerPeers(*peersConfig)
	if err != nil {
		log.Fatalf("load peers: %v", err)
	}
	tunFD, err := openTun(*ifaceName)
	if err != nil {
		log.Fatalf("open tun: %v", err)
	}
	log.Printf("rawgre multi-server: tun %s ready, peers=%d srcif=%s", *ifaceName, len(peers), *srcIface)

	rawFD, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_RAW, ipProtoGre)
	if err != nil {
		log.Fatalf("raw socket proto 47: %v", err)
	}
	_ = syscall.SetsockoptInt(rawFD, syscall.IPPROTO_IP, ipHeaderIncl, 1)
	_ = syscall.SetsockoptInt(rawFD, syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4*1024*1024)

	go refreshSrcLoop()

	if *keepalive > 0 {
		go func() {
			time.Sleep(2 * time.Second)
			sendAll := func() {
				src := srcIP.Load()
				if src == 0 {
					return
				}
				for _, p := range peers {
					dst := p.endpoint.Load()
					if dst == 0 {
						continue
					}
					if err := sendSealedWith(rawFD, p.gcm, src, dst, magicKeep, []byte("PING")); err != nil && *verbose {
						log.Printf("keepalive peer %s sendto %s: %v", p.name, u32ToIP(dst), err)
					}
				}
			}
			sendAll()
			ticker := time.NewTicker(*keepalive)
			defer ticker.Stop()
			for range ticker.C {
				sendAll()
			}
		}()
	}

	go func() {
		for {
			time.Sleep(30 * time.Second)
			if *verbose {
				var parts []string
				for _, p := range peers {
					parts = append(parts, fmt.Sprintf("%s=%s", p.name, u32ToIP(p.endpoint.Load())))
				}
				log.Printf("stats in=%d out=%d err=%d peers=%s", statsIn.Load(), statsOut.Load(), errCount.Load(), strings.Join(parts, " "))
			}
		}
	}()

	go func() {
		buf := make([]byte, 65536)
		for {
			n, err := syscall.Read(tunFD, buf)
			if err != nil {
				if err == syscall.EINTR {
					continue
				}
				log.Fatalf("tun read: %v", err)
			}
			if n < 20 || n > 65000 {
				continue
			}
			inner := buf[:n]
			if inner[0]>>4 != 4 {
				continue
			}
			dstInner := binary.BigEndian.Uint32(inner[16:20])
			var chosen *serverPeer
			for _, p := range peers {
				for _, nw := range p.nets {
					if nw.Contains(u32ToIP(dstInner)) {
						chosen = p
						break
					}
				}
				if chosen != nil {
					break
				}
			}
			if chosen == nil {
				if *verbose {
					log.Printf("no peer for inner dst %s", u32ToIP(dstInner))
				}
				continue
			}
			dst := chosen.endpoint.Load()
			if dst == 0 {
				continue
			}
			src := srcIP.Load()
			if src == 0 {
				continue
			}
			if err := sendSealedWith(rawFD, chosen.gcm, src, dst, magic, inner); err != nil {
				errCount.Add(1)
				if *verbose {
					log.Printf("sendto peer %s %s: %v", chosen.name, u32ToIP(dst), err)
				}
				continue
			}
			statsOut.Add(1)
		}
	}()

	buf := make([]byte, 65536)
	for {
		n, _, err := syscall.Recvfrom(rawFD, buf, 0)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			log.Fatalf("raw recv: %v", err)
		}
		if n < 20+magicLen+nonceLen+gcmTagLen {
			continue
		}
		pkt := buf[:n]
		ihl := int(pkt[0]&0x0f) * 4
		if pkt[0]>>4 != 4 || ihl < 20 || ihl > n {
			continue
		}
		if pkt[9] != ipProtoGre {
			continue
		}
		payload := pkt[ihl:n]
		if len(payload) < magicLen+nonceLen+gcmTagLen {
			continue
		}
		tag := string(payload[:magicLen])
		isKeep := false
		if tag == magicKeep {
			isKeep = true
		} else if tag != magic {
			continue
		}
		nonce := payload[magicLen : magicLen+nonceLen]
		ct := payload[magicLen+nonceLen:]
		var matched *serverPeer
		var plain []byte
		for _, p := range peers {
			pt, err := p.gcm.Open(nil, nonce, ct, []byte(tag))
			if err == nil {
				matched = p
				plain = pt
				break
			}
		}
		if matched == nil {
			errCount.Add(1)
			continue
		}
		outerSrc := binary.BigEndian.Uint32(pkt[12:16])
		if old := matched.endpoint.Load(); old != outerSrc {
			matched.endpoint.Store(outerSrc)
			log.Printf("server peer %s learned client %s", matched.name, u32ToIP(outerSrc))
		} else if old == 0 {
			matched.endpoint.Store(outerSrc)
		}
		if isKeep {
			continue
		}
		if len(plain) == 0 {
			continue
		}
		// Anti-spoofing: the inner IPv4 source must belong to the peer's own
		// tunnel address or one of its declared LAN networks.
		if *verifySrc && len(plain) >= 20 && plain[0]>>4 == 4 {
			innerSrc := binary.BigEndian.Uint32(plain[12:16])
			ok := false
			for _, nw := range matched.nets {
				if nw.Contains(u32ToIP(innerSrc)) {
					ok = true
					break
				}
			}
			if !ok {
				errCount.Add(1)
				if *verbose {
					log.Printf("peer %s: drop spoofed inner src %s", matched.name, u32ToIP(innerSrc))
				}
				continue
			}
		}
		if _, err := syscall.Write(tunFD, plain); err != nil {
			errCount.Add(1)
			if *verbose {
				log.Printf("tun write: %v", err)
			}
			continue
		}
		statsIn.Add(1)
	}
}

func main() {
	flag.Parse()
	if *mode != "client" && *mode != "server" {
		log.Fatalf("mode must be client or server")
	}
	if *mode == "server" && *peersConfig != "" {
		runMultiServer()
		return
	}

	rawKey, err := os.ReadFile(*keyFile)
	if err != nil {
		log.Fatalf("read key: %v", err)
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(rawKey)))
	if err != nil || len(key) != 32 {
		log.Fatalf("key file must be 64 hex chars (32 bytes)")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		log.Fatalf("aes: %v", err)
	}
	gcm, err = cipher.NewGCM(block)
	if err != nil {
		log.Fatalf("gcm: %v", err)
	}

	if *mode == "client" {
		if *peerIPStr == "" {
			log.Fatalf("client needs -peer")
		}
		if p := net.ParseIP(*peerIPStr).To4(); p != nil {
			peerIP.Store(ipToU32(p))
		} else {
			go resolvePeerLoop(*peerIPStr)
		}
	}

	tunFD, err := openTun(*ifaceName)
	if err != nil {
		log.Fatalf("open tun: %v", err)
	}
	log.Printf("rawgre %s: tun %s ready, srcif=%s", *mode, *ifaceName, *srcIface)

	rawFD, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_RAW, ipProtoGre)
	if err != nil {
		log.Fatalf("raw socket proto 47: %v", err)
	}
	_ = syscall.SetsockoptInt(rawFD, syscall.IPPROTO_IP, ipHeaderIncl, 1)
	// larger socket buffers to reduce loss at bursts
	_ = syscall.SetsockoptInt(rawFD, syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4*1024*1024)

	go refreshSrcLoop()

	// periodic keepalive: refreshes NAT mappings and lets server learn client IP
	if *keepalive > 0 {
		go func() {
			time.Sleep(2 * time.Second)
			sendKeepalive := func() {
				src := srcIP.Load()
				dst := peerIP.Load()
				if src == 0 || dst == 0 {
					return
				}
				if err := sendSealed(rawFD, src, dst, magicKeep, []byte("PING")); err != nil && *verbose {
					log.Printf("keepalive sendto %s: %v", u32ToIP(dst), err)
				}
			}
			sendKeepalive()
			ticker := time.NewTicker(*keepalive)
			defer ticker.Stop()
			for range ticker.C {
				sendKeepalive()
			}
		}()
	}

	// stats loop
	go func() {
		for {
			time.Sleep(30 * time.Second)
			if *verbose {
				log.Printf("stats in=%d out=%d err=%d peer=%s src=%s", statsIn.Load(), statsOut.Load(), errCount.Load(), u32ToIP(peerIP.Load()), u32ToIP(srcIP.Load()))
			}
		}
	}()

	// TUN -> raw
	go func() {
		buf := make([]byte, 65536)
		for {
			n, err := syscall.Read(tunFD, buf)
			if err != nil {
				if err == syscall.EINTR {
					continue
				}
				log.Fatalf("tun read: %v", err)
			}
			if n <= 0 || n > 65000 {
				continue
			}
			inner := buf[:n]
			// need IP version 4
			if inner[0]>>4 != 4 {
				continue
			}
			if *mode == "server" && peerIP.Load() == 0 {
				// no client learned yet: drop
				continue
			}
			src := srcIP.Load()
			if src == 0 {
				continue
			}
			dst := peerIP.Load()
			if dst == 0 {
				continue
			}
			nonce := make([]byte, nonceLen)
			if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
				errCount.Add(1)
				continue
			}
			sealed := gcm.Seal(nil, nonce, inner, []byte(magic))
			payload := make([]byte, 0, magicLen+nonceLen+len(sealed))
			payload = append(payload, magic...)
			payload = append(payload, nonce...)
			payload = append(payload, sealed...)
			pkt := buildIPv4(src, dst, payload)
			sa := &syscall.SockaddrInet4{Addr: [4]byte{u32ToIP(dst)[0], u32ToIP(dst)[1], u32ToIP(dst)[2], u32ToIP(dst)[3]}}
			if err := syscall.Sendto(rawFD, pkt, 0, sa); err != nil {
				errCount.Add(1)
				if *verbose {
					log.Printf("sendto %s: %v", u32ToIP(dst), err)
				}
				continue
			}
			statsOut.Add(1)
		}
	}()

	// raw -> TUN
	buf := make([]byte, 65536)
	for {
		n, _, err := syscall.Recvfrom(rawFD, buf, 0)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			log.Fatalf("raw recv: %v", err)
		}
		if n < 20+magicLen+nonceLen+gcmTagLen {
			continue
		}
		pkt := buf[:n]
		ihl := int(pkt[0]&0x0f) * 4
		if pkt[0]>>4 != 4 || ihl < 20 || ihl > n {
			continue
		}
		if pkt[9] != ipProtoGre {
			continue
		}
		payload := pkt[ihl:n]
		if len(payload) < magicLen+nonceLen+gcmTagLen {
			continue
		}
		tag := string(payload[:magicLen])
		isKeep := false
		if tag == magicKeep {
			isKeep = true
		} else if tag != magic {
			continue
		}
		nonce := payload[magicLen : magicLen+nonceLen]
		ct := payload[magicLen+nonceLen:]
		plain, err := gcm.Open(nil, nonce, ct, []byte(tag))
		if err != nil {
			errCount.Add(1)
			continue
		}
		src := binary.BigEndian.Uint32(pkt[12:16])
		if *mode == "server" {
			cur := peerIP.Load()
			if cur != src {
				peerIP.Store(src)
				log.Printf("server learned client %s", u32ToIP(src))
			}
		} else {
			// client: accept only from configured peer
			if src != peerIP.Load() {
				// could be NAT source change; accept anyway after auth, log once
				if *verbose {
					log.Printf("client: auth-ok packet from %s (expected %s)", u32ToIP(src), u32ToIP(peerIP.Load()))
				}
			}
		}
		if isKeep {
			continue
		}
		if _, err := syscall.Write(tunFD, plain); err != nil {
			errCount.Add(1)
			if *verbose {
				log.Printf("tun write: %v", err)
			}
			continue
		}
		statsIn.Add(1)
	}
}
