package manifest

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/updates"
)

var channelName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// StackUpdateProblems is what is wrong with a stack's version range and
// updates block, known from the file alone (docs/stacks/updates.md).
func StackUpdateProblems(s chart.Stack) []string {
	var bad []string
	oci := strings.HasPrefix(s.Release, "oci://")
	if chart.IsRange(s.Version) {
		if _, err := chart.ParseRange(s.Version); err != nil {
			bad = append(bad, "version: "+err.Error())
		}
		if !oci {
			bad = append(bad, "version: a range needs an oci:// release; a folder's version is the one in its Chart.yaml")
		}
	}
	u := s.Updates
	if u == nil {
		return bad
	}
	if !oci {
		bad = append(bad, "updates: need an oci:// release, where newer versions are published")
	}
	if u.Auto && !chart.IsRange(s.Version) {
		bad = append(bad, fmt.Sprintf("updates.auto: moves the stack within a version range, and version %q is one version; write a range such as ^%s", s.Version, strings.TrimPrefix(s.Version, "v")))
	}
	if u.Channel != "" && !channelName.MatchString(u.Channel) {
		bad = append(bad, fmt.Sprintf("updates.channel: %q is not a channel name such as stable or beta", u.Channel))
	}
	switch u.Runner {
	case "", chart.RunnerCluster, chart.RunnerExternal:
	default:
		bad = append(bad, fmt.Sprintf("updates.runner: cluster or external, not %q", u.Runner))
	}
	if u.Cluster != nil && u.RunnerOf() != chart.RunnerCluster {
		bad = append(bad, "updates.cluster: describes the in-cluster updater, and runner is external")
	}
	if _, err := updates.ParseWindow(u.Window); err != nil {
		bad = append(bad, "updates."+err.Error())
	}
	if u.Watch != "" {
		if d, err := time.ParseDuration(u.Watch); err != nil || d < time.Minute || d > 2*time.Hour {
			bad = append(bad, fmt.Sprintf("updates.watch: a duration from 1m to 2h, such as 10m, not %q", u.Watch))
		}
	}
	for _, p := range chart.FeedProblems(u.Feed, u.Keys) {
		// Keys alone are allowed: they pin who may sign the chart's own
		// feed.
		if u.Feed == "" && strings.HasPrefix(p, "feed:") {
			continue
		}
		bad = append(bad, "updates."+p)
	}
	return bad
}

// WatchOf is how long an update is watched.
func WatchOf(u *chart.StackUpdates) time.Duration {
	if u != nil && u.Watch != "" {
		if d, err := time.ParseDuration(u.Watch); err == nil {
			return d
		}
	}
	return 5 * time.Minute
}
