package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/updates"
)

// differently feed is for a chart's author: it makes the signing key,
// keeps the feed's list of releases and signs it (docs/stacks/updates.md).

func feedCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "feed", Short: "Write and sign a chart's update feed, for its author"}

	var keyOut string
	keygen := &cobra.Command{
		Use:   "keygen",
		Short: "Make a key to sign the feed, and print the line for stack.yaml",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if keyOut == "" {
				return errors.New("--out: say where to write the private key")
			}
			pub, private, err := updates.GenerateKey()
			if err != nil {
				return err
			}
			f, err := os.OpenFile(keyOut, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return fmt.Errorf("--out: %w (an existing key is never replaced)", err)
			}
			if _, err := f.Write(private); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Wrote the private key to %s, readable by you only. Keep it where your release job can use it and nobody can read it.\n\n", keyOut)
			fmt.Fprintf(out, "Add the public key to the update block of stack.yaml:\n\nupdate:\n  feed: https://…/feed.json\n  keys:\n    - %s\n", updates.FormatKey(pub))
			return nil
		},
	}
	keygen.Flags().StringVar(&keyOut, "out", "", "where to write the private key (PKCS#8 PEM)")

	var chartRef, channel, notes string
	var rollout int
	add := &cobra.Command{
		Use:   "add FEED CHART.tgz",
		Short: "Add a packaged chart to the feed, or change its entry",
		Long: `Add a packaged chart (what helm package made and helm push pushed) to the
feed's list of releases, with its version from Chart.yaml and the sha256 of the
archive. A version already listed is replaced. The feed's sequence goes up by
one. FEED is the unsigned list, created when it does not exist; sign it with
differently feed sign.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := readFeedFile(args[0], true)
			if err != nil {
				return err
			}
			if chartRef != "" {
				f.Chart = chartRef
			}
			if f.Chart == "" {
				return errors.New("--chart: give the oci:// address the releases are pulled from, such as oci://ghcr.io/acme/charts/notes")
			}
			archive, err := os.ReadFile(args[1])
			if err != nil {
				return err
			}
			v, err := archiveVersion(archive)
			if err != nil {
				return fmt.Errorf("%s: %w", args[1], err)
			}
			rel := updates.Release{Version: v, Channel: channel, Digest: updates.Digest(archive), Rollout: rollout, Notes: notes}
			if rel.Channel == updates.Stable {
				rel.Channel = ""
			}
			now := time.Now().UTC().Truncate(time.Second)
			rel.Published = &now
			if old := f.Find(v); old != nil {
				if old.Published != nil {
					rel.Published = old.Published
				}
				*old = rel
			} else {
				f.Releases = append([]updates.Release{rel}, f.Releases...)
			}
			f.Sequence++
			if err := writeFeedFile(args[0], f); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s %s on %s, %s, rollout %d%%. The feed is now number %d: sign it with differently feed sign.\n",
				v, rel.Digest, rel.ChannelOf(), args[0], rel.RolloutOf(), f.Sequence)
			return nil
		},
	}
	add.Flags().StringVar(&chartRef, "chart", "", "the oci:// address the releases are pulled from (kept in the feed)")
	add.Flags().StringVar(&channel, "channel", updates.Stable, "the release's channel")
	add.Flags().IntVar(&rollout, "rollout", 100, "the percentage of installations that may take it")
	add.Flags().StringVar(&notes, "notes", "", "where people read what changed")

	yank := &cobra.Command{
		Use:   "yank FEED VERSION",
		Short: "Mark a release so that no installation takes it",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := readFeedFile(args[0], false)
			if err != nil {
				return err
			}
			r := f.Find(args[1])
			if r == nil {
				return fmt.Errorf("%s does not list %s", args[0], args[1])
			}
			r.Yanked = true
			f.Sequence++
			if err := writeFeedFile(args[0], f); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is yanked. The feed is now number %d: sign it with differently feed sign.\n", args[1], f.Sequence)
			return nil
		},
	}

	var keyRefs []string
	var expires, out string
	sign := &cobra.Command{
		Use:   "sign FEED",
		Short: "Sign the feed, for publishing at its address",
		Long: `Sign the feed with the private key differently feed keygen made. The key is a
credential reference: env:NAME or file:/path. --expires says how long
installations trust this copy; sign again before then, even with no new release.

Give --key twice while rotating keys: installations that trust either key
accept the feed (docs/stacks/updates.md, rotating a key).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := readFeedFile(args[0], false)
			if err != nil {
				return err
			}
			if len(keyRefs) == 0 {
				return errors.New("--key: give the private key as a credential reference, env:NAME or file:/path")
			}
			var privs []ed25519.PrivateKey
			var ids []string
			for _, key := range keyRefs {
				if !chart.IsReference(key) || strings.HasPrefix(key, "secret:") {
					return errors.New("--key: give the private key as a credential reference, env:NAME or file:/path")
				}
				pemKey, err := config.ParseCredentialRef(key).Resolve()
				if err != nil {
					return fmt.Errorf("--key: %w", err)
				}
				priv, err := updates.ParsePrivateKey([]byte(pemKey))
				if err != nil {
					return err
				}
				privs = append(privs, priv)
				ids = append(ids, updates.KeyID(priv.Public().(ed25519.PublicKey)))
			}
			life, err := parseLife(expires)
			if err != nil {
				return err
			}
			f.Expires = time.Now().UTC().Add(life).Truncate(time.Second)
			if err := f.Validate(); err != nil {
				return err
			}
			payload, err := json.MarshalIndent(f, "", "  ")
			if err != nil {
				return err
			}
			env, err := updates.Sign(payload, privs...)
			if err != nil {
				return err
			}
			if out == "" {
				out = strings.TrimSuffix(args[0], ".json") + ".signed.json"
			}
			if err := os.WriteFile(out, append(env, '\n'), 0o644); err != nil {
				return err
			}
			by := "key " + ids[0]
			if len(ids) > 1 {
				by = "keys " + strings.Join(ids, " and ")
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Signed feed number %d, %d releases, valid until %s, by %s. Publish %s at the feed's address.\n",
				f.Sequence, len(f.Releases), f.Expires.Format(time.RFC3339), by, out)
			return nil
		},
	}
	sign.Flags().StringArrayVar(&keyRefs, "key", nil, "the private key, env:NAME or file:/path (twice while rotating keys)")
	sign.Flags().StringVar(&expires, "expires", "30d", "how long installations trust this copy, such as 30d or 72h")
	sign.Flags().StringVar(&out, "out", "", "where to write the signed feed (default: FEED with .signed.json)")

	var trusted []string
	verify := &cobra.Command{
		Use:   "verify FEED",
		Short: "Check a signed feed, a file or an https:// address, as an installation would",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(trusted) == 0 {
				return errors.New("--key: give the public key it should be signed with, ed25519:BASE64")
			}
			var keys []ed25519.PublicKey
			for _, k := range trusted {
				pk, err := updates.ParseKey(k)
				if err != nil {
					return err
				}
				keys = append(keys, pk)
			}
			address := args[0]
			if !strings.Contains(address, "://") && !strings.HasPrefix(address, "file:") {
				address = "file:" + address
			}
			env, err := feedFetch(cmd.Context(), address)
			if err != nil {
				return err
			}
			payload, signer, err := updates.Open(env, keys)
			if err != nil {
				return err
			}
			var f updates.Feed
			if err := json.Unmarshal(payload, &f); err != nil {
				return err
			}
			if err := f.Validate(); err != nil {
				return err
			}
			if _, err := updates.Verify(env, updates.Trust{Keys: keys, Chart: f.Chart}); err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Signed by %s. Feed number %d for %s, valid until %s.\n", updates.KeyID(signer), f.Sequence, f.Chart, f.Expires.Format(time.RFC3339))
			writeReleases(w, f.Releases)
			return nil
		},
	}
	verify.Flags().StringArrayVar(&trusted, "key", nil, "a public key to trust, ed25519:BASE64 (repeatable)")

	cmd.AddCommand(keygen, add, yank, sign, verify)
	return cmd
}

func writeReleases(w io.Writer, rs []updates.Release) {
	for _, r := range rs {
		state := fmt.Sprintf("%s, rollout %d%%", r.ChannelOf(), r.RolloutOf())
		if r.Yanked {
			state = "yanked"
		}
		fmt.Fprintf(w, "  %-14s %s  %s\n", r.Version, r.Digest, state)
	}
}

func readFeedFile(path string, create bool) (*updates.Feed, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && create {
		return &updates.Feed{Feed: updates.Schema}, nil
	}
	if err != nil {
		return nil, err
	}
	var f updates.Feed
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: %w (it is the unsigned list; the signed copy is what you publish)", path, err)
	}
	return &f, nil
}

func writeFeedFile(path string, f *updates.Feed) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// archiveVersion reads the version from the Chart.yaml in a chart archive.
func archiveVersion(archive []byte) (string, error) {
	dir, err := os.MkdirTemp("", "differently-feed-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	if err := untarChart(archive, dir); err != nil {
		return "", err
	}
	path := pulledChart(dir)
	if path == "" {
		return "", errors.New("the archive holds no Chart.yaml")
	}
	b, err := os.ReadFile(path + "/Chart.yaml")
	if err != nil {
		return "", err
	}
	var meta struct {
		Version string `json:"version"`
	}
	if err := yaml.Unmarshal(b, &meta); err != nil {
		return "", fmt.Errorf("Chart.yaml: %w", err)
	}
	if !chart.ValidVersion(meta.Version) {
		return "", fmt.Errorf("Chart.yaml's version %q is not a version", meta.Version)
	}
	return strings.TrimPrefix(meta.Version, "v"), nil
}

// parseLife reads 30d, 72h or 90m.
func parseLife(s string) (time.Duration, error) {
	var d time.Duration
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil {
			return 0, fmt.Errorf("--expires: %q is not a number of days", s)
		}
		d = time.Duration(n) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(s); err != nil {
			return 0, fmt.Errorf("--expires: write it as 30d or 72h, not %q", s)
		}
	}
	if d < time.Hour || d > 366*24*time.Hour {
		return 0, fmt.Errorf("--expires: from 1h to 366d, not %s", s)
	}
	return d, nil
}
