// Package sub renders sing-box subscriptions and Karing install links.
package sub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/cqiot/cqlan/internal/config"
)

// SubscriptionURL builds the user's /sub/<token> URL from the portal base URL.
func SubscriptionURL(portalURL, token string) string {
	return trimSlash(portalURL) + "/sub/" + token
}

// InstallURL builds karing://install-config?url=... for one-tap import.
func InstallURL(portalURL string, c *config.Config, u config.User) string {
	subURL := SubscriptionURL(portalURL, u.Token)
	q := url.Values{}
	q.Set("url", subURL)
	q.Set("name", c.Branding.Name+" - "+u.Name)
	q.Set("isp-name", c.Branding.Name)
	q.Set("isp-url", c.Branding.URL)
	if c.Branding.FAQ != "" {
		q.Set("isp-faq", c.Branding.FAQ)
	}
	return "karing://install-config?" + q.Encode()
}

// BuildSingBox returns the sing-box client configuration for a user.
func BuildSingBox(c *config.Config, u config.User) (map[string]any, error) {
	if c.VLESS.PublicKey == "" || c.VLESS.ShortID == "" {
		return nil, fmt.Errorf("server vless public_key/short_id not configured")
	}
	routes := c.EffectiveUserRoutes(u)
	if len(routes) == 0 {
		routes = []string{c.TunnelCIDR}
	}
	inbounds := []any{
		map[string]any{
			"type":           "tun",
			"tag":            "tun-in",
			"interface_name": "CQ-LAN",
			"address":        []string{"172.19.0.1/30"},
			"mtu":            c.Rawgre.MTU,
			"auto_route":     true,
			"strict_route":   false,
			"stack":          "system",
		},
	}
	outbounds := []any{
		map[string]any{
			"type":        "vless",
			"tag":         "proxy",
			"server":      c.PublicHost,
			"server_port": c.VLESS.PublicPort,
			"uuid":        u.UUID,
			"flow":        c.VLESS.Flow,
			"tls": map[string]any{
				"enabled":     true,
				"server_name": c.VLESS.SNI,
				"utls": map[string]any{
					"enabled":     true,
					"fingerprint": c.VLESS.Fingerprint,
				},
				"reality": map[string]any{
					"enabled":    true,
					"public_key": c.VLESS.PublicKey,
					"short_id":   c.VLESS.ShortID,
				},
			},
		},
		map[string]any{"type": "direct", "tag": "direct"},
	}
	cfg := map[string]any{
		"log":       map[string]any{"level": "warn"},
		"inbounds":  inbounds,
		"outbounds": outbounds,
		"route": map[string]any{
			"auto_detect_interface": true,
			"rules": []any{
				map[string]any{"ip_cidr": routes, "outbound": "proxy"},
			},
			"final": "direct",
		},
	}
	return cfg, nil
}

// MarshalSingBox returns indented JSON for the subscription body.
func MarshalSingBox(c *config.Config, u config.User) ([]byte, error) {
	cfg, err := BuildSingBox(c, u)
	if err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// WriteHeaders sets the Karing-compatible response headers.
func WriteHeaders(h http.Header, c *config.Config, u config.User, usedUpload int64) {
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("isp-name", url.QueryEscape(c.Branding.Name))
	if c.Branding.URL != "" {
		h.Set("isp-url", c.Branding.URL)
	}
	if c.Branding.FAQ != "" {
		h.Set("isp-faq", c.Branding.FAQ)
	}
	var expire int64
	if u.Expires != "" {
		if t, err := config.ParseExpires(u.Expires); err == nil {
			expire = t.Unix()
		}
	}
	h.Set("Subscription-Userinfo", fmt.Sprintf("upload=%d; download=0; total=%d; expire=%d", usedUpload, u.QuotaBytes, expire))
	h.Set("Profile-Update-Interval", "12")
	h.Set("Server", "cqlan")
	h.Set("X-Sub-User", u.Name)
}

// QuotaExceeded reports whether the user's upload accounting exceeds the quota.
func QuotaExceeded(u config.User, used int64) bool {
	return u.QuotaBytes > 0 && used >= u.QuotaBytes
}

// FormatBytes renders a human readable byte count.
func FormatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return strconv.FormatInt(n, 10) + " B"
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// ExpiresText renders the expiry for the portal.
func ExpiresText(u config.User) string {
	if u.Expires == "" {
		return "长期有效"
	}
	t, err := config.ParseExpires(u.Expires)
	if err != nil {
		return u.Expires
	}
	if time.Now().After(t) {
		return "已过期 (" + t.Format("2006-01-02") + ")"
	}
	return "至 " + t.Format("2006-01-02")
}

func trimSlash(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}
