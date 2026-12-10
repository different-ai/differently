package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/different-ai/differently/deploy/opensandbox"
	"github.com/different-ai/differently/internal/id"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

// The OpenSandbox release the Install OpenSandbox step installs: the charts
// vendored in deploy/opensandbox at commit
// 62a64f0b48cdd6b410f36e53c74dc7559c87719a, with the image digests from the
// release's BOM (1.2.0.yaml on its GitHub release), pulled from Docker Hub.
var openSandboxRelease = struct {
	Version, Server, Controller, Execd, Egress, ImageCommitter string
}{
	Version:        "1.2.0",
	Server:         "release-1.2.0@sha256:25bebdcf1cf7724eb923faecbdbbf82d4038c6ab35c736151574726d14006f30",
	Controller:     "release-1.2.0@sha256:7701db7eacda4c3533a961e0451f6ce067535d8ce46f15765a04dcf0ffa6e2c6",
	Execd:          "docker.io/opensandbox/execd:release-1.2.0@sha256:c75836c46ef4302afccec182d5d7339eb2f905f51e3d73b7aa17bb76c832526c",
	Egress:         "docker.io/opensandbox/egress:release-1.2.0@sha256:a3d30246e557525f3fa44d16226258268cea175532e652822bd1eb4e83e0f54d",
	ImageCommitter: "docker.io/opensandbox/image-committer:release-1.2.0@sha256:5320733579d1cb56322b345927b2c48a8b73f4a6ab32e22d203cc0bcf33ff0f9",
}

const (
	openSandboxSystem     = "opensandbox-system"
	openSandboxSandboxes  = "opensandbox"
	openSandboxKeySecret  = "opensandbox-api-key"
	openSandboxDefaultURL = "http://opensandbox-server.opensandbox-system.svc/v1"
)

// installStep is one command of a setup step. Input goes to its standard
// input and is never shown; Show replaces the arguments in what the person
// reviews when the command reads Input.
type installStep struct {
	Args  []string
	Input []byte
	Show  string
	Label string
	// Unless names a kubectl query: when it prints anything, the step is
	// skipped (an existing Secret is reused, never replaced).
	Unless []string
}

func openSandboxControllerValues() map[string]any {
	return map[string]any{"controller": map[string]any{
		"image":     map[string]any{"repository": "docker.io/opensandbox/controller", "tag": openSandboxRelease.Controller},
		"resources": map[string]any{"requests": map[string]string{"cpu": "100m", "memory": "128Mi"}, "limits": map[string]string{"memory": "512Mi"}},
		"snapshot":  map[string]any{"imageCommitterImage": openSandboxRelease.ImageCommitter},
	}}
}

func openSandboxServerValues() map[string]any {
	config := strings.Join([]string{
		"[server]", `host = "0.0.0.0"`, "port = 80", "max_sandbox_timeout_seconds = 86400", "",
		"[log]", `level = "INFO"`, "",
		"[runtime]", `type = "kubernetes"`, `execd_image = "` + openSandboxRelease.Execd + `"`, "",
		"[kubernetes]", `kubeconfig_path = ""`, `namespace = "` + openSandboxSandboxes + `"`,
		"informer_resync_seconds = 300", "informer_watch_timeout_seconds = 60",
		`workload_provider = "batchsandbox"`, `batchsandbox_template_file = "/etc/opensandbox/example.batchsandbox-template.yaml"`, "",
		"[egress]", `image = "` + openSandboxRelease.Egress + `"`, `mode = "dns+nft"`, "",
	}, "\n")
	return map[string]any{
		"server": map[string]any{
			"image":     map[string]any{"repository": "docker.io/opensandbox/server", "tag": openSandboxRelease.Server},
			"resources": map[string]any{"requests": map[string]string{"cpu": "100m", "memory": "512Mi"}, "limits": map[string]string{"memory": "1536Mi"}},
			// The key stays in a Secret; the server reads this variable in
			// place of api_key in config.toml.
			"env": []map[string]any{{"name": "OPENSANDBOX_SERVER_API_KEY",
				"valueFrom": map[string]any{"secretKeyRef": map[string]string{"name": openSandboxKeySecret, "key": "api-key"}}}},
		},
		"configToml": config,
	}
}

// openSandboxSteps is the whole Install OpenSandbox sequence for one
// Kubernetes context. charts is the directory holding the extracted charts
// and the two values files; key is the server API key to store if the
// cluster has none yet.
func openSandboxSteps(kubeContext, charts, key string) []installStep {
	namespace, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]string{"name": openSandboxSandboxes}})
	secret, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": map[string]string{"name": openSandboxKeySecret, "namespace": openSandboxSystem},
		"data":     map[string]string{"api-key": base64.StdEncoding.EncodeToString([]byte(key))}})
	kubectl := func(args ...string) []string { return append([]string{"kubectl", "--context", kubeContext}, args...) }
	release := func(name, chart, namespace string, values ...string) []string {
		args := []string{"helm", "upgrade", "--install", name, filepath.Join(charts, chart), "--kube-context", kubeContext,
			"--namespace", namespace, "--wait", "--timeout", "8m"}
		for _, file := range values {
			args = append(args, "--values", filepath.Join(charts, file))
		}
		return args
	}
	return []installStep{
		{Args: kubectl("apply", "-f", "-"), Input: namespace, Label: "Creating namespace " + openSandboxSandboxes + " for sandboxes",
			Show: strings.Join(kubectl("apply", "-f", "-"), " ") + "   # namespace " + openSandboxSandboxes + " for sandboxes"},
		// base installs the CRDs and creates opensandbox-system itself; it
		// refuses to install into a namespace someone else created.
		{Args: release("base", "base", "default"), Label: "Installing OpenSandbox CRDs (chart base)"},
		{Args: kubectl("-n", openSandboxSystem, "create", "-f", "-"), Input: secret, Label: "Storing a generated OpenSandbox API key in Secret " + openSandboxKeySecret,
			Unless: kubectl("-n", openSandboxSystem, "get", "secret", openSandboxKeySecret, "--ignore-not-found", "-o", "name"),
			Show:   strings.Join(kubectl("-n", openSandboxSystem, "create", "-f", "-"), " ") + "   # Secret " + openSandboxKeySecret + " with a generated api-key, unless it exists"},
		{Args: release("opensandbox-controller", "controller", openSandboxSystem, "controller-values.yaml"), Label: "Installing the OpenSandbox controller"},
		{Args: release("opensandbox-server", "server", openSandboxSystem, "server-values.yaml"), Label: "Installing the OpenSandbox server"},
		{Args: kubectl("-n", openSandboxSystem, "rollout", "status", "deployment/opensandbox-server", "--timeout=180s"), Label: "Waiting for the OpenSandbox server"},
	}
}

// openSandboxReview is what the person sees before running the step.
func openSandboxReview(kubeContext string) [][]string {
	var review [][]string
	for _, step := range openSandboxSteps(kubeContext, "<embedded OpenSandbox "+openSandboxRelease.Version+" charts>", "") {
		if step.Show != "" {
			review = append(review, []string{step.Show})
			continue
		}
		review = append(review, step.Args)
	}
	return review
}

// extractOpenSandboxCharts writes the embedded charts and the values files
// to a new private directory.
func extractOpenSandboxCharts() (string, error) {
	dir, err := os.MkdirTemp("", "differently-opensandbox-")
	if err != nil {
		return "", err
	}
	err = fs.WalkDir(opensandbox.Files, "charts", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dir, strings.TrimPrefix(name, "charts"))
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		raw, err := opensandbox.Files.ReadFile(name)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o600)
	})
	for file, values := range map[string]map[string]any{"controller-values.yaml": openSandboxControllerValues(), "server-values.yaml": openSandboxServerValues()} {
		if err != nil {
			break
		}
		var raw []byte
		if raw, err = yaml.Marshal(values); err == nil {
			err = os.WriteFile(filepath.Join(dir, file), raw, 0o600)
		}
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// installOpenSandbox runs the Install OpenSandbox step against one context.
func installOpenSandbox(ctx context.Context, kubeContext string, progress func(string)) error {
	charts, err := extractOpenSandboxCharts()
	if err != nil {
		return err
	}
	defer os.RemoveAll(charts)
	key := id.Secret(40)
	for _, step := range openSandboxSteps(kubeContext, charts, key) {
		tool, ok := installFixTools[step.Args[0]]
		if !ok {
			return fmt.Errorf("setup steps cannot run %s", step.Args[0])
		}
		if len(step.Unless) > 0 {
			found, err := installExec(ctx, "check "+openSandboxKeySecret, nil, installFixTools[step.Unless[0]], step.Unless[1:]...)
			if err != nil {
				return err
			}
			if len(bytes.TrimSpace(found)) > 0 {
				progress("Reusing the existing " + openSandboxKeySecret + " Secret")
				continue
			}
		}
		label := step.Label
		progress(label)
		if _, err := installExec(ctx, label, step.Input, tool, step.Args[1:]...); err != nil {
			return err
		}
	}
	return nil
}

// openSandboxKey reads the API key of an OpenSandbox server the wizard
// installed, so deploy can store it in the plan's runtime Secret.
func openSandboxKey(ctx context.Context, kubeContext string) (string, error) {
	raw, err := installExec(ctx, "read the OpenSandbox API key", nil, "kubectl", "--context", kubeContext, "-n", openSandboxSystem,
		"get", "secret", openSandboxKeySecret, "--ignore-not-found", "-o", "jsonpath={.data.api-key}")
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return "", err
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		return "", fmt.Errorf("the %s Secret is unreadable", openSandboxKeySecret)
	}
	return string(key), nil
}

// openSandboxWhere says where an installed runtime answers and where its
// key is kept, never the key itself.
func openSandboxWhere(kubeContext, keyNamespace string) string {
	where := "OpenSandbox " + openSandboxRelease.Version + " runs on " + kubeContext + ": its API is " + openSandboxDefaultURL +
		" inside the cluster, sandboxes run in namespace " + openSandboxSandboxes + ", and its API key is in Secret " + openSandboxKeySecret +
		" (namespace " + openSandboxSystem + ", key api-key)."
	if keyNamespace == "" {
		return where + " Differently's chart needs that key in its own namespace: run this again with --key-namespace NAMESPACE, then install the chart there with opensandbox.existingSecret=" +
			openSandboxKeySecret + " and opensandbox.lineEndings=kept."
	}
	return where + " Namespace " + keyNamespace + " holds the same key in a Secret of the same name: install Differently's chart there with opensandbox.existingSecret=" +
		openSandboxKeySecret + " and opensandbox.lineEndings=kept."
}

// openSandboxShareKey copies the runtime's API key into the namespace
// Differently's chart is installed in, as a Secret of the same name. The
// key travels on standard input and is never printed. A Secret that is
// already there is left as it is.
func openSandboxShareKey(ctx context.Context, kubeContext, namespace string, progress func(string)) error {
	key, err := openSandboxKey(ctx, kubeContext)
	if err != nil {
		return err
	}
	if key == "" {
		return fmt.Errorf("the OpenSandbox server on %s was not installed by Differently: Secret %s is not in namespace %s. Store its API key yourself: kubectl --context %s -n %s create secret generic %s --from-file=api-key=FILE",
			kubeContext, openSandboxKeySecret, openSandboxSystem, kubeContext, namespace, openSandboxKeySecret)
	}
	kubectl := func(step string, input []byte, args ...string) ([]byte, error) {
		return installExec(ctx, step, input, "kubectl", append([]string{"--context", kubeContext}, args...)...)
	}
	object, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]string{"name": namespace}})
	if _, err := kubectl("apply namespace "+namespace, object, "apply", "-f", "-"); err != nil {
		return err
	}
	found, err := kubectl("check "+openSandboxKeySecret, nil, "-n", namespace, "get", "secret", openSandboxKeySecret, "--ignore-not-found", "-o", "name")
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(found)) > 0 {
		progress("Namespace " + namespace + " already has Secret " + openSandboxKeySecret + ": left as it is")
		return nil
	}
	progress("Copying the OpenSandbox API key into Secret " + openSandboxKeySecret + " in namespace " + namespace)
	secret, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": map[string]string{"name": openSandboxKeySecret, "namespace": namespace},
		"data":     map[string]string{"api-key": base64.StdEncoding.EncodeToString([]byte(key))}})
	_, err = kubectl("create secret "+openSandboxKeySecret, secret, "-n", namespace, "create", "-f", "-")
	return err
}

// openSandboxCmd installs the same OpenSandbox runtime on a cluster named
// by its kubectl context: one Differently did not create, or a local one.
func openSandboxCmd() *cobra.Command {
	var kubeContext, keyNamespace string
	var yes bool
	cmd := &cobra.Command{Use: "opensandbox", Short: "Show or install the OpenSandbox sandbox runtime on one kubectl context", Args: cobra.NoArgs,
		Long: `differently cloud apply installs OpenSandbox on every cluster of a setup
file that has runtime.opensandbox. This command does the same on a cluster
named by its kubectl context: one you created yourself, or a local one
(kind, minikube, k3s).

It installs OpenSandbox ` + openSandboxRelease.Version + `'s Kubernetes runtime from charts built into this
command line: the CRDs, the controller and the API server in namespace
` + openSandboxSystem + `, sandboxes in namespace ` + openSandboxSandboxes + `, images from Docker Hub
pinned by digest, and a generated API key kept in Secret ` + openSandboxKeySecret + `.
Sandboxes are containers that share the node's kernel. It creates no load
balancer and no cloud resource. Without --yes it reports whether the runtime
is there and prints the steps. A cluster that already has the server is left
as it is.

Differently's server reads the runtime's API key from a Secret in its own
namespace. With --key-namespace the key is copied there as Secret
` + openSandboxKeySecret + `, on a cluster this command or differently cloud apply
installed the runtime on. The key is never printed, and a Secret that is
already there is left as it is.`,
		Example: `  differently cloud opensandbox --context kind-dev
  differently cloud opensandbox --context kind-dev --key-namespace differently --yes
  helm install dly deploy/helm/differently -n differently \
    --set opensandbox.existingSecret=` + openSandboxKeySecret + ` --set opensandbox.lineEndings=kept`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if kubeContext == "" || strings.HasPrefix(kubeContext, "-") {
				return errors.New("name the cluster with --context, as kubectl config get-contexts lists it")
			}
			if keyNamespace != "" && (!helmSetupName.MatchString(keyNamespace) || keyNamespace == openSandboxSystem) {
				return errors.New("--key-namespace names the namespace Differently's chart is installed in, in lowercase letters, digits and hyphens")
			}
			out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
			progress := func(step string) { fmt.Fprintln(errOut, step) }
			present, err := infraOpenSandboxPresent(cmd.Context(), kubeContext)
			if err != nil {
				return fmt.Errorf("could not read %s: %s", kubeContext, toolProblem(err))
			}
			run, cancel := context.WithTimeout(cmd.Context(), 20*time.Minute)
			defer cancel()
			if !present {
				action := infraOpenSandboxAction(kubeContext)
				fmt.Fprintf(out, "+ %s\n", action.Description)
				for _, c := range action.Commands {
					fmt.Fprintf(out, "    %s\n", strings.Join(c, " "))
				}
				if keyNamespace != "" {
					fmt.Fprintf(out, "+ Copy its API key into Secret %s in namespace %s (created when missing)\n", openSandboxKeySecret, keyNamespace)
				}
				if !yes {
					// Exit 3: nothing was installed, which a script must not
					// take for done.
					return notApplied(errors.New("nothing was installed: review the steps above, then run again with --yes"))
				}
				if err := installOpenSandbox(run, kubeContext, progress); err != nil {
					return err
				}
			}
			if keyNamespace != "" {
				if !yes {
					fmt.Fprintf(out, "+ Copy the OpenSandbox API key into Secret %s in namespace %s (created when missing), unless the Secret is there\n", openSandboxKeySecret, keyNamespace)
					return notApplied(errors.New("nothing was copied: run again with --yes"))
				}
				if err := openSandboxShareKey(run, kubeContext, keyNamespace, progress); err != nil {
					return err
				}
			}
			fmt.Fprintln(out, openSandboxWhere(kubeContext, keyNamespace))
			return nil
		}}
	cmd.Flags().StringVar(&kubeContext, "context", "", "the kubectl context of the cluster")
	cmd.Flags().StringVar(&keyNamespace, "key-namespace", "", "also copy the runtime's API key into this namespace, where Differently's chart is installed")
	cmd.Flags().BoolVar(&yes, "yes", false, "run the listed steps")
	return cmd
}
