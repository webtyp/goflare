package goflare

import (
	"errors"
	"fmt"

	"webtyp.com/cloudflareapi"
	"webtyp.com/deploy"
)

// Provision creates what is missing and delivers the target's own CI
// secrets to ci. Idempotent: the only CI secret it replaces is
// CLOUDFLARE_API_TOKEN, and only when the account token is absent or wrong
// (the old value no longer works).
func (t *Target) Provision(p deploy.Plan, ci deploy.Destination) error {
	if len(p.Databases) > 1 || len(p.Buckets) > 1 {
		return ErrOneDatabaseOneBucket
	}
	client, accountID, err := t.boot().session()
	if err != nil {
		return err
	}

	for _, db := range p.Databases {
		_, ok, err := client.D1DatabaseID(accountID, db.Name)
		if err != nil {
			return err
		}
		if !ok {
			if err := client.CreateD1Database(accountID, db.Name); err != nil {
				return fmt.Errorf("create D1 database %s: %w", db.Name, err)
			}
		}
	}

	for _, bkt := range p.Buckets {
		ok, err := client.R2BucketExists(accountID, bkt.Name)
		if err != nil {
			return err
		}
		if !ok {
			if err := client.CreateR2Bucket(accountID, bkt.Name); err != nil {
				return fmt.Errorf("create R2 bucket %s: %w", bkt.Name, err)
			}
		}
	}

	policies, tokens, err := t.tokenState(client, accountID, p)
	if err != nil {
		return err
	}
	hasCIToken, err := ci.Has("CLOUDFLARE_API_TOKEN")
	if err != nil {
		return err
	}
	if !accountTokenValid(tokens, policies) || !hasCIToken {
		if err := replaceAccountToken(client, accountID, p, policies, tokens, ci); err != nil {
			return err
		}
	}

	hasAccount, err := ci.Has("CLOUDFLARE_ACCOUNT_ID")
	if err != nil {
		return err
	}
	if !hasAccount {
		if err := ci.Put("CLOUDFLARE_ACCOUNT_ID", accountID); err != nil {
			return fmt.Errorf("put CLOUDFLARE_ACCOUNT_ID to CI: %w", err)
		}
	}
	return nil
}

// Rotate replaces every production secret the target owns: it always
// creates a new account token, puts it in ci, then deletes the old one.
func (t *Target) Rotate(p deploy.Plan, ci deploy.Destination) error {
	client, accountID, err := t.boot().session()
	if err != nil {
		return err
	}
	policies, tokens, err := t.tokenState(client, accountID, p)
	if err != nil {
		return err
	}
	return replaceAccountToken(client, accountID, p, policies, tokens, ci)
}

// tokenState returns the policies p requires and the existing account
// tokens of p's name.
func (t *Target) tokenState(client *cloudflareapi.Client, accountID string, p deploy.Plan) ([]map[string]any, []accountToken, error) {
	zoneID := ""
	if p.Domain != "" {
		var err error
		if zoneID, err = client.ZoneOf(accountID, p.Domain); err != nil {
			if errors.Is(err, cloudflareapi.ErrNoZone) {
				return nil, nil, fmt.Errorf("%w: %s", ErrZoneNotFound, p.Domain)
			}
			return nil, nil, err
		}
	}
	policies, err := requiredPermissions(p, client, accountID, zoneID)
	if err != nil {
		return nil, nil, err
	}
	tokens, err := tokensNamed(client, accountID, accountTokenName(p))
	if err != nil {
		return nil, nil, err
	}
	return policies, tokens, nil
}
