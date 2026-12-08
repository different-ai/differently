package needs

import (
	"regexp"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/platform"
)

// onPlatform is a stack with no need on a container service of its
// target's cloud: no cluster, so no network either.
func onPlatform(base Request, p platform.Name) Request {
	req := base
	req.Platform = p
	req.Needs = map[string]Need{}
	req.Network = Network{}
	return req
}

func flat(files map[string][]byte) string {
	return regexp.MustCompile(` +=`).ReplaceAllString(string(files[mainFile]), " =")
}

// A stack on a container service gets the stack identity even with no
// need: the platform attaches it to every task, service and job. It is
// federated to nothing, its trust is the platform's, and the output says
// what to attach, with no secret in it.
func TestAContainerServiceAttachesTheStackIdentity(t *testing.T) {
	for _, tc := range []struct {
		platform      platform.Name
		base          Request
		golden        string
		name, deploys string
		want, never   []string
	}{
		{
			platform: platform.ECS, base: request(), golden: "identity-ecs",
			name: "arn:aws:iam::123456789012:role/acme-prod-openwork-app", deploys: "iam:PassRole",
			want: []string{
				`resource "aws_iam_role" "differently_application"`,
				`"Service": "ecs-tasks.amazonaws.com"`,
				`"aws:SourceAccount": "123456789012"`,
				`"aws:SourceArn": "arn:aws:ecs:eu-west-1:123456789012:*"`,
				`output "stack_identity"`,
				`arn = aws_iam_role.differently_application.arn`,
			},
			never: []string{"pods.eks.amazonaws.com", "aws_eks_pod_identity_association", "sts:TagSession"},
		},
		{
			platform: platform.CloudRun, base: gcpRequest(), golden: "identity-cloud-run",
			name: "dfy-app-", deploys: "iam.serviceAccounts.actAs",
			want: []string{
				`resource "google_service_account" "differently_application"`,
				`output "stack_identity"`,
				`email = google_service_account.differently_application.email`,
			},
			never: []string{"roles/iam.workloadIdentityUser", "google_service_account_key", "Workload Identity Federation"},
		},
		{
			platform: platform.ContainerApps, base: azureRequest(), golden: "identity-container-apps",
			name:    "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/differently/providers/Microsoft.ManagedIdentity/userAssignedIdentities/acme-azure-prod-openwork-app",
			deploys: "userAssignedIdentities/assign/action",
			want: []string{
				`resource "azurerm_user_assigned_identity" "differently_application"`,
				`name = "acme-azure-prod-openwork-app"`,
				`output "stack_identity"`,
				`id = azurerm_user_assigned_identity.differently_application.id`,
				`client_id = azurerm_user_assigned_identity.differently_application.client_id`,
				`principal_id = azurerm_user_assigned_identity.differently_application.principal_id`,
			},
			never: []string{"azurerm_federated_identity_credential", "Entra Workload ID"},
		},
	} {
		t.Run(string(tc.platform), func(t *testing.T) {
			req := onPlatform(tc.base, tc.platform)
			e := &Engine{CacheDir: t.TempDir()}
			_, files, err := e.Render(req)
			if err != nil {
				t.Fatal(err)
			}
			if files == nil {
				t.Fatal("a stack on a container service with no need rendered nothing")
			}
			checkNeedsGolden(t, tc.golden, files)
			main := flat(files)
			for _, want := range tc.want {
				if !strings.Contains(main, want) {
					t.Errorf("main.tf lacks %s", want)
				}
			}
			for _, never := range tc.never {
				if strings.Contains(main, never) {
					t.Errorf("main.tf has %s", never)
				}
			}
			id, ok, err := e.StackIdentity(req)
			if err != nil || !ok || !strings.HasPrefix(id.Name, tc.name) || len(id.Annotations) != 0 || !strings.Contains(id.DeployerNeeds, tc.deploys) {
				t.Errorf("identity %+v, %v, %v", id, ok, err)
			}
			fp, err := e.Fingerprint(req)
			if err != nil || fp == "" {
				t.Errorf("fingerprint %q, %v", fp, err)
			}
		})
	}
}

// On a cluster nothing changes: a stack with no need renders nothing, as
// before, whether its platform is left out or named.
func TestAStackOnAClusterWithNoNeedRendersNothing(t *testing.T) {
	for _, p := range []platform.Name{"", platform.Cluster} {
		req := onPlatform(request(), p)
		e := &Engine{CacheDir: t.TempDir()}
		if _, files, err := e.Render(req); err != nil || files != nil {
			t.Errorf("platform %q: files %v, %v", p, files, err)
		}
		if _, ok, err := e.StackIdentity(req); ok || err != nil {
			t.Errorf("platform %q: a stack identity with nothing to take it (%v)", p, err)
		}
		if _, err := e.AttachedIdentity(t.Context(), req); err == nil {
			t.Errorf("platform %q: read an attached identity on a cluster", p)
		}
	}
}

// What a container service cannot be asked for is refused before anything
// is rendered.
func TestWhatAContainerServiceCannotTakeIsRefused(t *testing.T) {
	e := &Engine{CacheDir: t.TempDir()}
	federated := onPlatform(request(), platform.ECS)
	federated.Application = &Workload{Namespace: "openwork", ServiceAccount: "openwork", Cluster: "differently"}
	refusal(t, firstErr(e.Render(federated)), "no Kubernetes service account is federated to it there")

	elsewhere := onPlatform(request(), platform.CloudRun)
	refusal(t, firstErr(e.Render(elsewhere)), "is not a service of AWS, the cloud of target prod")

	unknown := onPlatform(request(), "lambda")
	refusal(t, firstErr(e.Render(unknown)), `"lambda" is not a platform`)

	kept := onPlatform(request(), platform.ECS)
	kept.Needs = map[string]Need{attachedOutput: {Type: ObjectStorage}}
	refusal(t, firstErr(e.Render(kept)), "a name Differently keeps for itself")
}

func firstErr(_ string, _ map[string][]byte, err error) error { return err }

// A bucket on a container service grants the identity the platform
// attaches: the task role on ECS, the service account on Cloud Run. A
// managed need still asks for the target's network, which targets without
// a cluster do not record yet.
func TestABucketOnAContainerServiceGrantsTheAttachedIdentity(t *testing.T) {
	ecs := onPlatform(request(), platform.ECS)
	ecs.Network = request().Network
	ecs.Needs = map[string]Need{"files": {Type: ObjectStorage}}
	e := &Engine{CacheDir: t.TempDir()}
	_, files, err := e.Render(ecs)
	if err != nil {
		t.Fatal(err)
	}
	main := flat(files)
	for _, want := range []string{`resource "aws_iam_role_policy" "files"`, `role = aws_iam_role.differently_application.id`, `"Service": "ecs-tasks.amazonaws.com"`, `output "stack_identity"`} {
		if !strings.Contains(main, want) {
			t.Errorf("ECS: main.tf lacks %s", want)
		}
	}
	if strings.Contains(main, "aws_eks_pod_identity_association") {
		t.Error("ECS: the role is associated with a Kubernetes service account")
	}

	run := onPlatform(gcpRequest(), platform.CloudRun)
	run.Network = gcpRequest().Network
	run.Needs = map[string]Need{"files": {Type: ObjectStorage}}
	_, files, err = e.Render(run)
	if err != nil {
		t.Fatal(err)
	}
	main = flat(files)
	if !strings.Contains(main, `member = google_service_account.differently_application.member`) || strings.Contains(main, "workloadIdentityUser") {
		t.Errorf("Cloud Run: the bucket is not granted to the service account alone:\n%s", main)
	}
	if strings.Count(main, `resource "google_service_account" "differently_application"`) != 1 {
		t.Error("Cloud Run: the stack identity is not made exactly once")
	}
}

// After apply the output holds what Container Apps attaches; before it,
// reading it says to apply first. Applying registers the managed identity
// provider first.
func TestTheAttachedIdentityIsReadFromTheState(t *testing.T) {
	dir := fake(t, "tofu", "az")
	req := onPlatform(azureRequest(), platform.ContainerApps)
	put(t, dir, "plan.json", `{"resource_changes": [
 {"address": "azurerm_user_assigned_identity.differently_application", "mode": "managed", "type": "azurerm_user_assigned_identity", "name": "differently_application",
  "change": {"actions": ["create"], "before": null, "after": {"name": "acme-azure-prod-openwork-app"}}}
]}`)
	put(t, dir, "outputs-after-apply.json", `{"differently_tool": {"value": "tofu"},
 "stack_identity": {"value": {"id": "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/differently/providers/Microsoft.ManagedIdentity/userAssignedIdentities/acme-azure-prod-openwork-app",
  "client_id": "5a1d0c2e-0000-4000-8000-00000000c11e", "principal_id": "7e2a0000-0000-4000-8000-0000000000bb"}}}`)
	e := &Engine{CacheDir: t.TempDir()}
	ctx := t.Context()

	plan, err := e.Plan(ctx, req, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Role != "" || plan.Changes[0].Primary {
		t.Fatalf("plan %+v", plan.Changes)
	}
	refusal(t, firstErrOf(e.AttachedIdentity(ctx, req)), "has not been made on azure-prod yet")
	if err := e.Apply(ctx, req, plan); err != nil {
		t.Fatal(err)
	}
	log := calls(t, dir)
	register := "az provider register --namespace Microsoft.ManagedIdentity --wait"
	if !strings.Contains(log, register) || strings.Index(log, register) > strings.Index(log, "tofu apply") {
		t.Errorf("no %q before the apply in:\n%s", register, log)
	}
	a, err := e.AttachedIdentity(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	id, _, _ := e.StackIdentity(req)
	if a.ID != id.Name || a.ClientID != "5a1d0c2e-0000-4000-8000-00000000c11e" || a.PrincipalID != "7e2a0000-0000-4000-8000-0000000000bb" || a.ARN != "" || a.Email != "" {
		t.Errorf("attached %+v", a)
	}
}

func firstErrOf(_ AttachedIdentity, err error) error { return err }

// Applying the identity alone on Google Cloud turns on the IAM API first.
func TestTheStackIdentityAloneTurnsOnIAMOnGoogleCloud(t *testing.T) {
	dir := fake(t, "tofu", "gcloud")
	req := onPlatform(gcpRequest(), platform.CloudRun)
	put(t, dir, "plan.json", `{"resource_changes": [
 {"address": "google_service_account.differently_application", "mode": "managed", "type": "google_service_account", "name": "differently_application",
  "change": {"actions": ["create"], "before": null, "after": {"account_id": "`+stackAccount(req)+`"}}}
]}`)
	put(t, dir, "outputs-after-apply.json", `{"differently_tool": {"value": "tofu"}, "stack_identity": {"value": {"email": "`+stackAccountEmail(req)+`"}}}`)
	e := &Engine{CacheDir: t.TempDir()}
	ctx := t.Context()
	plan, err := e.Plan(ctx, req, PlanOptions{CreateState: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Apply(ctx, req, plan); err != nil {
		t.Fatal(err)
	}
	log := calls(t, dir)
	enable := "gcloud services enable iam.googleapis.com --quiet --project acme-prod-1234"
	if !strings.Contains(log, enable) || strings.Index(log, enable) > strings.Index(log, "tofu apply") {
		t.Errorf("no %q before the apply in:\n%s", enable, log)
	}
	if a, err := e.AttachedIdentity(ctx, req); err != nil || a.Email != stackAccountEmail(req) {
		t.Errorf("attached %+v, %v", a, err)
	}
}
