// Package legacy parses the pre-cqlan CT127 configuration files so that an
// existing deployment can be imported without breaking connected clients.
package legacy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/cqiot/cqlan/internal/config"
)

type RawgrePeer struct {
	Name    string
	KeyFile string
	Dest    []string
}

// ParseRawgrePeers parses /etc/rawgre-server.conf lines: "<name> <keyfile> <cidr[,cidr...]>".
func ParseRawgrePeers(path string) ([]RawgrePeer, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var peers []RawgrePeer
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, fmt.Errorf("rawgre config: malformed line %q", line)
		}
		p := RawgrePeer{Name: fields[0], KeyFile: fields[1]}
		if len(fields) >= 3 {
			for _, c := range strings.Split(fields[2], ",") {
				if c = strings.TrimSpace(c); c != "" {
					p.Dest = append(p.Dest, c)
				}
			}
		}
		peers = append(peers, p)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return peers, nil
}

// SingBoxInbound captures what cqlan needs from an existing sing-box VLESS+REALITY inbound.
type SingBoxInbound struct {
	ListenPort      int
	UUID            string
	Flow            string
	SNI             string
	PrivateKey      string
	ShortID         string
	HandshakeServer string
	HandshakePort   int
}

// ParseSingBox reads an existing sing-box config.json and returns its first VLESS+REALITY inbound.
func ParseSingBox(path string) (SingBoxInbound, error) {
	var out SingBoxInbound
	b, err := os.ReadFile(path)
	if err != nil {
		return out, err
	}
	var doc struct {
		Inbounds []struct {
			Type       string `json:"type"`
			ListenPort int    `json:"listen_port"`
			Users      []struct {
				UUID string `json:"uuid"`
				Flow string `json:"flow"`
			} `json:"users"`
			TLS struct {
				ServerName string `json:"server_name"`
				Reality    struct {
					Enabled    bool            `json:"enabled"`
					PrivateKey string          `json:"private_key"`
					ShortID    json.RawMessage `json:"short_id"`
					Handshake  struct {
						Server string `json:"server"`
						Port   int    `json:"server_port"`
					} `json:"handshake"`
				} `json:"reality"`
			} `json:"tls"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return out, fmt.Errorf("parse sing-box config: %w", err)
	}
	for _, in := range doc.Inbounds {
		if in.Type != "vless" || !in.TLS.Reality.Enabled {
			continue
		}
		out.ListenPort = in.ListenPort
		out.SNI = in.TLS.ServerName
		out.PrivateKey = in.TLS.Reality.PrivateKey
		sid, err := parseShortID(in.TLS.Reality.ShortID)
		if err != nil {
			return out, err
		}
		out.ShortID = sid
		out.HandshakeServer = in.TLS.Reality.Handshake.Server
		out.HandshakePort = in.TLS.Reality.Handshake.Port
		if len(in.Users) > 0 {
			out.UUID = in.Users[0].UUID
			out.Flow = in.Users[0].Flow
		}
		return out, nil
	}
	return out, fmt.Errorf("no vless+reality inbound found in %s", path)
}

// MigrateOptions controls legacy import behaviour.
type MigrateOptions struct {
	RawgreConf   string
	SingboxConf  string
	PublicHost   string
	PortalURL    string
	TunnelCIDR   string
	BrandName    string
	BrandURL     string
	BrandFAQ     string
	LocalCIDRs   []string
	AdminUser    string
	AdminExpires string
	KeyDir       string // where site keys are copied, default /etc/cqlan/keys
	ReadKey      func(path string) (string, error)
}

// Migrate builds a cqlan Config from existing rawgre-server.conf and sing-box config.json.
func Migrate(o MigrateOptions) (*config.Config, error) {
	c := &config.Config{
		Version:    1,
		PublicHost: o.PublicHost,
		PortalURL:  o.PortalURL,
		TunnelCIDR: o.TunnelCIDR,
		LocalCIDRs: o.LocalCIDRs,
		Rawgre:     config.RawgreConfig{Enabled: true},
		VLESS:      config.VLESSConfig{Enabled: true},
		Branding: config.BrandingConfig{
			Name: o.BrandName,
			URL:  o.BrandURL,
			FAQ:  o.BrandFAQ,
		},
		Portal: config.PortalConfig{Listen: "0.0.0.0:8088"},
	}
	if c.PublicHost == "" {
		c.PublicHost = "198712161.xyz"
	}
	if c.TunnelCIDR == "" {
		c.TunnelCIDR = "100.100.100.0/24"
	}
	if c.TunnelIP == "" {
		c.TunnelIP = "100.100.100.1"
	}
	if c.Branding.Name == "" {
		c.Branding.Name = "CQ-LAN"
	}
	// Sing-box import.
	if o.SingboxConf != "" {
		in, err := ParseSingBox(o.SingboxConf)
		if err != nil {
			return nil, err
		}
		c.VLESS.SNI = firstNonEmpty(in.SNI, c.VLESS.SNI)
		c.VLESS.Flow = firstNonEmpty(in.Flow, c.VLESS.Flow)
		c.VLESS.ShortID = in.ShortID
		c.VLESS.PrivateKeyFile = "/etc/cqlan/reality.key"
		if o.KeyDir != "" {
			c.VLESS.PrivateKeyFile = strings.TrimRight(o.KeyDir, "/") + "/reality.key"
		}
		c.VLESS.HandshakeServer = firstNonEmpty(in.HandshakeServer, c.VLESS.HandshakeServer)
		if in.HandshakePort > 0 {
			c.VLESS.HandshakePort = in.HandshakePort
		}
		pub, err := config.RealityPublicKey(in.PrivateKey)
		if err != nil {
			return nil, fmt.Errorf("derive reality public key: %w", err)
		}
		c.VLESS.PublicKey = pub
		c.VLESS.PrivateKey = in.PrivateKey
		if in.ListenPort > 0 {
			c.VLESS.Listen = fmt.Sprintf("0.0.0.0:%d", in.ListenPort)
		}
		if in.UUID != "" {
			c.Users = append(c.Users, config.User{
				Name:    firstNonEmpty(o.AdminUser, "admin"),
				UUID:    in.UUID,
				Token:   config.GenerateToken(),
				Expires: o.AdminExpires,
			})
		}
	}
	// Rawgre peers.
	if o.RawgreConf != "" {
		peers, err := ParseRawgrePeers(o.RawgreConf)
		if err != nil {
			return nil, err
		}
		_, tn, _ := net.ParseCIDR(c.TunnelCIDR)
		for _, p := range peers {
			s := config.Site{Name: p.Name, Kind: "site", KeyFile: p.KeyFile, AllowLAN: true}
			for _, d := range p.Dest {
				ip, n, err := net.ParseCIDR(d)
				if err != nil {
					return nil, fmt.Errorf("peer %s: invalid cidr %q", p.Name, d)
				}
				ones, _ := n.Mask.Size()
				if ones == 32 && tn != nil && tn.Contains(ip) && s.TunnelIP == "" {
					s.TunnelIP = ip.String()
					continue
				}
				s.LANCIDRs = append(s.LANCIDRs, n.String())
			}
			if s.TunnelIP == "" {
				return nil, fmt.Errorf("peer %s: no tunnel /32 found in %v", p.Name, p.Dest)
			}
			if o.KeyDir != "" {
				s.KeyFile = strings.TrimRight(o.KeyDir, "/") + "/" + p.Name + ".key"
			}
			c.Sites = append(c.Sites, s)
		}
	}
	c.ApplyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// parseShortID accepts either a JSON string ("ab12") or an array of strings (["ab12","cd34"]).
func parseShortID(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		return one, nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		return "", fmt.Errorf("short_id: %w", err)
	}
	if len(many) == 0 {
		return "", fmt.Errorf("short_id list is empty")
	}
	return many[0], nil
}
