package goflare

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// Tunnel is a Cloudflare Tunnel shared by all apps on one server (D4, D6).
type Tunnel struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Token string `json:"token"`
}

// TunnelIngress maps one public hostname to an internal Docker service on webtyp-edge (D6).
type TunnelIngress struct {
	Hostname         string
	Service          string // e.g. "https://shop-app:8444"
	OriginServerName string // optional TLS SNI for origin verification
}

// WAFRule declares one custom Cloudflare WAF rule for a zone (D4).
type WAFRule struct {
	Description string `json:"description"`
	Expression  string `json:"expression"`
	Action      string `json:"action"` // e.g. "block"
}

// EnsureTunnel finds an existing active tunnel named name in accountID, or creates one
// with remote Cloudflare-managed configuration, and returns its ID and run token.
func (c *CfClient) EnsureTunnel(accountID, name string) (Tunnel, error) {
	listPath := fmt.Sprintf("/accounts/%s/cfd_tunnel?name=%s&is_deleted=false", accountID, url.QueryEscape(name))
	raw, err := c.get(listPath)
	if err != nil {
		return Tunnel{}, fmt.Errorf("list tunnels: %w", err)
	}
	var existing []Tunnel
	if err := json.Unmarshal(raw, &existing); err != nil {
		return Tunnel{}, fmt.Errorf("parse tunnels: %w", err)
	}

	var t Tunnel
	if len(existing) > 0 {
		t = existing[0]
	} else {
		body, err := json.Marshal(map[string]string{
			"name":       name,
			"config_src": "cloudflare",
		})
		if err != nil {
			return Tunnel{}, err
		}
		createdRaw, err := c.post(fmt.Sprintf("/accounts/%s/cfd_tunnel", accountID), body)
		if err != nil {
			return Tunnel{}, fmt.Errorf("create tunnel %s: %w", name, err)
		}
		if err := json.Unmarshal(createdRaw, &t); err != nil {
			return Tunnel{}, fmt.Errorf("parse created tunnel: %w", err)
		}
	}

	if t.Token == "" {
		tokRaw, err := c.get(fmt.Sprintf("/accounts/%s/cfd_tunnel/%s/token", accountID, t.ID))
		if err != nil {
			return Tunnel{}, fmt.Errorf("fetch tunnel token: %w", err)
		}
		var tok string
		if err := json.Unmarshal(tokRaw, &tok); err != nil {
			return Tunnel{}, fmt.Errorf("parse tunnel token: %w", err)
		}
		t.Token = strings.TrimSpace(tok)
	}
	return t, nil
}

// EnsureTunnelIngress configures all hostname ingress routes on tunnelID plus the
// required catch-all HTTP 404 rule (D6).
func (c *CfClient) EnsureTunnelIngress(accountID, tunnelID string, routes []TunnelIngress) error {
	ingress := make([]map[string]any, 0, len(routes)+1)
	for _, r := range routes {
		entry := map[string]any{
			"hostname": r.Hostname,
			"service":  r.Service,
		}
		if r.OriginServerName != "" {
			entry["originRequest"] = map[string]any{
				"originServerName": r.OriginServerName,
			}
		}
		ingress = append(ingress, entry)
	}
	ingress = append(ingress, map[string]any{"service": "http_status:404"})

	body, err := json.Marshal(map[string]any{
		"config": map[string]any{"ingress": ingress},
	})
	if err != nil {
		return err
	}
	_, err = c.put(fmt.Sprintf("/accounts/%s/cfd_tunnel/%s/configurations", accountID, tunnelID), body)
	if err != nil {
		return fmt.Errorf("configure tunnel ingress: %w", err)
	}
	return nil
}

// EnsureTunnelDNS creates or updates the proxied CNAME pointing hostname to tunnelID.cfargotunnel.com.
func (c *CfClient) EnsureTunnelDNS(zoneID, hostname, tunnelID string) error {
	target := tunnelID + ".cfargotunnel.com"
	listPath := fmt.Sprintf("/zones/%s/dns_records?type=CNAME&name=%s", zoneID, url.QueryEscape(hostname))
	raw, err := c.get(listPath)
	if err != nil {
		return fmt.Errorf("list DNS records for %s: %w", hostname, err)
	}
	var records []struct {
		ID      string `json:"id"`
		Content string `json:"content"`
		Proxied bool   `json:"proxied"`
	}
	if err := json.Unmarshal(raw, &records); err != nil {
		return fmt.Errorf("parse DNS records: %w", err)
	}

	payload, err := json.Marshal(map[string]any{
		"type":    "CNAME",
		"name":    hostname,
		"content": target,
		"proxied": true,
	})
	if err != nil {
		return err
	}
	if len(records) == 0 {
		_, err = c.post(fmt.Sprintf("/zones/%s/dns_records", zoneID), payload)
		return err
	}
	if records[0].Content == target && records[0].Proxied {
		return nil
	}
	_, err = c.put(fmt.Sprintf("/zones/%s/dns_records/%s", zoneID, records[0].ID), payload)
	return err
}

// EnsureCustomWAFRules replaces the zone's custom WAF entrypoint ruleset with rules (D4).
func (c *CfClient) EnsureCustomWAFRules(zoneID string, rules []WAFRule) error {
	body, err := json.Marshal(map[string]any{"rules": rules})
	if err != nil {
		return err
	}
	_, err = c.put(fmt.Sprintf("/zones/%s/rulesets/phases/http_request_firewall_custom/entrypoint", zoneID), body)
	if err != nil {
		return fmt.Errorf("configure custom WAF rules: %w", err)
	}
	return nil
}

// EnsureR2Bucket creates bucketName in accountID when it does not already exist (D4).
func (c *CfClient) EnsureR2Bucket(accountID, bucketName string) error {
	ok, err := r2Exists(c, accountID, bucketName)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	return createNamed(c, fmt.Sprintf("/accounts/%s/r2/buckets", accountID), bucketName)
}
