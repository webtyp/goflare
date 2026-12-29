package goflare

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"webtyp.com/cloudflareapi"
	"webtyp.com/deploy"
	"webtyp.com/lang"
)

// Permission group names goflare needs, resolved to IDs at run time from
// GET /accounts/{a}/tokens/permission_groups. IDs are never hard-coded.
const (
	permWorkersScriptsWrite = "Workers Scripts Write"    // workers/scripts/*, workers/subdomain, assets-upload-session, secrets
	permD1Write             = "D1 Write"                 // d1/database/* (resolve, cmd/migrate queries)
	permR2StorageWrite      = "Workers R2 Storage Write" // R2 binding
	permZoneRead            = "Zone Read"                // zones
	permDNSWrite            = "DNS Write"                // zones/*/dns_records (DNSToken)
	permWorkersRoutesWrite  = "Workers Routes Write"     // workers/domains
	permZoneSettingsWrite   = "Zone Settings Write"      // zones/*/settings: HTTPS only, minimum TLS (cloudflareapi.AttachDomain)
	permZoneWAFWrite        = "Zone WAF Write"           // zones/*/rulesets/phases/http_ratelimit/entrypoint
)

// bootstrapExpiryMargin is how close to expiry the bootstrap token is
// reported as expiring (K2).
const bootstrapExpiryMargin = 7 * 24 * time.Hour

const (
	resourceAccountPrefix = "com.cloudflare.api.account."
	resourceZonePrefix    = "com.cloudflare.api.account.zone."
)

// permissionNeed is one row of requiredPermissions: a group and whether it
// is scoped to the zone of Domain (true) or to the account (false).
type permissionNeed struct {
	name string
	zone bool
}

func neededPermissions(p deploy.Plan) []permissionNeed {
	needs := []permissionNeed{{permWorkersScriptsWrite, false}}
	if len(p.Databases) > 0 {
		needs = append(needs, permissionNeed{permD1Write, false})
	}
	if len(p.Buckets) > 0 {
		needs = append(needs, permissionNeed{permR2StorageWrite, false})
	}
	if p.Domain != "" {
		needs = append(needs,
			permissionNeed{permZoneRead, true},
			permissionNeed{permWorkersRoutesWrite, true},
			permissionNeed{permZoneSettingsWrite, true},
			permissionNeed{permZoneWAFWrite, true},
		)
	}
	return needs
}

// requiredPermissions returns the token policies p needs: account groups
// scoped to accountID, zone groups scoped to zoneID (the zone of Domain).
func requiredPermissions(p deploy.Plan, client *cloudflareapi.Client, accountID, zoneID string) ([]map[string]any, error) {
	return resolvePolicies(client, accountID, zoneID, neededPermissions(p))
}

// resolvePolicies turns needs into token policies, resolving each group name to its id: account groups scoped to
// accountID, zone groups to zoneID.
func resolvePolicies(client *cloudflareapi.Client, accountID, zoneID string, needs []permissionNeed) ([]map[string]any, error) {
	res, err := client.Get(fmt.Sprintf("/accounts/%s/tokens/permission_groups", accountID))
	if err != nil {
		return nil, fmt.Errorf("fetch permission groups: %w", err)
	}
	var groups []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(res, &groups); err != nil {
		return nil, fmt.Errorf("parse permission groups: %w", err)
	}

	var policies []map[string]any
	for _, need := range needs {
		id := ""
		for _, g := range groups {
			if g.Name == need.name {
				id = g.ID
				break
			}
		}
		if id == "" {
			return nil, fmt.Errorf("%w: %s", ErrUnknownPermissionGroup, need.name)
		}
		resource := resourceAccountPrefix + accountID
		if need.zone {
			resource = resourceZonePrefix + zoneID
		}
		policies = append(policies, map[string]any{
			"effect":            "allow",
			"permission_groups": []map[string]any{{"id": id}},
			"resources":         map[string]any{resource: "*"},
		})
	}
	return policies, nil
}

// policyGrants flattens policies into sorted "groupID resource" pairs, the
// form in which two policy lists are compared.
func policyGrants(policies []map[string]any) []string {
	raw, _ := json.Marshal(policies)
	var parsed []struct {
		Groups []struct {
			ID string `json:"id"`
		} `json:"permission_groups"`
		Resources map[string]any `json:"resources"`
	}
	json.Unmarshal(raw, &parsed)
	var grants []string
	for _, pol := range parsed {
		for _, g := range pol.Groups {
			for r := range pol.Resources {
				grants = append(grants, g.ID+" "+r)
			}
		}
	}
	sort.Strings(grants)
	return grants
}

func policiesMatch(have, want []map[string]any) bool {
	h, w := policyGrants(have), policyGrants(want)
	if len(h) != len(w) {
		return false
	}
	for i := range h {
		if h[i] != w[i] {
			return false
		}
	}
	return true
}

func (b bootstrap) missing(item lang.Text) deploy.Missing {
	return deploy.Missing{
		Item:   item,
		Why:    textBootstrapWhy,
		Steps:  []lang.Text{textBootstrapStep1, textBootstrapStep2, textBootstrapStep3},
		Fix:    deploy.FixInput,
		Secret: true,
		Accept: func(val string) error {
			active, _, err := verifyBootstrap(b.client(val))
			if err != nil {
				return err
			}
			if !active {
				return ErrBootstrapTokenInactive
			}
			return b.personal.Set(KeyBootstrapToken, val)
		},
	}
}

// verifyBootstrap calls GET /user/tokens/verify. A rejected token is
// reported as inactive, not as an error.
func verifyBootstrap(client *cloudflareapi.Client) (active bool, expiresOn time.Time, err error) {
	res, err := client.Get("/user/tokens/verify")
	if err != nil {
		var apiErr *cloudflareapi.APIError
		if errors.As(err, &apiErr) && apiErr.Status < http.StatusInternalServerError {
			return false, time.Time{}, nil
		}
		return false, time.Time{}, fmt.Errorf("verify bootstrap token: %w", err)
	}
	var v struct {
		Status    string `json:"status"`
		ExpiresOn string `json:"expires_on"`
	}
	if err := json.Unmarshal(res, &v); err != nil {
		return false, time.Time{}, fmt.Errorf("parse token verify: %w", err)
	}
	if v.ExpiresOn != "" {
		if expiresOn, err = time.Parse(time.RFC3339, v.ExpiresOn); err != nil {
			return false, time.Time{}, fmt.Errorf("parse token expires_on %q: %w", v.ExpiresOn, err)
		}
	}
	return v.Status == "active", expiresOn, nil
}

// Check probes Cloudflare for missing resources and configuration.
func (t *Target) Check(p deploy.Plan, ci deploy.Destination) ([]deploy.Missing, error) {
	client, accountID, missing, err := t.boot().check()
	if err != nil || len(missing) > 0 {
		return missing, err
	}

	// K4
	if len(p.Databases) > 1 || len(p.Buckets) > 1 {
		return nil, ErrOneDatabaseOneBucket
	}

	// K5
	for _, db := range p.Databases {
		_, ok, err := client.D1DatabaseID(accountID, db.Name)
		if err != nil {
			return nil, err
		}
		if !ok {
			missing = append(missing, deploy.Missing{
				Item:  textD1Missing,
				Why:   textD1MissingWhy,
				Steps: []lang.Text{textD1MissingStep},
				Fix:   deploy.FixAutomatic,
			})
		}
	}

	// K6
	for _, bkt := range p.Buckets {
		ok, err := client.R2BucketExists(accountID, bkt.Name)
		if err != nil {
			return nil, err
		}
		if !ok {
			missing = append(missing, deploy.Missing{
				Item:  textR2Missing,
				Why:   textR2MissingWhy,
				Steps: []lang.Text{textR2MissingStep},
				Fix:   deploy.FixAutomatic,
			})
		}
	}

	// K7
	zoneID := ""
	if p.Domain != "" {
		if zoneID, err = client.ZoneOf(accountID, p.Domain); err != nil && !errors.Is(err, cloudflareapi.ErrNoZone) {
			return nil, err
		}
		if zoneID == "" {
			missing = append(missing, deploy.Missing{
				Item:  textDomainMissing,
				Why:   textDomainMissingWhy,
				Steps: []lang.Text{textDomainMissingStep},
				Fix:   deploy.FixManual,
			})
		}
	}

	// K8
	policies, err := requiredPermissions(p, client, accountID, zoneID)
	if err != nil {
		return nil, err
	}
	tokens, err := tokensNamed(client, accountID, accountTokenName(p))
	if err != nil {
		return nil, err
	}
	if !accountTokenValid(tokens, policies) {
		missing = append(missing, deploy.Missing{
			Item:  textAccountTokenMissing,
			Why:   textAccountTokenWhy,
			Steps: []lang.Text{textAccountTokenStep},
			Fix:   deploy.FixAutomatic,
		})
	}

	// K9
	hasToken, err := ci.Has("CLOUDFLARE_API_TOKEN")
	if err != nil {
		return nil, err
	}
	hasAccount, err := ci.Has("CLOUDFLARE_ACCOUNT_ID")
	if err != nil {
		return nil, err
	}
	if !hasToken || !hasAccount {
		missing = append(missing, deploy.Missing{
			Item:  textCISecretsMissing,
			Why:   textCISecretsMissingWhy,
			Steps: []lang.Text{textCISecretsMissingStep},
			Fix:   deploy.FixAutomatic,
		})
	}

	return missing, nil
}

// accountTokenValid reports whether exactly one token of the name exists, is
// active and grants exactly policies.
func accountTokenValid(tokens []accountToken, policies []map[string]any) bool {
	return len(tokens) == 1 && tokens[0].Status == "active" && policiesMatch(tokens[0].Policies, policies)
}

// check is K1–K3: the bootstrap token is saved, active and not about to expire, and it sees exactly one account. It
// returns a session on that account, or the one item the person must fix first.
func (b bootstrap) check() (*cloudflareapi.Client, string, []deploy.Missing, error) {
	// K1
	token, err := b.token()
	if err != nil {
		return nil, "", nil, err
	}
	if token == "" {
		return nil, "", []deploy.Missing{b.missing(textBootstrapMissing)}, nil
	}
	client := b.client(token)

	// K2
	active, expiresOn, err := verifyBootstrap(client)
	if err != nil {
		return nil, "", nil, err
	}
	if !active {
		return nil, "", []deploy.Missing{b.missing(textBootstrapInvalid)}, nil
	}
	if !expiresOn.IsZero() && time.Until(expiresOn) <= bootstrapExpiryMargin {
		return nil, "", []deploy.Missing{b.missing(textBootstrapExpiring)}, nil
	}

	// K3
	accounts, err := listAccounts(client)
	if err != nil {
		return nil, "", nil, err
	}
	if len(accounts) == 0 {
		return nil, "", []deploy.Missing{{
			Item:  textAccountHidden,
			Why:   textAccountHiddenWhy,
			Steps: []lang.Text{textAccountHiddenStep},
			Fix:   deploy.FixManual,
		}}, nil
	}
	if len(accounts) != 1 {
		return nil, "", []deploy.Missing{{
			Item:  textAccountLimit,
			Why:   textAccountLimitWhy,
			Steps: []lang.Text{textAccountLimitStep},
			Fix:   deploy.FixManual,
		}}, nil
	}
	return client, accounts[0], nil, nil
}
