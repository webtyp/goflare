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
// zone of Plan.Domain and attach Workers to its hostnames, nothing else.
//
//	Secrets: []deploy.Secret{{Key: "CLOUDFLARE_SITE_TOKEN", What: "Publishes the public site to Cloudflare",
//		Source: deploy.Created, CreatedBy: goflare.SiteToken, To: []deploy.Place{deploy.ToLocal}}}
const SiteToken deploy.MakerID = "webtyp.com/goflare.SiteToken"

// siteTokenPrefix starts the name of the account token SiteToken makes for a plan: one per plan.
const siteTokenPrefix = "webtyp-site-"

// ErrSiteTokenNeedsDomain is returned when a plan names SiteToken but no Domain: the token is limited to its zone.
var ErrSiteTokenNeedsDomain = errors.New("goflare: a SiteToken secret needs Plan.Domain, whose zone the token is limited to")

// SiteTokenConfig configures a SiteTokenMaker.
type SiteTokenConfig struct {
	Personal *keyring.Keyring // the person's keyring, holding their bootstrap token
	BaseURL  string           // Cloudflare API base; "" = https://api.cloudflare.com/client/v4
}

// SiteTokenMaker implements deploy.SecretMaker for SiteToken.
type SiteTokenMaker struct {
	boot bootstrap
}

var _ deploy.SecretMaker = (*SiteTokenMaker)(nil)

// NewSiteTokenMaker creates the maker of SiteToken secrets.
func NewSiteTokenMaker(cfg SiteTokenConfig) (*SiteTokenMaker, error) {
	if cfg.Personal == nil {
		return nil, ErrNoPersonalKeyring
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = cloudflareapi.DefaultBaseURL
	}
	return &SiteTokenMaker{boot: bootstrap{personal: cfg.Personal, baseURL: cfg.BaseURL}}, nil
}

// ID returns SiteToken.
func (m *SiteTokenMaker) ID() deploy.MakerID { return SiteToken }

// sitePermissions is what a site token may do: upload the Worker and its files, find the zone, attach the Worker to
// the zone's hostnames.
var sitePermissions = []permissionNeed{
	{permWorkersScriptsWrite, false},
	{permZoneRead, true},
	{permWorkersRoutesWrite, true},
}

// Check reports what making the token still needs: the person's bootstrap token, one account, and the zone of
// Plan.Domain in it.
func (m *SiteTokenMaker) Check(p deploy.Plan, s deploy.Secret) ([]deploy.Missing, error) {
	if p.Domain == "" {
		return nil, ErrSiteTokenNeedsDomain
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

// Make creates a new site token for p and deletes the ones made before, which then stop working. The value is never
// stored here nor logged: the caller puts it at the secret's places.
func (m *SiteTokenMaker) Make(p deploy.Plan, s deploy.Secret) (string, error) {
	if p.Domain == "" {
		return "", ErrSiteTokenNeedsDomain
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
	policies, err := resolvePolicies(client, accountID, zoneID, sitePermissions)
	if err != nil {
		return "", err
	}
	name := siteTokenPrefix + p.Name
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
