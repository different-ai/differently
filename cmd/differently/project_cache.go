package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// differentlyHome is the folder Differently keeps per-user state in:
// $DIFFERENTLY_HOME, or ~/.differently.
func differentlyHome() (string, error) {
	if home := os.Getenv("DIFFERENTLY_HOME"); home != "" {
		return filepath.Abs(home)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("cannot find your home folder; set DIFFERENTLY_HOME")
	}
	return filepath.Join(home, ".differently"), nil
}

var projectSlugUnsafe = regexp.MustCompile(`[^a-z0-9]+`)

// projectID names a project by the differently.yaml it is described in: the
// folder's name, for people, and a hash of the file's absolute path, so two
// checkouts of the same repository never share a cache.
func projectID(projectFile string) (string, error) {
	abs, err := filepath.Abs(projectFile)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	slug := strings.Trim(projectSlugUnsafe.ReplaceAllString(strings.ToLower(filepath.Base(filepath.Dir(abs))), "-"), "-")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-")
	}
	if slug == "" {
		slug = "project"
	}
	sum := sha256.Sum256([]byte(abs))
	return slug + "-" + hex.EncodeToString(sum[:])[:12], nil
}

// projectCacheDir is where generated files for a project go when no other
// folder is named: <home>/cache/<project id>. Nothing there is a source of
// truth; deleting it loses nothing that render cannot write again.
func projectCacheDir(projectFile string) (string, error) {
	home, err := differentlyHome()
	if err != nil {
		return "", err
	}
	id, err := projectID(projectFile)
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "cache", id), nil
}
