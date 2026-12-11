package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSameOriginWithPortsAndForwardedHost(t *testing.T) {
	cases := []struct {
		name           string
		host           string
		forwardedHost  string
		forwardedProto string
		origin         string
		want           bool
	}{
		{
			name:   "same host same port accepted",
			host:   "example.com:8080",
			origin: "http://example.com:8080",
			want:   true,
		},
		{
			name:   "same host different port rejected",
			host:   "example.com:8080",
			origin: "http://example.com:9090",
			want:   false,
		},
		{
			name:   "same host explicit port versus implicit origin port rejected",
			host:   "example.com:8080",
			origin: "http://example.com",
			want:   false,
		},
		{
			name:   "http default port normalization host with port",
			host:   "example.com:80",
			origin: "http://example.com",
			want:   true,
		},
		{
			name:   "http default port normalization origin with port",
			host:   "example.com",
			origin: "http://example.com:80",
			want:   true,
		},
		{
			name:           "https default port normalization",
			host:           "example.com:443",
			forwardedProto: "https",
			origin:         "https://example.com",
			want:           true,
		},
		{
			name:           "https default origin port versus http forwarded proto rejected",
			host:           "example.com",
			forwardedProto: "http",
			origin:         "https://example.com:443",
			want:           false,
		},
		{
			name:   "different host rejected",
			host:   "example.com",
			origin: "http://other.example",
			want:   false,
		},
		{
			name:   "implicit https origin port versus plain http host rejected",
			host:   "example.com",
			origin: "https://example.com",
			want:   false,
		},
		{
			name:          "forwarded https host without forwarded proto accepted",
			host:          "internal:8080",
			forwardedHost: "example.com",
			origin:        "https://example.com",
			want:          true,
		},
		{
			name:          "forwarded host matches while internal host differs",
			host:          "internal:8080",
			forwardedHost: "example.com",
			origin:        "http://example.com",
			want:          true,
		},
		{
			name:           "forwarded host with port matches https origin",
			host:           "internal:8080",
			forwardedHost:  "example.com:8443",
			forwardedProto: "https",
			origin:         "https://example.com:8443",
			want:           true,
		},
		{
			name:           "forwarded host default port normalization",
			host:           "internal:8080",
			forwardedHost:  "example.com:443",
			forwardedProto: "https",
			origin:         "https://example.com",
			want:           true,
		},
		{
			name:          "forwarded host does not accept mismatching origin",
			host:          "internal:8080",
			forwardedHost: "example.com",
			origin:        "http://evil.example",
			want:          false,
		},
		{
			name:          "forwarded host different port rejected",
			host:          "internal:8080",
			forwardedHost: "example.com:8443",
			origin:        "http://example.com:9090",
			want:          false,
		},
		{
			name:   "null origin rejected",
			host:   "example.com",
			origin: "null",
			want:   false,
		},
		{
			name:   "missing origin allowed",
			host:   "example.com",
			origin: "",
			want:   true,
		},
		{
			name:   "ipv6 same port accepted",
			host:   "[::1]:8080",
			origin: "http://[::1]:8080",
			want:   true,
		},
		{
			name:   "ipv6 different port rejected",
			host:   "[::1]:8080",
			origin: "http://[::1]:9090",
			want:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://"+tc.host+"/", nil)
			req.Host = tc.host
			if tc.forwardedHost != "" {
				req.Header.Set("X-Forwarded-Host", tc.forwardedHost)
			}
			if tc.forwardedProto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.forwardedProto)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if got := sameOrigin(req); got != tc.want {
				t.Fatalf("sameOrigin(host=%q forwardedHost=%q forwardedProto=%q origin=%q) = %v, want %v",
					tc.host, tc.forwardedHost, tc.forwardedProto, tc.origin, got, tc.want)
			}
		})
	}
}
