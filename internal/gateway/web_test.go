package gateway

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testWebConfig() *Config {
	return &Config{
		Name: "home", Server: "vpn.example.com", Key: strings.Repeat("A1", 32),
		TunnelIP: "100.100.100.10/24", HubTun: "100.100.100.1",
		Routes: []string{"192.168.88.0/24"}, LANCIDRs: []string{"192.168.200.0/24"},
		MTU: 1400, Keepalive: "10s",
	}
}

func TestPrefixHandler(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("p=" + r.URL.Path))
	})
	h := prefixHandler("/app/rawgrefnos", inner)
	cases := []struct {
		path   string
		status int
		want   string
	}{
		{"/app/rawgrefnos", 200, "p=/"},
		{"/app/rawgrefnos/", 200, "p=/"},
		{"/app/rawgrefnos/api/status", 200, "p=/api/status"},
		{"/app/rawgrefnos2/api", 404, ""},
		{"/api/status", 404, ""},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", tc.path, nil))
		if rec.Code != tc.status {
			t.Fatalf("%s: status %d want %d", tc.path, rec.Code, tc.status)
		}
		if tc.want != "" && rec.Body.String() != tc.want {
			t.Fatalf("%s: body %q want %q", tc.path, rec.Body.String(), tc.want)
		}
	}
}

func TestWebConfigUnixAndPrefix(t *testing.T) {
	c := testWebConfig()
	c.Web = WebConfig{Listen: "unix:/tmp/cqlan-gw-test/app.sock", Prefix: "/app/rawgrefnos/"}
	if err := c.Validate(); err != nil {
		t.Fatalf("unix listen should be valid: %v", err)
	}
	if c.Web.Prefix != "/app/rawgrefnos" {
		t.Fatalf("prefix not trimmed: %q", c.Web.Prefix)
	}
	c.Web = WebConfig{Listen: "unix:"}
	if err := c.Validate(); err == nil {
		t.Fatal("empty unix path should fail")
	}
	c.Web = WebConfig{Listen: "127.0.0.1:8099", Prefix: "app"}
	if err := c.Validate(); err == nil {
		t.Fatal("relative prefix should fail")
	}
}

func TestEnsureWebUnixSocketWithPrefix(t *testing.T) {
	if !strings.HasPrefix(DefaultConfigPath, "/") {
		t.Skip("unix socket test only on unix")
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "app.sock")
	c := testWebConfig()
	c.Web = WebConfig{Listen: "unix:" + sock, Prefix: "/app/rawgrefnos"}
	cfgPath := filepath.Join(dir, "config.json")
	if err := SaveConfig(cfgPath, c); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{cfgPath: cfgPath, cfg: loaded, paths: PathsFor(cfgPath, loaded), logs: newRingLog(20)}
	d.ensureWeb()
	defer d.stopWeb()

	st, err := os.Stat(sock)
	if err != nil {
		t.Fatalf("socket not created: %v", err)
	}
	if st.Mode().Perm() != 0o666 {
		t.Fatalf("socket perm = %o, want 666", st.Mode().Perm())
	}
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			},
		},
		Timeout: 3 * time.Second,
	}
	resp, err := client.Get("http://unix/app/rawgrefnos/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("prefix root status = %d", resp.StatusCode)
	}
	// API under prefix requires the CSRF header for POST (rejected otherwise).
	req, _ := http.NewRequest("POST", "http://unix/app/rawgrefnos/api/import", strings.NewReader(`{"link":"cqlan://v1/xxx"}`))
	req.Header.Set("Content-Type", "application/json")
	bad, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	bad.Body.Close()
	if bad.StatusCode != http.StatusForbidden {
		t.Fatalf("POST without CSRF = %d, want 403", bad.StatusCode)
	}
	// Diagnostics JSON is reachable under prefix.
	d2 := client
	resp2, err := d2.Get("http://unix/app/rawgrefnos/api/status")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	var stj map[string]any
	if err := json.NewDecoder(resp2.Body).Decode(&stj); err != nil {
		t.Fatalf("status json: %v", err)
	}
}
