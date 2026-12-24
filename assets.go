package goflare

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"webtyp.com/cloudflareapi"
	"webtyp.com/pwa"
)

// headersRules returns the _headers text Cloudflare applies to static assets: one rule per
// content-hashed file (pwa.IsHashedName), with pwa.CacheImmutable. Fixed names keep
// Cloudflare's default (revalidate with ETag), which is what pwa.CacheRevalidate asks for.
// Paths are sorted so the text is deterministic.
func headersRules(sitePaths []string) (string, error) {
	var paths []string
	for _, p := range sitePaths {
		if pwa.IsHashedName(p) {
			paths = append(paths, p)
		}
	}
	if len(paths) > 100 {
		return "", fmt.Errorf("goflare: %d content-hashed files exceed the 100 rules of _headers", len(paths))
	}
	if len(paths) == 0 {
		return "", nil
	}
	sort.Strings(paths)

	var sb strings.Builder
	for _, p := range paths {
		sb.WriteString(p)
		sb.WriteString("\n  Cache-Control: ")
		sb.WriteString(pwa.CacheImmutable)
		sb.WriteString("\n")
	}
	return sb.String(), nil
}

// ExportHeadersRules exports headersRules for testing.
func ExportHeadersRules(manifest map[string]any) (string, error) {
	paths := make([]string, 0, len(manifest))
	for k := range manifest {
		paths = append(paths, k)
	}
	return headersRules(paths)
}

// filePaths lists each file's site path, with its leading slash.
func filePaths(files []cloudflareapi.File) []string {
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.Path
	}
	return paths
}

// readPublicFiles reads every file under dir as a file of the site, keyed by its path from dir with a leading slash.
func (g *Goflare) readPublicFiles(dir string) ([]cloudflareapi.File, error) {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return nil, fmt.Errorf("assets directory missing: %s", dir)
	}

	var files []cloudflareapi.File
	artifactsCount := 0

	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		key := "/" + filepath.ToSlash(rel)
		if strings.HasPrefix(key, pwa.ArtifactsDir) {
			artifactsCount++
		}
		files = append(files, cloudflareapi.File{Path: key, Content: content})
		return nil
	})
	if err != nil {
		return nil, err
	}

	if artifactsCount > 0 {
		return nil, fmt.Errorf("goflare: %d files under %s cannot be Workers static assets (25 MiB per file); serving artifacts from R2 is not implemented yet", artifactsCount, pwa.ArtifactsDir)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no assets found in %s", dir)
	}
	return files, nil
}

// ExportReadPublicFiles exports readPublicFiles for testing.
func (g *Goflare) ExportReadPublicFiles(dir string) ([]cloudflareapi.File, error) {
	return g.readPublicFiles(dir)
}
