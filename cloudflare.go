package goflare

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"webtyp.com/backoff"
	"webtyp.com/cloudflareapi"
	webtime "webtyp.com/time"
)

const ErrMsgRateLimitPermission = "rate limit: the Cloudflare API token cannot edit the zone's rate limiting rules — grant it \"Zone → Zone WAF → Edit\" (the deploy refuses to ship an unthrottled API)"

// D1ID resolves Config.D1Name to its database ID with the CI token
// (CLOUDFLARE_API_TOKEN). It backs `goflare d1-id`.
func (g *Goflare) D1ID() (string, error) {
	token, err := g.token()
	if err != nil {
		return "", err
	}
	return g.getD1ID(cloudflareapi.New(token).WithBaseURL(g.BaseURL))
}

func (g *Goflare) getD1ID(client *cloudflareapi.Client) (string, error) {
	if g.Config.D1Name == "" {
		return "", fmt.Errorf("%w (set %s)", ErrNoD1Name, EnvKeyD1Name)
	}
	if g.Config.AccountID == "" {
		return "", fmt.Errorf("AccountID is required (set %s env var)", EnvKeyAccountID)
	}
	id, found, err := client.D1DatabaseID(g.Config.AccountID, g.Config.D1Name)
	if err != nil {
		return "", err
	}
	if found {
		return id, nil
	}
	return "", fmt.Errorf("%w: database '%s' not found", ErrD1NotFound, g.Config.D1Name)
}

func (g *Goflare) getWorkerSubdomain(client *cloudflareapi.Client) string {
	subdomain, err := client.WorkersDevSubdomain(g.Config.AccountID)
	if err != nil {
		return "<your-subdomain>"
	}
	return subdomain
}

func hasFilesInDir(dir string) bool {
	if dir == "" {
		return false
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	hasFiles := false
	filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			hasFiles = true
		}
		return nil
	})
	return hasFiles
}

// Deploy uploads the site to Cloudflare as a Worker with static assets.
func (g *Goflare) Deploy() error {
	token, err := g.token()
	if err != nil {
		return err
	}

	client := cloudflareapi.New(token).WithBaseURL(g.BaseURL)

	hasAssets := hasFilesInDir(g.Config.PublicDir)
	edgeJsPath := filepath.Join(g.Config.OutputDir, EdgeModule)
	appJsPath := filepath.Join(g.Config.OutputDir, AppModule)

	hasScript := false
	if _, err := os.Stat(edgeJsPath); err == nil {
		hasScript = true
		if _, err := os.Stat(appJsPath); os.IsNotExist(err) {
			return fmt.Errorf("missing artifact: %s", AppModule)
		}
	}

	if !hasAssets && !hasScript {
		return fmt.Errorf("nothing to deploy: neither %s nor %s/%s exist", g.Config.PublicDir, g.Config.OutputDir, EdgeModule)
	}

	worker := cloudflareapi.Worker{CompatibilityDate: g.compatibilityDate()}

	if hasAssets {
		files, err := g.readPublicFiles(g.Config.PublicDir)
		if err != nil {
			return err
		}
		completionToken, err := client.UploadAssets(g.Config.AccountID, g.Config.WorkerName, files)
		if err != nil {
			return err
		}
		workerFirst, err := g.workerFirstRoutes()
		if err != nil {
			return err
		}
		rules, err := headersRules(filePaths(files))
		if err != nil {
			return err
		}
		worker.Assets = &cloudflareapi.Assets{
			CompletionToken:  completionToken,
			HTMLHandling:     HTMLHandlingDefault,
			NotFoundHandling: g.notFoundHandling(),
			RunWorkerFirst:   workerFirst,
			Headers:          rules,
		}
	}

	if hasScript {
		worker.MainModule = EdgeModule
		for _, name := range []string{EdgeModule, AppModule} {
			content, err := os.ReadFile(filepath.Join(g.Config.OutputDir, name))
			if err != nil {
				return fmt.Errorf("open %s: %w", name, err)
			}
			worker.Modules = append(worker.Modules, cloudflareapi.Module{Name: name, Content: content})
		}
	}

	if g.Config.D1Name != "" {
		if g.Config.D1Binding == "" {
			return fmt.Errorf("%w: D1_NAME is set but D1_BINDING is empty", ErrBindingWithoutName)
		}
		dbID, err := g.getD1ID(client)
		if err != nil {
			return err
		}
		worker.Bindings = append(worker.Bindings, cloudflareapi.D1Binding(g.Config.D1Binding, dbID))
	}

	if g.Config.R2Bucket != "" {
		if g.Config.R2Binding == "" {
			return fmt.Errorf("%w: R2_BUCKET is set but R2_BINDING is empty", ErrBindingWithoutName)
		}
		worker.Bindings = append(worker.Bindings, cloudflareapi.R2Binding(g.Config.R2Binding, g.Config.R2Bucket))
	}

	for _, v := range g.Config.Vars {
		worker.Bindings = append(worker.Bindings, cloudflareapi.TextBinding(v.Key, v.Value))
	}

	if err := client.UploadWorker(g.Config.AccountID, g.Config.WorkerName, worker); err != nil {
		return err
	}

	if g.Config.Domain != "" {
		zoneID, err := client.AttachDomain(g.Config.AccountID, g.Config.WorkerName, g.Config.Domain)
		if errors.Is(err, cloudflareapi.ErrHTTPSNotEnforced) {
			return err
		}
		if err != nil {
			g.Logger("Warning: failed to configure domain:", err)
		} else {
			if err := g.ensureRateLimitRule(client, zoneID); err != nil {
				return err
			}
		}
	} else {
		g.Logger("rate limit: skipped (no DOMAIN; workers.dev has no zone rules)")
	}

	if hasScript {
		if err := g.verifyProbe(client); err != nil {
			return err
		}
	}

	return nil
}

// rateLimitPeriod is both the counting window and the block duration, in
// seconds: the only values the Cloudflare Free plan accepts.
const rateLimitPeriod = 10

// rateLimitRule is the one rule goflare owns in the zone's http_ratelimit
// phase, identified by Ref. Every other rule in the phase is kept verbatim.
type rateLimitRule struct {
	Ref         string        `json:"ref"`
	Description string        `json:"description"`
	Expression  string        `json:"expression"`
	Action      string        `json:"action"`
	RateLimit   rateLimitSpec `json:"ratelimit"`
}

type rateLimitSpec struct {
	Characteristics   []string `json:"characteristics"`
	Period            int      `json:"period"`
	RequestsPerPeriod int      `json:"requests_per_period"`
	MitigationTimeout int      `json:"mitigation_timeout"`
}

func (g *Goflare) ensureRateLimitRule(client *cloudflareapi.Client, zoneID string) error {
	path := fmt.Sprintf("/zones/%s/rulesets/phases/http_ratelimit/entrypoint", zoneID)

	rulesData, err := client.Get(path)
	var rulesList []json.RawMessage
	myRef := "goflare-" + g.Config.WorkerName

	if err != nil {
		if cloudflareapi.IsNotFound(err) {
			// 404: no ruleset exists yet
			rulesList = []json.RawMessage{}
		} else {
			return fmt.Errorf("rate limit: %w", err)
		}
	} else {
		var ruleset struct {
			Rules []json.RawMessage `json:"rules"`
		}
		if err := json.Unmarshal(rulesData, &ruleset); err != nil {
			return fmt.Errorf("rate limit: parse existing rules: %w", err)
		}

		for _, raw := range ruleset.Rules {
			var rule struct {
				Ref string `json:"ref"`
			}
			json.Unmarshal(raw, &rule)
			if rule.Ref != myRef {
				rulesList = append(rulesList, raw)
			}
		}
	}

	myRule := rateLimitRule{
		Ref:         myRef,
		Description: "goflare: per-IP rate limit for " + g.Config.Domain,
		Expression:  "(http.host eq \"" + g.Config.Domain + "\")",
		Action:      "block",
		RateLimit: rateLimitSpec{
			Characteristics:   []string{"cf.colo.id", "ip.src"},
			Period:            rateLimitPeriod,
			RequestsPerPeriod: g.Config.RateLimitPer10s,
			MitigationTimeout: rateLimitPeriod,
		},
	}

	myRuleJSON, err := json.Marshal(myRule)
	if err != nil {
		return fmt.Errorf("rate limit: %w", err)
	}
	rulesList = append(rulesList, json.RawMessage(myRuleJSON))

	putBody, _ := json.Marshal(map[string]any{
		"rules": rulesList,
	})

	if _, err := client.Put(path, putBody); err != nil {
		if cloudflareapi.HasStatus(err, http.StatusForbidden) {
			return errors.New(ErrMsgRateLimitPermission)
		}
		return fmt.Errorf("rate limit: %w", err)
	}

	return nil
}

func (g *Goflare) verifyProbe(client *cloudflareapi.Client) error {
	baseURL := g.SiteURL
	if baseURL == "" && g.Config.Domain != "" {
		baseURL = "https://" + g.Config.Domain
	}
	if baseURL == "" {
		subdomain := g.getWorkerSubdomain(client)
		if subdomain != "" && subdomain != "<your-subdomain>" {
			baseURL = fmt.Sprintf("https://%s.%s.workers.dev", g.Config.WorkerName, subdomain)
		}
	}

	if baseURL == "" {
		g.Logger("Skipping probe verification: public URL could not be determined")
		return nil
	}

	probeURL := strings.TrimSuffix(baseURL, "/") + "/api/__goflare_probe"

	hc := client.HTTPClient()
	if hc == nil {
		hc = http.DefaultClient
	}

	err := g.retry(5, g.RetryBackoff, func() error {
		req, err := http.NewRequest(http.MethodGet, probeURL, nil)
		if err != nil {
			return err
		}
		resp, err := hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()

		if resp.Header.Get(HeaderIdentity) != "" {
			return nil
		}
		return fmt.Errorf("missing %s header", HeaderIdentity)
	})

	if err != nil {
		return fmt.Errorf(
			"deploy verification failed: %s responded without the %s header — "+
				"the files were uploaded but the Worker is not serving requests",
			probeURL, HeaderIdentity)
	}

	return nil
}

// retry runs fn up to n times. Between two failed attempts it waits what webtyp.com/backoff gives: base after the first
// failure, doubling after each further one. The longest delay is base<<n, above every delay this loop asks for, so
// the cap never applies and the waits are the same as the old base<<i.
func (g *Goflare) retry(n int, base time.Duration, fn func() error) error {
	if n <= 0 {
		return nil
	}
	policy, err := backoff.New(webtime.Duration(base), webtime.Duration(base)<<uint(n))
	if err != nil {
		return err
	}
	for attempt := 1; attempt <= n; attempt++ {
		err = fn()
		if err == nil {
			return nil
		}
		if attempt < n {
			delay, delayErr := policy.DelayAfter(int64(attempt))
			if delayErr != nil {
				return delayErr
			}
			time.Sleep(time.Duration(delay))
		}
	}
	return err
}
