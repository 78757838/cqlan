package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cqiot/cqlan/internal/config"
	"github.com/cqiot/cqlan/internal/state"
)

type adminEnv struct {
	ts      *httptest.Server
	cfgPath string
	cfg     *config.Config
	st      *state.Store
	client  *http.Client
}

func newAdminEnv(t *testing.T) *adminEnv {
	t.Helper()
	dir := t.TempDir()
	keyDir := filepath.Join(dir, "keys")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	homeKey := filepath.Join(keyDir, "home.key")
	if err := os.WriteFile(homeKey, []byte(strings.Repeat("a1", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	priv, pub, err := config.NewRealityKeypair()
	if err != nil {
		t.Fatal(err)
	}
	realityPath := filepath.Join(keyDir, "reality.key")
	if err := os.WriteFile(realityPath, []byte(priv+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Version:    1,
		PublicHost: "vpn.example.com",
		PortalURL:  "http://portal.example.com:18088",
		TunnelCIDR: "100.100.100.0/24",
		TunnelIP:   "100.100.100.1",
		LocalCIDRs: []string{"192.168.88.0/24"},
		VLESS: config.VLESSConfig{
			Enabled: true, PublicPort: 18443, SNI: "www.apple.com", Fingerprint: "chrome", Flow: "xtls-rprx-vision",
			PublicKey: pub, ShortID: "0123456789abcdef", PrivateKeyFile: realityPath,
			ConfigPath: filepath.Join(dir, "no-such-sing-box.json"), // absent -> AutoSync skips
		},
		Branding: config.BrandingConfig{Name: "CQ-LAN 校园", URL: "https://cqiot.cc"},
		Portal: config.PortalConfig{
			Listen: "0.0.0.0:8088", Username: "admin", PasswordSHA256: config.HashPassword("admin-pass-123"),
			DownloadsDir: filepath.Join(dir, "downloads"),
		},
		Rawgre: config.RawgreConfig{Enabled: true, PeersConf: filepath.Join(dir, "no-such-rawgre.conf")},
		Users: []config.User{
			{Name: "alice", UUID: "11111111-2222-4333-8444-555555555555", Token: "tok-alice-0123456789abcdef"},
		},
		Sites: []config.Site{
			{Name: "home", Kind: "site", TunnelIP: "100.100.100.10", KeyFile: homeKey, AllowLAN: true, LANCIDRs: []string{"192.168.200.0/24"}},
		},
	}
	cfg.ApplyDefaults()
	cfgPath := filepath.Join(dir, "server.yaml")
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	st, err := state.New(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureSiteToken("home"); err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, cfgPath, st)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	jar, _ := newJar()
	return &adminEnv{ts: ts, cfgPath: cfgPath, cfg: cfg, st: st, client: &http.Client{Jar: jar}}
}

func newJar() (http.CookieJar, error) {
	return newCookieJar()
}

func (e *adminEnv) login(t *testing.T) {
	t.Helper()
	resp, err := e.client.PostForm(e.ts.URL+"/admin/login", url.Values{"username": {"admin"}, "password": {"admin-pass-123"}})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "管理后台") {
		t.Fatalf("login failed: %d %s", resp.StatusCode, b[:min(len(b), 200)])
	}
}

var csrfRe = regexp.MustCompile(`name="csrf" value="([a-f0-9]+)"`)

func (e *adminEnv) csrf(t *testing.T) string {
	t.Helper()
	resp, err := e.client.Get(e.ts.URL + "/admin")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	m := csrfRe.FindSubmatch(b)
	if m == nil {
		t.Fatalf("no csrf token in admin page: %s", b[:min(len(b), 300)])
	}
	return string(m[1])
}

func (e *adminEnv) action(t *testing.T, csrf string, vals url.Values) string {
	t.Helper()
	if csrf != "" {
		vals.Set("csrf", csrf)
	}
	resp, err := e.client.PostForm(e.ts.URL+"/admin/action", vals)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestAdminRequiresLogin(t *testing.T) {
	e := newAdminEnv(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(e.ts.URL + "/admin")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 302 || resp.Header.Get("Location") != "/admin/login" {
		t.Fatalf("unauth /admin = %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	// wrong password -> 401
	resp, err = client.PostForm(e.ts.URL+"/admin/login", url.Values{"username": {"admin"}, "password": {"wrong"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("wrong password = %d", resp.StatusCode)
	}
	// public IP without session: admin bypasses Basic guard but still needs session
	rec := reqWithAddr(t, e.webHandler(), "GET", "/admin", "8.8.8.8:9999", nil, "", "")
	if rec.Code != 302 && rec.Code != 401 {
		t.Fatalf("public admin unauth = %d", rec.Code)
	}
}

func (e *adminEnv) webHandler() http.Handler {
	// rebuild handler from the same server with config (cfgPath holds no changes yet)
	c, _ := config.Load(e.cfgPath)
	return New(c, e.cfgPath, e.st).Handler()
}

func TestAdminUserLifecycle(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	page, err := e.client.Get(e.ts.URL + "/admin")
	if err != nil {
		t.Fatal(err)
	}
	pb, _ := io.ReadAll(page.Body)
	page.Body.Close()
	for _, want := range []string{"管理后台", "alice", "home", "仅内网白名单", "自动生效"} {
		if !strings.Contains(string(pb), want) {
			t.Errorf("admin page missing %q", want)
		}
	}
	csrf := e.csrf(t)

	// add user
	e.action(t, csrf, url.Values{"op": {"user.add"}, "name": {"bob"}, "expires": {"2027-12-31"}, "quota": {"0"}, "remark": {"学生"}})
	cfg, err := config.Load(e.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	bob := cfg.UserByName("bob")
	if bob == nil || len(bob.UUID) != 36 || len(bob.Token) != 32 || bob.Expires != "2027-12-31" || bob.Remark != "学生" {
		t.Fatalf("bob not added correctly: %+v", bob)
	}

	// duplicate name is rejected (flash err, no second user)
	html := e.action(t, csrf, url.Values{"op": {"user.add"}, "name": {"bob"}})
	if !strings.Contains(html, "已存在") {
		t.Errorf("duplicate add should show error")
	}
	// invalid CIDR rejected
	e.action(t, csrf, url.Values{"op": {"user.add"}, "name": {"carl"}, "routes": {"not-a-cidr"}})
	if cfg, _ = config.Load(e.cfgPath); cfg.UserByName("carl") != nil {
		t.Fatal("carl with bad routes must not be added")
	}

	// disable bob
	e.action(t, csrf, url.Values{"op": {"user.disable"}, "name": {"bob"}})
	if cfg, _ = config.Load(e.cfgPath); !cfg.UserByName("bob").Disabled {
		t.Fatal("bob should be disabled")
	}
	// disabled bob subscription is rejected
	resp, _ := http.Get(e.ts.URL + "/sub/" + cfg.UserByName("bob").Token)
	if resp.StatusCode != 403 {
		t.Fatalf("disabled sub = %d", resp.StatusCode)
	}
	// enable bob
	e.action(t, csrf, url.Values{"op": {"user.enable"}, "name": {"bob"}})
	if cfg, _ = config.Load(e.cfgPath); cfg.UserByName("bob").Disabled {
		t.Fatal("bob should be enabled again")
	}
	// rotate bob
	oldUUID, oldTok := bob.UUID, bob.Token
	csrf = e.csrf(t)
	e.action(t, csrf, url.Values{"op": {"user.rotate"}, "name": {"bob"}})
	cfg, _ = config.Load(e.cfgPath)
	if b2 := cfg.UserByName("bob"); b2.UUID == oldUUID || b2.Token == oldTok {
		t.Fatal("rotate did not change credentials")
	}
	resp, _ = http.Get(e.ts.URL + "/sub/" + oldTok)
	if resp.StatusCode != 403 {
		t.Fatalf("old token after rotate = %d", resp.StatusCode)
	}
	// rm bob
	e.action(t, csrf, url.Values{"op": {"user.rm"}, "name": {"bob"}})
	if cfg, _ = config.Load(e.cfgPath); cfg.UserByName("bob") != nil {
		t.Fatal("bob should be removed")
	}
}

func TestAdminSiteLifecycle(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	csrf := e.csrf(t)

	// add site
	e.action(t, csrf, url.Values{"op": {"site.add"}, "name": {"win-zhang"}, "kind": {"windows"}, "lan_cidrs": {"192.168.22.0/24"}, "allow_lan": {"1"}})
	cfg, err := config.Load(e.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	site := cfg.SiteByName("win-zhang")
	if site == nil || site.Kind != "windows" || site.TunnelIP != "100.100.100.11" || !site.AllowLAN || len(site.LANCIDRs) != 1 {
		t.Fatalf("site not added: %+v", site)
	}
	if _, err := os.Stat(site.KeyFile); err != nil {
		t.Fatalf("site key file missing: %v", err)
	}
	if e.st.SiteToken("win-zhang") == "" {
		t.Fatal("site route token not created")
	}
	// invite download + qr require session; they work with it
	resp, err := e.client.Get(e.ts.URL + "/admin/site/win-zhang.cqlan")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("invite download = %d %s", resp.StatusCode, b)
	}
	var inv struct {
		Schema   string   `json:"schema"`
		Name     string   `json:"name"`
		TunnelIP string   `json:"tunnel_ip"`
		AllowLAN bool     `json:"allow_lan"`
		Routes   []string `json:"routes"`
	}
	if err := json.Unmarshal(b, &inv); err != nil || inv.Schema != "cqlan/invite/v1" || inv.Name != "win-zhang" || inv.TunnelIP != "100.100.100.11/24" || !inv.AllowLAN {
		t.Fatalf("bad invite: %v %+v", err, inv)
	}
	resp, _ = e.client.Get(e.ts.URL + "/admin/qr/win-zhang.png?kind=invite")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("admin qr = %d", resp.StatusCode)
	}
	resp.Body.Close()
	// without session cookie, invite/qr must be rejected
	anon := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, _ = anon.Get(e.ts.URL + "/admin/qr/win-zhang.png?kind=invite")
	if resp.StatusCode != 401 {
		t.Fatalf("anonymous admin qr = %d, want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// setlan
	e.action(t, csrf, url.Values{"op": {"site.setlan"}, "name": {"win-zhang"}, "lan_cidrs": {"192.168.33.0/24,192.168.34.0/24"}})
	cfg, _ = config.Load(e.cfgPath)
	if got := cfg.SiteByName("win-zhang").LANCIDRs; len(got) != 2 || got[0] != "192.168.33.0/24" {
		t.Fatalf("setlan = %v", got)
	}
	// rotate token
	oldTok := e.st.SiteToken("win-zhang")
	csrf = e.csrf(t)
	e.action(t, csrf, url.Values{"op": {"site.rotatetoken"}, "name": {"win-zhang"}})
	if newTok := e.st.SiteToken("win-zhang"); newTok == "" || newTok == oldTok {
		t.Fatalf("token not rotated")
	}
	// remove site
	e.action(t, csrf, url.Values{"op": {"site.rm"}, "name": {"win-zhang"}})
	cfg, _ = config.Load(e.cfgPath)
	if cfg.SiteByName("win-zhang") != nil {
		t.Fatal("site not removed")
	}
	if e.st.SiteToken("win-zhang") != "" {
		t.Fatal("site token not dropped")
	}
}

func TestAdminCSRFRequired(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	resp, err := e.client.PostForm(e.ts.URL+"/admin/action", url.Values{"op": {"user.add"}, "name": {"evil"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("post without csrf = %d, want 403", resp.StatusCode)
	}
	if cfg, _ := config.Load(e.cfgPath); cfg.UserByName("evil") != nil {
		t.Fatal("csrf-less action must not modify config")
	}
}
