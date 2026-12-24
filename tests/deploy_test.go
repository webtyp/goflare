package goflare_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"webtyp.com/cloudflareapi"
	"webtyp.com/router/routescan"

	"webtyp.com/goflare"
)

// capturedMetadata parses the "metadata" multipart field of the PUT to
// /workers/scripts/{name}, and reports whether the "edge.js" file part was
// attached, along with the Content-Type header each file part was sent
// with (Cloudflare uses that header, not the field name, to tell an ES
// module main_module apart from an opaque blob — see
// TestDeploy_ScriptPart_UsesESModuleContentType below).
type capturedMetadata struct {
	metadata          map[string]any
	hasScriptFile     bool
	scriptContentType string
	appContentType    string
}

func captureDeployPUT(t *testing.T, r *http.Request) capturedMetadata {
	t.Helper()
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		t.Fatalf("failed to parse multipart PUT body: %v", err)
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(r.FormValue("metadata")), &meta); err != nil {
		t.Fatalf("failed to unmarshal metadata field: %v", err)
	}
	scriptFiles, hasScript := r.MultipartForm.File["edge.js"]
	var scriptCT string
	if hasScript && len(scriptFiles) > 0 {
		scriptCT = scriptFiles[0].Header.Get("Content-Type")
	}
	var appCT string
	if appFiles, ok := r.MultipartForm.File[goflare.AppModule]; ok && len(appFiles) > 0 {
		appCT = appFiles[0].Header.Get("Content-Type")
	}
	return capturedMetadata{
		metadata:          meta,
		hasScriptFile:     hasScript,
		scriptContentType: scriptCT,
		appContentType:    appCT,
	}
}

func withCloudflareToken(t *testing.T) {
	t.Helper()
	os.Setenv("CLOUDFLARE_API_TOKEN", "valid-token")
	t.Cleanup(func() { os.Unsetenv("CLOUDFLARE_API_TOKEN") })
}

func TestDeploy_AssetsOnly_NoMainModuleNoScriptPart(t *testing.T) {
	withCloudflareToken(t)
	env := newTestEnv(t) // PublicDir already has index.html; OutputDir has no edge.js

	sessionCalled := false
	var captured capturedMetadata

	server := MockHTTPServer(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/assets-upload-session"):
			sessionCalled = true
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"result":{"jwt":"session-jwt","buckets":[]}}`))
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/workers/scripts/"):
			captured = captureDeployPUT(t, r)
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"result":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer server.Close()

	g := goflare.New(&goflare.Config{
		AccountID: "acc-123", WorkerName: "my-worker",
		PublicDir: env.PublicDir, OutputDir: env.OutputDir,
	})
	g.BaseURL = server.URL

	if err := g.Deploy(); err != nil {
		t.Fatalf("Deploy failed: %v", err)
	}

	if !sessionCalled {
		t.Error("expected assets-upload-session to be called since PublicDir has files")
	}
	if _, ok := captured.metadata["main_module"]; ok {
		t.Errorf("expected metadata to omit main_module, got: %v", captured.metadata)
	}
	if captured.hasScriptFile {
		t.Error("expected the multipart PUT not to attach an edge.js part")
	}
	if _, ok := captured.metadata["assets"]; !ok {
		t.Errorf("expected metadata to include assets, got: %v", captured.metadata)
	}
}

// A routes file that routescan cannot read (a variable path) fails the
// deploy before any script PUT: the metadata's run_worker_first is derived from
// that file, and a silent fallback would reintroduce the unreachable-route bug.
func TestDeploy_RouteScanErrorFailsDeployAndSendsNoScript(t *testing.T) {
	withCloudflareToken(t)
	env := newTestEnv(t) // PublicDir has index.html => hasAssets is true
	env.writeOutput("edge.js", "console.log('edge')")
	env.writeOutput(goflare.AppModule, "export const app = true;")

	routesFile := filepath.Join(env.Root, filepath.FromSlash(routescan.DefaultFile))
	os.MkdirAll(filepath.Dir(routesFile), 0o755)
	os.WriteFile(routesFile, []byte(`package config

import "webtyp.com/router"

func Register(r router.Router) {
	p := "/dynamic"
	r.Get(p, h)
}
`), 0o644)

	scriptPutCalled := false
	server := MockHTTPServer(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/assets-upload-session"):
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"result":{"jwt":"session-jwt","buckets":[]}}`))
		case strings.Contains(r.URL.Path, "/workers/assets/upload"):
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"result":{"jwt":"completion-jwt"}}`))
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/workers/scripts/"):
			scriptPutCalled = true
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"result":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer server.Close()

	g := goflare.New(&goflare.Config{
		AccountID: "acc-123", WorkerName: "my-worker",
		PublicDir: env.PublicDir, OutputDir: env.OutputDir,
		RootDir: env.Root,
	})
	g.BaseURL = server.URL

	if err := g.Deploy(); err == nil {
		t.Fatal("expected Deploy to fail on an unreadable routes file, got nil")
	}
	if scriptPutCalled {
		t.Error("expected no script PUT once the route scan failed")
	}
}

func TestDeploy_ScriptOnly_NoAssetsKeyNoUploadSession(t *testing.T) {
	withCloudflareToken(t)
	env := newTestEnv(t)
	os.Remove(filepath.Join(env.PublicDir, "index.html")) // PublicDir now empty
	env.writeOutput("edge.js", "console.log('edge')")
	env.writeOutput(goflare.AppModule, "export const app = true;")

	sessionCalled := false
	var captured capturedMetadata

	server := MockHTTPServer(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/assets-upload-session"):
			sessionCalled = true
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"result":{"jwt":"session-jwt","buckets":[]}}`))
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/workers/scripts/"):
			captured = captureDeployPUT(t, r)
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"result":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer server.Close()

	g := goflare.New(&goflare.Config{
		AccountID: "acc-123", WorkerName: "my-worker",
		PublicDir: env.PublicDir, OutputDir: env.OutputDir,
	})
	g.BaseURL = server.URL

	if err := g.Deploy(); err != nil {
		t.Fatalf("Deploy failed: %v", err)
	}

	if sessionCalled {
		t.Error("expected assets-upload-session NOT to be called when PublicDir has no files")
	}
	if _, ok := captured.metadata["assets"]; ok {
		t.Errorf("expected metadata to omit assets, got: %v", captured.metadata)
	}
	if got := captured.metadata["main_module"]; got != "edge.js" {
		t.Errorf("expected main_module = edge.js, got: %v", got)
	}
	if !captured.hasScriptFile {
		t.Error("expected the multipart PUT to attach an edge.js part")
	}
}

// TestDeploy_ScriptPart_UsesESModuleContentType is the regression test for
// veltylabs/iam's production deploy failure:
//
//	CF API PUT /accounts/.../workers/scripts/iam → HTTP 400:
//	Uncaught TypeError: Main module must be an ES module. (code: 10021)
//
// Cloudflare's Workers Script Upload API tells an ES module main_module
// apart from an opaque blob purely by the Content-Type of its multipart
// part — see https://developers.cloudflare.com/workers/configuration/multipart-upload-metadata/
// and the "files" encoding of PUT /accounts/{account_id}/workers/scripts/{script_name}
// in Cloudflare's OpenAPI spec, which lists "application/javascript+module"
// (or "text/javascript+module") for ES module files, distinct from the
// legacy "application/javascript" service-worker-syntax body_part.
//
// addFilePart (cloudflare.go) builds every part with
// multipart.Writer.CreateFormFile, which the Go standard library hardcodes
// to Content-Type "application/octet-stream" — Cloudflare cannot tell
// edge.js is an ES module and rejects the whole deploy. assets.go already
// solves the same problem correctly for asset parts (a hand-built
// textproto.MIMEHeader passed to mw.CreatePart); addFilePart never got the
// same treatment.
func TestDeploy_ScriptPart_UsesESModuleContentType(t *testing.T) {
	withCloudflareToken(t)
	env := newTestEnv(t)
	os.Remove(filepath.Join(env.PublicDir, "index.html")) // script-only: isolate the assertion
	env.writeOutput("edge.js", "export default { fetch() {} }")
	env.writeOutput(goflare.AppModule, "export const app = true;")

	var captured capturedMetadata
	server := MockHTTPServer(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/workers/scripts/") {
			captured = captureDeployPUT(t, r)
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"result":{}}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	defer server.Close()

	g := goflare.New(&goflare.Config{
		AccountID: "acc-123", WorkerName: "my-worker",
		PublicDir: env.PublicDir, OutputDir: env.OutputDir,
	})
	g.BaseURL = server.URL

	if err := g.Deploy(); err != nil {
		t.Fatalf("Deploy failed: %v", err)
	}

	if got := captured.scriptContentType; got != "application/javascript+module" {
		t.Errorf("edge.js part Content-Type = %q, want %q — Cloudflare rejects anything else on main_module with: Main module must be an ES module",
			got, "application/javascript+module")
	}
	if got := captured.appContentType; got != "application/javascript+module" {
		t.Errorf("app.js part Content-Type = %q, want %q — the goesm output is an ES module the main module imports",
			got, "application/javascript+module")
	}
}

func TestDeploy_Neither_ReturnsNothingToDeployError(t *testing.T) {
	withCloudflareToken(t)
	env := newTestEnv(t)
	os.Remove(filepath.Join(env.PublicDir, "index.html")) // PublicDir now empty, OutputDir has no edge.js

	server := MockHTTPServer(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	defer server.Close()

	g := goflare.New(&goflare.Config{
		AccountID: "acc-123", WorkerName: "my-worker",
		PublicDir: env.PublicDir, OutputDir: env.OutputDir,
	})
	g.BaseURL = server.URL

	err := g.Deploy()
	if err == nil {
		t.Fatal("expected Deploy to fail when neither assets nor script exist")
	}
	if !strings.Contains(err.Error(), "nothing to deploy") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDeploy_Both_ThreePhasesInOrderWithFullMetadataAndBindings(t *testing.T) {
	withCloudflareToken(t)
	env := newTestEnv(t)
	env.writeOutput("edge.js", "console.log('edge')")
	env.writeOutput(goflare.AppModule, "export const app = true;")

	// index.html comes from newTestEnv; compute its real asset hash so the
	// mocked phase-1 response can put it in a bucket that uploadAssets can
	// actually resolve through byHash.
	indexContent, err := os.ReadFile(filepath.Join(env.PublicDir, "index.html"))
	if err != nil {
		t.Fatalf("failed to read seeded index.html: %v", err)
	}
	indexHash := cloudflareapi.AssetHash(indexContent, "html")

	var callOrder []string
	var captured capturedMetadata
	var phase2Auth string

	server := MockHTTPServer(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/assets-upload-session"):
			callOrder = append(callOrder, "assets-upload-session")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, `{"success":true,"result":{"jwt":"session-jwt","buckets":[["%s"]]}}`, indexHash)
		case strings.Contains(r.URL.Path, "/workers/assets/upload"):
			callOrder = append(callOrder, "workers/assets/upload")
			phase2Auth = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"result":{"jwt":"completion-jwt"}}`))
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/workers/scripts/"):
			callOrder = append(callOrder, "workers/scripts")
			captured = captureDeployPUT(t, r)
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"result":{}}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/d1/database"):
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"result":[{"name":"d1-id-123","uuid":"d1-uuid"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer server.Close()

	g := goflare.New(&goflare.Config{
		AccountID: "acc-123", WorkerName: "my-worker",
		PublicDir: env.PublicDir, OutputDir: env.OutputDir,
		D1Binding: "DB", D1Name: "d1-id-123",
		R2Binding: "FILES", R2Bucket: "r2-bucket-123",
	})
	g.BaseURL = server.URL

	if err := g.Deploy(); err != nil {
		t.Fatalf("Deploy failed: %v", err)
	}

	wantOrder := []string{"assets-upload-session", "workers/assets/upload", "workers/scripts"}
	if len(callOrder) != len(wantOrder) {
		t.Fatalf("expected call order %v, got %v", wantOrder, callOrder)
	}
	for i := range wantOrder {
		if callOrder[i] != wantOrder[i] {
			t.Fatalf("expected call order %v, got %v", wantOrder, callOrder)
		}
	}

	if got := captured.metadata["main_module"]; got != "edge.js" {
		t.Errorf("expected main_module = edge.js, got: %v", got)
	}
	if got := captured.metadata["compatibility_date"]; got != goflare.DefaultCompatibilityDate {
		t.Errorf("expected compatibility_date = %s, got: %v", goflare.DefaultCompatibilityDate, got)
	}

	assets, ok := captured.metadata["assets"].(map[string]any)
	if !ok {
		t.Fatalf("expected metadata.assets to be an object, got: %v", captured.metadata["assets"])
	}
	if assets["jwt"] != "completion-jwt" {
		t.Errorf("expected assets.jwt = completion-jwt, got: %v", assets["jwt"])
	}
	config, ok := assets["config"].(map[string]any)
	if !ok {
		t.Fatalf("expected assets.config to be an object, got: %v", assets["config"])
	}
	// This fixture declares no routes file, so run_worker_first is empty:
	// the derivation reads the project's declared routes, it does not guess.
	runWorkerFirst, ok := config["run_worker_first"].([]any)
	if !ok || len(runWorkerFirst) != 0 {
		t.Errorf("expected run_worker_first = [], got: %v", config["run_worker_first"])
	}

	bindings, ok := captured.metadata["bindings"].([]any)
	if !ok {
		t.Fatalf("expected metadata.bindings to be present, got: %v", captured.metadata["bindings"])
	}
	var hasD1, hasR2 bool
	for _, b := range bindings {
		bm, _ := b.(map[string]any)
		switch bm["type"] {
		case "d1":
			hasD1 = bm["id"] == "d1-uuid"
		case "r2_bucket":
			hasR2 = bm["bucket_name"] == "r2-bucket-123"
		}
	}
	if !hasD1 {
		t.Errorf("expected a d1 binding with id d1-uuid, got: %v", bindings)
	}
	if !hasR2 {
		t.Errorf("expected an r2_bucket binding with bucket_name r2-bucket-123, got: %v", bindings)
	}

	if phase2Auth != "Bearer session-jwt" {
		t.Errorf("expected phase 2 to authenticate with the phase-1 jwt, got %q", phase2Auth)
	}
}

func TestDeploy_SendsHeadersInAssetsConfig(t *testing.T) {
	withCloudflareToken(t)
	env := newTestEnv(t)
	env.writeOutput("edge.js", "console.log('edge')")
	env.writeOutput(goflare.AppModule, "export const app = true;")
	env.writePublic("style.3f9a1c2b.css", "body{}")

	var captured capturedMetadata
	server := MockHTTPServer(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/assets-upload-session") {
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, `{"success":true,"result":{"jwt":"session","buckets":[["%s"]]}}`, cloudflareapi.AssetHash([]byte("body{}"), "css"))
		} else if strings.Contains(r.URL.Path, "/workers/assets/upload") {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"result":{"jwt":"completion-jwt"}}`))
		} else if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/workers/scripts/") {
			captured = captureDeployPUT(t, r)
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"success":true,"result":{}}`))
		} else {
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer server.Close()

	g := goflare.New(&goflare.Config{AccountID: "acc-123", WorkerName: "my-worker", PublicDir: env.PublicDir, OutputDir: env.OutputDir})
	g.BaseURL = server.URL
	if err := g.Deploy(); err != nil {
		t.Fatalf("Deploy failed: %v", err)
	}

	assets, ok := captured.metadata["assets"].(map[string]any)
	if !ok {
		t.Fatalf("expected metadata.assets to be a map, got %T", captured.metadata["assets"])
	}
	config, ok := assets["config"].(map[string]any)
	if !ok {
		t.Fatalf("expected assets.config to be a map, got %T", assets["config"])
	}
	headers, ok := config["_headers"].(string)
	if !ok || !strings.Contains(headers, "/style.3f9a1c2b.css") || !strings.Contains(headers, "immutable") {
		t.Errorf("expected _headers to contain style and immutable, got %v", headers)
	}
}
