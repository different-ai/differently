package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var infraCacheSlugUnsafe = regexp.MustCompile(`[^a-z0-9]+`)

// infraRenderDir is where differently cloud render writes when no other
// folder is named: $DIFFERENTLY_HOME (~/.differently)/cache/<project>/rendered,
// one folder per target inside it. <project> is the source file's folder
// name and 12 hex characters of the sha256 of that folder's absolute path,
// so two checkouts of one repository never share a cache. It is the same
// folder as internal/manifest's CacheDir (#242) gives the project; when that
// lands, this calls it. Nothing there is a source of truth: deleting it loses
// nothing render cannot write again.
func infraRenderDir(source string) (string, error) {
	dir, err := filepath.Abs(filepath.Dir(source))
	if err != nil {
		return "", err
	}
	home := os.Getenv("DIFFERENTLY_HOME")
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(h, ".differently")
	}
	sum := sha256.Sum256([]byte(dir))
	slug := strings.Trim(infraCacheSlugUnsafe.ReplaceAllString(strings.ToLower(filepath.Base(dir)), "-"), "-")
	if slug == "" {
		slug = "project"
	}
	return filepath.Join(home, "cache", slug+"-"+hex.EncodeToString(sum[:])[:12], "rendered"), nil
}
