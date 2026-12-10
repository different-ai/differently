package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/updates"
)

// The local console's switch for automatic updates: the same updates block
// as the setup file (docs/stacks/updates.md), one key at a time.

// consoleStackUpdates is what the page shows of a stack's updates block.
type consoleStackUpdates struct {
	// Ranged says the version is a range, which updates move within.
	Ranged  bool     `json:"ranged"`
	Auto    bool     `json:"auto"`
	Channel string   `json:"channel"`
	Runner  string   `json:"runner"`
	Days    []string `json:"days"`
	Start   string   `json:"start"`
	Hours   int      `json:"hours"`
	Zone    string   `json:"timeZone"`
	// Window is the window in words.
	Window string `json:"window"`
	// Next is when the window next opens; OpenUntil, when it is open now,
	// is when it closes.
	Next      string `json:"next,omitempty"`
	OpenUntil string `json:"openUntil,omitempty"`
	// Feed is the signed feed the stack would trust, "" when there is none.
	Feed string `json:"feed,omitempty"`
	// Pinned says the setup file names the keys, not the chart.
	Pinned bool `json:"pinned,omitempty"`
	// Breaking is the first version past the chart's that npm's ^ counts
	// as breaking, when the range takes it; "" when the range stops before.
	Breaking string `json:"breaking,omitempty"`
	// Off is why the switch cannot be turned on, in the loader's words:
	// the stack is deployed from its repository (ci).
	Off string `json:"off,omitempty"`
	// Service is the container service the stack runs on, in words, ""
	// on a cluster; ClusterOff is why its updater cannot run in a
	// cluster there, in diff's words.
	Service    string `json:"service,omitempty"`
	ClusterOff string `json:"clusterOff,omitempty"`
	// Waiting are the newer versions the last update or check left for a
	// person, from the stack's update record, as differently status and
	// differently update -o json give them: why, and what to do. Checked
	// says when that check ran, Last what the last update did, and
	// Accepted downtime a person accepted for the updater. All are empty
	// when the record cannot be reached, as before the first deployment.
	Waiting  []updateHold `json:"waiting,omitempty"`
	Checked  string       `json:"checked,omitempty"`
	Last     string       `json:"last,omitempty"`
	Accepted string       `json:"accepted,omitempty"`
}

// stackUpdateReader is an engine that can read a stack's update record
// where the stack runs: nil, nil when it has none or cannot be reached.
type stackUpdateReader interface {
	updateRecord(ctx context.Context, m *manifest.Manifest, e consoleStackEntry, choice *platform.Choice) (*updateStore, error)
}

// updateRecord reads the record differently update and the updater keep,
// where the stack's platform keeps it.
func (c *chartStackEngine) updateRecord(ctx context.Context, m *manifest.Manifest, e consoleStackEntry, choice *platform.Choice) (*updateStore, error) {
	if m == nil || choice == nil || practiceRun != nil {
		return nil, nil
	}
	p, err := stackPlatformFor(*choice)
	if err != nil {
		return nil, err
	}
	at, err := p.Locate(ctx, m, e.Name, m.Stacks[e.Name])
	if err != nil {
		return nil, err
	}
	rec, err := updateRecordAt(m, at)
	if err != nil {
		return nil, err
	}
	return rec.read(ctx)
}

// withRecord adds what the stack's update record says waits for a person.
func (u *consoleStackUpdates) withRecord(st *updateStore, now time.Time) {
	if st == nil {
		return
	}
	// A version whose downtime a person accepted for the updater is said
	// once, as accepted, and not asked again: only while the acceptance
	// is for its chart and every reason it waits for.
	a := st.DowntimeAccepted
	for _, h := range st.Waiting {
		if !a.coversHold(h) {
			u.Waiting = append(u.Waiting, h)
		}
	}
	if st.Checked != nil && len(u.Waiting) > 0 {
		u.Checked = sinceWords(now, *st.Checked)
	}
	if st.Last != nil {
		u.Last = sentence(st.Last.line())
	}
	if a.stands(st.Waiting) {
		u.Accepted = a.words()
	}
}

// ciKeepsUpdatesOff is why a stack deployed from its repository cannot
// also be kept up to date by the updater: what the setup file's loader
// says of the stack with updates.auto on, "" when it would say nothing.
func ciKeepsUpdatesOff(s chart.Stack) string {
	if s.CI == nil {
		return ""
	}
	on := chart.StackUpdates{}
	if s.Updates != nil {
		on = *s.Updates
	}
	on.Auto = true
	with := s
	with.Updates = &on
	had := manifest.StackCIProblems(s)
	for _, p := range manifest.StackCIProblems(with) {
		if !slices.Contains(had, p) {
			return sentence(strings.TrimPrefix(p, "ci: "))
		}
	}
	return ""
}

// consoleUpdatesOf is the page's view of a stack's updates block. at is the
// version the page read the chart at.
func consoleUpdatesOf(e consoleStackEntry, chartFeed, at string) consoleStackUpdates {
	s := e.Stack
	u := s.Updates
	out := consoleStackUpdates{Ranged: chart.IsRange(s.Version), Channel: updates.Stable, Runner: chart.RunnerCluster, Feed: chartFeed}
	if u == nil || !u.Auto {
		out.Off = ciKeepsUpdatesOff(s)
	}
	if on := e.on(); on != platform.Cluster {
		out.Service = on.Title()
		// What diff says of the updater in a cluster for a stack there.
		in := chart.StackUpdates{}
		if u != nil {
			in = *u
		}
		in.Auto, in.Runner = true, ""
		with := s
		with.Updates = &in
		if why := updaterNeedsACluster(with, on); why != "" {
			// With the runner already external the reason is said without
			// its advice, which is to do just that.
			if u.RunnerOf() == chart.RunnerExternal {
				why, _, _ = strings.Cut(why, ". Set updates.runner: external")
			}
			out.ClusterOff = why + "."
		}
	}
	if r, err := chart.ParseRange(s.Version); out.Ranged && err == nil && at != "" {
		out.Breaking = r.Breaking(at)
	}
	var w *chart.UpdateWindow
	if u != nil {
		out.Auto = u.Auto
		if u.Channel != "" {
			out.Channel = u.Channel
		}
		out.Runner = u.RunnerOf()
		w = u.Window
		if u.Feed != "" {
			out.Feed = u.Feed
		}
		out.Pinned = len(u.Keys) > 0
	}
	win, err := updates.ParseWindow(w)
	if err != nil {
		out.Window = err.Error()
		return out
	}
	for _, d := range win.Days {
		out.Days = append(out.Days, updates.Days[d])
	}
	out.Start = fmt.Sprintf("%02d:%02d", win.Hour, win.Minute)
	out.Hours, out.Zone, out.Window = win.Hours, win.Location.String(), win.String()
	now := timeNow()
	out.Next = win.Next(now).Format("Mon 2 Jan 15:04 MST")
	if open, until := win.Open(now); open {
		out.OpenUntil = until.Format("15:04 MST")
		if until.In(win.Location).YearDay() != now.In(win.Location).YearDay() {
			out.OpenUntil = until.Format("Mon 2 Jan 15:04 MST")
		}
	}
	return out
}

// checkUpdatesChange checks one key of the updates block the page writes.
func checkUpdatesChange(c stackChange, set func(any) []stackChange) ([]stackChange, error) {
	str, isStr := oneLine(c.Value)
	path := strings.Join(c.Path[1:], ".")
	if c.Value == nil {
		return set(nil), nil
	}
	switch path {
	case "auto":
		on, ok := c.Value.(bool)
		if !ok {
			return nil, errors.New("updates.auto is true or false")
		}
		if !on {
			return set(nil), nil
		}
		return set(true), nil
	case "channel":
		if !isStr || !consoleChannel(str) {
			return nil, errors.New("the channel is a name such as stable or beta")
		}
		if str == updates.Stable {
			return set(nil), nil
		}
		return set(str), nil
	case "runner":
		if str != chart.RunnerCluster && str != chart.RunnerExternal {
			return nil, errors.New("updates run in the cluster or on a machine of yours (external)")
		}
		if str == chart.RunnerCluster {
			return set(nil), nil
		}
		return set(str), nil
	case "window.days":
		list, ok := c.Value.([]any)
		if !ok || len(list) == 0 {
			return nil, errors.New("choose at least one day")
		}
		var days []string
		for _, v := range list {
			d, ok := v.(string)
			if !ok || !slices.Contains(updates.Days, d) {
				return nil, fmt.Errorf("a day is one of %s", strings.Join(updates.Days, ", "))
			}
			days = append(days, d)
		}
		if len(days) == 7 {
			return set(nil), nil
		}
		return set(days), nil
	case "window.start":
		if _, err := updates.ParseWindow(&chart.UpdateWindow{Start: str}); !isStr || err != nil {
			return nil, errors.New("the window starts at an hour written HH:MM, such as 02:00")
		}
		return set(str), nil
	case "window.hours":
		n, ok := c.Value.(float64)
		if !ok || n != float64(int(n)) || n < 1 || n > 24 {
			return nil, errors.New("the window lasts from 1 to 24 hours")
		}
		return set(int(n)), nil
	case "window.timeZone":
		if _, err := time.LoadLocation(str); !isStr || err != nil || str == "" {
			return nil, fmt.Errorf("%q is not a time zone name such as Europe/Paris", str)
		}
		if str == "UTC" {
			return set(nil), nil
		}
		return set(str), nil
	}
	return nil, fmt.Errorf("updates.%s is edited in the setup file", path)
}

func consoleChannel(s string) bool {
	if s == "" || len(s) > 40 {
		return false
	}
	for i, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || (r == '-' && i > 0)) {
			return false
		}
	}
	return true
}

// consoleRangeVersion is the version the page reads a ranged stack's chart
// at: the newest the range allows, from the setup file's feed or the
// registry's tags. The cluster is not asked, so a stack installed at an
// older version in the range is shown at the newest.
func consoleRangeVersion(ctx context.Context, name string, s chart.Stack) (string, error) {
	r, err := chart.ParseRange(s.Version)
	if err != nil {
		return "", err
	}
	channel := ""
	if s.Updates != nil {
		channel = s.Updates.Channel
	}
	var versions []string
	if f, err := readFeed(ctx, s, nil); err != nil {
		return "", err
	} else if f != nil {
		for _, rel := range f.Releases {
			if c := rel.ChannelOf(); !rel.Yanked && (c == updates.Stable || c == channel) {
				versions = append(versions, rel.Version)
			}
		}
	} else if versions, err = registryVersions(ctx, name, s); err != nil {
		return "", err
	}
	v := r.Newest(versions)
	if v == "" {
		return "", fmt.Errorf("no published version of %s is in the range %s", s.Release, r)
	}
	return v, nil
}

// updateRecord makes up what an updater would have left for a person, for
// a ranged stack with updates.auto: the next version, waiting for an OK to
// stop the application for its migration. Nothing reads a cluster; the
// page says the data is made up.
func (s *sampleStackEngine) updateRecord(_ context.Context, _ *manifest.Manifest, e consoleStackEntry, _ *platform.Choice) (*updateStore, error) {
	if !chart.IsRange(e.Version) || e.Stack.Updates == nil || !e.Stack.Updates.Auto {
		return nil, nil
	}
	s.mu.Lock()
	was, ok := s.applied[e.Name]
	s.mu.Unlock()
	base := strings.TrimLeft(e.Version, "^~>=v ")
	if ok {
		base = was.version
	}
	next := nextPatch(base)
	if next == "" {
		return nil, nil
	}
	checked := time.Now().Add(-2 * time.Hour)
	h := downtimeHold(holdWordsOf(e.Name, e.Stack, time.Now()), candidate{version: next}, []downtimeReason{{Kind: downtimeMigration,
		Why: fmt.Sprintf("the chart says its migration is not rolling (update.migration.rolling: false): %s's code does not work on the schema %s migrates to, so the application is down from the migration until %s is ready", base, next, next)}})
	return &updateStore{Checked: &checked, Next: next, Waiting: []updateHold{h}}, nil
}
