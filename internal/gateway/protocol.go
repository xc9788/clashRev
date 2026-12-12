package gateway

import (
	"net"
	"strings"
)

// Protocol labels are deliberately short so they fit a table cell. The label
// describes the destination protocol as far as the forwarding metadata lets us
// tell: a well-known port gives the application protocol, otherwise the
// transport (TCP/UDP) is used.
const (
	ProtocolHTTP  = "HTTP"
	ProtocolHTTPS = "HTTPS"
	ProtocolQUIC  = "QUIC"
	ProtocolDNS   = "DNS"
	ProtocolSSH   = "SSH"
	ProtocolSMTP  = "SMTP"
	ProtocolTCP   = "TCP"
	ProtocolUDP   = "UDP"
)

// ClassifyProtocol maps a destination port and transport to a short protocol
// label. An empty network is treated as TCP because every explicit-proxy path
// in this gateway is connection oriented.
func ClassifyProtocol(network, port string) string {
	network = strings.ToLower(strings.TrimSpace(network))
	if network == "" {
		network = "tcp"
	}
	port = strings.TrimSpace(port)
	switch port {
	case "80", "8080", "8000", "8880":
		return ProtocolHTTP
	case "443", "8443", "9443":
		if network == "udp" {
			return ProtocolQUIC
		}
		return ProtocolHTTPS
	case "53":
		return ProtocolDNS
	case "853":
		return "DoT"
	case "22":
		return ProtocolSSH
	case "25", "465", "587":
		return ProtocolSMTP
	}
	if network == "udp" {
		return ProtocolUDP
	}
	return ProtocolTCP
}

// ProtocolForTarget classifies a host:port target. Targets without a port are
// treated as TCP because the gateway only records one after it has parsed a
// proxy request.
func ProtocolForTarget(target string) string {
	target = strings.TrimSpace(target)
	if target == "" || target == "—" || target == "raw" {
		return ProtocolTCP
	}
	if _, port, err := net.SplitHostPort(target); err == nil {
		return ClassifyProtocol("tcp", port)
	}
	// A bare host has no usable port; keep the transport label.
	return ProtocolTCP
}

// classifyHTTPProtocol distinguishes plain HTTP requests from CONNECT tunnels,
// which are usually TLS but can carry any TCP protocol.
func classifyHTTPProtocol(requestLine, target string) string {
	fields := strings.Fields(requestLine)
	if len(fields) == 0 {
		return ProtocolForTarget(target)
	}
	if !strings.EqualFold(fields[0], httpMethodConnect) {
		return ProtocolHTTP
	}
	return ProtocolForTarget(target)
}
