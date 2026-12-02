package cloudadmin

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/config"
)

const (
	workspaceSubscription = "00000000-0000-4000-8000-000000000001"
	tenant                = "00000000-0000-4000-8000-000000000002"
	principal             = "00000000-0000-4000-8000-000000000003"
	clientID              = "00000000-0000-4000-8000-000000000004"
	signer                = "differently-storage@signing-project.iam.gserviceaccount.com"
)

func TestAzureWorkspacePlanAndRepeat(t *testing.T) {
	id := "/subscriptions/" + workspaceSubscription + "/resourceGroups/storage/providers/Microsoft.Storage/storageAccounts/workspaceacct"
	containerID := id + "/blobServices/default/containers/workspaces"
	var account, container, softDelete bool
	grants := make(map[string]string)
	m := &WorkspaceStorage{run: func(_ context.Context, tool string, args ...string) (string, error) {
		if tool != "az" {
			t.Fatalf("unexpected CLI %s", tool)
		}
		command := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(command, "account show "):
			return fmt.Sprintf(`{"id":%q,"tenantId":%q,"name":"Test subscription"}`, workspaceSubscription, tenant), nil
		case strings.HasPrefix(command, "cloud show "):
			return `{"suffixes":{"storageEndpoint":"core.windows.net"}}`, nil
		case strings.HasPrefix(command, "storage account list "):
			if !account {
				return "[]", nil
			}
			return fmt.Sprintf(`[{"name":"workspaceacct","id":%q,"location":"eastus","allowBlobPublicAccess":false,"primaryEndpoints":{"blob":"https://workspaceacct.blob.core.windows.net/"}}]`, id), nil
		case strings.HasPrefix(command, "storage account create "):
			if !strings.Contains(command, "--allow-shared-key-access false") || !strings.Contains(command, "--allow-blob-public-access false") {
				t.Fatal("new storage account enables shared keys or public access")
			}
			account = true
		case strings.HasPrefix(command, "storage container-rm list "):
			if !container {
				return "[]", nil
			}
			return `[{"name":"workspaces","publicAccess":"None"}]`, nil
		case strings.HasPrefix(command, "storage container-rm create "):
			if !account || !strings.Contains(command, "--public-access off") {
				t.Fatal("new container is created before a private account")
			}
			container = true
		case strings.HasPrefix(command, "storage account blob-service-properties update "):
			if !account || !strings.Contains(command, "--enable-delete-retention true --delete-retention-days 7") {
				t.Fatal("soft delete is not set to seven days on the new account")
			}
			softDelete = true
		case strings.HasPrefix(command, "storage account blob-service-properties show "):
			if !softDelete {
				return `{"deleteRetentionPolicy":{"enabled":false}}`, nil
			}
			return `{"deleteRetentionPolicy":{"enabled":true,"days":7}}`, nil
		case strings.HasPrefix(command, "storage account management-policy show "):
			return "", &exec.ExitError{Stderr: []byte("ERROR: (ManagementPolicyNotFound) No policy")}
		case strings.HasPrefix(command, "role assignment list "):
			scope := args[4]
			if role, have := grants[scope]; have {
				return fmt.Sprintf(`[{"scope":%q,"principalId":%q,"roleDefinitionName":%q}]`, scope, principal, role), nil
			}
			return "[]", nil
		case strings.HasPrefix(command, "role assignment create "):
			scope, role := args[4], args[6]
			grants[scope] = role
			if (scope == id && role != "Storage Blob Delegator") || (scope == containerID && role != "Storage Blob Data Contributor") || (scope != id && scope != containerID) {
				t.Fatalf("unexpected cloud grant on %s for %s", scope, role)
			}
		default:
			t.Fatalf("unexpected Azure CLI command %q", command)
		}
		return "", nil
	}}
	req := WorkspaceStorageRequest{
		Storage: config.WorkspaceConfig{Driver: "azure", Bucket: "workspaces", Prefix: "portable", Region: "eastus"},
		Group:   "storage", Account: "workspaceacct", Identity: "workload", Principal: principal,
		ClientID: clientID, ServiceAccount: "runner", Create: true, GrantRuntimeAccess: true,
	}
	plan, err := m.Plan(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if account || container || softDelete || len(grants) > 0 {
		t.Fatal("building an Azure plan changed resources")
	}
	if len(plan.Actions) != 5 || !strings.Contains(plan.Scope, workspaceSubscription) ||
		plan.Target != "https://workspaceacct.blob.core.windows.net/workspaces" || plan.Location != "eastus" ||
		plan.KubernetesIdentity["azure.workload.identity/client-id"] != clientID {
		t.Fatalf("unexpected Azure plan: %+v", plan)
	}
	if err := m.Apply(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	repeat, err := m.Plan(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(repeat.Actions) != 0 || !strings.Contains(strings.Join(repeat.Retention, " "), `"days":7`) {
		t.Fatalf("unexpected Azure repeat plan: %+v", repeat)
	}
}

func TestGCSWorkspacePlanAndRepeat(t *testing.T) {
	var bucket, api, signingGrant, objectGrant, public bool
	m := &WorkspaceStorage{run: func(_ context.Context, tool string, args ...string) (string, error) {
		if tool != "gcloud" {
			t.Fatalf("unexpected CLI %s", tool)
		}
		command := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(command, "config list "):
			return `{"core":{"project":"storage-project"}}`, nil
		case strings.HasPrefix(command, "projects describe storage-project "):
			return `{"projectId":"storage-project","projectNumber":"123456"}`, nil
		case strings.HasPrefix(command, "storage buckets list "):
			if !bucket {
				return "[]", nil
			}
			pap := "enforced"
			if public {
				pap = "inherited"
			}
			return fmt.Sprintf(`[{"name":"private-bucket","location":"US-CENTRAL1","iamConfiguration":{"publicAccessPrevention":%q,"uniformBucketLevelAccess":{"enabled":true}},"softDeletePolicy":{"retentionDurationSeconds":"604800"}}]`, pap), nil
		case strings.HasPrefix(command, "storage buckets create "):
			for _, option := range []string{"--project=storage-project", "--public-access-prevention", "--uniform-bucket-level-access", "--soft-delete-duration=7d"} {
				if !strings.Contains(command, option) {
					t.Fatalf("missing GCS bucket option %s", option)
				}
			}
			bucket = true
		case strings.HasPrefix(command, "iam service-accounts describe "):
			if !strings.Contains(command, "--project=signing-project") {
				t.Fatal("looked for signer in the storage project")
			}
			return fmt.Sprintf(`{"email":%q}`, signer), nil
		case strings.HasPrefix(command, "services list "):
			if !api {
				return "[]", nil
			}
			return `[{"name":"iamcredentials.googleapis.com"}]`, nil
		case strings.HasPrefix(command, "services enable "):
			api = true
		case strings.HasPrefix(command, "iam service-accounts get-iam-policy "):
			binding := `{"expression":"false"}`
			if signingGrant {
				binding = "null"
			}
			return fmt.Sprintf(`{"bindings":[{"role":"roles/iam.serviceAccountTokenCreator","members":[%q],"condition":%s}]}`, "serviceAccount:"+signer, binding), nil
		case strings.HasPrefix(command, "iam service-accounts add-iam-policy-binding "):
			signingGrant = true
		case strings.HasPrefix(command, "storage buckets get-iam-policy "):
			if !objectGrant {
				return "{}", nil
			}
			return fmt.Sprintf(`{"bindings":[{"role":"roles/storage.objectUser","members":[%q]}]}`, "serviceAccount:"+signer), nil
		case strings.HasPrefix(command, "storage buckets add-iam-policy-binding "):
			objectGrant = true
		default:
			t.Fatalf("unexpected gcloud command %q", command)
		}
		return "", nil
	}}
	req := WorkspaceStorageRequest{
		Storage:  config.WorkspaceConfig{Driver: "gcs", Bucket: "private-bucket", Prefix: "portable", Region: "us-central1", Signer: signer},
		Identity: "gke", Create: true, GrantRuntimeAccess: true,
	}
	plan, err := m.Plan(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Actions) != 4 || plan.Scope != "storage-project (123456)" || plan.Target != "gs://private-bucket" ||
		plan.Location != "us-central1" || plan.KubernetesIdentity["iam.gke.io/gcp-service-account"] != signer || bucket || api || signingGrant || objectGrant {
		t.Fatalf("unexpected GCS plan: %+v", plan)
	}
	if err := m.Apply(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	repeat, err := m.Plan(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(repeat.Actions) != 0 || !strings.Contains(strings.Join(repeat.Retention, " "), "604800") {
		t.Fatalf("unexpected GCS repeat plan: %+v", repeat)
	}
	public = true
	if _, err = m.Plan(t.Context(), req); err == nil || !strings.Contains(err.Error(), "enforced public access prevention") {
		t.Fatal("non-private GCS bucket was accepted")
	}
}

func TestWorkspaceStorageApplyStopsOnFailure(t *testing.T) {
	var invocations int
	m := &WorkspaceStorage{run: func(_ context.Context, _ string, _ ...string) (string, error) {
		invocations++
		return "", errors.New("operator lacks permission")
	}}
	plan := WorkspaceStoragePlan{Actions: []WorkspaceStorageAction{
		{Description: "Create destination", CLI: "example", Args: []string{"storage", "create"}},
		{Description: "Grant data access", CLI: "example", Args: []string{"rbac", "grant"}},
	}}
	if err := m.Apply(t.Context(), plan); err == nil || !strings.Contains(err.Error(), "Create destination") || invocations != 1 {
		t.Fatalf("expected apply to stop at the first failure: %v", err)
	}
}

func TestWorkspaceSoftDeleteDays(t *testing.T) {
	missing := func(_ context.Context, _ string, args ...string) (string, error) {
		command := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(command, "account show "):
			return fmt.Sprintf(`{"id":%q,"tenantId":%q,"name":"Test subscription"}`, workspaceSubscription, tenant), nil
		case strings.HasPrefix(command, "cloud show "):
			return `{"suffixes":{"storageEndpoint":"core.windows.net"}}`, nil
		case strings.HasPrefix(command, "projects describe "):
			return `{"projectId":"storage-project","projectNumber":"123456"}`, nil
		}
		return "[]", nil
	}
	azure := WorkspaceStorageRequest{
		Storage: config.WorkspaceConfig{Driver: "azure", Bucket: "workspaces", Prefix: "portable", Region: "eastus"},
		Scope:   workspaceSubscription, Group: "storage", Account: "workspaceacct", Identity: "default", Principal: principal, Create: true,
	}
	gcs := WorkspaceStorageRequest{
		Storage: config.WorkspaceConfig{Driver: "gcs", Bucket: "private-bucket", Prefix: "portable", Region: "us-central1", Signer: signer},
		Scope:   "storage-project", Identity: "adc", Create: true,
	}
	days := func(n int) *int { return &n }
	for _, c := range []struct {
		name string
		req  WorkspaceStorageRequest
		days *int
		want string // a planned argument; empty means no soft-delete action
		note string
		fail bool
	}{
		{name: "azure default", req: azure, want: "--delete-retention-days 7", note: "7 days of soft delete"},
		{name: "azure custom", req: azure, days: days(30), want: "--delete-retention-days 30", note: "30 days of soft delete"},
		{name: "azure off", req: azure, days: days(0), note: "no soft delete"},
		{name: "azure too long", req: azure, days: days(366), fail: true},
		{name: "gcs default", req: gcs, want: "--soft-delete-duration=7d", note: "7 days of soft delete"},
		{name: "gcs custom", req: gcs, days: days(30), want: "--soft-delete-duration=30d", note: "30 days of soft delete"},
		{name: "gcs off", req: gcs, days: days(0), want: "--soft-delete-duration=0d", note: "no soft delete"},
		{name: "gcs too short", req: gcs, days: days(3), fail: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.req.SoftDeleteDays = c.days
			plan, err := (&WorkspaceStorage{run: missing}).Plan(t.Context(), c.req)
			if c.fail {
				if err == nil {
					t.Fatal("an out-of-range soft delete was accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var softDelete []string
			for _, a := range plan.Actions {
				command := strings.Join(a.Args, " ")
				if strings.Contains(command, "delete-retention") || strings.Contains(command, "soft-delete") {
					softDelete = append(softDelete, command)
				}
			}
			if c.want == "" && len(softDelete) != 0 || c.want != "" && (len(softDelete) != 1 || !strings.Contains(softDelete[0], c.want)) {
				t.Fatalf("soft-delete commands %q, want %q", softDelete, c.want)
			}
			if !strings.Contains(strings.Join(plan.Retention, " "), c.note) {
				t.Fatalf("retention %q does not say %q", plan.Retention, c.note)
			}
		})
	}
}
