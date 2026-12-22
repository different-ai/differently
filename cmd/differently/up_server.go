package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/secrets"
)

// The provider setup: one differently-server on this machine, its records in
// files, and a pool at a provider (docs/deploy/one-server.md).

// upProviderInfo is what up knows about a provider it can set up.
type upProviderInfo struct {
	title, keyEnv, keyPage string
	// isolation is what each sandbox gets, and ownKernel whether that keeps
	// code nobody trusts apart.
	isolation string
	ownKernel bool
	region    string
	config    [][2]string
	// size is the machine the provider bills for, whatever is asked for.
	size string
}

var upProviders = map[string]upProviderInfo{
	"freestyle": {
		title: "Freestyle", keyEnv: "FREESTYLE_API_KEY", keyPage: "https://dash.freestyle.sh",
		isolation: "a microVM with its own kernel, and no internet access", ownKernel: true,
		config: [][2]string{{"egress", "none"}}, size: "at least 4 vCPU, 8 GiB of memory and 32 GiB of disk each, by default",
	},
	"daytona": {
		title: "Daytona", keyEnv: "DAYTONA_API_KEY", keyPage: "https://app.daytona.io/dashboard/keys",
		isolation: "a container at Daytona, with internet access", region: "us",
		config: [][2]string{{"target", "us"}, {"class", "container"}}, size: "1 vCPU, 1 GiB of memory and 3 GiB of disk each, by default",
	},
}

// upProviderAPI replaces a provider's API address, for tests.
var upProviderAPI = map[string]string{}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// parseUpCredential reads --credential. It never repeats what it was given:
// the likeliest mistake is the key itself.
func parseUpCredential(raw string, d upDir) (config.CredentialRef, error) {
	ref := config.ParseCredentialRef(raw)
	switch {
	case envName.MatchString(ref.Env):
		return ref, nil
	case ref.File != "":
		abs, err := filepath.Abs(ref.File)
		if err != nil {
			return ref, err
		}
		if strings.HasPrefix(abs, string(d)+string(filepath.Separator)) {
			return ref, fmt.Errorf("keep the provider's key outside %s, which up stop --delete-data deletes", d)
		}
		ref.File = abs
		return ref, nil
	}
	return config.CredentialRef{}, errors.New("--credential takes env:NAME or file:/path, never the key itself")
}

// upConfig is the server's config. It names the key and does not hold it.
func upConfig(d upDir, provider, address string, ref config.CredentialRef) []byte {
	p := upProviders[provider]
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) } // JSON strings are YAML
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	line("# Written once by `differently up`, which never changes it again. Edit it,")
	line("# then restart the server: differently up stop && differently up")
	line("# https://different-ai.github.io/differently/docs/deploy/one-server/")
	line("listen: %s", q(address))
	line("dataDir: %s # the server's records, in files", q(d.path(upDataDir)))
	line("store:\n  driver: file")
	line("secrets:\n  keyFile: %s # seals provider keys stored later", q(d.path(upSecretsFile)))
	line("pools:\n  - name: %s\n    adapter: %s", provider, provider)
	line("    trust: external # someone else runs it")
	if p.region != "" {
		line("    region: %s", p.region)
	}
	line("    maxConcurrency: 10 # at most this many sandboxes at once")
	line("    config:")
	for _, kv := range p.config {
		line("      %s: %s", kv[0], kv[1])
	}
	if u := upProviderAPI[provider]; u != "" {
		line("      apiURL: %s", q(u))
	}
	line("    credentials: # where the provider's key is, never the key")
	if ref.Env != "" {
		line("      env: %s", ref.Env)
	} else {
		line("      file: %s", q(ref.File))
	}
	line("policy:\n  external: allowed\n  externalPools: [%s]", provider)
	return []byte(b.String())
}

// writeProviderSetup makes the files of a provider setup, keeping any that
// an interrupted run already made.
func writeProviderSetup(d upDir, provider, address string, ref config.CredentialRef) error {
	_, token, _ := auth.NewToken()
	return errors.Join(
		d.writeOnce(upKeyFile, []byte(token+"\n")),
		d.writeOnce(upSecretsFile, []byte(secrets.NewKey()+"\n")),
		d.writeOnce(upConfigFile, upConfig(d, provider, address, ref)),
	)
}

// upServerWait is how long a started server has to answer.
var upServerWait = 30 * time.Second

// startUpServer starts the server in the background and waits until it
// answers. It keeps running after this command and after the terminal
// closes, until up stop or the machine stops.
func startUpServer(ctx context.Context, d upDir, s *upState) error {
	cfg, err := config.Load(d.path(upConfigFile))
	if err != nil {
		return upFail("bad-config", fmt.Sprintf("%s: %v", d.path(upConfigFile), err), "differently up")
	}
	for _, p := range cfg.Pools {
		if _, err := p.Credentials.Resolve(); err != nil && !errors.Is(err, config.ErrStoredSecret) {
			return upFail("no-provider-key", fmt.Sprintf("the key for pool %s is not there: %v. Set it as it was when up first ran", p.Name, err), "differently up")
		}
	}
	address, key, err := d.server(s)
	if err != nil {
		return err
	}
	bin, err := findServerBinary()
	if err != nil {
		return upFail("no-server-program", "differently-server was not found beside differently or on PATH. Install both with: curl -fsSL https://different-ai.github.io/differently/install.sh | sh", "differently up")
	}
	log, err := os.OpenFile(d.path(upLogFile), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(bin, "--config", d.path(upConfigFile))
	cmd.Dir = string(d)
	cmd.Env = append(os.Environ(), cfg.Auth.BootstrapTokenEnv+"="+key)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = sessionProcess()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not start %s: %w", bin, err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	s.PID, s.LiveAtStop, s.StoppedAt = cmd.Process.Pid, nil, nil
	if err := d.save(s); err != nil {
		_ = terminateProcess(cmd.Process)
		return err
	}
	deadline := time.After(upServerWait)
	for {
		if probeUp(ctx, address, key) == upRunning {
			return nil
		}
		select {
		case <-exited:
			return upFail("server-stopped", fmt.Sprintf("the server stopped while starting. The end of %s:\n%s", d.path(upLogFile), tail(d.path(upLogFile), 6)), "differently up")
		case <-ctx.Done():
			_ = terminateProcess(cmd.Process)
			return ctx.Err()
		case <-deadline:
			_ = terminateProcess(cmd.Process)
			return upFail("server-no-answer", fmt.Sprintf("the server did not answer at %s within %s. The end of %s:\n%s", address, upServerWait, d.path(upLogFile), tail(d.path(upLogFile), 6)), "differently up")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// upProcess is the server up started, or nil when it is not running. A
// process ID is reused after a restart of the machine, so it counts only
// when that process runs with this folder's config.
func upProcess(d upDir, s *upState) *os.Process {
	if s.PID <= 0 {
		return nil
	}
	pid := strconv.Itoa(s.PID)
	line, err := os.ReadFile(filepath.Join("/proc", pid, "cmdline"))
	if err != nil {
		if line, err = exec.Command("ps", "-ww", "-o", "command=", "-p", pid).Output(); err != nil {
			return nil
		}
	}
	if !strings.Contains(string(line), d.path(upConfigFile)) {
		return nil
	}
	p, err := os.FindProcess(s.PID)
	if err != nil {
		return nil
	}
	return p
}

// stopUpServer asks the server to stop and waits until it has.
func stopUpServer(ctx context.Context, d upDir, s *upState) error {
	p := upProcess(d, s)
	if p == nil {
		return nil
	}
	if err := terminateProcess(p); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	for deadline := time.Now().Add(25 * time.Second); time.Now().Before(deadline); {
		if upProcess(d, s) == nil {
			s.PID = 0
			return d.save(s)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return upFail("still-stopping", fmt.Sprintf("the server (process %d) was asked to stop and has not yet; its log is %s", s.PID, d.path(upLogFile)), "differently up status")
}
