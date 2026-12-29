package goflare_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"webtyp.com/cloudflareapi"
	"webtyp.com/goflare"
)

func TestDeploy_StopsWhenTheDomainCannotBeHTTPSOnly(t *testing.T) {
	withCloudflareToken(t)
	env := newTestEnv(t)
	attached := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/assets-upload-session"):
			w.Write([]byte(`{"success":true,"result":{"jwt":"session-jwt","buckets":[]}}`))
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/workers/scripts/"):
			w.Write([]byte(`{"success":true,"result":{}}`))
		case strings.HasSuffix(r.URL.Path, "/zones"):
			w.Write([]byte(`{"success":true,"result":[{"id":"zone-123","name":"example.com"}]}`))
		case strings.Contains(r.URL.Path, "/workers/domains"):
			attached = true
			w.Write([]byte(`{"success":true,"result":{}}`))
		default: // the token may not touch the zone's settings
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"success":false,"errors":[{"code":9109,"message":"Unauthorized"}]}`))
		}
	}))
	defer server.Close()

	g := goflare.New(&goflare.Config{
		AccountID: "acc-123", WorkerName: "my-worker",
		PublicDir: env.PublicDir, OutputDir: env.OutputDir,
		Domain: "app.example.com",
	})
	g.BaseURL = server.URL

	if err := g.Deploy(); !errors.Is(err, cloudflareapi.ErrHTTPSNotEnforced) {
		t.Fatalf("Deploy error = %v, want ErrHTTPSNotEnforced", err)
	}
	if attached {
		t.Fatal("the domain was attached to a zone that still answers over plain HTTP")
	}
}
