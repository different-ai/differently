package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/gateway"
	"github.com/different-ai/differently/pkg/api"
)

func installCloudflareHost(ctx context.Context) installHost {
	host := installHost{Platform: "cloudflare", Message: "Install Wrangler to deploy a Cloudflare Worker."}
	if _, err := toolLook("wrangler"); err != nil {
		return host
	}
	host.Installed = true
	host.Message = "Sign in with Wrangler to choose a Cloudflare account."
	output, err := toolRun(ctx, "wrangler", "whoami", "--json")
	var who struct {
		LoggedIn bool
		Email    string
		AuthType string
		Accounts []installAccount
	}
	if err != nil || json.Unmarshal([]byte(output), &who) != nil || !who.LoggedIn {
		return host
	}
	host.SignedIn, host.Ready, host.Accounts = true, len(who.Accounts) > 0, who.Accounts
	host.Identity = who.Email
	if host.Identity == "" {
		host.Identity = who.AuthType
	}
	host.Message = "Choose the Cloudflare account for the Worker and its API domain."
	if len(host.Accounts) == 1 {
		host.Account = host.Accounts[0].ID
	}
	return host
}

func installWorkerConfig(req installRequest) (json.RawMessage, error) {
	if !cloudflareAccount.MatchString(req.WorkerAccount) || !gateway.ValidDomain(req.WorkerDomain) {
		return nil, fmt.Errorf("provide a Cloudflare account ID and an API hostname in a Cloudflare-managed zone")
	}
	origin, err := url.Parse(req.WorkerOrigin)
	if err != nil || origin.Scheme != "https" || !gateway.ValidDomain(origin.Hostname()) || origin.User != nil ||
		origin.Port() != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" ||
		(origin.Path != "" && origin.Path != "/") || origin.Hostname() == req.WorkerDomain {
		return nil, fmt.Errorf("provide a separate HTTPS origin hostname that reaches the selected Differently installation")
	}
	if req.IngressHost == req.WorkerDomain {
		return nil, fmt.Errorf("use the origin hostname for Kubernetes ingress and the public hostname for the Cloudflare Worker")
	}
	return json.MarshalIndent(map[string]any{
		"name": req.Name + "-api", "main": "worker.mjs", "account_id": req.WorkerAccount,
		"compatibility_date": "2026-09-16", "workers_dev": false, "preview_urls": false,
		"observability": map[string]bool{"enabled": false},
		"routes":        []map[string]any{{"pattern": req.WorkerDomain, "custom_domain": true}},
		"vars":          map[string]string{"API_DOMAIN": req.WorkerDomain, "API_ORIGIN": strings.TrimRight(req.WorkerOrigin, "/")},
	}, "", "  ")
}

func checkWorkerAccount(ctx context.Context, account string) error {
	if configured := os.Getenv("CLOUDFLARE_ACCOUNT_ID"); configured != "" && configured != account {
		return fmt.Errorf("CLOUDFLARE_ACCOUNT_ID differs from the reviewed Cloudflare account")
	}
	host := installCloudflareHost(ctx)
	if !host.Ready || !slices.ContainsFunc(host.Accounts, func(a installAccount) bool { return a.ID == account }) {
		return fmt.Errorf("the reviewed Cloudflare account is unavailable in Wrangler. Sign in or check the token's account permissions")
	}
	return nil
}

func installVersion(ctx context.Context, origin string) (api.VersionInfo, error) {
	var info api.VersionInfo
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(origin, "/")+"/version", nil)
	if err != nil {
		return info, err
	}
	httpClient := http.Client{Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	response, err := httpClient.Do(req)
	if err != nil {
		return info, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return info, fmt.Errorf("version check returned HTTP %d", response.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 32<<10)).Decode(&info); err != nil {
		return info, err
	}
	if info.Installation == "" || info.APIVersion != "v1" {
		return info, fmt.Errorf("origin did not identify a Differently API v1 installation")
	}
	return info, nil
}

func deployInstallWorker(ctx context.Context, plan installPlan, progress func(string)) error {
	progress("Matching the HTTPS origin to the selected Kubernetes installation")
	p := plan.Request
	forward, closeForward := context.WithCancel(ctx)
	defer closeForward()
	connection, err := forwardInstalled(ctx, forward, p)
	if err != nil {
		return err
	}
	expected, err := installVersion(ctx, connection.URL)
	if err != nil {
		return fmt.Errorf("identify the selected Kubernetes installation: %w", err)
	}
	origin, err := installVersion(ctx, p.WorkerOrigin)
	if err != nil || origin.Installation != expected.Installation {
		return fmt.Errorf("the Worker HTTPS origin does not reach the selected Differently installation. Check TLS and routing, then retry the same plan")
	}
	closeForward()
	dir, err := os.MkdirTemp("", "differently-api-worker-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	config := filepath.Join(dir, "wrangler.json")
	if err := os.WriteFile(config, plan.WorkerConfig, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "worker.mjs"), gateway.APIWorker, 0o600); err != nil {
		return err
	}
	progress("Deploying the API Worker and custom domain")
	if _, err := installExec(ctx, "Cloudflare Worker deployment", nil, "wrangler", "deploy", "--config", config); err != nil {
		return err
	}
	progress("Verifying the public API domain")
	probe, cancelProbe := context.WithTimeout(ctx, 45*time.Second)
	defer cancelProbe()
	for {
		info, err := installVersion(probe, plan.APIURL)
		if err == nil && info.Installation == expected.Installation {
			return nil
		}
		select {
		case <-probe.Done():
			return fmt.Errorf("Worker deployment returned successfully. The API domain has yet to reach this installation. Check the custom domain and retry")
		case <-time.After(2 * time.Second):
		}
	}
}
