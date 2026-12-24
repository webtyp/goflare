package goflare

import (
	"encoding/json"
	"fmt"

	"webtyp.com/cloudflareapi"
	"webtyp.com/deploy"
)

// placeholderWorker is uploaded, as Wrangler does, when a secret is put
// before the first deploy. The first real deploy replaces the script and
// Cloudflare keeps its secret_text bindings.
const placeholderWorker = `export default { fetch() { return new Response("", {status: 503}) } }`

// runtimeDestination puts Worker secrets with the person's bootstrap token,
// never the CI token. err holds a session failure, returned by every call.
type runtimeDestination struct {
	client    *cloudflareapi.Client
	accountID string
	script    string
	err       error
}

func (r *runtimeDestination) secretsPath() string {
	return fmt.Sprintf("/accounts/%s/workers/scripts/%s/secrets", r.accountID, r.script)
}

// secretNames lists the Worker's secret names; exists is false when the
// script does not exist yet.
func (r *runtimeDestination) secretNames() (names []string, exists bool, err error) {
	if r.err != nil {
		return nil, false, r.err
	}
	res, err := r.client.Get(r.secretsPath())
	if err != nil {
		if cloudflareapi.IsNotFound(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("list Worker secrets: %w", err)
	}
	var secrets []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(res, &secrets); err != nil {
		return nil, false, fmt.Errorf("parse Worker secrets: %w", err)
	}
	for _, s := range secrets {
		names = append(names, s.Name)
	}
	return names, true, nil
}

func (r *runtimeDestination) Has(key string) (bool, error) {
	names, _, err := r.secretNames()
	if err != nil {
		return false, err
	}
	for _, n := range names {
		if n == key {
			return true, nil
		}
	}
	return false, nil
}

func (r *runtimeDestination) Put(key, value string) error {
	_, exists, err := r.secretNames()
	if err != nil {
		return err
	}
	if !exists {
		if err := r.uploadPlaceholder(); err != nil {
			return err
		}
	}
	body, err := json.Marshal(map[string]string{
		"name": key,
		"text": value,
		"type": "secret_text",
	})
	if err != nil {
		return err
	}
	if _, err := r.client.Put(r.secretsPath(), body); err != nil {
		return fmt.Errorf("put Worker secret %s: %w", key, err)
	}
	return nil
}

func (r *runtimeDestination) uploadPlaceholder() error {
	err := r.client.UploadWorker(r.accountID, r.script, cloudflareapi.Worker{
		CompatibilityDate: DefaultCompatibilityDate,
		MainModule:        placeholderModule,
		Modules:           []cloudflareapi.Module{{Name: placeholderModule, Content: []byte(placeholderWorker)}},
	})
	if err != nil {
		return fmt.Errorf("upload placeholder Worker: %w", err)
	}
	return nil
}

// placeholderModule is the name of the placeholder Worker's only module.
const placeholderModule = "index.js"

// Runtime is where ToRuntime secrets go: the Worker's secrets.
func (t *Target) Runtime(p deploy.Plan) deploy.Destination {
	client, accountID, err := t.boot().session()
	return &runtimeDestination{client: client, accountID: accountID, script: p.Name, err: err}
}
