package goflare_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"webtyp.com/goflare"
)

func TestCloudflareTunnelWAFAndR2API(t *testing.T) {
	var createdTunnel, setIngress, createdDNS, setWAF, createdR2 bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		okResp := func(result any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result})
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acc1/cfd_tunnel":
			okResp([]any{})
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/acc1/cfd_tunnel":
			createdTunnel = true
			okResp(map[string]any{"id": "tun-99", "name": "office-host"})
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acc1/cfd_tunnel/tun-99/token":
			okResp("eyJ-tunnel-token")
		case r.Method == http.MethodPut && r.URL.Path == "/accounts/acc1/cfd_tunnel/tun-99/configurations":
			setIngress = true
			okResp(map[string]any{"version": 1})
		case r.Method == http.MethodGet && r.URL.Path == "/zones/z1/dns_records":
			okResp([]any{})
		case r.Method == http.MethodPost && r.URL.Path == "/zones/z1/dns_records":
			createdDNS = true
			okResp(map[string]any{"id": "rec-1"})
		case r.Method == http.MethodPut && r.URL.Path == "/zones/z1/rulesets/phases/http_request_firewall_custom/entrypoint":
			setWAF = true
			okResp(map[string]any{"id": "rs-1"})
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acc1/r2/buckets":
			okResp(map[string]any{"buckets": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/acc1/r2/buckets":
			createdR2 = true
			okResp(map[string]any{"name": "host-backups"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cf := &goflare.CfClient{Token: "cf-tok", BaseURL: srv.URL, HttpClient: srv.Client()}

	tun, err := cf.EnsureTunnel("acc1", "office-host")
	if err != nil || tun.ID != "tun-99" || tun.Token != "eyJ-tunnel-token" {
		t.Fatalf("EnsureTunnel: tun=%+v err=%v", tun, err)
	}
	if err := cf.EnsureTunnelIngress("acc1", tun.ID, []goflare.TunnelIngress{
		{Hostname: "shop.example.com", Service: "https://shop-app:8444", OriginServerName: "shop.example.com"},
	}); err != nil {
		t.Fatalf("EnsureTunnelIngress: %v", err)
	}
	if err := cf.EnsureTunnelDNS("z1", "shop.example.com", tun.ID); err != nil {
		t.Fatalf("EnsureTunnelDNS: %v", err)
	}
	if err := cf.EnsureCustomWAFRules("z1", []goflare.WAFRule{
		{Description: "Block admin", Expression: `starts_with(http.request.uri.path, "/admin")`, Action: "block"},
	}); err != nil {
		t.Fatalf("EnsureCustomWAFRules: %v", err)
	}
	if err := cf.EnsureR2Bucket("acc1", "host-backups"); err != nil {
		t.Fatalf("EnsureR2Bucket: %v", err)
	}

	if !createdTunnel || !setIngress || !createdDNS || !setWAF || !createdR2 {
		t.Fatalf("expected all Cloudflare API steps to execute: tunnel=%v ingress=%v dns=%v waf=%v r2=%v",
			createdTunnel, setIngress, createdDNS, setWAF, createdR2)
	}
}
