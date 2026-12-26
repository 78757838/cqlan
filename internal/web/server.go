// Package web implements the cqlan HTTP service: subscription endpoint,
// portal page, route-sync API and status API.
package web

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/cqiot/cqlan/internal/config"
	"github.com/cqiot/cqlan/internal/invite"
	"github.com/cqiot/cqlan/internal/state"
	"github.com/cqiot/cqlan/internal/sub"
)

//go:embed portal.html
var portalHTML string

//go:embed admin.html
var adminHTML string

var (
	portalTmpl = template.Must(template.New("portal").Parse(portalHTML))
	adminTmpl  = template.Must(template.New("admin").Parse(adminHTML))
)

// Server is the cqlan HTTP server.
type Server struct {
	cfgPath string
	st      *state.Store
	started time.Time

	mu       sync.RWMutex
	cfg      *config.Config
	cfgMtime time.Time
}

// New creates a Server backed by cfgPath and state store st.
func New(cfg *config.Config, cfgPath string, st *state.Store) *Server {
	s := &Server{cfgPath: cfgPath, st: st, started: time.Now(), cfg: cfg}
	if fi, err := os.Stat(cfgPath); err == nil {
		s.cfgMtime = fi.ModTime()
	}
	return s
}

// current returns the latest config, reloading it when the file changed on disk.
func (s *Server) current() *config.Config {
	if s.cfgPath == "" {
		s.mu.RLock()
		defer s.mu.RUnlock()
		return s.cfg
	}
	fi, err := os.Stat(s.cfgPath)
	if err == nil {
		s.mu.RLock()
		changed := fi.ModTime().After(s.cfgMtime)
		s.mu.RUnlock()
		if changed {
			s.mu.Lock()
			if c, err := config.Load(s.cfgPath); err == nil {
				s.cfg = c
				s.cfgMtime = fi.ModTime()
			} else {
				log.Printf("reload config: %v", err)
			}
			s.mu.Unlock()
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// Handler returns the HTTP handler with all routes mounted.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/sub/", s.handleSub)
	mux.HandleFunc("/portal", s.handlePortal)
	mux.HandleFunc("/portal/qr/", s.handleQR)
	mux.HandleFunc("/portal/invite/", s.handleInviteDownload)
	mux.HandleFunc("/api/routes/", s.handleRoutes)
	mux.HandleFunc("/api/status", s.handleStatus)
	s.mountAdmin(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/portal", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	})
	// Static downloads (Karing APK / Windows client packages).
	if c := s.current(); c.Portal.DownloadsDir != "" {
		if fi, err := os.Stat(c.Portal.DownloadsDir); err == nil && fi.IsDir() {
			mux.Handle("/downloads/", http.StripPrefix("/downloads/", http.FileServer(http.Dir(c.Portal.DownloadsDir))))
		}
	}
	return logRequests(s.guard(mux))
}

// isPublicPath lists endpoints that are protected by their own tokens and may
// be reached from the internet through the port mapping (18088 -> 8088).
func isPublicPath(p string) bool {
	return p == "/healthz" || strings.HasPrefix(p, "/sub/") || strings.HasPrefix(p, "/api/routes/") || strings.HasPrefix(p, "/downloads/")
}

// isPrivateClient reports whether the request comes from loopback, LAN or VPN space.
func isPrivateClient(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// guard restrict portal/management endpoints to LAN/VPN clients unless a
// portal password is configured and presented via HTTP Basic auth.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/admin") {
			// The admin console performs its own session authentication.
			next.ServeHTTP(w, r)
			return
		}
		if isPublicPath(r.URL.Path) || isPrivateClient(r.RemoteAddr) {
			next.ServeHTTP(w, r)
			return
		}
		c := s.current()
		if c.Portal.PasswordSHA256 == "" {
			http.Error(w, "portal is available from LAN/VPN only", http.StatusForbidden)
			return
		}
		user, pass, ok := r.BasicAuth()
		want := sha256.Sum256([]byte(pass))
		got := c.Portal.PasswordSHA256
		userOK := subtle.ConstantTimeCompare([]byte(user), []byte(c.Portal.Username)) == 1
		passOK := subtle.ConstantTimeCompare([]byte(hex.EncodeToString(want[:])), []byte(got)) == 1
		if !ok || !userOK || !passOK {
			w.Header().Set("WWW-Authenticate", `Basic realm="CQ-LAN Portal", charset="UTF-8"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		if !strings.HasPrefix(r.URL.Path, "/portal/qr/") {
			log.Printf("%s %s %s %s", r.RemoteAddr, r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
		}
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "cqlan", "time": time.Now().Format(time.RFC3339)})
}

func (s *Server) handleSub(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := strings.TrimPrefix(r.URL.Path, "/sub/")
	token = strings.Trim(token, "/")
	if token == "" || strings.Contains(token, "/") {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	cfg := s.current()
	u := cfg.UserByToken(token)
	if u == nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if ok, _ := config.UserActive(*u, time.Now()); !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	stat := s.st.Stat(u.Name)
	if sub.QuotaExceeded(*u, stat.UploadBytes) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	body, err := sub.MarshalSingBox(cfg, *u)
	if err != nil {
		log.Printf("subscription for %s: %v", u.Name, err)
		http.Error(w, "subscription unavailable", http.StatusInternalServerError)
		return
	}
	sub.WriteHeaders(w.Header(), cfg, *u, stat.UploadBytes)
	s.st.TokenSeen(u.Name, r.UserAgent(), clientIP(r))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// Portal view models.

type portalUser struct {
	Name       string
	Remark     string
	Active     bool
	Status     string
	SubURL     string
	InstallURL string
	QRURL      string
	Expires    string
	Routes     []string
	Hits       int64
	LastSeen   string
	Used       string
	Quota      string
	UUIDShort  string
}

type portalSite struct {
	Name        string
	Kind        string
	KindLabel   string
	TunnelIP    string
	AllowLAN    bool
	LANCIDRs    []string
	Routes      []string
	Disabled    bool
	InviteLink  string
	QRURL       string
	DownloadURL string
	RoutesToken string
	RoutesURL   string
	SyncCmd     string
	KeyMissing  bool
}

type portalDownload struct {
	Name string
	Size string
	URL  string
}

type portalQuickLink struct {
	Name string
	URL  string
}

type portalData struct {
	Brand          string
	BrandURL       string
	BrandFAQ       string
	PublicHost     string
	PortalURL      string
	Users          []portalUser
	Sites          []portalSite
	Downloads      []portalDownload
	KaringLinks    []portalDownload
	ServerRoutes   []string
	Rev            int64
	Version        string
	GeneratedAt    string
	SubPathExample string
	PublicAccess   bool
	QuickLinks     []portalQuickLink
}

// Version is stamped by the CLI (overridable at build time).
var Version = "dev"

func (s *Server) buildPortalData(cfg *config.Config) portalData {
	base := strings.TrimRight(cfg.PortalURL, "/")
	if base == "" {
		base = "http://" + cfg.Portal.Listen
	}
	d := portalData{
		Brand:        cfg.Branding.Name,
		BrandURL:     cfg.Branding.URL,
		BrandFAQ:     cfg.Branding.FAQ,
		PublicHost:   cfg.PublicHost,
		PortalURL:    base,
		ServerRoutes: cfg.ServerRoutes(),
		Rev:          s.st.Rev(),
		Version:      Version,
		GeneratedAt:  time.Now().Format("2006-01-02 15:04"),
		PublicAccess: cfg.Portal.PasswordSHA256 != "",
	}
	for _, l := range cfg.Portal.QuickLinks {
		d.QuickLinks = append(d.QuickLinks, portalQuickLink{Name: l.Name, URL: l.URL})
	}
	for _, u := range cfg.Users {
		pu := portalUser{
			Name:       u.Name,
			Remark:     u.Remark,
			Active:     true,
			Status:     "正常",
			SubURL:     sub.SubscriptionURL(base, u.Token),
			InstallURL: sub.InstallURL(base, cfg, u),
			QRURL:      base + "/portal/qr/" + url.PathEscape(u.Name) + ".png?kind=install",
			Expires:    sub.ExpiresText(u),
			Routes:     cfg.EffectiveUserRoutes(u),
		}
		if ok, why := config.UserActive(u, time.Now()); !ok {
			pu.Active = false
			pu.Status = map[string]string{"disabled": "已停用", "expired": "已过期"}[why]
			if pu.Status == "" {
				pu.Status = "不可用"
			}
		}
		st := s.st.Stat(u.Name)
		pu.Hits = st.Hits
		pu.LastSeen = st.LastSeen
		pu.Used = sub.FormatBytes(st.UploadBytes)
		if u.QuotaBytes > 0 {
			pu.Quota = sub.FormatBytes(u.QuotaBytes)
		} else {
			pu.Quota = "不限"
		}
		if len(u.UUID) >= 8 {
			pu.UUIDShort = u.UUID[:8] + "…"
		}
		d.Users = append(d.Users, pu)
	}
	sort.SliceStable(d.Users, func(i, j int) bool { return d.Users[i].Name < d.Users[j].Name })
	for _, site := range cfg.Sites {
		ps := portalSite{
			Name:        site.Name,
			Kind:        site.Kind,
			TunnelIP:    site.TunnelIP,
			AllowLAN:    site.AllowLAN,
			LANCIDRs:    site.LANCIDRs,
			Routes:      cfg.EffectiveSiteRoutes(site),
			Disabled:    site.Disabled,
			RoutesToken: s.st.SiteToken(site.Name),
		}
		if site.Kind == "windows" {
			ps.KindLabel = "Windows 客户端"
		} else {
			ps.KindLabel = "固定站点"
		}
		if _, err := os.Stat(site.KeyFile); err != nil {
			ps.KeyMissing = true
		} else if key, err := os.ReadFile(site.KeyFile); err == nil {
			inv := invite.FromSite(cfg, site, strings.TrimSpace(string(key)))
			if link, err := inv.Link(); err == nil {
				ps.InviteLink = link
				ps.QRURL = base + "/portal/qr/" + url.PathEscape(site.Name) + ".png?kind=invite"
			}
			ps.DownloadURL = base + "/portal/invite/" + url.PathEscape(site.Name) + ".cqlan"
		}
		if ps.RoutesToken != "" {
			ps.RoutesURL = base + "/api/routes/" + ps.RoutesToken
			ps.SyncCmd = fmt.Sprintf("cqlan-route-sync.sh --server %s --token %s --iface rawgre0 --src %s", base, ps.RoutesToken, site.TunnelIP)
		}
		d.Sites = append(d.Sites, ps)
	}
	sort.SliceStable(d.Sites, func(i, j int) bool { return d.Sites[i].Name < d.Sites[j].Name })

	// Local downloads directory listing (Karing APK, Windows client zip/exe...).
	if cfg.Portal.DownloadsDir != "" {
		entries, err := os.ReadDir(cfg.Portal.DownloadsDir)
		if err == nil {
			for _, e := range entries {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				fi, err := e.Info()
				if err != nil {
					continue
				}
				d.Downloads = append(d.Downloads, portalDownload{
					Name: e.Name(),
					Size: humanSize(fi.Size()),
					URL:  base + "/downloads/" + url.PathEscape(e.Name()),
				})
			}
			sort.SliceStable(d.Downloads, func(i, j int) bool { return d.Downloads[i].Name < d.Downloads[j].Name })
		}
	}
	d.KaringLinks = []portalDownload{
		{Name: "Karing · Android APK", URL: "https://github.com/KaringX/karing/releases/latest"},
		{Name: "Karing · Windows / macOS / Linux", URL: "https://github.com/KaringX/karing/releases/latest"},
	}
	return d
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func (s *Server) handlePortal(w http.ResponseWriter, r *http.Request) {
	cfg := s.current()
	data := s.buildPortalData(cfg)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	var buf bytes.Buffer
	if err := portalTmpl.Execute(&buf, data); err != nil {
		log.Printf("portal template: %v", err)
		http.Error(w, "template error", http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) handleQR(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/portal/qr/"), ".png")
	name, _ = url.PathUnescape(name)
	kind := r.URL.Query().Get("kind")
	if kind == "" {
		kind = "install"
	}
	cfg := s.current()
	base := strings.TrimRight(cfg.PortalURL, "/")
	if base == "" {
		base = "http://" + cfg.Portal.Listen
	}
	var content string
	switch kind {
	case "sub":
		if u := cfg.UserByName(name); u != nil {
			content = sub.SubscriptionURL(base, u.Token)
		}
	case "install":
		if u := cfg.UserByName(name); u != nil {
			content = sub.InstallURL(base, cfg, *u)
		}
	case "invite":
		if site := cfg.SiteByName(name); site != nil {
			if key, err := os.ReadFile(site.KeyFile); err == nil {
				inv := invite.FromSite(cfg, *site, strings.TrimSpace(string(key)))
				content, _ = inv.Link()
			}
		}
	}
	if content == "" {
		http.NotFound(w, r)
		return
	}
	png, err := qrcode.Encode(content, qrcode.Medium, 512)
	if err != nil {
		http.Error(w, "qr error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(png)
}

func (s *Server) handleInviteDownload(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/portal/invite/"), ".cqlan")
	name, _ = url.PathUnescape(name)
	cfg := s.current()
	site := cfg.SiteByName(name)
	if site == nil || site.Disabled {
		http.NotFound(w, r)
		return
	}
	key, err := os.ReadFile(site.KeyFile)
	if err != nil {
		http.Error(w, "key unavailable", http.StatusInternalServerError)
		return
	}
	inv := invite.FromSite(cfg, *site, strings.TrimSpace(string(key)))
	b, err := inv.MarshalJSONIndent()
	if err != nil {
		http.Error(w, "invite error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name+".cqlan"))
	_, _ = w.Write(append(b, '\n'))
}

func (s *Server) handleRoutes(w http.ResponseWriter, r *http.Request) {
	tok := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/routes/"), "/")
	if tok == "" {
		http.NotFound(w, r)
		return
	}
	name := s.st.SiteByToken(tok)
	if name == "" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	cfg := s.current()
	site := cfg.SiteByName(name)
	if site == nil || site.Disabled {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"schema": "cqlan/routes/v1",
		"site":   name,
		"routes": cfg.EffectiveSiteRoutes(*site),
		"rev":    s.st.Rev(),
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.current()
	type stat struct {
		User     string `json:"user"`
		Hits     int64  `json:"hits"`
		LastSeen string `json:"last_seen,omitempty"`
		LastUA   string `json:"last_ua,omitempty"`
		LastIP   string `json:"last_ip,omitempty"`
	}
	var stats []stat
	for _, u := range cfg.Users {
		st := s.st.Stat(u.Name)
		stats = append(stats, stat{User: u.Name, Hits: st.Hits, LastSeen: st.LastSeen, LastUA: st.LastUA, LastIP: st.LastIP})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"version":    Version,
		"uptime":     time.Since(s.started).Round(time.Second).String(),
		"rev":        s.st.Rev(),
		"users":      len(cfg.Users),
		"sites":      len(cfg.Sites),
		"routes":     cfg.ServerRoutes(),
		"sub_stats":  stats,
		"public":     cfg.PublicHost,
		"portal_url": cfg.PortalURL,
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if i := strings.IndexByte(xff, ','); i > 0 {
			return strings.TrimSpace(xff[:i])
		}
		return strings.TrimSpace(xff)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ListenAndServe starts the HTTP server on addr.
func (s *Server) ListenAndServe(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	log.Printf("cqlan http listening on %s", addr)
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	return srv.Serve(ln)
}

// ListDownloadsDir is a small helper for tests / CLI.
func ListDownloadsDir(dir string) ([]fs.DirEntry, error) {
	if dir == "" {
		return nil, nil
	}
	return os.ReadDir(filepath.Clean(dir))
}
