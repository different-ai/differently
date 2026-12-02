package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/gateway"
	"github.com/different-ai/differently/pkg/api"
)

func installCloudflareHost(ctx context.Context) installHost {
	host := installHost{Platform: "cloudflare", Message: "Install Wrangler to deploy a Cloudflare Worker."}
	_, zoneErr := toolLook("cf")
	host.ZoneDiscovery = zoneErr == nil
	if _, err := toolLook("wrangler"); err == nil {
		host.Installed = true
		host.Message = "Sign in with Wrangler to deploy the Worker."
		output, err := toolRun(ctx, "wrangler", "whoami", "--json")
		var who struct {
			LoggedIn bool
			Email    string
			AuthType string
			Accounts []installAccount
		}
		if err == nil && json.Unmarshal([]byte(output), &who) == nil && who.LoggedIn {
			host.SignedIn, host.Ready, host.Accounts = true, len(who.Accounts) > 0, who.Accounts
			host.Identity = who.Email
			if host.Identity == "" {
				host.Identity = who.AuthType
			}
			host.Message = "Choose the Cloudflare account for the Worker and its API domain."
		}
	}
	if !host.Ready && host.ZoneDiscovery {
		var who struct {
			Authenticated bool
			Email         string
			Accounts      []installAccount
		}
		if output, err := toolRun(ctx, "cf", "auth", "whoami"); err == nil &&
			json.Unmarshal([]byte(output), &who) == nil && who.Authenticated {
			host.Accounts, host.Identity = who.Accounts, who.Email
		}
	}
	if len(host.Accounts) == 1 {
		host.Account = host.Accounts[0].ID
	}
	return host
}

// List only active zones from the selected account. Visibility enables the
// hostname picker while Wrangler still checks permissions when publishing.
func installCloudflareZones(ctx context.Context, account string) ([]string, error) {
	if !cloudflareAccount.MatchString(account) {
		return nil, fmt.Errorf("select a valid Cloudflare account")
	}
	if _, err := toolLook("cf"); err != nil {
		return nil, fmt.Errorf("install the Cloudflare CLI (cf) to discover zones")
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	const pageSize = 50
	zones := []string{}
	for page := 1; ; page++ {
		output, err := toolRun(ctx, "cf", "zones", "list", "--account-id", account, "--status", "active", "--per-page", strconv.Itoa(pageSize), "--page", strconv.Itoa(page))
		var entries []struct {
			Name, Status string
			Account      struct{ ID string }
		}
		if err != nil || json.Unmarshal([]byte(output), &entries) != nil {
			return nil, fmt.Errorf("could not list Cloudflare zones. Check cf sign-in and Zone Read access, or enter a hostname manually")
		}
		for _, entry := range entries {
			if entry.Account.ID == account && entry.Status == "active" && gateway.ValidDomain(entry.Name) {
				zones = append(zones, entry.Name)
			}
		}
		if len(entries) < pageSize {
			break
		}
	}
	slices.Sort(zones)
	return slices.Compact(zones), nil
}

func installWorkerConfig(req installRequest) (json.RawMessage, error) {
	if !cloudflareAccount.MatchString(req.WorkerAccount) || !gateway.ValidDomain(req.WorkerDomain) {
		return nil, fmt.Errorf("provide a Cloudflare account ID and an API hostname in a Cloudflare-managed zone")
	}
	origin, err := installHTTPSOrigin(req.WorkerOrigin)
	if err != nil || origin.Hostname() == req.WorkerDomain {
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

func installHTTPSOrigin(raw string) (*url.URL, error) {
	origin, err := url.Parse(raw)
	if err != nil || origin.Scheme != "https" || !gateway.ValidDomain(origin.Hostname()) || origin.User != nil ||
		origin.Port() != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" ||
		(origin.Path != "" && origin.Path != "/") {
		return nil, fmt.Errorf("provide a public HTTPS hostname")
	}
	return origin, nil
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

func loopbackInstallVersion(ctx context.Context, raw string) (api.VersionInfo, error) {
	origin, err := url.Parse(raw)
	if err != nil || origin.Scheme != "http" || origin.Hostname() != "127.0.0.1" || origin.Port() == "" {
		return api.VersionInfo{}, fmt.Errorf("the Kubernetes version probe requires the loopback forward")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+origin.Port()+"/version", nil)
	if err != nil {
		return api.VersionInfo{}, err
	}
	return readInstallVersion(req, &http.Transport{})
}

var blockedProbeNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}
var publicIPv6 = netip.MustParsePrefix("2000::/3")

func isPublicProbeAddress(address netip.Addr) bool {
	address = address.Unmap()
	if !address.IsGlobalUnicast() || address.IsPrivate() || (address.Is6() && !publicIPv6.Contains(address)) {
		return false
	}
	return !slices.ContainsFunc(blockedProbeNetworks, func(prefix netip.Prefix) bool { return prefix.Contains(address) })
}

// The HTTP request has a fixed path and no credentials. Its transport only
// connects to numeric public addresses chosen after DNS resolution, and keeps
// the configured hostname for certificate verification and HTTP routing.
func publicInstallVersion(ctx context.Context, raw string) (api.VersionInfo, error) {
	origin, err := installHTTPSOrigin(raw)
	if err != nil {
		return api.VersionInfo{}, err
	}
	host := origin.Hostname()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://differently-probe.invalid/version", nil)
	if err != nil {
		return api.VersionInfo{}, err
	}
	req.Host = host
	return readInstallVersion(req, publicInstallTransport(host))
}

func publicInstallTransport(host string) *http.Transport {
	return &http.Transport{DialTLSContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		if len(addresses) == 0 || !slices.ContainsFunc(addresses, isPublicProbeAddress) {
			return nil, fmt.Errorf("the HTTPS probe requires a public Internet address")
		}
		dialer := &net.Dialer{Timeout: 3 * time.Second}
		for _, addr := range addresses {
			if !isPublicProbeAddress(addr) {
				continue
			}
			connection, err := dialer.DialContext(ctx, network, net.JoinHostPort(addr.String(), "443"))
			if err != nil {
				continue
			}
			secure := tls.Client(connection, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
			if err := secure.HandshakeContext(ctx); err == nil {
				return secure, nil
			}
			_ = secure.Close()
		}
		return nil, fmt.Errorf("could not establish TLS to the public host")
	}}
}

func readInstallVersion(req *http.Request, transport *http.Transport) (api.VersionInfo, error) {
	var info api.VersionInfo
	defer transport.CloseIdleConnections()
	httpClient := http.Client{
		Transport: transport,
		Timeout:   6 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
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
	expected, err := loopbackInstallVersion(ctx, connection.URL)
	if err != nil {
		return fmt.Errorf("identify the selected Kubernetes installation: %w", err)
	}
	origin, err := publicInstallVersion(ctx, p.WorkerOrigin)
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
		info, err := publicInstallVersion(probe, plan.APIURL)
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
