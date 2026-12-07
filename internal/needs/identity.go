package needs

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// The stack identity: one identity on the target's cloud for each stack,
// which every managed need grants on its own resource. A bucket grants it
// today (recipe.grantsStack); a database or a cache can grant it the same
// way later. Making it and granting to it are the same wherever the stack
// runs. Where its workloads take it is a layer on top: on a cluster it is
// federated to the Kubernetes service account the chart's pods run as
// (Request.Application), through the cloud's workload identity; a container
// service attaches it as the task role, the service's service account or
// the app's managed identity, with no federation.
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

// stackIdentity is the request's stack identity. On Google Cloud it always
// exists, because the stack's buckets' HMAC key is its own. On AWS and
// Azure it exists when there is something to take it: on a cluster, the
// application's Kubernetes service account. ok is false when there is none.
func stackIdentity(req Request) (cloudIdentity, bool) {
	id := cloudIdentity{
		cloud: req.Target.Cloud, resource: stackResource, kind: identityKind[req.Target.Cloud], who: "application",
		description: shorten("The application of stack "+req.Stack+" on "+req.Target.Name+": what its needs grant it. Managed by differently.", 256),
		workload:    req.Application,
	}
	switch req.Target.Cloud {
	case "gcp":
		id.name = stackAccount(req)
		return id, true
	case "aws":
		id.name = nameWithin(req, "app", 64)
	case "azure":
		id.name = nameWithin(req, "app", 60)
	default:
		return cloudIdentity{}, false
	}
	return id, req.Application != nil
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
		w.open(fmt.Sprintf("resource %q %q", id.kind, id.resource))
		w.attr("account_id", id.name)
		w.attr("display_name", shorten("Differently "+id.who+" of "+req.Stack, 100))
		w.attr("description", shorten(id.description, 256))
		w.close()
	case "azure":
		w.comment(fmt.Sprintf("Taken through Microsoft Entra Workload ID by the %s's service account only.", id.who))
		w.open(fmt.Sprintf("resource %q %q", id.kind, id.resource))
		w.attr("name", id.name)
		w.attr("resource_group_name", req.Target.ResourceGroup)
		w.attr("location", req.Target.Location)
		w.attr("tags", labels(req))
		w.close()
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

// renderStackIdentity writes the stack identity and its federation, when a
// need grants to it. Each need writes its own grant.
func renderStackIdentity(w *hcl, req Request, res Resolution) error {
	if !res.GrantsToStack(req.Target.Cloud) {
		return nil
	}
	if err := checkApplication(req); err != nil {
		return err
	}
	id, ok := stackIdentity(req)
	if !ok {
		return nil
	}
	w.blank()
	w.raw("# The stack identity: each need above grants on its own resource to it.\n")
	renderIdentity(w, req, id)
	renderFederation(w, req, id)
	return nil
}

// StackIdentity is the stack identity the application's Kubernetes service
// account takes, and what that service account must carry to take it. ok is
// false when there is none to take: no need grants to it, or the request
// names no service account. It runs nothing.
func (e *Engine) StackIdentity(req Request) (id Identity, ok bool, err error) {
	res, err := e.Resolve(req)
	if err != nil || req.Application == nil || !res.GrantsToStack(req.Target.Cloud) {
		return Identity{}, false, err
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
	default:
		return Identity{}, false, refuse("", "The stack identity on cloud %q has no need that grants to it yet.", req.Target.Cloud)
	}
	return id, true, nil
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
