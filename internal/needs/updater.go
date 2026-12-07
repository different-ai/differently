package needs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/different-ai/differently/internal/rights"
	"github.com/different-ai/differently/internal/tfrun"
)

// The stack's updater in its cluster (docs/stacks/updates.md) reaches the
// cloud through the cluster's own workload identity: EKS Pod Identity on AWS,
// Workload Identity Federation for GKE on Google Cloud, Microsoft Entra
// Workload ID on Azure. Only the updater's Kubernetes service account can
// take the identity, and it may do what one update of the stack does with
// the needs and nothing more:
//
//   - read one object, the state of the stack's needs, for their connections;
//   - snapshot each of its databases before the update;
//   - read each need's password, to write it into the stack's Secret.
//
// The updater plans and applies nothing. It renders the needs again and
// compares them with the fingerprint a person's apply left (Fingerprint):
// when they differ, the update waits for a person.
//
// The identity itself is Terraform in a state of its own beside the needs',
// stacks/<stack>/updater.tfstate, which a person's apply writes and which
// the updater never reads.

// Updater is the stack's updater in its cluster, which the identity is for.
type Updater struct {
	Namespace      string // the stack's namespace
	ServiceAccount string // the updater's Kubernetes service account
	// Cluster is the EKS cluster's name on AWS: the Pod Identity association
	// is made in it, and the role trusts only it.
	Cluster string
	// Pool is the cluster's workload identity pool on Google Cloud,
	// PROJECT.svc.id.goog.
	Pool string
	// Issuer is the cluster's OIDC issuer on Azure, whose tokens for the
	// service account Entra exchanges.
	Issuer string
}

// Identity is what the updater's service account takes, as the cluster
// needs to know it.
type Identity struct {
	// Product is the cloud's name for the mechanism.
	Product string
	// Name is the role's ARN, the service account's email or the managed
	// identity's name.
	Name string
	// Annotations go on the Kubernetes service account.
	Annotations map[string]string
	// PodLabels go on the updater's pods.
	PodLabels map[string]string
	// Made is false until an apply made it. On Azure the client ID is only
	// known then, and the annotations wait for it.
	Made bool
}

// Products by cloud.
var identityProduct = map[string]string{
	"aws":   "EKS Pod Identity",
	"gcp":   "Workload Identity Federation for GKE",
	"azure": "Microsoft Entra Workload ID",
}

// IdentityProduct is the cloud's name for workload identity, "" for a cloud
// without one here.
func IdentityProduct(cloud string) string { return identityProduct[cloud] }

// grant is what the updater may do with one need, in its cloud's terms. The
// recipe that creates the need writes it: only it knows the names.
type grant struct {
	// does says it in words: "snapshot it, read its password".
	does  string
	aws   []AWSStatement
	gcp   *gcpGrant
	azure []azureGrant
}

// AWSStatement is one statement of an IAM policy.
type AWSStatement struct {
	Sid       string                       `json:"Sid"`
	Effect    string                       `json:"Effect"`
	Action    []string                     `json:"Action"`
	Resource  []string                     `json:"Resource"`
	Condition map[string]map[string]string `json:"Condition,omitempty"`
}

func allow(sid string, actions []string, resources ...string) AWSStatement {
	return AWSStatement{Sid: sid, Effect: "Allow", Action: actions, Resource: resources}
}

// gcpGrant is a need's part of the stack's custom role, which is bound with
// a condition naming the resources, and the secrets read through a binding
// on each.
type gcpGrant struct {
	permissions []string
	resources   []string // resource.name values the condition allows
	secrets     []string // Secret Manager secret IDs
}

// azureGrant is one role assignment at one resource's scope: a built-in
// role, or the actions of the stack's custom role.
type azureGrant struct {
	scope   string
	role    string
	actions []string
	what    string // the resource, for the assignment's description
}

// awsPartition is the partition of a region's ARNs.
func awsPartition(region string) string {
	switch {
	case strings.HasPrefix(region, "cn-"):
		return "aws-cn"
	case strings.HasPrefix(region, "us-gov-"):
		return "aws-us-gov"
	}
	return "aws"
}

// awsARN builds an ARN in the target's partition, region and account.
func awsARN(req Request, service, resource string) string {
	return fmt.Sprintf("arn:%s:%s:%s:%s:%s", awsPartition(req.Target.Location), service, req.Target.Location, req.Target.Account, resource)
}

// snapshotPrefix is how the name of every snapshot Snapshot takes of a
// resource begins: shorten keeps at most limit-7 characters of it.
func snapshotPrefix(name string) string {
	if len(name) > 56 {
		name = strings.TrimRight(name[:56], "-")
	}
	return name
}

// rdsGrant is an RDS database's: wait for it, snapshot it, read the password
// RDS keeps in Secrets Manager, which carries the instance's ARN as a tag.
func rdsGrant(c renderContext) *grant {
	db := awsARN(c.req, "rds", "db:"+c.name)
	return &grant{
		does: "snapshot it, read its password",
		aws: []AWSStatement{
			allow(sid(c.role, "Instance"), []string{"rds:DescribeDBInstances", "rds:CreateDBSnapshot"}, db),
			allow(sid(c.role, "Snapshots"), []string{"rds:CreateDBSnapshot", "rds:DescribeDBSnapshots", "rds:AddTagsToResource"},
				awsARN(c.req, "rds", "snapshot:"+snapshotPrefix(c.name)+"*")),
			{Sid: sid(c.role, "Password"), Effect: "Allow", Action: []string{"secretsmanager:GetSecretValue"},
				Resource:  []string{awsARN(c.req, "secretsmanager", "secret:rds!db-*")},
				Condition: map[string]map[string]string{"StringEquals": {"secretsmanager:ResourceTag/aws:rds:primaryDBInstanceArn": db}}},
		},
	}
}

// sid is a statement's ID: letters and digits only.
func sid(role, what string) string {
	var b strings.Builder
	upper := true
	for _, r := range role {
		switch {
		case r == '-':
			upper = true
		case upper:
			b.WriteString(strings.ToUpper(string(r)))
			upper = false
		default:
			b.WriteRune(r)
		}
	}
	return b.String() + what
}

// cloudSQLGrant is a Cloud SQL instance's: take a backup and wait for it,
// read the password the recipe keeps in Secret Manager.
func cloudSQLGrant(c renderContext) *grant {
	return &grant{
		does: "take a backup, read its password",
		gcp: &gcpGrant{
			permissions: []string{"cloudsql.backupRuns.create", "cloudsql.backupRuns.get", "cloudsql.instances.get"},
			resources:   []string{"projects/" + c.req.Target.Account + "/instances/" + c.name},
			secrets:     []string{c.name + "-password"},
		},
	}
}

// azureID is a resource's ID in the target's resource group.
func azureID(req Request, provider string) string {
	return "/subscriptions/" + req.Target.Account + "/resourceGroups/" + req.Target.ResourceGroup + "/providers/" + provider
}

// flexibleServerGrant is an Azure Database flexible server's: take a backup,
// read the password from the role's own Key Vault.
func flexibleServerGrant(c renderContext, namespace string) *grant {
	server := azureServerName(c.req, c.name)
	vault := azureVaultName(c.req, c.name)
	return &grant{
		does: "take a backup, read its password",
		azure: []azureGrant{
			{scope: azureID(c.req, namespace+"/flexibleServers/"+server), what: "the " + c.role + " server",
				actions: []string{namespace + "/flexibleServers/read", namespace + "/flexibleServers/backups/read", namespace + "/flexibleServers/backups/write"}},
			{scope: azureID(c.req, "Microsoft.KeyVault/vaults/"+vault), role: "Key Vault Secrets User", what: "the " + c.role + "'s Key Vault"},
		},
	}
}

// rendering the identity

// updaterName is the name the identity's resources share.
func updaterName(req Request, limit int) string { return nameWithin(req, "updater", limit) }

func updaterDir(e *Engine, req Request) string {
	return filepath.Join(e.CacheDir, "rendered", req.Target.Name, "updaters", req.Stack)
}

const updaterKey = "updater"

var (
	kubeNameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	issuerRE   = regexp.MustCompile(`^https://[A-Za-z0-9._~:/-]{1,500}$`)
	poolRE     = regexp.MustCompile(`^[a-z][a-z0-9.:-]{2,100}\.svc\.id\.goog$`)
)

// UpdaterRefusal says why the stack's needs cannot be given to its updater
// in the cluster, "" when they can. It runs nothing.
func (e *Engine) UpdaterRefusal(req Request) string {
	if identityProduct[req.Target.Cloud] == "" {
		return fmt.Sprintf("target %s is on %q, where Differently gives a pod no cloud identity", req.Target.Name, req.Target.Cloud)
	}
	res, err := e.Resolve(req)
	if err != nil {
		return err.Error()
	}
	for _, n := range res.Needs {
		if n.Provider != ProviderManaged {
			continue
		}
		r := findRecipe(n.Type, req.Target.Cloud)
		if r.updater == nil {
			return fmt.Sprintf("needs.%s is %s, and %s", n.Role, r.product, r.noUpdater)
		}
	}
	return ""
}

// grants are the stack's managed needs' grants, by role.
func updaterGrants(req Request, res Resolution) (map[string]*grant, error) {
	out := map[string]*grant{}
	for _, n := range res.Needs {
		if n.Provider != ProviderManaged {
			continue
		}
		r := findRecipe(n.Type, req.Target.Cloud)
		if r.updater == nil {
			return nil, refuse("Run the updater on a machine of yours instead: `updates.runner: external`.", "needs.%s is %s, and %s.", n.Role, r.product, r.noUpdater)
		}
		out[n.Role] = r.updater(renderContext{req: req, role: n.Role, need: n, name: r.nameOf(req, n.Role), recipe: r, version: n.Version})
	}
	return out, nil
}

func checkUpdater(req Request) error {
	u := req.Updater
	if !kubeNameRE.MatchString(u.Namespace) || !kubeNameRE.MatchString(u.ServiceAccount) {
		return refuse("", "The updater's namespace %q and service account %q must be Kubernetes names.", u.Namespace, u.ServiceAccount)
	}
	switch req.Target.Cloud {
	case "aws":
		if u.Cluster == "" || !idRE.MatchString(u.Cluster) {
			return refuse("", "Target %s names no EKS cluster for the updater's Pod Identity association.", req.Target.Name)
		}
	case "gcp":
		if !poolRE.MatchString(u.Pool) {
			return refuse("", "Target %s names no workload identity pool for the updater.", req.Target.Name)
		}
	case "azure":
		if !issuerRE.MatchString(u.Issuer) {
			return refuse("", "Target %s names no OIDC issuer for the updater's federated credential.", req.Target.Name)
		}
		if req.Target.ResourceGroup == "" {
			return refuse("", "Target %s names no resourceGroup for the updater's managed identity.", req.Target.Name)
		}
	}
	return nil
}

// renderUpdaterFiles writes the identity's Terraform. With no updater asked
// for, the configuration holds only its providers: planning it removes what
// an earlier apply made.
func renderUpdaterFiles(req Request, res Resolution) (map[string][]byte, error) {
	var scope UpdaterScope
	if req.Updater != nil {
		if err := checkUpdater(req); err != nil {
			return nil, err
		}
		var err error
		if scope, err = updaterScope(req, res); err != nil {
			return nil, err
		}
	}
	w := &hcl{}
	w.raw(generatedHeader)
	w.raw(fmt.Sprintf("# The cloud identity of the updater of stack %s (installation %s, target %s) in its cluster.\n\n", req.Stack, req.Installation, req.Target.Name))
	providers := map[string]providerPin{}
	switch req.Target.Cloud {
	case "aws":
		providers["aws"] = providerPin{"hashicorp/aws", awsProvider}
	case "gcp":
		providers["google"] = providerPin{"hashicorp/google", googleProvider}
		providers["random"] = providerPin{"hashicorp/random", randomProvider}
	case "azure":
		providers["azurerm"] = providerPin{"hashicorp/azurerm", azurermProvider}
	default:
		return nil, refuse("", "There is no workload identity for cloud %q.", req.Target.Cloud)
	}
	w.open("terraform")
	w.attr("required_version", ">= "+ToolFloor)
	w.open("required_providers")
	for _, name := range sortedPins(providers) {
		w.raw(fmt.Sprintf("%s%s = { source = %s, version = %s }\n", w.indent(), name, quote(providers[name].source), quote(providers[name].version)))
	}
	w.close()
	w.raw(w.indent() + "backend " + quote(backendType(req.Target.Cloud)) + " {}\n")
	w.close()
	w.blank()
	switch req.Target.Cloud {
	case "aws":
		w.open(`provider "aws"`)
		w.attr("region", req.Target.Location)
		w.attr("allowed_account_ids", []string{req.Target.Account})
		w.open("default_tags")
		w.attr("tags", labels(req))
		w.close()
		w.close()
	case "gcp":
		w.open(`provider "google"`)
		w.attr("project", req.Target.Account)
		w.attr("region", gcpRegion(req.Target.Location))
		w.attr("user_project_override", true)
		w.attr("billing_project", req.Target.Account)
		w.attr("default_labels", labels(req))
		w.close()
	case "azure":
		w.open(`provider "azurerm"`)
		w.attr("subscription_id", req.Target.Account)
		w.attr("resource_provider_registrations", "none")
		w.raw(w.indent() + "features {}\n")
		w.close()
	}
	w.blank()
	w.open(`variable "differently_tool"`)
	w.attr("type", expr("string"))
	w.close()
	w.blank()
	w.open(`output "differently_tool"`)
	w.attr("value", expr("var.differently_tool"))
	w.close()
	if req.Updater != nil {
		w.blank()
		switch req.Target.Cloud {
		case "aws":
			renderUpdaterAWS(w, req, scope)
		case "gcp":
			renderUpdaterGCP(w, req, scope)
		case "azure":
			renderUpdaterAzure(w, req, scope)
		}
	}
	backend, err := renderBackendFor(req, updaterKey)
	if err != nil {
		return nil, err
	}
	return map[string][]byte{mainFile: []byte(w.String()), backendFile: backend}, nil
}

// heredoc writes a JSON document or a condition as a heredoc attribute.
func heredoc(w *hcl, key, text string) {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "${", "$${"), "%{", "%%{")
	w.raw(fmt.Sprintf("%s%s = <<-EOT\n", w.indent(), key))
	for _, line := range strings.Split(text, "\n") {
		w.raw(w.indent() + "  " + line + "\n")
	}
	w.raw(w.indent() + "EOT\n")
}

func jsonText(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err) // only maps, slices and strings
	}
	return string(b)
}

// UpdaterScope is what the updater of a stack may do on the target's cloud,
// in that cloud's terms, whichever identity carries it: read the needs'
// state, and what each managed need's recipe grants on that need alone.
// The identity a Kubernetes service account takes through the cloud's
// workload identity (renderUpdaterAWS, renderUpdaterGCP, renderUpdaterAzure)
// is one layer on top of it; an identity of a job's own, such as an ECS task
// role, a Cloud Run job's service account or a Container Apps managed
// identity, can carry the same scope through renderScope.
type UpdaterScope struct {
	Cloud string
	// Does says it in words, need by need.
	Does string
	// AWS: the statements of one IAM policy, the state object's first.
	AWSStatements []AWSStatement
	// Google Cloud: Object Viewer on one object of the state bucket; a
	// custom role's permissions, granted on the project with a condition
	// on these resource names; and Secret Accessor on each secret.
	GCPStateBucket, GCPStateObject string
	GCPPermissions, GCPResources   []string
	GCPSecrets                     []GCPSecret
	// Azure: Storage Blob Data Reader on the state container, with a
	// condition on one blob; a custom role's actions; and role assignments,
	// each at one resource.
	AzureStateContainer, AzureStateBlob string
	AzureActions                        []string
	AzureAssignments                    []AzureAssignment
}

// GCPSecret is a Secret Manager secret the updater reads, by the need it
// belongs to.
type GCPSecret struct{ Role, ID string }

// AzureAssignment is one role assignment at one resource's scope: a
// built-in role, or the scope's custom role when Role is "".
type AzureAssignment struct {
	Name, Scope, Role, What string
}

// UpdaterScope is the scope of the request's stack's updater. It refuses a
// stack with a managed need whose recipe grants nothing (UpdaterRefusal).
func (e *Engine) UpdaterScope(req Request) (UpdaterScope, error) {
	res, err := e.Resolve(req)
	if err != nil {
		return UpdaterScope{}, err
	}
	return updaterScope(req, res)
}

func updaterScope(req Request, res Resolution) (UpdaterScope, error) {
	grants, err := updaterGrants(req, res)
	if err != nil {
		return UpdaterScope{}, err
	}
	roles := sortedGrantRoles(grants)
	s := UpdaterScope{Cloud: req.Target.Cloud}
	parts := []string{"read the state of its needs"}
	for _, role := range roles {
		parts = append(parts, role+": "+grants[role].does)
	}
	s.Does = strings.Join(parts, "; ")
	switch req.Target.Cloud {
	case "aws":
		s.AWSStatements = []AWSStatement{allow("NeedsState", []string{"s3:GetObject"},
			fmt.Sprintf("arn:%s:s3:::%s/%s", awsPartition(req.Target.Location), StateBucket(req), stateKey(req)))}
		for _, role := range roles {
			s.AWSStatements = append(s.AWSStatements, grants[role].aws...)
		}
	case "gcp":
		s.GCPStateBucket, s.GCPStateObject = StateBucket(req), gcsPrefixFor(req, "needs")+"/default.tfstate"
		for _, role := range roles {
			g := grants[role].gcp
			for _, p := range g.permissions {
				if !slices.Contains(s.GCPPermissions, p) {
					s.GCPPermissions = append(s.GCPPermissions, p)
				}
			}
			s.GCPResources = append(s.GCPResources, g.resources...)
			for _, id := range g.secrets {
				s.GCPSecrets = append(s.GCPSecrets, GCPSecret{role, id})
			}
		}
		sort.Strings(s.GCPPermissions)
	case "azure":
		group := "/subscriptions/" + req.Target.Account + "/resourceGroups/" + req.Target.ResourceGroup
		s.AzureStateContainer = group + "/providers/Microsoft.Storage/storageAccounts/" + StateBucket(req) + "/blobServices/default/containers/" + azureStateContainer
		s.AzureStateBlob = stateKey(req)
		for _, role := range roles {
			for i, g := range grants[role].azure {
				for _, a := range g.actions {
					if !slices.Contains(s.AzureActions, a) {
						s.AzureActions = append(s.AzureActions, a)
					}
				}
				s.AzureAssignments = append(s.AzureAssignments, AzureAssignment{Name: fmt.Sprintf("%s_%d", role, i), Scope: g.scope, Role: g.role, What: g.what})
			}
		}
		sort.Strings(s.AzureActions)
	}
	return s, nil
}

// renderScope writes the scope's grants for one principal, given as
// Terraform expressions: on AWS the role's ID; on Google Cloud the service
// account's member; on Azure the identity's principal ID, with a name for
// its custom role. Each resource's name starts with prefix.
func renderScope(w *hcl, req Request, s UpdaterScope, prefix, principal, name string) {
	switch s.Cloud {
	case "aws":
		w.comment("What one update of the stack does with its needs, and nothing more.")
		w.open(fmt.Sprintf("resource \"aws_iam_role_policy\" %q", prefix))
		w.attr("name", "update")
		w.attr("role", expr(principal))
		heredoc(w, "policy", jsonText(map[string]any{"Version": "2012-10-17", "Statement": s.AWSStatements}))
		w.close()
	case "gcp":
		w.comment("The bucket is shared with the cluster and the other stacks: the condition names the one object.")
		w.open(fmt.Sprintf("resource \"google_storage_bucket_iam_member\" %q", prefix))
		w.attr("bucket", s.GCPStateBucket)
		w.attr("role", "roles/storage.objectViewer")
		w.attr("member", expr(principal))
		w.open("condition")
		w.attr("title", shorten("The needs state of "+req.Stack, 100))
		w.attr("expression", fmt.Sprintf(`resource.name == "projects/_/buckets/%s/objects/%s"`, s.GCPStateBucket, s.GCPStateObject))
		w.close()
		w.close()
		if len(s.GCPPermissions) > 0 {
			sum := sha256.Sum256([]byte(req.Installation + "/" + req.Target.Name + "/" + req.Stack))
			var clauses []string
			for _, r := range s.GCPResources {
				clauses = append(clauses, fmt.Sprintf(`resource.name == "%s" || resource.name.startsWith("%s/")`, r, r))
			}
			w.blank()
			w.comment("A deleted role's ID cannot be used again for weeks, so each one made has a new suffix.")
			w.open(fmt.Sprintf("resource \"random_id\" %q", prefix))
			w.attr("byte_length", 4)
			w.close()
			w.blank()
			w.open(fmt.Sprintf("resource \"google_project_iam_custom_role\" %q", prefix))
			w.attr("role_id", expr(`"differentlyUpdater_`+hex.EncodeToString(sum[:])[:12]+`_${random_id.`+prefix+`.hex}"`))
			w.attr("title", shorten("Differently updater of "+req.Stack, 100))
			w.attr("description", shorten(updaterDescription(req, s), 256))
			w.attr("permissions", s.GCPPermissions)
			w.close()
			w.blank()
			w.comment("Cloud SQL has no policy of its own on an instance: the role is the project's, and the condition names the instances.")
			w.open(fmt.Sprintf("resource \"google_project_iam_member\" %q", prefix))
			w.attr("project", req.Target.Account)
			w.attr("role", expr("google_project_iam_custom_role."+prefix+".name"))
			w.attr("member", expr(principal))
			w.open("condition")
			w.attr("title", shorten("The needs of "+req.Stack, 100))
			w.attr("expression", strings.Join(clauses, " || "))
			w.close()
			w.close()
		}
		for _, secret := range s.GCPSecrets {
			w.blank()
			w.open(fmt.Sprintf("resource \"google_secret_manager_secret_iam_member\" %q", prefix+"_"+secret.Role))
			w.attr("project", req.Target.Account)
			w.attr("secret_id", secret.ID)
			w.attr("role", "roles/secretmanager.secretAccessor")
			w.attr("member", expr(principal))
			w.close()
		}
	case "azure":
		group := "/subscriptions/" + req.Target.Account + "/resourceGroups/" + req.Target.ResourceGroup
		w.comment("The container is shared with the cluster and the other stacks: the condition names the one blob.")
		w.open(fmt.Sprintf("resource \"azurerm_role_assignment\" %q", prefix+"_state"))
		w.attr("scope", s.AzureStateContainer)
		w.attr("role_definition_name", "Storage Blob Data Reader")
		w.attr("principal_id", expr(principal))
		w.attr("principal_type", "ServicePrincipal")
		w.attr("description", shorten("The needs state of "+req.Stack, 1000))
		w.attr("condition_version", "2.0")
		heredoc(w, "condition", azureBlobCondition(s.AzureStateBlob))
		w.close()
		if len(s.AzureActions) > 0 {
			sum := sha256.Sum256([]byte(req.Target.Account + "/" + req.Target.ResourceGroup))
			w.blank()
			w.comment("Azure has no built-in role this narrow. It is assigned at each resource below, never at the group.")
			w.open(fmt.Sprintf("resource \"azurerm_role_definition\" %q", prefix))
			w.attr("name", "Differently updater "+name+" "+hex.EncodeToString(sum[:])[:6])
			w.attr("scope", group)
			w.attr("description", shorten(updaterDescription(req, s), 1000))
			w.open("permissions")
			w.attr("actions", s.AzureActions)
			w.close()
			w.attr("assignable_scopes", []string{group})
			w.close()
		}
		for _, a := range s.AzureAssignments {
			w.blank()
			w.open(fmt.Sprintf("resource \"azurerm_role_assignment\" %q", prefix+"_"+a.Name))
			w.attr("scope", a.Scope)
			if a.Role != "" {
				w.attr("role_definition_name", a.Role)
			} else {
				w.attr("role_definition_id", expr("azurerm_role_definition."+prefix+".role_definition_resource_id"))
			}
			w.attr("principal_id", expr(principal))
			w.attr("principal_type", "ServicePrincipal")
			w.attr("description", shorten(a.What+" of "+req.Stack, 1000))
			w.close()
		}
	}
}

// updaterDescription is the identity's description: what it may do, need
// by need.
func updaterDescription(req Request, s UpdaterScope) string {
	return fmt.Sprintf("Updater of stack %s in its cluster: %s", req.Stack, s.Does)
}

func sortedGrantRoles(grants map[string]*grant) []string {
	roles := make([]string, 0, len(grants))
	for role := range grants {
		roles = append(roles, role)
	}
	sort.Strings(roles)
	return roles
}

// The layer on top: the identity a Kubernetes service account takes
// through the cloud's workload identity, and the scope given to it.

func renderUpdaterAWS(w *hcl, req Request, scope UpdaterScope) {
	u := req.Updater
	cluster := awsARN(req, "eks", "cluster/"+u.Cluster)
	trust := map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{map[string]any{
			"Sid":       "OnlyTheUpdatersServiceAccount",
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
	w.comment("Taken through EKS Pod Identity by the updater's service account in this cluster only.")
	w.open(`resource "aws_iam_role" "differently_updater"`)
	w.attr("name", updaterName(req, 64))
	w.attr("description", shorten(updaterDescription(req, scope), 1000))
	heredoc(w, "assume_role_policy", jsonText(trust))
	w.close()
	w.blank()
	renderScope(w, req, scope, "differently_updater", "aws_iam_role.differently_updater.id", "")
	w.blank()
	w.open(`resource "aws_eks_pod_identity_association" "differently_updater"`)
	w.attr("cluster_name", u.Cluster)
	w.attr("namespace", u.Namespace)
	w.attr("service_account", u.ServiceAccount)
	w.attr("role_arn", expr("aws_iam_role.differently_updater.arn"))
	w.close()
	w.blank()
	w.open(`output "identity"`)
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  role = aws_iam_role.differently_updater.arn\n")
	w.raw(w.indent() + "}\n")
	w.close()
}

// gcpAccount is the updater's Google service account ID: 6 to 30 characters.
func gcpAccount(req Request) string {
	sum := sha256.Sum256([]byte(req.Installation + "/" + req.Target.Name + "/" + req.Stack))
	return "dfy-updater-" + hex.EncodeToString(sum[:])[:12]
}

func gcpAccountEmail(req Request) string {
	return gcpAccount(req) + "@" + req.Target.Account + ".iam.gserviceaccount.com"
}

func renderUpdaterGCP(w *hcl, req Request, scope UpdaterScope) {
	u := req.Updater
	w.comment("Taken through Workload Identity Federation for GKE by the updater's service account only.")
	w.open(`resource "google_service_account" "differently_updater"`)
	w.attr("account_id", gcpAccount(req))
	w.attr("display_name", shorten("Differently updater of "+req.Stack, 100))
	w.attr("description", shorten(updaterDescription(req, scope), 256))
	w.close()
	w.blank()
	w.open(`resource "google_service_account_iam_member" "differently_updater"`)
	w.attr("service_account_id", expr("google_service_account.differently_updater.name"))
	w.attr("role", "roles/iam.workloadIdentityUser")
	w.attr("member", "serviceAccount:"+u.Pool+"["+u.Namespace+"/"+u.ServiceAccount+"]")
	w.close()
	w.blank()
	renderScope(w, req, scope, "differently_updater", "google_service_account.differently_updater.member", "")
	w.blank()
	w.open(`output "identity"`)
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  email = google_service_account.differently_updater.email\n")
	w.raw(w.indent() + "}\n")
	w.close()
}

// azureBlobCondition limits a blob role to one blob: any other read of a
// blob is refused.
func azureBlobCondition(path string) string {
	return strings.Join([]string{
		"(",
		" (",
		"  !(ActionMatches{'Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read'})",
		" )",
		" OR",
		" (",
		"  @Resource[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:path] StringEquals '" + path + "'",
		" )",
		")",
	}, "\n")
}

func renderUpdaterAzure(w *hcl, req Request, scope UpdaterScope) {
	u := req.Updater
	name := updaterName(req, 60)
	w.comment("Taken through Microsoft Entra Workload ID by the updater's service account only.")
	w.open(`resource "azurerm_user_assigned_identity" "differently_updater"`)
	w.attr("name", name)
	w.attr("resource_group_name", req.Target.ResourceGroup)
	w.attr("location", req.Target.Location)
	w.attr("tags", labels(req))
	w.close()
	w.blank()
	w.open(`resource "azurerm_federated_identity_credential" "differently_updater"`)
	w.attr("name", "kubernetes")
	w.attr("resource_group_name", req.Target.ResourceGroup)
	w.attr("parent_id", expr("azurerm_user_assigned_identity.differently_updater.id"))
	w.attr("audience", []string{"api://AzureADTokenExchange"})
	w.attr("issuer", u.Issuer)
	w.attr("subject", "system:serviceaccount:"+u.Namespace+":"+u.ServiceAccount)
	w.close()
	w.blank()
	renderScope(w, req, scope, "differently_updater", "azurerm_user_assigned_identity.differently_updater.principal_id", name)
	w.blank()
	w.open(`output "identity"`)
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  name      = azurerm_user_assigned_identity.differently_updater.name\n")
	w.raw(w.indent() + "  client_id = azurerm_user_assigned_identity.differently_updater.client_id\n")
	w.raw(w.indent() + "  tenant_id = azurerm_user_assigned_identity.differently_updater.tenant_id\n")
	w.raw(w.indent() + "}\n")
	w.close()
}

// RenderUpdater writes the identity's Terraform into the cache and returns
// the folder and the files.
func (e *Engine) RenderUpdater(req Request) (string, map[string][]byte, error) {
	res, err := e.Resolve(req)
	if err != nil {
		return "", nil, err
	}
	files, err := renderUpdaterFiles(req, res)
	if err != nil {
		return "", nil, err
	}
	dir := updaterDir(e, req)
	return dir, files, writeFiles(dir, files)
}

func writeFiles(dir string, files map[string][]byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// PlanUpdater asks the installed tool what applying the identity of the
// stack's updater would change. With no Updater in the request, it plans
// removing what an earlier apply made, and nothing when there is nothing.
func (e *Engine) PlanUpdater(ctx context.Context, req Request, opts PlanOptions) (Plan, error) {
	if e.InCluster {
		return Plan{}, refuse("", "The updater in the cluster plans nothing.")
	}
	dir := updaterDir(e, req)
	if req.Updater == nil {
		left, err := e.objectExists(ctx, req, updaterKey)
		if err != nil {
			return Plan{Dir: dir, Unchecked: err.Error()}, nil
		}
		if !left {
			return Plan{Dir: dir}, nil
		}
	}
	res, err := e.Resolve(req)
	if err != nil {
		return Plan{}, err
	}
	files, err := renderUpdaterFiles(req, res)
	if err != nil {
		return Plan{}, err
	}
	tool, err := CheckTool(ctx, e.runner(), e.Tool)
	if err != nil {
		return Plan{}, err
	}
	unlock, err := tfrun.LockDir(ctx, dir)
	if err != nil {
		return Plan{}, err
	}
	defer unlock()
	if err := writeFiles(dir, files); err != nil {
		return Plan{}, err
	}
	return e.planDir(ctx, req, tool, dir, opts, Resolution{})
}

// ApplyUpdater applies exactly the identity plan that was shown.
func (e *Engine) ApplyUpdater(ctx context.Context, req Request, plan Plan) error {
	if e.InCluster {
		return refuse("", "The updater in the cluster applies nothing.")
	}
	if plan.Empty() {
		return nil
	}
	if plan.saved == nil {
		return refuse("Plan again with CreateState, then apply that plan.", "This plan is a preview made before the state bucket %s existed, and cannot be applied.", plan.NewStateBucket)
	}
	unlock, err := tfrun.LockDir(ctx, plan.Dir)
	if err != nil {
		return err
	}
	defer unlock()
	if req.Updater != nil {
		switch req.Target.Cloud {
		case "azure":
			if _, stderr, err := e.cli(ctx, req, "az", "provider", "register", "--namespace", "Microsoft.ManagedIdentity", "--wait"); err != nil {
				return azureProblem(req, string(stderr), err)
			}
		case "gcp":
			if _, stderr, err := e.cli(ctx, req, "gcloud", "services", "enable", "iam.googleapis.com", "cloudresourcemanager.googleapis.com", "--quiet"); err != nil {
				return gcpProblem(req, string(stderr), err)
			}
		}
	}
	planFile, cleanup, err := tfrun.TempPlanFile(plan.saved)
	if err != nil {
		return err
	}
	defer cleanup()
	if _, stderr, err := e.tool(ctx, req, plan.Tool, plan.Dir, "apply", "-input=false", "-lock-timeout=20s", planFile); err != nil {
		return toolProblem(req, plan.Tool, plan.Dir, "apply", stderr, err)
	}
	return nil
}

// UpdaterIdentity is what the updater's service account takes on the
// target's cloud. On Azure the client ID is read from the identity's state,
// so before an apply made it, Made is false and the annotations are empty.
func (e *Engine) UpdaterIdentity(ctx context.Context, req Request) (Identity, error) {
	id := Identity{Product: identityProduct[req.Target.Cloud], Annotations: map[string]string{}, PodLabels: map[string]string{}}
	switch req.Target.Cloud {
	case "aws":
		// The association names the role; the service account carries nothing.
		id.Name = fmt.Sprintf("arn:%s:iam::%s:role/%s", awsPartition(req.Target.Location), req.Target.Account, updaterName(req, 64))
		id.Made = true
		return id, nil
	case "gcp":
		id.Name = gcpAccountEmail(req)
		id.Annotations["iam.gke.io/gcp-service-account"] = id.Name
		id.Made = true
		return id, nil
	case "azure":
		id.Name = updaterName(req, 60)
		exists, err := e.objectExists(ctx, req, updaterKey)
		if err != nil || !exists {
			return id, err
		}
		outputs, err := e.outputsOf(ctx, req, updaterDir(e, req), func() (map[string][]byte, error) {
			res, err := e.Resolve(req)
			if err != nil {
				return nil, err
			}
			return renderUpdaterFiles(req, res)
		})
		if err != nil {
			return id, err
		}
		var v struct {
			ClientID string `json:"client_id"`
			TenantID string `json:"tenant_id"`
		}
		if raw, ok := outputs["identity"]; ok && json.Unmarshal(raw, &v) == nil && v.ClientID != "" {
			id.Annotations["azure.workload.identity/client-id"] = v.ClientID
			if v.TenantID != "" {
				id.Annotations["azure.workload.identity/tenant-id"] = v.TenantID
			}
			id.PodLabels["azure.workload.identity/use"] = "true"
			id.Made = true
		}
		return id, nil
	}
	return id, refuse("", "There is no workload identity for cloud %q.", req.Target.Cloud)
}

// outputsOf reads the outputs of the state a folder is set up for, after
// writing its files.
func (e *Engine) outputsOf(ctx context.Context, req Request, dir string, files func() (map[string][]byte, error)) (map[string]json.RawMessage, error) {
	tool, err := CheckTool(ctx, e.runner(), e.Tool)
	if err != nil {
		return nil, err
	}
	unlock, err := tfrun.LockDir(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	f, err := files()
	if err != nil {
		return nil, err
	}
	if err := writeFiles(dir, f); err != nil {
		return nil, err
	}
	if err := e.init(ctx, req, tool, dir, false); err != nil {
		return nil, err
	}
	stdout, stderr, err := e.run(ctx, req, tool, dir, []string{"output", "-json"}, false)
	if err != nil {
		return nil, toolProblem(req, tool, dir, "output", stderr, err)
	}
	return valuesOf(stdout, tool.Name+" output -json")
}

// valuesOf takes the values out of outputs as `tofu output -json` prints
// them and as a state file keeps them: {"name": {"value": …}}.
func valuesOf(raw []byte, from string) (map[string]json.RawMessage, error) {
	var outputs map[string]struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(raw, &outputs); err != nil {
		return nil, fmt.Errorf("%s: %w", from, err)
	}
	out := map[string]json.RawMessage{}
	for name, o := range outputs {
		out[name] = o.Value
	}
	return out, nil
}

// objectExists reports whether one of the stack's states is in the target's
// bucket.
func (e *Engine) objectExists(ctx context.Context, req Request, part string) (bool, error) {
	if req.Target.Cloud == "" || req.Target.Account == "" {
		return false, nil
	}
	if exists, err := e.stateBucketExists(ctx, req); err != nil || !exists {
		return false, err
	}
	bucket := StateBucket(req)
	missing := func(text string) bool {
		return strings.Contains(text, "404") || strings.Contains(text, "Not Found") || strings.Contains(text, "not found") || strings.Contains(text, "No URLs matched")
	}
	switch req.Target.Cloud {
	case "aws":
		_, stderr, err := e.cli(ctx, req, "aws", "s3api", "head-object", "--bucket", bucket, "--key", stateKeyFor(req, part))
		if err != nil && !missing(string(stderr)) {
			return false, awsProblem(req, string(stderr), err)
		}
		return err == nil, nil
	case "gcp":
		_, stderr, err := e.cli(ctx, req, "gcloud", "storage", "objects", "describe", "gs://"+bucket+"/"+gcsPrefixFor(req, part)+"/default.tfstate", "--format=value(name)")
		if err != nil && !missing(string(stderr)) {
			return false, gcpProblem(req, string(stderr), err)
		}
		return err == nil, nil
	case "azure":
		stdout, stderr, err := e.cli(ctx, req, "az", "storage", "blob", "exists", "--account-name", bucket, "--container-name", azureStateContainer, "--name", stateKeyFor(req, part), "--auth-mode", "login", "--query", "exists", "--output", "tsv")
		if err != nil {
			return false, azureProblem(req, string(stderr), err)
		}
		return strings.TrimSpace(string(stdout)) == "true", nil
	}
	return false, nil
}

// readStateOutputs reads the outputs of the stack's needs from their state
// object with the cloud's CLI, as the updater in the cluster does: no tool,
// no lock, nothing written.
func (e *Engine) readStateOutputs(ctx context.Context, req Request) (map[string]json.RawMessage, error) {
	bucket := StateBucket(req)
	var raw []byte
	switch req.Target.Cloud {
	case "aws":
		stdout, stderr, err := e.cli(ctx, req, "aws", "s3", "cp", "s3://"+bucket+"/"+stateKey(req), "-")
		if err != nil {
			return nil, awsProblem(req, string(stderr), err)
		}
		raw = stdout
	case "gcp":
		stdout, stderr, err := e.cli(ctx, req, "gcloud", "storage", "cat", "gs://"+bucket+"/"+gcsPrefixFor(req, "needs")+"/default.tfstate")
		if err != nil {
			return nil, gcpProblem(req, string(stderr), err)
		}
		raw = stdout
	case "azure":
		f, err := os.CreateTemp("", "differently-state-")
		if err != nil {
			return nil, err
		}
		f.Close()
		defer os.Remove(f.Name())
		if _, stderr, err := e.cli(ctx, req, "az", "storage", "blob", "download", "--account-name", bucket, "--container-name", azureStateContainer,
			"--name", stateKey(req), "--auth-mode", "login", "--file", f.Name(), "--no-progress", "--overwrite", "--output", "none"); err != nil {
			return nil, azureProblem(req, string(stderr), err)
		}
		if raw, err = os.ReadFile(f.Name()); err != nil {
			return nil, err
		}
	default:
		return nil, refuse("", "There is no state backend yet for cloud %q.", req.Target.Cloud)
	}
	var state struct {
		Outputs json.RawMessage `json:"outputs"`
	}
	var values map[string]json.RawMessage
	err := json.Unmarshal(raw, &state)
	if err == nil && len(state.Outputs) > 0 {
		values, err = valuesOf(state.Outputs, "the state's outputs")
	}
	if err != nil || len(values) == 0 {
		return nil, fmt.Errorf("the state of the needs of stack %s on %s has no outputs: run differently apply", req.Stack, req.Target.Name)
	}
	return values, nil
}

// Fingerprint is the sha256 of the files Render would write for the
// request. The updater in the cluster compares it with the one a person's
// apply left: the same files mean nothing in the cloud changes.
func (e *Engine) Fingerprint(req Request) (string, error) {
	res, err := e.Resolve(req)
	if err != nil {
		return "", err
	}
	if !res.Managed() {
		return "", nil
	}
	if err := checkNetwork(req); err != nil {
		return "", err
	}
	files, err := renderFiles(req, res)
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		fmt.Fprintf(h, "%s\x00%d\x00", name, len(files[name]))
		h.Write(files[name])
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// Rights is the scope as the rights its release declares for the updater,
// in the cloud-neutral form a person's approval is recorded in and compared
// with (internal/rights). Each grant names one resource: the state object,
// a database, a secret.
func (s UpdaterScope) Rights() rights.Set {
	set := rights.Set{Format: rights.Format, Holder: rights.Updater, Cloud: s.Cloud}
	add := func(g rights.Grant) { set.Grants = append(set.Grants, g) }
	switch s.Cloud {
	case "aws":
		for _, st := range s.AWSStatements {
			condition := ""
			if len(st.Condition) > 0 {
				b, _ := json.Marshal(st.Condition) // maps encode with sorted keys
				condition = string(b)
			}
			for _, r := range st.Resource {
				add(rights.Grant{Scope: r, Actions: st.Action, Condition: condition, Why: st.Sid})
			}
		}
	case "gcp":
		add(rights.Grant{Scope: "gs://" + s.GCPStateBucket, Role: "roles/storage.objectViewer",
			Condition: "object " + s.GCPStateObject, Why: "the needs' state"})
		for _, r := range s.GCPResources {
			add(rights.Grant{Scope: r, Actions: s.GCPPermissions, Why: "a custom role on the project, conditioned on this resource"})
		}
		for _, secret := range s.GCPSecrets {
			add(rights.Grant{Scope: "secret " + secret.ID, Role: "roles/secretmanager.secretAccessor", Why: "needs." + secret.Role + "'s password"})
		}
	case "azure":
		add(rights.Grant{Scope: s.AzureStateContainer, Role: "Storage Blob Data Reader",
			Condition: "blob " + s.AzureStateBlob, Why: "the needs' state"})
		for _, a := range s.AzureAssignments {
			g := rights.Grant{Scope: a.Scope, Role: a.Role, Why: a.What}
			if a.Role == "" {
				g.Actions = s.AzureActions
			}
			add(g)
		}
	}
	return set.Canonical()
}
