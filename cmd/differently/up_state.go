package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/pkg/client"
)

// What `differently up` keeps in its folder (~/.differently/up). Every file
// is the owner's alone, and up writes each one once: after that the config,
// the Compose file and the keys are the person's to edit.
const (
	upStateFile   = "up.json"      // what up made, and what it still has to do
	upConfigFile  = "config.yaml"  // provider setup: the server's config
	upKeyFile     = "operator-key" // provider setup: the operator key
	upSecretsFile = "secrets-key"  // provider setup: seals stored credentials
	upDataDir     = "data"         // provider setup: the server's records
	upLogFile     = "server.log"   // provider setup: the server's output
	upComposeFile = "compose.yaml" // Docker setup: the stack
	upEnvFile     = ".env"         // Docker setup: its secrets and settings
	upLockFile    = "up.lock"
)

const (
	upProvider = "provider"
	upDocker   = "docker"
)

// upState is up.json. It holds no secret.
type upState struct {
	Version int `json:"version"`
	// Setup is upProvider or upDocker.
	Setup    string `json:"setup"`
	Provider string `json:"provider,omitempty"`
	// DockerContext and DockerHost are the Docker the stack was started on,
	// so that a later command never looks for it on another one.
	DockerContext string `json:"dockerContext,omitempty"`
	DockerHost    string `json:"dockerHost,omitempty"`
	// Isolation is upGVisor for a stack made for code nobody trusts, and
	// empty for plain containers. It never changes: see isolationKept.
	Isolation string `json:"isolation,omitempty"`
	Project   string `json:"project,omitempty"`
	PID       int    `json:"pid,omitempty"`
	// FirstSandboxAt is when a sandbox first ran a command here.
	FirstSandboxAt *time.Time `json:"firstSandboxAt,omitempty"`
	// LiveAtStop are the sandboxes that existed when up stop ran.
	LiveAtStop []string `json:"liveAtStop,omitempty"`
	// StoppedAt is when up stop last ran; empty once it is started again. A
	// setup that is down without it ended some other way.
	StoppedAt *time.Time `json:"stoppedAt,omitempty"`
}

// upDir is one folder up works in.
type upDir string

func theUpDir() upDir { return upDir(filepath.Join(differentlyHome(), "up")) }

func (d upDir) path(name string) string { return filepath.Join(string(d), name) }

// load reads up.json; nil without an error means up has made nothing here.
func (d upDir) load() (*upState, error) {
	b, err := os.ReadFile(d.path(upStateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s upState
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", d.path(upStateFile), err)
	}
	if s.Version != 1 || (s.Setup != upProvider && s.Setup != upDocker) {
		return nil, fmt.Errorf("%s was written by another version of differently; use that version, or update this one", d.path(upStateFile))
	}
	return &s, nil
}

func (d upDir) save(s *upState) error {
	s.Version = 1
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(string(d), ".up-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(b, '\n'))
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), d.path(upStateFile))
}

// writeOnce creates a file only its owner can read, whole or not at all. A
// file that is already there is kept.
func (d upDir) writeOnce(name string, content []byte) error {
	tmp, err := os.CreateTemp(string(d), ".up-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(content)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	// Link, unlike rename, refuses to replace.
	if err := os.Link(tmp.Name(), d.path(name)); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// leftovers are files of a setup whose up.json is gone. up never guesses
// what they belong to.
func (d upDir) leftovers() []string {
	var found []string
	for _, name := range []string{upConfigFile, upKeyFile, upSecretsFile, upDataDir, upComposeFile, upEnvFile} {
		if _, err := os.Lstat(d.path(name)); err == nil {
			found = append(found, name)
		}
	}
	return found
}

// removeAll deletes what up made and nothing else. It returns what is left
// in the folder because up did not make it.
func (d upDir) removeAll() (left []string, err error) {
	for _, name := range []string{upConfigFile, upKeyFile, upSecretsFile, upDataDir, upLogFile, upComposeFile, upEnvFile, upStateFile, upLockFile} {
		if err := os.RemoveAll(d.path(name)); err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(string(d))
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if len(left) == 0 {
		err = os.Remove(string(d))
	}
	return left, err
}

// env reads one value from the stack's .env, last line first as Compose does.
func (d upDir) env(name string) string {
	b, _ := os.ReadFile(d.path(upEnvFile))
	v := ""
	for line := range strings.Lines(string(b)) {
		if k, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok && strings.TrimSpace(k) == name {
			v = strings.Trim(strings.TrimSpace(value), `"'`)
		}
	}
	return v
}

// server is the address and operator key of the setup, read from the files
// a person may have edited since.
func (d upDir) server(s *upState) (address, key string, err error) {
	if s.Setup == upDocker {
		host, port := d.env("DIFFERENTLY_BIND"), d.env("DIFFERENTLY_PORT")
		if port == "" {
			port = "8080"
		}
		return localAPI(host, port), d.env("DIFFERENTLY_BOOTSTRAP_TOKEN"), nil
	}
	cfg, err := config.Load(d.path(upConfigFile))
	if err != nil {
		return "", "", fmt.Errorf("%s: %w", d.path(upConfigFile), err)
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return "", "", fmt.Errorf("%s: listen: %w", d.path(upConfigFile), err)
	}
	b, err := os.ReadFile(d.path(upKeyFile))
	if err != nil {
		return "", "", err
	}
	return localAPI(host, port), strings.TrimSpace(string(b)), nil
}

// localAPI is a listen address as this machine reaches it.
func localAPI(host, port string) string {
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// keyCommand prints the operator key from its file, for a shell.
func (d upDir) keyCommand(s *upState) string {
	if s.Setup == upDocker {
		return "sed -n 's/^DIFFERENTLY_BOOTSTRAP_TOKEN=//p' " + shellWord(d.path(upEnvFile))
	}
	return "cat " + shellWord(d.path(upKeyFile))
}

func shellWord(s string) string {
	return strings.TrimPrefix(commandLine(s), "differently ")
}

// What answers at a setup's address.
const (
	upRunning = "running" // the server, and it takes the setup's key
	upStopped = "stopped" // nothing listens
	upForeign = "foreign" // something that does not take the setup's key
)

func probeUp(ctx context.Context, address, key string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var me whoami
	if client.New(address, key).Do(ctx, http.MethodGet, "/v1/me", nil, &me) == nil {
		return upRunning
	}
	if addr, err := loopbackAddr(address); err == nil && !listening(addr) {
		return upStopped
	}
	return upForeign
}

// rememberUp saves the setup as the CLI's server when the CLI has none, so
// that later commands need no flags. It replaces nothing: when it saves
// nothing, why says what the CLI uses instead.
func rememberUp(address, key, project string) (why string, err error) {
	if os.Getenv("DIFFERENTLY_URL") != "" || os.Getenv("DIFFERENTLY_API_KEY") != "" {
		return "DIFFERENTLY_URL or DIFFERENTLY_API_KEY is set in this shell", nil
	}
	f, err := readSaved()
	if err != nil {
		return "", err
	}
	ours := sameServer(f.URL, address) && f.APIKey == key
	switch {
	case ours && f.Project != "":
		return "", nil
	case ours || (f.URL == "" && f.APIKey == "" && f.Project == ""):
		f.URL, f.APIKey, f.Project, f.ProjectURL = address, key, project, ""
		return "", save(f)
	}
	return "the CLI is set up for " + f.projectServer() + " (" + configPath() + ")", nil
}

// forgetUp takes the setup out of the CLI's saved config, if it is there.
func forgetUp(address, key string) error {
	f, err := readSaved()
	if err != nil || key == "" || f.APIKey != key || !sameServer(f.URL, address) {
		return err
	}
	f.URL, f.APIKey, f.Project, f.ProjectURL = "", "", "", ""
	return save(f)
}

// startCommandFor is the command that brings back the local server at
// address: up for one that up made, else a dev server.
func startCommandFor(address string) string {
	d := theUpDir()
	if s, err := d.load(); err == nil && s != nil {
		if a, _, err := d.server(s); err == nil && sameServer(a, address) {
			return "differently up"
		}
	}
	return localServerCommand
}
