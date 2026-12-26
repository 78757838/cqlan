//go:build windows

// Package winclient implements the CQ-LAN Windows gateway client: GRE/47 raw
// socket + AES-256-GCM tunnel over a Wintun adapter, device activation, route
// sync, WinNAT-based LAN sharing and a local status/config web page.
package winclient

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cqiot/cqlan/internal/invite"
)

// Version is stamped by the release build.
var Version = "0.9.0-dev"

const (
	DefaultIfaceName = "CQ-LAN"
	DefaultWebListen = "127.0.0.1:8099"
	DefaultMTU       = 1400
	DefaultKeepalive = "10s"
)

// WebConfig controls the local status/config page.
type WebConfig struct {
	Listen   string `json:"listen"`
	Password string `json:"password,omitempty"`
}

// Config mirrors the gateway config schema used by cqgw (fields are compatible).
type Config struct {
	Version   int      `json:"version"`
	Name      string   `json:"name"`
	Server    string   `json:"server"`
	Key       string   `json:"key"`
	TunnelIP  string   `json:"tunnel_ip"`
	HubTun    string   `json:"hub_tun,omitempty"`
	Routes    []string `json:"routes"`
	RoutesURL string   `json:"routes_url,omitempty"`

	ActivationURL   string `json:"activation_url,omitempty"`
	ActivationToken string `json:"activation_token,omitempty"`

	AllowLAN    bool     `json:"allow_lan"`
	LANCIDRs    []string `json:"lan_cidrs"`
	DNSResolver string   `json:"dns_resolver,omitempty"`
	MTU         int      `json:"mtu"`
	Keepalive   string   `json:"keepalive"`

	Iface        string    `json:"iface,omitempty"`
	SrcIf        string    `json:"srcif,omitempty"`
	LANIf        string    `json:"lan_if,omitempty"`
	LANIP        string    `json:"lan_ip,omitempty"`
	ProbeTargets []string  `json:"probe_targets,omitempty"`
	Web          WebConfig `json:"web"`
	DeviceKey    string    `json:"device_key,omitempty"`
}

func (c *Config) ApplyDefaults() {
	if c.Version == 0 {
		c.Version = 1
	}
	if c.Iface == "" {
		c.Iface = DefaultIfaceName
	}
	if c.MTU == 0 {
		c.MTU = DefaultMTU
	}
	if c.Keepalive == "" {
		c.Keepalive = DefaultKeepalive
	}
	if c.Web.Listen == "" {
		c.Web.Listen = DefaultWebListen
	}
	if c.Name == "" {
		c.Name = "windows"
	}
}

func CanonCIDR(s string) (string, error) {
	s = strings.TrimSpace(s)
	ip, nw, err := net.ParseCIDR(s)
	if err != nil || ip.To4() == nil {
		return "", fmt.Errorf("invalid IPv4 CIDR %q", s)
	}
	ones, _ := nw.Mask.Size()
	if ones == 32 {
		return ip.To4().String() + "/32", nil
	}
	return nw.IP.String() + fmt.Sprintf("/%d", ones), nil
}

func canonList(in []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' }) {
			if strings.TrimSpace(part) == "" {
				continue
			}
			c, err := CanonCIDR(part)
			if err != nil {
				return nil, err
			}
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	return out, nil
}

func (c *Config) TunnelCIDR() string {
	_, nw, err := net.ParseCIDR(c.TunnelIP)
	if err != nil {
		return ""
	}
	return nw.String()
}

func (c *Config) TunnelAddr() string {
	ip, _, err := net.ParseCIDR(c.TunnelIP)
	if err != nil {
		return ""
	}
	return ip.String()
}

func isHexKey(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (c *Config) Validate() error {
	c.ApplyDefaults()
	var errs []string
	if c.Server == "" {
		errs = append(errs, "server is required")
	}
	if !isHexKey(c.Key) {
		errs = append(errs, "key must be 64 hex characters")
	}
	if _, _, err := net.ParseCIDR(c.TunnelIP); err != nil {
		errs = append(errs, "tunnel_ip must be IPv4/CIDR")
	}
	if rs, err := canonList(c.Routes); err != nil {
		errs = append(errs, "routes: "+err.Error())
	} else {
		c.Routes = rs
	}
	if ls, err := canonList(c.LANCIDRs); err != nil {
		errs = append(errs, "lan_cidrs: "+err.Error())
	} else {
		c.LANCIDRs = ls
	}
	if c.AllowLAN && len(c.LANCIDRs) == 0 {
		errs = append(errs, "allow_lan requires at least one lan_cidrs entry")
	}
	if c.MTU < 1280 || c.MTU > 1500 {
		errs = append(errs, "mtu must be 1280..1500")
	}
	if d, err := time.ParseDuration(c.Keepalive); err != nil || d <= 0 {
		errs = append(errs, "keepalive must be a positive duration")
	}
	if c.ActivationURL != "" || c.ActivationToken != "" {
		if len(c.ActivationToken) < 16 {
			errs = append(errs, "activation_token invalid")
		}
		if !strings.HasPrefix(c.ActivationURL, "http://") && !strings.HasPrefix(c.ActivationURL, "https://") {
			errs = append(errs, "activation_url must be http(s)")
		}
	}
	if len(errs) > 0 {
		return errors.New("invalid config: " + strings.Join(errs, "; "))
	}
	c.Key = strings.ToLower(c.Key)
	return nil
}

// Paths holds derived runtime file locations.
type Paths struct {
	Dir         string
	ConfigPath  string
	KeyFile     string
	DeviceKey   string
	Marker      string
	RoutesState string
	StatusFile  string
	PIDFile     string
	LogFile     string
	WintunDLL   string
}

func DefaultDir() string {
	if p := os.Getenv("CQ_LAN_DIR"); p != "" {
		return p
	}
	pd := os.Getenv("ProgramData")
	if pd == "" {
		pd = `C:\ProgramData`
	}
	return filepath.Join(pd, "CQ-LAN")
}

func DefaultConfigPath() string {
	if p := os.Getenv("CQLANWIN_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(DefaultDir(), "config.json")
}

func PathsFor(cfgPath string, c *Config) Paths {
	dir := filepath.Dir(cfgPath)
	dev := ""
	if c != nil {
		dev = c.DeviceKey
	}
	if dev == "" {
		dev = filepath.Join(dir, "device.key")
	}
	return Paths{
		Dir:         dir,
		ConfigPath:  cfgPath,
		KeyFile:     filepath.Join(dir, "rawgre.key"),
		DeviceKey:   dev,
		Marker:      dev + ".activated",
		RoutesState: filepath.Join(dir, "routes.state.json"),
		StatusFile:  filepath.Join(dir, "status.json"),
		PIDFile:     filepath.Join(dir, "cqgw.pid"),
		LogFile:     filepath.Join(dir, "gateway.log"),
		WintunDLL:   filepath.Join(dir, "wintun.dll"),
	}
}

func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func SaveConfig(path string, c *Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ImportInvite builds a Config from an invite and persists it along with the
// PSK file. An activation token resets the activation marker for re-binding.
func ImportInvite(cfgPath string, inv invite.Invite) (*Config, *Paths, error) {
	if err := inv.Validate(); err != nil {
		return nil, nil, err
	}
	var base *Config
	if old, err := LoadConfig(cfgPath); err == nil {
		base = old
	}
	c := &Config{
		Version:         1,
		Name:            inv.Name,
		Server:          inv.Server,
		Key:             inv.Key,
		TunnelIP:        inv.TunnelIP,
		HubTun:          inv.HubTun,
		Routes:          append([]string{}, inv.Routes...),
		RoutesURL:       inv.RoutesURL,
		ActivationURL:   inv.ActivationURL,
		ActivationToken: inv.ActivationToken,
		AllowLAN:        inv.AllowLAN,
		LANCIDRs:        append([]string{}, inv.LANCIDRs...),
		DNSResolver:     inv.DNSResolver,
		MTU:             inv.MTU,
		Keepalive:       inv.Keepalive,
		Iface:           DefaultIfaceName,
		Web:             WebConfig{Listen: DefaultWebListen},
	}
	if base != nil {
		c.Iface = base.Iface
		c.SrcIf = base.SrcIf
		c.LANIf = base.LANIf
		c.LANIP = base.LANIP
		c.Web = base.Web
		c.DeviceKey = base.DeviceKey
		if len(base.ProbeTargets) > 0 {
			c.ProbeTargets = base.ProbeTargets
		}
		if base.HubTun != "" && c.HubTun == "" {
			c.HubTun = base.HubTun
		}
	}
	c.ApplyDefaults()
	if len(c.ProbeTargets) == 0 && c.HubTun != "" {
		c.ProbeTargets = []string{c.HubTun}
	}
	if err := SaveConfig(cfgPath, c); err != nil {
		return nil, nil, err
	}
	p := PathsFor(cfgPath, c)
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return nil, nil, err
	}
	if err := os.WriteFile(p.KeyFile, []byte(c.Key+"\n"), 0o600); err != nil {
		return nil, nil, err
	}
	if c.ActivationToken != "" {
		_ = os.Remove(p.Marker)
	}
	return c, &p, nil
}

// ParseInviteArg accepts a cqlan:// link, a .cqlan file path or a path to a
// file containing a cqlan:// link.
func ParseInviteArg(v string) (invite.Invite, error) {
	s := strings.TrimSpace(v)
	if strings.HasPrefix(s, invite.LinkPrefix) {
		return invite.ParseLink(s)
	}
	b, err := os.ReadFile(v)
	if err != nil {
		return invite.Invite{}, err
	}
	t := strings.TrimSpace(string(b))
	if strings.HasPrefix(t, invite.LinkPrefix) {
		return invite.ParseLink(t)
	}
	return invite.ParseJSON(b)
}

// EmbeddedInvite reads an invite block appended to the running exe (if any).
func EmbeddedInvite() (invite.Invite, bool) {
	exe, err := os.Executable()
	if err != nil {
		return invite.Invite{}, false
	}
	b, err := os.ReadFile(exe)
	if err != nil || len(b) > 64<<20 {
		return invite.Invite{}, false
	}
	return invite.ParseEmbedded(b)
}

func MaskKey(k string) string {
	if len(k) <= 8 {
		return "****"
	}
	return k[:4] + "…" + k[len(k)-4:]
}

func KeyFingerprint(k string) string {
	sum := sha256.Sum256([]byte(k))
	return hex.EncodeToString(sum[:6])
}
