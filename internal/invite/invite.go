// Package invite implements the .cqlan invite document, cqlan:// links and
// the embedded invite trailer appended to dedicated Windows executables.
package invite

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/cqiot/cqlan/internal/config"
)

const (
	Schema     = "cqlan/invite/v1"
	LinkPrefix = "cqlan://v1/"
	EmbedMagic = "CQLANEMB1"
	MaxPayload = 64 * 1024
)

// Invite is the JSON payload of a .cqlan file / cqlan:// link / embedded block.
type Invite struct {
	Schema      string   `json:"schema"`
	Kind        string   `json:"kind"`
	Name        string   `json:"name"`
	Server      string   `json:"server"`
	Transport   string   `json:"transport"`
	TunnelIP    string   `json:"tunnel_ip"`
	HubTun      string   `json:"hub_tun"`
	Key         string   `json:"key"`
	Routes      []string `json:"routes"`
	DNSResolver string   `json:"dns_resolver,omitempty"`
	MTU         int      `json:"mtu,omitempty"`
	Keepalive   string   `json:"keepalive,omitempty"`
	AllowLAN    bool     `json:"allow_lan"`
	LANCIDRs    []string `json:"lan_cidrs,omitempty"`
	IssuedAt    string   `json:"issued_at"`
	// One-time device activation (gateway clients): on first run the client
	// posts this token plus its locally generated Ed25519 public key to
	// activation_url. The token is consumed and the site is bound to that key.
	ActivationURL   string `json:"activation_url,omitempty"`
	ActivationToken string `json:"activation_token,omitempty"`
	// RoutesURL is the pre-authenticated route-sync endpoint (GET, JSON):
	// {"schema":"cqlan/routes/v1","site":...,"routes":[...],"rev":N}. Clients poll
	// it to pick up new sites' LANs without manual route edits.
	RoutesURL string `json:"routes_url,omitempty"`
}

// FromSite builds an invite for a configured site using the given key (hex PSK).
func FromSite(c *config.Config, s config.Site, keyHex string) Invite {
	prefix := tunnelPrefix(c.TunnelCIDR)
	inv := Invite{
		Schema:      Schema,
		Kind:        s.Kind,
		Name:        s.Name,
		Server:      c.PublicHost,
		Transport:   "gre",
		TunnelIP:    s.TunnelIP + prefix,
		HubTun:      c.TunnelIP,
		Key:         keyHex,
		Routes:      c.EffectiveSiteRoutes(s),
		DNSResolver: c.DNS.Direct,
		MTU:         c.Rawgre.MTU,
		Keepalive:   c.Rawgre.Keepalive,
		AllowLAN:    s.AllowLAN,
		LANCIDRs:    config.DedupCIDRs(s.LANCIDRs),
		IssuedAt:    time.Now().Format(time.RFC3339),
	}
	if inv.Keepalive == "" {
		inv.Keepalive = "10s"
	}
	if inv.MTU == 0 {
		inv.MTU = 1400
	}
	return inv
}

func tunnelPrefix(cidr string) string {
	_, n, err := net.ParseCIDR(cidr)
	if err != nil {
		return "/24"
	}
	ones, bits := n.Mask.Size()
	if bits != 32 {
		return "/24"
	}
	return fmt.Sprintf("/%d", ones)
}

// MarshalJSONIndent returns pretty JSON bytes for .cqlan files and embedded payloads.
func (i Invite) MarshalJSONIndent() ([]byte, error) {
	return json.MarshalIndent(i, "", "  ")
}

// Link returns cqlan://v1/<base64url(JSON)>.
func (i Invite) Link() (string, error) {
	if err := i.Validate(); err != nil {
		return "", err
	}
	b, err := json.Marshal(i)
	if err != nil {
		return "", err
	}
	return LinkPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// ParseLink decodes a cqlan://v1/... link (tolerating surrounding whitespace and a trailing slash).
func ParseLink(s string) (Invite, error) {
	var inv Invite
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, LinkPrefix) {
		return inv, errors.New("not a cqlan://v1/ link")
	}
	s = strings.TrimRight(s[len(LinkPrefix):], "/")
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		// try padded
		raw, err = base64.URLEncoding.DecodeString(s)
		if err != nil {
			return inv, fmt.Errorf("decode link: %w", err)
		}
	}
	if err := json.Unmarshal(raw, &inv); err != nil {
		return inv, fmt.Errorf("parse invite: %w", err)
	}
	if err := inv.Validate(); err != nil {
		return inv, err
	}
	return inv, nil
}

// ParseJSON parses a .cqlan JSON document and validates it.
func ParseJSON(b []byte) (Invite, error) {
	var inv Invite
	if err := json.Unmarshal(b, &inv); err != nil {
		return inv, fmt.Errorf("parse invite: %w", err)
	}
	if err := inv.Validate(); err != nil {
		return inv, err
	}
	return inv, nil
}

// Validate checks invite invariants.
func (i Invite) Validate() error {
	var errs []string
	if i.Schema != Schema {
		errs = append(errs, "schema must be "+Schema)
	}
	if i.Kind != "windows" && i.Kind != "site" {
		errs = append(errs, "kind must be windows or site")
	}
	if i.Name == "" {
		errs = append(errs, "name is required")
	}
	if i.Server == "" {
		errs = append(errs, "server is required")
	}
	if i.Transport == "" {
		i.Transport = "gre"
	}
	if i.Transport != "gre" && i.Transport != "udp" && i.Transport != "vless" {
		errs = append(errs, "unsupported transport")
	}
	if _, _, err := net.ParseCIDR(i.TunnelIP); err != nil {
		errs = append(errs, "tunnel_ip must be IPv4/CIDR")
	}
	if ip := net.ParseIP(i.HubTun); ip == nil || ip.To4() == nil {
		errs = append(errs, "hub_tun must be an IPv4 address")
	}
	if !isHex64(i.Key) {
		errs = append(errs, "key must be 64 hex characters")
	}
	for _, r := range i.Routes {
		if !isCIDR(r) {
			errs = append(errs, "invalid route "+r)
		}
	}
	for _, r := range i.LANCIDRs {
		if !isCIDR(r) {
			errs = append(errs, "invalid lan_cidr "+r)
		}
	}
	if i.ActivationURL != "" || i.ActivationToken != "" {
		if i.ActivationToken == "" || len(i.ActivationToken) < 16 {
			errs = append(errs, "activation_token invalid")
		}
		if !strings.HasPrefix(i.ActivationURL, "http://") && !strings.HasPrefix(i.ActivationURL, "https://") {
			errs = append(errs, "activation_url must be http(s)")
		}
	}
	if i.RoutesURL != "" && !strings.HasPrefix(i.RoutesURL, "http://") && !strings.HasPrefix(i.RoutesURL, "https://") {
		errs = append(errs, "routes_url must be http(s)")
	}
	if i.MTU != 0 && (i.MTU < 1280 || i.MTU > 1500) {
		errs = append(errs, "mtu must be 1280..1500")
	}
	if len(errs) > 0 {
		return errors.New("invite invalid: " + strings.Join(errs, "; "))
	}
	return nil
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, ch := range s {
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
			return false
		}
	}
	return true
}

func isCIDR(s string) bool {
	ip, _, err := net.ParseCIDR(s)
	return err == nil && ip.To4() != nil
}

// EmbedPayload appends the invite block to an exe template per docs/invite-format.md.
func EmbedPayload(exe []byte, payload []byte) ([]byte, error) {
	if len(payload) > MaxPayload {
		return nil, fmt.Errorf("payload too large (%d > %d)", len(payload), MaxPayload)
	}
	sum := sha256.Sum256(payload)
	var buf bytes.Buffer
	buf.Write(exe)
	buf.WriteString(EmbedMagic)
	buf.Write(payload)
	if err := binary.Write(&buf, binary.LittleEndian, uint32(len(payload))); err != nil {
		return nil, err
	}
	buf.Write(sum[:])
	return buf.Bytes(), nil
}

// ParseEmbedded extracts an invite from the tail of an executable.
// ok is false when no valid block is present.
func ParseEmbedded(exe []byte) (inv Invite, ok bool) {
	// Tail layout: magic(9) | payload(ln) | uint32 len | sha256(32)
	m := len(EmbedMagic)
	sum := exe[len(exe)-sha256.Size:]
	ln := int(binary.LittleEndian.Uint32(exe[len(exe)-sha256.Size-4 : len(exe)-sha256.Size]))
	if ln <= 0 || ln > MaxPayload {
		return inv, false
	}
	hdr := len(exe) - sha256.Size - 4 - ln - m
	if hdr < 0 {
		return inv, false
	}
	if string(exe[hdr:hdr+m]) != EmbedMagic {
		return inv, false
	}
	payload := exe[hdr+m : hdr+m+ln]
	actual := sha256.Sum256(payload)
	if !bytes.Equal(sum, actual[:]) {
		return inv, false
	}
	inv, err := ParseJSON(payload)
	if err != nil {
		return inv, false
	}
	return inv, true
}
