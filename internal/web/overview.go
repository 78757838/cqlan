package web

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cqiot/cqlan/internal/apply"
	"github.com/cqiot/cqlan/internal/config"
	"github.com/cqiot/cqlan/internal/sub"
)

// overview.go implements the live status panel in the admin backend:
//   GET  /admin/api/overview  -> server runtime metrics, client online/latency/info
//   POST /admin/api/restart   -> restart the cqlan service (CSRF + session guarded)
//
// Online state and RTT are measured by actively probing each site's tunnel IP
// with ICMP from the server (GRE is connectionless: there is no session table
// to read). Results are cached briefly so repeated page polls do not flood the
// tunnel with probes. On hosts without `ping` the probe degrades gracefully.

const overviewCacheTTL = 8 * time.Second

// restartService is a variable so tests can replace the real service restart.
var restartService = apply.RestartServiceFor

// ---------- view model ----------

type overviewServerInfo struct {
	Version      string            `json:"version"`
	Uptime       string            `json:"uptime"`
	Rev          int64             `json:"rev"`
	ConfigPath   string            `json:"config_path"`
	ConfigMtime  string            `json:"config_mtime"`
	Listen       string            `json:"listen"`
	PortalURL    string            `json:"portal_url"`
	PublicHost   string            `json:"public_host"`
	Hostname     string            `json:"hostname"`
	GoVersion    string            `json:"go_version"`
	Goroutines   int               `json:"goroutines"`
	Users        int               `json:"users"`
	Sites        int               `json:"sites"`
	LoadAvg      string            `json:"load_avg"`
	Memory       string            `json:"memory"`
	Disk         string            `json:"disk"`
	Services     map[string]string `json:"services"`
	Iface        string            `json:"iface"`
	IfaceRX      string            `json:"iface_rx"`
	IfaceTX      string            `json:"iface_tx"`
	IfaceRXBytes uint64            `json:"iface_rx_bytes"`
	IfaceTXBytes uint64            `json:"iface_tx_bytes"`
	CheckedAt    string            `json:"checked_at"`
}

type overviewSiteInfo struct {
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	KindLabel  string   `json:"kind_label"`
	TunnelIP   string   `json:"tunnel_ip"`
	LANCIDRs   []string `json:"lan_cidrs"`
	Routes     []string `json:"routes"`
	Bound      bool     `json:"bound"`
	BoundAt    string   `json:"bound_at"`
	HasToken   bool     `json:"has_token"`
	KeyMissing bool     `json:"key_missing"`
	Hits       int64    `json:"hits"`
	LastSeen   string   `json:"last_seen"`
	LastIP     string   `json:"last_ip"`
	LastUA     string   `json:"last_ua"`
	Online     bool     `json:"online"`
	RTTMs      float64  `json:"rtt_ms"`
	LossPct    float64  `json:"loss_pct"`
	ProbeErr   string   `json:"probe_err,omitempty"`
}

type overviewUserInfo struct {
	Name      string `json:"name"`
	Remark    string `json:"remark"`
	Active    bool   `json:"active"`
	Status    string `json:"status"`
	Expires   string `json:"expires"`
	Quota     string `json:"quota"`
	Used      string `json:"used"`
	Hits      int64  `json:"hits"`
	LastSeen  string `json:"last_seen"`
	LastIP    string `json:"last_ip"`
	LastUA    string `json:"last_ua"`
	ClaimUsed bool   `json:"claim_used"`
}

type overviewData struct {
	Server    overviewServerInfo `json:"server"`
	Sites     []overviewSiteInfo `json:"sites"`
	Users     []overviewUserInfo `json:"users"`
	ProbeNote string             `json:"probe_note"`
	CSRF      string             `json:"csrf"`
}

type probeResult struct {
	online bool
	rtt    float64
	loss   float64
	err    string
}

// overviewCache guards the probe results (keyed by "name|ip").
type overviewCache struct {
	mu   sync.Mutex
	at   time.Time
	data map[string]probeResult
}

var overviewProbes overviewCache

var pingTimeRe = regexp.MustCompile(`time[=<]([0-9.]+)\s*ms`)
var pingLossRe = regexp.MustCompile(`([0-9.]+)%\s*packet loss`)

// parsePingOutput extracts RTT / loss from iputils/busybox ping output.
func parsePingOutput(out string, runErr error) probeResult {
	r := probeResult{loss: 100}
	if m := pingLossRe.FindStringSubmatch(out); m != nil {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			r.loss = v
		}
	}
	if m := pingTimeRe.FindStringSubmatch(out); m != nil {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil {
			r.rtt = v
		}
	}
	r.online = runErr == nil && r.rtt > 0
	if !r.online && strings.TrimSpace(out) == "" {
		r.err = "探测超时"
	}
	return r
}

// probeSite runs a single short ICMP probe against a tunnel IP.
func probeSite(ctx context.Context, ip string) probeResult {
	path, err := exec.LookPath("ping")
	if err != nil {
		return probeResult{loss: 100, err: "本机无 ping 命令，无法测延迟"}
	}
	c, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(c, path, "-n", "-c", "1", "-W", "1", ip).CombinedOutput()
	if c.Err() == context.DeadlineExceeded {
		return probeResult{loss: 100, err: "探测超时"}
	}
	return parsePingOutput(string(out), err)
}

func (s *Server) cachedProbes(c *config.Config) map[string]probeResult {
	overviewProbes.mu.Lock()
	defer overviewProbes.mu.Unlock()
	if overviewProbes.data != nil && time.Since(overviewProbes.at) < overviewCacheTTL {
		return overviewProbes.data
	}
	type target struct{ key, ip string }
	var targets []target
	for _, site := range c.Sites {
		if site.TunnelIP != "" {
			targets = append(targets, target{site.Name + "|" + site.TunnelIP, site.TunnelIP})
		}
	}
	res := make(map[string]probeResult, len(targets))
	if len(targets) > 0 {
		ctx := context.Background()
		var wg sync.WaitGroup
		var mu sync.Mutex
		for _, t := range targets {
			wg.Add(1)
			go func(t target) {
				defer wg.Done()
				r := probeSite(ctx, t.ip)
				mu.Lock()
				res[t.key] = r
				mu.Unlock()
			}(t)
		}
		wg.Wait()
	}
	overviewProbes.data = res
	overviewProbes.at = time.Now()
	return res
}

// ---------- host metrics ----------

func readProcFile(name string) string {
	b, err := os.ReadFile(filepath.Join("/proc", name))
	if err != nil {
		return ""
	}
	return string(b)
}

func hostLoadAvg() string {
	txt := readProcFile("loadavg")
	f := strings.Fields(txt)
	if len(f) < 3 {
		return ""
	}
	return strings.Join(f[:3], " / ")
}

func hostMemory() string {
	txt := readProcFile("meminfo")
	var total, avail uint64
	for _, line := range strings.Split(txt, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		v, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			continue
		}
		switch f[0] {
		case "MemTotal:":
			total = v
		case "MemAvailable:":
			avail = v
		}
	}
	if total == 0 {
		return ""
	}
	used := total - avail
	return fmt.Sprintf("%s / %s（已用 %.0f%%）", humanKB(used), humanKB(total), float64(used)*100/float64(total))
}

func humanKB(kb uint64) string {
	if kb < 1024 {
		return fmt.Sprintf("%d KB", kb)
	}
	mb := float64(kb) / 1024
	if mb < 1024 {
		return fmt.Sprintf("%.0f MB", mb)
	}
	return fmt.Sprintf("%.1f GB", mb/1024)
}

func hostDisk(path string) string {
	if path == "" {
		path = "."
	}
	total, free, err := statfsUsage(path)
	if err != nil || total == 0 {
		return ""
	}
	used := total - free
	return fmt.Sprintf("%s / %s（已用 %.0f%%）", humanBytes(used), humanBytes(total), float64(used)*100/float64(total))
}

func humanBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	d, exp := float64(b), 0
	for d >= unit && exp < 4 {
		d /= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", d, "KMGTP"[exp-1])
}

func serviceStates() map[string]string {
	out := map[string]string{}
	path, err := exec.LookPath("systemctl")
	if err != nil {
		for _, u := range []string{"cqlan", "rawgre", "sing-box"} {
			out[u] = "未知"
		}
		return out
	}
	for _, u := range []string{"cqlan", "rawgre", "sing-box"} {
		b, err := exec.Command(path, "is-active", u).CombinedOutput()
		v := strings.TrimSpace(string(b))
		if err != nil || v == "" {
			v = "未运行"
		}
		out[u] = v
	}
	return out
}

// ifaceStats reads rx/tx bytes and packets for an interface from /proc/net/dev.
func ifaceStats(iface string) (rx, tx uint64, rxPkt, txPkt uint64) {
	if iface == "" {
		return
	}
	for _, line := range strings.Split(readProcFile("net/dev"), "\n") {
		i := strings.IndexByte(line, ':')
		if i < 0 || strings.TrimSpace(line[:i]) != iface {
			continue
		}
		f := strings.Fields(line[i+1:])
		if len(f) < 16 {
			return
		}
		vals := make([]uint64, 16)
		for j := range vals {
			vals[j], _ = strconv.ParseUint(f[j], 10, 64)
		}
		return vals[0], vals[8], vals[1], vals[9]
	}
	return
}

// ---------- builder ----------

func (s *Server) buildOverview(c *config.Config, r *http.Request) overviewData {
	base := strings.TrimRight(c.PortalURL, "/")
	if base == "" {
		base = "http://" + c.Portal.Listen
	}
	hostname, _ := os.Hostname()
	cfgMtime := ""
	if fi, err := os.Stat(s.cfgPath); err == nil {
		cfgMtime = fi.ModTime().Format("2006-01-02 15:04:05")
	}
	iface := c.Rawgre.Iface
	if iface == "" {
		iface = "rawgre0"
	}
	rx, tx, rxPkt, txPkt := ifaceStats(iface)
	svc := serviceStates()

	d := overviewData{
		Server: overviewServerInfo{
			Version:      Version,
			Uptime:       time.Since(s.started).Round(time.Second).String(),
			Rev:          s.st.Rev(),
			ConfigPath:   s.cfgPath,
			ConfigMtime:  cfgMtime,
			Listen:       c.Portal.Listen,
			PortalURL:    base,
			PublicHost:   c.PublicHost,
			Hostname:     hostname,
			GoVersion:    runtime.Version(),
			Goroutines:   runtime.NumGoroutine(),
			Users:        len(c.Users),
			Sites:        len(c.Sites),
			LoadAvg:      hostLoadAvg(),
			Memory:       hostMemory(),
			Disk:         hostDisk(filepath.Dir(s.cfgPath)),
			Services:     svc,
			Iface:        iface,
			IfaceRX:      fmt.Sprintf("%s / %d 包", humanBytes(rx), rxPkt),
			IfaceTX:      fmt.Sprintf("%s / %d 包", humanBytes(tx), txPkt),
			IfaceRXBytes: rx,
			IfaceTXBytes: tx,
			CheckedAt:    time.Now().Format("15:04:05"),
		},
		CSRF: csrfFor(c, r),
	}

	probes := s.cachedProbes(c)
	for _, site := range c.Sites {
		si := overviewSiteInfo{
			Name:     site.Name,
			Kind:     site.Kind,
			TunnelIP: site.TunnelIP,
			LANCIDRs: site.LANCIDRs,
			Routes:   c.EffectiveSiteRoutes(site),
			HasToken: s.st.SiteToken(site.Name) != "",
			Hits:     s.st.Stat(site.Name).Hits,
			LastSeen: s.st.Stat(site.Name).LastSeen,
			LastIP:   s.st.Stat(site.Name).LastIP,
			LastUA:   s.st.Stat(site.Name).LastUA,
			LossPct:  100,
		}
		si.KindLabel = "网关客户端"
		if site.Kind == "windows" {
			si.KindLabel = "网关客户端 · Windows"
		}
		if dev := s.st.Device(site.Name); dev.PubKey != "" {
			si.Bound = true
			si.BoundAt = dev.BoundAt
		}
		if _, err := os.Stat(site.KeyFile); err != nil {
			si.KeyMissing = true
		}
		if p, ok := probes[site.Name+"|"+site.TunnelIP]; ok {
			si.Online, si.RTTMs, si.LossPct, si.ProbeErr = p.online, p.rtt, p.loss, p.err
		} else {
			si.ProbeErr = "未探测"
		}
		d.Sites = append(d.Sites, si)
	}

	for _, u := range c.Users {
		ui := overviewUserInfo{
			Name: u.Name, Remark: u.Remark, Active: true, Status: "正常",
			Expires: sub.ExpiresText(u),
		}
		if ok, why := config.UserActive(u, time.Now()); !ok {
			ui.Active = false
			ui.Status = map[string]string{"disabled": "已停用", "expired": "已过期"}[why]
			if ui.Status == "" {
				ui.Status = "不可用"
			}
		}
		st := s.st.Stat(u.Name)
		ui.Hits, ui.LastSeen, ui.LastIP, ui.LastUA = st.Hits, st.LastSeen, st.LastIP, st.LastUA
		ui.Used = sub.FormatBytes(st.UploadBytes)
		if u.QuotaBytes > 0 {
			ui.Quota = sub.FormatBytes(u.QuotaBytes)
		} else {
			ui.Quota = "不限"
		}
		if cl := s.st.UserClaimInfo(u.Name); cl.UsedAt != "" {
			ui.ClaimUsed = true
		}
		d.Users = append(d.Users, ui)
	}
	if _, err := exec.LookPath("ping"); err != nil {
		d.ProbeNote = "本机缺少 ping 命令，在线状态与延迟不可用"
	} else {
		d.ProbeNote = "在线状态与延迟由服务端对各客户端隧道地址发起 ICMP 探测，结果缓存 8 秒"
	}
	return d
}

// ---------- handlers ----------

func (s *Server) handleAdminOverview(w http.ResponseWriter, r *http.Request, c *config.Config) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.buildOverview(c, r))
}

func (s *Server) handleAdminRestart(w http.ResponseWriter, r *http.Request, c *config.Config) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	_ = r.ParseForm()
	tok := r.Header.Get("X-CSRF-Token")
	if tok == "" {
		tok = r.PostFormValue("csrf")
	}
	if !checkCSRF(c, r, tok) {
		http.Error(w, "invalid csrf token", http.StatusForbidden)
		return
	}
	// Reply first: restarting the service kills this very HTTP server.
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "重启指令已提交，服务将在数秒内恢复",
	})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func(cfg *config.Config) {
		time.Sleep(800 * time.Millisecond)
		if err := restartService(cfg, "cqlan"); err != nil {
			log.Printf("admin restart cqlan: %v", err)
			return
		}
		log.Printf("admin restart cqlan: requested by %s", "admin session")
	}(c)
}
