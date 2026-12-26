// Command cqgw is the CQ-LAN gateway client core used on OpenWrt, Synology,
// fnOS, generic Linux and (same schema) the Windows client.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/cqiot/cqlan/internal/gateway"
	"github.com/cqiot/cqlan/internal/invite"
)

// Version is stamped by the release build.
var Version = "0.8.0-dev"

func main() {
	gateway.ClientVersion = Version
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	var err error
	switch cmd {
	case "version", "-v", "--version":
		fmt.Println("cqgw", Version)
	case "help", "-h", "--help":
		usage()
	case "run":
		err = cmdRun(args)
	case "import":
		err = cmdImport(args)
	case "status":
		err = cmdStatus(args)
	case "show":
		err = cmdShow(args)
	case "set":
		err = cmdSet(args)
	case "cleanup":
		err = cmdCleanup(args)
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

func defaultConfigPath() string {
	if p := os.Getenv("CQGW_CONFIG"); p != "" {
		return p
	}
	return gateway.DefaultConfigPath
}

func usage() {
	fmt.Print(`cqgw - CQ-LAN gateway client

Usage:
  cqgw run --config FILE                      # 守护进程：隧道/激活/路由同步/allow_lan/状态页
  cqgw import FILE.cqlan|--link cqlan://... [--config FILE]
  cqgw status [--json] [--config FILE]        # 查看运行状态（读取状态文件）
  cqgw show [--json] [--config FILE]          # 当前配置（密钥脱敏）
  cqgw set [--config FILE] key=value ...
  cqgw cleanup [--config FILE]                # 清理防火墙规则与路由（卸载/排障）
  cqgw version

Config keys for set:
  allow_lan=true|false  lan_cidrs=cidr,..  routes=cidr,..  probe_targets=ip,..
  server=host  key=<64hex>  tunnel_ip=ip/24  routes_url=url
  activation_url=url  activation_token=tok  dns_resolver=ip  mtu=1400
  keepalive=10s  iface=rawgre0  srcif=eth0  lan_if=br-lan  lan_ip=ip
  web_listen=0.0.0.0:8099|unix:/path/app.sock  web_prefix=/app/rawgrefnos  web_password=pw
`)
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	cfg := fs.String("config", defaultConfigPath(), "config path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return gateway.Run(*cfg)
}

func parseInviteArg(v string) (invite.Invite, error) {
	if strings.HasPrefix(strings.TrimSpace(v), invite.LinkPrefix) {
		return invite.ParseLink(strings.TrimSpace(v))
	}
	b, err := os.ReadFile(v)
	if err != nil {
		return invite.Invite{}, err
	}
	trimmed := strings.TrimSpace(string(b))
	if strings.HasPrefix(trimmed, invite.LinkPrefix) {
		return invite.ParseLink(trimmed)
	}
	return invite.ParseJSON(b)
}

func cmdImport(args []string) error {
	cfg := defaultConfigPath()
	link := ""
	positional := []string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--config" || a == "-config":
			if i+1 >= len(args) {
				return errors.New("--config needs a value")
			}
			cfg = args[i+1]
			i++
		case strings.HasPrefix(a, "--config="):
			cfg = strings.TrimPrefix(a, "--config=")
		case a == "--link" || a == "-link":
			if i+1 >= len(args) {
				return errors.New("--link needs a value")
			}
			link = args[i+1]
			i++
		case strings.HasPrefix(a, "--link="):
			link = strings.TrimPrefix(a, "--link=")
		case a == "-h" || a == "--help":
			fmt.Println("usage: cqgw import FILE.cqlan | --link cqlan://... [--config FILE]")
			return nil
		case strings.HasPrefix(a, "-"):
			return fmt.Errorf("unknown option %q", a)
		default:
			positional = append(positional, a)
		}
	}
	arg := link
	if arg == "" {
		if len(positional) != 1 {
			return errors.New("usage: cqgw import FILE.cqlan | --link cqlan://... [--config FILE]")
		}
		arg = positional[0]
	}
	inv, err := parseInviteArg(arg)
	if err != nil {
		return fmt.Errorf("parse invite: %w", err)
	}
	c, p, err := gateway.ImportInvite(cfg, inv)
	if err != nil {
		return err
	}
	fmt.Printf("imported invite for site %s\n  config          : %s\n  server          : %s\n  tunnel_ip       : %s\n  allow_lan       : %v (lan %v)\n  routes          : %s\n  route sync      : %v\n  activation      : %v\n  key file        : %s\n  device key      : %s\n",
		c.Name, cfg, c.Server, c.TunnelIP, c.AllowLAN, c.LANCIDs(), strings.Join(c.Routes, ","), c.RoutesURL != "", c.ActivationToken != "", p.KeyFile, p.DeviceKey)
	if c.ActivationToken != "" {
		fmt.Println("note: the one-time activation token will be consumed on first start")
	}
	fmt.Printf("next: cqgw run --config %s\n", cfg)
	return nil
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "config path")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := gateway.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	p := gateway.PathsFor(*cfgPath, c)
	b, rerr := os.ReadFile(p.StatusFile)
	if rerr != nil {
		if *asJSON {
			st := gateway.Status{Time: time.Now().Format("2006-01-02 15:04:05"), ClientVersion: Version, ConfigPath: *cfgPath, Name: c.Name, Server: c.Server, TunnelIP: c.TunnelIP, State: "stopped", AllowLAN: c.AllowLAN, Routes: c.Routes, Probes: []gateway.ProbeResult{}}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(st)
		}
		fmt.Printf("cqgw 未在运行（没有 %s）\n  config : %s\n  site   : %s\n  server : %s\n  tunnel : %s\n", p.StatusFile, *cfgPath, c.Name, c.Server, c.TunnelIP)
		fmt.Printf("提示：启动服务后重试（systemctl start cqgw / /etc/init.d/cqgw start / cqgw run --config %s）\n", *cfgPath)
		return nil
	}
	if *asJSON {
		os.Stdout.Write(b)
		return nil
	}
	var st gateway.Status
	if err := json.Unmarshal(b, &st); err != nil {
		return err
	}
	stateTxt := map[string]string{"connected": "已连接", "connecting": "连接中", "disconnected": "未连接", "stopped": "已停止"}[st.State]
	if stateTxt == "" {
		stateTxt = st.State
	}
	actTxt := map[string]string{"activated": "已绑定设备", "pending": "待激活", "legacy": "旧版未绑定"}[st.Activation]
	fmt.Printf("CQ-LAN 网关客户端 %s  站点 %s\n", st.ClientVersion, st.Name)
	fmt.Printf("  状态       : %s (rawgre pid %d)\n", stateTxt, st.RawgrePID)
	fmt.Printf("  服务端     : %s\n", st.Server)
	fmt.Printf("  隧道 IP    : %s\n", st.TunnelIP)
	fmt.Printf("  外层网卡   : %s\n", st.SrcIf)
	fmt.Printf("  本机局域网 : %s %s\n", st.LANIf, st.LANIP)
	fmt.Printf("  allow_lan  : %v\n", st.AllowLAN)
	fmt.Printf("  设备激活   : %s\n", actTxt)
	fmt.Printf("  路由       : %s (来源 %s, rev %d)\n", strings.Join(st.Routes, ", "), st.RoutesSource, st.RoutesRev)
	if st.RoutesError != "" {
		fmt.Printf("  路由错误   : %s\n", st.RoutesError)
	}
	if st.LastError != "" {
		fmt.Printf("  最近错误   : %s\n", st.LastError)
	}
	for _, pr := range st.Probes {
		if pr.OK {
			fmt.Printf("  探测 %-16s: %.1f ms (%s)\n", pr.Target, pr.RTTms, pr.CheckedAt)
		} else {
			fmt.Printf("  探测 %-16s: 不可达 (%s)\n", pr.Target, pr.CheckedAt)
		}
	}
	fmt.Printf("  状态页     : http://%s/\n", c.Web.Listen)
	return nil
}

func cmdShow(args []string) error {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "config path")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := gateway.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	shown := *c
	shown.Key = gateway.MaskKey(shown.Key)
	if shown.ActivationToken != "" {
		shown.ActivationToken = "***"
	}
	if shown.Web.Password != "" {
		shown.Web.Password = "***"
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(shown)
	}
	fmt.Printf("配置 %s\n  name=%s server=%s tunnel_ip=%s\n  key=%s (%s) routes=%v allow_lan=%v lan_cidrs=%v\n  routes_url=%s activation=%v\n  iface=%s srcif=%s lan_if=%s lan_ip=%s\n  web.listen=%s password_set=%v\n",
		*cfgPath, shown.Name, shown.Server, shown.TunnelIP, shown.Key, gateway.KeyFingerprint(c.Key), shown.Routes, shown.AllowLAN, shown.LANCIDs(), shown.RoutesURL, shown.ActivationURL != "", shown.Iface, shown.SrcIf, shown.LANIf, shown.LANIP, shown.Web.Listen, c.Web.Password != "")
	return nil
}

func cmdSet(args []string) error {
	fs := flag.NewFlagSet("set", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "config path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pairs := map[string]string{}
	for _, a := range fs.Args() {
		i := strings.Index(a, "=")
		if i <= 0 {
			return fmt.Errorf("bad assignment %q (want key=value)", a)
		}
		pairs[a[:i]] = a[i+1:]
	}
	if len(pairs) == 0 {
		return errors.New("usage: cqgw set [--config FILE] key=value ...")
	}
	c, err := gateway.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	oldTok := c.ActivationToken
	if err := gateway.ApplyKV(c, pairs); err != nil {
		return err
	}
	if err := gateway.SaveConfig(*cfgPath, c); err != nil {
		return err
	}
	p := gateway.PathsFor(*cfgPath, c)
	if err := gateway.WriteKeyFile(p.KeyFile, c.Key); err != nil {
		return err
	}
	if c.ActivationToken != oldTok && c.ActivationToken != "" {
		_ = os.Remove(p.Marker)
	}
	fmt.Println("saved", *cfgPath)
	// notify a running daemon
	if b, err := os.ReadFile(p.PIDFile); err == nil {
		var pid int
		if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &pid); err == nil && pid > 0 {
			if err := notifyDaemon(pid); err == nil {
				fmt.Printf("notified running daemon (pid %d) to reload\n", pid)
			}
		}
	}
	return nil
}

func cmdCleanup(args []string) error {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "config path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	iface := gateway.DefaultIface
	var c *gateway.Config
	if cc, err := gateway.LoadConfig(*cfgPath); err == nil {
		c = cc
		iface = cc.Iface
	}
	if err := gateway.CleanupRules(iface); err != nil {
		fmt.Fprintln(os.Stderr, "warning:", err)
	}
	if c != nil {
		p := gateway.PathsFor(*cfgPath, c)
		rm := &gateway.RouteManager{Iface: iface, StatePath: p.RoutesState}
		rm.Cleanup()
	}
	fmt.Println("cleaned firewall rules and routes for interface", iface)
	return nil
}
