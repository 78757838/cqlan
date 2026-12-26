package legacy

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cqiot/cqlan/internal/config"
)

func writeLegacyFixture(t *testing.T) (rawgrePath, singboxPath, key string) {
	t.Helper()
	dir := t.TempDir()
	rawgrePath = filepath.Join(dir, "rawgre-server.conf")
	conf := "# comment\nhome    /etc/rawgre.key     100.100.100.10/32,192.168.200.0/24\nnas /etc/rawgre-nas.key 100.100.100.11/32,192.168.9.100/32\nfnos /etc/rawgre-site-fnos.key 100.100.100.12/32,192.168.201.0/24\n"
	if err := os.WriteFile(rawgrePath, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	priv, _, err := config.NewRealityKeypair()
	if err != nil {
		t.Fatal(err)
	}
	key = priv
	doc := map[string]any{
		"inbounds": []any{map[string]any{
			"type":        "vless",
			"listen":      "::",
			"listen_port": 443,
			"users":       []any{map[string]any{"uuid": "11111111-2222-4333-8444-555555555555", "flow": "xtls-rprx-vision"}},
			"tls": map[string]any{
				"enabled":     true,
				"server_name": "www.apple.com",
				"reality": map[string]any{
					"enabled":     true,
					"private_key": priv,
					"short_id":    []string{"0123456789abcdef"},
					"handshake":   map[string]any{"server": "www.apple.com", "server_port": 443},
				},
			},
		}},
	}
	b, _ := json.Marshal(doc)
	singboxPath = filepath.Join(dir, "config.json")
	if err := os.WriteFile(singboxPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return
}

func TestParseRawgrePeers(t *testing.T) {
	p, _, _ := writeLegacyFixture(t)
	peers, err := ParseRawgrePeers(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(peers) != 3 || peers[0].Name != "home" || peers[0].KeyFile != "/etc/rawgre.key" || len(peers[0].Dest) != 2 {
		t.Fatalf("unexpected peers: %+v", peers)
	}
}

func TestParseSingBox(t *testing.T) {
	_, sb, key := writeLegacyFixture(t)
	in, err := ParseSingBox(sb)
	if err != nil {
		t.Fatal(err)
	}
	if in.ListenPort != 443 || in.SNI != "www.apple.com" || in.UUID != "11111111-2222-4333-8444-555555555555" || in.ShortID != "0123456789abcdef" {
		t.Fatalf("unexpected inbound: %+v", in)
	}
	pub, err := config.RealityPublicKey(key)
	if err != nil || len(pub) == 0 {
		t.Fatalf("derive pub: %v", err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(pub)
	if len(raw) != 32 {
		t.Fatalf("pubkey decoded length = %d", len(raw))
	}
}

func TestMigrate(t *testing.T) {
	rawgrePath, sbPath, key := writeLegacyFixture(t)
	dir := t.TempDir()
	keyDir := filepath.Join(dir, "keys")
	c, err := Migrate(MigrateOptions{
		RawgreConf:  rawgrePath,
		SingboxConf: sbPath,
		PublicHost:  "198712161.xyz",
		PortalURL:   "http://192.168.88.61:8088",
		LocalCIDRs:  []string{"192.168.88.0/24"},
		BrandName:   "CQ-LAN",
		AdminUser:   "admin",
		KeyDir:      keyDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(c.Sites) != 3 {
		t.Fatalf("sites = %d", len(c.Sites))
	}
	home := c.SiteByName("home")
	if home.TunnelIP != "100.100.100.10" || len(home.LANCIDRs) != 1 || home.LANCIDRs[0] != "192.168.200.0/24" {
		t.Fatalf("home site: %+v", home)
	}
	if home.KeyFile != keyDir+"/home.key" {
		t.Fatalf("home key path = %s", home.KeyFile)
	}
	if len(c.Users) != 1 || c.Users[0].Name != "admin" || c.Users[0].UUID != "11111111-2222-4333-8444-555555555555" || len(c.Users[0].Token) != 32 {
		t.Fatalf("users: %+v", c.Users)
	}
	if c.VLESS.PublicKey == "" || c.VLESS.ShortID != "0123456789abcdef" || c.VLESS.PublicPort != 443 || c.VLESS.Flow != "xtls-rprx-vision" {
		t.Fatalf("vless: %+v", c.VLESS)
	}
	if c.VLESS.PrivateKey != key {
		t.Fatal("private key not carried for writing to reality.key")
	}
	if c.VLESS.PrivateKeyFile != keyDir+"/reality.key" {
		t.Fatalf("private key path = %s", c.VLESS.PrivateKeyFile)
	}
	if !strings.Contains(strings.Join(c.ServerRoutes(), ","), "192.168.201.0/24") {
		t.Fatalf("server routes: %v", c.ServerRoutes())
	}
}
