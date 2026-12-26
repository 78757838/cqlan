//go:build windows

package winclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/cqiot/cqlan/internal/invite"
)

// Probe is one reachability probe shown on the status page.
type Probe struct {
	Target    string  `json:"target"`
	OK        bool    `json:"ok"`
	RTTms     float64 `json:"rtt_ms"`
	CheckedAt string  `json:"checked_at"`
	Error     string  `json:"error,omitempty"`
}

// Daemon holds the running Windows gateway client state.
type Daemon struct {
	cfgPath string
	paths   Paths
	logs    *Logger
	tun     *Tunnel

	mu         sync.RWMutex
	cfg        *Config
	routes     []string
	routesRev  int64
	routesSrc  string
	syncedAt   string
	routesErr  string
	probes     []Probe
	lanIf      string
	lanIP      string
	lastErr    string
	natSources []string

	started  time.Time
	resyncCh chan struct{}
	quitCh   chan struct{}
	webSrv   *http.Server
}

type RunOptions struct {
	OpenBrowser bool
}

var instanceMutex syscall.Handle

func acquireSingleInstance() error {
	k32 := syscall.NewLazyDLL("kernel32.dll")
	create := k32.NewProc("CreateMutexW")
	name, _ := syscall.UTF16PtrFromString(`Global\CQ-LAN-Windows-Client`)
	h, _, err := create.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 {
		return fmt.Errorf("CreateMutex: %v", err)
	}
	if errno, ok := err.(syscall.Errno); ok && errno == 183 /*ERROR_ALREADY_EXISTS*/ {
		return errors.New("CQ-LAN 客户端已在运行（单实例）")
	}
	instanceMutex = syscall.Handle(h)
	return nil
}

func probeOne(target string) Probe {
	p := Probe{Target: target, CheckedAt: time.Now().Format("15:04:05")}
	cmd := exec.Command("ping", "-4", "-n", "1", "-w", "1500", target)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.CombinedOutput()
	if err != nil {
		p.Error = "不可达"
		return p
	}
	re := regexp.MustCompile(`[=<]\s*([0-9.]+)\s*ms`)
	if m := re.FindStringSubmatch(string(out)); len(m) > 1 {
		p.OK = true
		p.RTTms, _ = strconv.ParseFloat(m[1], 64)
		return p
	}
	p.Error = "不可达"
	return p
}

func fetchRoutes(url string) (int64, []string, error) {
	cli := &http.Client{Timeout: 10 * time.Second}
	resp, err := cli.Get(url)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, nil, fmt.Errorf("route sync HTTP %d", resp.StatusCode)
	}
	var doc struct {
		Rev    int64    `json:"rev"`
		Routes []string `json:"routes"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&doc); err != nil {
		return 0, nil, fmt.Errorf("decode routes: %w", err)
	}
	clean, err := canonList(doc.Routes)
	if err != nil {
		return 0, nil, err
	}
	return doc.Rev, clean, nil
}

func (d *Daemon) setErr(msg string) {
	d.mu.Lock()
	d.lastErr = msg
	if msg != "" {
		d.logs.Add(msg)
	}
	d.mu.Unlock()
}

func natSourcesFor(cfg *Config, routes []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	add(cfg.TunnelCIDR())
	for _, r := range routes {
		add(r)
	}
	return out
}

// applyLan applies allow_lan state using WinNAT + interface forwarding.
func (d *Daemon) applyLan() error {
	d.mu.RLock()
	cfg := *d.cfg
	routes := append([]string{}, d.routes...)
	d.mu.RUnlock()
	if !cfg.AllowLAN {
		removeAllNetNat()
		setForwarding(cfg.Iface, "disabled")
		if lan := d.lanIface(); lan != "" {
			setForwarding(lan, "disabled")
		}
		setIPEnableRouter(false)
		d.mu.Lock()
		d.lanIf, d.lanIP = "", ""
		d.natSources = nil
		d.mu.Unlock()
		return nil
	}
	lanIf, lanIP, err := DetectLAN(&cfg)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.lanIf, d.lanIP = lanIf, lanIP
	d.mu.Unlock()
	setIPEnableRouter(true)
	setForwarding(cfg.Iface, "enabled")
	setForwarding(lanIf, "enabled")
	addFirewallRule()
	srcs := natSourcesFor(&cfg, routes)
	d.mu.RLock()
	same := strings.Join(srcs, ",") == strings.Join(d.natSources, ",")
	d.mu.RUnlock()
	if !same {
		removeAllNetNat()
		for _, s := range srcs {
			if err := ensureNetNat(s); err != nil {
				return err
			}
		}
		d.mu.Lock()
		d.natSources = srcs
		d.mu.Unlock()
	}
	return nil
}

func (d *Daemon) lanIface() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.lanIf
}

// applyCurrentRoutes computes desired routes and applies them via netsh.
func (d *Daemon) applyCurrentRoutes() {
	d.mu.RLock()
	cfg := *d.cfg
	d.mu.RUnlock()
	desired, skipped := desiredRoutes(&cfg, cfg.Routes)
	if len(skipped) > 0 {
		d.logs.Add("已忽略与本机局域网重叠的路由: " + strings.Join(skipped, ", "))
	}
	applied, err := applyWindowsRoutes(&cfg, d.paths.RoutesState, desired)
	d.mu.Lock()
	d.routes = applied
	d.routesSrc = "static"
	d.routesErr = ""
	if err != nil {
		d.routesErr = err.Error()
	}
	d.mu.Unlock()
	if err != nil {
		d.setErr("应用路由: " + err.Error())
	}
}

func (d *Daemon) syncRoutes() {
	d.mu.RLock()
	cfg := *d.cfg
	d.mu.RUnlock()
	if cfg.RoutesURL == "" {
		d.applyCurrentRoutes()
		_ = d.applyLan()
		return
	}
	rev, routes, err := fetchRoutes(cfg.RoutesURL)
	now := time.Now().Format("2006-01-02 15:04:05")
	if err != nil {
		d.mu.Lock()
		d.routesErr = err.Error()
		d.mu.Unlock()
		d.logs.Add("路由同步失败: " + err.Error())
		if len(d.routes) == 0 {
			d.applyCurrentRoutes()
		}
		_ = d.applyLan()
		return
	}
	desired, skipped := desiredRoutes(&cfg, routes)
	if len(skipped) > 0 {
		d.logs.Add("已忽略与服务端下发重叠本机局域网的路由: " + strings.Join(skipped, ", "))
	}
	applied, aerr := applyWindowsRoutes(&cfg, d.paths.RoutesState, desired)
	if aerr != nil {
		d.setErr("应用路由: " + aerr.Error())
	}
	d.mu.Lock()
	d.routes = applied
	d.routesRev = rev
	d.routesSrc = "sync"
	d.syncedAt = now
	d.routesErr = errString(aerr)
	d.mu.Unlock()
	_ = d.applyLan()
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (d *Daemon) probeLoop() {
	targets := func() []string {
		d.mu.RLock()
		defer d.mu.RUnlock()
		ts := append([]string{}, d.cfg.ProbeTargets...)
		if len(ts) == 0 && d.cfg.HubTun != "" {
			ts = []string{d.cfg.HubTun}
		}
		return ts
	}
	run := func() {
		ts := targets()
		out := make([]Probe, len(ts))
		var wg sync.WaitGroup
		for i, t := range ts {
			wg.Add(1)
			go func(i int, t string) {
				defer wg.Done()
				out[i] = probeOne(t)
			}(i, t)
		}
		wg.Wait()
		d.mu.Lock()
		d.probes = out
		d.mu.Unlock()
	}
	run()
	tk := time.NewTicker(20 * time.Second)
	defer tk.Stop()
	for {
		select {
		case <-d.quitCh:
			return
		case <-tk.C:
			run()
		}
	}
}

func (d *Daemon) activationLoop() {
	for {
		d.mu.RLock()
		url, tok := d.cfg.ActivationURL, d.cfg.ActivationToken
		priv := d.tun.devKey
		d.mu.RUnlock()
		if url == "" || tok == "" {
			return
		}
		if err := activateDevice(url, tok, priv, d.paths.Marker); err == nil {
			d.logs.Add("设备激活成功（已绑定）")
			return
		} else {
			d.logs.Add("设备激活失败（15 秒后重试）: " + err.Error())
		}
		select {
		case <-d.quitCh:
			return
		case <-time.After(15 * time.Second):
		}
	}
}

// StatusSnapshot builds the status document served by the API/status file.
func (d *Daemon) StatusSnapshot() map[string]any {
	d.mu.RLock()
	cfg := *d.cfg
	routes := append([]string{}, d.routes...)
	probes := append([]Probe{}, d.probes...)
	lanIf, lanIP := d.lanIf, d.lanIP
	rev, rsrc, synced, rerr, lastErr := d.routesRev, d.routesSrc, d.syncedAt, d.routesErr, d.lastErr
	d.mu.RUnlock()
	ts := d.tun.Stats()
	activation := "legacy"
	if cfg.ActivationURL != "" || cfg.ActivationToken != "" {
		if _, err := os.Stat(d.paths.Marker); err == nil {
			activation = "activated"
		} else {
			activation = "pending"
		}
	}
	return map[string]any{
		"time":             time.Now().Format("2006-01-02 15:04:05"),
		"client_version":   Version,
		"config_path":      d.cfgPath,
		"name":             cfg.Name,
		"server":           cfg.Server,
		"tunnel_ip":        cfg.TunnelIP,
		"hub_tun":          cfg.HubTun,
		"iface":            cfg.Iface,
		"srcif":            d.srcIf(),
		"lan_if":           lanIf,
		"lan_ip":           lanIP,
		"web_listen":       cfg.Web.Listen,
		"allow_lan":        cfg.AllowLAN,
		"state":            ts.State,
		"activation":       activation,
		"key_fingerprint":  KeyFingerprint(cfg.Key),
		"firewall_backend": "win-NAT",
		"routes":           routes,
		"routes_rev":       rev,
		"routes_source":    rsrc,
		"routes_synced_at": synced,
		"routes_error":     rerr,
		"probes":           probes,
		"uptime_seconds":   int64(time.Since(d.started).Seconds()),
		"last_error":       firstNonEmpty(lastErr, ts.LastErr),
		"wintun_sha256":    WintunSHA256,
		"session_tagged":   ts.Tagged,
		"packets_in":       ts.In,
		"packets_out":      ts.Out,
		"packet_errors":    ts.Errors,
	}
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (d *Daemon) srcIf() string {
	if ip := ActiveLocalIPv4(); ip != "" {
		return ip
	}
	return ""
}

// PublicConfig returns the config for the web UI (secrets masked).
func (d *Daemon) PublicConfig() map[string]any {
	d.mu.RLock()
	c := *d.cfg
	d.mu.RUnlock()
	return map[string]any{
		"name": c.Name, "server": c.Server, "tunnel_ip": c.TunnelIP, "hub_tun": c.HubTun,
		"routes": nonNil(c.Routes), "routes_url": c.RoutesURL,
		"activation_url": c.ActivationURL, "activation_set": c.ActivationToken != "",
		"allow_lan": c.AllowLAN, "lan_cidrs": nonNil(c.LANCIDRs),
		"dns_resolver": c.DNSResolver, "mtu": c.MTU, "keepalive": c.Keepalive,
		"iface": c.Iface, "srcif": c.SrcIf, "lan_if": c.LANIf, "lan_ip": c.LANIP,
		"probe_targets": nonNil(c.ProbeTargets),
		"web_listen":    c.Web.Listen,
		"key_masked":    MaskKey(c.Key), "key_fingerprint": KeyFingerprint(c.Key),
		"web_password_set": c.Web.Password != "",
		"config_path":      d.cfgPath,
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return append([]string{}, s...)
}

type configForm struct {
	Name             *string   `json:"name"`
	Server           *string   `json:"server"`
	Key              *string   `json:"key"`
	TunnelIP         *string   `json:"tunnel_ip"`
	HubTun           *string   `json:"hub_tun"`
	Routes           *[]string `json:"routes"`
	RoutesURL        *string   `json:"routes_url"`
	ActivationURL    *string   `json:"activation_url"`
	ActivationToken  *string   `json:"activation_token"`
	AllowLAN         *bool     `json:"allow_lan"`
	LANCIDRs         *[]string `json:"lan_cidrs"`
	DNSResolver      *string   `json:"dns_resolver"`
	MTU              *int      `json:"mtu"`
	Keepalive        *string   `json:"keepalive"`
	SrcIf            *string   `json:"srcif"`
	LANIf            *string   `json:"lan_if"`
	LANIP            *string   `json:"lan_ip"`
	ProbeTargets     *[]string `json:"probe_targets"`
	WebListen        *string   `json:"web_listen"`
	WebPassword      *string   `json:"web_password"`
	WebPasswordClear bool      `json:"web_password_clear"`
}

func (d *Daemon) UpdateConfigEx(f configForm) ([]string, bool, error) {
	d.mu.RLock()
	c := *d.cfg
	d.mu.RUnlock()
	old := c
	var changed []string
	setS := func(name string, dst *string, src *string, secret bool) {
		if src == nil {
			return
		}
		v := strings.TrimSpace(*src)
		if secret && v == "" {
			return
		}
		if v != *dst {
			*dst = v
			changed = append(changed, name)
		}
	}
	if f.Name != nil {
		setS("name", &c.Name, f.Name, false)
	}
	if f.Server != nil {
		setS("server", &c.Server, f.Server, false)
	}
	if f.Key != nil {
		setS("key", &c.Key, f.Key, true)
	}
	if f.TunnelIP != nil {
		setS("tunnel_ip", &c.TunnelIP, f.TunnelIP, false)
	}
	if f.HubTun != nil {
		setS("hub_tun", &c.HubTun, f.HubTun, false)
	}
	if f.Routes != nil {
		c.Routes = append([]string{}, (*f.Routes)...)
		changed = append(changed, "routes")
	}
	if f.RoutesURL != nil {
		setS("routes_url", &c.RoutesURL, f.RoutesURL, false)
	}
	if f.ActivationURL != nil {
		setS("activation_url", &c.ActivationURL, f.ActivationURL, false)
	}
	if f.ActivationToken != nil {
		setS("activation_token", &c.ActivationToken, f.ActivationToken, true)
	}
	if f.AllowLAN != nil && *f.AllowLAN != c.AllowLAN {
		c.AllowLAN = *f.AllowLAN
		changed = append(changed, "allow_lan")
	}
	if f.LANCIDRs != nil {
		c.LANCIDRs = append([]string{}, (*f.LANCIDRs)...)
		changed = append(changed, "lan_cidrs")
	}
	if f.DNSResolver != nil {
		setS("dns_resolver", &c.DNSResolver, f.DNSResolver, false)
	}
	if f.MTU != nil && *f.MTU != c.MTU {
		c.MTU = *f.MTU
		changed = append(changed, "mtu")
	}
	if f.Keepalive != nil {
		setS("keepalive", &c.Keepalive, f.Keepalive, false)
	}
	if f.SrcIf != nil {
		setS("srcif", &c.SrcIf, f.SrcIf, false)
	}
	if f.LANIf != nil {
		setS("lan_if", &c.LANIf, f.LANIf, false)
	}
	if f.LANIP != nil {
		setS("lan_ip", &c.LANIP, f.LANIP, false)
	}
	if f.ProbeTargets != nil {
		c.ProbeTargets = append([]string{}, (*f.ProbeTargets)...)
		changed = append(changed, "probe_targets")
	}
	if f.WebListen != nil {
		setS("web_listen", &c.Web.Listen, f.WebListen, false)
	}
	if f.WebPasswordClear {
		if c.Web.Password != "" {
			c.Web.Password = ""
			changed = append(changed, "web_password")
		}
	} else if f.WebPassword != nil {
		setS("web_password", &c.Web.Password, f.WebPassword, true)
	}
	if err := c.Validate(); err != nil {
		return nil, false, err
	}
	if len(changed) == 0 {
		return nil, false, nil
	}
	if err := SaveConfig(d.cfgPath, &c); err != nil {
		return nil, false, err
	}
	_ = os.WriteFile(d.paths.KeyFile, []byte(c.Key+"\n"), 0o600)
	if c.ActivationToken != old.ActivationToken && c.ActivationToken != "" {
		_ = os.Remove(d.paths.Marker)
		go d.activationLoop()
	}
	identityChanged := c.Server != old.Server || c.Key != old.Key || c.TunnelIP != old.TunnelIP ||
		c.MTU != old.MTU || c.Keepalive != old.Keepalive
	d.mu.Lock()
	d.cfg = &c
	d.mu.Unlock()
	if !identityChanged {
		go func() {
			d.applyCurrentRoutesForSync()
			_ = d.applyLan()
		}()
	}
	return changed, identityChanged, nil
}

func (d *Daemon) applyCurrentRoutesForSync() {
	d.mu.RLock()
	hasSync := d.cfg.RoutesURL != ""
	d.mu.RUnlock()
	if hasSync {
		select {
		case d.resyncCh <- struct{}{}:
		default:
		}
		return
	}
	d.applyCurrentRoutes()
}

// ImportInviteLink imports an invite link or JSON from the UI.
func (d *Daemon) ImportInviteLink(link, jsonText string) (string, error) {
	var inv invite.Invite
	var err error
	switch {
	case strings.TrimSpace(link) != "":
		inv, err = invite.ParseLink(link)
	case strings.TrimSpace(jsonText) != "":
		inv, err = invite.ParseJSON([]byte(jsonText))
	default:
		err = errors.New("缺少邀请内容")
	}
	if err != nil {
		return "", err
	}
	var oldCfg *Config
	if old, err := LoadConfig(d.cfgPath); err == nil {
		oldCfg = old
	}
	c, _, err := ImportInvite(d.cfgPath, inv)
	if err != nil {
		return "", err
	}
	identity := oldCfg == nil || oldCfg.Key != c.Key || oldCfg.TunnelIP != c.TunnelIP || oldCfg.Server != c.Server
	d.mu.Lock()
	d.cfg = c
	d.mu.Unlock()
	go d.activationLoop()
	if identity {
		msg := "已导入邀请：" + c.Name + "（连接参数已变更，请重启客户端使其生效）"
		return msg, nil
	}
	d.applyCurrentRoutesForSync()
	_ = d.applyLan()
	return "已导入邀请：" + c.Name, nil
}

// Diagnostics returns a redacted troubleshooting bundle.
func (d *Daemon) Diagnostics() map[string]any {
	d.mu.RLock()
	c := *d.cfg
	c.Key = MaskKey(c.Key)
	if c.ActivationToken != "" {
		c.ActivationToken = "***"
	}
	if c.Web.Password != "" {
		c.Web.Password = "***"
	}
	d.mu.RUnlock()
	return map[string]any{
		"status":       d.StatusSnapshot(),
		"config":       c,
		"logs":         d.logs.Tail(300),
		"generated_at": time.Now().Format(time.RFC3339),
	}
}

func (d *Daemon) statusWriter() {
	for {
		select {
		case <-d.quitCh:
			return
		case <-time.After(2 * time.Second):
		}
		b, err := json.MarshalIndent(d.StatusSnapshot(), "", "  ")
		if err == nil {
			tmp := d.paths.StatusFile + ".tmp"
			if os.WriteFile(tmp, append(b, '\n'), 0o644) == nil {
				_ = os.Rename(tmp, d.paths.StatusFile)
			}
		}
	}
}

func cleanupRuntime(cfg *Config, statePath string) {
	if cfg == nil {
		return
	}
	removeAllTunnelRoutes(cfg, statePath)
	removeAllNetNat()
	setForwarding(cfg.Iface, "disabled")
	setIPEnableRouter(false)
	deleteFirewallRule()
}

// Cleanup stops nothing but removes routes/NAT/forwarding/firewall artifacts.
func Cleanup(cfgPath string) error {
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	p := PathsFor(cfgPath, cfg)
	cleanupRuntime(cfg, p.RoutesState)
	return nil
}

// Run starts the Windows gateway daemon.
func Run(cfgPath string, opts RunOptions) error {
	if err := acquireSingleInstance(); err != nil {
		return err
	}
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		if os.IsNotExist(err) {
			if inv, ok := EmbeddedInvite(); ok {
				cfg, _, err = ImportInvite(cfgPath, inv)
				if err == nil {
					fmt.Println("已从内嵌邀请初始化配置:", cfg.Name)
				}
			}
		}
		if err != nil {
			return fmt.Errorf("读取配置失败: %v（可先执行 import）", err)
		}
	}
	p := PathsFor(cfgPath, cfg)
	_ = os.MkdirAll(p.Dir, 0o700)
	logs := NewLogger(p.LogFile)
	tun, err := NewTunnel(cfg, p, logs)
	if err != nil {
		return err
	}
	d := &Daemon{cfgPath: cfgPath, paths: p, logs: logs, tun: tun, cfg: cfg, started: time.Now(),
		resyncCh: make(chan struct{}, 1), quitCh: make(chan struct{})}
	defer func() {
		close(d.quitCh)
		tun.Stop()
		cleanupRuntime(cfg, p.RoutesState)
		_ = d.stopWeb()
	}()

	logs.Add("CQ-LAN Windows 客户端 " + Version + " 启动，站点 " + cfg.Name)
	if err := tun.Start(); err != nil {
		return err
	}
	d.applyCurrentRoutes()
	if cfg.RoutesURL != "" {
		d.syncRoutes()
	} else if err := d.applyLan(); err != nil {
		d.setErr("allow_lan: " + err.Error())
	}
	go d.activationLoop()
	go d.probeLoop()
	go d.statusWriter()
	go func() {
		tk := time.NewTicker(30 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-d.quitCh:
				return
			case <-d.resyncCh:
				d.syncRoutes()
			case <-tk.C:
				d.syncRoutes()
			}
		}
	}()
	if err := d.startWeb(); err != nil {
		logs.Add("状态页启动失败: " + err.Error())
	} else if opts.OpenBrowser {
		openBrowser("http://" + cfg.Web.Listen + "/")
	}
	fmt.Printf("CQ-LAN 网关客户端已启动：站点 %s，状态页 http://%s/\n按 Ctrl+C 退出并清理路由/规则。\n", cfg.Name, cfg.Web.Listen)

	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	logs.Add("收到退出信号，正在清理…")
	return nil
}

func openBrowser(url string) {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	_ = cmd.Start()
}

// unused helper kept for sorting targets deterministically in diagnostics.
func sortedKeys(m map[string]bool) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

var _ = net.IPv4len
var _ = sortedKeys
