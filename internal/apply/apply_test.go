package apply

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/cqiot/cqlan/internal/config"
)

func applyConfig(t *testing.T) *config.Config {
	t.Helper()
	priv, pub, err := config.NewRealityKeypair()
	if err != nil {
		t.Fatal(err)
	}
	keyFile := t.TempDir() + "/reality.key"
	if err := os.WriteFile(keyFile, []byte(priv+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &config.Config{
		Version:    1,
		PublicHost: "vpn.example.com",
		TunnelCIDR: "100.100.100.0/24",
		TunnelIP:   "100.100.100.1",
		LocalCIDRs: []string{"192.168.88.0/24"},
		Rawgre:     config.RawgreConfig{Enabled: true, ExtraNAT: []string{"192.168.200.0/24"}},
		VLESS: config.VLESSConfig{
			Enabled:        true,
			Listen:         "0.0.0.0:443",
			PublicPort:     443,
			PrivateKeyFile: keyFile,
			PublicKey:      pub,
			ShortID:        "0123456789abcdef",
		},
		Users: []config.User{
			{Name: "alice", UUID: "11111111-2222-4333-8444-555555555555", Token: "tok-alice-0123456789abcdef"},
			{Name: "off", UUID: "21111111-2222-4333-8444-555555555555", Token: "tok-off-0123456789abcdef", Disabled: true},
		},
		Sites: []config.Site{
			{Name: "home", Kind: "site", TunnelIP: "100.100.100.10", KeyFile: "/etc/cqlan/keys/home.key", AllowLAN: true, LANCIDRs: []string{"192.168.200.0/24"}},
			{Name: "nas", Kind: "site", TunnelIP: "100.100.100.11", KeyFile: "/etc/cqlan/keys/nas.key", LANCIDRs: []string{"192.168.9.100/32"}},
			{Name: "disabled", Kind: "site", TunnelIP: "100.100.100.19", KeyFile: "/etc/cqlan/keys/d.key", Disabled: true, LANCIDRs: []string{"10.9.0.0/16"}},
		},
	}
	c.ApplyDefaults()
	return c
}

func TestRenderRawgrePeers(t *testing.T) {
	c := applyConfig(t)
	got := string(RenderRawgrePeers(c))
	for _, want := range []string{
		"home /etc/cqlan/keys/home.key 100.100.100.10/32,192.168.200.0/24",
		"nas /etc/cqlan/keys/nas.key 100.100.100.11/32,192.168.9.100/32",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "disabled") {
		t.Errorf("disabled site should be skipped:\n%s", got)
	}
}

func TestRenderUpScript(t *testing.T) {
	c := applyConfig(t)
	s := string(RenderUpScript(c))
	for _, want := range []string{
		"ip link set $IFACE mtu 1400 up",
		"ip addr replace 100.100.100.1/24 dev $IFACE",
		"sysctl -w net.ipv4.ip_forward=1",
		"ip route replace 192.168.200.0/24 dev $IFACE",
		"ip route replace 192.168.9.100/32 dev $IFACE",
		"nat -s 100.100.100.0/24 -o $WAN -j MASQUERADE",
		"nat -s 192.168.200.0/24 -o $WAN -j MASQUERADE",
		"fwd -s 100.100.100.0/24 -j ACCEPT",
		"fwd -s 192.168.200.0/24 -j ACCEPT",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	for _, forbid := range []string{"ip route replace 192.168.88", "nat -s 192.168.88", "fwd -s 192.168.88"} {
		if strings.Contains(s, forbid) {
			t.Errorf("local CIDR must not be routed/NATed into rawgre0 (%q):\n%s", forbid, s)
		}
	}
	if !strings.Contains(s, "nft add rule inet cqlan-fwd forward ip saddr 192.168.88.0/24 accept") {
		t.Errorf("nft fallback should accept local LAN forwarding: %s", s)
	}
	if strings.Contains(s, "10.9.0.0/16") {
		t.Errorf("disabled site LAN must not be routed:\n%s", s)
	}
}

func TestRenderDownScript(t *testing.T) {
	c := applyConfig(t)
	c.Rawgre.DownScript = "/tmp/down.sh"
	out := string(RenderDownScript(c))
	for _, want := range []string{
		"iptables -t nat -C POSTROUTING -s 100.100.100.0/24 -o $WAN -j MASQUERADE",
		"iptables -C FORWARD -s 192.168.200.0/24 -j ACCEPT",
		"ip route del 192.168.9.100/32 dev $IFACE",
		"ip link del $IFACE",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("down script missing %q://n%s", want, out)
		}
	}
	g, err := Generate(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.DownScript) == 0 {
		t.Fatal("Generate should render DownScript when rawgre.down_script is set")
	}
	c.Rawgre.DownScript = ""
	g, _ = Generate(c)
	if len(g.DownScript) != 0 {
		t.Fatal("Generate should skip DownScript when unset")
	}
}

func TestRenderSingBox(t *testing.T) {
	c := applyConfig(t)
	b, err := RenderSingBox(c)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Inbounds []struct {
			Type       string `json:"type"`
			Listen     string `json:"listen"`
			ListenPort int    `json:"listen_port"`
			Users      []struct {
				UUID string `json:"uuid"`
				Flow string `json:"flow"`
			} `json:"users"`
			TLS struct {
				ServerName string `json:"server_name"`
				Reality    struct {
					PrivateKey string   `json:"private_key"`
					ShortID    []string `json:"short_id"`
					Handshake  struct {
						Server string `json:"server"`
						Port   int    `json:"server_port"`
					} `json:"handshake"`
				} `json:"reality"`
			} `json:"tls"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Inbounds) != 1 {
		t.Fatalf("inbounds = %d", len(doc.Inbounds))
	}
	// Destination ACL: route rules allow only internal CIDRs, then reject everything else.
	var route struct {
		Rules []map[string]any `json:"rules"`
		Final string           `json:"final"`
	}
	if err := json.Unmarshal(b, &struct {
		Route *struct {
			Rules []map[string]any `json:"rules"`
			Final string           `json:"final"`
		} `json:"route"`
	}{Route: &route}); err != nil {
		t.Fatal(err)
	}
	if len(route.Rules) != 2 || route.Final != "direct" {
		t.Fatalf("unexpected route: %+v", route)
	}
	cidrs := route.Rules[0]["ip_cidr"].([]any)
	joined := ""
	for _, v := range cidrs {
		joined += v.(string) + ","
	}
	for _, want := range []string{"192.168.88.0/24", "192.168.200.0/24", "192.168.9.100/32", "100.100.100.0/24"} {
		if !strings.Contains(joined, want) {
			t.Errorf("ACL missing %s: %s", want, joined)
		}
	}
	if route.Rules[1]["action"] != "reject" {
		t.Fatalf("last rule should reject: %+v", route.Rules[1])
	}
	for _, v := range cidrs {
		if v.(string) == "10.9.0.0/16" {
			t.Fatal("disabled site LAN must not be in client ACL")
		}
	}
	in := doc.Inbounds[0]
	if in.Type != "vless" || in.ListenPort != 443 || in.Listen != "::" {
		t.Fatalf("inbound = %+v", in)
	}
	if len(in.Users) != 1 || in.Users[0].UUID != c.Users[0].UUID {
		t.Fatalf("disabled user should be excluded: %+v", in.Users)
	}
	if in.TLS.Reality.PrivateKey == "" || len(in.TLS.Reality.ShortID) != 1 || in.TLS.Reality.ShortID[0] != "0123456789abcdef" || in.TLS.Reality.Handshake.Port != 443 {
		t.Fatalf("reality = %+v", in.TLS.Reality)
	}
}

func TestRenderSingBoxAllowInternet(t *testing.T) {
	c := applyConfig(t)
	c.VLESS.AllowInternet = true
	b, err := RenderSingBox(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"action": "reject"`) || strings.Contains(string(b), `"rules"`) {
		t.Fatalf("allow_internet should not emit ACL rules: %s", b)
	}
}

func TestGenerateMissingKey(t *testing.T) {
	c := applyConfig(t)
	c.VLESS.PrivateKeyFile = "/nonexistent/reality.key"
	if _, err := Generate(c); err == nil {
		t.Fatal("expected error for missing private key")
	}
}
