package goflare_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
)

// MockHTTPServer is a fake Cloudflare API whose zones are already HTTPS-only with TLS 1.2; handler answers the rest.
func MockHTTPServer(handler http.HandlerFunc) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/settings/always_use_https"):
			w.Write([]byte(`{"success":true,"result":{"value":"on"}}`))
		case strings.HasSuffix(r.URL.Path, "/settings/min_tls_version"):
			w.Write([]byte(`{"success":true,"result":{"value":"1.2"}}`))
		default:
			handler(w, r)
		}
	}))
}
