package api

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"botcontrolplane/internal/config"
)

func TestClientIPTrustsProxyOnlyFromLoopback(t *testing.T) {
	cases := []struct {
		name     string
		host     string
		remote   string
		cfHeader string
		want     string
	}{
		{"loopback trusts CF header", "127.0.0.1", "127.0.0.1:1234", "203.0.113.9", "203.0.113.9"},
		{"non-loopback ignores CF header", "0.0.0.0", "10.0.0.5:1234", "203.0.113.9", "10.0.0.5"},
		{"invalid CF header falls back", "127.0.0.1", "127.0.0.1:1234", "not-an-ip", "127.0.0.1"},
		{"ipv6 loopback trusts header", "127.0.0.1", "[::1]:1234", "2001:db8::1", "2001:db8::1"},
		{"no header falls back", "127.0.0.1", "127.0.0.1:1234", "", "127.0.0.1"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			app := &App{Settings: &config.Settings{Host: test.host, TrustProxyHeaders: true}}
			if ip := net.ParseIP(test.host); ip != nil && ip.IsLoopback() {
				app.loopbackBind = true
			}
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = test.remote
			if test.cfHeader != "" {
				req.Header.Set("CF-Connecting-IP", test.cfHeader)
			}
			if got := app.clientIP(req); got != test.want {
				t.Fatalf("clientIP = %q, want %q", got, test.want)
			}
		})
	}
}
