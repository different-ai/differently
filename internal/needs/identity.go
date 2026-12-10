package needs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/different-ai/differently/internal/platform"
)

// The stack identity: one identity on the target's cloud for each stack,
// which every managed need grants on its own resource. A bucket grants it
// today (recipe.grantsStack); a database or a cache can grant it the same
// way later. Making it and granting to it are the same wherever the stack
// runs. Where its workloads take it is a layer on top: on a cluster it is
// federated to the Kubernetes service account the chart's pods run as
// (Request.Application), through the cloud's workload identity; a container
// service (Request.Platform) attaches it as the task role, the service's
// service account or the app's managed identity, with no federation, and
// reads it back from the output stack_identity (AttachedIdentity).
//
// The updater's identity (updater.go) is made and federated by the same
// code, with a scope of its own.

// cloudIdentity is one identity on the cloud: the stack's or its updater's.
type cloudIdentity struct {
	cloud string
	// resource is its Terraform name; kind is its Terraform type.
	resource, kind string
	// name is the cloud's own name for it: an IAM role's name, a service
	// account's ID, a managed identity's name.
	name string
	// who says whose it is, in words: "application", "updater".
	who         string
	description string
	// workload is the Kubernetes service account it is federated to; nil
	// for none.
	workload *Workload
	// platform is the container service that attaches it, "" for none.
	platform platform.Name
}

// identityKind is the Terraform type of the identity on each cloud.
var identityKind = map[string]string{
	"aws":   "aws_iam_role",
	"gcp":   "google_service_account",
	"azure": "azurerm_user_assigned_identity",
}

// principal is how a grant names the identity: on AWS the role's ID, on
// Google Cloud the service account's member, on Azure the identity's
// principal ID.
func (id cloudIdentity) principal() string {
	switch id.cloud {
	case "aws":
		return id.kind + "." + id.resource + ".id"
	case "gcp":
		return id.kind + "." + id.resource + ".member"
	}
	return id.kind + "." + id.resource + ".principal_id"
}

// stackAccount is the stack identity's Google service account ID: 6 to 30
// characters, and no need's name can make another one's.
func stackAccount(req Request) string {
	sum := sha256.Sum256([]byte(req.Installation + "/" + req.Target.Name + "/" + req.Stack))
	return "dfy-app-" + hex.EncodeToString(sum[:])[:12]
}

func stackAccountEmail(req Request) string {
	return stackAccount(req) + "@" + req.Target.Account + ".iam.gserviceaccount.com"
}

// stackResource is the stack identity's Terraform name.
const stackResource = "differently_application"

// attachedOutput is the output that holds what a container service
// attaches.
const attachedOutput = "stack_identity"

// stackIdentity is the request's stack identity. On Google Cloud it always
// exists, because the stack's buckets' HMAC key is its own. On AWS and
// Azure it exists when there is something to take it: on a cluster, the
// application's Kubernetes service account; on a container service, every
// task, service and job. ok is false when there is none.
func stackIdentity(req Request) (cloudIdentity, bool) {
	id := cloudIdentity{
		cloud: req.Target.Cloud, resource: stackResource, kind: identityKind[req.Target.Cloud], who: "application",
		description: shorten("The application of stack "+req.Stack+" on "+req.Target.Name+": what its needs grant it. Managed by differently.", 256),
		workload:    req.Application,
	}
	if req.attaches() {
		id.platform = req.Platform
	}
	switch req.Target.Cloud {
	case "gcp":
		id.name = stackAccount(req)
		return id, true
	case "aws":
		id.name = nameWithin(req, "app", 64)
	case "azure":
		// On a cluster the S3 gateways of the stack's buckets take it, and
		// the application's service account when every pod of the chart
		// carries Entra Workload ID's label (Request.Application).
		id.name = nameWithin(req, "app", 60)
		return id, req.attaches() || req.Gateway != nil || req.Application != nil
	default:
		return cloudIdentity{}, false
	}
	return id, req.Application != nil || req.attaches()
}

// attaches reports whether the stack runs on a container service, which
// attaches the stack identity instead of federating it.
func (r Request) attaches() bool {
	return r.Platform != "" && r.Platform != platform.Cluster
}

// planned reports whether the request has Terraform to plan: a managed
// need, or the stack identity a container service attaches.
func planned(req Request, res Resolution) bool { return res.Managed() || req.attaches() }

// validatePlatform refuses a platform that is not one, a container service
// of another cloud than the target's, and a request that would both attach
// the stack identity and federate it.
func (r Request) validatePlatform() error {
	if r.Platform == "" {
		return nil
	}
	if _, err := platform.Parse(string(r.Platform)); err != nil {
		return refuse("", "Stack %s: %v.", r.Stack, err)
	}
	if !r.attaches() {
		return nil
	}
	if r.Platform.Cloud() != r.Target.Cloud {
		return refuse("", "Stack %s runs on %s, which is not a service of %s, the cloud of target %s.", r.Stack, r.Platform.Title(), platform.CloudTitle(r.Target.Cloud), r.Target.Name)
	}
	if r.Application != nil || r.Gateway != nil {
		return refuse("", "Stack %s runs on %s, which attaches the stack identity: no Kubernetes service account is federated to it there.", r.Stack, r.Platform.Title())
	}
	return nil
}

// attachment is how each container service gives the stack's tasks the
// stack identity, and the right on it that whoever deploys them needs: the
// cloud's own check that the deployer may hand the identity on.
var attachment = map[platform.Name]struct{ product, right string }{
	platform.ECS:           {"the ECS task IAM role", "iam:PassRole on it, to register task definitions that use it"},
	platform.CloudRun:      {"the Cloud Run service identity", "iam.serviceAccounts.actAs on it (roles/iam.serviceAccountUser), to deploy services and jobs that run as it"},
	platform.ContainerApps: {"a user-assigned managed identity on Container Apps", "Microsoft.ManagedIdentity/userAssignedIdentities/assign/action on it (Managed Identity Operator), to attach it to apps and jobs"},
}

// azureIdentityID is a user-assigned managed identity's resource ID.
func azureIdentityID(req Request, name string) string {
	return "/subscriptions/" + req.Target.Account + "/resourceGroups/" + req.Target.ResourceGroup +
		"/providers/Microsoft.ManagedIdentity/userAssignedIdentities/" + name
}

// GrantsToStack reports whether any managed need grants on its resource to
// the stack identity, which then exists, so that the application's
// Kubernetes service account can be federated to it.
func (r Resolution) GrantsToStack(cloud string) bool {
	for _, n := range r.Needs {
		if n.Provider != ProviderManaged {
			continue
		}
		if rc := findRecipe(n.Type, cloud); rc != nil && rc.grantsStack {
			return true
		}
	}
	return false
}

// renderIdentity writes the identity itself. On AWS a role needs to say who
// may take it, so the federation's trust is part of it.
func renderIdentity(w *hcl, req Request, id cloudIdentity) {
	u := id.workload
	switch id.cloud {
	case "aws":
		if id.platform == platform.ECS {
			w.comment("Taken by ECS tasks of this account and region as their task role. Which tasks is decided by")
			w.comment("who may pass it: registering a task definition with it needs iam:PassRole on it.")
			w.open(fmt.Sprintf("resource %q %q", id.kind, id.resource))
			w.attr("name", id.name)
			w.attr("description", shorten(id.description, 1000))
			heredoc(w, "assume_role_policy", jsonText(ecsTasksTrust(req)))
			w.close()
			return
		}
		cluster := awsARN(req, "eks", "cluster/"+u.Cluster)
		trust := map[string]any{
			"Version": "2012-10-17",
			"Statement": []any{map[string]any{
				"Sid":       "OnlyThe" + title(id.who) + "sServiceAccount",
				"Effect":    "Allow",
				"Principal": map[string]any{"Service": "pods.eks.amazonaws.com"},
				"Action":    []string{"sts:AssumeRole", "sts:TagSession"},
				"Condition": map[string]any{
					"StringEquals": map[string]string{
						"aws:SourceAccount":                         req.Target.Account,
						"aws:RequestTag/kubernetes-namespace":       u.Namespace,
						"aws:RequestTag/kubernetes-service-account": u.ServiceAccount,
					},
					"ArnEquals": map[string]string{"aws:SourceArn": cluster},
				},
			}},
		}
		w.comment(fmt.Sprintf("Taken through EKS Pod Identity by the %s's service account in this cluster only.", id.who))
		w.open(fmt.Sprintf("resource %q %q", id.kind, id.resource))
		w.attr("name", id.name)
		w.attr("description", shorten(id.description, 1000))
		heredoc(w, "assume_role_policy", jsonText(trust))
		w.close()
	case "gcp":
		if u != nil {
			w.comment(fmt.Sprintf("Taken through Workload Identity Federation for GKE by the %s's service account only.", id.who))
		}
		if id.platform == platform.CloudRun {
			w.comment("Cloud Run runs the stack's services and jobs as it, with no key. Deploying them")
			w.comment("needs iam.serviceAccounts.actAs on it.")
		}
		w.open(fmt.Sprintf("resource %q %q", id.kind, id.resource))
		w.attr("account_id", id.name)
		w.attr("display_name", shorten("Differently "+id.who+" of "+req.Stack, 100))
		w.attr("description", shorten(id.description, 256))
		w.close()
	case "azure":
		if u != nil {
			w.comment(fmt.Sprintf("Taken through Microsoft Entra Workload ID by the %s's service account only.", id.who))
		}
		if id.platform == platform.ContainerApps {
			w.comment("Attached to the stack's container apps and jobs. Attaching it needs")
			w.comment("Microsoft.ManagedIdentity/userAssignedIdentities/assign/action on it.")
		}
		w.open(fmt.Sprintf("resource %q %q", id.kind, id.resource))
		w.attr("name", id.name)
		w.attr("resource_group_name", req.Target.ResourceGroup)
		w.attr("location", req.Target.Location)
		w.attr("tags", labels(req))
		w.close()
	}
}

// ecsTasksTrust lets ECS tasks of the target's account and region take a
// role, as AWS writes a task role's trust.
func ecsTasksTrust(req Request) map[string]any {
	return map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{map[string]any{
			"Sid":       "ECSTasksOfThisAccountAndRegion",
			"Effect":    "Allow",
			"Principal": map[string]any{"Service": "ecs-tasks.amazonaws.com"},
			"Action":    "sts:AssumeRole",
			"Condition": map[string]any{
				"StringEquals": map[string]string{"aws:SourceAccount": req.Target.Account},
				"ArnLike":      map[string]string{"aws:SourceArn": awsARN(req, "ecs", "*")},
			},
		}},
	}
}

// renderFederation lets the identity's Kubernetes service account, and no
// other, take it. Nothing without one.
func renderFederation(w *hcl, req Request, id cloudIdentity) {
	u := id.workload
	if u == nil {
		return
	}
	w.blank()
	switch id.cloud {
	case "aws":
		w.open(fmt.Sprintf("resource \"aws_eks_pod_identity_association\" %q", id.resource))
		w.attr("cluster_name", u.Cluster)
		w.attr("namespace", u.Namespace)
		w.attr("service_account", u.ServiceAccount)
		w.attr("role_arn", expr(id.kind+"."+id.resource+".arn"))
		w.close()
	case "gcp":
		w.open(fmt.Sprintf("resource \"google_service_account_iam_member\" %q", id.resource))
		w.attr("service_account_id", expr(id.kind+"."+id.resource+".name"))
		w.attr("role", "roles/iam.workloadIdentityUser")
		w.attr("member", "serviceAccount:"+u.Pool+"["+u.Namespace+"/"+u.ServiceAccount+"]")
		w.close()
	case "azure":
		w.open(fmt.Sprintf("resource \"azurerm_federated_identity_credential\" %q", id.resource))
		w.attr("name", "kubernetes")
		w.attr("resource_group_name", req.Target.ResourceGroup)
		w.attr("parent_id", expr(id.kind+"."+id.resource+".id"))
		w.attr("audience", []string{"api://AzureADTokenExchange"})
		w.attr("issuer", u.Issuer)
		w.attr("subject", "system:serviceaccount:"+u.Namespace+":"+u.ServiceAccount)
		w.close()
	}
}

// GatewayAccount is the Kubernetes service account the S3 gateway of a
// managed bucket on Azure runs as on a cluster, and the name of its other
// objects: <stack>-<need>, as the container of the evaluation profile is.
func GatewayAccount(stack, role string) string { return stack + "-" + role }

// gatewayRoles are the managed buckets on Azure, whose S3 gateways take the
// stack identity on a cluster.
func gatewayRoles(req Request, res Resolution) []string {
	if req.Target.Cloud != "azure" || req.attaches() {
		return nil
	}
	var roles []string
	for _, n := range res.Needs {
		if n.Type == ObjectStorage && n.Provider == ProviderManaged && !nativeBlob(req, req.Needs[n.Role]) {
			roles = append(roles, n.Role)
		}
	}
	sort.Strings(roles)
	return roles
}

// checkBlobRole refuses a managed bucket on Azure applied by whoever may
// assign no role, such as a bootstrap's runner: the bucket gives the stack
// identity Storage Blob Data Contributor on its container.
func checkBlobRole(req Request, res Resolution) error {
	if req.Target.Cloud != "azure" || !req.SecretsRoleHeld {
		return nil
	}
	for _, n := range res.Needs {
		if n.Type == ObjectStorage && n.Provider == ProviderManaged {
			return refuse("Apply the stack as a person who may assign that role on the resource group (Role Based Access Control Administrator), or use `existing:`.",
				"Stack %s: a managed bucket on Azure gives the stack identity %s on its container, and whoever applies it here, a bootstrap's runner, may assign no role.", req.Stack, azureBlobRole)
		}
	}
	return nil
}

// checkGateway refuses a managed bucket on an Azure cluster whose gateway
// could not take the stack identity: the files would name no issuer or a
// service account that is not a Kubernetes name.
func checkGateway(req Request, res Resolution) error {
	roles := gatewayRoles(req, res)
	if len(roles) == 0 {
		return nil
	}
	if req.Gateway == nil {
		return refuse("Turn on the cluster's OIDC issuer and workload identity (`az aks update --enable-oidc-issuer --enable-workload-identity`), or use `existing:`.",
			"Stack %s: the S3 gateway of a managed bucket on Azure signs in as the stack identity through Entra Workload ID, and the cluster of target %s has no OIDC issuer Differently could read.", req.Stack, req.Target.Name)
	}
	for _, role := range roles {
		if err := checkWorkload(req, &Workload{Namespace: req.Gateway.Namespace, ServiceAccount: GatewayAccount(req.Stack, role), Issuer: req.Gateway.Issuer}, "S3 gateway of "+role); err != nil {
			return err
		}
	}
	return nil
}

// renderGatewayFederation lets the S3 gateway of each managed bucket on an
// Azure cluster take the stack identity, and reports whether there was
// one. Azure refuses two credentials of one identity written at once, so
// each waits for the one before.
func renderGatewayFederation(w *hcl, req Request, res Resolution, id cloudIdentity) bool {
	roles := gatewayRoles(req, res)
	if len(roles) == 0 || req.Gateway == nil {
		return false
	}
	previous := ""
	if id.workload != nil {
		// The application's own credential is written first.
		previous = id.resource
	}
	for _, role := range roles {
		resource := "gateway_" + role
		w.blank()
		w.comment("The S3 gateway of " + role + " signs in to its storage account as the stack identity.")
		w.open(fmt.Sprintf("resource \"azurerm_federated_identity_credential\" %q", resource))
		w.attr("name", "gateway-"+role)
		w.attr("resource_group_name", req.Target.ResourceGroup)
		w.attr("parent_id", expr(id.kind+"."+id.resource+".id"))
		w.attr("audience", []string{"api://AzureADTokenExchange"})
		w.attr("issuer", req.Gateway.Issuer)
		w.attr("subject", "system:serviceaccount:"+req.Gateway.Namespace+":"+GatewayAccount(req.Stack, role))
		if previous != "" {
			w.attr("depends_on", []expr{expr("azurerm_federated_identity_credential." + previous)})
		}
		w.close()
		previous = resource
	}
	return true
}

// renderStackIdentity writes the stack identity and its federation, when a
// need grants to it, and on a container service always, with what the
// platform attaches as an output. Each need writes its own grant.
func renderStackIdentity(w *hcl, req Request, res Resolution) error {
	if !res.GrantsToStack(req.Target.Cloud) && !req.attaches() {
		return nil
	}
	if err := checkApplication(req); err != nil {
		return err
	}
	if err := checkGateway(req, res); err != nil {
		return err
	}
	if err := checkBlobRole(req, res); err != nil {
		return err
	}
	id, ok := stackIdentity(req)
	if !ok {
		return nil
	}
	w.blank()
	if req.attaches() {
		w.raw(fmt.Sprintf("# The stack identity: %s attaches it to the stack's tasks, services and jobs.\n", req.Platform.Title()))
		w.raw("# Each need grants on its own resource to it.\n")
	} else {
		w.raw("# The stack identity: each need above grants on its own resource to it.\n")
	}
	renderIdentity(w, req, id)
	renderFederation(w, req, id)
	gateways := renderGatewayFederation(w, req, res, id)
	// On Azure the client ID a service account names is Azure's, known
	// once the identity is made: the output gives it back.
	if req.attaches() || gateways || (req.Target.Cloud == "azure" && id.workload != nil) {
		renderAttached(w, id)
	}
	return nil
}

// renderAttached writes what the container service attaches, which
// AttachedIdentity reads back. Nothing in it is a secret.
func renderAttached(w *hcl, id cloudIdentity) {
	ref := id.kind + "." + id.resource
	w.blank()
	w.open(fmt.Sprintf("output %q", attachedOutput))
	w.raw(w.indent() + "value = {\n")
	switch id.cloud {
	case "aws":
		w.raw(w.indent() + "  arn = " + ref + ".arn\n")
	case "gcp":
		w.raw(w.indent() + "  email = " + ref + ".email\n")
	case "azure":
		w.raw(w.indent() + "  id           = " + ref + ".id\n")
		w.raw(w.indent() + "  client_id    = " + ref + ".client_id\n")
		w.raw(w.indent() + "  principal_id = " + ref + ".principal_id\n")
	}
	w.raw(w.indent() + "}\n")
	w.close()
}

// StackIdentity is the stack identity the application's Kubernetes service
// account takes, and what that service account must carry to take it. ok is
// false when there is none to take: no need grants to it, or the request
// names no service account. On a container service it is the identity the
// platform attaches, always there, and the right whoever deploys the stack
// needs on it; the Azure client ID is known once apply made it
// (AttachedIdentity). It runs nothing.
func (e *Engine) StackIdentity(req Request) (id Identity, ok bool, err error) {
	res, err := e.Resolve(req)
	if err != nil {
		return Identity{}, false, err
	}
	if req.attaches() {
		s, _ := stackIdentity(req)
		a := attachment[req.Platform]
		id = Identity{Product: a.product, DeployerNeeds: a.right}
		switch req.Target.Cloud {
		case "aws":
			id.Name = awsRoleARN(req, s.name)
		case "gcp":
			id.Name = stackAccountEmail(req)
		case "azure":
			id.Name = azureIdentityID(req, s.name)
		}
		return id, true, nil
	}
	if req.Application == nil || !res.GrantsToStack(req.Target.Cloud) {
		return Identity{}, false, nil
	}
	s, ok := stackIdentity(req)
	if !ok {
		return Identity{}, false, nil
	}
	id = Identity{Product: identityProduct[req.Target.Cloud], Name: s.name, Made: true}
	switch req.Target.Cloud {
	case "gcp":
		id.Name = stackAccountEmail(req)
		id.Annotations = map[string]string{"iam.gke.io/gcp-service-account": id.Name}
	case "aws":
		// EKS Pod Identity associates the role with the service account in
		// the cluster: the service account carries nothing.
		id.Name = awsRoleARN(req, s.name)
	case "azure":
		// The pods already carry Entra Workload ID's label (the command
		// line checked); the service account names the client ID, which
		// Azure gives the identity when it is made (ApplicationIdentity).
		id.Made = false
		id.PodLabels = map[string]string{"azure.workload.identity/use": "true"}
	default:
		return Identity{}, false, refuse("", "The stack identity on cloud %q has no need that grants to it yet.", req.Target.Cloud)
	}
	return id, true, nil
}

// ApplicationIdentity is StackIdentity with, on an Azure cluster, the
// client ID the application's service account names, read from the needs'
// state once an apply made the identity. Before that Made is false and the
// annotations are empty, as UpdaterIdentity's are. It changes nothing.
func (e *Engine) ApplicationIdentity(ctx context.Context, req Request) (Identity, bool, error) {
	id, ok, err := e.StackIdentity(req)
	if err != nil || !ok || id.Made || req.Target.Cloud != "azure" || req.attaches() {
		return id, ok, err
	}
	exists, err := e.stateExists(ctx, req)
	if err != nil || !exists {
		return id, ok, err
	}
	a, err := e.AttachedIdentity(ctx, req)
	if refusal := (*Refusal)(nil); errors.As(err, &refusal) {
		// Not made yet: the state holds no identity.
		return id, ok, nil
	}
	if err != nil {
		return id, ok, err
	}
	id.Annotations = map[string]string{"azure.workload.identity/client-id": a.ClientID}
	id.Made = true
	return id, ok, nil
}

// MakesStackIdentity reports whether the plan creates the stack identity.
func (p Plan) MakesStackIdentity(req Request) bool {
	address := identityKind[req.Target.Cloud] + "." + stackResource
	for _, c := range p.Changes {
		if c.Address == address && c.Action == ActionCreate {
			return true
		}
	}
	return false
}

// AttachedIdentity is the stack identity a container service attaches, as
// the needs' state output stack_identity holds it once apply made it. No
// field is a secret.
type AttachedIdentity struct {
	// ARN is the IAM role's ARN, on AWS: every task's task role.
	ARN string `json:"arn,omitempty"`
	// Email is the Google service account's email, on Google Cloud: the
	// service account every service and job runs as.
	Email string `json:"email,omitempty"`
	// ID, ClientID and PrincipalID are the user-assigned managed
	// identity's, on Azure. Every app and job carries ID, and gets
	// ClientID as AZURE_CLIENT_ID, which the Azure SDKs read to pick it.
	ID          string `json:"id,omitempty"`
	ClientID    string `json:"client_id,omitempty"`
	PrincipalID string `json:"principal_id,omitempty"`
}

// AttachedIdentity reads the stack identity from the needs' state: what a
// container service attaches, or on an Azure cluster what the S3 gateways'
// service accounts name. It needs the tool, or in the updater the cloud's
// CLI, and a state an apply has written; it changes nothing.
func (e *Engine) AttachedIdentity(ctx context.Context, req Request) (AttachedIdentity, error) {
	gateway := req.Target.Cloud == "azure" && (req.Gateway != nil || req.Application != nil)
	if !req.attaches() && !gateway {
		return AttachedIdentity{}, refuse("", "Stack %s runs on a cluster, where the stack identity is federated to the application's service account, not attached.", req.Stack)
	}
	res, err := e.Resolve(req)
	if err != nil {
		return AttachedIdentity{}, err
	}
	var outputs map[string]json.RawMessage
	if e.InCluster {
		outputs, err = e.readStateOutputs(ctx, req)
	} else {
		outputs, err = e.outputsOf(ctx, req, e.dir(req), func() (map[string][]byte, error) {
			_, files, err := e.render(req, res)
			return files, err
		})
	}
	if err != nil {
		return AttachedIdentity{}, err
	}
	raw, ok := outputs[attachedOutput]
	if !ok {
		return AttachedIdentity{}, refuse("Run `differently apply` first.", "The stack identity of stack %s has not been made on %s yet.", req.Stack, req.Target.Name)
	}
	var a AttachedIdentity
	if err := json.Unmarshal(raw, &a); err != nil {
		return AttachedIdentity{}, fmt.Errorf("the %s output is not an object", attachedOutput)
	}
	if map[string]bool{"aws": a.ARN == "", "gcp": a.Email == "", "azure": a.ID == "" || a.ClientID == "" || a.PrincipalID == ""}[req.Target.Cloud] {
		return AttachedIdentity{}, fmt.Errorf("the %s output of stack %s on %s lacks the identity's IDs", attachedOutput, req.Stack, req.Target.Name)
	}
	return a, nil
}

// checkApplication refuses an application service account the files could
// not name exactly. A request with none is fine: the stack identity is then
// federated to nothing.
func checkApplication(req Request) error {
	if req.Application == nil {
		return nil
	}
	return checkWorkload(req, req.Application, "application")
}

func title(s string) string {
	if s == "" {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}

// StackIdentityOnCluster reports whether a stack on a cluster gets its
// identity, from what it uses alone: a need grants to it and, on AWS and
// Azure, the chart names a Kubernetes service account to take it. On Google
// Cloud the identity holds its buckets' key, so it is made either way. It
// runs nothing and reads no cluster: whether the cluster lets the service
// account take the identity is known only when the cluster is read.
func (r Resolution) StackIdentityOnCluster(cloud string, serviceAccount bool) bool {
	if !r.GrantsToStack(cloud) {
		return false
	}
	req := Request{Target: Target{Cloud: cloud}}
	if serviceAccount {
		req.Application = &Workload{}
	}
	if cloud == "azure" {
		// A managed bucket's S3 gateway takes it.
		req.Gateway = &Workload{}
	}
	_, ok := stackIdentity(req)
	return ok
}
