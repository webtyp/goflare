//go:build !wasm

package goflare_test

import (
	"path/filepath"
	"testing"

	"webtyp.com/ghaction"
	"webtyp.com/goflare"
	"webtyp.com/gorelease"
)

func TestWorkflowsAreInSync(t *testing.T) {
	relPath := filepath.Join("..", ".github", "workflows", "release.yml")
	rel := gorelease.BinaryRelease{Commands: []string{goflare.BinaryName}, MovesActionTag: "v1"}.Workflow() // also the action webtyp/goflare@v1
	if changed, err := ghaction.SyncWorkflow(relPath, rel); err != nil {
		t.Fatalf("sync release workflow: %v", err)
	} else if changed {
		t.Fatalf("%s was out of sync and has just been regenerated. Review the diff and commit it.", relPath)
	}
}
