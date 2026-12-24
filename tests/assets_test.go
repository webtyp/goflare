package goflare_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"webtyp.com/goflare"
)

func TestReadPublicFiles_PathsUseLeadingSlashAndForwardSlashes(t *testing.T) {
	env := newTestEnv(t)
	// Build a nested path with filepath.Join, which uses the OS separator.
	nested := filepath.Join("css", "site.css")
	env.writePublic(nested, "body{}")

	g := goflare.New(&goflare.Config{PublicDir: env.PublicDir, OutputDir: env.OutputDir})

	files, err := g.ExportReadPublicFiles(env.PublicDir)
	if err != nil {
		t.Fatalf("readPublicFiles failed: %v", err)
	}
	manifest := make(map[string][]byte, len(files))
	for _, f := range files {
		manifest[f.Path] = f.Content
	}

	wantKey := "/css/site.css"
	entry, ok := manifest[wantKey]
	if !ok {
		t.Fatalf("expected manifest key %q, got keys: %v", wantKey, keysOf(manifest))
	}
	if string(entry) != "body{}" {
		t.Errorf("content of %s = %q, want body{}", wantKey, entry)
	}

	// index.html comes from newTestEnv itself.
	if _, ok := manifest["/index.html"]; !ok {
		t.Errorf("expected manifest key /index.html, got keys: %v", keysOf(manifest))
	}
}

func keysOf[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

func TestHeadersRules_OnlyHashedNamesImmutable(t *testing.T) {
	manifest := map[string]any{
		"/": nil, "/sw.js": nil, "/style.3f9a1c2b.css": nil, "/client.9a8b7c6d.wasm": nil,
	}
	rules, err := goflare.ExportHeadersRules(manifest)
	if err != nil {
		t.Fatal(err)
	}
	want := "/client.9a8b7c6d.wasm\n  Cache-Control: public, max-age=31536000, immutable\n/style.3f9a1c2b.css\n  Cache-Control: public, max-age=31536000, immutable\n"
	if rules != want {
		t.Errorf("got %q, want %q", rules, want)
	}
}

func TestHeadersRules_NoneHashed(t *testing.T) {
	manifest := map[string]any{"/": nil, "/sw.js": nil}
	rules, err := goflare.ExportHeadersRules(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if rules != "" {
		t.Errorf("expected empty string, got %q", rules)
	}
}

func TestHeadersRules_TooMany(t *testing.T) {
	manifest := make(map[string]any)
	for i := 0; i < 101; i++ {
		manifest[fmt.Sprintf("/style.3f9a1c2b.css-%d", i)] = nil
	}
	_, err := goflare.ExportHeadersRules(manifest)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

func TestReadPublicFiles_RefusesArtifacts(t *testing.T) {
	env := newTestEnv(t)
	env.writePublic("artifacts/x.bin", "data")
	g := goflare.New(&goflare.Config{PublicDir: env.PublicDir, OutputDir: env.OutputDir})
	_, err := g.ExportReadPublicFiles(env.PublicDir)
	if err == nil || !strings.Contains(err.Error(), "/artifacts/") {
		t.Errorf("expected artifacts error, got %v", err)
	}
}
