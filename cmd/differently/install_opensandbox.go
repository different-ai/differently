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
	"slices"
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
	// openSandboxSnapshotJob names the job that keeps the push sign-in
	// fresh and its Kubernetes service account; openSandboxPushSecret is
	// the Secret it writes beside the sandboxes.
	openSandboxSnapshotJob = "opensandbox-snapshot-token"
	openSandboxPushSecret  = "opensandbox-snapshot-push"
	// openSandboxTokenImage runs the job: curl and a shell, nothing else.
	openSandboxTokenImage = "docker.io/curlimages/curl:8.11.1"
)

// openSandboxSnapshots is the registry OpenSandbox commits a stopped
// sandbox's disk and its snapshots to. Host is the registry's host, Registry
// the prefix images are stored under, and Account the Google service account
// whose tokens push there.
type openSandboxSnapshots struct {
	Host, Registry, Account string
}

// openSandboxTokenScript writes a registry sign-in that lasts an hour into
// the push Secret. The job's Kubernetes service account is the Google
// account through Workload Identity; it asks for a new token of that account
// on every run, so the Secret never holds one about to expire. Nothing here
// prints a token.
const openSandboxTokenScript = `set -eu
json() { sed -n 's/.*"'"$1"'" *: *"\([^"]*\)".*/\1/p' | head -n 1; }
meta=$(curl -fsS -H 'Metadata-Flavor: Google' http://169.254.169.254/computeMetadata/v1/instance/service-accounts/default/token | tr -d '\n' | json access_token)
[ -n "$meta" ] || { echo "no token from the metadata server: is the service account bound to $ACCOUNT?" >&2; exit 1; }
token=$(curl -fsS -X POST -H "Authorization: Bearer $meta" -H 'Content-Type: application/json' \
  -d '{"scope":["https://www.googleapis.com/auth/cloud-platform"],"lifetime":"3600s"}' \
  "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/$ACCOUNT:generateAccessToken" | tr -d '\n' | json accessToken)
[ -n "$token" ] || { echo "no token for $ACCOUNT" >&2; exit 1; }
auth=$(printf 'oauth2accesstoken:%s' "$token" | base64 | tr -d '\n')
config=$(printf '{"auths":{"%s":{"auth":"%s"}}}' "$HOST" "$auth" | base64 | tr -d '\n')
body=$(printf '{"apiVersion":"v1","kind":"Secret","type":"kubernetes.io/dockerconfigjson","metadata":{"name":"%s","namespace":"%s"},"data":{".dockerconfigjson":"%s"}}' "$SECRET" "$NAMESPACE" "$config")
api=https://kubernetes.default.svc/api/v1/namespaces/$NAMESPACE/secrets
sa=/var/run/secrets/kubernetes.io/serviceaccount
call() { curl -sS -o /dev/null -w '%{http_code}' --cacert $sa/ca.crt -H "Authorization: Bearer $(cat $sa/token)" -H 'Content-Type: application/json' "$@"; }
code=$(printf '%s' "$body" | call -X PUT --data-binary @- "$api/$SECRET")
[ "$code" = 404 ] && code=$(printf '%s' "$body" | call -X POST --data-binary @- "$api")
case "$code" in 200|201) echo "wrote Secret $SECRET" ;; *) echo "the Kubernetes API answered $code" >&2; exit 1 ;; esac
`

// openSandboxSnapshotObjects is what keeps the push Secret fresh: a service
// account that is the Google account, the right to write that one Secret,
// and a job every 15 minutes.
func openSandboxSnapshotObjects(s openSandboxSnapshots) []byte {
	meta := func(name, namespace string) map[string]any {
		return map[string]any{"name": name, "namespace": namespace}
	}
	account := meta(openSandboxSnapshotJob, openSandboxSystem)
	account["annotations"] = map[string]string{"iam.gke.io/gcp-service-account": s.Account}
	env := func(name, value string) map[string]string { return map[string]string{"name": name, "value": value} }
	pod := map[string]any{
		"serviceAccountName": openSandboxSnapshotJob,
		"restartPolicy":      "OnFailure",
		"securityContext":    map[string]any{"runAsNonRoot": true, "runAsUser": 100, "seccompProfile": map[string]string{"type": "RuntimeDefault"}},
		"containers": []map[string]any{{
			"name": "token", "image": openSandboxTokenImage, "command": []string{"sh", "-c", openSandboxTokenScript},
			"env":             []map[string]string{env("ACCOUNT", s.Account), env("HOST", s.Host), env("SECRET", openSandboxPushSecret), env("NAMESPACE", openSandboxSandboxes)},
			"securityContext": map[string]any{"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true, "capabilities": map[string]any{"drop": []string{"ALL"}}},
			"resources":       map[string]any{"requests": map[string]string{"cpu": "10m", "memory": "16Mi"}, "limits": map[string]string{"memory": "64Mi"}},
		}},
	}
	objects := []map[string]any{
		{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": account},
		// create cannot be limited to one name, so the role holds it for
		// Secrets in the sandbox namespace and update for this one only.
		{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role", "metadata": meta(openSandboxSnapshotJob, openSandboxSandboxes),
			"rules": []map[string]any{
				{"apiGroups": []string{""}, "resources": []string{"secrets"}, "verbs": []string{"create"}},
				{"apiGroups": []string{""}, "resources": []string{"secrets"}, "resourceNames": []string{openSandboxPushSecret}, "verbs": []string{"update"}},
			}},
		{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding", "metadata": meta(openSandboxSnapshotJob, openSandboxSandboxes),
			"roleRef":  map[string]string{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": openSandboxSnapshotJob},
			"subjects": []map[string]string{{"kind": "ServiceAccount", "name": openSandboxSnapshotJob, "namespace": openSandboxSystem}}},
		{"apiVersion": "batch/v1", "kind": "CronJob", "metadata": meta(openSandboxSnapshotJob, openSandboxSystem),
			"spec": map[string]any{
				"schedule": "*/15 * * * *", "concurrencyPolicy": "Replace", "successfulJobsHistoryLimit": 1, "failedJobsHistoryLimit": 2,
				"jobTemplate": map[string]any{"spec": map[string]any{"backoffLimit": 4, "activeDeadlineSeconds": 300, "template": map[string]any{"spec": pod}}},
			}},
	}
	raw, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": objects})
	return raw
}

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

func openSandboxControllerValues(s *openSandboxSnapshots) map[string]any {
	snapshot := map[string]any{"imageCommitterImage": openSandboxRelease.ImageCommitter}
	if s != nil {
		// Nodes pull as themselves, so a started sandbox needs no pull Secret.
		snapshot["registry"], snapshot["snapshotPushSecret"] = s.Registry, openSandboxPushSecret
	}
	return map[string]any{"controller": map[string]any{
		"image":     map[string]any{"repository": "docker.io/opensandbox/controller", "tag": openSandboxRelease.Controller},
		"resources": map[string]any{"requests": map[string]string{"cpu": "100m", "memory": "128Mi"}, "limits": map[string]string{"memory": "512Mi"}},
		"snapshot":  snapshot,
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
func openSandboxSteps(kubeContext, charts, key string, snapshots *openSandboxSnapshots) []installStep {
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
	steps := []installStep{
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
	if snapshots == nil {
		return steps
	}
	// The job goes in after the CRDs' chart has made the namespace, and
	// runs once now so the first stop finds a sign-in.
	first := openSandboxSnapshotJob + "-first"
	job := []installStep{
		{Args: kubectl("apply", "-f", "-"), Input: openSandboxSnapshotObjects(*snapshots), Label: "Setting up the sign-in that pushes snapshots to " + snapshots.Registry,
			Show: strings.Join(kubectl("apply", "-f", "-"), " ") + "   # service account, role and CronJob " + openSandboxSnapshotJob + ": a one-hour sign-in to " + snapshots.Host + " as " + snapshots.Account + ", renewed every 15 minutes in Secret " + openSandboxPushSecret},
		{Args: kubectl("-n", openSandboxSystem, "create", "job", first, "--from=cronjob/"+openSandboxSnapshotJob), Label: "Writing the first sign-in",
			Unless: kubectl("-n", openSandboxSystem, "get", "job", first, "--ignore-not-found", "-o", "name")},
		{Args: kubectl("-n", openSandboxSystem, "wait", "--for=condition=complete", "job/"+first, "--timeout=300s"), Label: "Waiting for the first sign-in"},
	}
	return slices.Concat(steps[:2], job, steps[2:])
}

// openSandboxReview is what the person sees before running the step.
func openSandboxReview(kubeContext string, snapshots *openSandboxSnapshots) [][]string {
	var review [][]string
	for _, step := range openSandboxSteps(kubeContext, "<embedded OpenSandbox "+openSandboxRelease.Version+" charts>", "", snapshots) {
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
func extractOpenSandboxCharts(snapshots *openSandboxSnapshots) (string, error) {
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
	for file, values := range map[string]map[string]any{"controller-values.yaml": openSandboxControllerValues(snapshots), "server-values.yaml": openSandboxServerValues()} {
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
func installOpenSandbox(ctx context.Context, kubeContext string, snapshots *openSandboxSnapshots, progress func(string)) error {
	charts, err := extractOpenSandboxCharts(snapshots)
	if err != nil {
		return err
	}
	defer os.RemoveAll(charts)
	key := id.Secret(40)
	for _, step := range openSandboxSteps(kubeContext, charts, key, snapshots) {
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
				if slices.Contains(step.Unless, "secret") {
					progress("Reusing the existing " + openSandboxKeySecret + " Secret")
				}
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
				action := infraOpenSandboxAction(kubeContext, nil)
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
				if err := installOpenSandbox(run, kubeContext, nil, progress); err != nil {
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
