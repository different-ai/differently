package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/gateway"
	"github.com/different-ai/differently/pkg/api"
)

var cloudflareAccount = regexp.MustCompile("^[0-9a-f]{32}$")
var cloudflareService = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
var workerName = regexp.MustCompile("^[a-z][a-z0-9-]{0,62}$")

type gatewayDeployOptions struct {
	account, domain, zone, name, controlOrigin, controlService string
	poolServices                                               map[string]string
}

type vpcService struct {
	Binding   string `json:"binding"`
	ServiceID string `json:"service_id"`
}

func (o gatewayDeployOptions) config() ([]byte, error) {
	if !cloudflareAccount.MatchString(o.account) || !gateway.ValidDomain(o.domain) ||
		!gateway.ValidDomain(o.zone) || !strings.HasSuffix(o.domain, "."+o.zone) && o.domain != o.zone ||
		!workerName.MatchString(o.name) {
		return nil, fmt.Errorf("provide a valid account ID, Worker name, sandbox domain and parent Cloudflare zone")
	}
	u, err := url.Parse(o.controlOrigin)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") || (u.Scheme != "https" && (u.Scheme != "http" || o.controlService == "")) {
		return nil, fmt.Errorf("control origin must be an HTTPS origin, or an HTTP origin with a private control service")
	}
	services := []vpcService{}
	if o.controlService != "" {
		if !cloudflareService.MatchString(o.controlService) {
			return nil, fmt.Errorf("control service must be a Cloudflare VPC service ID")
		}
		services = append(services, vpcService{"CONTROL_PLANE", o.controlService})
	}
	if len(o.poolServices) == 0 {
		return nil, fmt.Errorf("provide at least one --pool-service pool=service-id binding")
	}
	pools := make([]string, 0, len(o.poolServices))
	for pool := range o.poolServices {
		pools = append(pools, pool)
	}
	sort.Strings(pools)
	bindings := make(map[string]string, len(pools))
	for i, pool := range pools {
		if pool == "" || !cloudflareService.MatchString(o.poolServices[pool]) {
			return nil, fmt.Errorf("each pool service must map a pool name to a Cloudflare VPC service ID")
		}
		binding := fmt.Sprintf("RUNTIME_%d", i)
		services = append(services, vpcService{binding, o.poolServices[pool]})
		bindings[pool] = binding
	}
	return json.MarshalIndent(map[string]any{
		"name": o.name, "main": "worker.mjs", "account_id": o.account,
		"compatibility_date": "2026-09-16", "workers_dev": false, "preview_urls": false,
		"observability": map[string]bool{"enabled": false},
		"routes":        []map[string]string{{"pattern": "https://*." + o.domain + "/*", "zone_name": o.zone}},
		"vars":          map[string]any{"SANDBOX_DOMAIN": o.domain, "CONTROL_ORIGIN": o.controlOrigin, "POOL_BINDINGS": bindings},
		"vpc_services":  services,
	}, "", "  ")
}

func gatewayCmd() *cobra.Command {
	root := &cobra.Command{Use: "gateway", Short: "Manage the hosted sandbox browser gateway"}
	var opts gatewayDeployOptions
	var apply, login, dryRun bool
	var exportDir string
	cmd := &cobra.Command{
		Use: "deploy", Args: cobra.NoArgs, Short: "Plan or deploy the Cloudflare Worker with Wrangler",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.account == "" {
				opts.account = os.Getenv("CLOUDFLARE_ACCOUNT_ID")
			}
			config, err := opts.config()
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), string(config))
			if exportDir != "" {
				if err := os.Mkdir(exportDir, 0o700); err != nil {
					return fmt.Errorf("create gateway bundle directory: %w", err)
				}
				if err := writeGatewayBundle(exportDir, config); err != nil {
					// Only these paths in the freshly created directory belong to us.
					_ = os.Remove(filepath.Join(exportDir, "wrangler.json"))
					_ = os.Remove(filepath.Join(exportDir, "worker.mjs"))
					_ = os.Remove(exportDir)
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "Wrote Worker and configuration to", exportDir)
				return nil
			}
			if !apply && !dryRun {
				fmt.Fprintln(cmd.OutOrStdout(), "Plan only. Use --apply to deploy this Worker and its wildcard route.")
				return nil
			}
			return runWrangler(cmd, config, apply, login, dryRun)
		},
	}
	f := cmd.Flags()
	f.StringVar(&opts.account, "account", "", "Cloudflare account ID (or CLOUDFLARE_ACCOUNT_ID)")
	f.StringVar(&opts.domain, "domain", "", "Sandbox domain below which each port gets a hostname")
	f.StringVar(&opts.zone, "zone", "", "Cloudflare zone hosting the wildcard route")
	f.StringVar(&opts.name, "name", "differently-sandbox-gateway", "Worker name reserved for this gateway")
	f.StringVar(&opts.controlOrigin, "control-origin", "", "Differently control-plane origin as seen by the Worker")
	f.StringVar(&opts.controlService, "control-service", "", "Existing Cloudflare VPC service ID for a private control plane")
	f.StringToStringVar(&opts.poolServices, "pool-service", nil, "Existing VPC service bindings as pool=service-id (repeatable)")
	f.BoolVar(&apply, "apply", false, "Apply the displayed plan with Wrangler")
	f.BoolVar(&login, "login", false, "Run interactive Wrangler login before deployment")
	f.BoolVar(&dryRun, "dry-run", false, "Compile with Wrangler without uploading a Worker")
	f.StringVar(&exportDir, "export-dir", "", "Write a credential-free Worker project to a new directory")
	cmd.MarkFlagsMutuallyExclusive("apply", "dry-run", "export-dir")
	root.AddCommand(cmd)
	return root
}

func writeGatewayBundle(dir string, config []byte) error {
	for name, content := range map[string][]byte{"wrangler.json": config, "worker.mjs": gateway.Worker} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func runWrangler(cmd *cobra.Command, config []byte, apply, login, dryRun bool) error {
	var credential string
	if apply {
		credential = os.Getenv("DIFFERENTLY_GATEWAY_CREDENTIAL")
		if len(credential) < 32 || strings.HasPrefix(credential, "dly_") || strings.TrimSpace(credential) != credential {
			return fmt.Errorf("set DIFFERENTLY_GATEWAY_CREDENTIAL to the same dedicated random secret as the control plane (at least 32 characters)")
		}
	}
	wrangler, err := exec.LookPath("wrangler")
	if err != nil {
		return fmt.Errorf("install Wrangler and make it available on PATH: %w", err)
	}
	dir, err := os.MkdirTemp("", "differently-gateway-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := writeGatewayBundle(dir, config); err != nil {
		return err
	}
	run := func(args ...string) error {
		child := exec.CommandContext(cmd.Context(), wrangler, args...)
		child.Dir = dir
		child.Stdin, child.Stdout, child.Stderr = cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
		for _, env := range os.Environ() {
			if !strings.HasPrefix(env, "DIFFERENTLY_GATEWAY_CREDENTIAL=") && !strings.HasPrefix(env, "CLOUDFLARE_ACCOUNT_ID=") {
				child.Env = append(child.Env, env)
			}
		}
		return child.Run()
	}
	if login && apply {
		if err := run("login"); err != nil {
			return fmt.Errorf("Wrangler login: %w", err)
		}
	}
	args := []string{"deploy", "--config", "wrangler.json"}
	if dryRun {
		args = append(args, "--dry-run")
	} else {
		secrets, _ := json.Marshal(map[string]string{"ROUTE_CREDENTIAL": credential})
		if err := os.WriteFile(filepath.Join(dir, "secrets.json"), secrets, 0o600); err != nil {
			return err
		}
		args = append(args, "--secrets-file", "secrets.json")
	}
	if err := run(args...); err != nil {
		return fmt.Errorf("Wrangler deploy: %w", err)
	}
	return nil
}

func sandboxPortCmd() *cobra.Command {
	var mode string
	var ttl int
	var revoke bool
	cmd := &cobra.Command{
		Use: "port ID PORT", Args: cobra.ExactArgs(2), Short: "Expose a service port or revoke its gateway URL",
		RunE: func(cmd *cobra.Command, args []string) error {
			port, err := strconv.Atoi(args[1])
			if err != nil || port < 1 || port > 65535 {
				return fmt.Errorf("port must be 1-65535")
			}
			if revoke {
				return cli().RevokePort(ctx(), args[0], port)
			}
			out, err := cli().ExposePortWithOptions(ctx(), args[0], api.PortRequest{Port: port, Mode: mode, TTLSeconds: ttl})
			if err != nil {
				return err
			}
			if flagOutput == "json" {
				return printJSON(out)
			}
			if out.ExpiresAt != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "Pool %s · expiring %s access · expires %s\n", out.Pool, out.Mode, out.ExpiresAt.Format(time.RFC3339))
			} else if out.Mode != "" && out.Pool != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "Pool %s · %s access\n", out.Pool, out.Mode)
			}
			fmt.Fprintln(cmd.OutOrStdout(), out.URL)
			return nil
		},
	}
	cmd.Flags().StringVar(&mode, "mode", "", "Access mode (gateway or native)")
	cmd.Flags().IntVar(&ttl, "ttl", 0, "Gateway grant lifetime in seconds (default 900)")
	cmd.Flags().BoolVar(&revoke, "revoke", false, "Revoke the gateway grant")
	cmd.MarkFlagsMutuallyExclusive("revoke", "mode")
	cmd.MarkFlagsMutuallyExclusive("revoke", "ttl")
	return cmd
}
