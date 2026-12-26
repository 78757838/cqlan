//go:build windows

package winclient

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cqiot/cqlan/internal/wintun"
)

const (
	magic         = "RGW1"
	magicKeep     = "RGK1"
	magicLen      = 4
	nonceLen      = 12
	gcmTagLen     = 16
	magicAuthReq  = "RGA0"
	magicAuthChal = "RGA1"
	magicAuthResp = "RGA2"
	magicAuthOK   = "RGA3"
	magicDataTag  = "RGW2"
	magicKeepTag  = "RGK2"
	sessTagLen    = 16
	ipProtoGre    = 47
	ipHeaderIncl  = 2
)

// Logger is a small ring logger persisted to disk.
type Logger struct {
	mu    sync.Mutex
	lines []string
	max   int
	file  *os.File
}

func NewLogger(path string) *Logger {
	l := &Logger{max: 400}
	if path != "" {
		_ = os.MkdirAll(filepath.Dir(path), 0o700)
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			l.file = f
		}
	}
	return l
}

func (l *Logger) Add(s string) {
	line := time.Now().Format("2006-01-02 15:04:05 ") + s
	l.mu.Lock()
	l.lines = append(l.lines, line)
	if len(l.lines) > l.max {
		l.lines = l.lines[len(l.lines)-l.max:]
	}
	if l.file != nil {
		_, _ = l.file.WriteString(line + "\n")
	}
	l.mu.Unlock()
}

func (l *Logger) Tail(n int) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.lines) <= n {
		return append([]string{}, l.lines...)
	}
	return append([]string{}, l.lines[len(l.lines)-n:]...)
}

func loadOrCreateDeviceKey(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		s := strings.TrimSpace(string(b))
		for _, dec := range []func(string) ([]byte, error){
			base64.StdEncoding.DecodeString, base64.RawStdEncoding.DecodeString, hex.DecodeString,
		} {
			if raw, derr := dec(s); derr == nil && len(raw) == ed25519.PrivateKeySize {
				return ed25519.PrivateKey(raw), nil
			}
		}
		return nil, fmt.Errorf("bad device key file %s", path)
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(priv)+"\n"), 0o600); err != nil {
		return nil, err
	}
	return priv, nil
}

func activateDevice(url, token string, priv ed25519.PrivateKey, marker string) error {
	if _, err := os.Stat(marker); err == nil {
		return nil
	}
	pub := base64.RawStdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
	body, _ := json.Marshal(map[string]string{"token": token, "pubkey": pub})
	cli := &http.Client{Timeout: 10 * time.Second}
	resp, err := cli.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rb)))
	}
	return os.WriteFile(marker, []byte(time.Now().Format(time.RFC3339)+"\n"), 0o600)
}

// Tunnel is the GRE/47 + wintun datapath.
type Tunnel struct {
	cfg   *Config
	paths Paths
	logs  *Logger

	devKey ed25519.PrivateKey
	aead   cipher.AEAD

	raw     *rawConn
	adapter *wintun.Adapter
	session *wintun.Session

	srcIP  atomic.Uint32
	peerIP atomic.Uint32
	ipID   atomic.Uint32

	tagMu sync.RWMutex
	tag   []byte

	lastRecv atomic.Int64
	debugErr atomic.Int32
	statsIn  atomic.Uint64
	statsOut atomic.Uint64
	errCount atomic.Uint64

	mu      sync.RWMutex
	state   string
	lastErr string
	started time.Time

	cancel context.CancelFunc
	wg     sync.WaitGroup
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

func buildOuterIPv4(src, dst uint32, payload []byte) []byte {
	pkt := make([]byte, 20+len(payload))
	h := pkt[:20]
	h[0] = 0x45
	binary.BigEndian.PutUint16(h[2:4], uint16(len(pkt)))
	binary.BigEndian.PutUint16(h[4:6], uint16(idCounter.Add(1)))
	h[8] = 64
	h[9] = ipProtoGre
	binary.BigEndian.PutUint32(h[12:16], src)
	binary.BigEndian.PutUint32(h[16:20], dst)
	binary.BigEndian.PutUint16(h[10:12], checksum(h[:20]))
	copy(pkt[20:], payload)
	return pkt
}

var idCounter atomic.Uint32

func (t *Tunnel) getTag() []byte {
	t.tagMu.RLock()
	defer t.tagMu.RUnlock()
	if len(t.tag) == sessTagLen {
		return append([]byte{}, t.tag...)
	}
	return nil
}

func (t *Tunnel) setTag(b []byte) {
	t.tagMu.Lock()
	if len(b) == sessTagLen {
		t.tag = append([]byte{}, b...)
	} else {
		t.tag = nil
	}
	t.tagMu.Unlock()
}

func (t *Tunnel) setState(st, errText string) {
	t.mu.Lock()
	t.state = st
	if errText != "" {
		t.lastErr = errText
	}
	t.mu.Unlock()
}

func (t *Tunnel) State() (string, string) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.state, t.lastErr
}

// NewTunnel prepares key material and the device key.
func NewTunnel(cfg *Config, paths Paths, logs *Logger) (*Tunnel, error) {
	kb, err := os.ReadFile(paths.KeyFile)
	if err != nil || len(strings.TrimSpace(string(kb))) != 64 {
		kb = []byte(cfg.Key)
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(kb)))
	if err != nil || len(key) != 32 {
		return nil, errors.New("站点密钥格式错误（需要 64 位十六进制）")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	devKey, err := loadOrCreateDeviceKey(paths.DeviceKey)
	if err != nil {
		return nil, err
	}
	return &Tunnel{cfg: cfg, paths: paths, logs: logs, devKey: devKey, aead: aead, state: "connecting", started: time.Now()}, nil
}

// Start brings up wintun + raw socket and starts the datapath goroutines.
// It returns once the datapath is ready; connection state is tracked async.
func (t *Tunnel) Start() error {
	if err := ensureWintunFile(t.paths.WintunDLL); err != nil {
		return fmt.Errorf("释放 wintun.dll 失败: %v", err)
	}
	if err := wintun.Load(t.paths.WintunDLL); err != nil {
		return err
	}
	ad, err := wintun.OpenAdapter(t.cfg.Iface)
	if err != nil {
		ad, err = wintun.CreateAdapter(t.cfg.Iface, "CQ-LAN", nil)
		if err != nil {
			return fmt.Errorf("创建虚拟网卡 %s 失败: %v", t.cfg.Iface, err)
		}
	}
	sess, err := ad.StartSession()
	if err != nil {
		_ = ad.Close()
		return fmt.Errorf("启动虚拟网卡会话失败: %v", err)
	}
	t.adapter = ad
	t.session = sess
	if err := configureAdapterAddress(t.cfg); err != nil {
		sess.End()
		_ = ad.Close()
		return err
	}

	raw, err := openRawGRE()
	if err != nil {
		sess.End()
		_ = ad.Close()
		return err
	}
	t.raw = raw

	if ip := net.ParseIP(t.cfg.Server); ip != nil && ip.To4() != nil {
		t.peerIP.Store(ipToU32(ip))
	}
	if ip := ActiveLocalIPv4(); ip != "" {
		if v4 := net.ParseIP(ip).To4(); v4 != nil {
			t.srcIP.Store(ipToU32(v4))
		}
	}
	if t.srcIP.Load() == 0 {
		return errors.New("未检测到本机联网的 IPv4 地址")
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.cancel = cancel
	t.started = time.Now()
	t.logs.Add("tunnel starting: " + t.cfg.Server + " iface " + t.cfg.Iface)
	go t.srcLoop(ctx)
	go t.resolveLoop(ctx)
	go t.keepaliveLoop(ctx)
	go t.authLoop(ctx)
	go t.wintunLoop(ctx)
	go t.rawLoop(ctx)
	return nil
}

func (t *Tunnel) Stop() {
	if t.cancel != nil {
		t.cancel()
	}
	t.wg.Wait()
	if t.raw != nil {
		t.raw.Close()
		t.raw = nil
	}
	if t.session != nil {
		t.session.End()
		t.session = nil
	}
	if t.adapter != nil {
		_ = t.adapter.Close()
		t.adapter = nil
	}
}

func (t *Tunnel) srcLoop(ctx context.Context) {
	tk := time.NewTicker(3 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			if ip := ActiveLocalIPv4(); ip != "" {
				if v4 := net.ParseIP(ip).To4(); v4 != nil {
					n := ipToU32(v4)
					if n != t.srcIP.Load() {
						t.srcIP.Store(n)
						t.logs.Add("外层源地址更新为 " + ip)
					}
				}
			}
		}
	}
}

// dnsQueryA sends a minimal UDP A query (avoids Go resolver/EDNS quirks on
// networks with DNS interceptors).
func dnsQueryA(server, host string) (net.IP, error) {
	if _, _, err := net.SplitHostPort(server); err != nil {
		server = net.JoinHostPort(server, "53")
	}
	var idb [2]byte
	_, _ = rand.Read(idb[:])
	q := make([]byte, 12)
	q[0], q[1] = idb[0], idb[1]
	q[2] = 0x01 // RD
	q[5] = 1    // QDCOUNT
	for _, part := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if len(part) == 0 || len(part) > 63 {
			return nil, fmt.Errorf("bad hostname")
		}
		q = append(q, byte(len(part)))
		q = append(q, part...)
	}
	q = append(q, 0, 0, 1, 0, 1) // root, QTYPE=A, QCLASS=IN
	conn, err := net.DialTimeout("udp", server, 3*time.Second)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	if _, err := conn.Write(q); err != nil {
		return nil, err
	}
	resp := make([]byte, 512)
	n, err := conn.Read(resp)
	if err != nil {
		return nil, err
	}
	if n < 12 || resp[0] != q[0] || resp[1] != q[1] || resp[3]&0x0f != 0 {
		return nil, fmt.Errorf("bad DNS response")
	}
	ancount := int(binary.BigEndian.Uint16(resp[6:8]))
	idx := 12
	skipName := func() bool {
		for idx < n {
			l := int(resp[idx])
			if l == 0 {
				idx++
				return true
			}
			if l&0xc0 == 0xc0 {
				idx += 2
				return idx <= n
			}
			idx += 1 + l
		}
		return false
	}
	if !skipName() || idx+4 > n {
		return nil, fmt.Errorf("bad DNS question")
	}
	idx += 4
	for i := 0; i < ancount && idx+10 <= n; i++ {
		if !skipName() || idx+10 > n {
			break
		}
		typ := binary.BigEndian.Uint16(resp[idx : idx+2])
		rdlen := int(binary.BigEndian.Uint16(resp[idx+8 : idx+10]))
		idx += 10
		if idx+rdlen > n {
			break
		}
		if typ == 1 && rdlen == 4 {
			return net.IPv4(resp[idx], resp[idx+1], resp[idx+2], resp[idx+3]), nil
		}
		idx += rdlen
	}
	return nil, fmt.Errorf("no A record")
}

func resolveHost(host, dns string) (net.IP, error) {
	if ip := net.ParseIP(host).To4(); ip != nil {
		return ip, nil
	}
	var firstErr error
	if dns != "" {
		if ip, err := dnsQueryA(dns, host); err == nil && ip != nil && !ip.IsUnspecified() {
			return ip, nil
		} else if err != nil {
			firstErr = err
		} else {
			firstErr = fmt.Errorf("empty DNS answer")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", host); err == nil && len(ips) > 0 {
		return ips[0].To4(), nil
	} else if firstErr == nil {
		firstErr = err
	}
	return nil, firstErr
}

func (t *Tunnel) resolveLoop(ctx context.Context) {
	first := true
	for {
		ip, err := resolveHost(t.cfg.Server, t.cfg.DNSResolver)
		if err == nil {
			n := ipToU32(ip)
			if n != t.peerIP.Load() {
				t.peerIP.Store(n)
				t.logs.Add("服务端 " + t.cfg.Server + " 解析为 " + ip.String())
			}
			first = false
		} else if first {
			t.logs.Add("解析服务端失败: " + err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(func() time.Duration {
			if first {
				return 2 * time.Second
			}
			return 60 * time.Second
		}()):
		}
	}
}

func (t *Tunnel) sendFrame(aad string, plain []byte) error {
	src, dst := t.srcIP.Load(), t.peerIP.Load()
	if src == 0 || dst == 0 || t.raw == nil {
		return errors.New("tunnel not ready")
	}
	nonce := make([]byte, nonceLen)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return err
	}
	sealed := t.aead.Seal(nil, nonce, plain, []byte(aad))
	payload := make([]byte, 0, magicLen+nonceLen+len(sealed))
	payload = append(payload, aad...)
	payload = append(payload, nonce...)
	payload = append(payload, sealed...)
	pkt := buildOuterIPv4(src, dst, payload)
	d := u32ToIP(dst)
	err := t.raw.Send(pkt, [4]byte{d[0], d[1], d[2], d[3]})
	if err != nil && t.debugErr.Add(1) <= 5 {
		t.logs.Add(fmt.Sprintf("raw sendto %s failed: %v", d.String(), err))
	}
	return err
}

func (t *Tunnel) keepaliveLoop(ctx context.Context) {
	d, err := time.ParseDuration(t.cfg.Keepalive)
	if err != nil || d <= 0 {
		d = 10 * time.Second
	}
	send := func() {
		aad, payload := magicKeep, []byte("PING")
		if tag := t.getTag(); len(tag) == sessTagLen {
			aad = magicKeepTag
			payload = append(tag, []byte("PING")...)
		}
		if err := t.sendFrame(aad, payload); err != nil {
			t.errCount.Add(1)
		}
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(1500 * time.Millisecond):
	}
	send()
	tk := time.NewTicker(d)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			send()
		}
	}
}

func (t *Tunnel) authLoop(ctx context.Context) {
	send := func() {
		if err := t.sendFrame(magicAuthReq, []byte("AUTH")); err != nil {
			t.errCount.Add(1)
		}
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(1 * time.Second):
	}
	send()
	tk := time.NewTicker(10 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			send()
		}
	}
}

func (t *Tunnel) wintunLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		pkt, err := t.session.Receive(300 * time.Millisecond)
		if err != nil || pkt == nil || len(pkt) < 20 || pkt[0]>>4 != 4 {
			continue
		}
		aad, plain := magic, pkt
		if tag := t.getTag(); len(tag) == sessTagLen {
			aad = magicDataTag
			plain = append(tag, pkt...)
		}
		if err := t.sendFrame(aad, plain); err != nil {
			t.errCount.Add(1)
			continue
		}
		t.statsOut.Add(1)
	}
}

func (t *Tunnel) rawLoop(ctx context.Context) {
	// WSAGetLastError is per-thread: keep this goroutine pinned so the error
	// after recvfrom belongs to this call.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	buf := make([]byte, 65536)
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		n, srcAddr, err := t.raw.Recv(buf)
		if err != nil {
			continue
		}
		_ = srcAddr
		if n < 20+magicLen+nonceLen+gcmTagLen {
			continue
		}
		pkt := buf[:n]
		if pkt[0]>>4 != 4 || pkt[9] != ipProtoGre {
			continue
		}
		ihl := int(pkt[0]&0x0f) * 4
		if ihl < 20 || ihl > n {
			continue
		}
		payload := pkt[ihl:n]
		tag := string(payload[:magicLen])
		nonce := payload[magicLen : magicLen+nonceLen]
		ct := payload[magicLen+nonceLen:]
		switch tag {
		case magicAuthChal:
			chal, cerr := t.aead.Open(nil, nonce, ct, []byte(tag))
			if cerr != nil {
				t.errCount.Add(1)
				continue
			}
			outer := binary.BigEndian.Uint32(pkt[12:16])
			if outer != 0 {
				// learn real server outer source (DNS/NAT)
				t.peerIP.Store(outer)
			}
			sig := ed25519.Sign(t.devKey, chal)
			if err := t.sendFrame(magicAuthResp, sig); err != nil {
				t.errCount.Add(1)
			}
			continue
		case magicAuthOK:
			pt, cerr := t.aead.Open(nil, nonce, ct, []byte(tag))
			if cerr == nil {
				if len(pt) == sessTagLen {
					t.setTag(pt)
					t.logs.Add("设备认证通过，会话已加密绑定")
				}
			}
			continue
		case magicAuthReq, magicAuthResp:
			continue
		case magic, magicKeep, magicDataTag, magicKeepTag:
		default:
			continue
		}
		plain, oerr := t.aead.Open(nil, nonce, ct, []byte(tag))
		if oerr != nil {
			t.errCount.Add(1)
			continue
		}
		outer := binary.BigEndian.Uint32(pkt[12:16])
		if outer != 0 && outer != t.peerIP.Load() {
			t.peerIP.Store(outer)
		}
		t.lastRecv.Store(time.Now().Unix())
		if tag == magicDataTag || tag == magicKeepTag {
			if len(plain) < sessTagLen {
				continue
			}
			tg := plain[:sessTagLen]
			if cur := t.getTag(); len(cur) == sessTagLen && !bytes.Equal(cur, tg) {
				// new session tag after re-auth
				t.setTag(tg)
			} else if len(cur) == 0 {
				t.setTag(tg)
			}
			plain = plain[sessTagLen:]
		}
		t.statsIn.Add(1)
		if tag == magicKeep || tag == magicKeepTag {
			continue
		}
		if len(plain) < 20 {
			continue
		}
		_ = t.session.Send(plain)
	}
}

// Snapshot returns datapath counters for the status page.
type TunnelStats struct {
	State     string `json:"state"`
	LastErr   string `json:"last_error,omitempty"`
	UptimeS   int64  `json:"uptime_seconds"`
	In        uint64 `json:"packets_in"`
	Out       uint64 `json:"packets_out"`
	Errors    uint64 `json:"errors"`
	Activated bool   `json:"activated"`
	Tagged    bool   `json:"session_tagged"`
}

func (t *Tunnel) Stats() TunnelStats {
	st := TunnelStats{In: t.statsIn.Load(), Out: t.statsOut.Load(), Errors: t.errCount.Load(), UptimeS: int64(time.Since(t.started).Seconds())}
	state, lerr := t.State()
	last := t.lastRecv.Load()
	switch {
	case last > 0 && time.Now().Unix()-last < 30:
		state = "connected"
		lerr = ""
	case state != "disconnected":
		state = "connecting"
	}
	st.State = state
	st.LastErr = lerr
	if t.paths.Marker != "" {
		if _, err := os.Stat(t.paths.Marker); err == nil {
			st.Activated = true
		}
	}
	st.Tagged = len(t.getTag()) == sessTagLen
	return st
}
