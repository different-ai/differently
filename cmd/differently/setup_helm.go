package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

const helmSetupLimit = 64 << 10

var helmSetupName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func isClusterService(host string) bool {
	service, suffix := strings.CutSuffix(host, ".svc.cluster.local")
	if !suffix {
		service, suffix = strings.CutSuffix(host, ".svc")
	}
	name, namespace, separator := strings.Cut(service, ".")
	return suffix && separator && helmSetupName.MatchString(name) && helmSetupName.MatchString(namespace)
}

var helmImage = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:-]*(?:@sha256:[0-9a-f]{64})?$`)

var helmSecretKey = regexp.MustCompile(`^[A-Za-z0-9._-]{1,253}$`)

type helmPoolInput struct {
	Name           string   `json:"name"`
	Region         string   `json:"region"`
	APIURL         string   `json:"apiURL"`
	SecretName     string   `json:"secretName"`
	SecretKey      string   `json:"secretKey"`
	Image          string   `json:"image"`
	PortOverTunnel bool     `json:"portOverTunnel"`
	SignedURLs     bool     `json:"signedURLs"`
	Egress         []string `json:"egressAllow"`
}

type helmSetupInput struct {
	DataClaim string          `json:"dataClaim"`
	Template  string          `json:"template"`
	Pools     []helmPoolInput `json:"pools"`
}

// helmValues emits an explicitly configured Kubernetes-container profile. Runtime
// releases and Kubernetes Secrets must already exist in the selected cluster.
func helmValues(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, helmSetupLimit+1))
	if err != nil || len(body) > helmSetupLimit {
		return nil, errors.New("could not read the Helm setup input or it exceeds 64 KiB")
	}
	var input helmSetupInput
	if err := yaml.UnmarshalStrict(body, &input); err != nil {
		return nil, errors.New("invalid Helm setup YAML or unknown field; use the documented input")
	}
	if !helmSetupName.MatchString(input.DataClaim) || !helmSetupName.MatchString(input.Template) || len(input.Pools) == 0 {
		return nil, errors.New("provide a lowercase dataClaim, template name and at least one pool")
	}
	pools := make([]map[string]any, 0, len(input.Pools))
	env := make([]map[string]any, 0, len(input.Pools))
	images := make(map[string]string)
	for i, pool := range input.Pools {
		endpoint, err := url.Parse(pool.APIURL)
		if !helmSetupName.MatchString(pool.Name) || !helmSetupName.MatchString(pool.SecretName) ||
			!helmSecretKey.MatchString(pool.SecretKey) || !helmImage.MatchString(pool.Image) || !helmSetupName.MatchString(pool.Region) || images[pool.Name] != "" {
			return nil, fmt.Errorf("pool %d needs a unique name, region, Secret name and key, and an OCI image", i+1)
		}
		if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" ||
			endpoint.Fragment != "" || endpoint.ForceQuery || endpoint.Path != "/v1" ||
			(endpoint.Scheme != "https" && endpoint.Scheme != "http") {
			return nil, fmt.Errorf("pool %d needs a lifecycle URL ending in /v1 without credentials, a query or a fragment", i+1)
		}
		if endpoint.Scheme == "http" {
			// The demo and cluster-local Deployments use kube-local HTTP.
			host := endpoint.Hostname()
			if !isClusterService(host) {
				return nil, fmt.Errorf("pool %d needs HTTPS for a lifecycle URL outside Kubernetes service DNS", i+1)
			}
		}
		config := map[string]string{"apiURL": pool.APIURL, "runtime": "kubernetes", "isolation": "container",
			"lineEndings": "kept", "features": "exec,exec.stream,files", "egress": "none"}
		if pool.PortOverTunnel && !pool.SignedURLs {
			return nil, fmt.Errorf("pool %d needs signedURLs for portOverTunnel", i+1)
		}
		if pool.SignedURLs {
			config["ports"] = "signed"
			config["portURLSeconds"] = "900"
			if pool.PortOverTunnel {
				config["portScheme"] = "http"
			}
		}
		if len(pool.Egress) != 0 {
			for _, host := range pool.Egress {
				if len(host) > 253 {
					return nil, fmt.Errorf("pool %d egressAllow needs lowercase hostnames", i+1)
				}
				for _, label := range strings.Split(host, ".") {
					if !helmSetupName.MatchString(label) {
						return nil, fmt.Errorf("pool %d egressAllow needs lowercase hostnames", i+1)
					}
				}
			}
			config["egress"] = "allowlist"
			config["egressAllow"] = strings.Join(pool.Egress, ",")
		}
		variable := fmt.Sprintf("DIFFERENTLY_POOL_%d_KEY", i+1)
		pools = append(pools, map[string]any{"name": pool.Name, "adapter": "opensandbox", "trust": "private",
			"region": pool.Region, "config": config, "credentials": map[string]string{"env": variable}})
		env = append(env, map[string]any{"name": variable, "valueFrom": map[string]any{
			"secretKeyRef": map[string]string{"name": pool.SecretName, "key": pool.SecretKey}}})
		images[pool.Name] = pool.Image
	}
	return yaml.Marshal(map[string]any{
		"opensandbox": map[string]bool{"enabled": false},
		"server":      map[string]any{"replicas": 1, "dataClaim": input.DataClaim, "extraEnv": env},
		"config": map[string]any{
			"store":     map[string]string{"driver": "sqlite"},
			"defaults":  map[string]string{"template": input.Template},
			"policy":    map[string]string{"external": "never"},
			"pools":     pools,
			"templates": []any{map[string]any{"name": input.Template, "images": images}},
		},
	})
}

func helmValuesCmd() *cobra.Command {
	return &cobra.Command{
		Use: "helm-values FILE", Short: "Generate Helm values for private OpenSandbox pools",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var input io.Reader = cmd.InOrStdin()
			if args[0] != "-" {
				file, err := os.Open(args[0])
				if err != nil {
					return err
				}
				defer file.Close()
				input = file
			}
			values, err := helmValues(input)
			if err != nil {
				return err
			}
			_, err = cmd.OutOrStdout().Write(values)
			return err
		},
	}
}

func downloadHelmValues(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Content-Type") != "application/yaml" {
		http.Error(w, "Send Helm setup YAML as application/yaml.", http.StatusUnsupportedMediaType)
		return
	}
	values, err := helmValues(r.Body)
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("Content-Disposition", `attachment; filename="differently-values.yaml"`)
	_, _ = w.Write(values)
}
