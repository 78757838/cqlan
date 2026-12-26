package gateway

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ApplyKV sets fields on c from CLI-style key=value strings. Call Validate after.
func ApplyKV(c *Config, pairs map[string]string) error {
	getBool := func(v string) (bool, error) {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1", "yes", "on":
			return true, nil
		case "false", "0", "no", "off":
			return false, nil
		}
		return false, fmt.Errorf("expected true/false, got %q", v)
	}
	splitList := func(v string) []string {
		return strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' })
	}
	for k, v := range pairs {
		v = strings.TrimSpace(v)
		switch k {
		case "name":
			c.Name = v
		case "server":
			c.Server = v
		case "key":
			c.Key = strings.ToLower(v)
		case "tunnel_ip":
			c.TunnelIP = v
		case "hub_tun":
			c.HubTun = v
		case "routes":
			c.Routes = splitList(v)
		case "routes_url":
			c.RoutesURL = v
		case "activation_url":
			c.ActivationURL = v
		case "activation_token":
			c.ActivationToken = v
		case "allow_lan":
			b, err := getBool(v)
			if err != nil {
				return fmt.Errorf("allow_lan: %w", err)
			}
			c.AllowLAN = b
		case "lan_cidrs":
			c.LANCIDRs = splitList(v)
		case "dns_resolver":
			c.DNSResolver = v
		case "mtu":
			n, err := strconv.Atoi(v)
			if err != nil {
				return fmt.Errorf("mtu: %w", err)
			}
			c.MTU = n
		case "keepalive":
			if _, err := time.ParseDuration(v); err != nil {
				return fmt.Errorf("keepalive: %w", err)
			}
			c.Keepalive = v
		case "iface":
			c.Iface = v
		case "srcif":
			c.SrcIf = v
		case "lan_if":
			c.LANIf = v
		case "lan_ip":
			c.LANIP = v
		case "probe_targets":
			c.ProbeTargets = splitList(v)
		case "web_listen":
			c.Web.Listen = v
		case "web_prefix":
			c.Web.Prefix = v
		case "web_password":
			c.Web.Password = v
		default:
			return fmt.Errorf("unknown config key %q", k)
		}
	}
	c.ApplyDefaults()
	return c.Validate()
}
