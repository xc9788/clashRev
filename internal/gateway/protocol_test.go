package gateway

import "testing"

func TestClassifyProtocol(t *testing.T) {
	cases := []struct {
		network string
		port    string
		want    string
	}{
		{"tcp", "80", ProtocolHTTP},
		{"tcp", "8080", ProtocolHTTP},
		{"tcp", "443", ProtocolHTTPS},
		{"udp", "443", ProtocolQUIC},
		{"udp", "53", ProtocolDNS},
		{"tcp", "22", ProtocolSSH},
		{"", "443", ProtocolHTTPS},
		{"tcp", "12345", ProtocolTCP},
		{"udp", "12345", ProtocolUDP},
	}
	for _, item := range cases {
		if got := ClassifyProtocol(item.network, item.port); got != item.want {
			t.Errorf("ClassifyProtocol(%q, %q) = %q, want %q", item.network, item.port, got, item.want)
		}
	}
}

func TestProtocolForTarget(t *testing.T) {
	cases := map[string]string{
		"example.com:443":  ProtocolHTTPS,
		"example.com:80":   ProtocolHTTP,
		"example.com:8443": ProtocolHTTPS,
		"example.com:22":   ProtocolSSH,
		"example.com:9000": ProtocolTCP,
		"[::1]:443":        ProtocolHTTPS,
		"raw":              ProtocolTCP,
		"—":                ProtocolTCP,
	}
	for target, want := range cases {
		if got := ProtocolForTarget(target); got != want {
			t.Errorf("ProtocolForTarget(%q) = %q, want %q", target, got, want)
		}
	}
}

func TestClassifyHTTPProtocol(t *testing.T) {
	if got := classifyHTTPProtocol("CONNECT example.com:443 HTTP/1.1", "example.com:443"); got != ProtocolHTTPS {
		t.Fatalf("CONNECT protocol = %q", got)
	}
	if got := classifyHTTPProtocol("GET http://example.com/ HTTP/1.1", "example.com"); got != ProtocolHTTP {
		t.Fatalf("GET protocol = %q", got)
	}
}
