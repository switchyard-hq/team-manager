package platform

import (
	"net"
	"net/http"
	"net/netip"
)

// headerRealIP is where a trusted proxy (the nginx edge) puts the client's
// address; the proxy overwrites whatever the client sent.
const headerRealIP = "X-Real-IP"

// RealIP sets r.RemoteAddr to the client's address when the connection
// comes from one of trusted (a proxy in front of the service), taken from
// the proxy's X-Real-IP header. From anywhere else the header is ignored:
// a client could set it to pass for someone else. With no trusted
// prefixes, next is returned unchanged.
func RealIP(trusted []netip.Prefix, next http.Handler) http.Handler {
	if len(trusted) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if client, ok := forwardedClient(trusted, r); ok {
			r.RemoteAddr = net.JoinHostPort(client.String(), "0")
		}
		next.ServeHTTP(w, r)
	})
}

func forwardedClient(trusted []netip.Prefix, r *http.Request) (netip.Addr, bool) {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !contains(trusted, peer.Addr().Unmap()) {
		return netip.Addr{}, false
	}
	client, err := netip.ParseAddr(r.Header.Get(headerRealIP))
	if err != nil {
		return netip.Addr{}, false
	}
	return client.Unmap(), true
}

func contains(prefixes []netip.Prefix, addr netip.Addr) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}
