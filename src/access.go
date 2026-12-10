package main

import (
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

type clientAccessKey struct{}

type clientAccess struct {
	ip     netip.Addr
	secure bool
}

func containsIP(networks []netip.Prefix, ip netip.Addr) bool {
	for _, network := range networks {
		if network.Contains(ip) || ip.Is4() && network.Contains(netip.AddrFrom16(ip.As16())) {
			return true
		}
	}
	return false
}

func requestAccess(r *http.Request, trusted []netip.Prefix) (clientAccess, bool) {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return clientAccess{}, false
	}
	access := clientAccess{peer.Addr().WithZone("").Unmap(), r.TLS != nil}
	forwarded := r.Header.Values("X-Forwarded-For")
	protocol := r.Header.Values("X-Forwarded-Proto")
	if !containsIP(trusted, access.ip) {
		return access, len(forwarded) == 0 && len(protocol) == 0
	}
	if len(forwarded) == 0 && len(protocol) == 0 && r.URL.Path == "/health" &&
		(r.Method == http.MethodGet || r.Method == http.MethodHead) {
		return access, true
	}
	// The trusted proxy replaces both headers with a single address and scheme.
	if len(forwarded) != 1 || len(protocol) != 1 || protocol[0] != "http" && protocol[0] != "https" {
		return clientAccess{}, false
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(forwarded[0]))
	if err != nil || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() {
		return clientAccess{}, false
	}
	return clientAccess{ip.Unmap(), protocol[0] == "https"}, true
}

func (a clientAccess) private() bool {
	return a.ip.IsLoopback() || a.ip.IsPrivate() || a.ip.IsLinkLocalUnicast()
}

func (a clientAccess) loginSource() netip.Addr {
	if a.ip.Is6() && !a.ip.IsLoopback() {
		return netip.PrefixFrom(a.ip, 64).Masked().Addr()
	}
	return a.ip
}

const loginWindow = time.Minute
const maxLoginAttempts = 5
const maxLoginSources = 4096

type loginAttempt struct {
	expires time.Time
	count   int
}

type loginThrottle struct {
	mu      sync.Mutex
	entries map[netip.Addr]loginAttempt
	sweepAt time.Time
}

func (l *loginThrottle) reserve(ip netip.Addr, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = make(map[netip.Addr]loginAttempt)
	}
	if !now.Before(l.sweepAt) {
		for ip, entry := range l.entries {
			if !now.Before(entry.expires) {
				delete(l.entries, ip)
			}
		}
		l.sweepAt = now.Add(loginWindow)
	}
	entry, exists := l.entries[ip]
	if !exists && len(l.entries) >= maxLoginSources {
		return l.sweepAt.Sub(now)
	}
	if !now.Before(entry.expires) {
		entry = loginAttempt{expires: now.Add(loginWindow)}
	}
	if entry.count >= maxLoginAttempts {
		return entry.expires.Sub(now)
	}
	entry.count++
	l.entries[ip] = entry
	return 0
}

func (l *loginThrottle) reset(ip netip.Addr) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, ip)
}
