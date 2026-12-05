package main

import (
	"context"
	"strings"
	"sync"
)

type cliConnection struct {
	Tool  string `json:"tool"`
	State string `json:"state"`
}

// Summary checks the selected account or context, without enumerating cloud
// resources. Return only a state, never a CLI's output or account identifier.
func summaryCLIConnections(ctx context.Context) []cliConnection {
	checks := []struct {
		tool, success, empty string
		args                 []string
	}{
		{"az", "verified", "unknown", []string{"account", "get-access-token", "--query", "expiresOn", "-o", "tsv", "--only-show-errors"}},
		{"gcloud", "selected", "no-account", []string{"auth", "list", "--filter=status:ACTIVE", "--format=value(account)", "--quiet"}},
		{"aws", "verified", "unknown", []string{"sts", "get-caller-identity", "--query", "Account", "--output", "text", "--no-cli-pager"}},
		{"kubectl", "context", "no-context", []string{"config", "view", "-o", "jsonpath={.current-context}"}},
	}
	rows := make([]cliConnection, len(checks))
	var wg sync.WaitGroup
	for i, check := range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			state := "missing"
			if _, err := toolLook(check.tool); err == nil {
				out, err := toolRun(ctx, check.tool, check.args...)
				switch {
				case err != nil && signedOut(err):
					state = "no-account"
				case err != nil:
					state = "unknown"
				case strings.TrimSpace(out) == "":
					state = check.empty
				default:
					state = check.success
				}
			}
			rows[i] = cliConnection{Tool: check.tool, State: state}
		}()
	}
	wg.Wait()
	return rows
}

// signedOut says a CLI refused because no one is signed in, or the sign-in
// has expired, as opposed to a network or other failure: then Summary asks
// for a sign-in instead of saying it could not check.
func signedOut(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, said := range []string{"az login", "gcloud auth login", "unable to locate credentials", "aws sso login", "expiredtoken", "token has expired", "sso session", "no active account"} {
		if strings.Contains(msg, said) {
			return true
		}
	}
	return false
}
