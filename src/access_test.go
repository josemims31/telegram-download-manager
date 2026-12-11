package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestDashboardTransportAndTrustedProxy(t *testing.T) {
	for _, test := range []struct {
		name, peer, forwarded, forwardedPrefix, protocol, origin string
		trusted, upstreamTrusted, trustPrivate, restrict         bool
		secureCookie, requireHTTPS                               bool
		want                                                     int
	}{
		{name: "LAN HTTP login", peer: "192.168.10.4:4000", origin: "http://example.com", want: 200},
		{name: "public HTTP denied", peer: "198.51.100.12:4000", origin: "http://example.com", want: 403},
		{name: "untrusted forwarding denied", peer: "192.168.10.4:4000", forwarded: "10.0.0.8", protocol: "https", origin: "https://example.com", want: 403},
		{name: "trusted HTTPS login", peer: "127.0.0.1:4000", forwarded: "198.51.100.12", protocol: "https", origin: "https://example.com", trusted: true, restrict: true, secureCookie: true, want: 200},
		{name: "client ACL after forwarding", peer: "127.0.0.1:4000", forwarded: "198.51.100.13", protocol: "https", origin: "https://example.com", trusted: true, restrict: true, want: 403},
		{name: "loopback HTTP direct login with proxy enabled", peer: "127.0.0.1:4000", origin: "http://example.com", trusted: true, want: 200},
		{name: "private HTTP direct login with proxy enabled", peer: "192.168.10.4:4000", origin: "http://example.com", trustPrivate: true, want: 200},
		{name: "trusted private HTTPS proxy", peer: "10.0.0.8:4000", forwarded: "198.51.100.12", protocol: "https", origin: "https://example.com", trustPrivate: true, secureCookie: true, want: 200},
		{name: "require HTTPS for direct requests", peer: "172.20.1.2:4000", origin: "http://example.com", trustPrivate: true, requireHTTPS: true, want: 403},
		{name: "reject incomplete proxy headers", peer: "192.168.10.4:4000", forwarded: "198.51.100.12", origin: "https://example.com", trustPrivate: true, want: 403},
		{name: "client supplied prefix does not bypass ACL", peer: "127.0.0.1:4000", forwarded: "198.51.100.12, 198.51.100.13", protocol: "https", origin: "https://example.com", trusted: true, restrict: true, want: 403},
		{name: "nginx appends client to supplied prefix", peer: "127.0.0.1:4000", forwarded: "untrusted value, 198.51.100.12", protocol: "https", origin: "https://example.com", trusted: true, restrict: true, secureCookie: true, want: 200},
		{name: "trusted upstream proxy with multiple header lines", peer: "127.0.0.1:4000", forwardedPrefix: "198.51.100.12", forwarded: "10.0.0.8", protocol: "https", origin: "https://example.com", trusted: true, upstreamTrusted: true, restrict: true, secureCookie: true, want: 200},
		{name: "unknown upstream remains the client boundary", peer: "127.0.0.1:4000", forwardedPrefix: "198.51.100.12", forwarded: "10.0.0.8", protocol: "https", origin: "https://example.com", trusted: true, restrict: true, want: 403},
		{name: "invalid closest address rejected", peer: "127.0.0.1:4000", forwarded: "198.51.100.12, invalid", protocol: "https", origin: "https://example.com", trusted: true, restrict: true, want: 403},
		{name: "ambiguous forwarded scheme rejected", peer: "127.0.0.1:4000", forwarded: "198.51.100.12, 10.0.0.8", protocol: "https, http", origin: "https://example.com", trusted: true, upstreamTrusted: true, want: 403},
		{name: "HTTP proxy cannot carry a public login", peer: "127.0.0.1:4000", forwarded: "198.51.100.12", protocol: "http", origin: "http://example.com", trusted: true, want: 403},
		{name: "origin scheme must match", peer: "127.0.0.1:4000", forwarded: "198.51.100.12", protocol: "https", origin: "http://example.com", trusted: true, want: 403},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := Config{WebPassword: "an-isolated-test-password", SecureCookies: test.requireHTTPS}
			if test.trusted {
				cfg.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}
			}
			if test.upstreamTrusted {
				cfg.TrustedProxies = append(cfg.TrustedProxies, netip.MustParsePrefix("10.0.0.8/32"))
			}
			if test.trustPrivate {
				cfg.TrustedProxies = append(cfg.TrustedProxies, netip.MustParsePrefix("10.0.0.0/8"),
					netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16"))
			}
			if test.restrict {
				cfg.AllowedClients = []netip.Prefix{netip.MustParsePrefix("198.51.100.12/32")}
			}
			d := newDashboard(cfg, nil, false)
			r := httptest.NewRequest("POST", "/login", strings.NewReader(fmt.Sprintf(`{"password":%q}`, cfg.WebPassword)))
			r.RemoteAddr = test.peer
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", test.origin)
			if test.forwardedPrefix != "" {
				r.Header.Add("X-Forwarded-For", test.forwardedPrefix)
			}
			if test.forwarded != "" {
				r.Header.Add("X-Forwarded-For", test.forwarded)
			}
			if test.protocol != "" {
				r.Header.Set("X-Forwarded-Proto", test.protocol)
			}
			w := httptest.NewRecorder()
			d.routes().ServeHTTP(w, r)
			if w.Code != test.want {
				t.Fatalf("status = %d, want %d (%s)", w.Code, test.want, w.Body)
			}
			if w.Code == 200 {
				cookies := w.Result().Cookies()
				if len(cookies) != 1 || cookies[0].Secure != test.secureCookie {
					t.Fatalf("unexpected session cookie attributes: %v", cookies)
				}
			}
		})
	}
}

func TestDashboardLimitsOnlyLoginAttempts(t *testing.T) {
	cfg := Config{WebPassword: "an-isolated-test-password"}
	d := newDashboard(cfg, nil, false)
	handler := d.routes()
	login := func(ip, password string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/login", strings.NewReader(fmt.Sprintf(`{"password":%q}`, password)))
		r.RemoteAddr = ip + ":4000"
		r.Header.Set("Origin", "http://example.com")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for i := 0; i < maxLoginAttempts; i++ {
		if got := login("192.168.10.4", "wrong"); got.Code != http.StatusUnauthorized {
			t.Fatalf("failed login returned %d", got.Code)
		}
	}
	if got := login("192.168.10.4", cfg.WebPassword); got.Code != http.StatusTooManyRequests || got.Header().Get("Retry-After") == "" {
		t.Fatalf("rate-limited login returned %d (%v)", got.Code, got.Header())
	}
	if got := login("192.168.10.5", cfg.WebPassword); got.Code != http.StatusOK {
		t.Fatalf("separate client returned %d", got.Code)
	}
	r := httptest.NewRequest("GET", "/health", nil)
	r.RemoteAddr = "192.168.10.4:4000"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("health returned %d", w.Code)
	}
}

func TestForwardedClientIPFallsBackToImmediateProxyAssertion(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("10.0.0.8/32")}
	ip, ok := forwardedClientIP([]string{"127.0.0.1, 10.0.0.8"}, trusted)
	if !ok || ip != netip.MustParseAddr("10.0.0.8") {
		t.Fatalf("fallback address = %v, valid = %t", ip, ok)
	}
}

func TestLoginWindowExpires(t *testing.T) {
	var throttle loginThrottle
	ip := netip.MustParseAddr("192.168.10.4")
	now := time.Now()
	for i := 0; i < maxLoginAttempts; i++ {
		if wait := throttle.reserve(ip, now); wait != 0 {
			t.Fatal(wait)
		}
	}
	if wait := throttle.reserve(ip, now.Add(time.Second)); wait != loginWindow-time.Second {
		t.Fatal(wait)
	}
	if wait := throttle.reserve(ip, now.Add(loginWindow)); wait != 0 {
		t.Fatal(wait)
	}
}
