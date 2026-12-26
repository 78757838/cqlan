package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func sampleConfig() *Config {
	c := &Config{
		Version:    1,
		PublicHost: "vpn.example.com",
		PortalURL:  "http://192.168.88.61:8088",
		TunnelCIDR: "100.100.100.0/24",
		TunnelIP:   "100.100.100.1",
		LocalCIDRs: []string{"192.168.88.0/24"},
		VLESS: VLESSConfig{
			Enabled:   true,
			Listen:    "0.0.0.0:443",
			ShortID:   "0123456789abcdef",
			PublicKey: "abc",
		},
		Branding: BrandingConfig{Name: "CQ-LAN 校园"},
		Users: []User{{
			Name:  "alice",
			UUID:  "11111111-2222-4333-8444-555555555555",
			Token: "abcdefghijklmnopqrstuvwxyz012345",
		}},
		Sites: []Site{
			{Name: "home", Kind: "site", TunnelIP: "100.100.100.10", KeyFile: "/k/home.key", AllowLAN: true, LANCIDRs: []string{"192.168.200.0/24"}},
			{Name: "nas", Kind: "site", TunnelIP: "100.100.100.11", KeyFile: "/k/nas.key", AllowLAN: true, LANCIDRs: []string{"192.168.9.100/32"}},
			{Name: "fnos", Kind: "windows", TunnelIP: "100.100.100.12", KeyFile: "/k/fnos.key", AllowLAN: true, LANCIDRs: []string{"192.168.201.0/24"}},
		},
	}
	c.ApplyDefaults()
	return c
}

func TestDefaultsAndValidate(t *testing.T) {
	c := sampleConfig()
	if err := c.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if c.Rawgre.Iface != "rawgre0" || c.Portal.Listen != "0.0.0.0:8088" || c.DNS.Direct != "223.5.5.5" {
		t.Fatalf("unexpected defaults: %+v %+v %+v", c.Rawgre, c.Portal, c.DNS)
	}
	if c.VLESS.HandshakeServer != "www.apple.com" {
		t.Fatalf("handshake server default: %q", c.VLESS.HandshakeServer)
	}
}

func TestValidateErrors(t *testing.T) {
	c := sampleConfig()
	c.PublicHost = ""
	c.Sites[1].TunnelIP = c.Sites[0].TunnelIP
	c.Sites = append(c.Sites, Site{Name: "bad", Kind: "weird", TunnelIP: "10.0.0.1", KeyFile: "/k/x"})
	c.Users = append(c.Users, User{Name: "bob", UUID: "nope", Token: "x"})
	err := c.Validate()
	if err == nil {
		t.Fatal("expected validation error")
	}
	for _, want := range []string{"public_host", "already in use", "kind must be", "users.bob"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q: %v", want, err)
		}
	}
}

func TestNextTunnelIP(t *testing.T) {
	c := sampleConfig()
	ip, err := c.NextTunnelIP()
	if err != nil {
		t.Fatal(err)
	}
	// .10/.11/.12 are used -> .13
	if ip != "100.100.100.13" {
		t.Fatalf("got %s want 100.100.100.13", ip)
	}
	if _, err := ValidateTunnelIP(c, "100.100.100.10"); err == nil {
		t.Fatal("expected duplicate tunnel ip error")
	}
	if _, err := ValidateTunnelIP(c, "10.0.0.1"); err == nil {
		t.Fatal("expected out of range error")
	}
	if got, err := ValidateTunnelIP(c, "100.100.100.20"); err != nil || got != "100.100.100.20" {
		t.Fatalf("ValidateTunnelIP: %v %v", got, err)
	}
}

func TestEffectiveRoutes(t *testing.T) {
	c := sampleConfig()
	u := c.Users[0]
	got := c.EffectiveUserRoutes(u)
	want := []string{"192.168.88.0/24", "192.168.200.0/24", "192.168.9.100/32", "192.168.201.0/24", "100.100.100.0/24"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("user routes = %v, want %v", got, want)
	}
	// explicit override
	u.Routes = []string{"10.1.0.0/16", "10.1.0.0/16"}
	if got := c.EffectiveUserRoutes(u); len(got) != 1 || got[0] != "10.1.0.0/16" {
		t.Fatalf("explicit user routes = %v", got)
	}
	// site routes exclude own LAN and include others + local + tunnel
	home := *c.SiteByName("home")
	sr := c.EffectiveSiteRoutes(home)
	joined := strings.Join(sr, ",")
	for _, want := range []string{"192.168.88.0/24", "192.168.9.100/32", "192.168.201.0/24", "100.100.100.0/24"} {
		if !strings.Contains(joined, want) {
			t.Errorf("site routes missing %s: %s", want, joined)
		}
	}
	if strings.Contains(joined, "192.168.200.0/24") {
		t.Errorf("site routes should exclude own LAN: %s", joined)
	}
	// server routes exclude local CIDRs
	if strings.Join(c.ServerRoutes(), ",") != "192.168.200.0/24,192.168.9.100/32,192.168.201.0/24" {
		t.Fatalf("server routes = %v", c.ServerRoutes())
	}
}

func TestSaveLoadRoundtrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yaml")
	c := sampleConfig()
	if err := Save(path, c); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("perm = %v, want 0600", fi.Mode().Perm())
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Sites) != 3 || len(loaded.Users) != 1 || loaded.Branding.Name != "CQ-LAN 校园" {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}
	// private key is never serialized
	loaded.VLESS.PrivateKey = "secret-should-not-persist"
	if err := Save(path, loaded); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "secret-should-not-persist") {
		t.Fatal("private key leaked into server.yaml")
	}
}

func TestExpiresAndActive(t *testing.T) {
	u := User{Name: "a"}
	if ok, _ := UserActive(u, time.Now()); !ok {
		t.Fatal("no expiry should be active")
	}
	u.Expires = "2020-01-01"
	if ok, why := UserActive(u, time.Now()); ok || why != "expired" {
		t.Fatalf("expected expired, got %v %q", ok, why)
	}
	u.Expires = "2999-12-31"
	if ok, _ := UserActive(u, time.Now()); !ok {
		t.Fatal("future expiry should be active")
	}
	u.Disabled = true
	if ok, why := UserActive(u, time.Now()); ok || why != "disabled" {
		t.Fatalf("expected disabled, got %v %q", ok, why)
	}
}

func TestRealityKeypairDerivation(t *testing.T) {
	priv, pub, err := NewRealityKeypair()
	if err != nil {
		t.Fatal(err)
	}
	got, err := RealityPublicKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	if got != pub {
		t.Fatalf("public key mismatch: %s vs %s", got, pub)
	}
	if len(priv) != 43 || len(pub) != 43 {
		t.Fatalf("unexpected key lengths %d/%d", len(priv), len(pub))
	}
}

func TestGenerateHelpers(t *testing.T) {
	if u := GenerateUUID(); len(u) != 36 || u[14] != '4' {
		t.Fatalf("bad uuid %s", u)
	}
	if tok := GenerateToken(); len(tok) != 32 {
		t.Fatalf("bad token len %d", len(tok))
	}
	if k := GenerateKeyHex(); len(k) != 64 {
		t.Fatalf("bad key len %d", len(k))
	}
}
