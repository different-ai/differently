package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const freestyleVersion = "0.2.24"

type freestyleTeam struct {
	ID      string `json:"teamId"`
	Name    string `json:"name"`
	Account string `json:"accountId"`
	Role    string `json:"role"`
}

type freestyleToken struct {
	ID   string `json:"keyId"`
	Name string `json:"name"`
}

type freestyleCommand func(ctx context.Context, visible io.Writer, args ...string) ([]byte, error)

func newFreestyleCommand() (freestyleCommand, func(), error) {
	if practiceRun != nil {
		return nil, nil, errPracticeOnly
	}
	npx, err := exec.LookPath("npx")
	if err != nil {
		return nil, nil, errors.New("Freestyle browser login requires Node.js with npm and npx; install them from https://nodejs.org/ and rerun, or supply --api-key-stdin")
	}
	dir, err := os.MkdirTemp("", "differently-freestyle-")
	if err != nil {
		return nil, nil, err
	}
	// Avoid the calling project's .env and npm config, including any provider
	// overrides or admin credentials inherited by differently.
	env := []string{
		"npm_config_registry=https://registry.npmjs.org",
		"npm_config_userconfig=" + filepath.Join(dir, "user.npmrc"),
		"npm_config_globalconfig=" + filepath.Join(dir, "global.npmrc"),
		"FREESTYLE_DASHBOARD=https://dash.freestyle.sh",
		"NO_COLOR=1",
	}
	for _, k := range []string{"PATH", "HOME", "USERPROFILE", "SystemRoot", "ComSpec", "APPDATA", "LOCALAPPDATA", "TMPDIR", "TEMP", "TMP", "DISPLAY", "WAYLAND_DISPLAY", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	run := func(ctx context.Context, visible io.Writer, args ...string) ([]byte, error) {
		argv := append([]string{"--yes", "--ignore-scripts", "--package=freestyle@" + freestyleVersion, "--", "freestyle"}, args...)
		cmd := exec.CommandContext(ctx, npx, argv...)
		cmd.Dir, cmd.Env = dir, env
		// Only browser login can stream its official authorization link. In
		// particular, keep both streams of token creation off the terminal.
		cmd.Stderr = visible
		cmd.WaitDelay = 2 * time.Second
		return cmd.Output()
	}
	return run, func() { _ = os.RemoveAll(dir) }, nil
}

func connectDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return fmt.Sprintf("%x", sum[:8])
}

func freestyleConnect(ctx context.Context, prompt connectPrompt, destination, pool, secret string, forceLogin bool) (string, string, error) {
	fmt.Fprintf(prompt.out, "Checking Freestyle CLI %s from the official npm registry.\n", freestyleVersion)
	run, cleanup, err := newFreestyleCommand()
	if err != nil {
		return "", "", err
	}
	defer cleanup()
	return connectFreestyle(ctx, prompt, run, destination, pool, secret, forceLogin)
}

func freestyleJSON(ctx context.Context, run freestyleCommand, out any, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	data, err := run(ctx, nil, append(args, "--output", "json")...)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func connectFreestyle(ctx context.Context, prompt connectPrompt, run freestyleCommand, destination, pool, secret string, forceLogin bool) (string, string, error) {
	check, cancel := context.WithTimeout(ctx, time.Minute)
	version, err := run(check, nil, "--version")
	cancel()
	if err != nil || strings.TrimSpace(string(version)) != freestyleVersion {
		return "", "", fmt.Errorf("could not run Freestyle CLI %s; check Node.js, npm and access to registry.npmjs.org, then rerun or use --api-key-stdin", freestyleVersion)
	}
	var list struct{ Teams []freestyleTeam }
	if forceLogin || freestyleJSON(ctx, run, &list, "team", "list") != nil {
		if err := prompt.confirm(ctx, "Open Freestyle in your browser to sign in?"); err != nil {
			return "", "", err
		}
		login, cancel := context.WithTimeout(ctx, 11*time.Minute)
		_, err := run(login, prompt.out, "login", "--output", "json")
		cancel()
		if err != nil || ctx.Err() != nil {
			return "", "", errors.New("Freestyle browser sign-in did not complete; rerun to check for a saved session or try again")
		}
		if err := freestyleJSON(ctx, run, &list, "team", "list"); err != nil {
			return "", "", errors.New("could not load teams for the new Freestyle session; rerun to try again")
		}
	}
	if len(list.Teams) == 0 {
		return "", "", errors.New("the signed-in Freestyle account has no accessible teams")
	}
	choice := 0
	for i, team := range list.Teams {
		fmt.Fprintf(prompt.out, "%d. %q (team %q, account %q, role %q)\n", i+1, team.Name, team.ID, team.Account, team.Role)
	}
	if len(list.Teams) > 1 {
		answer, err := prompt.ask(ctx, "Freestyle team number: ")
		if err != nil {
			return "", "", err
		}
		n, err := strconv.Atoi(answer)
		if err != nil || n < 1 || n > len(list.Teams) {
			return "", "", errors.New("invalid Freestyle team selection; rerun to choose a team")
		}
		choice = n - 1
	}
	team := list.Teams[choice]
	if team.ID == "" || strings.HasPrefix(team.ID, "-") {
		return "", "", errors.New("Freestyle did not provide a usable team ID")
	}
	var identity struct {
		CredentialSource string
		User             struct{ Email, ID string }
		Team             freestyleTeam
	}
	if err := freestyleJSON(ctx, run, &identity, "whoami", "--team", team.ID); err != nil ||
		identity.CredentialSource != "login" || identity.Team.ID != team.ID ||
		(identity.User.Email == "" && identity.User.ID == "") {
		return "", "", errors.New("could not confirm the Freestyle browser account and team; rerun to sign in again")
	}
	keyName := "differently-" + connectDigest(destination+"\x00"+pool)
	recovery := fmt.Sprintf("In the Freestyle dashboard, look for key %q under team %q (%q). If storage did not succeed, revoke that key before retrying.", keyName, team.Name, team.ID)
	fmt.Fprintf(prompt.out, "Signed in as %q (user ID %q).\nSelected team: %q (%q).\nKey name: %s\nPermissions: Freestyle team API key.\nExpiry: provider CLI does not offer an expiry option.\nStore in %s as secret:%s.\n", identity.User.Email, identity.User.ID, team.Name, team.ID, keyName, destination, secret)

	listTokens := func() ([]freestyleToken, error) {
		var keys struct{ Tokens []freestyleToken }
		err := freestyleJSON(ctx, run, &keys, "tokens", "list", "--team", team.ID)
		return keys.Tokens, err
	}
	if err := prompt.confirm(ctx, "Create this Freestyle credential and register the disabled pool?"); err != nil {
		return "", "", err
	}
	keys, err := listTokens()
	if err != nil {
		return "", "", errors.New("could not list Freestyle team API keys; check the team permissions or rerun to refresh sign-in")
	}
	for _, key := range keys {
		if key.Name == keyName {
			return "", "", fmt.Errorf("Freestyle key %q (ID %q) already exists. If you saved it in Differently, resume with --secret %s. Otherwise revoke it in the selected team before retrying", key.Name, key.ID, secret)
		}
	}
	var created struct{ Token string }
	if err := freestyleJSON(ctx, run, &created, "tokens", "create", keyName, "--team", team.ID); err != nil || created.Token == "" {
		return "", "", fmt.Errorf("Freestyle key creation could not be confirmed. %s", recovery)
	}
	// The pinned CLI documents the key ID as the portion before the first
	// hyphen. Match it against the selected team's authenticated key list.
	id, value, ok := strings.Cut(created.Token, "-")
	keys, err = listTokens()
	if ok && id != "" && value != "" && err == nil {
		for _, key := range keys {
			if key.Name == keyName && key.ID == id {
				return created.Token, fmt.Sprintf("Freestyle key %q (ID %q) was verified in team %q. %s", keyName, id, team.Name, recovery), nil
			}
		}
	}
	return "", "", fmt.Errorf("Freestyle created a key but its membership in the selected team could not be verified. %s", recovery)
}
