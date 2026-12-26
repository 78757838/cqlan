package gateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cqiot/cqlan/internal/config"
	"github.com/cqiot/cqlan/internal/invite"
)

func sampleInvite(t *testing.T) invite.Invite {
	t.Helper()
	c := &config.Config{
		PublicHost: "vpn.example.com", TunnelCIDR: "100.100.100.0/24", TunnelIP: "100.100.100.1",
		LocalCIDRs: []string{"192.168.88.0/24"},
		Branding:   config.BrandingConfig{Name: "CQ-LAN"},
		DNS:        config.DNSConfig{Direct: "223.5.5.5"},
		Rawgre:     config.RawgreConfig{Enabled: true, Keepalive: "10s", MTU: 1400},
	}
	s := config.Site{Name: "home", Kind: "site", TunnelIP: "100.100.100.10", AllowLAN: true, LANCIDRs: []string{"192.168.200.0/24"}}
	inv := invite.FromSite(c, s, strings.Repeat("ab", 32))
	inv.ActivationURL = "http://vpn.example.com:18088/api/activate"
	inv.ActivationToken = "0123456789abcdef0123456789abcdef"
	inv.RoutesURL = "http://vpn.example.com:18088/api/routes/sitetoken0123456789"
	if err := inv.Validate(); err != nil {
		t.Fatalf("invite invalid: %v", err)
	}
	return inv
}

func TestConfigFromInviteAndImport(t *testing.T) {
	inv := sampleInvite(t)
	c, err := ConfigFromInvite(inv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "home" || c.Server != "vpn.example.com" || c.TunnelIP != "100.100.100.10/24" || c.TunnelCIDR() != "100.100.100.0/24" {
		t.Fatalf("unexpected identity: %+v", c)
	}
	if !c.AllowLAN || len(c.LANCIDRs) != 1 || c.LANCIDRs[0] != "192.168.200.0/24" {
		t.Fatalf("allow_lan/lan_cidrs: %+v", c)
	}
	if c.RoutesURL == "" || c.ActivationToken == "" || len(c.ProbeTargets) != 1 {
		t.Fatalf("sync/activation/probes missing: %+v", c)
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	os.WriteFile(filepath.Join(dir, "device.key.activated"), []byte("x"), 0o600)
	if _, _, err := ImportInvite(cfgPath, inv); err != nil {
		t.Fatal(err)
	}
	// new activation token must remove the activation marker so the client re-activates
	if _, err := os.Stat(filepath.Join(dir, "device.key.activated")); !os.IsNotExist(err) {
		t.Fatal("activation marker should be removed on import with activation token")
	}
	if fi, err := os.Stat(filepath.Join(dir, "rawgre.key")); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("key file missing or wrong perms: %v %v", fi, err)
	}
	// reload
	loaded, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Server != "vpn.example.com" || loaded.Key != strings.Repeat("ab", 32) {
		t.Fatalf("reload mismatch: %+v", loaded)
	}
	// re-import from base preserves web overrides
	base := *loaded
	base.Web.Listen = "0.0.0.0:8099"
	base.SrcIf = "ens18"
	c2, err := ConfigFromInvite(inv, &base)
	if err != nil {
		t.Fatal(err)
	}
	if c2.Web.Listen != "0.0.0.0:8099" || c2.SrcIf != "ens18" {
		t.Fatalf("platform overrides must be preserved: %+v", c2.Web)
	}
}

func TestConfigValidationAndApplyKV(t *testing.T) {
	c := &Config{
		Name: "home", Server: "vpn.example.com", Key: strings.Repeat("A1", 32),
		TunnelIP: "100.100.100.10/24", HubTun: "100.100.100.1",
		Routes: []string{"192.168.88.5/24", "192.168.9.100/32"}, LANCIDRs: []string{"192.168.200.7/24"},
		AllowLAN: true, MTU: 1400, Keepalive: "10s",
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.Key != strings.Repeat("a1", 32) {
		t.Fatalf("key should lowercase: %s", c.Key)
	}
	if c.Routes[0] != "192.168.88.0/24" || c.Routes[1] != "192.168.9.100/32" || c.LANCIDRs[0] != "192.168.200.0/24" {
		t.Fatalf("canonicalisation failed: %v %v", c.Routes, c.LANCIDRs)
	}
	if err := ApplyKV(c, map[string]string{"allow_lan": "false", "routes": "10.0.0.0/8, 10.1.0.0/16", "probe_targets": "100.100.100.1"}); err != nil {
		t.Fatal(err)
	}
	if c.AllowLAN || len(c.Routes) != 2 || c.Routes[0] != "10.0.0.0/8" || len(c.ProbeTargets) != 1 {
		t.Fatalf("ApplyKV result: %+v", c)
	}
	if err := ApplyKV(c, map[string]string{"allow_lan": "yes"}); err != nil {
		t.Fatalf("allow_lan with existing lan_cidrs should succeed: %v", err)
	}
	bad := *c
	bad.AllowLAN = true
	bad.LANCIDRs = nil
	if err := bad.Validate(); err == nil {
		t.Fatal("allow_lan without lan_cidrs must fail")
	}
	bad2 := *c
	bad2.TunnelIP = "not-a-cidr"
	if err := bad2.Validate(); err == nil {
		t.Fatal("bad tunnel_ip must fail")
	}
	// JSON roundtrip
	b, _ := json.Marshal(c)
	if !strings.Contains(string(b), `"tunnel_ip":"100.100.100.10/24"`) {
		t.Fatalf("json: %s", b)
	}
}

func TestFetchRoutesParsing(t *testing.T) {
	// tested against a local httptest server
	srv := newHTTPServer(t)
	defer srv.Close()
	rev, routes, err := FetchRoutes(srv.URL, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if rev != 7 || len(routes) != 2 || routes[0] != "192.168.200.0/24" || routes[1] != "10.9.0.0/16" {
		t.Fatalf("routes=%v rev=%d", routes, rev)
	}
}
