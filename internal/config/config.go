// Package config defines the cqlan server configuration (server.yaml) and
// helpers to load, validate, default and atomically persist it.
package config

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Default paths on the server host.
const (
	DefaultConfigPath = "/etc/cqlan/server.yaml"
	DefaultStatePath  = "/var/lib/cqlan/state.json"
)

// Config is the root of /etc/cqlan/server.yaml.
type Config struct {
	Version    int            `yaml:"version"`
	PublicHost string         `yaml:"public_host"`          // host/IP clients use to reach VLESS + rawgre
	PortalURL  string         `yaml:"portal_url"`           // base URL of the portal (for links, QR codes, downloads)
	TunnelCIDR string         `yaml:"tunnel_cidr"`          // default 100.100.100.0/24
	TunnelIP   string         `yaml:"tunnel_ip"`            // server tunnel address, default 100.100.100.1
	StatePath  string         `yaml:"state_path,omitempty"` // runtime state.json (default /var/lib/cqlan/state.json; OpenWrt: /etc/cqlan/state.json)
	LocalCIDRs []string       `yaml:"local_cidrs"`          // LANs directly attached to the server host (excluded from rawgre routes)
	Rawgre     RawgreConfig   `yaml:"rawgre"`
	VLESS      VLESSConfig    `yaml:"vless"`
	DNS        DNSConfig      `yaml:"dns"`
	Branding   BrandingConfig `yaml:"branding"`
	Portal     PortalConfig   `yaml:"portal"`
	Service    ServiceConfig  `yaml:"service,omitempty"`
	Users      []User         `yaml:"users"`
	Sites      []Site         `yaml:"sites"`
}

type RawgreConfig struct {
	Enabled    bool     `yaml:"enabled"`
	Iface      string   `yaml:"iface"`                 // default rawgre0
	SrcIf      string   `yaml:"srcif"`                 // default eth0
	PeersConf  string   `yaml:"peers_conf"`            // default /etc/rawgre-server.conf
	UpScript   string   `yaml:"up_script"`             // default /usr/local/bin/rawgre-up.sh
	DownScript string   `yaml:"down_script,omitempty"` // optional cleanup script (NAS packages)
	Keepalive  string   `yaml:"keepalive"`             // default 10s
	MTU        int      `yaml:"mtu"`                   // default 1400
	ExtraNAT   []string `yaml:"extra_nat,omitempty"`   // extra source CIDRs to MASQUERADE toward the WAN (legacy compat)
	AutoApply  *bool    `yaml:"auto_apply,omitempty"`  // restart rawgre automatically after site changes (default true)
}

// AutoApplyEnabled reports whether rawgre should be re-rendered/restarted automatically (default true).
func (r RawgreConfig) AutoApplyEnabled() bool { return r.AutoApply == nil || *r.AutoApply }

type VLESSConfig struct {
	Enabled         bool   `yaml:"enabled"`
	Listen          string `yaml:"listen"`           // default 0.0.0.0:443
	PublicPort      int    `yaml:"public_port"`      // default 443
	SNI             string `yaml:"sni"`              // default www.apple.com
	Fingerprint     string `yaml:"fingerprint"`      // default chrome
	Flow            string `yaml:"flow"`             // default xtls-rprx-vision
	PrivateKeyFile  string `yaml:"private_key_file"` // default /etc/cqlan/reality.key
	PrivateKey      string `yaml:"-"`                // runtime only (never persisted; loaded from PrivateKeyFile)
	PublicKey       string `yaml:"public_key"`
	ShortID         string `yaml:"short_id"`
	HandshakeServer string `yaml:"handshake_server"`         // default = SNI
	HandshakePort   int    `yaml:"handshake_port"`           // default 443
	ConfigPath      string `yaml:"config_path,omitempty"`    // managed sing-box config (default /etc/sing-box/config.json)
	AutoApply       *bool  `yaml:"auto_apply,omitempty"`     // restart sing-box automatically after user changes (default true)
	AllowInternet   bool   `yaml:"allow_internet,omitempty"` // allow clients to use this server as a general internet exit (default false)
}

// AutoApplyEnabled reports whether sing-box should be re-rendered/restarted automatically (default true).
func (v VLESSConfig) AutoApplyEnabled() bool { return v.AutoApply == nil || *v.AutoApply }

type DNSConfig struct {
	Direct string `yaml:"direct"` // default 223.5.5.5
}

type BrandingConfig struct {
	Name string `yaml:"name"`
	URL  string `yaml:"url"`
	FAQ  string `yaml:"faq"`
}

type PortalConfig struct {
	Listen         string       `yaml:"listen"`                    // default 0.0.0.0:8088
	DownloadsDir   string       `yaml:"downloads_dir"`             // optional static downloads directory
	Username       string       `yaml:"username,omitempty"`        // basic-auth user for public access (default admin)
	PasswordSHA256 string       `yaml:"password_sha256,omitempty"` // hex sha256 of portal password; empty = LAN/VPN only
	QuickLinks     []PortalLink `yaml:"quick_links,omitempty"`     // shortcuts shown on the portal
}

// PortalLink is a shortcut entry rendered on the portal.
type PortalLink struct {
	Name string `yaml:"name"`
	URL  string `yaml:"url"`
}

// ServiceConfig lets NAS / appliance packages plug a custom service controller
// (e.g. /usr/local/etc/cqlan-server/control). When Control is set, restarts
// invoke `<control> restart <unit>` instead of systemctl / /etc/init.d.
type ServiceConfig struct {
	Control string `yaml:"control,omitempty"`
}

type User struct {
	Name       string   `yaml:"name"`
	UUID       string   `yaml:"uuid"`
	Token      string   `yaml:"token"`
	Routes     []string `yaml:"routes,omitempty"`
	Expires    string   `yaml:"expires,omitempty"` // RFC3339 or YYYY-MM-DD; empty = never
	QuotaBytes int64    `yaml:"quota_bytes,omitempty"`
	Disabled   bool     `yaml:"disabled,omitempty"`
	Remark     string   `yaml:"remark,omitempty"`
}

type Site struct {
	Name      string   `yaml:"name"`
	Kind      string   `yaml:"kind"` // site | windows
	TunnelIP  string   `yaml:"tunnel_ip"`
	KeyFile   string   `yaml:"key_file"`
	AllowLAN  bool     `yaml:"allow_lan"`
	LANCIDRs  []string `yaml:"lan_cidrs,omitempty"`
	Routes    []string `yaml:"routes,omitempty"`
	Disabled  bool     `yaml:"disabled,omitempty"`
	Remark    string   `yaml:"remark,omitempty"`
	Token     string   `yaml:"token,omitempty"` // site route-sync token (also stored in state.json)
	IssuedAt  string   `yaml:"issued_at,omitempty"`
	IssuedFor string   `yaml:"issued_for,omitempty"`
}

// Load reads and defaults a config file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	c.ApplyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// ApplyDefaults fills empty fields with spec defaults.
func (c *Config) ApplyDefaults() {
	if c.Version == 0 {
		c.Version = 1
	}
	if c.TunnelCIDR == "" {
		c.TunnelCIDR = "100.100.100.0/24"
	}
	if c.TunnelIP == "" {
		c.TunnelIP = "100.100.100.1"
	}
	if c.Rawgre.Iface == "" {
		c.Rawgre.Iface = "rawgre0"
	}
	if c.Rawgre.SrcIf == "" {
		c.Rawgre.SrcIf = "eth0"
	}
	if c.Rawgre.PeersConf == "" {
		c.Rawgre.PeersConf = "/etc/rawgre-server.conf"
	}
	if c.Rawgre.UpScript == "" {
		c.Rawgre.UpScript = "/usr/local/bin/rawgre-up.sh"
	}
	if c.Rawgre.Keepalive == "" {
		c.Rawgre.Keepalive = "10s"
	}
	if c.Rawgre.MTU == 0 {
		c.Rawgre.MTU = 1400
	}
	if c.VLESS.Listen == "" {
		c.VLESS.Listen = "0.0.0.0:443"
	}
	if c.VLESS.PublicPort == 0 {
		c.VLESS.PublicPort = 443
	}
	if c.VLESS.SNI == "" {
		c.VLESS.SNI = "www.apple.com"
	}
	if c.VLESS.Fingerprint == "" {
		c.VLESS.Fingerprint = "chrome"
	}
	if c.VLESS.Flow == "" {
		c.VLESS.Flow = "xtls-rprx-vision"
	}
	if c.VLESS.PrivateKeyFile == "" {
		c.VLESS.PrivateKeyFile = "/etc/cqlan/reality.key"
	}
	if c.VLESS.HandshakeServer == "" {
		c.VLESS.HandshakeServer = c.VLESS.SNI
	}
	if c.VLESS.HandshakePort == 0 {
		c.VLESS.HandshakePort = 443
	}
	if c.VLESS.ConfigPath == "" {
		c.VLESS.ConfigPath = "/etc/sing-box/config.json"
	}
	if c.DNS.Direct == "" {
		c.DNS.Direct = "223.5.5.5"
	}
	if c.Branding.Name == "" {
		c.Branding.Name = "CQ-LAN"
	}
	if c.Portal.Listen == "" {
		c.Portal.Listen = "0.0.0.0:8088"
	}
	if c.Portal.Username == "" {
		c.Portal.Username = "admin"
	}
	if c.Portal.DownloadsDir == "" {
		c.Portal.DownloadsDir = "/var/lib/cqlan/downloads"
	}
	for i := range c.Sites {
		if c.Sites[i].Kind == "" {
			c.Sites[i].Kind = "site"
		}
	}
}

// Save writes the config atomically with 0600 permissions.
func Save(path string, c *Config) error {
	c.ApplyDefaults()
	if err := c.Validate(); err != nil {
		return err
	}
	b, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, b, 0o600)
}

// WriteFileAtomic writes data to a temp file in the same dir and renames it.
func WriteFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// Validate checks structural invariants of the config.
func (c *Config) Validate() error {
	var errs []string
	if c.Version != 1 {
		errs = append(errs, fmt.Sprintf("version: unsupported %d (want 1)", c.Version))
	}
	if c.PublicHost == "" {
		errs = append(errs, "public_host is required")
	}
	_, tn, err := net.ParseCIDR(c.TunnelCIDR)
	if err != nil || tn.IP.To4() == nil {
		errs = append(errs, "tunnel_cidr: must be an IPv4 CIDR")
	}
	if ip := net.ParseIP(c.TunnelIP); ip == nil || ip.To4() == nil {
		errs = append(errs, "tunnel_ip: must be an IPv4 address")
	} else if tn != nil && !tn.Contains(ip) {
		errs = append(errs, "tunnel_ip: not inside tunnel_cidr")
	}
	for _, cidr := range c.LocalCIDRs {
		if !isCIDR(cidr) {
			errs = append(errs, "local_cidrs: invalid CIDR "+cidr)
		}
	}
	if c.VLESS.Enabled {
		if c.VLESS.PublicPort < 1 || c.VLESS.PublicPort > 65535 {
			errs = append(errs, "vless.public_port: out of range")
		}
		if c.VLESS.PublicKey == "" || c.VLESS.ShortID == "" {
			errs = append(errs, "vless: public_key and short_id are required (run `cqlan server init` or migrate)")
		}
		if _, err := net.ResolveTCPAddr("tcp", c.VLESS.Listen); err != nil {
			errs = append(errs, "vless.listen: invalid address")
		}
	}
	seenUser := map[string]bool{}
	seenToken := map[string]bool{}
	for _, u := range c.Users {
		switch {
		case u.Name == "":
			errs = append(errs, "users: empty name")
		case seenUser[u.Name]:
			errs = append(errs, "users: duplicate name "+u.Name)
		case !isUUID(u.UUID):
			errs = append(errs, "users."+u.Name+": invalid uuid")
		case len(u.Token) < 16 || strings.ContainsAny(u.Token, " \t\r\n/?&#"):
			errs = append(errs, "users."+u.Name+": invalid token")
		case seenToken[u.Token]:
			errs = append(errs, "users."+u.Name+": duplicate token")
		}
		seenUser[u.Name] = true
		seenToken[u.Token] = true
		for _, r := range u.Routes {
			if !isCIDR(r) {
				errs = append(errs, "users."+u.Name+": invalid route "+r)
			}
		}
		if u.Expires != "" {
			if _, err := ParseExpires(u.Expires); err != nil {
				errs = append(errs, "users."+u.Name+": bad expires: "+err.Error())
			}
		}
		if u.QuotaBytes < 0 {
			errs = append(errs, "users."+u.Name+": quota_bytes must be >= 0")
		}
	}
	seenSite := map[string]bool{}
	seenIP := map[string]bool{c.TunnelIP: true}
	for _, s := range c.Sites {
		switch {
		case s.Name == "":
			errs = append(errs, "sites: empty name")
		case seenSite[s.Name]:
			errs = append(errs, "sites: duplicate name "+s.Name)
		case s.Kind != "site" && s.Kind != "windows":
			errs = append(errs, "sites."+s.Name+": kind must be site or windows")
		}
		if ip := net.ParseIP(s.TunnelIP); ip == nil || ip.To4() == nil {
			errs = append(errs, "sites."+s.Name+": invalid tunnel_ip")
		} else {
			if tn != nil && !tn.Contains(ip) {
				errs = append(errs, "sites."+s.Name+": tunnel_ip outside tunnel_cidr")
			}
			if seenIP[s.TunnelIP] {
				errs = append(errs, "sites."+s.Name+": tunnel_ip "+s.TunnelIP+" already in use")
			}
			seenIP[s.TunnelIP] = true
		}
		if s.KeyFile == "" {
			errs = append(errs, "sites."+s.Name+": key_file is required")
		}
		for _, r := range s.LANCIDRs {
			if !isCIDR(r) {
				errs = append(errs, "sites."+s.Name+": invalid lan_cidr "+r)
			}
		}
		for _, r := range s.Routes {
			if !isCIDR(r) {
				errs = append(errs, "sites."+s.Name+": invalid route "+r)
			}
		}
		seenSite[s.Name] = true
	}
	if len(errs) > 0 {
		return errors.New("config invalid:\n  - " + strings.Join(errs, "\n  - "))
	}
	return nil
}

// ParseExpires accepts YYYY-MM-DD (end of day local time) or RFC3339.
func ParseExpires(s string) (time.Time, error) {
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t.Add(24*time.Hour - time.Second), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, errors.New("want YYYY-MM-DD or RFC3339")
}

// UserActive reports whether the user is currently allowed to use the subscription.
func UserActive(u User, now time.Time) (bool, string) {
	if u.Disabled {
		return false, "disabled"
	}
	if u.Expires != "" {
		t, err := ParseExpires(u.Expires)
		if err != nil || now.After(t) {
			return false, "expired"
		}
	}
	return true, ""
}

// EffectiveUserRoutes returns the split-tunnel CIDR list for a user:
// explicit user routes if set, otherwise local CIDRs + all enabled site LAN CIDRs + tunnel CIDR.
func (c *Config) EffectiveUserRoutes(u User) []string {
	if len(u.Routes) > 0 {
		return DedupCIDRs(u.Routes)
	}
	var out []string
	out = append(out, c.LocalCIDRs...)
	for _, s := range c.Sites {
		if s.Disabled {
			continue
		}
		out = append(out, s.LANCIDRs...)
	}
	out = append(out, c.TunnelCIDR)
	return DedupCIDRs(out)
}

// EffectiveSiteRoutes returns the remote CIDRs a site should route into the tunnel:
// explicit site routes if set, otherwise all registered LANs (local + other sites) + tunnel CIDR minus its own LANs.
func (c *Config) EffectiveSiteRoutes(s Site) []string {
	if len(s.Routes) > 0 {
		return DedupCIDRs(s.Routes)
	}
	own := map[string]bool{}
	for _, r := range s.LANCIDRs {
		own[normalizeCIDR(r)] = true
	}
	var out []string
	for _, r := range append(append([]string{}, c.LocalCIDRs...), c.TunnelCIDR) {
		if !own[normalizeCIDR(r)] {
			out = append(out, r)
		}
	}
	for _, o := range c.Sites {
		if o.Disabled || o.Name == s.Name {
			continue
		}
		for _, r := range o.LANCIDRs {
			if !own[normalizeCIDR(r)] {
				out = append(out, r)
			}
		}
	}
	return DedupCIDRs(out)
}

// ServerRoutes returns the routes the server must install on its rawgre interface:
// every enabled site's LAN CIDRs (each /32 or network), excluding CIDRs directly attached to the server.
func (c *Config) ServerRoutes() []string {
	local := map[string]bool{}
	for _, r := range c.LocalCIDRs {
		local[normalizeCIDR(r)] = true
	}
	var out []string
	for _, s := range c.Sites {
		if s.Disabled {
			continue
		}
		for _, r := range s.LANCIDRs {
			if !local[normalizeCIDR(r)] {
				out = append(out, r)
			}
		}
	}
	return DedupCIDRs(out)
}

// NextTunnelIP returns the next free tunnel address starting from .10 (skipping .1-.9 and any used).
func (c *Config) NextTunnelIP() (string, error) {
	ip, ipnet, err := net.ParseCIDR(c.TunnelCIDR)
	if err != nil {
		return "", err
	}
	base := ip.To4()
	if base == nil {
		return "", errors.New("tunnel_cidr must be IPv4")
	}
	used := map[string]bool{c.TunnelIP: true}
	for _, s := range c.Sites {
		used[s.TunnelIP] = true
	}
	ones, bits := ipnet.Mask.Size()
	if bits != 32 || ones > 30 {
		return "", errors.New("tunnel_cidr too small")
	}
	network := ipnet.IP.To4()
	start := 10
	maxHosts := (1 << (32 - ones)) - 2
	for h := start; h <= maxHosts; h++ {
		cand := net.IPv4(network[0], network[1], network[2], byte(int(network[3])+h))
		if !ipnet.Contains(cand) {
			break
		}
		if !used[cand.String()] {
			return cand.String(), nil
		}
	}
	return "", errors.New("no free tunnel IP in " + c.TunnelCIDR)
}

// SiteByName returns a pointer to the named site or nil.
func (c *Config) SiteByName(name string) *Site {
	for i := range c.Sites {
		if c.Sites[i].Name == name {
			return &c.Sites[i]
		}
	}
	return nil
}

// UserByName returns a pointer to the named user or nil.
func (c *Config) UserByName(name string) *User {
	for i := range c.Users {
		if c.Users[i].Name == name {
			return &c.Users[i]
		}
	}
	return nil
}

// UserByToken returns a pointer to the user owning token or nil.
func (c *Config) UserByToken(token string) *User {
	for i := range c.Users {
		if c.Users[i].Token == token {
			return &c.Users[i]
		}
	}
	return nil
}

// DedupCIDRs removes duplicates while preserving order (canonicalizing network form).
func DedupCIDRs(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range in {
		n := normalizeCIDR(r)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

func normalizeCIDR(s string) string {
	ip, n, err := net.ParseCIDR(strings.TrimSpace(s))
	if err != nil {
		return ""
	}
	_ = ip
	return n.String()
}

func isCIDR(s string) bool {
	ip, n, err := net.ParseCIDR(s)
	if err != nil || ip.To4() == nil {
		return false
	}
	ones, bits := n.Mask.Size()
	return bits == 32 && ones >= 8 && ones <= 32
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, ch := range s {
		switch i {
		case 8, 13, 18, 23:
			if ch != '-' {
				return false
			}
		default:
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
				return false
			}
		}
	}
	return true
}

// GenerateUUID returns a random RFC 4122 v4 UUID.
func GenerateUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// GenerateToken returns a 32 char URL-safe random token.
func GenerateToken() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// GenerateKeyHex returns a 64 hex char (32 bytes) pre-shared key.
func GenerateKeyHex() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// NewRealityKeypair returns (privateKeyBase64, publicKeyBase64) using X25519.
func NewRealityKeypair() (string, string, error) {
	priv, err := ecdhX25519()
	if err != nil {
		return "", "", err
	}
	return priv[0], priv[1], nil
}

// ValidateTunnelIP checks that ip is a valid, unused IPv4 address inside tunnel_cidr.
func ValidateTunnelIP(c *Config, ip string) (string, error) {
	parsed := net.ParseIP(ip)
	if parsed == nil || parsed.To4() == nil {
		return "", errors.New("tunnel_ip must be an IPv4 address")
	}
	_, tn, err := net.ParseCIDR(c.TunnelCIDR)
	if err != nil || !tn.Contains(parsed) {
		return "", errors.New("tunnel_ip is outside tunnel_cidr")
	}
	if parsed.String() == c.TunnelIP {
		return "", errors.New("tunnel_ip conflicts with the server address")
	}
	for _, s := range c.Sites {
		if s.TunnelIP == parsed.String() {
			return "", errors.New("tunnel_ip already used by site " + s.Name)
		}
	}
	return parsed.String(), nil
}

// HashPassword returns the hex sha256 digest used for portal basic auth.
func HashPassword(pw string) string {
	sum := sha256.Sum256([]byte(pw))
	return hex.EncodeToString(sum[:])
}

// ClientAllowedCIDRs returns the destinations VLESS clients may reach through
// this server when vless.allow_internet is false: local LANs, all enabled site
// LANs, and the tunnel subnet itself.
func (c *Config) ClientAllowedCIDRs() []string {
	var out []string
	out = append(out, c.LocalCIDRs...)
	for _, s := range c.Sites {
		if s.Disabled {
			continue
		}
		out = append(out, s.LANCIDRs...)
	}
	out = append(out, c.TunnelCIDR)
	return DedupCIDRs(out)
}
