package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/cqiot/cqlan/internal/config"
)

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok | warn | fail | skip
	Detail string `json:"detail"`
}

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfigPath(), "config path")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := loadConfig(*cfgPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	checks := runDoctor(c, *cfgPath)
	fails := 0
	for _, ck := range checks {
		if ck.Status == "fail" {
			fails++
		}
	}
	if *asJSON {
		b, _ := json.MarshalIndent(map[string]any{
			"ok":     fails == 0,
			"checks": checks,
		}, "", "  ")
		fmt.Println(string(b))
	} else {
		icon := map[string]string{"ok": "✅", "warn": "⚠️ ", "fail": "❌", "skip": "➖"}
		fmt.Printf("cqlan doctor  (%s)\n\n", *cfgPath)
		for _, ck := range checks {
			fmt.Printf("%s %-22s %s\n", icon[ck.Status], ck.Name, ck.Detail)
		}
		fmt.Println()
		if fails == 0 {
			fmt.Println("结果：核心检查全部通过")
		} else {
			fmt.Printf("结果：%d 项未通过，请按上面提示修复\n", fails)
		}
	}
	if fails > 0 {
		return fmt.Errorf("%d check(s) failed", fails)
	}
	return nil
}

func runDoctor(c *config.Config, cfgPath string) []doctorCheck {
	var out []doctorCheck
	add := func(name, status, detail string) {
		out = append(out, doctorCheck{Name: name, Status: status, Detail: detail})
	}

	// config sanity
	if err := c.Validate(); err != nil {
		add("config", "fail", "配置校验失败: "+err.Error())
	} else {
		add("config", "ok", fmt.Sprintf("配置有效（%s，vless=%v rawgre=%v）", filepath.Base(cfgPath), c.VLESS.Enabled, c.Rawgre.Enabled))
	}

	// cqlan process + health endpoint
	if procRunning("cqlan") {
		add("process cqlan", "ok", "cqlan serve 正在运行")
	} else {
		add("process cqlan", "fail", "cqlan 未在运行（systemctl start cqlan / /etc/init.d/cqlan start）")
	}
	if host, port, err := net.SplitHostPort(c.Portal.Listen); err == nil {
		probeHost := host
		if probeHost == "" || probeHost == "0.0.0.0" || probeHost == "::" {
			probeHost = "127.0.0.1"
		}
		url := "http://" + net.JoinHostPort(probeHost, port) + "/healthz"
		cli := &http.Client{Timeout: 2 * time.Second}
		resp, herr := cli.Get(url)
		if herr == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				add("portal healthz", "ok", url+" → 200")
			} else {
				add("portal healthz", "fail", fmt.Sprintf("%s → %d", url, resp.StatusCode))
			}
		} else {
			add("portal healthz", "fail", fmt.Sprintf("%s 不可达: %v", url, herr))
		}
	}

	// rawgre
	if !c.Rawgre.Enabled {
		add("rawgre", "skip", "已禁用（只跑 VLESS 通道）")
	} else {
		if bin := findBinary("rawgre"); bin != "" {
			add("rawgre binary", "ok", bin)
		} else {
			add("rawgre binary", "fail", "未找到 rawgre 可执行文件")
		}
		if procRunning("rawgre") {
			add("process rawgre", "ok", "rawgre 服务端正在运行")
		} else {
			add("process rawgre", "fail", "rawgre 未在运行")
		}
		if fi, err := os.Stat("/dev/net/tun"); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
			add("/dev/net/tun", "ok", "TUN 设备可用")
		} else {
			add("/dev/net/tun", "fail", "缺少 TUN 设备。LXC 容器请给 CT 添加: lxc.mount.entry: /dev/net/tun dev/net/tun none bind,optional,create=file 与 lxc.cgroup2.devices.allow: c 10:200 rwm")
		}
		if b, err := os.ReadFile("/proc/sys/net/ipv4/ip_forward"); err == nil && strings.TrimSpace(string(b)) == "1" {
			add("ip_forward", "ok", "net.ipv4.ip_forward=1")
		} else {
			add("ip_forward", "warn", "未开启；执行 sysctl -w net.ipv4.ip_forward=1 或运行 rawgre-up.sh")
		}
		if findBinary("iptables") != "" {
			add("nat backend", "ok", "iptables "+findBinary("iptables"))
		} else if findBinary("nft") != "" {
			add("nat backend", "ok", "nftables "+findBinary("nft"))
		} else {
			add("nat backend", "fail", "既没有 iptables 也没有 nft，无法做转发/NAT")
		}
		if _, err := os.Stat(c.Rawgre.PeersConf); err == nil {
			add("peers config", "ok", c.Rawgre.PeersConf)
		} else {
			add("peers config", "fail", c.Rawgre.PeersConf+" 不存在（cqlan apply --write）")
		}
		if fi, err := os.Stat(c.Rawgre.UpScript); err == nil && fi.Mode()&0o111 != 0 {
			add("up script", "ok", c.Rawgre.UpScript)
		} else {
			add("up script", "fail", c.Rawgre.UpScript+" 不存在或不可执行（cqlan apply --write）")
		}
		if ifi, err := net.InterfaceByName(c.Rawgre.Iface); err != nil {
			add("tunnel interface", "fail", fmt.Sprintf("网卡 %s 不存在（rawgre 未启动或 up 脚本未执行）", c.Rawgre.Iface))
		} else {
			found := false
			if addrs, aerr := ifi.Addrs(); aerr == nil {
				for _, a := range addrs {
					if ipn, ok := a.(*net.IPNet); ok && ipn.IP.String() == c.TunnelIP {
						found = true
					}
				}
			}
			if found {
				add("tunnel interface", "ok", fmt.Sprintf("%s = %s", c.Rawgre.Iface, c.TunnelIP))
			} else {
				add("tunnel interface", "warn", fmt.Sprintf("%s 存在但未配置 %s（重跑 %s）", c.Rawgre.Iface, c.TunnelIP, c.Rawgre.UpScript))
			}
		}
		// routing table for site LANs
		if out, err := exec.Command("ip", "-4", "route", "show").Output(); err == nil {
			missing := 0
			for _, r := range c.ServerRoutes() {
				// `ip route` prints single-host routes without the /32 suffix.
				if strings.Contains(string(out), r) || (strings.HasSuffix(r, "/32") && strings.Contains(string(out), strings.TrimSuffix(r, "/32"))) {
					continue
				}
				missing++
			}
			if missing == 0 {
				add("routes", "ok", fmt.Sprintf("%d 条站点网段路由已加载", len(c.ServerRoutes())))
			} else {
				add("routes", "warn", fmt.Sprintf("%d/%d 条路由缺失（重跑 %s）", missing, len(c.ServerRoutes()), c.Rawgre.UpScript))
			}
		} else {
			add("routes", "warn", "无法执行 ip route show")
		}
	}

	// vless / sing-box
	if !c.VLESS.Enabled {
		add("vless", "skip", "已禁用（只跑 rawgre 网关通道）")
	} else {
		sb := findBinary("sing-box")
		if sb == "" {
			add("sing-box binary", "fail", "未找到 sing-box 可执行文件")
		} else {
			add("sing-box binary", "ok", sb)
		}
		if _, err := os.Stat(c.VLESS.ConfigPath); err == nil {
			add("sing-box config", "ok", c.VLESS.ConfigPath)
			if sb != "" {
				if o, cerr := exec.Command(sb, "check", "-c", c.VLESS.ConfigPath).CombinedOutput(); cerr == nil {
					add("sing-box check", "ok", "配置语法有效")
				} else {
					add("sing-box check", "fail", strings.TrimSpace(string(o)))
				}
			}
		} else {
			add("sing-box config", "fail", c.VLESS.ConfigPath+" 不存在（cqlan apply --write）")
		}
		sbRunning := procRunning("sing-box")
		if sbRunning {
			add("process sing-box", "ok", "sing-box 正在运行")
		} else {
			add("process sing-box", "fail", "sing-box 未在运行")
		}
		if host, port, err := net.SplitHostPort(c.VLESS.Listen); err == nil {
			probeHost := host
			if probeHost == "" || probeHost == "0.0.0.0" || probeHost == "::" {
				probeHost = "127.0.0.1"
			}
			conn, derr := net.DialTimeout("tcp", net.JoinHostPort(probeHost, port), 2*time.Second)
			if derr == nil {
				conn.Close()
			}
			switch {
			case derr != nil:
				add("vless listen", "fail", fmt.Sprintf("%s 无监听: %v", net.JoinHostPort(probeHost, port), derr))
			case !sbRunning:
				add("vless listen", "fail", fmt.Sprintf("端口 %s 有程序在监听但不是 sing-box（可能被 LuCI/uhttpd/nginx 占用）；改端口: cqlan config set vless.listen 0.0.0.0:18443 && cqlan config set vless.public_port 18443", port))
			default:
				add("vless listen", "ok", net.JoinHostPort(probeHost, port)+" 可连接")
			}
		}
	}

	// downloads dir
	if c.Portal.DownloadsDir != "" {
		if fi, err := os.Stat(c.Portal.DownloadsDir); err == nil && fi.IsDir() {
			add("downloads dir", "ok", c.Portal.DownloadsDir)
		} else {
			add("downloads dir", "warn", c.Portal.DownloadsDir+" 不存在（/portal 下载区为空）")
		}
	}
	return out
}

func procRunning(comm string) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		b, rerr := os.ReadFile(filepath.Join("/proc", e.Name(), "comm"))
		if rerr != nil {
			continue
		}
		if strings.TrimSpace(string(b)) == comm {
			return true
		}
	}
	return false
}

func findBinary(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	for _, dir := range []string{"/usr/local/bin", "/usr/bin", "/usr/sbin"} {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}
