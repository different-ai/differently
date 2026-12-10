// Package gateway holds the standalone Cloudflare Worker shipped with the CLI.
package gateway

import (
	_ "embed"
	"regexp"
	"strings"
)

//go:embed worker.mjs
var Worker []byte

//go:embed api-worker.mjs
var APIWorker []byte

var label = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

// ValidDomain accepts canonical DNS names that have room for a route label.
func ValidDomain(domain string) bool {
	parts := strings.Split(domain, ".")
	if len(domain) > 210 || len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}
