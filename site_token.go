package goflare

import (
	"errors"
	"fmt"

	"webtyp.com/cloudflareapi"
	"webtyp.com/deploy"
	"webtyp.com/keyring"
	"webtyp.com/lang"
)

// SiteToken is the SecretMaker a project names in config/deploy.go for the Cloudflare token that publishes its public
// website to a Worker (publicsite/backend.WorkerPublisher). The token may edit the account's Workers and read the
// zone of Plan.Domain, change that zone's settings (it is limited to HTTPS) and attach Workers to its hostnames,
// nothing else.
//
//	Secrets: []deploy.Secret{{Key: "CLOUDFLARE_SITE_TOKEN", What: "Publishes the public site to Cloudflare",
//		Source: deploy.Created, CreatedBy: goflare.SiteToken, To: []deploy.Place{deploy.ToLocal}}}
const SiteToken deploy.MakerID = "webtyp.com/goflare.SiteToken"

// siteTokenPrefix starts the name of the account token SiteToken makes for a plan: one per plan.
const siteTokenPrefix = "webtyp-site-"

// DNSToken is the SecretMaker of the Cloudflare token a server you own proves its domain with, to get its HTTPS
// certificate without being on the internet (webtyp/selfupdate hands it to the server). The token may edit the DNS
// records of the zone of Plan.Domain, nothing else.
const DNSToken deploy.MakerID = "webtyp.com/goflare.DNSToken"

// dnsTokenPrefix starts the name of the account token DNSToken makes for a plan: one per plan.
const dnsTokenPrefix = "webtyp-dns-"

// ErrZoneTokenNeedsDomain is returned when the plan has no Domain: the token is limited to its zone.
var ErrZoneTokenNeedsDomain = errors.New("goflare: this token needs Plan.Domain, whose zone it is limited to")

// ZoneTokenConfig configures a ZoneTokenMaker.
type ZoneTokenConfig struct {
	Personal *keyring.Keyring // the person's keyring, holding their bootstrap token
	BaseURL  string           // Cloudflare API base; "" = https://api.cloudflare.com/client/v4
}

// ZoneTokenMaker implements deploy.SecretMaker for SiteToken and DNSToken: account tokens limited to what one use of
// the zone of Plan.Domain needs.
type ZoneTokenMaker struct {
	boot        bootstrap
	id          deploy.MakerID
	namePrefix  string
	permissions []permissionNeed
}

var _ deploy.SecretMaker = (*ZoneTokenMaker)(nil)

// NewSiteTokenMaker creates the maker of SiteToken secrets.
func NewSiteTokenMaker(cfg ZoneTokenConfig) (*ZoneTokenMaker, error) {
	return newZoneTokenMaker(cfg, SiteToken, siteTokenPrefix, sitePermissions)
}

// NewDNSTokenMaker creates the maker of DNSToken secrets.
// Example: m, err := goflare.NewDNSTokenMaker(goflare.ZoneTokenConfig{Personal: kr}); token, err := m.Make(plan, secret)
func NewDNSTokenMaker(cfg ZoneTokenConfig) (*ZoneTokenMaker, error) {
	return newZoneTokenMaker(cfg, DNSToken, dnsTokenPrefix, dnsPermissions)
}

func newZoneTokenMaker(cfg ZoneTokenConfig, id deploy.MakerID, namePrefix string, permissions []permissionNeed) (*ZoneTokenMaker, error) {
	if cfg.Personal == nil {
		return nil, ErrNoPersonalKeyring
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = cloudflareapi.DefaultBaseURL
	}
	return &ZoneTokenMaker{
		boot:        bootstrap{personal: cfg.Personal, baseURL: cfg.BaseURL},
		id:          id,
		namePrefix:  namePrefix,
		permissions: permissions,
	}, nil
}

// ID returns the MakerID this maker answers to.
func (m *ZoneTokenMaker) ID() deploy.MakerID { return m.id }

// dnsPermissions is what a DNS token may do: find the zone and write the record that proves the domain.
var dnsPermissions = []permissionNeed{
	{permZoneRead, true},
	{permDNSWrite, true},
}

// sitePermissions is what a site token may do: upload the Worker and its files, find the zone, attach the Worker to
// the zone's hostnames and limit the zone to HTTPS.
var sitePermissions = []permissionNeed{
	{permWorkersScriptsWrite, false},
	{permZoneRead, true},
	{permWorkersRoutesWrite, true},
	{permZoneSettingsWrite, true},
}

// Check reports what making the token still needs: the person's bootstrap token, one account, and the zone of
// Plan.Domain in it.
func (m *ZoneTokenMaker) Check(p deploy.Plan, s deploy.Secret) ([]deploy.Missing, error) {
	if p.Domain == "" {
		return nil, ErrZoneTokenNeedsDomain
	}
	client, accountID, missing, err := m.boot.check()
	if err != nil || len(missing) > 0 {
		return missing, err
	}
	if _, err := client.ZoneOf(accountID, p.Domain); err != nil {
		if errors.Is(err, cloudflareapi.ErrNoZone) {
			return []deploy.Missing{{
				Item:  textDomainMissing,
				Why:   textDomainMissingWhy,
				Steps: []lang.Text{textDomainMissingStep},
				Fix:   deploy.FixManual,
			}}, nil
		}
		return nil, err
	}
	return nil, nil
}

// Make creates a new token for p and deletes the ones made before, which then stop working. The value is never
// stored here nor logged: the caller puts it at the secret's places.
func (m *ZoneTokenMaker) Make(p deploy.Plan, s deploy.Secret) (string, error) {
	if p.Domain == "" {
		return "", ErrZoneTokenNeedsDomain
	}
	client, accountID, err := m.boot.session()
	if err != nil {
		return "", err
	}
	zoneID, err := client.ZoneOf(accountID, p.Domain)
	if err != nil {
		if errors.Is(err, cloudflareapi.ErrNoZone) {
			return "", fmt.Errorf("%w: %s", ErrZoneNotFound, p.Domain)
		}
		return "", err
	}
	policies, err := resolvePolicies(client, accountID, zoneID, m.permissions)
	if err != nil {
		return "", err
	}
	name := m.namePrefix + p.Name
	old, err := tokensNamed(client, accountID, name)
	if err != nil {
		return "", err
	}
	value, err := createAccountToken(client, accountID, name, policies)
	if err != nil {
		return "", err
	}
	if err := deleteAccountTokens(client, accountID, old); err != nil {
		return "", err
	}
	return value, nil
}
