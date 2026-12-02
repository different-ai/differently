package config

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/different-ai/differently/pkg/api"
)

var demoName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)

func ValidateDemos(gallery api.DemoConfig) error {
	if gallery.Version != 1 || len(gallery.Demos) > 24 {
		return fmt.Errorf("use demo gallery version 1 with up to 24 entries")
	}
	seen := make(map[string]bool, len(gallery.Demos))
	for _, demo := range gallery.Demos {
		if !demoName.MatchString(demo.ID) || seen[demo.ID] {
			return fmt.Errorf("use unique lowercase demo IDs")
		}
		seen[demo.ID] = true
		if err := validateDemo(demo); err != nil {
			return fmt.Errorf("demo %s: %w", demo.ID, err)
		}
	}
	for demoID, pools := range gallery.Verification {
		if !seen[demoID] || len(pools) > 32 {
			return fmt.Errorf("record verification for a known demo on up to 32 pools")
		}
		for pool, record := range pools {
			if pool == "" || record.Image == "" || len(record.Image) > 512 || len(record.Requirements) > 24 ||
				len(record.Evidence) > 500 {
				return fmt.Errorf("invalid verification for demo %s on %s", demoID, pool)
			}
		}
	}
	return nil
}

func validateDemo(demo api.Demo) error {
	if strings.TrimSpace(demo.Title) == "" || len(demo.Title) > 100 || len(demo.Description) > 500 ||
		len(demo.ActionLabel) > 100 || len(demo.UnavailableReason) > 500 {
		return fmt.Errorf("use a title and display text within the gallery limits")
	}
	if demo.Kind == "integration" {
		if demo.Handoff == nil || demo.Template != "" || demo.Profile != "" || demo.Resources != nil || demo.TTLSeconds != 0 ||
			len(demo.Capabilities) != 0 || len(demo.Command) != 0 || demo.Port != nil || demo.Output != nil {
			return fmt.Errorf("an integration needs a handoff without sandbox settings")
		}
		handoff := demo.Handoff
		if len(handoff.Instructions) > 1500 || len(handoff.Required) > 12 || len(handoff.Sample) > 150 {
			return fmt.Errorf("handoff text exceeds the gallery limits")
		}
		if demo.Enabled || handoff.URL != "" {
			target, err := url.Parse(handoff.URL)
			if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.User != nil ||
				target.RawQuery != "" || target.ForceQuery || target.Fragment != "" {
				return fmt.Errorf("use a credential-free HTTPS handoff URL")
			}
		}
		return nil
	}
	if demo.Kind != "sandbox" || demo.Handoff != nil || !demoName.MatchString(demo.Template) || demo.TTLSeconds < 60 ||
		demo.TTLSeconds > 1800 || (demo.Profile == "") == (demo.Resources == nil) ||
		len(demo.Capabilities) > 24 || len(demo.Requirements) > 24 || len(demo.Command) > 32 {
		return fmt.Errorf("a sandbox demo needs a template, one resource preset, and a TTL of 60–1800 seconds")
	}
	if r := demo.Resources; r != nil && (r.CPU <= 0 || r.MemoryMiB <= 0 || r.DiskGiB <= 0) {
		return fmt.Errorf("all requested resources must be positive")
	}
	for _, arg := range demo.Command {
		if arg == "" || len(arg) > 512 || strings.ContainsRune(arg, 0) {
			return fmt.Errorf("use a nonempty argv element up to 512 bytes")
		}
	}
	if (demo.Port == nil) == (demo.Output == nil) {
		return fmt.Errorf("choose one browser port or one downloadable artifact")
	}
	if demo.Port != nil && (demo.Port.Number < 1 || demo.Port.Number > 65535 ||
		(demo.Port.Path != "" && !validDemoPath(demo.Port.Path))) {
		return fmt.Errorf("use a valid browser port and absolute viewer path")
	}
	if demo.Output != nil && (!validDemoPath(demo.Output.Path) || demo.Output.Path == "/" || len(demo.Output.MediaType) > 100) {
		return fmt.Errorf("use a normalized absolute guest artifact path")
	}
	return nil
}

func validDemoPath(raw string) bool {
	return len(raw) <= 512 && strings.HasPrefix(raw, "/") && raw == path.Clean(raw) &&
		!strings.ContainsAny(raw, "?#%\r\n\\")
}
