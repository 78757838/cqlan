// Package gateway implements the CQ-LAN gateway client core (cqgw): tunnel
// supervision, one-time device activation, route sync, allow_lan rules,
// probes and the local status/config web UI.
package gateway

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

const (
	DefaultDir        = "/etc/cqlan-gateway"
	DefaultConfigPath = "/etc/cqlan-gateway/config.json"
	DefaultIface      = "rawgre0"
	DefaultMTU        = 1400
	DefaultKeepalive  = "10s"
	DefaultWebListen  = "127.0.0.1:8099"
)

// WebConfig controls the local status/config page. Listen may be a TCP
// address ("127.0.0.1:8099") or a Unix socket ("unix:/path/app.sock", e.g. for
// the fnOS/Synology app gateway). Prefix optionally mounts the UI under a path.
type WebConfig struct {
	Listen   string `json:"listen"`
	Prefix   string `json:"prefix,omitempty"`
	Password string `json:"password,omitempty"`
}

// Config is the unified gateway client configuration (config.json, mode 0600).
type Config struct {
	Version   int      `json:"version"`
	Name      string   `json:"name"`
	Server    string   `json:"server"`
	Key       string   `json:"key"` // 64 hex PSK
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

	Iface        string   `json:"iface"`
	SrcIf        string   `json:"srcif,omitempty"`
	LANIf        string   `json:"lan_if,omitempty"`
	LANIP        string   `json:"lan_ip,omitempty"`
	ProbeTargets []string `json:"probe_targets"`

	Web       WebConfig `json:"web"`
	RawgreBin string    `json:"rawgre_bin,omitempty"`
	DeviceKey string    `json:"device_key,omitempty"`
}

// ApplyDefaults fills zero values.
func (c *Config) ApplyDefaults() {
	if c.Version == 0 {
		c.Version = 1
	}
	if c.Iface == "" {
		c.Iface = DefaultIface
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
		c.Name = "gateway"
	}
}

// CanonCIDR normalises an IPv4 CIDR (host bits zeroed, single-host as /32).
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

// LANCIDs returns the configured local LAN CIDRs (alias for readability in CLIs).
func (c *Config) LANCIDs() []string { return c.LANCIDRs }

// TunnelCIDR returns the normalised network CIDR of tunnel_ip.
func (c *Config) TunnelCIDR() string {
	_, nw, err := net.ParseCIDR(c.TunnelIP)
	if err != nil {
		return ""
	}
	return nw.String()
}

// TunnelAddr returns the host address of tunnel_ip without prefix.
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

// Validate checks required fields and canonicalises lists.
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
		errs = append(errs, "tunnel_ip must be IPv4/CIDR (e.g. 100.100.100.10/24)")
	}
	if c.HubTun != "" && net.ParseIP(c.HubTun).To4() == nil {
		errs = append(errs, "hub_tun must be an IPv4 address")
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
		errs = append(errs, "keepalive must be a positive duration (e.g. 10s)")
	}
	if c.ActivationURL != "" || c.ActivationToken != "" {
		if len(c.ActivationToken) < 16 {
			errs = append(errs, "activation_token invalid")
		}
		if !strings.HasPrefix(c.ActivationURL, "http://") && !strings.HasPrefix(c.ActivationURL, "https://") {
			errs = append(errs, "activation_url must be http(s)")
		}
	}
	if c.RoutesURL != "" && !strings.HasPrefix(c.RoutesURL, "http://") && !strings.HasPrefix(c.RoutesURL, "https://") {
		errs = append(errs, "routes_url must be http(s)")
	}
	if c.Web.Listen != "" {
		if strings.HasPrefix(c.Web.Listen, "unix:") {
			if strings.TrimPrefix(c.Web.Listen, "unix:") == "" {
				errs = append(errs, "web.listen unix socket path is empty")
			}
		} else if _, _, err := net.SplitHostPort(c.Web.Listen); err != nil {
			errs = append(errs, "web.listen must be host:port or unix:/path")
		}
	}
	if c.Web.Prefix != "" {
		if !strings.HasPrefix(c.Web.Prefix, "/") {
			errs = append(errs, "web.prefix must start with /")
		} else {
			c.Web.Prefix = strings.TrimRight(c.Web.Prefix, "/")
		}
	}
	if len(errs) > 0 {
		return errors.New("invalid gateway config: " + strings.Join(errs, "; "))
	}
	c.Key = strings.ToLower(c.Key)
	return nil
}

// Paths holds derived runtime file locations for a config.
type Paths struct {
	ConfigPath  string
	Dir         string
	KeyFile     string
	DeviceKey   string
	Marker      string
	RoutesState string
	StatusFile  string
	PIDFile     string
	LogFile     string
}

// PathsFor derives file paths for a config at cfgPath.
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
		ConfigPath:  cfgPath,
		Dir:         dir,
		KeyFile:     filepath.Join(dir, "rawgre.key"),
		DeviceKey:   dev,
		Marker:      dev + ".activated",
		RoutesState: filepath.Join(dir, "routes.state.json"),
		StatusFile:  filepath.Join(dir, "status.json"),
		PIDFile:     filepath.Join(dir, "cqgw.pid"),
		LogFile:     filepath.Join(dir, "gateway.log"),
	}
}

// LoadConfig reads and validates a gateway config file.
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

// SaveConfig writes config.json atomically with mode 0600.
func SaveConfig(path string, c *Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cfg-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// ConfigFromInvite builds a gateway config from a .cqlan invite. When base is
// non-nil, behaviour/platform overrides (iface, srcif, web, rawgre path...) are
// preserved while identity fields come from the invite.
func ConfigFromInvite(inv invite.Invite, base *Config) (*Config, error) {
	if err := inv.Validate(); err != nil {
		return nil, err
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
		Iface:           DefaultIface,
		ProbeTargets:    nil,
		Web:             WebConfig{Listen: DefaultWebListen},
	}
	if base != nil {
		c.Iface = base.Iface
		c.SrcIf = base.SrcIf
		c.LANIf = base.LANIf
		c.LANIP = base.LANIP
		c.Web = base.Web
		c.RawgreBin = base.RawgreBin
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
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// ImportInvite writes/updates config.json from an invite. If the invite
// carries an activation token, the previous activation marker is removed so
// the client activates again with this device's key.
func ImportInvite(cfgPath string, inv invite.Invite) (*Config, *Paths, error) {
	var base *Config
	if existing, err := LoadConfig(cfgPath); err == nil {
		base = existing
	}
	c, err := ConfigFromInvite(inv, base)
	if err != nil {
		return nil, nil, err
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

// MaskKey hides a PSK for display.
func MaskKey(k string) string {
	if len(k) <= 8 {
		return "****"
	}
	return k[:4] + "…" + k[len(k)-4:]
}

// KeyFingerprint returns a short fingerprint of the PSK (never the key itself).
func KeyFingerprint(k string) string {
	sum := sha256.Sum256([]byte(k))
	return hex.EncodeToString(sum[:6])
}

// WriteKeyFile writes the PSK to the rawgre key file with mode 0600.
func WriteKeyFile(path, key string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(key+"\n"), 0o600)
}
