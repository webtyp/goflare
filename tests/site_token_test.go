package goflare_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"webtyp.com/deploy"
	"webtyp.com/goflare"
	"webtyp.com/keyring"
	krtests "webtyp.com/keyring/tests"
)

// fakeTokenAPI answers the calls a ZoneTokenMaker makes and records the tokens it creates and deletes.
type fakeTokenAPI struct {
	mu        sync.Mutex
	zone      bool
	noAccount bool // the token lacks Account Settings Read: GET /accounts lists nothing
	created   []map[string]any
	deleted   []string
	existing  []map[string]any
}

func (f *fakeTokenAPI) start(t *testing.T) *httptest.Server {
	t.Helper()
	ok := func(w http.ResponseWriter, result any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/user/tokens/verify":
			ok(w, map[string]any{"status": "active"})
		case r.URL.Path == "/accounts":
			if f.noAccount {
				ok(w, []any{})
				return
			}
			ok(w, []map[string]any{{"id": "a"}})
		case r.URL.Path == "/zones":
			if f.zone && r.URL.Query().Get("name") == "example.com" {
				ok(w, []map[string]any{{"id": "z", "name": "example.com"}})
				return
			}
			ok(w, []any{})
		case r.URL.Path == "/accounts/a/tokens/permission_groups":
			ok(w, []map[string]any{
				{"id": "scripts", "name": "Workers Scripts Write"},
				{"id": "zone", "name": "Zone Read"},
				{"id": "routes", "name": "Workers Routes Write"},
				{"id": "waf", "name": "Zone WAF Write"},
				{"id": "dns", "name": "DNS Write"},
				{"id": "zone-settings", "name": "Zone Settings Write"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/a/tokens":
			ok(w, f.existing)
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/a/tokens":
			var body map[string]any
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			f.created = append(f.created, body)
			ok(w, map[string]any{"id": "new", "value": "site-token-value"})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/accounts/a/tokens/"):
			f.deleted = append(f.deleted, strings.TrimPrefix(r.URL.Path, "/accounts/a/tokens/"))
			ok(w, map[string]any{})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

var siteTokenSecret = deploy.Secret{Key: "CLOUDFLARE_SITE_TOKEN", What: "Publishes the site", Source: deploy.Created,
	CreatedBy: goflare.SiteToken, To: []deploy.Place{deploy.ToLocal}}

func siteTokenMaker(t *testing.T, srv *httptest.Server, withBootstrap bool) *goflare.ZoneTokenMaker {
	t.Helper()
	kr, _ := keyring.NewKeyring("goflare-test", krtests.NewMemProvider())
	if withBootstrap {
		if err := kr.Set(goflare.KeyBootstrapToken, "bootstrap"); err != nil {
			t.Fatal(err)
		}
	}
	m, err := goflare.NewSiteTokenMaker(goflare.ZoneTokenConfig{Personal: kr, BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSiteToken_MakesATokenLimitedToTheSiteAndRetiresTheOldOne(t *testing.T) {
	api := &fakeTokenAPI{zone: true, existing: []map[string]any{
		{"id": "old", "name": "webtyp-site-clinic"}, {"id": "other", "name": "webtyp-deploy-clinic"},
	}}
	m := siteTokenMaker(t, api.start(t), true)
	plan := deploy.Plan{Name: "clinic", Domain: "cms.example.com"}

	value, err := m.Make(plan, siteTokenSecret)
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	if value != "site-token-value" {
		t.Fatalf("value = %q", value)
	}
	if len(api.created) != 1 || api.created[0]["name"] != "webtyp-site-clinic" {
		t.Fatalf("created = %v", api.created)
	}
	raw, _ := json.Marshal(api.created[0]["policies"])
	policies := string(raw)
	for _, want := range []string{`"scripts"`, `"zone"`, `"routes"`, `"zone-settings"`, "com.cloudflare.api.account.a", "com.cloudflare.api.account.zone.z"} {
		if !strings.Contains(policies, want) {
			t.Fatalf("policies %s lack %s", policies, want)
		}
	}
	if strings.Contains(policies, `"waf"`) {
		t.Fatalf("a site token never edits WAF rules: %s", policies)
	}
	if len(api.deleted) != 1 || api.deleted[0] != "old" {
		t.Fatalf("deleted = %v, want only the previous site token", api.deleted)
	}
}

func TestSiteToken_CheckAsksForTheBootstrapTokenThenTheZone(t *testing.T) {
	api := &fakeTokenAPI{}
	srv := api.start(t)
	plan := deploy.Plan{Name: "clinic", Domain: "cms.example.com"}

	missing, err := siteTokenMaker(t, srv, false).Check(plan, siteTokenSecret)
	if err != nil || len(missing) != 1 || missing[0].Fix != deploy.FixInput || !missing[0].Secret {
		t.Fatalf("no bootstrap token: %+v, %v", missing, err)
	}

	missing, err = siteTokenMaker(t, srv, true).Check(plan, siteTokenSecret)
	if err != nil || len(missing) != 1 || missing[0].Fix != deploy.FixManual {
		t.Fatalf("zone not in the account: %+v, %v", missing, err)
	}

	api.zone = true
	if missing, err = siteTokenMaker(t, srv, true).Check(plan, siteTokenSecret); err != nil || len(missing) != 0 {
		t.Fatalf("ready: %+v, %v", missing, err)
	}

	if _, err := siteTokenMaker(t, srv, true).Check(deploy.Plan{Name: "clinic"}, siteTokenSecret); err != goflare.ErrZoneTokenNeedsDomain {
		t.Fatalf("no domain: err = %v", err)
	}
}

// A bootstrap token without Account Settings Read sees no account: the check asks to add that permission, and making
// the token says the same instead of «more than one account».
func TestSiteToken_ABootstrapTokenThatSeesNoAccountAsksForAccountSettingsRead(t *testing.T) {
	api := &fakeTokenAPI{zone: true, noAccount: true}
	srv := api.start(t)
	plan := deploy.Plan{Name: "clinic", Domain: "example.com"}

	missing, err := siteTokenMaker(t, srv, true).Check(plan, siteTokenSecret)
	if err != nil || len(missing) != 1 || missing[0].Fix != deploy.FixManual || missing[0].Item != "Cloudflare account access" {
		t.Fatalf("check: %+v, %v", missing, err)
	}
	if _, err := siteTokenMaker(t, srv, true).Make(plan, siteTokenSecret); !errors.Is(err, goflare.ErrNoAccountVisible) {
		t.Fatalf("make: err = %v, want ErrNoAccountVisible", err)
	}
}

// The server's token reaches the DNS records of its domain's zone and nothing else, and never retires the site token.
func TestDNSToken_IsLimitedToTheDNSOfTheZone(t *testing.T) {
	api := &fakeTokenAPI{zone: true, existing: []map[string]any{
		{"id": "old", "name": "webtyp-dns-clinic"}, {"id": "site", "name": "webtyp-site-clinic"},
	}}
	kr, _ := keyring.NewKeyring("goflare-test", krtests.NewMemProvider())
	if err := kr.Set(goflare.KeyBootstrapToken, "bootstrap"); err != nil {
		t.Fatal(err)
	}
	m, err := goflare.NewDNSTokenMaker(goflare.ZoneTokenConfig{Personal: kr, BaseURL: api.start(t).URL})
	if err != nil {
		t.Fatal(err)
	}
	if m.ID() != goflare.DNSToken {
		t.Fatalf("ID = %q", m.ID())
	}
	if _, err := m.Make(deploy.Plan{Name: "clinic", Domain: "cms.example.com"}, deploy.Secret{}); err != nil {
		t.Fatalf("Make: %v", err)
	}
	raw, _ := json.Marshal(api.created[0])
	token := string(raw)
	for _, want := range []string{`"webtyp-dns-clinic"`, `"dns"`, `"zone"`, "com.cloudflare.api.account.zone.z"} {
		if !strings.Contains(token, want) {
			t.Fatalf("token %s lacks %s", token, want)
		}
	}
	for _, never := range []string{`"scripts"`, `"routes"`, `"zone-settings"`, `"waf"`} {
		if strings.Contains(token, never) {
			t.Fatalf("token %s must not have %s", token, never)
		}
	}
	if len(api.deleted) != 1 || api.deleted[0] != "old" {
		t.Fatalf("deleted = %v, want only the previous DNS token", api.deleted)
	}
}
