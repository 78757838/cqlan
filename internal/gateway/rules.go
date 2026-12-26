package gateway

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

const (
	iptNatChain  = "CQLAN_GW_NAT"
	iptFwdChain  = "CQLAN_GW_FWD"
	iptInChain   = "CQLAN_GW_IN"
	fw4Zone      = "cqlan_gw"
	nftNatTable  = "cqlan-gw-nat"
	nftMainTable = "cqlan-gw"
)

// RuleParams describes the allow_lan firewall setup for the gateway.
type RuleParams struct {
	Iface      string
	TunnelCIDR string
	LANIf      string
	DestZone   string // fw4 destination zone (default "lan")
	AllowLAN   bool
	Routes     []string
}

func findCmd(names ...string) string {
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
		for _, dir := range []string{"/usr/sbin", "/sbin", "/usr/bin", "/bin"} {
			p := dir + "/" + n
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
				return p
			}
		}
	}
	return ""
}

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s %s: %s", name, strings.Join(args, " "), msg)
	}
	return nil
}

func runStdin(name, stdin string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %s", name, strings.Join(args, " "), strings.TrimSpace(stderr.String()))
	}
	return nil
}

func isOpenWrt() bool {
	if _, err := os.Stat("/etc/openwrt_release"); err == nil {
		return true
	}
	return false
}

// DetectFirewallBackend returns "fw4" (OpenWrt), "iptables", "nft" or "none".
func DetectFirewallBackend() string {
	if isOpenWrt() {
		if findCmd("uci") != "" && findCmd("nft") != "" {
			return "fw4"
		}
	}
	if findCmd("iptables", "iptables-nft") != "" {
		return "iptables"
	}
	if findCmd("nft") != "" {
		return "nft"
	}
	return "none"
}

func natSources(p RuleParams) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	add(p.TunnelCIDR)
	for _, r := range p.Routes {
		add(r)
	}
	return out
}

// ApplyRules (re)applies the allow_lan NAT/forwarding rules idempotently.
func ApplyRules(p RuleParams) (backend string, err error) {
	if p.Iface == "" {
		p.Iface = DefaultIface
	}
	if p.DestZone == "" {
		p.DestZone = "lan"
	}
	if p.AllowLAN && p.LANIf == "" {
		return "", fmt.Errorf("allow_lan is on but local LAN interface was not found (set lan_if)")
	}
	backend = DetectFirewallBackend()
	switch backend {
	case "fw4":
		err = applyFW4(p)
	case "iptables":
		err = applyIptables(p)
	case "nft":
		err = applyNft(p)
	default:
		err = fmt.Errorf("no firewall backend found (need OpenWrt fw4/uci, iptables or nft)")
	}
	return backend, err
}

// CleanupRules removes every cqlan gateway firewall artifact it can find.
func CleanupRules(iface string) error {
	if iface == "" {
		iface = DefaultIface
	}
	var firstErr error
	keep := func(e error) {
		if e != nil && firstErr == nil {
			firstErr = e
		}
	}
	if findCmd("uci") != "" {
		keep(cleanupFW4())
	}
	if bin := findCmd("iptables", "iptables-nft"); bin != "" {
		keep(cleanupIptables(bin))
	}
	if nft := findCmd("nft"); nft != "" {
		_ = run(nft, "delete", "table", "ip", nftNatTable)
		_ = run(nft, "delete", "table", "inet", nftMainTable)
	}
	return firstErr
}

// ---------- OpenWrt fw4 ----------

func uci(args ...string) error {
	return run(findCmd("uci"), args...)
}

func applyFW4(p RuleParams) error {
	_ = uci("-q", "set", "firewall."+fw4Zone+"=zone")
	_ = uci("set", "firewall."+fw4Zone+".name="+fw4Zone)
	_ = uci("-q", "delete", "firewall."+fw4Zone+".device")
	_ = uci("-q", "delete", "firewall."+fw4Zone+".network")
	if err := uci("add_list", "firewall."+fw4Zone+".device="+p.Iface); err != nil {
		return err
	}
	_ = uci("set", "firewall."+fw4Zone+".input=ACCEPT")
	_ = uci("set", "firewall."+fw4Zone+".output=ACCEPT")
	_ = uci("set", "firewall."+fw4Zone+".forward=ACCEPT")
	if p.AllowLAN {
		// masq=1 on the tunnel zone: traffic from the virtual network leaving
		// to the LAN is SNATed to the router LAN IP, so LAN hosts reply via
		// the router even when the router is not the LAN's default gateway.
		_ = uci("set", "firewall."+fw4Zone+".masq=1")
		_ = uci("-q", "set", "firewall.cqlan_gw_lan=forwarding")
		_ = uci("set", "firewall.cqlan_gw_lan.src="+fw4Zone)
		_ = uci("set", "firewall.cqlan_gw_lan.dest="+p.DestZone)
		_ = uci("-q", "set", "firewall.cqlan_gw_lan_back=forwarding")
		_ = uci("set", "firewall.cqlan_gw_lan_back.src="+p.DestZone)
		_ = uci("set", "firewall.cqlan_gw_lan_back.dest="+fw4Zone)
	} else {
		_ = uci("-q", "delete", "firewall."+fw4Zone+".masq")
		_ = uci("-q", "delete", "firewall.cqlan_gw_lan")
		_ = uci("-q", "delete", "firewall.cqlan_gw_lan_back")
	}
	if err := uci("commit", "firewall"); err != nil {
		return err
	}
	if init := "/etc/init.d/firewall"; fileExists(init) {
		if err := run(init, "reload"); err != nil {
			return err
		}
	}
	return nil
}

func cleanupFW4() error {
	for _, sec := range []string{fw4Zone, "cqlan_gw_lan", "cqlan_gw_lan_back"} {
		_ = uci("-q", "delete", "firewall."+sec)
	}
	if err := uci("commit", "firewall"); err != nil {
		return err
	}
	if init := "/etc/init.d/firewall"; fileExists(init) {
		return run(init, "reload")
	}
	return nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// ---------- iptables ----------

func applyIptables(p RuleParams) error {
	bin := findCmd("iptables", "iptables-nft")
	if bin == "" {
		return fmt.Errorf("iptables not found")
	}
	ipt := func(args ...string) error { return run(bin, args...) }
	iptQ := func(args ...string) bool { return run(bin, args...) == nil }
	ensureChain := func(table, chain string) error {
		if iptQ(append([]string{"-t", table, "-L", chain}, "-n")...) {
			return ipt("-t", table, "-F", chain)
		}
		return ipt("-t", table, "-N", chain)
	}

	// NAT
	if err := ensureChain("nat", iptNatChain); err != nil {
		return err
	}
	if p.AllowLAN {
		for _, src := range natSources(p) {
			if err := ipt("-t", "nat", "-A", iptNatChain, "-s", src, "-o", p.LANIf, "-j", "MASQUERADE"); err != nil {
				return err
			}
		}
	}
	if !iptQ("-t", "nat", "-C", "POSTROUTING", "-j", iptNatChain) {
		if err := ipt("-t", "nat", "-I", "POSTROUTING", "1", "-j", iptNatChain); err != nil {
			return err
		}
	}

	// FORWARD
	if err := ensureChain("filter", iptFwdChain); err != nil {
		return err
	}
	if p.AllowLAN {
		for _, r := range [][]string{
			{"-i", p.Iface, "-o", p.LANIf, "-j", "ACCEPT"},
			{"-i", p.LANIf, "-o", p.Iface, "-j", "ACCEPT"},
		} {
			if err := ipt(append([]string{"-A", iptFwdChain}, r...)...); err != nil {
				return err
			}
		}
	} else if p.LANIf != "" {
		for _, r := range [][]string{
			{"-i", p.Iface, "-o", p.LANIf, "-j", "DROP"},
			{"-i", p.LANIf, "-o", p.Iface, "-j", "DROP"},
		} {
			if err := ipt(append([]string{"-A", iptFwdChain}, r...)...); err != nil {
				return err
			}
		}
	} else if err := ipt("-A", iptFwdChain, "-i", p.Iface, "-j", "DROP"); err != nil {
		return err
	}
	if !iptQ("-C", "FORWARD", "-j", iptFwdChain) {
		if err := ipt("-I", "FORWARD", "1", "-j", iptFwdChain); err != nil {
			return err
		}
	}

	// INPUT: tunnel peers may reach the gateway host itself
	if err := ensureChain("filter", iptInChain); err != nil {
		return err
	}
	if err := ipt("-A", iptInChain, "-i", p.Iface, "-j", "ACCEPT"); err != nil {
		return err
	}
	if !iptQ("-C", "INPUT", "-j", iptInChain) {
		if err := ipt("-I", "INPUT", "1", "-j", iptInChain); err != nil {
			return err
		}
	}
	return nil
}

func cleanupIptables(bin string) error {
	ipt := func(args ...string) error { return run(bin, args...) }
	del := func(table, parent, chain string) {
		for i := 0; i < 4; i++ {
			if err := ipt("-t", table, "-D", parent, "-j", chain); err != nil {
				break
			}
		}
	}
	del("nat", "POSTROUTING", iptNatChain)
	del("filter", "FORWARD", iptFwdChain)
	del("filter", "INPUT", iptInChain)
	for _, c := range []struct{ table, chain string }{{"nat", iptNatChain}, {"filter", iptFwdChain}, {"filter", iptInChain}} {
		_ = ipt("-t", c.table, "-F", c.chain)
		_ = ipt("-t", c.table, "-X", c.chain)
	}
	return nil
}

// ---------- nftables fallback ----------

func applyNft(p RuleParams) error {
	nft := findCmd("nft")
	if nft == "" {
		return fmt.Errorf("nft not found")
	}
	_ = run(nft, "delete", "table", "ip", nftNatTable)
	_ = run(nft, "delete", "table", "inet", nftMainTable)

	var b strings.Builder
	b.WriteString("table ip " + nftNatTable + " {\n")
	b.WriteString("  chain postrouting {\n    type nat hook postrouting priority srcnat; policy accept;\n")
	if p.AllowLAN {
		for _, src := range natSources(p) {
			fmt.Fprintf(&b, "    ip saddr %s oifname %q masquerade\n", src, p.LANIf)
		}
	}
	b.WriteString("  }\n}\n")
	b.WriteString("table inet " + nftMainTable + " {\n")
	b.WriteString("  chain forward {\n    type filter hook forward priority -10; policy accept;\n")
	if p.AllowLAN {
		fmt.Fprintf(&b, "    iifname %q oifname %q accept\n", p.Iface, p.LANIf)
		fmt.Fprintf(&b, "    iifname %q oifname %q accept\n", p.LANIf, p.Iface)
	} else if p.LANIf != "" {
		fmt.Fprintf(&b, "    iifname %q oifname %q drop\n", p.Iface, p.LANIf)
		fmt.Fprintf(&b, "    iifname %q oifname %q drop\n", p.LANIf, p.Iface)
	} else {
		fmt.Fprintf(&b, "    iifname %q drop\n", p.Iface)
	}
	b.WriteString("  }\n")
	b.WriteString("  chain input {\n    type filter hook input priority -10; policy accept;\n")
	fmt.Fprintf(&b, "    iifname %q accept\n", p.Iface)
	b.WriteString("  }\n}\n")
	if err := runStdin(nft, b.String(), "-f", "-"); err != nil {
		return err
	}
	return nil
}
