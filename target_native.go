package goflare

import (
	"encoding/json"
	"errors"
	"fmt"

	"webtyp.com/cloudflareapi"
	"webtyp.com/deploy"
	"webtyp.com/keyring"
)

// TargetConfig configures a Target.
type TargetConfig struct {
	Personal *keyring.Keyring // the person's keyring (not the project's)
	RootDir  string           // the project root
	BaseURL  string           // Cloudflare API base; "" = https://api.cloudflare.com/client/v4
}

// Target implements deploy.Target for a Cloudflare Worker with static assets.
type Target struct {
	cfg TargetConfig
}

var _ deploy.Target = (*Target)(nil)

// NewTarget creates a new Target.
func NewTarget(cfg TargetConfig) (*Target, error) {
	if cfg.Personal == nil {
		return nil, ErrNoPersonalKeyring
	}
	if cfg.RootDir == "" {
		return nil, ErrNoRootDir
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = cloudflareapi.DefaultBaseURL
	}
	return &Target{cfg: cfg}, nil
}

// ID returns the target id a project declares in config/deploy.go.
func (t *Target) ID() deploy.TargetID {
	return Worker
}

// accountTokenName is the name of the per-project account token.
func accountTokenName(p deploy.Plan) string {
	return "webtyp-deploy-" + p.Name
}

// bootstrap is the person's bootstrap token, in their own keyring, and the API it opens a session on. The deploy
// Target and the SiteToken maker both start from it.
type bootstrap struct {
	personal *keyring.Keyring
	baseURL  string
}

func (t *Target) boot() bootstrap { return bootstrap{personal: t.cfg.Personal, baseURL: t.cfg.BaseURL} }

// token reads the bootstrap token from the person's keyring. An
// absent entry is "" with no error; any other keyring failure is returned.
func (b bootstrap) token() (string, error) {
	token, err := b.personal.Get(KeyBootstrapToken)
	if err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return "", fmt.Errorf("read bootstrap token: %w", err)
	}
	return token, nil
}

// client builds a Cloudflare client authenticated with token.
func (b bootstrap) client(token string) *cloudflareapi.Client {
	return cloudflareapi.New(token).WithBaseURL(b.baseURL)
}

// session returns a client authenticated with the person's bootstrap token
// and the one account it is limited to.
func (b bootstrap) session() (*cloudflareapi.Client, string, error) {
	token, err := b.token()
	if err != nil {
		return nil, "", err
	}
	if token == "" {
		return nil, "", ErrNoBootstrapToken
	}
	client := b.client(token)
	ids, err := listAccounts(client)
	if err != nil {
		return nil, "", err
	}
	switch len(ids) {
	case 0:
		return nil, "", ErrNoAccountVisible
	case 1:
	default:
		return nil, "", fmt.Errorf("%w: %d", ErrNotOneAccount, len(ids))
	}
	return client, ids[0], nil
}

func listAccounts(client *cloudflareapi.Client) ([]string, error) {
	res, err := client.Get("/accounts")
	if err != nil {
		return nil, fmt.Errorf("list accounts: %w", err)
	}
	var accounts []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res, &accounts); err != nil {
		return nil, fmt.Errorf("parse accounts: %w", err)
	}
	ids := make([]string, 0, len(accounts))
	for _, a := range accounts {
		ids = append(ids, a.ID)
	}
	return ids, nil
}

// accountToken is one entry of GET /accounts/{a}/tokens.
type accountToken struct {
	ID       string           `json:"id"`
	Name     string           `json:"name"`
	Status   string           `json:"status"`
	Policies []map[string]any `json:"policies"`
}

// tokensNamed lists the account tokens called name.
func tokensNamed(client *cloudflareapi.Client, accountID, name string) ([]accountToken, error) {
	res, err := client.Get(fmt.Sprintf("/accounts/%s/tokens", accountID))
	if err != nil {
		return nil, fmt.Errorf("list account tokens: %w", err)
	}
	var all []accountToken
	if err := json.Unmarshal(res, &all); err != nil {
		return nil, fmt.Errorf("parse account tokens: %w", err)
	}
	var named []accountToken
	for _, tk := range all {
		if tk.Name == name {
			named = append(named, tk)
		}
	}
	return named, nil
}

// replaceAccountToken creates a new account token for p, puts its value in ci
// and, only after that succeeded, deletes the previous tokens of that name.
// The value is never stored locally nor logged.
func replaceAccountToken(client *cloudflareapi.Client, accountID string, p deploy.Plan, policies []map[string]any, old []accountToken, ci deploy.Destination) error {
	value, err := createAccountToken(client, accountID, accountTokenName(p), policies)
	if err != nil {
		return err
	}
	if err := ci.Put("CLOUDFLARE_API_TOKEN", value); err != nil {
		return fmt.Errorf("put CLOUDFLARE_API_TOKEN to CI: %w", err)
	}
	return deleteAccountTokens(client, accountID, old)
}

// createAccountToken creates the account token name with policies and returns its value, which Cloudflare shows only
// in this answer.
func createAccountToken(client *cloudflareapi.Client, accountID, name string, policies []map[string]any) (string, error) {
	body, err := json.Marshal(map[string]any{"name": name, "policies": policies})
	if err != nil {
		return "", err
	}
	res, err := client.Post(fmt.Sprintf("/accounts/%s/tokens", accountID), body)
	if err != nil {
		return "", fmt.Errorf("create account token: %w", err)
	}
	var created struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(res, &created); err != nil || created.Value == "" {
		return "", fmt.Errorf("create account token: response carries no token value")
	}
	return created.Value, nil
}

// deleteAccountTokens deletes the tokens old.
func deleteAccountTokens(client *cloudflareapi.Client, accountID string, old []accountToken) error {
	for _, tk := range old {
		if _, err := client.Delete(fmt.Sprintf("/accounts/%s/tokens/%s", accountID, tk.ID)); err != nil {
			return fmt.Errorf("delete previous account token %s: %w", tk.ID, err)
		}
	}
	return nil
}
