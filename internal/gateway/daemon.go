package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ClientVersion is set by the CLI (-ldflags "-X .../gateway.ClientVersion=x").
var ClientVersion = "dev"

// ProbeResult is one ping probe outcome shown on the status page.
type ProbeResult struct {
	Target    string  `json:"target"`
	OK        bool    `json:"ok"`
	RTTms     float64 `json:"rtt_ms"`
	CheckedAt string  `json:"checked_at"`
	Error     string  `json:"error,omitempty"`
}

// Status is the JSON snapshot served by /api/status and status.json.
type Status struct {
	Time            string        `json:"time"`
	ClientVersion   string        `json:"client_version"`
	ConfigPath      string        `json:"config_path"`
	Name            string        `json:"name"`
	Server          string        `json:"server"`
	TunnelIP        string        `json:"tunnel_ip"`
	HubTun          string        `json:"hub_tun,omitempty"`
	Iface           string        `json:"iface"`
	SrcIf           string        `json:"srcif"`
	LANIf           string        `json:"lan_if"`
	LANIP           string        `json:"lan_ip"`
	AllowLAN        bool          `json:"allow_lan"`
	State           string        `json:"state"` // connecting | connected | disconnected
	RawgrePID       int           `json:"rawgre_pid"`
	RawgreRestarts  int           `json:"rawgre_restarts"`
	Activation      string        `json:"activation"` // activated | pending | legacy
	KeyFingerprint  string        `json:"key_fingerprint"`
	FirewallBackend string        `json:"firewall_backend"`
	Routes          []string      `json:"routes"`
	RoutesRev       int64         `json:"routes_rev"`
	RoutesSource    string        `json:"routes_source"`
	RoutesSyncedAt  string        `json:"routes_synced_at,omitempty"`
	RoutesError     string        `json:"routes_error,omitempty"`
	Probes          []ProbeResult `json:"probes"`
	UptimeSeconds   int64         `json:"uptime_seconds"`
	LastError       string        `json:"last_error,omitempty"`
}

// Logs returns the last n log lines.
func (s *Status) Logs() []string { return nil }

type ringLog struct {
	mu    sync.Mutex
	lines []string
	max   int
	file  *os.File
}

func newRingLog(max int) *ringLog { return &ringLog{max: max} }

func (r *ringLog) add(line string) {
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return
	}
	if len(line) > 2000 {
		line = line[:2000]
	}
	stamp := time.Now().Format("2006-01-02 15:04:05")
	full := stamp + " " + line
	r.mu.Lock()
	r.lines = append(r.lines, full)
	if len(r.lines) > r.max {
		r.lines = r.lines[len(r.lines)-r.max:]
	}
	if r.file != nil {
		_, _ = r.file.WriteString(full + "\n")
	}
	r.mu.Unlock()
}

func (r *ringLog) tail(n int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n <= 0 || len(r.lines) <= n {
		return append([]string{}, r.lines...)
	}
	return append([]string{}, r.lines[len(r.lines)-n:]...)
}

type childExit struct {
	gen int
	err error
}

// Daemon supervises one gateway client instance.
type Daemon struct {
	cfgPath string
	paths   Paths
	started time.Time

	mu       sync.RWMutex
	cfg      *Config
	rawgre   string
	gen      int
	state    string
	lastErr  string
	backend  string
	probes   []ProbeResult
	routes   RoutesState
	restarts int
	lanIf    string
	lanIP    string
	srcIf    string

	routeMgr *RouteManager
	logs     *ringLog

	opsMu     sync.Mutex // serialises firewall/routes/child lifecycle
	child     *exec.Cmd
	childPID  int
	childWait chan struct{}
	childCtx  context.Context
	cancelGen context.CancelFunc
	nextStart time.Time
	backoff   time.Duration

	reloadCh  chan struct{}
	resyncCh  chan struct{}
	restartCh chan struct{}
	quitCh    chan struct{}
	childDone chan childExit
	cfgMtime  time.Time

	webMu     sync.Mutex
	webSrv    *http.Server
	webSock   string
	webListen string

	statusOnce sync.Once
}

// Run starts the gateway daemon in the foreground.
func Run(cfgPath string) error {
	d := &Daemon{
		cfgPath:   cfgPath,
		started:   time.Now(),
		logs:      newRingLog(400),
		reloadCh:  make(chan struct{}, 1),
		resyncCh:  make(chan struct{}, 1),
		restartCh: make(chan struct{}, 1),
		quitCh:    make(chan struct{}, 1),
		childDone: make(chan childExit, 4),
		backoff:   2 * time.Second,
	}
	if err := d.loadConfig(); err != nil {
		return err
	}
	if err := d.initRuntime(); err != nil {
		return err
	}
	defer d.closeLog()

	os.MkdirAll(d.paths.Dir, 0o700)
	_ = os.WriteFile(d.paths.PIDFile, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600)
	defer os.Remove(d.paths.PIDFile)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigCh)

	d.ensureWeb()
	go d.statusWriter()
	go d.probeLoop()

	d.startTunnel()
	tick := time.NewTicker(1 * time.Second)
	defer tick.Stop()

	for {
		select {
		case s := <-sigCh:
			if s == syscall.SIGHUP {
				d.triggerReload()
				continue
			}
			d.shutdown()
			return nil
		case <-d.reloadCh:
			d.logs.add("reload requested")
			d.doReload()
		case <-d.restartCh:
			d.logs.add("tunnel restart requested")
			d.restartTunnel()
		case <-d.resyncCh:
			d.triggerSyncNow()
		case ev := <-d.childDone:
			d.mu.RLock()
			gen := d.gen
			d.mu.RUnlock()
			if ev.gen != gen {
				continue
			}
			d.onChildExit(ev)
		case <-tick.C:
			d.onTick()
		}
	}
}

func (d *Daemon) initRuntime() error {
	if err := os.MkdirAll(d.paths.Dir, 0o700); err != nil {
		return err
	}
	if err := WriteKeyFile(d.paths.KeyFile, d.cfg.Key); err != nil {
		return err
	}
	// rotate log file if > 1MB
	if fi, err := os.Stat(d.paths.LogFile); err == nil && fi.Size() > 1<<20 {
		_ = os.Rename(d.paths.LogFile, d.paths.LogFile+".1")
	}
	if f, err := os.OpenFile(d.paths.LogFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		d.logs.file = f
	}
	d.routeMgr = &RouteManager{Iface: d.cfg.Iface, StatePath: d.paths.RoutesState}
	d.logs.add(fmt.Sprintf("cqgw %s starting (config %s)", ClientVersion, d.cfgPath))
	return nil
}

func (d *Daemon) closeLog() {
	if d.logs != nil && d.logs.file != nil {
		_ = d.logs.file.Close()
	}
}

func (d *Daemon) loadConfig() error {
	c, err := LoadConfig(d.cfgPath)
	if err != nil {
		return err
	}
	fi, _ := os.Stat(d.cfgPath)
	d.mu.Lock()
	d.cfg = c
	d.paths = PathsFor(d.cfgPath, c)
	d.cfgMtime = fi.ModTime()
	d.mu.Unlock()
	return nil
}

func (d *Daemon) reloadConfigFromDisk() error {
	c, err := LoadConfig(d.cfgPath)
	if err != nil {
		return err
	}
	fi, _ := os.Stat(d.cfgPath)
	d.mu.Lock()
	d.cfg = c
	d.paths = PathsFor(d.cfgPath, c)
	d.cfgMtime = fi.ModTime()
	d.mu.Unlock()
	_ = WriteKeyFile(d.paths.KeyFile, c.Key)
	if d.routeMgr != nil {
		d.routeMgr.Iface = c.Iface
	}
	return nil
}

func (d *Daemon) findRawgre() string {
	d.mu.RLock()
	c := d.cfg
	d.mu.RUnlock()
	if c.RawgreBin != "" {
		return c.RawgreBin
	}
	if env := os.Getenv("CQGW_RAWGRE"); env != "" {
		return env
	}
	// prefer a rawgre next to our own executable
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "rawgre")
		if fi, err := os.Stat(p); err == nil && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	if p := findCmd("rawgre"); p != "" {
		return p
	}
	return "rawgre"
}

func (d *Daemon) triggerReload() {
	select {
	case d.reloadCh <- struct{}{}:
	default:
	}
}

func (d *Daemon) triggerRestart() {
	select {
	case d.restartCh <- struct{}{}:
	default:
	}
}

func (d *Daemon) triggerResync() {
	select {
	case d.resyncCh <- struct{}{}:
	default:
	}
}

func (d *Daemon) triggerSyncNow() {
	d.mu.RLock()
	gen := d.gen
	d.mu.RUnlock()
	go d.doSync(gen)
}

func (d *Daemon) onTick() {
	// config file mtime watch
	d.mu.RLock()
	mt := d.cfgMtime
	d.mu.RUnlock()
	if fi, err := os.Stat(d.cfgPath); err == nil && fi.ModTime().After(mt) {
		d.triggerReload()
	}
	d.mu.RLock()
	childMissing := d.childPID == 0
	next := d.nextStart
	d.mu.RUnlock()
	if childMissing && !next.IsZero() && time.Now().After(next) {
		d.startTunnel()
	}
}

func (d *Daemon) doReload() {
	d.stopTunnel(false)
	if err := d.reloadConfigFromDisk(); err != nil {
		d.logs.add("reload failed: " + err.Error())
		d.setErr("reload failed: " + err.Error())
		// keep running with old config
		d.startTunnel()
		return
	}
	d.ensureWeb()
	d.startTunnel()
}

func (d *Daemon) restartTunnel() {
	d.stopTunnel(false)
	d.startTunnel()
}

func (d *Daemon) shutdown() {
	d.logs.add("shutting down")
	d.stopTunnel(true)
	d.stopWeb()
	_ = CleanupRules(d.effectiveIface())
	if d.routeMgr != nil {
		d.routeMgr.Cleanup()
	}
	d.mu.Lock()
	d.state = "stopped"
	d.mu.Unlock()
}

func (d *Daemon) effectiveIface() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.cfg != nil && d.cfg.Iface != "" {
		return d.cfg.Iface
	}
	return DefaultIface
}

func (d *Daemon) setErr(msg string) {
	d.mu.Lock()
	d.lastErr = msg
	d.mu.Unlock()
}

func (d *Daemon) stopTunnel(cleanupRoutes bool) {
	d.opsMu.Lock()
	defer d.opsMu.Unlock()
	if d.cancelGen != nil {
		d.cancelGen()
		d.cancelGen = nil
	}
	if d.child != nil && d.child.Process != nil {
		_ = d.child.Process.Signal(syscall.SIGTERM)
		wait := d.childWait
		if wait != nil {
			select {
			case <-wait:
			case <-time.After(3 * time.Second):
				_ = d.child.Process.Kill()
				select {
				case <-wait:
				case <-time.After(time.Second):
				}
			}
		}
	}
	d.mu.Lock()
	d.gen++
	d.child = nil
	d.childPID = 0
	d.childWait = nil
	d.state = "disconnected"
	d.mu.Unlock()
	_ = CleanupRules(d.effectiveIface())
	if cleanupRoutes && d.routeMgr != nil {
		d.routeMgr.Cleanup()
	}
}

func (d *Daemon) startTunnel() {
	d.opsMu.Lock()
	if d.child != nil && d.child.Process != nil {
		d.opsMu.Unlock()
		return
	}
	d.mu.RLock()
	cfg := *d.cfg
	d.mu.RUnlock()
	rawgreBin := d.findRawgre()
	ctx, cancel := context.WithCancel(context.Background())
	d.cancelGen = cancel
	d.mu.Lock()
	d.gen++
	gen := d.gen
	d.state = "connecting"
	d.nextStart = time.Time{}
	d.rawgre = rawgreBin
	src := d.detectSrcIf(&cfg)
	d.srcIf = src
	d.mu.Unlock()
	d.logs.add(fmt.Sprintf("starting tunnel: %s (gen %d)", rawgreBin, gen))

	args := []string{
		"-mode", "client",
		"-iface", cfg.Iface,
		"-peer", cfg.Server,
		"-key-file", d.paths.KeyFile,
		"-device-key", d.paths.DeviceKey,
		"-keepalive", cfg.Keepalive,
	}
	if src != "" {
		args = append(args, "-srcif", src)
	}
	if cfg.DNSResolver != "" {
		args = append(args, "-dns-server", cfg.DNSResolver)
	}
	if cfg.ActivationURL != "" && cfg.ActivationToken != "" {
		args = append(args, "-activation-url", cfg.ActivationURL, "-activation-token", cfg.ActivationToken)
	}
	cmd := exec.Command(rawgreBin, args...)
	pr, pw, err := os.Pipe()
	if err != nil {
		d.setErr("pipe: " + err.Error())
		d.mu.Lock()
		d.nextStart = time.Now().Add(d.backoff)
		d.mu.Unlock()
		d.opsMu.Unlock()
		return
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		d.logs.add("start rawgre failed: " + err.Error())
		d.setErr("start rawgre failed: " + err.Error())
		d.mu.Lock()
		d.nextStart = time.Now().Add(d.backoff)
		if d.backoff < 30*time.Second {
			d.backoff *= 2
		}
		d.mu.Unlock()
		d.opsMu.Unlock()
		return
	}
	pw.Close()

	waitDone := make(chan struct{})
	d.mu.Lock()
	d.child = cmd
	d.childPID = cmd.Process.Pid
	d.childWait = waitDone
	d.restarts++
	d.mu.Unlock()

	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 256*1024)
		for sc.Scan() {
			d.logs.add("[rawgre] " + sc.Text())
		}
		pr.Close()
	}()
	go func() {
		werr := cmd.Wait()
		close(waitDone)
		select {
		case d.childDone <- childExit{gen: gen, err: werr}:
		default:
		}
	}()
	d.opsMu.Unlock()

	go func() {
		iface := cfg.Iface
		if !waitIface(iface, 12*time.Second, ctx) {
			d.logs.add("tunnel interface " + iface + " did not appear")
			return
		}
		if !d.genMatches(gen) {
			return
		}
		if err := d.configureInterface(&cfg, iface); err != nil {
			d.logs.add("configure interface: " + err.Error())
			d.setErr("configure interface: " + err.Error())
			return
		}
		if !d.genMatches(gen) {
			return
		}
		d.mu.Lock()
		d.state = "connected"
		d.mu.Unlock()
		d.logs.add("tunnel interface " + iface + " ready (" + cfg.TunnelIP + ")")
		d.doSync(gen)
		go d.syncLoop(ctx, gen, &cfg)
	}()
}

func (d *Daemon) genMatches(gen int) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.gen == gen
}

func waitIface(iface string, timeout time.Duration, ctx context.Context) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := net.InterfaceByName(iface); err == nil {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return false
}

func (d *Daemon) configureInterface(cfg *Config, iface string) error {
	ip := findCmd("ip")
	if ip == "" {
		return errors.New("ip command not found")
	}
	if cfg.MTU <= 0 {
		cfg.MTU = DefaultMTU
	}
	if err := run(ip, "link", "set", iface, "mtu", fmt.Sprint(cfg.MTU), "up"); err != nil {
		return err
	}
	return run(ip, "addr", "replace", cfg.TunnelIP, "dev", iface)
}

func (d *Daemon) onChildExit(ev childExit) {
	d.opsMu.Lock()
	d.mu.Lock()
	d.child = nil
	d.childPID = 0
	d.state = "disconnected"
	if d.cancelGen != nil {
		d.cancelGen()
		d.cancelGen = nil
	}
	backoff := d.backoff
	d.nextStart = time.Now().Add(backoff)
	if d.backoff < 30*time.Second {
		d.backoff *= 2
	}
	d.mu.Unlock()
	d.opsMu.Unlock()
	msg := "tunnel process exited"
	if ev.err != nil {
		msg += ": " + ev.err.Error()
	}
	d.logs.add(msg)
	d.setErr(msg)
	_ = CleanupRules(d.effectiveIface())
	d.mu.Lock()
	d.probes = nil
	d.mu.Unlock()
}

func devFromRouteOut(out string) string {
	fields := strings.Fields(out)
	for i := 0; i < len(fields)-1; i++ {
		if fields[i] == "dev" {
			return fields[i+1]
		}
	}
	return ""
}

func (d *Daemon) detectSrcIf(cfg *Config) string {
	if cfg.SrcIf != "" {
		return cfg.SrcIf
	}
	ip := findCmd("ip")
	if ip != "" {
		if out, err := exec.Command(ip, "-4", "route", "show", "default").Output(); err == nil {
			if dev := devFromRouteOut(string(out)); dev != "" {
				return dev
			}
		}
		// no default route (isolated test network / policy routing): ask the
		// kernel which interface reaches the server
		if cfg.Server != "" {
			if out, err := exec.Command(ip, "-4", "route", "get", cfg.Server).Output(); err == nil {
				if dev := devFromRouteOut(string(out)); dev != "" {
					return dev
				}
			}
		}
	}
	// last resort: first non-loopback, non-tunnel interface with an IPv4 address
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagLoopback != 0 || ifc.Name == cfg.Iface {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
				return ifc.Name
			}
		}
	}
	return ""
}

func ifaceHasIP(ifaceName, ip string) bool {
	ifc, err := net.InterfaceByName(ifaceName)
	if err != nil {
		return false
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && ipn.IP.String() == ip {
			return true
		}
	}
	return false
}

func (d *Daemon) detectLAN(cfg *Config) (string, string) {
	if cfg.LANIf != "" {
		ip := cfg.LANIP
		if ip == "" {
			if ifc, err := net.InterfaceByName(cfg.LANIf); err == nil {
				if addrs, err := ifc.Addrs(); err == nil {
					for _, a := range addrs {
						if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
							ip = ipn.IP.String()
							break
						}
					}
				}
			}
		}
		return cfg.LANIf, ip
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return cfg.LANIf, cfg.LANIP
	}
	for _, ifc := range ifaces {
		if ifc.Name == cfg.Iface || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipn.IP.To4()
			if ip4 == nil {
				continue
			}
			if cfg.LANIP != "" && ip4.String() != cfg.LANIP {
				continue
			}
			for _, cidr := range cfg.LANCIDRs {
				if _, nw, err := net.ParseCIDR(cidr); err == nil && nw.Contains(ip4) {
					return ifc.Name, ip4.String()
				}
			}
		}
	}
	return cfg.LANIf, cfg.LANIP
}

// applyRules recomputes allow_lan rules from the current config and routes.
func (d *Daemon) applyRules(routes []string) {
	d.opsMu.Lock()
	defer d.opsMu.Unlock()
	d.mu.RLock()
	cfg := *d.cfg
	d.mu.RUnlock()
	lanIf, lanIP := d.detectLAN(&cfg)
	d.mu.Lock()
	d.lanIf, d.lanIP = lanIf, lanIP
	d.mu.Unlock()
	p := RuleParams{
		Iface:      cfg.Iface,
		TunnelCIDR: cfg.TunnelCIDR(),
		LANIf:      lanIf,
		AllowLAN:   cfg.AllowLAN,
		Routes:     routes,
	}
	backend, err := ApplyRules(p)
	d.mu.Lock()
	d.backend = backend
	if err != nil {
		d.lastErr = "firewall rules: " + err.Error()
	}
	d.mu.Unlock()
	if err != nil {
		d.logs.add("firewall rules: " + err.Error())
	} else {
		d.logs.add(fmt.Sprintf("firewall rules applied (%s, allow_lan=%v, lan_if=%s)", backend, cfg.AllowLAN, lanIf))
	}
}

// doSync fetches routes (when routes_url is set) or uses static routes, then
// applies them and refreshes allow_lan NAT sources.
func (d *Daemon) doSync(gen int) {
	d.mu.RLock()
	cfg := *d.cfg
	d.mu.RUnlock()
	if cfg.RoutesURL == "" {
		routes, skipped := filterRoutesForLocal(append([]string{}, cfg.Routes...), d.effectiveIface())
		if len(skipped) > 0 {
			d.logs.add("ignored routes overlapping local LAN: " + strings.Join(skipped, ", "))
		}
		d.opsMu.Lock()
		err := d.routeMgr.Apply(routes)
		d.opsMu.Unlock()
		if err != nil {
			d.logs.add("apply routes: " + err.Error())
			d.setErr("apply routes: " + err.Error())
		}
		d.mu.Lock()
		d.routes = RoutesState{Routes: routes, Source: "static", Error: errString(err)}
		d.mu.Unlock()
		d.applyRules(routes)
		return
	}
	rev, routes, err := FetchRoutes(cfg.RoutesURL, 10*time.Second)
	now := time.Now().Format("2006-01-02 15:04:05")
	if err != nil {
		d.mu.Lock()
		d.routes.Error = err.Error()
		d.mu.Unlock()
		d.routeMgr.SetMeta(rev, "sync", now, err.Error())
		d.logs.add("route sync failed: " + err.Error())
		// fall back to last applied routes
		d.opsMu.Lock()
		cur := d.routeMgr.Current()
		d.opsMu.Unlock()
		if len(cur) == 0 {
			cur = cfg.Routes
		}
		d.mu.Lock()
		d.routes.Routes = cur
		d.routes.Source = "fallback"
		d.mu.Unlock()
		return
	}
	routes, skipped := filterRoutesForLocal(routes, d.effectiveIface())
	if len(skipped) > 0 {
		d.logs.add("ignored synced routes overlapping local LAN: " + strings.Join(skipped, ", "))
	}
	d.opsMu.Lock()
	applyErr := d.routeMgr.Apply(routes)
	d.opsMu.Unlock()
	d.routeMgr.SetMeta(rev, "sync", now, errString(applyErr))
	if applyErr != nil {
		d.logs.add("apply synced routes: " + applyErr.Error())
	}
	d.mu.Lock()
	d.routes = RoutesState{Rev: rev, Routes: routes, Source: "sync", SyncedAt: now, Error: errString(applyErr)}
	d.mu.Unlock()
	d.applyRules(routes)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (d *Daemon) syncLoop(ctx context.Context, gen int, cfg *Config) {
	if cfg.RoutesURL == "" {
		return
	}
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !d.genMatches(gen) {
				return
			}
			d.doSync(gen)
		}
	}
}

// ---------- probes ----------

var pingTimeRe = regexp.MustCompile(`time[=<]\s*([0-9.]+)\s*ms`)

func pingOnce(target string) ProbeResult {
	res := ProbeResult{Target: target, CheckedAt: time.Now().Format("15:04:05")}
	pingBin := findCmd("ping")
	if pingBin == "" {
		res.Error = "ping not found"
		return res
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, pingBin, "-c", "1", "-W", "2", target).CombinedOutput()
	if err != nil {
		res.Error = "unreachable"
		if m := pingTimeRe.FindSubmatch(out); m != nil {
			fmt.Sscanf(string(m[1]), "%f", &res.RTTms)
			res.OK = true
			res.Error = ""
		}
		return res
	}
	res.OK = true
	if m := pingTimeRe.FindSubmatch(out); m != nil {
		fmt.Sscanf(string(m[1]), "%f", &res.RTTms)
	}
	return res
}

func (d *Daemon) probeTargets() []string {
	d.mu.RLock()
	cfg := *d.cfg
	d.mu.RUnlock()
	if len(cfg.ProbeTargets) > 0 {
		return cfg.ProbeTargets
	}
	if cfg.HubTun != "" {
		return []string{cfg.HubTun}
	}
	return []string{"100.100.100.1"}
}

func (d *Daemon) probeLoop() {
	time.Sleep(3 * time.Second)
	runOnce := func() {
		d.mu.RLock()
		st := d.state
		d.mu.RUnlock()
		if st != "connected" {
			return
		}
		targets := d.probeTargets()
		results := make([]ProbeResult, 0, len(targets))
		for _, t := range targets {
			results = append(results, pingOnce(t))
		}
		d.mu.Lock()
		d.probes = results
		d.mu.Unlock()
	}
	runOnce()
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for range t.C {
		runOnce()
	}
}

// ---------- status snapshot / file ----------

func (d *Daemon) StatusSnapshot() Status {
	d.mu.RLock()
	cfg := *d.cfg
	st := Status{
		Time:            time.Now().Format("2006-01-02 15:04:05"),
		ClientVersion:   ClientVersion,
		ConfigPath:      d.cfgPath,
		Name:            cfg.Name,
		Server:          cfg.Server,
		TunnelIP:        cfg.TunnelIP,
		HubTun:          cfg.HubTun,
		Iface:           cfg.Iface,
		SrcIf:           d.srcIf,
		LANIf:           d.lanIf,
		LANIP:           d.lanIP,
		AllowLAN:        cfg.AllowLAN,
		State:           d.state,
		RawgrePID:       d.childPID,
		RawgreRestarts:  d.restarts,
		KeyFingerprint:  KeyFingerprint(cfg.Key),
		FirewallBackend: d.backend,
		Routes:          append([]string{}, d.routes.Routes...),
		RoutesRev:       d.routes.Rev,
		RoutesSource:    d.routes.Source,
		RoutesSyncedAt:  d.routes.SyncedAt,
		RoutesError:     d.routes.Error,
		Probes:          append([]ProbeResult{}, d.probes...),
		UptimeSeconds:   int64(time.Since(d.started).Seconds()),
		LastError:       d.lastErr,
	}
	marker := d.paths.Marker
	if st.SrcIf == "" {
		st.SrcIf = d.detectSrcIf(&cfg)
	}
	d.mu.RUnlock()
	switch {
	case cfg.ActivationURL == "" && cfg.ActivationToken == "":
		st.Activation = "legacy"
	case fileExists(marker):
		st.Activation = "activated"
	default:
		st.Activation = "pending"
	}
	if st.Routes == nil {
		st.Routes = []string{}
	}
	if st.Probes == nil {
		st.Probes = []ProbeResult{}
	}
	return st
}

// Diagnostics is the redacted troubleshooting bundle.
type Diagnostics struct {
	Status      Status         `json:"status"`
	Config      map[string]any `json:"config"`
	Logs        []string       `json:"logs"`
	RoutesState RoutesState    `json:"routes_state"`
	GeneratedAt string         `json:"generated_at"`
}

func (d *Daemon) Diagnostics() Diagnostics {
	d.mu.RLock()
	cfg := *d.cfg
	rs := d.routes
	d.mu.RUnlock()
	cfg.Key = MaskKey(cfg.Key)
	cfg.ActivationToken = maskIfSet(cfg.ActivationToken)
	cfg.Web.Password = maskIfSet(cfg.Web.Password)
	b, _ := json.Marshal(cfg)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return Diagnostics{
		Status:      d.StatusSnapshot(),
		Config:      m,
		Logs:        d.logs.tail(300),
		RoutesState: rs,
		GeneratedAt: time.Now().Format(time.RFC3339),
	}
}

func maskIfSet(s string) string {
	if s == "" {
		return ""
	}
	return "***"
}

func (d *Daemon) statusWriter() {
	for {
		s := d.StatusSnapshot()
		b, err := json.MarshalIndent(s, "", "  ")
		if err == nil {
			tmp := d.paths.StatusFile + ".tmp"
			if os.WriteFile(tmp, append(b, '\n'), 0o644) == nil {
				_ = os.Rename(tmp, d.paths.StatusFile)
			}
		}
		time.Sleep(2 * time.Second)
	}
}

// ---------- config mutation (used by web + CLI) ----------

// ValidateNewConfig checks candidate config without touching runtime state.
func ValidateNewConfig(c *Config) error { return c.Validate() }

// stopWeb shuts the status page server down and removes its unix socket (if any).
func (d *Daemon) stopWeb() {
	d.webMu.Lock()
	defer d.webMu.Unlock()
	if d.webSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = d.webSrv.Shutdown(ctx)
		cancel()
		d.webSrv = nil
	}
	if d.webSock != "" {
		_ = os.Remove(d.webSock)
		d.webSock = ""
	}
}

// filterRoutesForLocal drops routes that cover an IP assigned to a non-tunnel
// interface: such a route would hijack the gateway's own LAN and cut it off.
func filterRoutesForLocal(routes []string, tunnelIface string) (kept, skipped []string) {
	var locals []net.IP
	if ifs, err := net.Interfaces(); err == nil {
		for _, ifc := range ifs {
			if ifc.Name == tunnelIface || ifc.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, _ := ifc.Addrs()
			for _, a := range addrs {
				ipn, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				if ip4 := ipn.IP.To4(); ip4 != nil {
					locals = append(locals, ip4)
				}
			}
		}
	}
	for _, r := range routes {
		if r == "" {
			continue
		}
		_, nw, err := net.ParseCIDR(r)
		if err != nil {
			kept = append(kept, r)
			continue
		}
		conflict := false
		for _, ip := range locals {
			if nw.Contains(ip) {
				conflict = true
				break
			}
		}
		if conflict {
			skipped = append(skipped, r)
		} else {
			kept = append(kept, r)
		}
	}
	return kept, skipped
}
