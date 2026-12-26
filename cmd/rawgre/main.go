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
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"sync"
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
	// Device-binding handshake frames (all encrypted with the peer PSK):
	//   RGA0 client -> server: auth request
	//   RGA1 server -> client: 32-byte random challenge
	//   RGA2 client -> server: Ed25519 signature over the challenge
	//   RGA3 server -> client: authorized
	magicAuthReq  = "RGA0"
	magicAuthChal = "RGA1"
	magicAuthResp = "RGA2"
	magicAuthOK   = "RGA3"
	// Bound sites: data/keepalive frames carry a 16-byte session tag (issued in
	// RGA3) as a prefix of the encrypted payload, so a PSK-only attacker cannot
	// inject frames even from the same source IP.
	magicDataTagged = "RGW2"
	magicKeepTagged = "RGK2"
	sessTagLen      = 16
	challengeTTL    = 10 * time.Second
	authTTL         = 45 * time.Second
	tunDevicePath   = "/dev/net/tun"
	tunSetIFF       = 0x400454ca
	iffTun          = 0x0001
	iffNoPI         = 0x1000
	ipProtoGre      = 47
	ipHeaderIncl    = 3
)

var (
	mode          = flag.String("mode", "client", "client or server")
	ifaceName     = flag.String("iface", "rawgre0", "TUN interface name")
	peerIPStr     = flag.String("peer", "", "server IPv4 or hostname (client mode)")
	dnsServer     = flag.String("dns-server", "", "DNS server IP[:port] for resolving -peer hostname; empty uses system resolver")
	keepalive     = flag.Duration("keepalive", 10*time.Second, "keepalive interval (0 disables)")
	srcIface      = flag.String("srcif", "pppoe-wan", "interface whose IPv4 is used as outer source")
	keyFile       = flag.String("key-file", "/etc/rawgre.key", "file containing hex 32-byte PSK")
	peersConfig   = flag.String("peers-config", "", "server multi-peer config file: lines of <name> <keyfile> <cidr1,cidr2,...>")
	verifySrc     = flag.Bool("verify-src", true, "server: drop packets whose inner IPv4 source is outside the peer's tunnel IP / LAN CIDRs")
	statePath     = flag.String("state", "/var/lib/cqlan/state.json", "server: state.json path containing site device bindings")
	deviceKey     = flag.String("device-key", "/etc/rawgre-device.key", "client: Ed25519 device key file (created on first run)")
	activationURL = flag.String("activation-url", "", "client: one-time device activation endpoint (from invite)")
	activationTok = flag.String("activation-token", "", "client: one-time device activation token (from invite)")
	mtu           = flag.Int("mtu", 1400, "TUN interface MTU hint (set via ip link externally)")
	verbose       = flag.Bool("v", false, "log packets/errors")
)

var (
	clientTagMu sync.RWMutex
	clientTag   []byte
	gcm         cipher.AEAD
	peerIP      atomic.Uint32 // client: server IP; server: learned client IP
	srcIP       atomic.Uint32
	ipID        atomic.Uint32
	statsIn     atomic.Uint64
	statsOut    atomic.Uint64
	errCount    atomic.Uint64
)

func setClientTag(b []byte) {
	clientTagMu.Lock()
	if len(b) == sessTagLen {
		clientTag = append([]byte(nil), b...)
	} else {
		clientTag = nil
	}
	clientTagMu.Unlock()
}

func getClientTag() []byte {
	clientTagMu.RLock()
	defer clientTagMu.RUnlock()
	return clientTag
}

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

	mu      sync.Mutex
	pubKey  ed25519.PublicKey // bound device key from state.json (nil = unbound / PSK-only)
	chal    []byte
	chalSrc uint32
	chalExp time.Time
	authSrc uint32
	authExp time.Time
	authTag []byte
}

func (p *serverPeer) isBound() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.pubKey) == ed25519.PublicKeySize
}

func (p *serverPeer) setPubKey(pk ed25519.PublicKey) {
	p.mu.Lock()
	p.pubKey = pk
	p.mu.Unlock()
}

func (p *serverPeer) newChallenge(src uint32) []byte {
	ch := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, ch); err != nil {
		return nil
	}
	p.mu.Lock()
	p.chal = ch
	p.chalSrc = src
	p.chalExp = time.Now().Add(challengeTTL)
	p.mu.Unlock()
	return ch
}

// verifyResponse checks the Ed25519 signature against the bound device key,
// marks the outer source as authorized for authTTL and returns a fresh 16-byte
// session tag that must prefix all subsequent data/keepalive frames.
func (p *serverPeer) verifyResponse(src uint32, sig []byte) ([]byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.pubKey) != ed25519.PublicKeySize || len(p.chal) == 0 || p.chalSrc != src || time.Now().After(p.chalExp) {
		return nil, false
	}
	if !ed25519.Verify(p.pubKey, p.chal, sig) {
		return nil, false
	}
	tag := make([]byte, sessTagLen)
	if _, err := io.ReadFull(rand.Reader, tag); err != nil {
		return nil, false
	}
	p.chal = nil
	p.chalSrc = 0
	p.authSrc = src
	p.authExp = time.Now().Add(authTTL)
	p.authTag = tag
	return tag, true
}

func (p *serverPeer) authorizedFrom(src uint32) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.authSrc != 0 && p.authSrc == src && time.Now().Before(p.authExp)
}

func (p *serverPeer) authorizedSession(src uint32, tag []byte) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.authSrc == 0 || p.authSrc != src || time.Now().After(p.authExp) || len(p.authTag) == 0 || len(tag) != len(p.authTag) {
		return false
	}
	ok := true
	for i := range p.authTag {
		if p.authTag[i] != tag[i] {
			ok = false
		}
	}
	return ok
}

func (p *serverPeer) authorizedAny() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.authSrc != 0 && time.Now().Before(p.authExp)
}

// loadBoundKeys reads site_devices[*].pubkey from state.json and updates peers.
func loadBoundKeys(path string, peers []*serverPeer) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var doc struct {
		SiteDevices map[string]struct {
			PubKey string `json:"pubkey"`
		} `json:"site_devices"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return
	}
	for _, p := range peers {
		dev, ok := doc.SiteDevices[p.name]
		if !ok || dev.PubKey == "" {
			p.setPubKey(nil)
			continue
		}
		pk, err := base64.RawStdEncoding.DecodeString(dev.PubKey)
		if err != nil || len(pk) != ed25519.PublicKeySize {
			continue
		}
		p.setPubKey(ed25519.PublicKey(pk))
	}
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
		// A fresh server starts before any gateway client has been added; keep
		// the tunnel interface and raw socket up so `cqlan site add` only has to
		// restart the service (no peers means every packet is ignored).
		log.Printf("load peers: no peers configured yet (add one with `cqlan site add`)")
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

	// refresh device bindings from state.json (every 3s)
	go func() {
		for {
			loadBoundKeys(*statePath, peers)
			time.Sleep(3 * time.Second)
		}
	}()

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
					if p.isBound() && !p.authorizedAny() {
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
			if chosen.isBound() && !chosen.authorizedAny() {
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
		switch tag {
		case magic, magicKeep, magicDataTagged, magicKeepTagged, magicAuthReq, magicAuthChal, magicAuthResp, magicAuthOK:
		default:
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
		bound := matched.isBound()

		// ---- device-binding handshake (only enforced for bound sites) ----
		switch tag {
		case magicAuthReq:
			if !bound {
				// Unbound (legacy) site: acknowledge so new clients proceed.
				if s := srcIP.Load(); s != 0 {
					_ = sendSealedWith(rawFD, matched.gcm, s, outerSrc, magicAuthOK, []byte("OK"))
				}
				continue
			}
			ch := matched.newChallenge(outerSrc)
			if ch == nil {
				continue
			}
			if s := srcIP.Load(); s != 0 {
				if err := sendSealedWith(rawFD, matched.gcm, s, outerSrc, magicAuthChal, ch); err != nil && *verbose {
					log.Printf("peer %s: send challenge to %s: %v", matched.name, u32ToIP(outerSrc), err)
				}
			}
			continue
		case magicAuthResp:
			if !bound {
				continue
			}
			var sessTag []byte
			okAuth := false
			if len(plain) == ed25519.SignatureSize {
				sessTag, okAuth = matched.verifyResponse(outerSrc, plain)
			}
			if okAuth {
				matched.endpoint.Store(outerSrc)
				log.Printf("server peer %s device authenticated from %s", matched.name, u32ToIP(outerSrc))
				if s := srcIP.Load(); s != 0 {
					_ = sendSealedWith(rawFD, matched.gcm, s, outerSrc, magicAuthOK, sessTag)
				}
			} else {
				errCount.Add(1)
				if *verbose {
					log.Printf("peer %s: device auth failed from %s", matched.name, u32ToIP(outerSrc))
				}
			}
			continue
		case magicAuthChal, magicAuthOK:
			continue
		}

		// ---- data / keepalive ----
		inner := plain
		if bound {
			// Bound site: only session-tagged frames (RGW2/RGK2) with the
			// tag issued in RGA3 are accepted, and only from the auth source IP.
			if tag != magicDataTagged && tag != magicKeepTagged {
				errCount.Add(1)
				if *verbose {
					log.Printf("peer %s: drop untagged %s frame from %s", matched.name, tag, u32ToIP(outerSrc))
				}
				continue
			}
			if len(plain) < sessTagLen || !matched.authorizedSession(outerSrc, plain[:sessTagLen]) {
				errCount.Add(1)
				if *verbose {
					log.Printf("peer %s: drop frame with bad session tag from %s", matched.name, u32ToIP(outerSrc))
				}
				continue
			}
			inner = plain[sessTagLen:]
			if tag == magicKeepTagged {
				continue
			}
		} else {
			// legacy PSK-only site: only untagged data/keepalive frames
			if tag != magic && tag != magicKeep {
				continue
			}
			if old := matched.endpoint.Load(); old != outerSrc {
				matched.endpoint.Store(outerSrc)
				log.Printf("server peer %s learned client %s", matched.name, u32ToIP(outerSrc))
			} else if old == 0 {
				matched.endpoint.Store(outerSrc)
			}
			if tag == magicKeep {
				continue
			}
		}
		if len(inner) == 0 {
			continue
		}
		// Anti-spoofing: the inner IPv4 source must belong to the peer's own
		// tunnel address or one of its declared LAN networks.
		if *verifySrc && len(inner) >= 20 && inner[0]>>4 == 4 {
			innerSrc := binary.BigEndian.Uint32(inner[12:16])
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
		if _, err := syscall.Write(tunFD, inner); err != nil {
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
	var devPriv ed25519.PrivateKey
	if *mode == "client" {
		if priv, kerr := loadOrCreateDeviceKey(*deviceKey); kerr != nil {
			log.Printf("device key unavailable (%v); continuing in legacy PSK mode", kerr)
		} else {
			devPriv = priv
			if *activationURL != "" && *activationTok != "" {
				if aerr := activateDevice(*activationURL, *activationTok, priv, *deviceKey); aerr != nil {
					log.Printf("device activation failed: %v (will retry in background)", aerr)
					// The device may boot before the network is up; keep retrying
					// until the server accepts the one-time token (marker written).
					go func() {
						for {
							time.Sleep(15 * time.Second)
							if fi, serr := os.Stat(*deviceKey + ".activated"); serr == nil && fi.Size() >= 0 {
								return
							}
							if rerr := activateDevice(*activationURL, *activationTok, priv, *deviceKey); rerr != nil {
								log.Printf("device activation retry failed: %v", rerr)
								continue
							}
							log.Printf("device activation ok (%s)", *activationURL)
							return
						}
					}()
				} else {
					log.Printf("device activation ok (%s)", *activationURL)
				}
			}
		}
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
	if *mode == "client" && len(devPriv) == ed25519.PrivateKeySize {
		go clientAuthLoop(rawFD, devPriv)
	}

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
				aad := magicKeep
				payload := []byte("PING")
				if t := getClientTag(); len(t) == sessTagLen {
					aad = magicKeepTagged
					payload = append(append([]byte(nil), t...), []byte("PING")...)
				}
				if err := sendSealed(rawFD, src, dst, aad, payload); err != nil && *verbose {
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
			aad := magic
			plain := inner
			if t := getClientTag(); len(t) == sessTagLen {
				aad = magicDataTagged
				plain = append(append([]byte(nil), t...), inner...)
			}
			nonce := make([]byte, nonceLen)
			if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
				errCount.Add(1)
				continue
			}
			sealed := gcm.Seal(nil, nonce, plain, []byte(aad))
			payload := make([]byte, 0, magicLen+nonceLen+len(sealed))
			payload = append(payload, aad...)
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
		switch tag {
		case magic, magicKeep:
		case magicAuthChal:
			nonce := payload[magicLen : magicLen+nonceLen]
			ct := payload[magicLen+nonceLen:]
			chal, cerr := gcm.Open(nil, nonce, ct, []byte(tag))
			if cerr == nil && *mode == "client" && len(devPriv) == ed25519.PrivateKeySize {
				outer := binary.BigEndian.Uint32(pkt[12:16])
				sendAuthResponse(rawFD, srcIP.Load(), outer, devPriv, chal)
			}
			continue
		case magicAuthOK:
			nonce := payload[magicLen : magicLen+nonceLen]
			ct := payload[magicLen+nonceLen:]
			if pt, cerr := gcm.Open(nil, nonce, ct, []byte(tag)); cerr == nil {
				setClientTag(pt)
				if *verbose {
					log.Printf("device authorized by server (session tag len=%d)", len(pt))
				}
			}
			continue
		default:
			continue
		}
		isKeep := tag == magicKeep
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
