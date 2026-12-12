package service

import (
	"net"

	"clashrev/internal/device"
	"clashrev/internal/gateway"
)

// clientIdentity resolves a client address into a device identity. It is safe
// for a nil resolver (tests, or a service built without one).
func (s *Service) clientIdentity(client string) device.Identity {
	if s.devices == nil || client == "" {
		return device.Identity{}
	}
	return s.devices.Resolve(client)
}

func deviceScope(ident device.Identity) string {
	if ident.IP == "" {
		return ""
	}
	if ident.LAN {
		return "lan"
	}
	return "wan"
}

// enrichLogIdentity fills device fields for log entries that were produced
// before the resolver looked at them (the explicit proxy keeps its own ring).
func (s *Service) enrichLogIdentity(entry *gateway.LogEntry) {
	if entry == nil || entry.Client == "" {
		return
	}
	ident := s.clientIdentity(clientHost(entry.Client))
	if ident.IP == "" {
		return
	}
	if entry.ClientMAC == "" {
		entry.ClientMAC = ident.MAC
	}
	if entry.ClientName == "" {
		entry.ClientName = ident.Name
	}
	if entry.ClientScope == "" {
		entry.ClientScope = deviceScope(ident)
	}
}

func clientHost(value string) string {
	if host, _, err := net.SplitHostPort(value); err == nil {
		return host
	}
	return value
}
