package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cqiot/cqlan/internal/config"
	"github.com/cqiot/cqlan/internal/state"
)

type testEnv struct {
	srv  *httptest.Server
	web  *Server
	cfg  *config.Config
	st   *state.Store
	dir  string
	keys map[string]string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	keyDir := filepath.Join(dir, "keys")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeKey := func(name, hexKey string) string {
		p := filepath.Join(keyDir, name+".key")
		if err := os.WriteFile(p, []byte(hexKey+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	homeKey := strings.Repeat("a1", 32)
	winKey := strings.Repeat("b2", 32)
	cfg := &config.Config{
		Version:    1,
		PublicHost: "vpn.example.com",
		PortalURL:  "http://portal.example.com:8088",
		TunnelCIDR: "100.100.100.0/24",
		TunnelIP:   "100.100.100.1",
		LocalCIDRs: []string{"192.168.88.0/24"},
		VLESS: config.VLESSConfig{
			Enabled:     true,
			PublicPort:  18443,
			SNI:         "www.apple.com",
			Fingerprint: "chrome",
			Flow:        "xtls-rprx-vision",
			PublicKey:   "cHVibGljLWtleS1wdWJsaWMta2V5LXB1YmxpYy1rZXk",
			ShortID:     "0123456789abcdef",
		},
		Branding: config.BrandingConfig{Name: "CQ-LAN 校园", URL: "https://cqiot.cc", FAQ: "https://cqiot.cc/faq"},
		Portal:   config.PortalConfig{Listen: "0.0.0.0:8088"},
		Users: []config.User{
			{Name: "alice", UUID: "11111111-2222-4333-8444-555555555555", Token: "tok-alice-0123456789abcdef", QuotaBytes: 1 << 30},
			{Name: "bob", UUID: "21111111-2222-4333-8444-555555555555", Token: "tok-bob-0123456789abcdef", Expires: "2020-01-01"},
			{Name: "carol", UUID: "31111111-2222-4333-8444-555555555555", Token: "tok-carol-0123456789abcdef", Disabled: true},
		},
		Sites: []config.Site{
			{Name: "home", Kind: "site", TunnelIP: "100.100.100.10", KeyFile: writeKey("home", homeKey), AllowLAN: true, LANCIDRs: []string{"192.168.200.0/24"}},
			{Name: "win-zhang", Kind: "windows", TunnelIP: "100.100.100.13", KeyFile: writeKey("win-zhang", winKey), AllowLAN: true, LANCIDRs: []string{"192.168.22.0/24"}},
		},
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	st, err := state.New(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range cfg.Sites {
		if _, err := st.EnsureSiteToken(s.Name); err != nil {
			t.Fatal(err)
		}
	}
	_ = time.Now()
	srv := New(cfg, "", st)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &testEnv{srv: ts, web: srv, cfg: cfg, st: st, dir: dir, keys: map[string]string{"home": homeKey, "win-zhang": winKey}}
}

func get(t *testing.T, url string, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func TestHealthz(t *testing.T) {
	e := newTestEnv(t)
	resp, b := get(t, e.srv.URL+"/healthz", nil)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"ok":true`) {
		t.Fatalf("healthz: %d %s", resp.StatusCode, b)
	}
}

func TestSubscription(t *testing.T) {
	e := newTestEnv(t)
	resp, body := get(t, e.srv.URL+"/sub/tok-alice-0123456789abcdef", map[string]string{"User-Agent": "Karing/1.2"})
	if resp.StatusCode != 200 {
		t.Fatalf("sub status = %d body=%s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("content-type = %q", got)
	}
	if got := resp.Header.Get("Subscription-Userinfo"); !strings.Contains(got, "upload=0") || !strings.Contains(got, "total=1073741824") || !strings.Contains(got, "expire=0") {
		t.Fatalf("userinfo = %q", got)
	}
	if resp.Header.Get("isp-url") != "https://cqiot.cc" || resp.Header.Get("Profile-Update-Interval") != "12" {
		t.Fatalf("brand headers missing: %v", resp.Header)
	}
	var doc struct {
		Outbounds []struct {
			Type string `json:"type"`
			UUID string `json:"uuid"`
		} `json:"outbounds"`
		Route struct {
			Rules []struct {
				IPCIDR []string `json:"ip_cidr"`
			} `json:"rules"`
		} `json:"route"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("body not json: %v\n%s", err, body)
	}
	if len(doc.Outbounds) < 1 || doc.Outbounds[0].UUID != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("unexpected outbound: %+v", doc.Outbounds)
	}
	joined := strings.Join(doc.Route.Rules[0].IPCIDR, ",")
	for _, want := range []string{"192.168.88.0/24", "192.168.200.0/24", "192.168.22.0/24", "100.100.100.0/24"} {
		if !strings.Contains(joined, want) {
			t.Errorf("subscription rule missing %s: %s", want, joined)
		}
	}
	// stats recorded
	if st := e.st.Stat("alice"); st.Hits != 1 || st.LastUA != "Karing/1.2" {
		t.Fatalf("stat = %+v", st)
	}
	// invalid token
	resp, _ = get(t, e.srv.URL+"/sub/nope", nil)
	if resp.StatusCode != 403 {
		t.Fatalf("bad token status = %d", resp.StatusCode)
	}
	// disabled user
	resp, _ = get(t, e.srv.URL+"/sub/tok-carol-0123456789abcdef", nil)
	if resp.StatusCode != 403 {
		t.Fatalf("disabled user status = %d", resp.StatusCode)
	}
	// expired user
	resp, _ = get(t, e.srv.URL+"/sub/tok-bob-0123456789abcdef", nil)
	if resp.StatusCode != 403 {
		t.Fatalf("expired user status = %d", resp.StatusCode)
	}
}

func TestRoutesAPI(t *testing.T) {
	e := newTestEnv(t)
	tokHome := e.st.SiteToken("home")
	if tokHome == "" {
		t.Fatal("no site token")
	}
	resp, b := get(t, e.srv.URL+"/api/routes/"+tokHome, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("routes status = %d %s", resp.StatusCode, b)
	}
	var out struct {
		Schema string   `json:"schema"`
		Site   string   `json:"site"`
		Routes []string `json:"routes"`
		Rev    int64    `json:"rev"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Schema != "cqlan/routes/v1" || out.Site != "home" || out.Rev == 0 {
		t.Fatalf("unexpected routes response: %+v", out)
	}
	rs := strings.Join(out.Routes, ",")
	for _, want := range []string{"192.168.88.0/24", "192.168.22.0/24", "100.100.100.0/24"} {
		if !strings.Contains(rs, want) {
			t.Errorf("site routes missing %s: %s", want, rs)
		}
	}
	if strings.Contains(rs, "192.168.200.0/24") {
		t.Errorf("home routes should not include own LAN: %s", rs)
	}
	resp, _ = get(t, e.srv.URL+"/api/routes/invalid", nil)
	if resp.StatusCode != 403 {
		t.Fatalf("bad site token status = %d", resp.StatusCode)
	}
}

func TestPortal(t *testing.T) {
	e := newTestEnv(t)
	resp, b := get(t, e.srv.URL+"/portal", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("portal status = %d", resp.StatusCode)
	}
	html := string(b)
	for _, want := range []string{"CQ-LAN 校园", "alice", "home", "win-zhang", "karing://install-config", "/sub/tok-alice-0123456789abcdef", "已过期", "已停用", "门户地址", "cqlan-route-sync.sh --server http://portal.example.com:8088"} {
		if !strings.Contains(html, want) {
			t.Errorf("portal missing %q", want)
		}
	}
	if strings.Contains(html, strings.Repeat("a1", 32)) || strings.Contains(html, strings.Repeat("b2", 32)) {
		t.Fatal("portal must never expose site PSK")
	}
	// QR install for alice
	resp, body := get(t, e.srv.URL+"/portal/qr/alice.png?kind=install", nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" || len(body) < 100 {
		t.Fatalf("qr install: %d %q %d bytes", resp.StatusCode, resp.Header.Get("Content-Type"), len(body))
	}
	// QR invite for site
	resp, body = get(t, e.srv.URL+"/portal/qr/home.png?kind=invite", nil)
	if resp.StatusCode != 200 || len(body) < 100 {
		t.Fatalf("qr invite: %d", resp.StatusCode)
	}
	// qr unknown
	resp, _ = get(t, e.srv.URL+"/portal/qr/nobody.png", nil)
	if resp.StatusCode != 404 {
		t.Fatalf("qr unknown status = %d", resp.StatusCode)
	}
}

func TestInviteDownload(t *testing.T) {
	e := newTestEnv(t)
	resp, b := get(t, e.srv.URL+"/portal/invite/home.cqlan", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("invite status = %d", resp.StatusCode)
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "home.cqlan") {
		t.Fatalf("content-disposition = %q", cd)
	}
	var inv struct {
		Schema   string   `json:"schema"`
		Name     string   `json:"name"`
		Key      string   `json:"key"`
		TunnelIP string   `json:"tunnel_ip"`
		AllowLAN bool     `json:"allow_lan"`
		Routes   []string `json:"routes"`
	}
	if err := json.Unmarshal(b, &inv); err != nil {
		t.Fatalf("invite not json: %v", err)
	}
	if inv.Schema != "cqlan/invite/v1" || inv.Name != "home" || inv.Key != e.keys["home"] || inv.TunnelIP != "100.100.100.10/24" || !inv.AllowLAN {
		t.Fatalf("unexpected invite: %+v", inv)
	}
	if len(inv.Routes) == 0 {
		t.Fatal("routes empty")
	}
}

func TestStatusAPI(t *testing.T) {
	e := newTestEnv(t)
	get(t, e.srv.URL+"/sub/tok-alice-0123456789abcdef", nil)
	resp, b := get(t, e.srv.URL+"/api/status", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out["ok"] != true || out["users"].(float64) != 3 || out["sites"].(float64) != 2 {
		t.Fatalf("unexpected status: %s", b)
	}
	if strings.Contains(string(b), "tok-alice") || strings.Contains(string(b), e.keys["home"]) {
		t.Fatal("status leaks secrets")
	}
}

func TestRootRedirect(t *testing.T) {
	e := newTestEnv(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(e.srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 302 || resp.Header.Get("Location") != "/portal" {
		t.Fatalf("root redirect = %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func reqWithAddr(t *testing.T, h http.Handler, method, url, remote string, hdr map[string]string, basicUser, basicPass string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, url, nil)
	req.RemoteAddr = remote
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if basicUser != "" || basicPass != "" {
		req.SetBasicAuth(basicUser, basicPass)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPublicAccessGuard(t *testing.T) {
	e := newTestEnv(t)
	h := e.web.Handler()
	pub := "8.8.8.8:40000"
	priv := "192.168.88.50:40000"

	// Without a portal password: LAN is open, public portal is forbidden, token endpoints stay public.
	if rec := reqWithAddr(t, h, "GET", "/portal", priv, nil, "", ""); rec.Code != 200 {
		t.Fatalf("private portal = %d", rec.Code)
	}
	if rec := reqWithAddr(t, h, "GET", "/portal", pub, nil, "", ""); rec.Code != 403 {
		t.Fatalf("public portal without password = %d, want 403", rec.Code)
	}
	if rec := reqWithAddr(t, h, "GET", "/sub/tok-alice-0123456789abcdef", pub, nil, "", ""); rec.Code != 200 {
		t.Fatalf("public sub = %d, want 200", rec.Code)
	}
	tok := e.st.SiteToken("home")
	if rec := reqWithAddr(t, h, "GET", "/api/routes/"+tok, pub, nil, "", ""); rec.Code != 200 {
		t.Fatalf("public routes = %d, want 200", rec.Code)
	}
	if rec := reqWithAddr(t, h, "GET", "/api/status", pub, nil, "", ""); rec.Code != 403 {
		t.Fatalf("public status without password = %d, want 403", rec.Code)
	}
	if rec := reqWithAddr(t, h, "GET", "/healthz", pub, nil, "", ""); rec.Code != 200 {
		t.Fatalf("public healthz = %d", rec.Code)
	}

	// With a password: public requests need valid Basic auth, LAN stays open.
	e.cfg.Portal.Username = "admin"
	e.cfg.Portal.PasswordSHA256 = config.HashPassword("s3cret-pass")
	if rec := reqWithAddr(t, h, "GET", "/portal", pub, nil, "", ""); rec.Code != 401 || rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("public portal without auth = %d", rec.Code)
	}
	if rec := reqWithAddr(t, h, "GET", "/portal", pub, nil, "admin", "wrong-pass"); rec.Code != 401 {
		t.Fatalf("wrong password = %d", rec.Code)
	}
	if rec := reqWithAddr(t, h, "GET", "/portal", pub, nil, "admin", "s3cret-pass"); rec.Code != 200 {
		t.Fatalf("correct password = %d", rec.Code)
	}
	if rec := reqWithAddr(t, h, "GET", "/api/status", pub, nil, "admin", "s3cret-pass"); rec.Code != 200 {
		t.Fatalf("public status with auth = %d", rec.Code)
	}
	if rec := reqWithAddr(t, h, "GET", "/portal", priv, nil, "", ""); rec.Code != 200 {
		t.Fatalf("private portal with password set = %d", rec.Code)
	}
}
