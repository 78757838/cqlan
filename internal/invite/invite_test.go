package invite

import (
	"strings"
	"testing"

	"github.com/cqiot/cqlan/internal/config"
)

func testConfig() *config.Config {
	c := &config.Config{
		Version:    1,
		PublicHost: "vpn.example.com",
		TunnelCIDR: "100.100.100.0/24",
		TunnelIP:   "100.100.100.1",
		LocalCIDRs: []string{"192.168.88.0/24"},
		Rawgre:     config.RawgreConfig{MTU: 1400, Keepalive: "10s"},
		DNS:        config.DNSConfig{Direct: "223.5.5.5"},
		Sites: []config.Site{
			{Name: "home", Kind: "site", TunnelIP: "100.100.100.10", KeyFile: "/k/home.key", AllowLAN: true, LANCIDRs: []string{"192.168.200.0/24"}},
			{Name: "win", Kind: "windows", TunnelIP: "100.100.100.13", KeyFile: "/k/win.key", AllowLAN: true, LANCIDRs: []string{"192.168.22.0/24"}},
		},
	}
	c.ApplyDefaults()
	return c
}

func TestFromSiteAndLink(t *testing.T) {
	c := testConfig()
	key := strings.Repeat("ab", 32)
	inv := FromSite(c, *c.SiteByName("win"), key)
	if inv.TunnelIP != "100.100.100.13/24" || inv.HubTun != "100.100.100.1" {
		t.Fatalf("unexpected tunnel fields: %+v", inv)
	}
	if inv.Kind != "windows" || inv.AllowLAN != true || len(inv.LANCIDRs) != 1 || inv.LANCIDRs[0] != "192.168.22.0/24" {
		t.Fatalf("unexpected invite: %+v", inv)
	}
	if strings.Contains(strings.Join(inv.Routes, ","), "192.168.22.0/24") {
		t.Fatalf("routes must not contain own LAN: %v", inv.Routes)
	}
	for _, want := range []string{"192.168.88.0/24", "192.168.200.0/24", "100.100.100.0/24"} {
		if !strings.Contains(strings.Join(inv.Routes, ","), want) {
			t.Errorf("routes missing %s: %v", want, inv.Routes)
		}
	}
	link, err := inv.Link()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(link, LinkPrefix) {
		t.Fatalf("bad link prefix: %s", link)
	}
	got, err := ParseLink("  " + link + "/ \n")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != inv.Name || got.Key != inv.Key || got.TunnelIP != inv.TunnelIP || !got.AllowLAN {
		t.Fatalf("roundtrip mismatch: %+v vs %+v", got, inv)
	}
	// JSON round trip
	b, err := inv.MarshalJSONIndent()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseJSON(b); err != nil {
		t.Fatal(err)
	}
}

func TestInviteValidation(t *testing.T) {
	inv := Invite{Schema: Schema, Kind: "windows", Name: "x", Server: "h", Transport: "gre", TunnelIP: "100.100.100.13/24", HubTun: "100.100.100.1", Key: "zz"}
	if err := inv.Validate(); err == nil || !strings.Contains(err.Error(), "key must be 64 hex") {
		t.Fatalf("expected key error, got %v", err)
	}
	inv.Key = strings.Repeat("0", 64)
	inv.TunnelIP = "not-a-cidr"
	if err := inv.Validate(); err == nil || !strings.Contains(err.Error(), "tunnel_ip") {
		t.Fatalf("expected tunnel_ip error, got %v", err)
	}
	if _, err := ParseLink("https://example.com"); err == nil {
		t.Fatal("expected non-link error")
	}
}

func TestEmbedAndParse(t *testing.T) {
	c := testConfig()
	inv := FromSite(c, *c.SiteByName("win"), strings.Repeat("cd", 32))
	payload, _ := inv.MarshalJSONIndent()
	exe := []byte("MZ-fake-executable-" + strings.Repeat("x", 500))
	out, err := EmbedPayload(exe, payload)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := ParseEmbedded(out)
	if !ok {
		t.Fatal("embedded invite not detected")
	}
	if got.Name != "win" || got.Key != inv.Key {
		t.Fatalf("parsed mismatch: %+v", got)
	}
	// Plain exe has no invite.
	if _, ok := ParseEmbedded(exe); ok {
		t.Fatal("plain exe must not yield invite")
	}
	// Tampered payload must be rejected.
	bad := append([]byte{}, out...)
	bad[len(exe)+8+4+1] ^= 0xff
	if _, ok := ParseEmbedded(bad); ok {
		t.Fatal("tampered embed must be rejected")
	}
	// Oversized payload rejected.
	if _, err := EmbedPayload(exe, make([]byte, MaxPayload+1)); err == nil {
		t.Fatal("expected payload too large")
	}
}
