//go:build windows

package winclient

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

//go:embed wintun.dll
var wintunDLL []byte

// WintunSHA256 is the digest of the embedded wintun.dll (0.14).
var WintunSHA256 = func() string {
	s := sha256.Sum256(wintunDLL)
	return hex.EncodeToString(s[:])
}()

func runCmd(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func ensureWintunFile(dst string) error {
	if b, err := os.ReadFile(dst); err == nil {
		s := sha256.Sum256(b)
		if hex.EncodeToString(s[:]) == WintunSHA256 {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, wintunDLL, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// ActiveLocalIPv4 returns the IPv4 of the interface used for internet traffic.
func ActiveLocalIPv4() string {
	if c, err := net.DialTimeout("udp4", "223.5.5.5:80", 2*time.Second); err == nil {
		ip := c.LocalAddr().(*net.UDPAddr).IP.To4()
		_ = c.Close()
		if ip != nil && !ip.IsLoopback() && !ip.IsUnspecified() {
			return ip.String()
		}
	}
	if ifs, err := net.Interfaces(); err == nil {
		for _, in := range ifs {
			if in.Flags&net.FlagUp == 0 || in.Flags&net.FlagLoopback != 0 || in.Name == DefaultIfaceName {
				continue
			}
			if addrs, err := in.Addrs(); err == nil {
				for _, a := range addrs {
					if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
						return ipn.IP.To4().String()
					}
				}
			}
		}
	}
	return ""
}

// DetectLAN finds the local interface inside the configured LAN CIDRs (or the
// explicit lan_if / lan_ip override).
func DetectLAN(cfg *Config) (ifname, ip string, err error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return "", "", err
	}
	for _, in := range ifs {
		if in.Flags&net.FlagLoopback != 0 || in.Name == cfg.Iface {
			continue
		}
		addrs, _ := in.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil {
				continue
			}
			v4 := ipn.IP.To4()
			if cfg.LANIf != "" && in.Name != cfg.LANIf {
				continue
			}
			if cfg.LANIP != "" && v4.String() != cfg.LANIP {
				continue
			}
			if cfg.LANIf == "" && cfg.LANIP == "" && len(cfg.LANCIDRs) > 0 {
				matched := false
				for _, c := range cfg.LANCIDRs {
					if _, nw, e := net.ParseCIDR(c); e == nil && nw.Contains(v4) {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
			}
			return in.Name, v4.String(), nil
		}
	}
	return "", "", fmt.Errorf("未找到属于 %v 的本机局域网网卡/IP（可在配置中填写 lan_if / lan_ip）", cfg.LANCIDRs)
}

// filterRoutesForLocal drops routes that cover an IP assigned to a non-tunnel
// interface: applying them would hijack the PC's own LAN.
func filterRoutesForLocal(routes []string, tunnelIface string) (kept, skipped []string) {
	var locals []net.IP
	if ifs, err := net.Interfaces(); err == nil {
		for _, in := range ifs {
			if in.Name == tunnelIface || in.Flags&net.FlagLoopback != 0 {
				continue
			}
			if in.Flags&net.FlagUp == 0 {
				continue
			}
			addrs, _ := in.Addrs()
			for _, a := range addrs {
				if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil {
					locals = append(locals, ipn.IP.To4())
				}
			}
		}
	}
	for _, r := range routes {
		_, nw, err := net.ParseCIDR(r)
		if err != nil {
			kept = append(kept, r)
			continue
		}
		conflict := false
		for _, ip := range locals {
			if nw.Contains(ip) {
				conflict = true
				break
			}
		}
		if conflict {
			skipped = append(skipped, r)
		} else {
			kept = append(kept, r)
		}
	}
	return kept, skipped
}

func desiredRoutes(cfg *Config, base []string) (kept, skipped []string) {
	var all []string
	seen := map[string]bool{}
	add := func(r string) {
		if r == "" || seen[r] {
			return
		}
		if c, err := CanonCIDR(r); err == nil {
			r = c
		}
		if seen[r] {
			return
		}
		seen[r] = true
		all = append(all, r)
	}
	if tc := cfg.TunnelCIDR(); tc != "" {
		add(tc)
	}
	for _, r := range base {
		add(r)
	}
	return filterRoutesForLocal(all, cfg.Iface)
}

func configureAdapterAddress(cfg *Config) error {
	ip := cfg.TunnelAddr()
	if _, err := runCmd("netsh", "interface", "ipv4", "set", "address", "name="+cfg.Iface,
		"source=static", "address="+ip+"/32", "gateway=none"); err != nil {
		return fmt.Errorf("设置网卡地址失败: %v", err)
	}
	_, _ = runCmd("netsh", "interface", "ipv4", "set", "interface", cfg.Iface, "metric=5")
	_, _ = runCmd("netsh", "interface", "ipv4", "set", "subinterface", cfg.Iface, fmt.Sprintf("mtu=%d", cfg.MTU), "store=persistent")
	return nil
}

func loadAppliedRoutes(statePath string) []string {
	b, err := os.ReadFile(statePath)
	if err != nil {
		return nil
	}
	var st struct {
		Applied []string `json:"applied"`
	}
	_ = json.Unmarshal(b, &st)
	return st.Applied
}

func saveAppliedRoutes(statePath string, applied []string, rev int64, source, syncedAt, errText string) {
	st := map[string]any{
		"rev": rev, "routes": applied, "applied": applied,
		"synced_at": syncedAt, "source": source, "error": errText,
	}
	b, _ := json.MarshalIndent(st, "", "  ")
	_ = os.WriteFile(statePath, append(b, '\n'), 0o600)
}

// applyWindowsRoutes adds/removes routes on the tunnel adapter.
func applyWindowsRoutes(cfg *Config, statePath string, routes []string) (applied []string, firstErr error) {
	want := map[string]bool{}
	for _, r := range routes {
		want[r] = true
	}
	old := loadAppliedRoutes(statePath)
	for _, r := range old {
		if want[r] {
			continue
		}
		_, _ = runCmd("netsh", "interface", "ipv4", "delete", "route", "prefix="+r, "interface="+cfg.Iface, "store=active")
	}
	for _, r := range routes {
		// delete-then-add avoids localised "already exists" errors from netsh
		_, _ = runCmd("netsh", "interface", "ipv4", "delete", "route", "prefix="+r, "interface="+cfg.Iface, "store=active")
		if out, err := runCmd("netsh", "interface", "ipv4", "add", "route", "prefix="+r, "interface="+cfg.Iface,
			"nexthop=0.0.0.0", "metric=5", "store=active"); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("添加路由 %s 失败: %s", r, strings.TrimSpace(out))
			}
		}
	}
	applied = append([]string{}, routes...)
	saveAppliedRoutes(statePath, applied, 0, "", "", "")
	return applied, firstErr
}

func removeAllTunnelRoutes(cfg *Config, statePath string) {
	for _, r := range loadAppliedRoutes(statePath) {
		_, _ = runCmd("netsh", "interface", "ipv4", "delete", "route", "prefix="+r, "interface="+cfg.Iface, "store=active")
	}
	saveAppliedRoutes(statePath, nil, 0, "", "", "")
}

func natName(cidr string) string {
	r := strings.NewReplacer("/", "_", ".", "_", ":", "_")
	return "CQLAN-" + r.Replace(cidr)
}

func ensureNetNat(cidr string) error {
	name := natName(cidr)
	script := fmt.Sprintf(`$n='%s'; if (-not (Get-NetNat -Name $n -ErrorAction SilentlyContinue)) { New-NetNat -Name $n -InternalIPInterfaceAddressPrefix '%s' | Out-Null }`, name, cidr)
	out, err := runCmd("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	if err != nil {
		return fmt.Errorf("WinNAT %s 创建失败: %s", cidr, strings.TrimSpace(out))
	}
	return nil
}

func removeAllNetNat() {
	_, _ = runCmd("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command",
		`Get-NetNat -Name 'CQLAN-*' -ErrorAction SilentlyContinue | Remove-NetNat -Confirm:$false -ErrorAction SilentlyContinue`)
}

// setIPEnableRouter writes HKLM\SYSTEM\CurrentControlSet\Services\Tcpip\Parameters
// \IPEnableRouter directly through advapi32 (no reg.exe dependency).
func setIPEnableRouter(on bool) {
	advapi32 := syscall.NewLazyDLL("advapi32.dll")
	regOpen := advapi32.NewProc("RegOpenKeyExW")
	regSet := advapi32.NewProc("RegSetValueExW")
	regClose := advapi32.NewProc("RegCloseKey")
	path, _ := syscall.UTF16PtrFromString(`SYSTEM\CurrentControlSet\Services\Tcpip\Parameters`)
	var h syscall.Handle
	const hkeyLocalMachine = 0x80000002
	const keySetValue = 0x0002
	r, _, _ := regOpen.Call(hkeyLocalMachine, uintptr(unsafe.Pointer(path)), 0, keySetValue, uintptr(unsafe.Pointer(&h)))
	if r != 0 {
		return
	}
	defer regClose.Call(uintptr(h))
	val := uint32(0)
	if on {
		val = 1
	}
	name, _ := syscall.UTF16PtrFromString("IPEnableRouter")
	_, _, _ = regSet.Call(uintptr(h), uintptr(unsafe.Pointer(name)), 0, 4 /*REG_DWORD*/, uintptr(unsafe.Pointer(&val)), 4)
}

func setForwarding(iface, state string) {
	if iface == "" {
		return
	}
	_, _ = runCmd("netsh", "interface", "ipv4", "set", "interface", iface,
		"forwarding="+state, "weakhostreceive="+state, "weakhostsend="+state)
}

func addFirewallRule() {
	exe, _ := os.Executable()
	_, _ = runCmd("netsh", "advfirewall", "firewall", "delete", "rule", "name=CQ-LAN Gateway")
	_, _ = runCmd("netsh", "advfirewall", "firewall", "add", "rule", "name=CQ-LAN Gateway",
		"dir=in", "action=allow", "program="+exe, "enable=yes", "profile=any")
}

func deleteFirewallRule() {
	_, _ = runCmd("netsh", "advfirewall", "firewall", "delete", "rule", "name=CQ-LAN Gateway")
	_, _ = runCmd("netsh", "advfirewall", "firewall", "delete", "rule", "name=CQ-LAN Forward")
}
