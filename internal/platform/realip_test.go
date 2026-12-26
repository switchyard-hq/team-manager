package platform_test

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/switchyard-hq/team-manager/internal/platform"
)

func TestRealIP(t *testing.T) {
	t.Parallel()
	edge := []netip.Prefix{netip.MustParsePrefix("172.28.0.0/24")}
	const edgePeer = "172.28.0.5:41000"
	tests := map[string]struct {
		trusted []netip.Prefix
		peer    string
		header  string
		want    string
	}{
		"from the edge":              {trusted: edge, peer: edgePeer, header: "203.0.113.7", want: "203.0.113.7:0"},
		"from the edge, IPv6 client": {trusted: edge, peer: edgePeer, header: "2001:db8::1", want: "[2001:db8::1]:0"},
		"from elsewhere: ignored": {
			trusted: edge, peer: "198.51.100.9:5000", header: "203.0.113.7", want: "198.51.100.9:5000",
		},
		"edge without the header": {trusted: edge, peer: edgePeer, want: "172.28.0.5:41000"},
		"edge with a bad header":  {trusted: edge, peer: edgePeer, header: "not-an-ip", want: "172.28.0.5:41000"},
		"no trusted proxies":      {peer: edgePeer, header: "203.0.113.7", want: "172.28.0.5:41000"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var seen string
			handler := platform.RealIP(tc.trusted, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				seen = r.RemoteAddr
			}))
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			request.RemoteAddr = tc.peer
			if tc.header != "" {
				request.Header.Set("X-Real-IP", tc.header)
			}
			handler.ServeHTTP(httptest.NewRecorder(), request)
			assert.Equal(t, tc.want, seen)
		})
	}
}
