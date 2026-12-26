package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cqiot/cqlan/internal/invite"
)

//go:embed web.html
var webHTML []byte

// PublicConfig is what the status page / API exposes (no secrets).
type PublicConfig struct {
	Name           string   `json:"name"`
	Server         string   `json:"server"`
	TunnelIP       string   `json:"tunnel_ip"`
	HubTun         string   `json:"hub_tun"`
	Routes         []string `json:"routes"`
	RoutesURL      string   `json:"routes_url"`
	ActivationURL  string   `json:"activation_url"`
	ActivationSet  bool     `json:"activation_set"`
	AllowLAN       bool     `json:"allow_lan"`
	LANCIDRs       []string `json:"lan_cidrs"`
	DNSResolver    string   `json:"dns_resolver"`
	MTU            int      `json:"mtu"`
	Keepalive      string   `json:"keepalive"`
	Iface          string   `json:"iface"`
	SrcIf          string   `json:"srcif"`
	LANIf          string   `json:"lan_if"`
	LANIP          string   `json:"lan_ip"`
	ProbeTargets   []string `json:"probe_targets"`
	WebListen      string   `json:"web_listen"`
	KeyMasked      string   `json:"key_masked"`
	KeyFingerprint string   `json:"key_fingerprint"`
	WebPasswordSet bool     `json:"web_password_set"`
	ConfigPath     string   `json:"config_path"`
	ConfigDir      string   `json:"config_dir"`
}

func (d *Daemon) PublicConfig() PublicConfig {
	d.mu.RLock()
	defer d.mu.RUnlock()
	c := d.cfg
	pc := PublicConfig{
		Name: c.Name, Server: c.Server, TunnelIP: c.TunnelIP, HubTun: c.HubTun,
		Routes: nonNil(c.Routes), RoutesURL: c.RoutesURL, ActivationURL: c.ActivationURL,
		ActivationSet: c.ActivationToken != "",
		AllowLAN:      c.AllowLAN, LANCIDRs: nonNil(c.LANCIDRs), DNSResolver: c.DNSResolver,
		MTU: c.MTU, Keepalive: c.Keepalive, Iface: c.Iface, SrcIf: c.SrcIf,
		LANIf: c.LANIf, LANIP: c.LANIP, ProbeTargets: nonNil(c.ProbeTargets),
		WebListen: c.Web.Listen, KeyMasked: MaskKey(c.Key), KeyFingerprint: KeyFingerprint(c.Key),
		WebPasswordSet: c.Web.Password != "",
		ConfigPath:     d.cfgPath, ConfigDir: d.paths.Dir,
	}
	return pc
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return append([]string{}, s...)
}

// configForm is the PATCH-like payload accepted by POST /api/config.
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
	Iface            *string   `json:"iface"`
	SrcIf            *string   `json:"srcif"`
	LANIf            *string   `json:"lan_if"`
	LANIP            *string   `json:"lan_ip"`
	ProbeTargets     *[]string `json:"probe_targets"`
	WebListen        *string   `json:"web_listen"`
	WebPassword      *string   `json:"web_password"`
	WebPasswordClear bool      `json:"web_password_clear"`
}

// UpdateConfig validates and persists a config form change. It returns the
// list of changed field names.
func (d *Daemon) UpdateConfig(f configForm) ([]string, error) {
	d.mu.RLock()
	old := *d.cfg
	oldKey, oldTok, oldPass := d.cfg.Key, d.cfg.ActivationToken, d.cfg.Web.Password
	d.mu.RUnlock()
	c := old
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
		changed = appendChanged(changed, "routes", old.Routes, c.Routes)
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
		changed = appendChanged(changed, "lan_cidrs", old.LANCIDRs, c.LANCIDRs)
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
	if f.Iface != nil {
		setS("iface", &c.Iface, f.Iface, false)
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
		changed = appendChanged(changed, "probe_targets", old.ProbeTargets, c.ProbeTargets)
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
	c.ApplyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if len(changed) == 0 {
		return nil, nil
	}
	if err := SaveConfig(d.cfgPath, &c); err != nil {
		return nil, err
	}
	if err := WriteKeyFile(d.paths.KeyFile, c.Key); err != nil {
		return nil, err
	}
	if c.ActivationToken != oldTok && c.ActivationToken != "" {
		// New activation token: allow re-activation with the same device key.
		_ = os.Remove(d.paths.Marker)
	}
	_ = oldKey
	_ = oldPass
	webOnly := true
	for _, fld := range changed {
		if !strings.HasPrefix(fld, "web_") {
			webOnly = false
			break
		}
	}
	if webOnly {
		d.mu.Lock()
		d.cfg = &c
		d.mu.Unlock()
		d.ensureWeb()
	} else {
		d.triggerReload()
	}
	return changed, nil
}

func appendChanged(changed []string, name string, old, cur []string) []string {
	if strings.Join(old, ",") == strings.Join(cur, ",") {
		return changed
	}
	return append(changed, name)
}

// ensureWeb starts/restarts the status page HTTP server when the listen
// address changes.
func (d *Daemon) ensureWeb() {
	d.mu.RLock()
	listen := d.cfg.Web.Listen
	d.mu.RUnlock()
	if listen == "" {
		listen = DefaultWebListen
	}
	d.webMu.Lock()
	defer d.webMu.Unlock()
	if d.webSrv != nil && d.webListen == listen {
		return
	}
	if d.webSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = d.webSrv.Shutdown(ctx)
		cancel()
		d.webSrv = nil
		if d.webSock != "" {
			_ = os.Remove(d.webSock)
			d.webSock = ""
		}
	}
	var (
		ln      net.Listener
		err     error
		sock    string
		display string
	)
	if strings.HasPrefix(listen, "unix:") {
		sock = strings.TrimPrefix(listen, "unix:")
		if err = os.MkdirAll(filepath.Dir(sock), 0o755); err == nil {
			_ = os.Remove(sock)
			ln, err = net.Listen("unix", sock)
			if err == nil {
				_ = os.Chmod(sock, 0o666)
			}
		}
		display = "unix:" + sock
	} else {
		ln, err = net.Listen("tcp", listen)
		display = "http://" + listen
	}
	if err != nil {
		d.logs.add("status page listen " + listen + " failed: " + err.Error())
		return
	}
	d.webSrv = &http.Server{Handler: d.webHandler(), ReadHeaderTimeout: 10 * time.Second}
	d.webListen = listen
	d.webSock = sock
	d.logs.add("status page listening on " + display)
	srv := d.webSrv
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			d.logs.add("status page stopped: " + err.Error())
		}
	}()
}

func (d *Daemon) webHandler() http.Handler {
	d.mu.RLock()
	prefix := d.cfg.Web.Prefix
	d.mu.RUnlock()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/index.html" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(webHTML)
	})
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, d.StatusSnapshot())
	})
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, d.PublicConfig())
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !checkCSRF(w, r) {
			return
		}
		var f configForm
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		if err := dec.Decode(&f); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json: " + err.Error()})
			return
		}
		changed, err := d.UpdateConfig(f)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": changed, "message": "已保存并应用"})
	})
	mux.HandleFunc("/api/resync", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !checkCSRF(w, r) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			}
			return
		}
		d.triggerSyncNow()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "已触发路由同步"})
	})
	mux.HandleFunc("/api/restart", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !checkCSRF(w, r) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			}
			return
		}
		d.triggerRestart()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "已触发隧道重启"})
	})
	mux.HandleFunc("/api/logs", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"lines": d.logs.tail(200)})
	})
	mux.HandleFunc("/api/diagnostics", func(w http.ResponseWriter, r *http.Request) {
		diag := d.Diagnostics()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=cqlan-gateway-diagnostics.json")
		_ = json.NewEncoder(w).Encode(diag)
	})
	mux.HandleFunc("/api/import", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !checkCSRF(w, r) {
			return
		}
		var req struct {
			Link   string          `json:"link"`
			Invite json.RawMessage `json:"invite"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json: " + err.Error()})
			return
		}
		var (
			inv invite.Invite
			err error
		)
		switch {
		case strings.TrimSpace(req.Link) != "":
			inv, err = invite.ParseLink(req.Link)
		case len(req.Invite) > 0:
			inv, err = invite.ParseJSON(req.Invite)
		default:
			err = errors.New("缺少邀请内容（粘贴 cqlan:// 链接或 .cqlan 内容）")
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "邀请无法识别：" + err.Error()})
			return
		}
		c, _, err := ImportInvite(d.cfgPath, inv)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		msg := "已导入邀请：" + c.Name
		if c.ActivationToken != "" {
			msg += "（首次连接自动激活绑定）"
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg, "name": c.Name})
		d.triggerReload()
	})
	var h http.Handler = d.authWrap(mux)
	if prefix != "" {
		h = prefixHandler(prefix, h)
	}
	return h
}

// prefixHandler mounts h under prefix (e.g. "/app/rawgrefnos" for the fnOS app
// gateway), accepting both "/prefix" and "/prefix/..." request paths.
func prefixHandler(prefix string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == prefix || p == prefix+"/" {
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			next.ServeHTTP(w, r2)
			return
		}
		if strings.HasPrefix(p, prefix+"/") {
			r2 := r.Clone(r.Context())
			r2.URL.Path = strings.TrimPrefix(p, prefix)
			r2.URL.RawPath = ""
			next.ServeHTTP(w, r2)
			return
		}
		http.NotFound(w, r)
	})
}

func checkCSRF(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("X-CQGW-Request") != "1" {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "missing X-CQGW-Request header"})
		return false
	}
	return true
}

func (d *Daemon) authWrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.RLock()
		pass := d.cfg.Web.Password
		d.mu.RUnlock()
		if pass != "" {
			user, pw, ok := r.BasicAuth()
			uHash := sha256.Sum256([]byte(user))
			pHash := sha256.Sum256([]byte(pw))
			expU := sha256.Sum256([]byte("admin"))
			expP := sha256.Sum256([]byte(pass))
			if !ok || subtle.ConstantTimeCompare(uHash[:], expU[:]) != 1 || subtle.ConstantTimeCompare(pHash[:], expP[:]) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="CQ-LAN Gateway", charset="UTF-8"`)
				http.Error(w, "authentication required", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
