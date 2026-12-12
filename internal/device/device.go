// Package device resolves a client address seen by the proxy into a device
// identity: IPv4 address, MAC address and host name.
//
// It only reports information the host can actually observe:
//
//   - MAC addresses come from the kernel neighbour (ARP) table, so they exist
//     only for clients on a directly attached layer-2 segment.
//   - Host names come from a local dnsmasq lease file when the host also runs
//     DHCP, and otherwise from a reverse DNS lookup (best effort).
//   - Clients behind a NAT router keep showing the router's address; no
//     layer-2 information survives that hop and none is invented here.
//
// Resolve never blocks on network I/O: cache misses schedule an ARP probe (a
// one-byte UDP packet that makes the kernel resolve the neighbour) and a
// reverse lookup in the background, then return whatever is known right now.
package device

import (
	"bufio"
	"bytes"
	"context"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	arpTableTTL     = 2 * time.Second
	leaseTableTTL   = 30 * time.Second
	subnetTTL       = 60 * time.Second
	identityHitTTL  = 60 * time.Second
	identityMissTTL = 5 * time.Second
	nameMissTTL     = 5 * time.Minute
	probeInterval   = 10 * time.Second
	probeSettle     = 250 * time.Millisecond
	maxRecords      = 4096
)

// defaultLeasePaths are the common dnsmasq lease locations on Linux routers
// and gateway distributions. Missing files are ignored.
var defaultLeasePaths = []string{
	"/var/lib/misc/dnsmasq.leases",
	"/var/lib/dnsmasq/dnsmasq.leases",
	"/tmp/dnsmasq.leases",
	"/run/dnsmasq.leases",
	"/var/lib/NetworkManager/dnsmasq.leases",
}

// Identity is what the proxy can say about one client address.
type Identity struct {
	IP   string `json:"ip"`
	MAC  string `json:"mac,omitempty"`
	Name string `json:"name,omitempty"`
	LAN  bool   `json:"lan"`
}

// Options configures a Resolver. Zero values are safe: no active probing, no
// reverse DNS, default ARP and lease paths.
type Options struct {
	Logger *slog.Logger
	Now    func() time.Time
	// ARPPath defaults to /proc/net/arp.
	ARPPath string
	// LeasePaths defaults to defaultLeasePaths.
	LeasePaths []string
	// Probe sends one packet to ip so the kernel resolves its neighbour
	// entry. nil disables active probing (passive ARP entries still work).
	Probe func(ip string)
	// LookupAddr resolves a PTR record. nil disables reverse DNS.
	LookupAddr func(ip string) (string, error)
	// Subnets lists the host's local IPv4 networks. nil uses the interfaces.
	Subnets func() []*net.IPNet
}

type record struct {
	mac  string
	name string
	lan  bool
	// at is the last identity refresh.
	at time.Time
}

// Resolver caches per-address identities and schedules background lookups.
type Resolver struct {
	opts Options

	mu      sync.Mutex
	records map[string]*record
	probes  map[string]time.Time
	lookups map[string]time.Time

	arp      map[string]string
	arpAt    time.Time
	leases   map[string]leaseInfo
	leaseMAC map[string]string
	leaseAt  time.Time
	subnets  []*net.IPNet
	subnetAt time.Time
}

type leaseInfo struct {
	mac  string
	name string
}

// New builds a resolver.
func New(opts Options) *Resolver {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ARPPath == "" {
		opts.ARPPath = "/proc/net/arp"
	}
	if len(opts.LeasePaths) == 0 {
		opts.LeasePaths = defaultLeasePaths
	}
	if opts.Subnets == nil {
		opts.Subnets = localSubnets
	}
	opts.Logger.Debug("客户端设备识别已启用",
		"probe", opts.Probe != nil, "reverse_dns", opts.LookupAddr != nil)
	return &Resolver{
		opts:    opts,
		records: make(map[string]*record),
		probes:  make(map[string]time.Time),
		lookups: make(map[string]time.Time),
	}
}

// Resolve returns the current identity for a client address. client may be a
// bare IP or host:port. It never contacts the network synchronously.
func (r *Resolver) Resolve(client string) Identity {
	ip := normalizeClient(client)
	if ip == "" {
		return Identity{}
	}
	addr := net.ParseIP(ip)
	if addr == nil {
		return Identity{IP: ip}
	}
	v4 := addr.To4()
	if v4 == nil {
		// IPv6 is disabled by the gateway; report the address without
		// pretending to know a MAC.
		return Identity{IP: ip, LAN: addr.IsLoopback()}
	}
	if addr.IsLoopback() {
		return Identity{IP: v4.String(), Name: "本机", LAN: true}
	}
	target := v4.String()
	now := r.now()

	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked(now)

	rec := r.records[target]
	if rec == nil {
		rec = &record{}
		r.records[target] = rec
	}
	lan := r.isLocalLocked(target, now)
	rec.lan = lan

	ttl := identityHitTTL
	if rec.mac == "" {
		ttl = identityMissTTL
	}
	if now.Sub(rec.at) >= ttl {
		rec.at = now
		rec.mac = r.arpLookupLocked(target, now)
		if name, mac := r.leaseLookupLocked(target, rec.mac, now); name != "" {
			rec.name = name
			if rec.mac == "" && mac != "" {
				rec.mac = mac
			}
		} else if rec.name == "" {
			r.scheduleLookupLocked(target, rec, lan, now)
		}
	}

	// A device that has never talked to the host yet has no ARP entry. A
	// single UDP packet makes the kernel resolve it; the result is picked up
	// by the next Resolve. Never probe one of the host's own addresses: the
	// TUN address in particular would send the packet back into the tunnel.
	if rec.mac == "" && lan && r.opts.Probe != nil && now.Sub(r.probes[target]) >= probeInterval {
		r.probes[target] = now
		if !isHostAddress(target) {
			go r.probe(target)
		}
	}

	return Identity{IP: target, MAC: rec.mac, Name: rec.name, LAN: rec.lan}
}

func (r *Resolver) now() time.Time { return r.opts.Now() }

func (r *Resolver) probe(ip string) {
	r.opts.Probe(ip)
	time.Sleep(probeSettle)
	r.mu.Lock()
	// Force the next Resolve to re-read the neighbour table.
	r.arpAt = time.Time{}
	if rec := r.records[ip]; rec != nil {
		rec.at = time.Time{}
	}
	r.mu.Unlock()
}

func (r *Resolver) scheduleLookupLocked(ip string, rec *record, lan bool, now time.Time) {
	if !lan || r.opts.LookupAddr == nil {
		return
	}
	if now.Sub(r.lookups[ip]) < nameMissTTL {
		return
	}
	r.lookups[ip] = now
	go func() {
		name, err := r.opts.LookupAddr(ip)
		if err != nil || name == "" {
			return
		}
		r.mu.Lock()
		if target := r.records[ip]; target != nil && target.name == "" {
			target.name = name
		}
		r.mu.Unlock()
	}()
}

func (r *Resolver) arpLookupLocked(ip string, now time.Time) string {
	if r.arp == nil || now.Sub(r.arpAt) > arpTableTTL {
		data, err := os.ReadFile(r.opts.ARPPath)
		if err != nil {
			r.arp = map[string]string{}
		} else {
			r.arp = parseARP(data)
		}
		r.arpAt = now
	}
	return r.arp[ip]
}

func (r *Resolver) leaseLookupLocked(ip, mac string, now time.Time) (name, leaseMAC string) {
	if r.leases == nil || now.Sub(r.leaseAt) > leaseTableTTL {
		r.leases = make(map[string]leaseInfo)
		r.leaseMAC = make(map[string]string)
		for _, path := range r.opts.LeasePaths {
			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			byIP, byMAC := parseDnsmasqLeases(data, now)
			for key, value := range byIP {
				if _, exists := r.leases[key]; !exists {
					r.leases[key] = value
				}
			}
			for key, value := range byMAC {
				if _, exists := r.leaseMAC[key]; !exists {
					r.leaseMAC[key] = value
				}
			}
		}
		r.leaseAt = now
	}
	if info, ok := r.leases[ip]; ok {
		return info.name, info.mac
	}
	if mac != "" {
		return r.leaseMAC[mac], ""
	}
	return "", ""
}

func (r *Resolver) isLocalLocked(ip string, now time.Time) bool {
	if r.subnets == nil || now.Sub(r.subnetAt) > subnetTTL {
		r.subnets = r.opts.Subnets()
		r.subnetAt = now
	}
	addr := net.ParseIP(ip)
	if addr == nil {
		return false
	}
	for _, network := range r.subnets {
		if network != nil && network.Contains(addr) {
			return true
		}
	}
	return false
}

func (r *Resolver) pruneLocked(now time.Time) {
	if len(r.records) <= maxRecords {
		return
	}
	cutoff := now.Add(-15 * time.Minute)
	for ip, rec := range r.records {
		if rec.at.Before(cutoff) {
			delete(r.records, ip)
		}
	}
	for ip, at := range r.probes {
		if at.Before(cutoff) {
			delete(r.probes, ip)
		}
	}
	for ip, at := range r.lookups {
		if at.Before(cutoff) {
			delete(r.lookups, ip)
		}
	}
}

func normalizeClient(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	value = strings.Trim(value, "[]")
	if ip := net.ParseIP(value); ip != nil {
		return ip.String()
	}
	return ""
}

// parseARP reads /proc/net/arp content. Only complete entries (ATF_COM) are
// returned; incomplete or zero MACs are ignored.
func parseARP(data []byte) map[string]string {
	out := make(map[string]string)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 {
			continue
		}
		ip := net.ParseIP(fields[0])
		if ip == nil || ip.To4() == nil {
			continue // header line or garbage
		}
		flags, err := strconv.ParseUint(fields[2], 0, 32)
		if err != nil || flags&0x2 == 0 {
			continue
		}
		mac := normalizeMAC(fields[3])
		if mac == "" {
			continue
		}
		out[ip.String()] = mac
	}
	return out
}

// parseDnsmasqLeases parses "expiry mac ip hostname clientid" lines. Expired
// leases are skipped, expiry 0 means never.
func parseDnsmasqLeases(data []byte, now time.Time) (byIP map[string]leaseInfo, byMAC map[string]string) {
	byIP = make(map[string]leaseInfo)
	byMAC = make(map[string]string)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 {
			continue
		}
		expiry, err := strconv.ParseInt(fields[0], 10, 64)
		if err == nil && expiry > 0 && expiry < now.Unix() {
			continue
		}
		mac := normalizeMAC(fields[1])
		ip := net.ParseIP(fields[2])
		if mac == "" || ip == nil || ip.To4() == nil {
			continue
		}
		name := fields[3]
		if name == "*" {
			name = ""
		}
		byIP[ip.String()] = leaseInfo{mac: mac, name: name}
		if name != "" {
			byMAC[mac] = name
		}
	}
	return byIP, byMAC
}

func normalizeMAC(value string) string {
	mac := strings.ToLower(strings.TrimSpace(value))
	if mac == "" || mac == "00:00:00:00:00:00" {
		return ""
	}
	hw, err := net.ParseMAC(mac)
	if err != nil {
		return ""
	}
	return hw.String()
}

// isHostAddress reports whether ip belongs to one of the host's interfaces.
func isHostAddress(ip string) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		if network, ok := addr.(*net.IPNet); ok && network.IP.String() == ip {
			return true
		}
	}
	return false
}

// localSubnets returns the host's non-loopback IPv4 networks.
func localSubnets() []*net.IPNet {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []*net.IPNet
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			network, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := network.IP.To4()
			if v4 == nil || network.Mask == nil {
				continue
			}
			out = append(out, &net.IPNet{IP: v4.Mask(network.Mask), Mask: network.Mask})
		}
	}
	return out
}

// ProbeUDP sends a single byte to the discard port so the kernel resolves the
// neighbour entry for ip. It requires no privileges and is a no-op for hosts
// without a route to ip.
func ProbeUDP(ip string) {
	conn, err := net.DialTimeout("udp4", net.JoinHostPort(ip, "9"), time.Second)
	if err != nil {
		return
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
	_, _ = conn.Write([]byte{0})
}

// ReverseLookup resolves a PTR record with a short timeout and reduces it to
// the first label ("phone.home.arpa" -> "phone").
func ReverseLookup(ip string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	names, err := net.DefaultResolver.LookupAddr(ctx, ip)
	if err != nil || len(names) == 0 {
		return "", err
	}
	name := strings.TrimSuffix(names[0], ".")
	if index := strings.IndexByte(name, '.'); index > 0 {
		name = name[:index]
	}
	return name, nil
}
