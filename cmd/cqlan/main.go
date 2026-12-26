// Command cqlan is the CQ-LAN server management CLI and daemon.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/cqiot/cqlan/internal/apply"
	"github.com/cqiot/cqlan/internal/config"
	"github.com/cqiot/cqlan/internal/invite"
	"github.com/cqiot/cqlan/internal/legacy"
	"github.com/cqiot/cqlan/internal/state"
	"github.com/cqiot/cqlan/internal/sub"
	"github.com/cqiot/cqlan/internal/web"
)

// Version is the CLI/web version; override with -ldflags "-X main.Version=x.y.z".
var Version = "0.1.0-s1"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	var err error
	switch cmd {
	case "version", "-v", "--version":
		fmt.Println("cqlan", Version)
	case "help", "-h", "--help":
		usage()
	case "server":
		err = cmdServer(args)
	case "serve":
		err = cmdServe(args)
	case "user":
		err = cmdUser(args)
	case "site":
		err = cmdSite(args)
	case "migrate-legacy":
		err = cmdMigrate(args)
	case "apply":
		err = cmdApply(args)
	case "status":
		err = cmdStatus(args)
	case "portal":
		err = cmdPortal(args)
	case "config":
		err = cmdConfig(args)
	case "doctor":
		err = cmdDoctor(args)
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", cmd)
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Print(`cqlan - CQ-LAN server

Usage:
  cqlan server init [--dir /etc/cqlan] [--domain host] [--portal-url url] [--local-cidr cidr,...]
                    [--srcif eth0] [--no-rawgre] [--no-vless] [--downloads dir]
  cqlan serve [--config path] [--listen addr]
  cqlan doctor [--json]                                    # 自检：依赖 / 服务 / 端口 / 隧道
  cqlan config get <key>                                   # 读取生效配置（脚本用）
  cqlan status [--json]
  cqlan portal set-password [--user admin] [--password pw]   # allow public portal access (Basic auth)
  cqlan portal clear-password
  cqlan portal set-links --link "群晖 NAS=https://192.168.9.100:5001" [--link ...]
  cqlan portal show
  cqlan user add <name> [--expires YYYY-MM-DD|RFC3339] [--quota bytes] [--routes cidr,...] [--remark text]
                    # 个人客户端（Karing）：手机/电脑扫码接入，只访问内网，不新增网段
  cqlan user sub <name> [--png out.png] [--qr]
  cqlan user claim <name>                                  # 生成一次性领取链接（24h 内仅能领取一次）
  cqlan user disable|enable|rotate <name>
  cqlan user rm <name>
  cqlan user list
  cqlan site add <name> [--kind site|windows] [--lan-cidr cidr,...] [--tunnel-ip ip] [--allow-lan] [--routes cidr,...] [--remark text]
                    # 网关客户端：把路由器/NAS/飞牛/Windows 所在局域网共享出来，网段对所有客户端开放
  cqlan site set-lan <name> <cidr[,cidr...]>
  cqlan site invite <name> [--out file.cqlan] [--embed template.exe --out out.exe] [--qr]
  cqlan site rotate-token <name>
  cqlan site unbind <name>                                 # 解绑网关客户端当前设备并生成新的一次性激活码
  cqlan site rm <name>
  cqlan site list [--json]
  cqlan migrate-legacy [--rawgre /etc/rawgre-server.conf] [--singbox /etc/sing-box/config.json] [--config out] [--domain host] [--portal-url url] [--local-cidr cidr,...]
  cqlan apply [--write] [--no-rawgre] [--no-up] [--no-singbox] [--reload] [--print]
  cqlan version

Global: --config PATH (default /etc/cqlan/server.yaml)
`)
}

// ---------- shared helpers ----------

func defaultConfigPath() string {
	if p := os.Getenv("CQLAN_CONFIG"); p != "" {
		return p
	}
	return config.DefaultConfigPath
}

func loadConfig(path string) (*config.Config, error) {
	return config.Load(path)
}

func statePathFor(cfgPath string) string {
	if p := os.Getenv("CQLAN_STATE"); p != "" {
		return p
	}
	if c, err := config.Load(cfgPath); err == nil && c.StatePath != "" {
		return c.StatePath
	}
	return state.DefaultPath(cfgPath)
}

func openState(cfgPath string) (*state.Store, error) {
	return state.New(statePathFor(cfgPath))
}

func baseURL(c *config.Config) string {
	if c.PortalURL != "" {
		return strings.TrimRight(c.PortalURL, "/")
	}
	if strings.HasPrefix(c.Portal.Listen, "0.0.0.0:") {
		return "http://" + c.PublicHost + ":" + strings.TrimPrefix(c.Portal.Listen, "0.0.0.0:")
	}
	return "http://" + c.Portal.Listen
}

func restartHint(c *config.Config, unit string) string {
	if c != nil && strings.TrimSpace(c.Service.Control) != "" {
		return strings.TrimSpace(c.Service.Control) + " restart " + unit
	}
	return "systemctl restart " + unit
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func readKey(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// asciiQR renders content as a compact terminal QR code.
func asciiQR(content string) (string, error) {
	q, err := qrcode.New(content, qrcode.Low)
	if err != nil {
		return "", err
	}
	bm := q.Bitmap()
	var b strings.Builder
	for _, row := range bm {
		for _, on := range row {
			if on {
				b.WriteString("██")
			} else {
				b.WriteString("  ")
			}
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}

func writePNG(content, path string) error {
	png, err := qrcode.Encode(content, qrcode.Medium, 512)
	if err != nil {
		return err
	}
	return os.WriteFile(path, png, 0o644)
}

// ---------- server init ----------

func cmdServer(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: cqlan server init [flags]")
	}
	switch args[0] {
	case "init":
		return cmdServerInit(args[1:])
	default:
		return fmt.Errorf("unknown server subcommand %q", args[0])
	}
}

func cmdServerInit(args []string) error {
	fs := flag.NewFlagSet("server init", flag.ContinueOnError)
	dir := fs.String("dir", "/etc/cqlan", "config directory")
	domain := fs.String("domain", "", "public host/IP for clients (required)")
	portalURL := fs.String("portal-url", "", "portal base URL (default http://<domain>:8088)")
	brandName := fs.String("name", "CQ-LAN", "branding name")
	brandURL := fs.String("url", "", "branding URL")
	brandFAQ := fs.String("faq", "", "branding FAQ URL")
	downloads := fs.String("downloads", "/var/lib/cqlan/downloads", "static downloads directory")
	listen := fs.String("listen", "0.0.0.0:8088", "portal listen address")
	tunnel := fs.String("tunnel-cidr", "100.100.100.0/24", "tunnel CIDR")
	localCIDRs := fs.String("local-cidr", "", "comma separated CIDRs directly attached to this server")
	srcif := fs.String("srcif", "", "public/WAN interface used by rawgre outer socket (default eth0)")
	noRawgre := fs.Bool("no-rawgre", false, "disable the rawgre gateway tunnel server")
	noVless := fs.Bool("no-vless", false, "disable the VLESS+REALITY inbound")
	force := fs.Bool("force", false, "overwrite existing config")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *domain == "" {
		return errors.New("--domain is required (public host/IP used by clients)")
	}
	cfgPath := filepath.Join(*dir, "server.yaml")
	if _, err := os.Stat(cfgPath); err == nil && !*force {
		return fmt.Errorf("%s already exists (use --force to overwrite)", cfgPath)
	}
	if err := os.MkdirAll(filepath.Join(*dir, "keys"), 0o700); err != nil {
		return err
	}
	priv, pub, err := config.NewRealityKeypair()
	if err != nil {
		return err
	}
	keyPath := filepath.Join(*dir, "reality.key")
	if err := config.WriteFileAtomic(keyPath, []byte(priv+"\n"), 0o600); err != nil {
		return err
	}
	var sidRaw [4]byte
	if _, err := rand.Read(sidRaw[:]); err != nil {
		return err
	}
	c := &config.Config{
		Version:    1,
		PublicHost: *domain,
		PortalURL:  *portalURL,
		TunnelCIDR: *tunnel,
		LocalCIDRs: splitCSV(*localCIDRs),
		Rawgre:     config.RawgreConfig{Enabled: !*noRawgre, SrcIf: *srcif},
		VLESS: config.VLESSConfig{
			Enabled:        !*noVless,
			PrivateKeyFile: keyPath,
			PublicKey:      pub,
			ShortID:        hex.EncodeToString(sidRaw[:]),
		},
		Branding: config.BrandingConfig{Name: *brandName, URL: *brandURL, FAQ: *brandFAQ},
		Portal:   config.PortalConfig{Listen: *listen, DownloadsDir: *downloads},
	}
	if !c.Rawgre.Enabled && !c.VLESS.Enabled {
		return errors.New("at least one of rawgre / vless must stay enabled (do not pass --no-rawgre and --no-vless together)")
	}
	c.ApplyDefaults()
	if c.PortalURL == "" {
		host := c.PublicHost
		port := "8088"
		if _, p, err := splitHostPort(c.Portal.Listen); err == nil && p != "" {
			port = p
		}
		c.PortalURL = "http://" + host + ":" + port
	}
	if c.Branding.Name == "" {
		c.Branding.Name = "CQ-LAN"
	}
	if err := os.MkdirAll(*downloads, 0o755); err != nil {
		return err
	}
	if err := config.Save(cfgPath, c); err != nil {
		return err
	}
	if _, err := state.New(statePathFor(cfgPath)); err != nil {
		return err
	}
	fmt.Printf("initialized %s\n  public_host : %s\n  portal_url  : %s\n  reality key : %s\n", cfgPath, c.PublicHost, c.PortalURL, keyPath)
	fmt.Println("next: cqlan user add <name>; cqlan site add <name> ...; cqlan serve")
	return nil
}

func splitHostPort(addr string) (string, string, error) {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return addr, "", nil
	}
	return addr[:i], addr[i+1:], nil
}

// ---------- serve ----------

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "config path")
	listen := fs.String("listen", "", "override listen address")
	_ = fs.Parse(args)
	c, err := loadConfig(*cfgPath)
	if err != nil {
		return err
	}
	st, err := openState(*cfgPath)
	if err != nil {
		return err
	}
	web.Version = Version
	// Derive portal_url if missing so links work out of the box.
	if c.PortalURL == "" {
		c.PortalURL = baseURL(c)
	}
	srv := web.New(c, *cfgPath, st)
	addr := c.Portal.Listen
	if *listen != "" {
		addr = *listen
	}
	fmt.Printf("cqlan %s serving portal on %s (public %s)\n", Version, addr, c.PublicHost)
	return srv.ListenAndServe(addr)
}

// ---------- status ----------

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "config path")
	asJSON := fs.Bool("json", false, "json output")
	_ = fs.Parse(args)
	c, err := loadConfig(*cfgPath)
	if err != nil {
		return err
	}
	st, err := openState(*cfgPath)
	if err != nil {
		return err
	}
	if *asJSON {
		type siteOut struct {
			Name      string   `json:"name"`
			Kind      string   `json:"kind"`
			TunnelIP  string   `json:"tunnel_ip"`
			AllowLAN  bool     `json:"allow_lan"`
			LANCIDRs  []string `json:"lan_cidrs"`
			Routes    []string `json:"routes"`
			Disabled  bool     `json:"disabled"`
			HasToken  bool     `json:"has_token"`
			TunnelKey string   `json:"-"`
		}
		out := map[string]any{
			"version":       Version,
			"config":        *cfgPath,
			"public_host":   c.PublicHost,
			"portal_url":    baseURL(c),
			"tunnel_cidr":   c.TunnelCIDR,
			"tunnel_ip":     c.TunnelIP,
			"rev":           st.Rev(),
			"server_routes": c.ServerRoutes(),
			"users":         len(c.Users),
			"sites":         []siteOut{},
		}
		var sites []siteOut
		for _, s := range c.Sites {
			sites = append(sites, siteOut{Name: s.Name, Kind: s.Kind, TunnelIP: s.TunnelIP, AllowLAN: s.AllowLAN, LANCIDRs: s.LANCIDRs, Routes: c.EffectiveSiteRoutes(s), Disabled: s.Disabled, HasToken: st.SiteToken(s.Name) != ""})
		}
		out["sites"] = sites
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	fmt.Printf("cqlan %s\n", Version)
	fmt.Printf("config        : %s\npublic host   : %s\nportal url    : %s\ntunnel        : %s (server %s)\nroute rev     : %d\n",
		*cfgPath, c.PublicHost, baseURL(c), c.TunnelCIDR, c.TunnelIP, st.Rev())
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "\nUSERS\tSTATUS\tROUTES\tEXPIRES\tSUB HITS")
	for _, u := range c.Users {
		active, _ := config.UserActive(u, time.Now())
		status := "ok"
		if !active {
			status = "inactive"
		}
		exp := u.Expires
		if exp == "" {
			exp = "never"
		}
		fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%d\n", u.Name, status, len(c.EffectiveUserRoutes(u)), exp, st.Stat(u.Name).Hits)
	}
	fmt.Fprintln(w, "\nSITE\tKIND\tTUNNEL_IP\tALLOW_LAN\tLAN_CIDRS\tDISABLED")
	for _, s := range c.Sites {
		fmt.Fprintf(w, "%s\t%s\t%s\t%v\t%s\t%v\n", s.Name, s.Kind, s.TunnelIP, s.AllowLAN, strings.Join(s.LANCIDRs, ","), s.Disabled)
	}
	fmt.Fprintln(w, "\nSERVER ROUTES (dev rawgre0)")
	for _, r := range c.ServerRoutes() {
		fmt.Fprintln(w, "  "+r)
	}
	return w.Flush()
}

// ---------- user ----------

func cmdUser(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: cqlan user add|sub|disable|enable|rotate|rm|list")
	}
	subcmd := args[0]
	fs := flag.NewFlagSet("user "+subcmd, flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "config path")
	var (
		expires, routes, remark string
		quota                   int64
		pngOut, uaOut           string
		ascii                   bool
	)
	if subcmd == "add" {
		fs.StringVar(&expires, "expires", "", "expiry YYYY-MM-DD or RFC3339")
		fs.Int64Var(&quota, "quota", 0, "quota bytes (0 = unlimited)")
		fs.StringVar(&routes, "routes", "", "comma separated route CIDRs (default: all LANs)")
		fs.StringVar(&remark, "remark", "", "remark")
	}
	if subcmd == "sub" {
		fs.StringVar(&pngOut, "png", "", "write QR PNG to file")
		fs.BoolVar(&ascii, "qr", false, "print terminal QR")
		fs.StringVar(&uaOut, "ua", "sing-box", "subscription User-Agent for output format note")
	}
	// allow flags before or after positional name
	pos, err := parseInterspersed(fs, args[1:])
	if err != nil {
		return err
	}
	c, err := loadConfig(*cfgPath)
	if err != nil {
		return err
	}
	st, err := openState(*cfgPath)
	if err != nil {
		return err
	}
	switch subcmd {
	case "add":
		if len(pos) != 1 {
			return errors.New("usage: cqlan user add <name> [flags]")
		}
		name := pos[0]
		if c.UserByName(name) != nil {
			return fmt.Errorf("user %q already exists", name)
		}
		u := config.User{Name: name, UUID: config.GenerateUUID(), Token: config.GenerateToken(), Routes: splitCSV(routes), Expires: expires, QuotaBytes: quota, Remark: remark}
		if expires != "" {
			if _, err := config.ParseExpires(expires); err != nil {
				return fmt.Errorf("--expires: %w", err)
			}
		}
		if len(u.Routes) > 0 {
			for _, r := range u.Routes {
				if !isCIDR(r) {
					return fmt.Errorf("invalid --routes cidr %q", r)
				}
			}
		}
		c.Users = append(c.Users, u)
		if err := config.Save(*cfgPath, c); err != nil {
			return err
		}
		if _, err := st.BumpRev(); err != nil {
			return err
		}
		fmt.Printf("added personal client (个人客户端) %s\n  subscription : %s\n  karing import: %s\n", name, sub.SubscriptionURL(baseURL(c), u.Token), sub.InstallURL(baseURL(c), c, u))
		printAutoSync(c)
	case "sub":
		if len(pos) != 1 {
			return errors.New("usage: cqlan user sub <name>")
		}
		u := c.UserByName(pos[0])
		if u == nil {
			return fmt.Errorf("user %q not found", pos[0])
		}
		subURL := sub.SubscriptionURL(baseURL(c), u.Token)
		install := sub.InstallURL(baseURL(c), c, *u)
		fmt.Printf("user        : %s\nsubscription: %s\nkaring      : %s\n", u.Name, subURL, install)
		if pngOut != "" {
			if err := writePNG(install, pngOut); err != nil {
				return err
			}
			fmt.Println("qr png      :", pngOut)
		}
		if ascii {
			q, err := asciiQR(install)
			if err != nil {
				return err
			}
			fmt.Print(q)
		}
	case "disable", "enable":
		if len(pos) != 1 {
			return fmt.Errorf("usage: cqlan user %s <name>", subcmd)
		}
		u := c.UserByName(pos[0])
		if u == nil {
			return fmt.Errorf("user %q not found", pos[0])
		}
		u.Disabled = subcmd == "disable"
		if err := config.Save(*cfgPath, c); err != nil {
			return err
		}
		fmt.Printf("user %s: disabled=%v\n", u.Name, u.Disabled)
		printAutoSync(c)
	case "rotate":
		if len(pos) != 1 {
			return errors.New("usage: cqlan user rotate <name>")
		}
		u := c.UserByName(pos[0])
		if u == nil {
			return fmt.Errorf("user %q not found", pos[0])
		}
		u.UUID = config.GenerateUUID()
		u.Token = config.GenerateToken()
		if err := config.Save(*cfgPath, c); err != nil {
			return err
		}
		_, _ = st.BumpRev()
		fmt.Printf("rotated user %s\n  subscription: %s\n", u.Name, sub.SubscriptionURL(baseURL(c), u.Token))
		printAutoSync(c)
	case "rm":
		if len(pos) != 1 {
			return errors.New("usage: cqlan user rm <name>")
		}
		i := -1
		for k, u := range c.Users {
			if u.Name == pos[0] {
				i = k
			}
		}
		if i < 0 {
			return fmt.Errorf("user %q not found", pos[0])
		}
		c.Users = append(c.Users[:i], c.Users[i+1:]...)
		if err := config.Save(*cfgPath, c); err != nil {
			return err
		}
		_, _ = st.BumpRev()
		fmt.Printf("removed user %s\nnote: run `cqlan apply --write --reload` to update sing-box users\n", pos[0])
	case "claim":
		if len(pos) != 1 {
			return errors.New("usage: cqlan user claim <name>")
		}
		if c.UserByName(pos[0]) == nil {
			return fmt.Errorf("user %q not found", pos[0])
		}
		tok, cerr := st.NewUserClaim(pos[0], 24*time.Hour)
		if cerr != nil {
			return cerr
		}
		fmt.Printf("claim link (one-time, valid 24h):\n  %s/claim/%s\n", baseURL(c), tok)
	case "list":
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tSTATUS\tEXPIRES\tQUOTA\tROUTES\tREMARK")
		for _, u := range c.Users {
			active, _ := config.UserActive(u, time.Now())
			stt := "ok"
			if !active {
				stt = "inactive"
			}
			q := "unlimited"
			if u.QuotaBytes > 0 {
				q = sub.FormatBytes(u.QuotaBytes)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", u.Name, stt, orDash(u.Expires), q, strings.Join(c.EffectiveUserRoutes(u), ","), u.Remark)
		}
		return w.Flush()
	default:
		return fmt.Errorf("unknown user subcommand %q", subcmd)
	}
	return nil
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// parseInterspersed parses flags that may appear after positional arguments.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		// FlagSet.Parse stops at the first non-flag argument; consume it and continue if flags follow.
		if len(rest) > 1 && strings.HasPrefix(rest[1], "-") {
			pos = append(pos, rest[0])
			args = rest[1:]
			continue
		}
		pos = append(pos, rest...)
		break
	}
	return pos, nil
}

// ---------- site ----------

func cmdSite(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: cqlan site add|rm|list|set-lan|invite|rotate-token")
	}
	subcmd := args[0]
	fs := flag.NewFlagSet("site "+subcmd, flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "config path")
	var (
		kind, lanCIDRs, tunnelIP, routes, remark, outFile, embedTemplate string
		allowLAN                                                         bool
		asJSON, qr                                                       bool
	)
	switch subcmd {
	case "add":
		fs.StringVar(&kind, "kind", "site", "site | windows")
		fs.StringVar(&lanCIDRs, "lan-cidr", "", "comma separated LAN CIDRs")
		fs.StringVar(&tunnelIP, "tunnel-ip", "", "tunnel address (auto from .10 if omitted)")
		fs.BoolVar(&allowLAN, "allow-lan", false, "allow other peers to reach this site's LAN")
		fs.StringVar(&routes, "routes", "", "explicit remote CIDRs (default: all other LANs)")
		fs.StringVar(&remark, "remark", "", "remark")
	case "list":
		fs.BoolVar(&asJSON, "json", false, "json output")
	case "invite":
		fs.StringVar(&outFile, "out", "", "write invite/custom exe to file")
		fs.StringVar(&embedTemplate, "embed", "", "template exe to append invite block to")
		fs.BoolVar(&qr, "qr", false, "print terminal QR")
	}
	pos, err := parseInterspersed(fs, args[1:])
	if err != nil {
		return err
	}
	c, err := loadConfig(*cfgPath)
	if err != nil {
		return err
	}
	st, err := openState(*cfgPath)
	if err != nil {
		return err
	}
	switch subcmd {
	case "add":
		if len(pos) != 1 {
			return errors.New("usage: cqlan site add <name> [flags]")
		}
		name := pos[0]
		if c.SiteByName(name) != nil {
			return fmt.Errorf("site %q already exists", name)
		}
		if kind != "site" && kind != "windows" {
			return errors.New("--kind must be site or windows")
		}
		tip := tunnelIP
		if tip == "" {
			var err error
			tip, err = c.NextTunnelIP()
			if err != nil {
				return err
			}
		} else {
			b, err := config.ValidateTunnelIP(c, tip)
			if err != nil {
				return err
			}
			tip = b
		}
		lan := config.DedupCIDRs(splitCSV(lanCIDRs))
		for _, r := range lan {
			if !isCIDR(r) {
				return fmt.Errorf("invalid --lan-cidr %q", r)
			}
		}
		rt := config.DedupCIDRs(splitCSV(routes))
		for _, r := range rt {
			if !isCIDR(r) {
				return fmt.Errorf("invalid --routes cidr %q", r)
			}
		}
		keyPath := filepath.Join(filepath.Dir(*cfgPath), "keys", name+".key")
		if err := config.WriteFileAtomic(keyPath, []byte(config.GenerateKeyHex()+"\n"), 0o600); err != nil {
			return err
		}
		s := config.Site{Name: name, Kind: kind, TunnelIP: tip, KeyFile: keyPath, AllowLAN: allowLAN, LANCIDRs: lan, Routes: rt, Remark: remark}
		c.Sites = append(c.Sites, s)
		if err := config.Save(*cfgPath, c); err != nil {
			return err
		}
		if _, err := st.EnsureSiteToken(name); err != nil {
			return err
		}
		fmt.Printf("added gateway client (网关客户端) %s\n  kind       : %s\n  tunnel_ip  : %s\n  lan_cidrs  : %s\n  allow_lan  : %v\n  key_file   : %s\n", name, kind, tip, strings.Join(lan, ","), allowLAN, keyPath)
		printAutoSync(c)
		fmt.Println("next: cqlan site invite " + name + " --out " + name + ".cqlan")
	case "rm":
		if len(pos) != 1 {
			return errors.New("usage: cqlan site rm <name>")
		}
		i := -1
		for k, s := range c.Sites {
			if s.Name == pos[0] {
				i = k
			}
		}
		if i < 0 {
			return fmt.Errorf("site %q not found", pos[0])
		}
		c.Sites = append(c.Sites[:i], c.Sites[i+1:]...)
		if err := config.Save(*cfgPath, c); err != nil {
			return err
		}
		_ = st.DropSiteToken(pos[0])
		_ = st.DropSiteDevice(pos[0])
		fmt.Printf("removed site %s\n", pos[0])
		printAutoSync(c)
	case "list":
		if asJSON {
			b, _ := json.MarshalIndent(c.Sites, "", "  ")
			fmt.Println(string(b))
			return nil
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tKIND\tTUNNEL_IP\tALLOW_LAN\tLAN_CIDRS\tDISABLED")
		for _, s := range c.Sites {
			fmt.Fprintf(w, "%s\t%s\t%s\t%v\t%s\t%v\n", s.Name, s.Kind, s.TunnelIP, s.AllowLAN, strings.Join(s.LANCIDRs, ","), s.Disabled)
		}
		return w.Flush()
	case "set-lan":
		if len(pos) != 2 {
			return errors.New("usage: cqlan site set-lan <name> <cidr[,cidr...]>")
		}
		s := c.SiteByName(pos[0])
		if s == nil {
			return fmt.Errorf("site %q not found", pos[0])
		}
		lan := config.DedupCIDRs(splitCSV(pos[1]))
		for _, r := range lan {
			if !isCIDR(r) {
				return fmt.Errorf("invalid cidr %q", r)
			}
		}
		s.LANCIDRs = lan
		if err := config.Save(*cfgPath, c); err != nil {
			return err
		}
		_, _ = st.BumpRev()
		fmt.Printf("site %s lan_cidrs = %s (rev %d)\n", s.Name, strings.Join(lan, ","), st.Rev())
		printAutoSync(c)
	case "unbind":
		if len(pos) != 1 {
			return errors.New("usage: cqlan site unbind <name>")
		}
		if c.SiteByName(pos[0]) == nil {
			return fmt.Errorf("site %q not found", pos[0])
		}
		if _, uerr := st.ResetSiteDevice(pos[0], 7*24*time.Hour); uerr != nil {
			return uerr
		}
		fmt.Printf("unbound device for %s; new one-time activation token generated\nnext: cqlan site invite %s --out %s.cqlan\n", pos[0], pos[0], pos[0])
	case "rotate-token":
		if len(pos) != 1 {
			return errors.New("usage: cqlan site rotate-token <name>")
		}
		if c.SiteByName(pos[0]) == nil {
			return fmt.Errorf("site %q not found", pos[0])
		}
		t, err := st.RotateSiteToken(pos[0])
		if err != nil {
			return err
		}
		fmt.Printf("site %s new route-sync token: %s\napi url: %s/api/routes/%s\n", pos[0], t, baseURL(c), t)
	case "invite":
		if len(pos) != 1 {
			return errors.New("usage: cqlan site invite <name> [--out file] [--embed template.exe] [--qr]")
		}
		s := c.SiteByName(pos[0])
		if s == nil {
			return fmt.Errorf("site %q not found", pos[0])
		}
		if st.SiteBound(s.Name) {
			return fmt.Errorf("网关客户端 %s 已绑定设备；请先执行 cqlan site unbind %s 再重新发邀请", s.Name, s.Name)
		}
		key, err := readKey(s.KeyFile)
		if err != nil {
			return fmt.Errorf("read site key: %w", err)
		}
		inv := invite.FromSite(c, *s, key)
		atok, err := st.EnsureActivationToken(s.Name, 7*24*time.Hour)
		if err != nil {
			return err
		}
		inv.ActivationURL = baseURL(c) + "/api/activate"
		inv.ActivationToken = atok
		if rtok, rterr := st.EnsureSiteToken(s.Name); rterr == nil && rtok != "" {
			inv.RoutesURL = baseURL(c) + "/api/routes/" + rtok
		}
		link, err := inv.Link()
		if err != nil {
			return err
		}
		payload, err := inv.MarshalJSONIndent()
		if err != nil {
			return err
		}
		if embedTemplate != "" {
			if outFile == "" {
				return errors.New("--embed requires --out <file.exe>")
			}
			exe, err := os.ReadFile(embedTemplate)
			if err != nil {
				return err
			}
			out, err := invite.EmbedPayload(exe, payload)
			if err != nil {
				return err
			}
			if err := os.WriteFile(outFile, out, 0o755); err != nil {
				return err
			}
			fmt.Printf("wrote %s (%d bytes, invite embedded; sha256 payload verified on client)\n", outFile, len(out))
			return nil
		}
		if outFile != "" {
			if !strings.HasSuffix(strings.ToLower(outFile), ".exe") {
				if err := os.WriteFile(outFile, append(payload, '\n'), 0o600); err != nil {
					return err
				}
				fmt.Printf("wrote %s\n", outFile)
			}
		}
		fmt.Printf("site      : %s (%s)\nserver    : %s\ntunnel_ip : %s\nallow_lan : %v\nlan_cidrs : %s\nroutes    : %s\n\nlink      : %s\n",
			inv.Name, inv.Kind, inv.Server, inv.TunnelIP, inv.AllowLAN, strings.Join(inv.LANCIDRs, ","), strings.Join(inv.Routes, ","), link)
		if qr {
			q, err := asciiQR(link)
			if err != nil {
				return err
			}
			fmt.Print(q)
		}
	default:
		return fmt.Errorf("unknown site subcommand %q", subcmd)
	}
	return nil
}

func isCIDR(s string) bool {
	ip, _, err := net.ParseCIDR(strings.TrimSpace(s))
	return err == nil && ip.To4() != nil
}

// ---------- migrate-legacy ----------

var natRe = regexp.MustCompile(`POSTROUTING\s+-s\s+(\S+)\s+-o\s+\S+\s+-j\s+MASQUERADE`)

func cmdMigrate(args []string) error {
	fs := flag.NewFlagSet("migrate-legacy", flag.ContinueOnError)
	rawgreConf := fs.String("rawgre", "/etc/rawgre-server.conf", "legacy rawgre-server.conf")
	singboxConf := fs.String("singbox", "/etc/sing-box/config.json", "legacy sing-box config.json")
	out := fs.String("config", defaultConfigPath(), "output server.yaml")
	domain := fs.String("domain", "", "public host (default: keep 198712161.xyz)")
	portalURL := fs.String("portal-url", "", "portal base URL")
	admin := fs.String("admin", "admin", "name of the imported VLESS user")
	expires := fs.String("admin-expires", "", "expiry for the imported user")
	localCIDRs := fs.String("local-cidr", "", "comma separated CIDRs directly attached to the server")
	upScript := fs.String("up-script", "/usr/local/bin/rawgre-up.sh", "legacy up script (for extra NAT CIDRs)")
	brandName := fs.String("name", "CQ-LAN", "branding name")
	brandURL := fs.String("url", "", "branding url")
	brandFAQ := fs.String("faq", "", "branding faq url")
	force := fs.Bool("force", false, "overwrite existing config")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfgPath := *out
	if _, err := os.Stat(cfgPath); err == nil && !*force {
		return fmt.Errorf("%s already exists (use --force to overwrite)", cfgPath)
	}
	dir := filepath.Dir(cfgPath)
	keyDir := filepath.Join(dir, "keys")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		return err
	}
	// Read legacy files first (rawgre peers and sing-box inbound).
	c, err := legacy.Migrate(legacy.MigrateOptions{
		RawgreConf:   *rawgreConf,
		SingboxConf:  *singboxConf,
		PublicHost:   *domain,
		PortalURL:    *portalURL,
		LocalCIDRs:   splitCSV(*localCIDRs),
		BrandName:    *brandName,
		BrandURL:     *brandURL,
		BrandFAQ:     *brandFAQ,
		AdminUser:    *admin,
		AdminExpires: *expires,
		KeyDir:       keyDir,
	})
	if err != nil {
		return err
	}
	// Copy site keys into /etc/cqlan/keys.
	peers, err := legacy.ParseRawgrePeers(*rawgreConf)
	if err != nil {
		return err
	}
	origKey := map[string]string{}
	for _, p := range peers {
		origKey[p.Name] = p.KeyFile
	}
	for i := range c.Sites {
		src := origKey[c.Sites[i].Name]
		key, err := readKey(src)
		if err != nil {
			return fmt.Errorf("read key for %s: %w", c.Sites[i].Name, err)
		}
		if len(key) != 64 {
			return fmt.Errorf("key for %s has unexpected length %d", c.Sites[i].Name, len(key))
		}
		if err := config.WriteFileAtomic(c.Sites[i].KeyFile, []byte(key+"\n"), 0o600); err != nil {
			return err
		}
	}
	// Write REALITY private key file.
	if c.VLESS.PrivateKey != "" {
		if err := config.WriteFileAtomic(c.VLESS.PrivateKeyFile, []byte(c.VLESS.PrivateKey+"\n"), 0o600); err != nil {
			return err
		}
	}
	// Preserve legacy extra MASQUERADE sources.
	if b, err := os.ReadFile(*upScript); err == nil {
		for _, m := range natRe.FindAllStringSubmatch(string(b), -1) {
			if m[1] != c.TunnelCIDR && isCIDR(m[1]) {
				c.Rawgre.ExtraNAT = append(c.Rawgre.ExtraNAT, m[1])
			}
		}
		c.Rawgre.ExtraNAT = config.DedupCIDRs(c.Rawgre.ExtraNAT)
	}
	if err := config.Save(cfgPath, c); err != nil {
		return err
	}
	st, err := openState(cfgPath)
	if err != nil {
		return err
	}
	for _, s := range c.Sites {
		if _, err := st.EnsureSiteToken(s.Name); err != nil {
			return err
		}
	}
	fmt.Printf("migrated -> %s\n  public_host : %s\n  portal_url  : %s\n  users       : %d (%s)\n  sites       : %d\n  local_cidrs : %s\n  extra_nat   : %s\n",
		cfgPath, c.PublicHost, c.PortalURL, len(c.Users), c.Users[0].Name, len(c.Sites), strings.Join(c.LocalCIDRs, ","), strings.Join(c.Rawgre.ExtraNAT, ","))
	for _, s := range c.Sites {
		fmt.Printf("    site %-8s kind=%-7s tunnel=%s lan=%s allow_lan=%v\n", s.Name, s.Kind, s.TunnelIP, strings.Join(s.LANCIDRs, ","), s.AllowLAN)
	}
	fmt.Println("review the generated file, then: cqlan apply --write   (add --reload to restart sing-box/rawgre)")
	return nil
}

// ---------- apply ----------

func cmdApply(args []string) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "config path")
	write := fs.Bool("write", false, "write generated artifacts to their target paths")
	noRawgre := fs.Bool("no-rawgre", false, "skip rawgre peers conf")
	noUp := fs.Bool("no-up", false, "skip rawgre-up.sh")
	noSingbox := fs.Bool("no-singbox", false, "skip sing-box config")
	singboxOut := fs.String("singbox-out", "", "sing-box config target (default: vless.config_path)")
	reload := fs.Bool("reload", false, "restart rawgre and sing-box after writing (requires --write)")
	printAll := fs.Bool("print", false, "print generated artifacts to stdout (contains secrets; use with care)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := loadConfig(*cfgPath)
	if err != nil {
		return err
	}
	sbTarget := *singboxOut
	if sbTarget == "" {
		sbTarget = c.VLESS.ConfigPath
	}
	outs, err := apply.Generate(c)
	if err != nil {
		return err
	}
	if *printAll {
		fmt.Println("### rawgre peers:", c.Rawgre.PeersConf)
		fmt.Print(string(outs.RawgrePeers))
		fmt.Println("### rawgre-up.sh:", c.Rawgre.UpScript)
		fmt.Print(string(outs.UpScript))
		if len(outs.SingBox) > 0 {
			fmt.Println("### sing-box:", sbTarget)
			fmt.Print(string(outs.SingBox))
		}
		return nil
	}
	type target struct {
		name string
		path string
		data []byte
		mode os.FileMode
		skip bool
	}
	targets := []target{
		{"rawgre-conf", c.Rawgre.PeersConf, outs.RawgrePeers, 0o600, *noRawgre || !c.Rawgre.Enabled},
		{"rawgre-up", c.Rawgre.UpScript, outs.UpScript, 0o755, *noUp || !c.Rawgre.Enabled},
	}
	if c.Rawgre.DownScript != "" {
		targets = append(targets, target{"rawgre-down", c.Rawgre.DownScript, outs.DownScript, 0o755, !c.Rawgre.Enabled})
	}
	if len(outs.SingBox) > 0 {
		targets = append(targets, target{"sing-box", sbTarget, outs.SingBox, 0o600, *noSingbox})
	}
	if *reload && !*write {
		return errors.New("--reload requires --write")
	}
	for _, t := range targets {
		if t.skip {
			fmt.Printf("- %-11s skipped\n", t.name)
			continue
		}
		old, _ := os.ReadFile(t.path)
		changed := !bytes.Equal(old, t.data)
		stateTxt := "unchanged"
		if changed {
			stateTxt = "CHANGED"
		}
		if !*write {
			fmt.Printf("* %-11s %s  %s (%d bytes)\n", t.name, t.path, stateTxt, len(t.data))
			continue
		}
		if !changed {
			fmt.Printf("= %-11s %s unchanged\n", t.name, t.path)
			continue
		}
		if len(old) > 0 {
			backup := t.path + ".bak-" + time.Now().Format("20060102-150405")
			if err := config.WriteFileAtomic(backup, old, t.mode); err != nil {
				return fmt.Errorf("backup %s: %w", t.path, err)
			}
			fmt.Printf("~ backup %s\n", backup)
		}
		if err := config.WriteFileAtomic(t.path, t.data, t.mode); err != nil {
			return err
		}
		fmt.Printf("+ wrote %-11s %s (%d bytes)\n", t.name, t.path, len(t.data))
	}
	if *reload {
		fmt.Println("reload: restarting sing-box and rawgre ...")
		if c.VLESS.Enabled {
			if err := apply.RestartServiceFor(c, "sing-box"); err != nil {
				return fmt.Errorf("restart sing-box: %w", err)
			}
		}
		if c.Rawgre.Enabled {
			if err := apply.RestartServiceFor(c, "rawgre"); err != nil {
				return fmt.Errorf("restart rawgre: %w", err)
			}
		}
		fmt.Println("reloaded")
	}
	if !*write {
		fmt.Println("(dry run; add --write to apply)")
	}
	return nil
}

func runSystemctl(verb, unit string) error {
	// Only invoke systemctl when present; tests run on non-systemd hosts.
	if _, err := os.Stat("/bin/systemctl"); err != nil {
		if _, err2 := os.Stat("/usr/bin/systemctl"); err2 != nil {
			return fmt.Errorf("systemctl not found")
		}
	}
	cmd := exec.Command("systemctl", verb, unit)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// sortSiteNames is a tiny helper for deterministic output in tests.
func sortSiteNames(c *config.Config) []string {
	names := make([]string, 0, len(c.Sites))
	for _, s := range c.Sites {
		names = append(names, s.Name)
	}
	sort.Strings(names)
	return names
}

// ---------- portal ----------

func cmdPortal(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: cqlan portal set-password|clear-password|show")
	}
	subcmd := args[0]
	fs := flag.NewFlagSet("portal "+subcmd, flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "config path")
	user := fs.String("user", "admin", "portal login username")
	pw := fs.String("password", "", "password (generated when omitted)")
	var links multiFlag
	if subcmd == "set-links" {
		fs.Var(&links, "link", "name=url (repeatable) replacing the portal quick links")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	c, err := loadConfig(*cfgPath)
	if err != nil {
		return err
	}
	switch subcmd {
	case "set-password":
		password := *pw
		generated := false
		if password == "" {
			password = config.GenerateToken()[:16]
			generated = true
		}
		if len(password) < 8 {
			return errors.New("password must be at least 8 characters")
		}
		c.Portal.Username = *user
		c.Portal.PasswordSHA256 = config.HashPassword(password)
		if err := config.Save(*cfgPath, c); err != nil {
			return err
		}
		fmt.Printf("portal login enabled for user %q\n", c.Portal.Username)
		if generated {
			fmt.Printf("generated password: %s\n", password)
		}
		fmt.Println("note: unchanged for LAN/VPN clients; public clients now get a Basic-auth prompt")
		fmt.Println("restart cqlan to apply: " + restartHint(c, "cqlan"))
	case "clear-password":
		c.Portal.PasswordSHA256 = ""
		if err := config.Save(*cfgPath, c); err != nil {
			return err
		}
		fmt.Println("portal password cleared: portal/API are available from LAN/VPN only")
	case "set-links":
		var out []config.PortalLink
		for _, raw := range links {
			i := strings.Index(raw, "=")
			if i <= 0 || i == len(raw)-1 {
				return fmt.Errorf("bad --link %q (want name=url)", raw)
			}
			name, url := strings.TrimSpace(raw[:i]), strings.TrimSpace(raw[i+1:])
			if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
				return fmt.Errorf("bad --link url %q", url)
			}
			out = append(out, config.PortalLink{Name: name, URL: url})
		}
		c.Portal.QuickLinks = out
		if err := config.Save(*cfgPath, c); err != nil {
			return err
		}
		fmt.Printf("saved %d quick links\n", len(out))
		fmt.Println("note: restart cqlan to apply: " + restartHint(c, "cqlan"))
	case "show":
		fmt.Printf("portal_url      : %s\npublic host     : %s\nlisten          : %s\nportal username : %s\npassword set    : %v\n",
			baseURL(c), c.PublicHost, c.Portal.Listen, c.Portal.Username, c.Portal.PasswordSHA256 != "")
		for _, l := range c.Portal.QuickLinks {
			fmt.Printf("quick link      : %s -> %s\n", l.Name, l.URL)
		}
	default:
		return fmt.Errorf("unknown portal subcommand %q", subcmd)
	}
	return nil
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

// printAutoSync applies pending config changes to managed services (sing-box /
// rawgre) and prints what happened. Skipped silently when targets are absent.
func printAutoSync(c *config.Config) {
	rep := apply.AutoSync(c)
	for _, m := range rep.Messages {
		fmt.Println("auto-apply:", m)
	}
}

// ---------- config ----------

func setConfigValue(c *config.Config, key, val string) error {
	parseBool := func(v string) (bool, error) {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1", "yes", "on":
			return true, nil
		case "false", "0", "no", "off":
			return false, nil
		}
		return false, fmt.Errorf("expected true/false, got %q", v)
	}
	switch key {
	case "rawgre.enabled":
		b, err := parseBool(val)
		if err != nil {
			return err
		}
		c.Rawgre.Enabled = b
	case "vless.enabled":
		b, err := parseBool(val)
		if err != nil {
			return err
		}
		c.VLESS.Enabled = b
	case "rawgre.srcif":
		c.Rawgre.SrcIf = val
	case "rawgre.iface":
		c.Rawgre.Iface = val
	case "rawgre.peers_conf":
		c.Rawgre.PeersConf = val
	case "rawgre.up_script":
		c.Rawgre.UpScript = val
	case "rawgre.down_script":
		c.Rawgre.DownScript = val
	case "service.control":
		c.Service.Control = val
	case "vless.config_path":
		c.VLESS.ConfigPath = val
	case "vless.listen":
		c.VLESS.Listen = val
	case "vless.public_port":
		var p int
		if _, err := fmt.Sscanf(val, "%d", &p); err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("bad port %q", val)
		}
		c.VLESS.PublicPort = p
	case "portal.listen":
		c.Portal.Listen = val
	case "portal.downloads_dir":
		c.Portal.DownloadsDir = val
	case "portal_url":
		c.PortalURL = val
	case "public_host":
		c.PublicHost = val
	case "state_path":
		c.StatePath = val
	case "local_cidrs":
		c.LocalCIDRs = splitCSV(val)
	default:
		return fmt.Errorf("key %q is not settable via CLI (edit %s directly)", key, config.DefaultConfigPath)
	}
	return c.Validate()
}

func cmdConfig(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: cqlan config get <key> | cqlan config set <key> <value>")
	}
	switch args[0] {
	case "set":
		if len(args) < 3 {
			return errors.New("usage: cqlan config set <key> <value>")
		}
		fs := flag.NewFlagSet("config set", flag.ContinueOnError)
		cfgPath := fs.String("config", defaultConfigPath(), "config path")
		if err := fs.Parse(args[3:]); err != nil {
			return err
		}
		c, err := loadConfig(*cfgPath)
		if err != nil {
			return err
		}
		if err := setConfigValue(c, args[1], args[2]); err != nil {
			return err
		}
		if err := config.Save(*cfgPath, c); err != nil {
			return err
		}
		fmt.Printf("set %s = %s\n", args[1], args[2])
		return nil
	case "get":
		if len(args) < 2 {
			return errors.New("usage: cqlan config get <key>")
		}
		fs := flag.NewFlagSet("config get", flag.ContinueOnError)
		cfgPath := fs.String("config", defaultConfigPath(), "config path")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		c, err := loadConfig(*cfgPath)
		if err != nil {
			return err
		}
		val, ok := configValue(c, *cfgPath, args[1])
		if !ok {
			return fmt.Errorf("unknown config key %q", args[1])
		}
		fmt.Println(val)
		return nil
	default:
		return fmt.Errorf("unknown config subcommand %q", args[0])
	}
}

func configValue(c *config.Config, cfgPath, key string) (string, bool) {
	b := func(v bool) string {
		if v {
			return "true"
		}
		return "false"
	}
	switch key {
	case "public_host":
		return c.PublicHost, true
	case "portal_url":
		return baseURL(c), true
	case "tunnel_cidr":
		return c.TunnelCIDR, true
	case "tunnel_ip":
		return c.TunnelIP, true
	case "local_cidrs":
		return strings.Join(c.LocalCIDRs, ","), true
	case "state_path":
		return statePathFor(cfgPath), true
	case "vless.enabled":
		return b(c.VLESS.Enabled), true
	case "vless.listen":
		return c.VLESS.Listen, true
	case "vless.public_port":
		return fmt.Sprint(c.VLESS.PublicPort), true
	case "vless.config_path":
		return c.VLESS.ConfigPath, true
	case "rawgre.enabled":
		return b(c.Rawgre.Enabled), true
	case "rawgre.iface":
		return c.Rawgre.Iface, true
	case "rawgre.srcif":
		return c.Rawgre.SrcIf, true
	case "rawgre.peers_conf":
		return c.Rawgre.PeersConf, true
	case "rawgre.up_script":
		return c.Rawgre.UpScript, true
	case "rawgre.down_script":
		return c.Rawgre.DownScript, true
	case "service.control":
		return c.Service.Control, true
	case "portal.listen":
		return c.Portal.Listen, true
	case "portal.downloads_dir":
		return c.Portal.DownloadsDir, true
	case "portal.username":
		return c.Portal.Username, true
	case "config_path":
		return cfgPath, true
	}
	return "", false
}
