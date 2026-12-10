package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"time"

	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
	"github.com/spf13/cobra"
	"golang.org/x/term"
	"sigs.k8s.io/yaml"
)

var connectName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

type connectPool struct {
	Name        string            `json:"name"`
	Adapter     string            `json:"adapter"`
	Trust       string            `json:"trust"`
	Enabled     bool              `json:"enabled"`
	Credentials map[string]string `json:"credentials"`
}

type connectOptions struct {
	provider, name, secret, credential    string
	stdin, nonInteractive, freestyleLogin bool
}

func providerConnectCmd() *cobra.Command {
	var opts connectOptions
	cmd := &cobra.Command{
		Use:   "connect [freestyle|daytona]",
		Short: "Connect a provider and verify its pool without enabling placement",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			in, isFile := cmd.InOrStdin().(*os.File)
			interactive := !opts.nonInteractive && isFile && term.IsTerminal(int(in.Fd()))
			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer cancel()
			if len(args) == 1 {
				opts.provider = args[0]
			}
			return runProviderConnect(ctx, cmd, cli(), opts, interactive, in)
		},
	}
	f := cmd.Flags()
	f.StringVar(&opts.name, "name", "", "pool name (defaults to the provider name)")
	f.StringVar(&opts.secret, "secret", "", "reuse a credential already stored in Differently")
	f.StringVar(&opts.credential, "credential", "", "use a server-side env:NAME or file:/path reference")
	f.BoolVar(&opts.stdin, "api-key-stdin", false, "read a pre-provisioned API key from stdin")
	f.BoolVar(&opts.freestyleLogin, "freestyle-login", false, "start a fresh Freestyle browser login instead of reusing the current account")
	f.BoolVar(&opts.nonInteractive, "non-interactive", false, "disable prompts and browser login")
	cmd.MarkFlagsMutuallyExclusive("secret", "credential", "api-key-stdin")
	return cmd
}

type connectPrompt struct {
	in  *bufio.Reader
	out io.Writer
}

func (p connectPrompt) ask(ctx context.Context, label string) (string, error) {
	fmt.Fprint(p.out, label)
	type response struct {
		line string
		err  error
	}
	// A canonical terminal read waits for a line even after SIGINT cancels
	// the command. Returning on cancellation lets the CLI exit without one.
	done := make(chan response, 1)
	go func() {
		line, err := p.in.ReadString('\n')
		done <- response{line, err}
	}()
	select {
	case <-ctx.Done():
		return "", fmt.Errorf("provider setup canceled: %w", ctx.Err())
	case answer := <-done:
		if ctx.Err() != nil {
			return "", fmt.Errorf("provider setup canceled: %w", ctx.Err())
		}
		if answer.err != nil {
			return "", errors.New("provider setup canceled")
		}
		return strings.TrimSpace(answer.line), nil
	}
}

func (p connectPrompt) confirm(ctx context.Context, label string) error {
	answer, err := p.ask(ctx, label+" [y/N] ")
	if err != nil {
		return err
	}
	if !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "yes") {
		return errors.New("provider setup canceled")
	}
	return nil
}

func runProviderConnect(ctx context.Context, cmd *cobra.Command, c *client.Client, o connectOptions, interactive bool, tty *os.File) error {
	prompt := connectPrompt{bufio.NewReader(cmd.InOrStdin()), cmd.ErrOrStderr()}
	if o.provider == "" && interactive {
		answer, err := prompt.ask(ctx, "Provider (1 Freestyle, 2 Daytona): ")
		if err != nil {
			return err
		}
		switch strings.ToLower(answer) {
		case "1", "freestyle":
			o.provider = "freestyle"
		case "2", "daytona":
			o.provider = "daytona"
		}
	}
	if o.provider != "freestyle" && o.provider != "daytona" {
		return errors.New("choose freestyle or daytona")
	}
	if o.name == "" {
		o.name = o.provider
	}
	if !connectName.MatchString(o.name) {
		return errors.New("pool name must be 1–63 lowercase letters, digits, dots, underscores or hyphens and start with a letter or digit")
	}
	if !interactive && !o.stdin && o.secret == "" && o.credential == "" {
		return errors.New("non-interactive setup requires --api-key-stdin, --secret NAME or --credential env:NAME")
	}
	if o.freestyleLogin && (!interactive || o.provider != "freestyle" || o.secret != "" || o.credential != "") {
		return errors.New("--freestyle-login requires interactive Freestyle browser setup")
	}
	var stdinKey string
	if o.stdin {
		if tty != nil && term.IsTerminal(int(tty.Fd())) {
			return errors.New("--api-key-stdin expects a pipe or redirected file")
		}
		var err error
		stdinKey, err = readProviderKey(cmd.InOrStdin())
		if err != nil {
			return err
		}
	}
	destination, err := url.Parse(c.BaseURL)
	if err != nil || destination.Host == "" || destination.User != nil || destination.RawQuery != "" || destination.Fragment != "" ||
		(destination.Scheme != "https" && (destination.Scheme != "http" || !isLoopbackURL(c.BaseURL))) {
		return errors.New("use an HTTPS Differently URL or a local HTTP installation")
	}
	// A 307/308 can forward the secret request body. Keep it at the reviewed URL.
	c.HTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	fmt.Fprintf(prompt.out, "Provider: %s\nDifferently: %s\nPool: %s\n", o.provider, c.BaseURL, o.name)

	pool := connectPool{Name: o.name, Adapter: o.provider, Trust: api.TrustExternal}
	refKind, refName := "secret", o.secret
	switch {
	case o.credential != "":
		refKind, refName, _ = strings.Cut(o.credential, ":")
		if (refKind != "env" && refKind != "file") || refName == "" {
			return errors.New("--credential takes env:NAME or file:/path on the Differently server")
		}
	case o.secret != "":
		if !connectName.MatchString(o.secret) {
			return errors.New("invalid Differently secret name")
		}
	default:
		refName = onboardingSecretName(o.name, o.provider)
	}
	pool.Credentials = map[string]string{refKind: refName}
	ref := refKind + ":" + refName
	fmt.Fprintf(prompt.out, "Credential destination: %s\n", ref)
	path := "/v1/admin/pools/" + url.PathEscape(o.name)
	var existing api.Pool
	err = c.Do(ctx, http.MethodGet, path, nil, &existing)
	if err == nil {
		if o.freestyleLogin {
			return fmt.Errorf("pool %s already exists; choose another --name to sign in and connect a different Freestyle account", o.name)
		}
		if existing.Adapter != o.provider || existing.CredentialRef != ref || existing.Trust != api.TrustExternal {
			return fmt.Errorf("pool %s already exists with different settings; choose another --name", o.name)
		}
		if o.stdin {
			return reuseOnboardingSecret(refName)
		}
		return showConnectedPool(ctx, cmd, c, path, existing, nil)
	}
	if !api.IsCode(err, api.CodeNotFound) {
		return fmt.Errorf("checking the Differently pool: %w", err)
	}

	if refKind == "secret" {
		secrets, err := c.ListSecrets(ctx)
		if err != nil {
			return fmt.Errorf("checking the Differently secret store: %w", err)
		}
		found := false
		for _, secret := range secrets {
			found = found || secret.Name == refName
		}
		switch {
		case found && o.freestyleLogin:
			return fmt.Errorf("credential %s already exists; choose another --name to sign in and connect a different Freestyle account", refName)
		case found && o.secret == "":
			// A deterministic name alone does not identify the account the
			// operator wants to connect. Make resuming an explicit choice.
			return reuseOnboardingSecret(refName)
		case !found && o.secret != "":
			return fmt.Errorf("Differently secret %s does not exist", refName)
		case !found:
			if err := acquireProviderKey(ctx, c, prompt, tty, o, refName, stdinKey); err != nil {
				return err
			}
		}
	}
	if interactive && (o.secret != "" || o.credential != "") {
		if err := prompt.confirm(ctx, "Register the pool with this credential?"); err != nil {
			return err
		}
	}
	var created api.Pool
	if err := c.Do(ctx, http.MethodPost, "/v1/admin/pools", pool, &created); err != nil {
		return fmt.Errorf("pool registration could not be confirmed; rerun with %s to resume: %w", resumeCredential(refKind, refName), err)
	}
	// The response is the stored record. The health worker decorates a later GET.
	return showConnectedPool(ctx, cmd, c, path, created, &pool)
}

func resumeCredential(kind, name string) string {
	if kind == "secret" {
		return "--secret " + name
	}
	return "--credential " + kind + ":" + name
}

func onboardingSecretName(pool, provider string) string {
	// The suffix distinguishes providers when --name is the same.
	if pool == provider {
		return provider + "-key"
	}
	suffix := "-" + provider + "-key"
	if len(pool)+len(suffix) <= 63 {
		return pool + suffix
	}
	hash := connectDigest(pool)
	return pool[:63-len(suffix)-len(hash)-1] + "-" + hash + suffix
}

func reuseOnboardingSecret(name string) error {
	return fmt.Errorf("a credential named %s is already stored; rerun with --secret %s to explicitly reuse it or choose another --name", name, name)
}

func readProviderKey(in io.Reader) (string, error) {
	raw, err := io.ReadAll(io.LimitReader(in, (16<<10)+1))
	if err != nil {
		return "", errors.New("could not read the provider API key from stdin")
	}
	if len(raw) > 16<<10 {
		return "", errors.New("provider key exceeds 16 KiB")
	}
	key := strings.TrimSpace(string(raw))
	if key == "" {
		return "", errors.New("provider API key is empty")
	}
	return key, nil
}

func acquireProviderKey(ctx context.Context, c *client.Client, prompt connectPrompt, tty *os.File, o connectOptions, name, stdinKey string) error {
	key := stdinKey
	var recovery string
	var err error
	switch {
	case o.stdin:
		// Already read and validated before looking up the pool.
	case o.provider == "freestyle":
		key, recovery, err = freestyleConnect(ctx, prompt, c.BaseURL, o.name, name, o.freestyleLogin)
	case o.provider == "daytona":
		key, err = daytonaConnect(ctx, prompt, tty, name)
	}
	if err != nil {
		return err
	}
	if key == "" {
		return errors.New("provider API key is empty")
	}
	if recovery != "" {
		recovery = " " + recovery
	}
	if _, err := c.CreateSecret(ctx, name, key); err != nil {
		if api.IsCode(err, api.CodeConflict) {
			return fmt.Errorf("another request already stored a credential named %s; use a different --name or explicitly resume with --secret %s after confirming the stored credential.%s", name, name, recovery)
		}
		if api.IsCode(err, api.CodeNotFound) {
			return fmt.Errorf("this Differently server does not support create-only credential storage; update the server and rerun.%s", recovery)
		}
		if api.IsCode(err, api.CodeInvalidState) {
			return fmt.Errorf("Differently could not seal secret %s; configure its secrets key and rerun.%s", name, recovery)
		}
		// Neither provider output nor the secret endpoint response is safe to
		// relay here. A timeout can happen after the write commits.
		return fmt.Errorf("could not confirm storage of secret %s; rerun to check for it.%s", name, recovery)
	}
	fmt.Fprintf(prompt.out, "Stored secret:%s.%s\n", name, recovery)
	return nil
}

func showConnectedPool(ctx context.Context, cmd *cobra.Command, c *client.Client, path string, pool api.Pool, setup *connectPool) error {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	for {
		if pool.Health != nil && pool.Health.Status == "healthy" && len(pool.Capabilities) > 0 {
			if flagOutput == "yaml" {
				if setup == nil {
					kind, name, ok := strings.Cut(pool.CredentialRef, ":")
					if !ok || (kind != "secret" && kind != "env" && kind != "file") || name == "" || len(pool.Config) != 0 {
						return errors.New("this existing pool has custom settings; use the original deployment configuration")
					}
					setup = &connectPool{pool.Name, pool.Adapter, pool.Trust, pool.Enabled, map[string]string{kind: name}}
				}
				b, err := yaml.Marshal(map[string]any{"pools": []connectPool{*setup}})
				if err == nil {
					_, err = cmd.OutOrStdout().Write(b)
				}
				return err
			}
			if flagOutput == "json" {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
					Name          string   `json:"name"`
					Adapter       string   `json:"adapter"`
					Trust         string   `json:"trust"`
					Enabled       bool     `json:"enabled"`
					CredentialRef string   `json:"credentialRef"`
					Health        string   `json:"health"`
					Capabilities  []string `json:"capabilities"`
				}{pool.Name, pool.Adapter, pool.Trust, pool.Enabled, pool.CredentialRef, pool.Health.Status, pool.Capabilities})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Pool %s is healthy (placement enabled: %t).\nCapabilities: %s\n", pool.Name, pool.Enabled, strings.Join(pool.Capabilities, ", "))
			return nil
		}
		select {
		case <-ctx.Done():
			status := "unknown"
			if pool.Health != nil {
				status = pool.Health.Status
			}
			return fmt.Errorf("pool %s is registered, but healthy capability checks were not confirmed (last health: %s); check the credential and rerun", pool.Name, status)
		case <-time.After(time.Second):
			var next api.Pool
			if err := c.Do(ctx, http.MethodGet, path, nil, &next); err == nil {
				pool = next
			}
		}
	}
}
