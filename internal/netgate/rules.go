package netgate

import (
	"fmt"
	"strings"
)

// RuleConfig is the pure input for RenderNFT. Keeping rendering free of
// side effects lets the rule set be unit tested without root or nftables.
type RuleConfig struct {
	Mode       string
	Interface  string
	IP         string
	CIDR       string
	TProxyPort int
	DNSPort    int
	// TUNDevice is the mihomo TUN interface name. Traffic routed into it must
	// keep its original source address so the forwarding log and the traffic
	// store can attribute connections to the real downstream client.
	TUNDevice string
	// BlockIPv6 is consumed by RenderIPv6Guard, which the manager installs as a
	// separate transaction: a kernel/netns without the ip6 family must not roll
	// back the IPv4 redirect rules that make the gateway work.
	BlockIPv6 bool
}

// privateDestinations are never transparently proxied: LAN-to-LAN traffic and
// link-local/multicast/broadcast traffic must stay on the local network.
const privateDestinations = "10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, 224.0.0.0/4, 240.0.0.0/4"

// RenderNFT returns an nftables script for a small gateway. It is deliberately
// additive and uses policy accept everywhere: it redirects traffic but does not
// implement a restrictive firewall.
//
// The DNS redirect is installed in a nat prerouting chain. The filter/mangle
// chain returns for port 53 first so the later nat chain can redirect it to the
// local mihomo DNS listener instead of TPROXY-ing the DNS packet.
func RenderNFT(cfg RuleConfig) string {
	iface := strings.TrimSpace(cfg.Interface)
	if iface == "" {
		iface = "lo"
	}
	ip := strings.TrimSpace(cfg.IP)
	if cfg.TProxyPort <= 0 {
		cfg.TProxyPort = 18785
	}
	if cfg.DNSPort <= 0 {
		cfg.DNSPort = 1053
	}
	if strings.EqualFold(strings.TrimSpace(cfg.Mode), "tun") {
		return renderTUNNFT(cfg)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "table ip clashrev {\n")
	fmt.Fprintf(&b, "  chain prerouting {\n")
	fmt.Fprintf(&b, "    type filter hook prerouting priority mangle; policy accept;\n")
	if ip != "" {
		fmt.Fprintf(&b, "    iifname %q ip daddr %s return\n", iface, ip)
	}
	// DNS is handled by the nat chain below. Return before TPROXY so the
	// redirected query is not stolen by the transparent proxy listener.
	fmt.Fprintf(&b, "    iifname %q meta l4proto { tcp, udp } th dport 53 return\n", iface)
	fmt.Fprintf(&b, "    iifname %q ip daddr { %s } return\n", iface, privateDestinations)
	// Do not filter on the host's own LAN CIDR: a downstream router may route
	// its clients' private addresses without NAT, and those packets still need
	// to reach the transparent listener.
	fmt.Fprintf(&b, "    iifname %q meta l4proto { tcp, udp } tproxy to :%d meta mark set 0x1 accept\n", iface, cfg.TProxyPort)
	fmt.Fprintf(&b, "  }\n")
	fmt.Fprintf(&b, "  chain dns_redirect {\n")
	fmt.Fprintf(&b, "    type nat hook prerouting priority dstnat; policy accept;\n")
	fmt.Fprintf(&b, "    iifname %q meta l4proto { tcp, udp } th dport 53 redirect to :%d\n", iface, cfg.DNSPort)
	fmt.Fprintf(&b, "  }\n")
	fmt.Fprintf(&b, "  chain postrouting {\n")
	fmt.Fprintf(&b, "    type nat hook postrouting priority srcnat; policy accept;\n")
	fmt.Fprintf(&b, "    iifname %q ip daddr != { %s } masquerade\n", iface, privateDestinations)
	if ip != "" {
		// mihomo's own outbound sockets are locally generated and therefore do
		// not match iifname. Masquerade them too when the host is the only
		// router between the LAN and the internet.
		fmt.Fprintf(&b, "    ip saddr %s ip daddr != { %s } masquerade\n", ip, privateDestinations)
	}
	fmt.Fprintf(&b, "  }\n")
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// renderTUNNFT keeps only DNS redirection and the source NAT that the host
// still needs for its own outbound sockets. TCP/UDP/QUIC is handled by
// mihomo's TUN interface, so no TPROXY rule or policy route is installed.
//
// Forwarded client traffic is deliberately NOT masqueraded: mihomo reads the
// source address straight from the IP header, and masquerading it to the TUN
// address (198.18.0.1) is what made every forwarding-log entry look like the
// same client. Only packets that leave through a non-TUN interface (the
// kernel's own outbound sockets when mihomo dials upstream) are translated.
func renderTUNNFT(cfg RuleConfig) string {
	iface := strings.TrimSpace(cfg.Interface)
	if iface == "" {
		iface = "lo"
	}
	tun := strings.TrimSpace(cfg.TUNDevice)
	if tun == "" {
		tun = "clashrev0"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "table ip clashrev {\n")
	fmt.Fprintf(&b, "  chain dns_redirect {\n")
	fmt.Fprintf(&b, "    type nat hook prerouting priority dstnat; policy accept;\n")
	fmt.Fprintf(&b, "    iifname %q meta l4proto { tcp, udp } th dport 53 redirect to :%d\n", iface, cfg.DNSPort)
	fmt.Fprintf(&b, "  }\n")
	fmt.Fprintf(&b, "  chain postrouting {\n")
	fmt.Fprintf(&b, "    type nat hook postrouting priority srcnat; policy accept;\n")
	// Skip the TUN device so downstream clients keep their real source
	// address; everything else (host dials, forwarded traffic leaving via a
	// physical NIC) is still translated.
	fmt.Fprintf(&b, "    oifname != %q ip daddr != { %s } masquerade\n", tun, privateDestinations)
	fmt.Fprintf(&b, "  }\n")
	fmt.Fprintf(&b, "}\n")
	return b.String()
}

// RenderIPv6Guard drops forwarded IPv6 traffic from the LAN interface when the
// operator asked ClashRev to force clients onto the IPv4 transparent proxy.
// Link-local and multicast destinations return early so neighbour discovery and
// LAN management keep working; only routed (global/ULA) traffic is dropped.
//
// It is a standalone nftables script so the manager can install it in its own
// transaction and treat an unsupported ip6 family as a warning instead of
// failing the whole gateway.
func RenderIPv6Guard(cfg RuleConfig) string {
	if !cfg.BlockIPv6 {
		return ""
	}
	iface := strings.TrimSpace(cfg.Interface)
	if iface == "" {
		iface = "lo"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "table ip6 clashrev {\n")
	fmt.Fprintf(&b, "  chain forward {\n")
	fmt.Fprintf(&b, "    type filter hook forward priority filter; policy accept;\n")
	fmt.Fprintf(&b, "    iifname %q ip6 daddr { fe80::/10, ff00::/8 } return\n", iface)
	fmt.Fprintf(&b, "    iifname %q drop\n", iface)
	fmt.Fprintf(&b, "  }\n")
	fmt.Fprintf(&b, "}\n")
	return b.String()
}
