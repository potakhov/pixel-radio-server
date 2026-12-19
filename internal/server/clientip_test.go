package server

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/potakhov/pixel-radio-server/internal/config"
)

func proxied(t *testing.T, proxies string) *Server {
	t.Helper()
	nets, err := config.ParseNets(proxies)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{}
	s.cfg.TrustedProxies = nets
	return s
}

func TestClientIP(t *testing.T) {
	// a proxy chain: an edge proxy (192.168.1.1) in front of a reverse proxy (192.168.1.40), which reaches the
	// container through Docker's bridge (172.18.0.1)
	s := proxied(t, "192.168.1.1, 192.168.1.40, 172.18.0.0/16")
	cases := []struct {
		name, xff, cf, remote, want string
		internet                    bool
	}{
		{name: "internet", xff: "203.0.113.7, 192.168.1.1, 192.168.1.40",
			cf: "203.0.113.7", remote: "172.18.0.1:5555", want: "203.0.113.7", internet: true},
		{name: "internet, forged first entry", xff: "10.0.0.5, 203.0.113.7, 192.168.1.1, 192.168.1.40",
			cf: "203.0.113.7", remote: "172.18.0.1:5555", want: "203.0.113.7", internet: true},
		{name: "lan client forging CF-Connecting-IP", xff: "192.168.1.101, 192.168.1.40",
			cf: "1.2.3.4", remote: "172.18.0.1:4444", want: "192.168.1.101", internet: true},
		{name: "lan through the proxy", xff: "192.168.1.101, 192.168.1.40", remote: "172.18.0.1:4444", want: "192.168.1.101"},
		{name: "lan, client forged a public address", xff: "8.8.8.8, 192.168.1.101, 192.168.1.40",
			remote: "172.18.0.1:4444", want: "192.168.1.101"},
		{name: "direct, header ignored", xff: "8.8.8.8", remote: "192.168.1.77:1234", want: "192.168.1.77"},
		{name: "direct (dev)", remote: "127.0.0.1:9999", want: "127.0.0.1"},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if c.cf != "" {
			r.Header.Set("CF-Connecting-IP", c.cf)
		}
		if got := s.clientIP(r); got != c.want {
			t.Errorf("%s: clientIP = %q, want %q", c.name, got, c.want)
		}
		if viaCloudflare(r) != c.internet {
			t.Errorf("%s: viaCloudflare = %v", c.name, !c.internet)
		}
	}
	// without trusted proxies nobody's header counts
	none := proxied(t, "")
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "172.18.0.1:1"
	r.Header.Set("X-Forwarded-For", "203.0.113.7")
	if got := none.clientIP(r); got != "172.18.0.1" {
		t.Errorf("no proxies: clientIP = %q", got)
	}
}

func TestHTTPS(t *testing.T) {
	s := proxied(t, "10.0.0.2")
	req := func(remote, proto string, tlsOn bool) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = remote
		if proto != "" {
			r.Header.Set("X-Forwarded-Proto", proto)
		}
		if tlsOn {
			r.TLS = &tls.ConnectionState{}
		}
		return r
	}
	for _, c := range []struct {
		name string
		r    *http.Request
		want bool
	}{
		{"plain http on the LAN", req("192.168.1.5:1", "", false), false},
		{"direct TLS", req("192.168.1.5:1", "", true), true},
		{"https through the proxy", req("10.0.0.2:1", "https", false), true},
		{"a visitor claiming https", req("192.168.1.5:1", "https", false), false},
	} {
		if got := s.https(c.r); got != c.want {
			t.Errorf("%s: https = %v", c.name, got)
		}
	}
}

func TestWorkerRefusesInternet(t *testing.T) {
	s := proxied(t, "192.168.1.40, 172.18.0.0/16")
	s.cfg.WorkerToken = "tok"
	ok := false
	h := s.worker(func(w http.ResponseWriter, r *http.Request) { ok = true })
	try := func(xff, cf string) int {
		ok = false
		r := httptest.NewRequest(http.MethodPost, "/internal/commit", nil)
		r.RemoteAddr = "172.18.0.1:1"
		r.Header.Set("Authorization", "Bearer tok")
		r.Header.Set("X-Forwarded-For", xff)
		if cf != "" {
			r.Header.Set("CF-Connecting-IP", cf)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	if code := try("192.168.1.101, 192.168.1.40", ""); code != 200 || !ok {
		t.Fatalf("LAN upload refused: %d", code)
	}
	// an internet visitor forging a private first hop (and even a private CF header) is refused
	if code := try("192.168.1.9, 198.51.100.4, 192.168.1.40", "192.168.1.9"); code != http.StatusForbidden || ok {
		t.Fatalf("internet upload allowed: %d", code)
	}
}
