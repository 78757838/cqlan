package sub

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cqiot/cqlan/internal/config"
)

func sbConfig() *config.Config {
	c := &config.Config{
		Version:    1,
		PublicHost: "vpn.example.com",
		PortalURL:  "http://192.168.88.61:8088",
		TunnelCIDR: "100.100.100.0/24",
		TunnelIP:   "100.100.100.1",
		LocalCIDRs: []string{"192.168.88.0/24"},
		VLESS: config.VLESSConfig{
			Enabled:     true,
			PublicPort:  18443,
			SNI:         "www.apple.com",
			Fingerprint: "chrome",
			Flow:        "xtls-rprx-vision",
			PublicKey:   "pubkey",
			ShortID:     "0123456789abcdef",
		},
		Branding: config.BrandingConfig{Name: "CQ-LAN 校园", URL: "https://cqiot.cc", FAQ: "https://cqiot.cc/faq"},
		DNS:      config.DNSConfig{Direct: "223.5.5.5"},
		Users: []config.User{
			{Name: "alice", UUID: "11111111-2222-4333-8444-555555555555", Token: "tok-alice-0123456789abcdef", QuotaBytes: 1 << 30},
			{Name: "bob", UUID: "21111111-2222-4333-8444-555555555555", Token: "tok-bob-0123456789abcdef", Expires: "2020-01-01"},
		},
		Sites: []config.Site{
			{Name: "home", Kind: "site", TunnelIP: "100.100.100.10", KeyFile: "/k/h", AllowLAN: true, LANCIDRs: []string{"192.168.200.0/24"}},
		},
	}
	c.ApplyDefaults()
	return c
}

func TestBuildSingBox(t *testing.T) {
	c := sbConfig()
	body, err := MarshalSingBox(c, c.Users[0])
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Inbounds  []map[string]any `json:"inbounds"`
		Outbounds []map[string]any `json:"outbounds"`
		Route     struct {
			Final string `json:"final"`
			Rules []struct {
				IPCIDR   []string `json:"ip_cidr"`
				Outbound string   `json:"outbound"`
			} `json:"rules"`
		} `json:"route"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Inbounds) != 1 || doc.Inbounds[0]["type"] != "tun" || doc.Inbounds[0]["interface_name"] != "CQ-LAN" {
		t.Fatalf("unexpected inbound: %+v", doc.Inbounds)
	}
	if len(doc.Outbounds) != 2 {
		t.Fatalf("want 2 outbounds, got %d", len(doc.Outbounds))
	}
	proxy := doc.Outbounds[0]
	if proxy["type"] != "vless" || proxy["server"] != "vpn.example.com" || proxy["server_port"].(float64) != 18443 || proxy["uuid"] != c.Users[0].UUID {
		t.Fatalf("unexpected proxy outbound: %+v", proxy)
	}
	tls := proxy["tls"].(map[string]any)
	reality := tls["reality"].(map[string]any)
	if reality["public_key"] != "pubkey" || reality["short_id"] != "0123456789abcdef" || tls["server_name"] != "www.apple.com" {
		t.Fatalf("unexpected tls: %+v", tls)
	}
	if doc.Route.Final != "direct" || len(doc.Route.Rules) != 1 || doc.Route.Rules[0].Outbound != "proxy" {
		t.Fatalf("unexpected route: %+v", doc.Route)
	}
	joined := strings.Join(doc.Route.Rules[0].IPCIDR, ",")
	for _, want := range []string{"192.168.88.0/24", "192.168.200.0/24", "100.100.100.0/24"} {
		if !strings.Contains(joined, want) {
			t.Errorf("rule missing %s: %s", want, joined)
		}
	}
}

func TestHeadersAndURLs(t *testing.T) {
	c := sbConfig()
	u := c.Users[0]
	h := http.Header{}
	WriteHeaders(h, c, u, 12345)
	if got, _ := url.QueryUnescape(h.Get("isp-name")); got != "CQ-LAN 校园" {
		t.Fatalf("isp-name = %q", h.Get("isp-name"))
	}
	if h.Get("isp-url") != "https://cqiot.cc" || h.Get("isp-faq") != "https://cqiot.cc/faq" {
		t.Fatalf("brand headers: %v", h)
	}
	if got := h.Get("Subscription-Userinfo"); !strings.Contains(got, "upload=12345") || !strings.Contains(got, "total=1073741824") {
		t.Fatalf("userinfo = %q", got)
	}
	exp := h.Get("Subscription-Userinfo")
	if !strings.Contains(exp, "expire=0") {
		t.Fatalf("expire should be 0 for non-expiring user: %q", exp)
	}
	// expired user carries a unix expire stamp
	h2 := http.Header{}
	WriteHeaders(h2, c, c.Users[1], 0)
	if strings.Contains(h2.Get("Subscription-Userinfo"), "expire=0") {
		t.Fatalf("expected expire timestamp, got %q", h2.Get("Subscription-Userinfo"))
	}
	inst := InstallURL(c.PortalURL, c, u)
	if !strings.HasPrefix(inst, "karing://install-config?") {
		t.Fatalf("install url = %s", inst)
	}
	parsed, err := url.Parse(inst)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Query().Get("url") != "http://192.168.88.61:8088/sub/"+u.Token {
		t.Fatalf("install url param = %q", parsed.Query().Get("url"))
	}
	if parsed.Query().Get("name") != "CQ-LAN 校园 - alice" {
		t.Fatalf("install name = %q", parsed.Query().Get("name"))
	}
}

func TestQuotaAndFormatting(t *testing.T) {
	if QuotaExceeded(config.User{QuotaBytes: 100}, 99) || !QuotaExceeded(config.User{QuotaBytes: 100}, 100) {
		t.Fatal("quota boundary wrong")
	}
	if QuotaExceeded(config.User{QuotaBytes: 0}, 1<<40) {
		t.Fatal("zero quota must be unlimited")
	}
	if FormatBytes(1536) != "1.5 KiB" {
		t.Fatalf("FormatBytes = %s", FormatBytes(1536))
	}
	if ExpiresText(config.User{Expires: "2020-01-01"}) == "" || ExpiresText(config.User{}) != "长期有效" {
		t.Fatal("ExpiresText unexpected")
	}
	_ = time.Now()
}
