package core

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
)

var quicSites = [...]struct {
	name    string
	host    string
	domains []string
}{
	{"Cloudflare", "www.cloudflare.com", []string{"cloudflare.com"}},
	{"Google", "www.google.com", []string{"google.com"}},
	{"YouTube", "www.youtube.com", []string{"youtube.com", "youtu.be", "googlevideo.com", "ytimg.com"}},
}

// Each pair of requests uses a fresh connection through the same selected
// node. Only the socket destination changes, preserving SNI and verification.
type siteSample struct {
	tcp time.Duration
	h3  time.Duration
}

type siteProbe func(ctx context.Context, host, addr string) siteSample

func probeSite(ctx context.Context, host, addr string) siteSample {
	ctx, cancel := context.WithTimeout(ctx, quicProbeTimeout)
	defer cancel()
	tcp := &http.Transport{
		ForceAttemptHTTP2: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp4", addr)
		},
	}
	defer tcp.CloseIdleConnections()
	h3 := &http3.Transport{
		QUICConfig: &quic.Config{DisablePathMTUDiscovery: true},
		Dial: func(ctx context.Context, _ string, tlsCfg *tls.Config, cfg *quic.Config) (*quic.Conn, error) {
			return quic.DialAddr(ctx, addr, tlsCfg, cfg)
		},
	}
	defer h3.Close()
	measure := func(transport http.RoundTripper) time.Duration {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+host+"/", nil)
		if err != nil {
			return 0
		}
		start := time.Now()
		resp, err := transport.RoundTrip(req)
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 400 {
			return 0
		}
		return time.Since(start)
	}
	tcpResult := make(chan time.Duration, 1)
	go func() { tcpResult <- measure(tcp) }()
	h3Delay := measure(h3)
	return siteSample{tcp: <-tcpResult, h3: h3Delay}
}

type QUICSiteStatus struct {
	Name      string `json:"name"`
	TCPMS     int64  `json:"tcp_ms,omitempty"`
	HTTP3MS   int64  `json:"http3_ms,omitempty"`
	TCPHits   int    `json:"tcp_hits"`
	HTTP3Hits int    `json:"http3_hits"`
	Fallback  bool   `json:"fallback"`
}

func siteDecision(name string, samples []siteSample, previous bool) QUICSiteStatus {
	var tcp, h3 []int64
	for _, sample := range samples {
		if sample.tcp > 0 {
			tcp = append(tcp, max(1, sample.tcp.Milliseconds()))
		}
		if sample.h3 > 0 {
			h3 = append(h3, max(1, sample.h3.Milliseconds()))
		}
	}
	result := QUICSiteStatus{Name: name, TCPHits: len(tcp), HTTP3Hits: len(h3)}
	result.TCPMS = medianLatency(tcp)
	result.HTTP3MS = medianLatency(h3)
	// Fail open if TCP itself isn't reliable. Cloudflare is also the
	// availability check, so allow its working HTTP/3 route by default.
	switch {
	case len(tcp) < 2:
		result.Fallback = false
	case len(h3) < 2:
		result.Fallback = true
	case name == "Cloudflare":
		result.Fallback = false
	case len(h3) != len(tcp):
		result.Fallback = len(h3) < len(tcp)
	default:
		gap := result.HTTP3MS - result.TCPMS
		if previous {
			result.Fallback = gap > max(10, result.TCPMS/20)
		} else {
			result.Fallback = gap > max(30, result.TCPMS*15/100)
		}
	}
	return result
}

type quicPlan struct {
	addresses [len(quicSites)]string
	tcpRule   int
	siteRules [len(quicSites)]int
}

func (p *quicPlan) measureSite(ctx context.Context, probe siteProbe, i int, samples []siteSample, wasTCP bool) QUICSiteStatus {
	site := quicSites[i]
	for len(samples) < 3 && ctx.Err() == nil {
		samples = append(samples, probe(ctx, site.host, p.addresses[i]))
	}
	return siteDecision(site.name, samples, wasTCP)
}

func (p *quicPlan) measureSites(ctx context.Context, probe siteProbe, cloudflare QUICSiteStatus, previous []QUICSiteStatus) []QUICSiteStatus {
	sites := make([]QUICSiteStatus, len(quicSites))
	sites[0] = cloudflare
	var workers sync.WaitGroup
	for i := 1; i < len(quicSites); i++ {
		workers.Go(func() {
			wasTCP := i < len(previous) && previous[i].Name == quicSites[i].name && previous[i].Fallback
			sites[i] = p.measureSite(ctx, probe, i, nil, wasTCP)
		})
	}
	workers.Wait()
	return sites
}

// Both transports need the same local port for a mihomo tunnel.
func freeTunnelAddress(used []string) (string, error) {
	for range 8 {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return "", err
		}
		addr := ln.Addr().String()
		udp, err := net.ListenPacket("udp4", addr)
		_ = ln.Close()
		if err == nil {
			_ = udp.Close()
			if !slices.Contains(used, addr) {
				return addr, nil
			}
		}
	}
	return "", fmt.Errorf("无法分配站点探测端口")
}
