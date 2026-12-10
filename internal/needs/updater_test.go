package needs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/rights"
)

func withUpdater(req Request) Request {
	u := &Workload{Namespace: "openwork", ServiceAccount: "openwork-updater"}
	switch req.Target.Cloud {
	case "aws":
		u.Cluster = "differently"
	case "gcp":
		u.Pool = req.Target.Account + ".svc.id.goog"
	case "azure":
		u.Issuer = "https://westeurope.oic.prod-aks.azure.com/00000000-0000-0000-0000-000000000000/11111111-2222-3333-4444-555555555555/"
	}
	req.Updater = u
	return req
}

// checkGolden compares the identity's rendered files with the committed
// example. Refresh it with DIFFERENTLY_UPDATE_GOLDEN=1.
func checkGolden(t *testing.T, example string, files map[string][]byte) {
	t.Helper()
	for name, b := range files {
		golden := filepath.Join("testdata", example, name)
		if os.Getenv("DIFFERENTLY_UPDATE_GOLDEN") != "" {
			os.MkdirAll(filepath.Dir(golden), 0o755)
			os.WriteFile(golden, b, 0o644)
		}
		want, err := os.ReadFile(golden)
		if err != nil {
			t.Fatal(err)
		}
		if string(want) != string(b) {
			t.Errorf("%s differs from %s; refresh with DIFFERENTLY_UPDATE_GOLDEN=1\n%s", name, golden, b)
		}
	}
}

// On AWS the updater's role is taken through EKS Pod Identity, by the one
// service account in the one cluster, and it reaches the stack's own things
// by name: the state object, the database and its snapshots, the passwords,
// the bucket user's keys. Nothing it may do changes or deletes a need.
func TestUpdaterIdentityOnAWS(t *testing.T) {
	req := withUpdater(request())
	req.Needs["cache"] = Need{Type: "redis"}
	req.Needs["files"] = Need{Type: ObjectStorage}
	e := &Engine{CacheDir: t.TempDir()}
	dir, files, err := e.RenderUpdater(req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(dir, filepath.Join("rendered", "prod", "updaters", "openwork")) {
		t.Errorf("rendered into %s", dir)
	}
	checkGolden(t, "updater-aws", files)
	main := string(files[mainFile])
	for _, want := range []string{
		`"Service": "pods.eks.amazonaws.com"`,
		`"aws:SourceArn": "arn:aws:eks:eu-west-1:123456789012:cluster/differently"`,
		`"aws:RequestTag/kubernetes-service-account": "openwork-updater"`,
		`"arn:aws:s3:::differently-acme-prod-123456789012-state/stacks/openwork/needs.tfstate"`,
		`"arn:aws:rds:eu-west-1:123456789012:db:acme-prod-openwork-database"`,
		`"arn:aws:rds:eu-west-1:123456789012:snapshot:acme-prod-openwork-database*"`,
		`"secretsmanager:ResourceTag/aws:rds:primaryDBInstanceArn": "arn:aws:rds:eu-west-1:123456789012:db:acme-prod-openwork-database"`,
		`"arn:aws:secretsmanager:eu-west-1:123456789012:secret:acme-prod-openwork-cache-*"`,
		`"secretsmanager:ResourceTag/differently-stack": "openwork"`,
		`"arn:aws:iam::123456789012:user/acme-prod-openwork-files"`,
		`service_account = "openwork-updater"`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("the identity lacks %s", want)
		}
	}
	for _, never := range []string{`"*"`, "Modify", "Delete", "Put", "CreateAccessKey", "rds:*", "s3:*"} {
		if strings.Contains(main, never) {
			t.Errorf("the identity may %s", never)
		}
	}
	if !strings.Contains(string(files[backendFile]), `key          = "stacks/openwork/updater.tfstate"`) {
		t.Errorf("the identity's state is not its own:\n%s", files[backendFile])
	}
	id, err := e.UpdaterIdentity(context.Background(), req)
	if err != nil || id.Name != "arn:aws:iam::123456789012:role/acme-prod-openwork-updater" || len(id.Annotations) != 0 || id.Product != "EKS Pod Identity" {
		t.Errorf("identity %+v, %v", id, err)
	}
}

// On Google Cloud the updater is a Google service account the Kubernetes
// one may act as. Cloud SQL has no policy of its own on an instance, so its
// role is the project's, with a condition naming the instance; the password
// and the state object are granted on the secret and the bucket.
func TestUpdaterIdentityOnGoogleCloud(t *testing.T) {
	req := withUpdater(gcpRequest())
	req.Needs["reports"] = Need{Type: "postgres"}
	e := &Engine{CacheDir: t.TempDir()}
	_, files, err := e.RenderUpdater(req)
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "updater-gcp", files)
	main := string(files[mainFile])
	for _, want := range []string{
		`member             = "serviceAccount:acme-prod-1234.svc.id.goog[openwork/openwork-updater]"`,
		`role               = "roles/iam.workloadIdentityUser"`,
		`resource.name == \"projects/_/buckets/differently-acme-gcp-prod-acme-prod-1234-state/objects/stacks/openwork/needs/default.tfstate\"`,
		`resource.name == \"projects/acme-prod-1234/instances/acme-gcp-prod-openwork-database\"`,
		`resource.name == \"projects/acme-prod-1234/instances/acme-gcp-prod-openwork-reports\"`,
		`permissions = ["cloudsql.backupRuns.create", "cloudsql.backupRuns.get", "cloudsql.instances.get"]`,
		`secret_id = "acme-gcp-prod-openwork-database-password"`,
		`role      = "roles/secretmanager.secretAccessor"`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("the identity lacks %s", want)
		}
	}
	if strings.Contains(main, "roles/cloudsql.") || strings.Contains(main, "roles/owner") || strings.Contains(main, "roles/editor") {
		t.Error("the identity has a predefined Cloud SQL or project role")
	}
	id, err := e.UpdaterIdentity(context.Background(), req)
	if err != nil || id.Annotations["iam.gke.io/gcp-service-account"] != gcpAccountEmail(req) || !strings.HasSuffix(id.Name, "@acme-prod-1234.iam.gserviceaccount.com") {
		t.Errorf("identity %+v, %v", id, err)
	}
	if n := len(gcpAccount(req)); n < 6 || n > 30 {
		t.Errorf("the service account ID %s is %d characters", gcpAccount(req), n)
	}

	// Memorystore's token is read with a call whose permission is not known
	// exactly, so a stack with one is refused rather than given more.
	req.Needs["cache"] = Need{Type: "redis"}
	if why := e.UpdaterRefusal(req); !strings.Contains(why, "needs.cache is Memorystore for Valkey") || !strings.Contains(why, "not yet verified") {
		t.Errorf("a Memorystore cache: %q", why)
	}
	if _, _, err := e.RenderUpdater(req); err == nil {
		t.Error("an identity was rendered for a Memorystore cache")
	}
}

// On Azure the updater is a user-assigned managed identity that trusts the
// cluster's OIDC issuer for one service account. Each role is assigned at
// one resource; the state is read through a condition naming its blob.
func TestUpdaterIdentityOnAzure(t *testing.T) {
	req := withUpdater(azureRequest())
	req.Needs["cache"] = Need{Type: "redis"}
	e := &Engine{CacheDir: t.TempDir()}
	_, files, err := e.RenderUpdater(req)
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "updater-azure", files)
	main := string(files[mainFile])
	group := "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/differently"
	for _, want := range []string{
		`subject             = "system:serviceaccount:openwork:openwork-updater"`,
		`audience            = ["api://AzureADTokenExchange"]`,
		`scope                = "` + group + `/providers/Microsoft.Storage/storageAccounts/` + StateBucket(req) + `/blobServices/default/containers/tfstate"`,
		`@Resource[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:path] StringEquals 'stacks/openwork/needs.tfstate'`,
		`= "` + group + `/providers/Microsoft.DBforMySQL/flexibleServers/acme-azure-prod-openwork-database-12b937"`,
		`role_definition_name = "Key Vault Secrets User"`,
		`"Microsoft.Cache/redisEnterprise/databases/listKeys/action"`,
		`"Microsoft.DBforMySQL/flexibleServers/backups/write"`,
		`assignable_scopes = ["` + group + `"]`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("the identity lacks %s", want)
		}
	}
	for _, never := range []string{`scope                = "` + group + `"`, `"Contributor"`, `"Owner"`, `"Reader"`, "/delete", "flexibleServers/write"} {
		if strings.Contains(main, never) {
			t.Errorf("the identity has %s", never)
		}
	}

	// The client ID is Azure's to choose: the service account's annotation
	// waits until an apply made the identity.
	dir := fake(t, "tofu", "az")
	id, err := e.UpdaterIdentity(context.Background(), req)
	if err != nil || id.Made || len(id.Annotations) != 0 {
		t.Fatalf("before it exists: %+v, %v", id, err)
	}
	put(t, dir, "bucket", "")
	put(t, dir, "outputs.json", `{"identity":{"value":{"name":"acme-azure-prod-openwork-updater","client_id":"c1c1c1c1-0000-0000-0000-000000000000","tenant_id":"t1t1t1t1-0000-0000-0000-000000000000"}}}`)
	// az storage blob exists prints the fake's answer, which is empty: no
	// state yet. Say there is one.
	put(t, dir, "blob-exists", "true")
	id, err = e.UpdaterIdentity(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !id.Made || (id.Annotations["azure.workload.identity/client-id"] != "c1c1c1c1-0000-0000-0000-000000000000" || id.PodLabels["azure.workload.identity/use"] != "true") {
		t.Errorf("after it exists: %+v", id)
	}
}

// A request with no updater plans removing what an earlier apply made, and
// nothing at all when nothing was made, without running the tool.
func TestPlanUpdaterWithNothingToDo(t *testing.T) {
	dir := fake(t, "tofu", "aws")
	e := &Engine{CacheDir: t.TempDir()}
	plan, err := e.PlanUpdater(context.Background(), request(), PlanOptions{})
	if err != nil || !plan.Empty() {
		t.Fatalf("plan %+v, %v", plan, err)
	}
	if log := calls(t, dir); strings.Contains(log, "tofu") {
		t.Errorf("the tool ran with nothing to plan:\n%s", log)
	}
	put(t, dir, "bucket", "")
	put(t, dir, "plan.json", `{"resource_changes":[{"address":"aws_iam_role.differently_updater","mode":"managed","type":"aws_iam_role","name":"differently_updater",
		"change":{"actions":["delete"],"before":{"name":"acme-prod-openwork-updater"}}}]}`)
	plan, err = e.PlanUpdater(context.Background(), request(), PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Text() != "- aws_iam_role acme-prod-openwork-updater" {
		t.Fatalf("removal plan %+v", plan.Changes)
	}
	log := calls(t, dir)
	if !strings.Contains(log, "s3api head-object --bucket differently-acme-prod-123456789012-state --key stacks/openwork/updater.tfstate") || !strings.Contains(log, "dir=openwork") {
		t.Errorf("calls:\n%s", log)
	}
}

const stateWithOutputs = `{"version":4,"terraform_version":"1.13.0","outputs":{
 "differently_tool":{"value":"tofu","type":"string"},
 "database":{"value":{"host":"db.internal","database":"openwork","username":"differently","password_secret":"acme-gcp-prod-openwork-database-password",
   "password_secret_arn":"arn:aws:secretsmanager:eu-west-1:123456789012:secret:rds!db-1234","vault":"dfy-0123","secret":"password","region":"eu-west-1"},"type":["object",{}]}
},"resources":[]}`

// The updater in the cluster reads the connections from the state object
// with the cloud's CLI: no tool, no lock, nothing written. It plans and
// applies nothing.
func TestTheUpdaterReadsTheStateWithTheCLI(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  Request
		tool string
		call string
		ref  string
	}{
		{"aws", request(), "aws", "aws s3 cp s3://differently-acme-prod-123456789012-state/stacks/openwork/needs.tfstate - --region eu-west-1", "aws-secretsmanager:arn:aws:secretsmanager:eu-west-1:123456789012:secret:rds!db-1234#password"},
		{"gcp", gcpRequest(), "gcloud", "gcloud storage cat gs://differently-acme-gcp-prod-acme-prod-1234-state/stacks/openwork/needs/default.tfstate --project acme-prod-1234", "gcp-secretmanager:acme-gcp-prod-openwork-database-password"},
		{"azure", azureRequest(), "az", "az storage blob download --account-name " + StateBucket(azureRequest()) + " --container-name tfstate --name stacks/openwork/needs.tfstate --auth-mode login", "azure-keyvault:dfy-0123/password"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fake(t, "tofu", tc.tool)
			put(t, dir, "state.json", stateWithOutputs)
			e := &Engine{CacheDir: t.TempDir(), InCluster: true}
			out, err := e.Outputs(context.Background(), tc.req)
			if err != nil {
				t.Fatal(err)
			}
			if out["database"].Host != "db.internal" || out["database"].Password != tc.ref {
				t.Errorf("connection %+v", out["database"])
			}
			log := calls(t, dir)
			if !strings.Contains(log, tc.call) || strings.Contains(log, "tofu") {
				t.Errorf("calls:\n%s", log)
			}
			refusal(t, func() error { _, err := e.Plan(context.Background(), tc.req, PlanOptions{}); return err }(), "plans nothing")
			refusal(t, e.Apply(context.Background(), tc.req, Plan{Changes: []Change{{}}}), "applies nothing")
			refusal(t, func() error { _, err := e.PlanUpdater(context.Background(), tc.req, PlanOptions{}); return err }(), "plans nothing")
		})
	}
	// A state with no outputs is an apply that never finished.
	dir := fake(t, "aws")
	put(t, dir, "state.json", `{"version":4,"outputs":{}}`)
	e := &Engine{CacheDir: t.TempDir(), InCluster: true}
	if _, err := e.Outputs(context.Background(), request()); err == nil || !strings.Contains(err.Error(), "has no outputs") {
		t.Errorf("an empty state: %v", err)
	}
}

// The fingerprint is the files: the same request gives the same one, and
// anything that changes the files changes it.
func TestFingerprint(t *testing.T) {
	e := &Engine{}
	a, err := e.Fingerprint(request())
	if err != nil || !strings.HasPrefix(a, "sha256:") {
		t.Fatalf("%q, %v", a, err)
	}
	same := request()
	same.StackVersion = "9.9.9" // the version is in snapshot names, not in the files
	same.Target.CLIProfile = "someone-else"
	same = withUpdater(same)
	if b, _ := e.Fingerprint(same); b != a {
		t.Error("the version, the CLI profile or the updater changed the fingerprint")
	}
	for name, change := range map[string]func(*Request){
		"storage": func(r *Request) {
			r.Needs["database"] = Need{Type: "mysql", Version: "8.4", Overrides: map[string]any{"storageGiB": 80}}
		},
		"size": func(r *Request) {
			r.Needs["database"] = Need{Type: "mysql", Version: "8.4", Overrides: map[string]any{"size": "large"}}
		},
		"network": func(r *Request) { r.Network.ClientSecurityGroups = []string{"sg-0other"} },
	} {
		r := request()
		change(&r)
		if b, err := e.Fingerprint(r); err != nil || b == a {
			t.Errorf("%s: %q, %v", name, b, err)
		}
	}
	none := request()
	none.Needs = map[string]Need{"database": {Type: "mysql", Existing: "env:DATABASE_URL"}}
	if b, err := e.Fingerprint(none); err != nil || b != "" {
		t.Errorf("no managed need: %q, %v", b, err)
	}
}

func TestStatementIDs(t *testing.T) {
	if got := sid("file-store", "Password"); got != "FileStorePassword" {
		t.Errorf("sid %q", got)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(jsonText(map[string]any{"a": []string{"b"}})), &doc); err != nil {
		t.Error(err)
	}
	if awsPartition("cn-north-1") != "aws-cn" || awsPartition("us-gov-west-1") != "aws-us-gov" || awsPartition("eu-west-1") != "aws" {
		t.Error("partitions")
	}
}

// The scope is apart from the workload identity that carries it, so an
// identity of another kind can be given the same grants.
func TestUpdaterScope(t *testing.T) {
	e := &Engine{}
	aws := request()
	aws.Needs["files"] = Need{Type: ObjectStorage}
	s, err := e.UpdaterScope(aws)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.AWSStatements) < 3 || s.AWSStatements[0].Sid != "NeedsState" ||
		s.AWSStatements[0].Resource[0] != "arn:aws:s3:::differently-acme-prod-123456789012-state/stacks/openwork/needs.tfstate" {
		t.Errorf("aws: %+v", s.AWSStatements)
	}
	if !strings.Contains(s.Does, "read the state of its needs") || !strings.Contains(s.Does, "files: ") {
		t.Errorf("does: %q", s.Does)
	}
	for _, st := range s.AWSStatements {
		for _, a := range st.Action {
			if strings.HasSuffix(a, "*") {
				t.Errorf("a wildcard action %s", a)
			}
		}
	}
	g, err := e.UpdaterScope(gcpRequest())
	if err != nil {
		t.Fatal(err)
	}
	if g.GCPStateObject != "stacks/openwork/needs/default.tfstate" || len(g.GCPPermissions) == 0 || len(g.GCPSecrets) == 0 {
		t.Errorf("gcp: %+v", g)
	}
	a, err := e.UpdaterScope(azureRequest())
	if err != nil {
		t.Fatal(err)
	}
	if a.AzureStateBlob != "stacks/openwork/needs.tfstate" || len(a.AzureAssignments) == 0 || len(a.AzureActions) == 0 {
		t.Errorf("azure: %+v", a)
	}
	for _, as := range a.AzureAssignments {
		if !strings.Contains(as.Scope, "/providers/") {
			t.Errorf("an assignment above one resource: %+v", as)
		}
	}
	// A need without a grant has no scope.
	memorystore := gcpRequest()
	memorystore.Needs["cache"] = Need{Type: "redis"}
	if _, err := e.UpdaterScope(memorystore); err == nil || !strings.Contains(err.Error(), "updates.runner: external") {
		t.Errorf("memorystore: %v", err)
	}
}

// The scope is also the rights the release declares for the updater, which a
// person's apply records and the pod compares before it acts: a stack whose
// needs grow needs more than was approved.
func TestUpdaterScopeAsDeclaredRights(t *testing.T) {
	e := &Engine{}
	for _, req := range []Request{request(), gcpRequest(), azureRequest()} {
		t.Run(req.Target.Cloud, func(t *testing.T) {
			s, err := e.UpdaterScope(req)
			if err != nil {
				t.Fatal(err)
			}
			set := s.Rights()
			if err := set.Validate(); err != nil {
				t.Fatal(err)
			}
			if set.Holder != rights.Updater || set.Cloud != req.Target.Cloud || len(set.Grants) < 2 {
				t.Fatalf("rights: %+v", set)
			}
			again, _ := e.UpdaterScope(req)
			if again.Rights().Digest() != set.Digest() {
				t.Fatal("the same request declares the same rights")
			}
			if d := rights.Compare(set, set); d.Widens() {
				t.Fatalf("an approval covers itself: %v", d.Lines())
			}
			// A second database is a grant on a resource nobody approved.
			more := req
			more.Needs = map[string]Need{}
			for role, n := range req.Needs {
				more.Needs[role] = n
			}
			more.Needs["reports"] = Need{Type: "postgres"}
			bigger, err := e.UpdaterScope(more)
			if err != nil {
				t.Fatal(err)
			}
			d := rights.Compare(bigger.Rights(), set)
			if !d.Widens() || !strings.Contains(strings.Join(d.Lines(), "\n"), "reports") {
				t.Fatalf("a new need's grants are missing from the approval: %v", d.Lines())
			}
		})
	}
}
