package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/adapters/daytona"
	"golang.org/x/term"
)

type daytonaKeyDetails struct {
	Name, OrganizationID, UserID string
	Permissions                  []string
	ExpiresAt                    *time.Time
}

func daytonaConnect(ctx context.Context, prompt connectPrompt, tty *os.File, secret string) (string, error) {
	fmt.Fprintf(prompt.out, "Sign in at https://app.daytona.io/dashboard/keys, select the intended organization, and create a dedicated API key named %s.\n", secret)
	fmt.Fprintln(prompt.out, "Select Write and Delete Sandboxes, choose an expiry, and add Write Snapshots if this pool will create snapshots.")
	org, err := prompt.ask(ctx, "Daytona organization ID from the dashboard: ")
	if err != nil {
		return "", err
	}
	if org == "" {
		return "", errors.New("the Daytona organization ID is required")
	}
	raw, err := readDaytonaKey(tty, prompt.out)
	if err != nil || ctx.Err() != nil {
		return "", errors.New("Daytona key entry canceled")
	}
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", errors.New("Daytona API key is empty")
	}
	meta, err := currentDaytonaKey(ctx, key)
	if err != nil {
		return "", err
	}
	if meta.OrganizationID != org {
		return "", errors.New("the Daytona key does not match the selected organization; check the dashboard selection and rerun")
	}
	expiry := "none"
	if meta.ExpiresAt != nil {
		expiry = meta.ExpiresAt.UTC().Format(time.RFC3339)
	}
	fmt.Fprintf(prompt.out, "Daytona organization: %q\nKey owner ID: %q\nKey name: %q\nPermissions: %q\nExpiry: %s\n", org, meta.UserID, meta.Name, strings.Join(meta.Permissions, ", "), expiry)
	if err := prompt.confirm(ctx, "Store this Daytona key and register the disabled pool?"); err != nil {
		return "", err
	}
	return key, nil
}

func readDaytonaKey(tty *os.File, out io.Writer) (string, error) {
	fd := int(tty.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return "", err
	}
	defer term.Restore(fd, state)
	terminal := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{tty, out}, "")
	return terminal.ReadPassword("Paste your Daytona API key (input hidden), then press Enter: ")
}

func currentDaytonaKey(ctx context.Context, key string) (daytonaKeyDetails, error) {
	var result daytonaKeyDetails
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, daytona.DefaultAPIURL+"/api-keys/current", nil)
	if err != nil {
		return result, errors.New("could not build the Daytona key check")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	hc := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := hc.Do(req)
	if err != nil {
		return result, errors.New("could not reach Daytona to verify the key; check connectivity and rerun")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return result, fmt.Errorf("Daytona did not accept the key (HTTP %d); check that it is current and rerun", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result); err != nil || result.OrganizationID == "" {
		return result, errors.New("Daytona did not confirm the key's organization")
	}
	return result, nil
}
