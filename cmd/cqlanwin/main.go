//go:build windows

// CQ-LAN Windows single-file gateway client.
package main

import (
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cqiot/cqlan/internal/invite"
	"github.com/cqiot/cqlan/internal/winclient"
)

func usage() {
	fmt.Print(`CQ-LAN Windows 网关客户端（单文件）

用法：
  CQ-LAN.exe import FILE.cqlan | --link cqlan://v1/... [--config FILE]
  CQ-LAN.exe run [--config FILE] [--no-browser]      # 前台运行（连接隧道 + 状态页）
  CQ-LAN.exe status [--json] [--config FILE]
  CQ-LAN.exe show [--json] [--config FILE]
  CQ-LAN.exe set [--config FILE] key=value ...
  CQ-LAN.exe cleanup [--config FILE]                 # 清理路由 / WinNAT / 转发 / 防火墙规则
  CQ-LAN.exe selftest                                # 自检（内嵌组件/配置）
  CQ-LAN.exe version

默认配置：%ProgramData%\CQ-LAN\config.json（可用 --config 或环境变量 CQLANWIN_CONFIG 覆盖）
首次运行：双击专属 exe（内嵌邀请）或先 import，再 run。
`)
}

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
		fmt.Println("cqlan-win", winclient.Version)
	case "help", "-h", "--help":
		usage()
	case "import":
		err = cmdImport(args)
	case "run":
		err = cmdRun(args)
	case "status":
		err = cmdStatus(args)
	case "show":
		err = cmdShow(args)
	case "set":
		err = cmdSet(args)
	case "cleanup":
		err = cmdCleanup(args)
	case "selftest":
		err = cmdSelftest()
	default:
		fmt.Fprintf(os.Stderr, "未知命令: %s\n\n", cmd)
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(1)
	}
}

func cmdImport(args []string) error {
	cfg := winclient.DefaultConfigPath()
	link := ""
	var pos []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--config":
			if i+1 < len(args) {
				cfg = args[i+1]
				i++
			}
		case strings.HasPrefix(a, "--config="):
			cfg = strings.TrimPrefix(a, "--config=")
		case a == "--link":
			if i+1 < len(args) {
				link = args[i+1]
				i++
			}
		case strings.HasPrefix(a, "--link="):
			link = strings.TrimPrefix(a, "--link=")
		default:
			pos = append(pos, a)
		}
	}
	arg := link
	if arg == "" {
		if len(pos) != 1 {
			return fmt.Errorf("用法: CQ-LAN.exe import FILE.cqlan | --link cqlan://v1/...")
		}
		arg = pos[0]
	}
	inv, err := winclient.ParseInviteArg(arg)
	if err != nil {
		return fmt.Errorf("解析邀请失败: %w", err)
	}
	c, p, err := winclient.ImportInvite(cfg, inv)
	if err != nil {
		return err
	}
	fmt.Printf("已导入邀请：站点 %s\n  配置文件   : %s\n  服务端     : %s\n  隧道 IP    : %s\n  共享局域网 : %v %v\n  路由同步   : %v\n  设备激活   : %v\n  密钥文件   : %s\n",
		c.Name, cfg, c.Server, c.TunnelIP, c.AllowLAN, c.LANCIDRs, c.RoutesURL != "", c.ActivationToken != "", p.KeyFile)
	if c.ActivationToken != "" {
		fmt.Println("提示：首次运行会自动激活并绑定本机设备（激活码一次性）")
	}
	fmt.Printf("下一步：CQ-LAN.exe run --config %s\n", cfg)
	return nil
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	cfg := fs.String("config", winclient.DefaultConfigPath(), "config path")
	noBrowser := fs.Bool("no-browser", false, "do not open the status page in browser")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return winclient.Run(*cfg, winclient.RunOptions{OpenBrowser: !*noBrowser})
}

func readStatus(cfgPath string) map[string]any {
	c, err := winclient.LoadConfig(cfgPath)
	if err != nil {
		return map[string]any{"state": "stopped", "error": err.Error(), "client_version": winclient.Version}
	}
	p := winclient.PathsFor(cfgPath, c)
	b, err := os.ReadFile(p.StatusFile)
	if err != nil {
		return map[string]any{"state": "stopped", "name": c.Name, "server": c.Server, "tunnel_ip": c.TunnelIP, "allow_lan": c.AllowLAN, "client_version": winclient.Version, "time": time.Now().Format("2006-01-02 15:04:05")}
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return map[string]any{"state": "stopped"}
	}
	return m
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	cfg := fs.String("config", winclient.DefaultConfigPath(), "config path")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	st := readStatus(*cfg)
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(st)
	}
	str := func(k string) string {
		v, ok := st[k]
		if !ok || v == nil {
			return "—"
		}
		switch x := v.(type) {
		case string:
			if x == "" {
				return "—"
			}
			return x
		case bool:
			if x {
				return "是"
			}
			return "否"
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64)
		default:
			b, _ := json.Marshal(x)
			return string(b)
		}
	}
	stateTxt := map[string]string{"connected": "已连接", "connecting": "连接中", "disconnected": "未连接", "stopped": "未运行"}[str("state")]
	if stateTxt == "" {
		stateTxt = str("state")
	}
	act := map[string]string{"activated": "已绑定设备", "pending": "待激活", "legacy": "旧版未绑定（PSK）"}[str("activation")]
	fmt.Printf("CQ-LAN 网关客户端 %s  站点 %s\n", str("client_version"), str("name"))
	fmt.Printf("  状态       : %s\n", stateTxt)
	fmt.Printf("  服务端     : %s\n", str("server"))
	fmt.Printf("  隧道 IP    : %s\n", str("tunnel_ip"))
	fmt.Printf("  外层源地址 : %s\n", str("srcif"))
	fmt.Printf("  本机局域网 : %s %s\n", str("lan_if"), str("lan_ip"))
	fmt.Printf("  共享局域网 : %s\n", str("allow_lan"))
	fmt.Printf("  设备激活   : %s\n", act)
	if r, ok := st["routes"]; ok {
		b, _ := json.Marshal(r)
		var rs []string
		_ = json.Unmarshal(b, &rs)
		fmt.Printf("  路由       : %s (来源 %s, rev %s)\n", strings.Join(rs, ", "), str("routes_source"), str("routes_rev"))
	}
	if e := str("last_error"); e != "—" {
		fmt.Printf("  最近错误   : %s\n", e)
	}
	fmt.Printf("  状态页     : http://%s/\n", str("web_listen"))
	return nil
}

func cmdShow(args []string) error {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	cfg := fs.String("config", winclient.DefaultConfigPath(), "config path")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := winclient.LoadConfig(*cfg)
	if err != nil {
		return err
	}
	if *asJSON {
		cc := *c
		cc.Key = winclient.MaskKey(cc.Key)
		if cc.ActivationToken != "" {
			cc.ActivationToken = "***"
		}
		if cc.Web.Password != "" {
			cc.Web.Password = "***"
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(cc)
	}
	fmt.Printf("配置文件 : %s\n站点     : %s\n服务端   : %s\n隧道 IP  : %s\n密钥     : %s（指纹 %s）\n共享局域网: %v %v\n路由     : %s\n路由同步 : %v\n激活     : %v\n状态页   : http://%s/\n",
		*cfg, c.Name, c.Server, c.TunnelIP, winclient.MaskKey(c.Key), winclient.KeyFingerprint(c.Key),
		c.AllowLAN, c.LANCIDRs, strings.Join(c.Routes, ", "), c.RoutesURL != "", c.ActivationToken != "", c.Web.Listen)
	return nil
}

func cmdSet(args []string) error {
	fs := flag.NewFlagSet("set", flag.ContinueOnError)
	cfgPath := fs.String("config", winclient.DefaultConfigPath(), "config path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("用法: CQ-LAN.exe set key=value ...（key 如 allow_lan=true lan_cidrs=192.168.1.0/24 routes=...）")
	}
	c, err := winclient.LoadConfig(*cfgPath)
	if err != nil {
		return err
	}
	split := func(v string) []string {
		return strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == ';' })
	}
	for _, kv := range fs.Args() {
		i := strings.Index(kv, "=")
		if i <= 0 {
			return fmt.Errorf("格式错误: %q（应为 key=value）", kv)
		}
		k, v := kv[:i], kv[i+1:]
		switch k {
		case "name":
			c.Name = v
		case "server":
			c.Server = v
		case "key":
			if _, err := hex.DecodeString(v); err != nil || len(v) != 64 {
				return fmt.Errorf("key 必须是 64 位十六进制")
			}
			c.Key = strings.ToLower(v)
		case "tunnel_ip":
			c.TunnelIP = v
		case "hub_tun":
			c.HubTun = v
		case "routes":
			c.Routes = split(v)
		case "routes_url":
			c.RoutesURL = v
		case "activation_url":
			c.ActivationURL = v
		case "activation_token":
			c.ActivationToken = v
		case "allow_lan":
			b, err := strconv.ParseBool(strings.ToLower(strings.TrimSpace(v)))
			if err != nil {
				return fmt.Errorf("allow_lan 需要 true/false")
			}
			c.AllowLAN = b
		case "lan_cidrs":
			c.LANCIDRs = split(v)
		case "dns_resolver":
			c.DNSResolver = v
		case "mtu":
			n, err := strconv.Atoi(v)
			if err != nil {
				return fmt.Errorf("mtu 需要数字")
			}
			c.MTU = n
		case "keepalive":
			c.Keepalive = v
		case "srcif":
			c.SrcIf = v
		case "lan_if":
			c.LANIf = v
		case "lan_ip":
			c.LANIP = v
		case "probe_targets":
			c.ProbeTargets = split(v)
		case "web_listen":
			c.Web.Listen = v
		case "web_password":
			c.Web.Password = v
		default:
			return fmt.Errorf("未知字段 %q", k)
		}
	}
	if err := winclient.SaveConfig(*cfgPath, c); err != nil {
		return err
	}
	p := winclient.PathsFor(*cfgPath, c)
	_ = os.WriteFile(p.KeyFile, []byte(c.Key+"\n"), 0o600)
	fmt.Println("已保存", *cfgPath, "（运行中请重启客户端使其生效）")
	return nil
}

func cmdCleanup(args []string) error {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	cfg := fs.String("config", winclient.DefaultConfigPath(), "config path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := winclient.Cleanup(*cfg); err != nil {
		return err
	}
	fmt.Println("已清理隧道路由、WinNAT、接口转发与防火墙规则")
	return nil
}

func cmdSelftest() error {
	var invOK bool
	if inv, ok := winclient.EmbeddedInvite(); ok {
		invOK = inv.Validate() == nil
	}
	cfgState := "未配置"
	if _, err := winclient.LoadConfig(winclient.DefaultConfigPath()); err == nil {
		cfgState = "已配置"
	}
	fmt.Printf("cqlan-win %s\n内嵌 wintun.dll sha256: %s\n内嵌邀请: %v\n默认配置: %s\n",
		winclient.Version, winclient.WintunSHA256, invOK, cfgState)
	if invOK {
		inv, _ := winclient.EmbeddedInvite()
		fmt.Printf("邀请站点: %s -> %s\n", inv.Name, inv.Server)
	}
	var _ invite.Invite
	return nil
}
