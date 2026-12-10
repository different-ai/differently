package updates

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/chart"
)

// Schema is the value of a feed's `feed` field.
const Schema = "differently.update-feed.v1"

// Stable is the channel every installation follows unless it says another.
const Stable = "stable"

// Feed is the signed content of an update feed.
type Feed struct {
	Feed     string    `json:"feed"`
	Chart    string    `json:"chart"`
	Sequence int64     `json:"sequence"`
	Expires  time.Time `json:"expires"`
	Releases []Release `json:"releases"`
}

// Release is one chart version the feed offers.
type Release struct {
	Version   string     `json:"version"`
	Channel   string     `json:"channel,omitempty"`
	Digest    string     `json:"digest"`
	Published *time.Time `json:"published,omitempty"`
	// Rollout is the percentage of installations that may take it, 1 to
	// 100; 0 means 100.
	Rollout int    `json:"rollout,omitempty"`
	Notes   string `json:"notes,omitempty"`
	Yanked  bool   `json:"yanked,omitempty"`
}

// ChannelOf is the release's channel, stable when it names none.
func (r Release) ChannelOf() string {
	if r.Channel == "" {
		return Stable
	}
	return r.Channel
}

// RolloutOf is the release's rollout percentage.
func (r Release) RolloutOf() int {
	if r.Rollout == 0 {
		return 100
	}
	return r.Rollout
}

var digestForm = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Validate checks what a feed says about itself, without a signature.
func (f *Feed) Validate() error {
	if f.Feed != Schema {
		return fmt.Errorf("feed: %q is not %s", f.Feed, Schema)
	}
	if !strings.HasPrefix(f.Chart, "oci://") {
		return fmt.Errorf("chart: give the oci:// address the releases are pulled from, not %q", f.Chart)
	}
	if f.Sequence < 1 {
		return errors.New("sequence: starts at 1 and goes up each time the feed is signed")
	}
	seen := map[string]bool{}
	for i, r := range f.Releases {
		where := fmt.Sprintf("releases[%d]", i)
		if !chart.ValidVersion(r.Version) {
			return fmt.Errorf("%s.version: %q is not a chart version", where, r.Version)
		}
		v := strings.TrimPrefix(r.Version, "v")
		if seen[v] {
			return fmt.Errorf("%s: %s is listed twice", where, r.Version)
		}
		seen[v] = true
		if !digestForm.MatchString(r.Digest) {
			return fmt.Errorf("%s.digest: write the chart archive's sha256 as sha256:HEX", where)
		}
		if r.Rollout < 0 || r.Rollout > 100 {
			return fmt.Errorf("%s.rollout: a percentage from 1 to 100", where)
		}
	}
	return nil
}

// Trust is what a stack holds before it reads a feed: the keys it trusts,
// the chart it installs, and the newest feed it has accepted.
type Trust struct {
	Keys []ed25519.PublicKey
	// Chart is the stack's release, an oci:// address.
	Chart string
	// Sequence is the sequence of the last feed this stack accepted.
	Sequence int64
	Now      time.Time
}

// Verify opens a signed feed and checks every rule a stack's updater
// relies on: a trusted signature, a feed for this chart, not expired and
// not older than the last one accepted.
func Verify(envelope []byte, t Trust) (*Feed, error) {
	payload, _, err := Open(envelope, t.Keys)
	if err != nil {
		return nil, err
	}
	var f Feed
	if err := json.Unmarshal(payload, &f); err != nil {
		return nil, fmt.Errorf("the signed feed is not JSON: %w", err)
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	if trimSlash(f.Chart) != trimSlash(t.Chart) {
		return nil, fmt.Errorf("%w: it is for %s, and this stack installs %s", ErrOtherChart, f.Chart, t.Chart)
	}
	now := t.Now
	if now.IsZero() {
		now = time.Now()
	}
	if f.Expires.IsZero() || !now.Before(f.Expires) {
		return nil, fmt.Errorf("%w at %s: its author signs it again to keep it current", ErrExpired, f.Expires.UTC().Format(time.RFC3339))
	}
	if f.Sequence < t.Sequence {
		return nil, fmt.Errorf("%w: it is number %d and this stack already accepted number %d: an older feed is never taken, so a stack cannot be held back on an old version", ErrOlder, f.Sequence, t.Sequence)
	}
	return &f, nil
}

func trimSlash(s string) string { return strings.TrimRight(s, "/") }

// Want is what one stack asks of a feed.
type Want struct {
	Range     *chart.Range
	Channel   string
	Installed string
	// Held are versions an earlier update failed on.
	Held map[string]bool
	// Seed places this installation on each release's rollout scale.
	Seed string
}

// Bucket is where an installation stands on a release's rollout scale,
// 0 to 99. It is fixed for an installation and a version, so raising the
// rollout adds installations and never removes one.
func Bucket(seed, version string) int {
	sum := sha256.Sum256([]byte(seed + "\x00" + strings.TrimPrefix(version, "v")))
	return int(binary.BigEndian.Uint16(sum[:2]) % 100)
}

// Why a newer release is not a candidate.
const (
	SkipYanked  = "yanked"
	SkipRange   = "range"
	SkipHeld    = "held"
	SkipRollout = "rollout"
)

// Skip is a newer release a stack may not move to, and why.
type Skip struct {
	Version string
	// Reason is one of the Skip constants.
	Reason string
	// Text is the reason as a line: "2.0.0: outside the range ^1.4.0".
	Text string
}

// Candidates are the releases the stack may move to, newest first, and
// each newer release it may not, with the reason.
func (f *Feed) Candidates(w Want) (take []Release, skipped []Skip) {
	channel := w.Channel
	if channel == "" {
		channel = Stable
	}
	byVersion := map[string]Release{}
	var versions []string
	for _, r := range f.Releases {
		v := strings.TrimPrefix(r.Version, "v")
		byVersion[v] = r
		versions = append(versions, v)
	}
	chart.SortVersions(versions)
	for _, v := range versions {
		r := byVersion[v]
		if w.Installed != "" && !chart.VersionBefore(w.Installed, v) {
			break
		}
		switch c := r.ChannelOf(); {
		case c != Stable && c != channel:
			continue
		case r.Yanked:
			skipped = append(skipped, Skip{v, SkipYanked, v + ": yanked by its author"})
		case w.Range != nil && !w.Range.Contains(v):
			skipped = append(skipped, Skip{v, SkipRange, fmt.Sprintf("%s: outside the range %s", v, w.Range)})
		case w.Held[v]:
			skipped = append(skipped, Skip{v, SkipHeld, v + ": held, an earlier update to it failed"})
		case Bucket(w.Seed, v) >= r.RolloutOf():
			skipped = append(skipped, Skip{v, SkipRollout, fmt.Sprintf("%s: rolling out to %d%% of installations, and not yet to this one", v, r.RolloutOf())})
		default:
			take = append(take, r)
		}
	}
	return take, skipped
}

// Find is the release of a version, nil when the feed does not list it.
func (f *Feed) Find(version string) *Release {
	for i, r := range f.Releases {
		if strings.TrimPrefix(r.Version, "v") == strings.TrimPrefix(version, "v") {
			return &f.Releases[i]
		}
	}
	return nil
}

// Digest is the feed's way to write an archive's sha256.
func Digest(b []byte) string {
	sum := sha256.Sum256(b)
	return fmt.Sprintf("sha256:%x", sum)
}
