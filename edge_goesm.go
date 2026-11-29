//go:build !wasm

package goflare

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	cloudflareassets "webtyp.com/cloudflare/assets"
	"webtyp.com/sitec"
)

// versionPlaceholder in worker.mjs becomes this goflare's identity (the x-goflare header).
const versionPlaceholder = "__GOFLARE_VERSION__"

// Edge output files, both ES Modules: EdgeModule is the main module Cloudflare calls
// (cloudflare/assets/worker.mjs), AppModule the goesm output of the edge it imports.
const (
	EdgeModule = "edge.js"
	AppModule  = cloudflareassets.AppModule
)

// buildWorkerJS compiles the Worker entry package (e.g. web/edge/main.go) to one minified ES
// Module with sitec.BuildESModule (app.js) and writes next to it the module Worker that calls
// it (edge.js). The edge is JavaScript only: there is no WebAssembly.
func (g *Goflare) buildWorkerJS() error {
	data, err := sitec.BuildESModule(filepath.Dir(g.Config.Entry))
	if err != nil {
		return fmt.Errorf("edge build: %w", err)
	}
	if err := os.WriteFile(filepath.Join(g.Config.OutputDir, AppModule), data, 0644); err != nil {
		return err
	}
	worker := strings.ReplaceAll(string(cloudflareassets.WorkerMJS), versionPlaceholder, identityValue())
	return os.WriteFile(filepath.Join(g.Config.OutputDir, EdgeModule), []byte(worker), 0644)
}
