package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/version"
)

// The updater in the cluster for a stack with managed needs: apply gives its
// service account an identity on the target's cloud through the cloud's own
// workload identity, and the pod updates the stack within what a person
// applied, without the tool and without changing the needs.

type identityCase struct {
	cloud   string
	target  string
	cluster string
	// product names the cloud's workload identity, created is a line diff
	// shows for the identity, and removed one it shows when it goes.
	product, created, removed string
	// planned are words the identity's files hold.
	planned []string
	// annotations are what the service account carries, label what the
	// pod carries.
	annotations map[string]string
	label       string
	// stateRead is the CLI call the pod reads the needs' state with.
	stateRead string
}

func identityCases() []identityCase {
	return []identityCase{
		{
			// A cluster made some other way: the CLI says it has the Pod
			// Identity agent.
			cloud:   "aws",
			target:  `{cloud: aws, account: "123456789012", location: eu-west-1, profile: acme-admin}`,
			product: "EKS Pod Identity", created: "updater: + aws_iam_role acme-prod-notes-updater", removed: "updater: - aws_iam_role acme-prod-notes-updater",
			planned: []string{`"pods.eks.amazonaws.com"`, `cluster_name    = "differently"`, `namespace       = "notes"`, `service_account = "notes-updater"`,
				`arn:aws:rds:eu-west-1:123456789012:db:acme-prod-notes-database`, `stacks/notes/needs.tfstate`},
			annotations: map[string]string{},
			stateRead:   "aws s3 cp s3://differently-acme-prod-123456789012-state/stacks/notes/needs.tfstate -",
		},
		{
			cloud:   "gcp",
			target:  `{cloud: gcp, account: acme-prod-1234, location: europe-west1}`,
			cluster: `{"cluster":{"value":{"name":"differently","location":"europe-west1","workload_pool":"acme-prod-1234.svc.id.goog"}},"network":{"value":{"network":"projects/acme-prod-1234/global/networks/differently","subnetwork":"projects/acme-prod-1234/regions/europe-west1/subnetworks/differently","region":"europe-west1"}}}`,
			product: "Workload Identity Federation for GKE", created: "updater: + google_service_account dfy-updater-", removed: "updater: - google_service_account dfy-updater-",
			planned:     []string{`serviceAccount:acme-prod-1234.svc.id.goog[notes/notes-updater]`, `roles/iam.workloadIdentityUser`, `cloudsql.backupRuns.create`},
			annotations: map[string]string{"iam.gke.io/gcp-service-account": "@acme-prod-1234.iam.gserviceaccount.com"},
			stateRead:   "gcloud storage cat gs://",
		},
		{
			cloud:  "azure",
			target: `{cloud: azure, account: 3f2a0000-0000-4000-8000-000000000001, location: westeurope, resourceGroup: acme-prod, tenant: 7e2a0000-0000-4000-8000-0000000000aa}`,
			cluster: `{"cluster":{"value":{"name":"differently","resource_group":"acme-prod","oidc_issuer_url":"https://westeurope.oic.prod-aks.azure.com/7e2a/1b2c/"}},"network":{"value":{` +
				`"network_id":"/subscriptions/3f2a0000-0000-4000-8000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently",` +
				`"nodes_subnet_id":"/subscriptions/3f2a0000-0000-4000-8000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/nodes",` +
				`"private_endpoint_subnet_id":"/subscriptions/3f2a0000-0000-4000-8000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/endpoints",` +
				`"private_dns_zones":{"privatelink.mysql.database.azure.com":"/subscriptions/3f2a0000-0000-4000-8000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Network/privateDnsZones/privatelink.mysql.database.azure.com"}}}}`,
			product: "Microsoft Entra Workload ID", created: "updater: + azurerm_user_assigned_identity acme-prod-notes-updater", removed: "updater: - azurerm_user_assigned_identity acme-prod-notes-updater",
			planned: []string{`"https://westeurope.oic.prod-aks.azure.com/7e2a/1b2c/"`, `system:serviceaccount:notes:notes-updater`, `api://AzureADTokenExchange`, `Key Vault Secrets User`},
			annotations: map[string]string{"azure.workload.identity/client-id": "5a1d0c2e-0000-4000-8000-00000000c11e",
				"azure.workload.identity/tenant-id": "7e2a0000-0000-4000-8000-0000000000aa"},
			label:     `"azure.workload.identity/use":"true"`,
			stateRead: "az storage blob download",
		},
	}
}

func managedUpdaterFile(target, block string) string {
	return "version: 2\ninstallation: acme\ntargets:\n  prod: " + target + "\nstacks:\n  notes:\n    target: prod\n    release: " + testRef +
		"\n    version: \"^1.4.0\"\n    profile: small\n    inputs: {address: notes.acme.com}\n" + block
}

// releaseBuild makes this CLI a release, whose updater image is the
// published one for the cloud, fixed by the digest its registry gives.
func releaseBuild(t *testing.T, cloud string) string {
	t.Helper()
	oldVersion, oldDigest := version.Version, imageDigest
	t.Cleanup(func() { version.Version, imageDigest = oldVersion, oldDigest })
	version.Version = "v0.1.0"
	const digest = "sha256:" + "5e1c0a9e5b7d2c4e6f8a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e"
	want := "ghcr.io/different-ai/differently-updater:0.1.0-" + cloud
	imageDigest = func(_ context.Context, image string) (string, error) {
		if image != want {
			return "", fmt.Errorf("asked for %s", image)
		}
		return digest, nil
	}
	return want + "@" + digest
}

// podFiles writes the updater's ConfigMap where its pod mounts it, and
// returns the setup file.
func podFiles(t *testing.T, f *fakeCluster) string {
	t.Helper()
	var cm struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(f.objects["ConfigMap notes/notes-updater"]), &cm); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, text := range cm.Data {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "differently.yaml")
}

func TestTheUpdaterGetsAnIdentityOnTheCloud(t *testing.T) {
	for _, tc := range identityCases() {
		t.Run(tc.cloud, func(t *testing.T) {
			needHelm(t)
			realServer(t)
			t.Setenv("DIFFERENTLY_HOME", t.TempDir())
			f := newFakeCluster(t, "differently-prod", "gke_acme-prod-1234_europe-west1_differently", inClusterContext)
			cloud := newFakeCloud(t, f)
			cloud.cloud, cloud.cluster = tc.cloud, tc.cluster
			// On AWS the state bucket is made by the first apply; elsewhere it
			// is there.
			cloud.bucket = tc.cloud != "aws"
			image := releaseBuild(t, tc.cloud)
			p := newPublisher(t, f, testRef)
			p.release("1.4.2", nil)
			file := setup(t, managedUpdaterFile(tc.target, p.updatesBlock("      auto: true\n")))

			// diff shows the identity, and changes nothing.
			out := mustCLI(t, "diff", "-f", file)
			for _, want := range []string{
				"updater: its service account takes an identity on prod through " + tc.product,
				tc.created,
				"with the image " + image,
			} {
				if !strings.Contains(out, want) {
					t.Errorf("diff lacks %q:\n%s", want, out)
				}
			}
			if cloud.identity || cloud.identityApplies != 0 || cloud.applied {
				t.Fatalf("diff changed something: %v", cloud.ran)
			}
			for _, want := range tc.planned {
				if !strings.Contains(cloud.identityPlanned, want) {
					t.Errorf("the identity's files lack %s:\n%s", want, cloud.identityPlanned)
				}
			}
			for _, wide := range []string{`"*"`, `"rds:*"`, `roles/owner`, `roles/editor`, `roles/cloudsql.admin`, `"Owner"`, `"Contributor"`} {
				if strings.Contains(cloud.identityPlanned, wide) {
					t.Errorf("the identity is given %s", wide)
				}
			}

			// apply makes the needs, then the identity, then the updater that
			// takes it.
			out = mustCLI(t, "apply", "-f", file)
			if !cloud.applied || !cloud.identity || cloud.identityApplies != 1 {
				t.Fatalf("apply did not make the needs and the identity (%v, %v, %d):\n%s", cloud.applied, cloud.identity, cloud.identityApplies, out)
			}
			sa := f.objects["ServiceAccount notes/notes-updater"]
			for k, v := range tc.annotations {
				if !strings.Contains(sa, `"`+k+`":"`) || !strings.Contains(sa, v) {
					t.Errorf("the service account lacks %s: %s", k, sa)
				}
			}
			cron := f.objects["CronJob notes/notes-updater"]
			if !strings.Contains(cron, `"image":"`+image+`"`) || (tc.label != "" && !strings.Contains(cron, tc.label)) {
				t.Errorf("the CronJob runs the cloud's image and carries the pod label %s:\n%s", tc.label, cron)
			}
			setupFile := podFiles(t, f)
			pinned, err := os.ReadFile(filepath.Join(filepath.Dir(setupFile), updaterNeedsFile))
			if err != nil {
				t.Fatal(err)
			}
			var pin pinnedNeeds
			if err := json.Unmarshal(pinned, &pin); err != nil || !strings.HasPrefix(pin.Fingerprint, "sha256:") || pin.Target.Cloud != tc.cloud || pin.Network.ID == "" {
				t.Fatalf("the pinned needs: %s (%v)", pinned, err)
			}
			if strings.Contains(string(pinned), "acme-admin") || strings.Contains(string(pinned), fakePassword) {
				t.Errorf("the pinned needs hold this machine's profile or a password: %s", pinned)
			}
			if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
				t.Fatalf("applied again, nothing changes:\n%s", out)
			}

			// The pod: a new release is taken with the needs as they are. The
			// state is read with the cloud's CLI, the database snapshotted
			// first, and the tool never runs.
			t.Setenv("DIFFERENTLY_UPDATER", "cluster")
			p.release("1.5.0", nil)
			tools := cloud.did("tofu ")
			cloud.ran = nil
			out, errOut, err := runCLI(t, "", "update", "--due", "-f", setupFile)
			if err != nil || f.version != "1.5.0" {
				t.Fatalf("the updater did not update (%q): %v\n%s\n%s", f.version, err, out, errOut)
			}
			if cloud.did("tofu ") != 0 || cloud.did(tc.stateRead) == 0 || len(cloud.snapshots) != 1 {
				t.Errorf("the pod ran the tool, read no state, or took no snapshot (%d, %v):\n%s", tools, cloud.snapshots, strings.Join(cloud.ran, "\n"))
			}
			if cloud.did("--profile") != 0 {
				t.Errorf("the pod used this machine's CLI profile:\n%s", strings.Join(cloud.ran, "\n"))
			}
			if !strings.Contains(f.secrets["notes/notes"]["DATABASE_URL"], fakePassword) {
				t.Error("the connection did not reach the Secret")
			}

			// A version whose needs would differ from what was applied waits
			// for a person.
			pin.Fingerprint = "sha256:0000"
			pin.Needs["database"] = "something else"
			b, _ := json.Marshal(pin)
			if err := os.WriteFile(filepath.Join(filepath.Dir(setupFile), updaterNeedsFile), b, 0o600); err != nil {
				t.Fatal(err)
			}
			p.release("1.6.0", nil)
			out, _, _ = runCLI(t, "", "update", "--due", "-f", setupFile)
			if f.version != "1.5.0" || !strings.Contains(out, "changes what the cloud runs for the stack") || !strings.Contains(out, "a person runs differently update") {
				t.Fatalf("a change to the needs (%q):\n%s", f.version, out)
			}

			// The needs as applied, but an approval narrower than this
			// release needs, as an older CLI's apply would have left: the pod
			// stops before it snapshots or upgrades anything, and asks for a
			// person's apply.
			var narrower pinnedNeeds
			if err := json.Unmarshal(pinned, &narrower); err != nil {
				t.Fatal(err)
			}
			if len(narrower.Approved.Grants) < 2 || narrower.Approved.Holder != "updater" || narrower.Approved.Release != "v0.1.0" {
				t.Fatalf("apply records what it gave the updater: %+v", narrower.Approved)
			}
			dropped := narrower.Approved.Grants[len(narrower.Approved.Grants)-1]
			narrower.Approved.Grants = narrower.Approved.Grants[:len(narrower.Approved.Grants)-1]
			b, _ = json.Marshal(narrower)
			if err := os.WriteFile(filepath.Join(filepath.Dir(setupFile), updaterNeedsFile), b, 0o600); err != nil {
				t.Fatal(err)
			}
			cloud.ran = nil
			out, _, _ = runCLI(t, "", "update", "--due", "-f", setupFile)
			if f.version != "1.5.0" || len(cloud.snapshots) != 1 || cloud.did("tofu ") != 0 {
				t.Fatalf("the pod changed something with rights it was not given (%q, %v):\n%s\n%s", f.version, cloud.snapshots, out, strings.Join(cloud.ran, "\n"))
			}
			for _, want := range []string{"needs rights the updater's identity on prod was not given", dropped.Scope, "Nothing was changed", "running differently apply"} {
				if !strings.Contains(out, want) {
					t.Errorf("the refusal lacks %q:\n%s", want, out)
				}
			}
			os.Unsetenv("DIFFERENTLY_UPDATER")

			// An updater run elsewhere: the CronJob and the identity go.
			external := managedUpdaterFile(tc.target, p.updatesBlock("      auto: true\n      runner: external\n"))
			if err := os.WriteFile(file, []byte(external), 0o600); err != nil {
				t.Fatal(err)
			}
			out = mustCLI(t, "apply", "-f", file)
			for _, want := range []string{tc.removed, "updater: its " + tc.product + " identity is removed, because updates.runner is external", "updater: removed from the cluster"} {
				if !strings.Contains(out, want) {
					t.Errorf("apply lacks %q:\n%s", want, out)
				}
			}
			if cloud.identity || f.objects["CronJob notes/notes-updater"] != "" {
				t.Error("the identity or the CronJob is still there")
			}
			if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "updater:") {
				t.Errorf("removed, nothing is left to remove:\n%s", out)
			}
		})
	}
}

// A cluster without the cloud's workload identity keeps today's refusal,
// with what turns it on and the runner that needs none.
func TestTheUpdaterNeedsTheCloudsWorkloadIdentity(t *testing.T) {
	for _, tc := range []struct {
		cloud, target, cluster, answer, want string
	}{
		{cloud: "aws", target: identityCases()[0].target, answer: "ResourceNotFoundException: No addon: eks-pod-identity-agent",
			want: "the EKS cluster differently has no eks-pod-identity-agent add-on, which EKS Pod Identity needs"},
		{cloud: "gcp", target: identityCases()[1].target, answer: "",
			want: "the GKE cluster differently has Workload Identity Federation for GKE off"},
		{cloud: "azure", target: identityCases()[2].target, answer: `{"issuer": null, "workloadIdentity": false}`,
			cluster: strings.Replace(identityCases()[2].cluster, `"oidc_issuer_url":"https://westeurope.oic.prod-aks.azure.com/7e2a/1b2c/"`, `"oidc_issuer_url":""`, 1),
			want:    "the AKS cluster differently has its OIDC issuer or Microsoft Entra Workload ID off"},
	} {
		t.Run(tc.cloud, func(t *testing.T) {
			needHelm(t)
			realServer(t)
			t.Setenv("DIFFERENTLY_HOME", t.TempDir())
			f := newFakeCluster(t, "differently-prod", "gke_acme-prod-1234_europe-west1_differently")
			cloud := newFakeCloud(t, f)
			cloud.cloud, cloud.cluster, cloud.bucket = tc.cloud, tc.cluster, true
			network := f.cloud
			f.cloud = func(command string) (string, error) {
				switch {
				case strings.Contains(command, "describe-addon"):
					return "", errors.New(tc.answer)
				case strings.Contains(command, "workloadIdentityConfig"):
					return "\n", nil
				case strings.Contains(command, "container clusters describe"):
					return `{"networkConfig":{"network":"projects/acme-prod-1234/global/networks/differently","subnetwork":"projects/acme-prod-1234/regions/europe-west1/subnetworks/differently"}}`, nil
				case strings.Contains(command, "aks show"):
					return tc.answer, nil
				}
				return network(command)
			}
			releaseBuild(t, tc.cloud)
			p := newPublisher(t, f, testRef)
			p.release("1.4.2", nil)
			file := setup(t, managedUpdaterFile(tc.target, p.updatesBlock("      auto: true\n")))
			out, _, _ := runCLI(t, "", "diff", "-f", file)
			for _, want := range []string{"! stack/notes", tc.want, "Set updates.runner: external"} {
				if !strings.Contains(out, want) {
					t.Errorf("diff lacks %q:\n%s", want, out)
				}
			}
			if cloud.identityPlanned != "" {
				t.Error("an identity was planned")
			}
		})
	}
}

// The pod signs the Azure CLI in with the token Microsoft Entra Workload ID
// projects, and the token appears nowhere else.
func TestTheUpdaterSignsInWithWorkloadIdentity(t *testing.T) {
	const token = "eyJhbGciOiJSUzI1NiJ9.federated.token"
	file := filepath.Join(t.TempDir(), "azure-identity-token")
	if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := toolRun
	t.Cleanup(func() { toolRun = old })
	var ran []string
	fail := false
	toolRun = func(_ context.Context, name string, args ...string) (string, error) {
		ran = append(ran, name+" "+strings.Join(args, " "))
		if fail {
			return "", errors.New("AADSTS700024: Client assertion " + token + " is not within its valid time range")
		}
		return "", nil
	}
	// Not on Azure: nothing to do.
	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", "")
	if err := signInWithWorkloadIdentity(context.Background()); err != nil || len(ran) != 0 {
		t.Fatalf("no token: %v %v", err, ran)
	}
	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", file)
	t.Setenv("AZURE_CLIENT_ID", "5a1d0c2e-0000-4000-8000-00000000c11e")
	t.Setenv("AZURE_TENANT_ID", "7e2a0000-0000-4000-8000-0000000000aa")
	if err := signInWithWorkloadIdentity(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := "az login --service-principal --username 5a1d0c2e-0000-4000-8000-00000000c11e --tenant 7e2a0000-0000-4000-8000-0000000000aa --federated-token " + token + " --allow-no-subscriptions"
	if len(ran) != 1 || !strings.HasPrefix(ran[0], want) {
		t.Fatalf("ran %v", ran)
	}
	fail = true
	err := signInWithWorkloadIdentity(context.Background())
	if err == nil || strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "AADSTS700024") {
		t.Fatalf("a failed sign-in: %v", err)
	}
}
