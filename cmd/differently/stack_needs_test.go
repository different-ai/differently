package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/tfrun"
)

// fakeCloud stands for the Terraform tool and the AWS CLI as the needs
// engine runs them. It keeps whether the state bucket and the database
// exist, so a second plan is empty the way a real one is.
type fakeCloud struct {
	mu        sync.Mutex
	bucket    bool
	applied   bool
	replace   bool // the next plan replaces the database
	resize    bool // the next plan changes the database's size
	ran       []string
	snapshots []string
	planned   string // the rendered main file the last plan saw
	password  string // what the cloud keeps now; it may rotate it
	drift     bool   // the plan made once the state bucket exists has one change more
	// cluster is what the cluster's own state outputs, as differently cloud
	// apply left it; empty when the cluster was made some other way.
	cluster string
	// cloud is the target's cloud, aws when empty.
	cloud string
	// identity says whether the updater's identity exists, and
	// identityPlanned is the main file of its last plan.
	identity        bool
	identityPlanned string
	identityApplies int
	// destroying says the last plan of the needs was asked to destroy;
	// protected is the database's deletion protection as the state holds
	// it.
	destroying bool
	protected  bool
	// finalBackup gives the needs' state a Cloud SQL instance that takes a
	// final backup when deleted; finalBackupOff is set once gcloud turned
	// it off.
	finalBackup, finalBackupOff bool
	// goneOnDestroy makes the destroy of the needs fail as Cloud SQL does
	// for a user and a database whose instance is already gone, and
	// deniedOnDestroy makes the instance itself fail with a 403 besides.
	goneOnDestroy, deniedOnDestroy bool
	// retained is set once gcloud set the instance to keep its backups.
	retained bool
}

func (c *fakeCloud) cloudName() string {
	if c.cloud == "" {
		return "aws"
	}
	return c.cloud
}

// outputs are the needs' outputs as `tofu output -json` gives them.
func (c *fakeCloud) outputs() string {
	if !c.applied {
		return `{}`
	}
	switch c.cloudName() {
	case "gcp":
		return `{"differently_tool":{"value":"tofu"},"database":{"value":{"host":"10.20.0.5","password_secret":"acme-prod-notes-database-password","database":"notes","username":"notes","region":"europe-west1"}}}`
	case "azure":
		return `{"differently_tool":{"value":"tofu"},"database":{"value":{"host":"acme-notes-database-1234.mysql.database.azure.com","vault":"dfy-0123","secret":"database-password","database":"notes","username":"notes"}}}`
	}
	return `{"differently_tool":{"value":"tofu"},"database":{"value":{"host":"acme-notes-database.abc.eu-west-1.rds.amazonaws.com",
			"password_secret_arn":"arn:aws:secretsmanager:eu-west-1:123456789012:secret:rds!db-1","database":"notes","username":"notes","region":"eu-west-1"}}}`
}

// identityChanges are the plan of the updater's identity: created when its
// files ask for it and it is not there, removed when they do not.
func (c *fakeCloud) identityChanges() string {
	want := strings.Contains(c.identityPlanned, "differently_updater")
	types := map[string][][2]string{
		"aws":   {{"aws_iam_role", "acme-prod-notes-updater"}, {"aws_iam_role_policy", "update"}, {"aws_eks_pod_identity_association", ""}},
		"gcp":   {{"google_service_account", "dfy-updater-0a1b2c3d4e5f"}, {"google_project_iam_custom_role", "differentlyUpdater_0a1b2c3d4e5f"}},
		"azure": {{"azurerm_user_assigned_identity", "acme-prod-notes-updater"}, {"azurerm_federated_identity_credential", "kubernetes"}},
	}[c.cloudName()]
	var action, side string
	switch {
	case want && !c.identity:
		action, side = "create", "after"
	case !want && c.identity:
		action, side = "delete", "before"
	default:
		return `{"resource_changes":[]}`
	}
	var changes []string
	for _, t := range types {
		changes = append(changes, fmt.Sprintf(`{"address":"%s.differently_updater","mode":"managed","type":"%s","name":"differently_updater","change":{"actions":["%s"],"%s":{"name":"%s"}}}`, t[0], t[0], action, side, t[1]))
	}
	return `{"resource_changes":[` + strings.Join(changes, ",") + `]}`
}

func argWith(args []string, prefix string) string {
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			return a
		}
	}
	return ""
}

func notFound(what string) ([]byte, []byte, error) {
	return nil, []byte(what + ": 404 Not Found"), errors.New("exit status 1")
}

func argAfter(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

const fakePassword = "s3cret-kept-by-rds"

func newFakeCloud(t *testing.T, f *fakeCluster) *fakeCloud {
	t.Helper()
	c := &fakeCloud{password: fakePassword}
	old, oldFetch, oldInfra := toolRunner, fetchCertificate, infraTerraformRunner
	t.Cleanup(func() { toolRunner, fetchCertificate, infraTerraformRunner = old, oldFetch, oldInfra })
	toolRunner = c
	// The cluster's own state is read with the same tool and cloud.
	infraTerraformRunner = tfrunFake{c}
	fetchCertificate = func(context.Context, string) (string, error) { return "-----BEGIN CERTIFICATE-----", nil }
	// What `aws` says about the cluster's network.
	f.cloud = func(command string) (string, error) {
		switch {
		// The target's cluster as the cloud describes it: its endpoint is
		// the server of kubectl's context differently-prod.
		case strings.HasPrefix(command, "aws sts get-caller-identity "):
			return `{"Account":"123456789012"}`, nil
		case strings.Contains(command, "eks describe-cluster") && !strings.Contains(command, "--query"):
			return `{"cluster":{"arn":"arn:aws:eks:eu-west-1:123456789012:cluster/differently","status":"ACTIVE","endpoint":"https://differently-prod.cluster.test"}}`, nil
		case strings.Contains(command, "eks list-nodegroups"):
			return `{"nodegroups":[]}`, nil
		case command == "gcloud config get-value account":
			return "ops@acme.example\n", nil
		case strings.HasPrefix(command, "gcloud container clusters describe differently "):
			return `{"status":"RUNNING","location":"europe-west1","endpoint":"gke_acme-prod-1234_europe-west1_differently.cluster.test","currentNodeCount":2}`, nil
		case strings.Contains(command, "eks describe-cluster"):
			return `{"vpcId":"vpc-0abc","clusterSecurityGroupId":"sg-0cluster","subnetIds":["subnet-0aaa","subnet-0bbb","subnet-0pub"]}`, nil
		case strings.Contains(command, "ec2 describe-subnets"):
			return `["subnet-0bbb","subnet-0aaa"]`, nil
		case strings.Contains(command, "eks describe-addon") && strings.Contains(command, "eks-pod-identity-agent"):
			return "ACTIVE\n", nil
		case strings.Contains(command, "ec2 describe-instances"):
			// A node group with its own launch template carries its own group.
			return `["sg-0nodes","sg-0cluster","sg-0nodes"]`, nil
		case strings.HasPrefix(command, "gcloud sql instances patch acme-notes-sql --no-final-backup "):
			c.finalBackupOff = true
			return "", nil
		case strings.HasPrefix(command, "gcloud sql instances patch acme-prod-notes-database --retain-backups-on-delete "):
			c.retained = true
			return "", nil
		}
		return "", fmt.Errorf("the fake cloud does not answer %q", command)
	}
	return c
}

// tfrunFake hands the cluster engine's commands to the fake cloud.
type tfrunFake struct{ c *fakeCloud }

func (f tfrunFake) Run(ctx context.Context, cmd tfrun.Command) ([]byte, []byte, error) {
	return f.c.Run(ctx, needs.Command(cmd))
}

func (f tfrunFake) LookPath(name string) (string, error) { return f.c.LookPath(name) }

func (c *fakeCloud) LookPath(name string) (string, error) {
	if name == "terraform" {
		return "", errors.New("not found")
	}
	return "/tool/" + name, nil
}

// state is the state object a read of the bucket gets: the needs' with
// their outputs and, while applied, the database; the updater identity's
// with its role while it is there. Nothing else of a state is read.
func (c *fakeCloud) state(line string) string {
	if strings.Contains(line, "updater") {
		if c.identity {
			return `{"version":4,"resources":[{"mode":"managed","type":"aws_iam_role","name":"updater","instances":[{}]}]}`
		}
		return `{"version":4,"resources":[]}`
	}
	resources := "[]"
	if c.applied {
		resources = `[{"module":"module.database","mode":"managed","type":"aws_db_instance","name":"this","instances":[{}]}]`
	}
	return `{"version":4,"outputs":` + c.outputs() + `,"resources":` + resources + `}`
}

func (c *fakeCloud) Run(_ context.Context, cmd needs.Command) ([]byte, []byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	line := cmd.Name + " " + strings.Join(cmd.Args, " ")
	c.ran = append(c.ran, line)
	has := func(words string) bool { return strings.Contains(line, words) }
	inUpdater := strings.Contains(cmd.Dir, string(filepath.Separator)+"updaters"+string(filepath.Separator))
	switch {
	case inUpdater && has("tofu plan"):
		b, err := os.ReadFile(filepath.Join(cmd.Dir, "main.tf"))
		if err != nil {
			return nil, []byte(err.Error()), err
		}
		c.identityPlanned = string(b)
		return nil, nil, os.WriteFile(strings.TrimPrefix(argWith(cmd.Args, "-out="), "-out="), []byte("plan"), 0o600)
	case inUpdater && has("tofu show -json"):
		return []byte(c.identityChanges()), nil, nil
	case inUpdater && has("tofu apply"):
		if !c.bucket {
			return nil, []byte("no state bucket"), errors.New("exit status 1")
		}
		c.identity = strings.Contains(c.identityPlanned, "differently_updater")
		c.identityApplies++
		return nil, nil, nil
	case inUpdater && has("tofu output -json"):
		if c.identity && c.cloudName() == "azure" {
			return []byte(`{"identity":{"value":{"client_id":"5a1d0c2e-0000-4000-8000-00000000c11e","tenant_id":"7e2a0000-0000-4000-8000-0000000000aa"}}}`), nil, nil
		}
		return []byte(`{}`), nil, nil
	case has("s3api head-object") && has("updater.tfstate"):
		if !c.identity {
			return notFound("HeadObject")
		}
		return nil, nil, nil
	case has("storage objects describe"):
		exists := c.applied
		if has("/updater/") {
			exists = c.identity
		}
		if !exists {
			return notFound("gs object")
		}
		return []byte("default.tfstate\n"), nil, nil
	case has("storage blob exists"):
		exists := c.applied
		if has("updater.tfstate") {
			exists = c.identity
		}
		return []byte(fmt.Sprintf("%v\n", exists)), nil, nil
	case has("storage buckets describe"):
		if !c.bucket {
			return notFound("bucket")
		}
		return nil, nil, nil
	case has("storage buckets create"), has("storage buckets update"):
		c.bucket = true
		return nil, nil, nil
	case has("storage account show"):
		if !c.bucket {
			return nil, []byte("ResourceNotFound"), errors.New("exit status 3")
		}
		return []byte("/subscriptions/x/storageAccounts/state\n"), nil, nil
	case has("auth print-access-token"):
		return []byte("ya29.fake-token\n"), nil, nil
	case has("services enable"), has("provider register"):
		return nil, nil, nil
	case has("secrets versions access"), has("keyvault secret show"):
		return []byte(c.password + "\n"), nil, nil
	case has("sql backups create"):
		c.snapshots = append(c.snapshots, argAfter(cmd.Args, "--description"))
		return nil, nil, nil
	case has("flexible-server backup create"):
		c.snapshots = append(c.snapshots, argAfter(cmd.Args, "--backup-name"))
		return nil, nil, nil
	case has("aws s3 cp "), has("gcloud storage cat "):
		return []byte(c.state(line)), nil, nil
	case has("storage blob download"):
		return nil, nil, os.WriteFile(argAfter(cmd.Args, "--file"), []byte(c.state(line)), 0o600)
	case has("tofu version"):
		return []byte(`{"terraform_version":"1.11.2"}`), nil, nil
	case has("s3api head-bucket"):
		if !c.bucket {
			return nil, []byte("An error occurred (404) when calling the HeadBucket operation: Not Found"), errors.New("exit status 254")
		}
		return nil, nil, nil
	case has("s3api create-bucket"):
		c.bucket = true
		return nil, nil, nil
	case has("s3api "):
		return nil, nil, nil
	case has("tofu init"):
		return nil, nil, nil
	case has("tofu plan"):
		b, err := os.ReadFile(filepath.Join(cmd.Dir, "main.tf"))
		if err != nil {
			return nil, []byte(err.Error()), err
		}
		c.planned = string(b)
		c.destroying = slices.Contains(cmd.Args, "-destroy")
		for _, arg := range cmd.Args {
			if path, ok := strings.CutPrefix(arg, "-out="); ok {
				return nil, nil, os.WriteFile(path, []byte("plan"), 0o600)
			}
		}
		return nil, nil, errors.New("plan has no -out file")
	case has("tofu show -json"):
		switch {
		case c.destroying && !c.applied:
			return []byte(`{"resource_changes":[]}`), nil, nil
		case c.destroying && c.cloudName() == "gcp":
			return []byte(`{"resource_changes":[
				{"address":"google_sql_database_instance.database","mode":"managed","type":"google_sql_database_instance","name":"database","change":{"actions":["delete"],"before":{"name":"acme-prod-notes-database"}}},
				{"address":"google_sql_user.database","mode":"managed","type":"google_sql_user","name":"database","change":{"actions":["delete"],"before":{"name":"notes"}}}]}`), nil, nil
		case c.destroying:
			sql := ""
			if c.finalBackup {
				sql = fmt.Sprintf(`,{"address":"module.database.google_sql_database_instance.this","mode":"managed","type":"google_sql_database_instance","name":"this","change":{"actions":["delete"],"before":{"name":"acme-notes-sql","settings":[{"final_backup_config":[{"enabled":%v,"retention_days":30}]}]}}}`, !c.finalBackupOff)
			}
			return []byte(fmt.Sprintf(`{"resource_changes":[
				{"address":"module.database.aws_db_instance.this[0]","mode":"managed","type":"aws_db_instance","name":"this","change":{"actions":["delete"],"before":{"identifier":"acme-notes-database","deletion_protection":%v,"skip_final_snapshot":false,"final_snapshot_identifier":"final-acme-notes-database-1a2b3c4d"}}},
				{"address":"aws_security_group.database","mode":"managed","type":"aws_security_group","name":"database","change":{"actions":["delete"],"before":{"name":"acme-notes-database"}}}%s]}`, c.protected, sql)), nil, nil
		case c.replace:
			return []byte(`{"resource_changes":[{"address":"module.database.aws_db_instance.this[0]","mode":"managed","type":"aws_db_instance","name":"this",
				"change":{"actions":["delete","create"],"before":{"identifier":"acme-notes-database","engine_version":"8.4"},"after":{"identifier":"acme-notes-database","engine_version":"9.0"}}}]}`), nil, nil
		case c.resize:
			return []byte(`{"resource_changes":[{"address":"module.database.aws_db_instance.this[0]","mode":"managed","type":"aws_db_instance","name":"this",
				"change":{"actions":["update"],"before":{"identifier":"acme-notes-database","instance_class":"db.t4g.medium"},"after":{"identifier":"acme-notes-database","instance_class":"db.m7g.large"}}}]}`), nil, nil
		case c.applied:
			return []byte(`{"resource_changes":[]}`), nil, nil
		case c.drift && c.bucket:
			return []byte(`{"resource_changes":[
				{"address":"module.database.aws_db_instance.this[0]","mode":"managed","type":"aws_db_instance","name":"this","change":{"actions":["create"],"after":{"identifier":"acme-notes-database"}}},
				{"address":"aws_security_group.database","mode":"managed","type":"aws_security_group","name":"database","change":{"actions":["create"],"after":{"name":"acme-notes-database"}}},
				{"address":"aws_db_parameter_group.database","mode":"managed","type":"aws_db_parameter_group","name":"database","change":{"actions":["create"],"after":{"name":"acme-notes-database"}}}]}`), nil, nil
		}
		switch c.cloudName() {
		case "gcp":
			return []byte(`{"resource_changes":[{"address":"google_sql_database_instance.database","mode":"managed","type":"google_sql_database_instance","name":"database","change":{"actions":["create"],"after":{"name":"acme-prod-notes-database"}}}]}`), nil, nil
		case "azure":
			return []byte(`{"resource_changes":[{"address":"azurerm_mysql_flexible_server.database","mode":"managed","type":"azurerm_mysql_flexible_server","name":"database","change":{"actions":["create"],"after":{"name":"acme-notes-database-1234"}}}]}`), nil, nil
		}
		return []byte(`{"resource_changes":[
			{"address":"module.database.aws_db_instance.this[0]","mode":"managed","type":"aws_db_instance","name":"this","change":{"actions":["create"],"after":{"identifier":"acme-notes-database"}}},
			{"address":"aws_security_group.database","mode":"managed","type":"aws_security_group","name":"database","change":{"actions":["create"],"after":{"name":"acme-notes-database"}}}]}`), nil, nil
	case has("tofu apply"):
		if !c.bucket {
			return nil, []byte("no state bucket"), errors.New("exit status 1")
		}
		if c.destroying && c.deniedOnDestroy {
			return nil, []byte("Error: Error when reading or editing SQL User \"notes\" in instance \"acme-notes-sql\": googleapi: Error 404: The Cloud SQL instance does not exist., instanceDoesNotExist\n\n  with google_sql_user.database,\n  on main.tf line 80, in resource \"google_sql_user\" \"database\":\n\nError: Error, failed to delete instance acme-notes-sql: googleapi: Error 403: The client is not authorized to make this request., notAuthorized\n\n  with module.database.google_sql_database_instance.this,\n  on .terraform/modules/database/main.tf line 30:\n"), errors.New("exit status 1")
		}
		if c.destroying && c.goneOnDestroy {
			return nil, []byte("Error: Error when reading or editing SQL User \"notes\" in instance \"acme-notes-sql\": googleapi: Error 404: The Cloud SQL instance does not exist., instanceDoesNotExist\n\n  with google_sql_user.database,\n  on main.tf line 80, in resource \"google_sql_user\" \"database\":\n\nError: Error when reading or editing Database: googleapi: Error 404: Not Found\n\n  with module.database.google_sql_database.default[0],\n  on .terraform/modules/database/main.tf line 12:\n"), errors.New("exit status 1")
		}
		if c.destroying {
			c.applied, c.destroying = false, false
			return nil, nil, nil
		}
		c.applied, c.resize = true, false
		return nil, nil, nil
	case has("tofu output -json") && strings.Contains(cmd.Dir, "differently-target-outputs-"):
		if c.cluster == "" {
			return []byte(`{}`), nil, nil
		}
		return []byte(c.cluster), nil, nil
	case has("tofu output -json"):
		return []byte(c.outputs()), nil, nil
	case has("secretsmanager get-secret-value"):
		return []byte(`{"username":"notes","password":"` + c.password + `"}` + "\n"), nil, nil
	case has("rds create-db-snapshot"):
		for i, a := range cmd.Args {
			if a == "--db-snapshot-identifier" {
				c.snapshots = append(c.snapshots, cmd.Args[i+1])
			}
		}
		return []byte(`{}`), nil, nil
	case has("rds wait"):
		return nil, nil, nil
	}
	return nil, []byte("the fake cloud does not run " + line), errors.New("exit status 1")
}

func (c *fakeCloud) did(words string) int {
	n := 0
	for _, line := range c.ran {
		if strings.Contains(line, words) {
			n++
		}
	}
	return n
}

func managedFile(chartDir, rest string) string {
	return "version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: aws, account: \"123456789012\", location: eu-west-1}\n" +
		"stacks:\n  notes:\n    target: prod\n    release: " + chartDir + "\n    profile: small\n    inputs: {address: notes.acme.com}\n" + rest
}

// A stack with the small profile gets its database from the cloud's own
// service. diff shows what the tool would create and creates nothing, not
// even the state bucket; apply creates it, reads the password from where
// the cloud keeps it and writes the connection into the Secret; applying
// again changes nothing.
func TestAManagedDatabaseIsPlannedByDiffAndCreatedByApply(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	cloud := newFakeCloud(t, f)
	file := setup(t, managedFile(notesChart(t), ""))

	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"+ stack/notes",
		"on target prod (kubectl context differently-prod)",
		"database: Amazon RDS for MySQL 8.4",
		"; protected against deletion by RDS deletion protection",
		"needs.database: + aws_db_instance acme-notes-database",
		"needs.database: + aws_security_group acme-notes-database",
		"before you apply: Storage only grows",
		"state: apply first creates the bucket differently-acme-prod-123456789012-state",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if cloud.bucket || cloud.applied || cloud.did("tofu apply") != 0 || len(f.applied) != 0 {
		t.Fatalf("diff changed something: %v", cloud.ran)
	}
	// The cluster's private subnets and its security group reach the files.
	for _, want := range []string{"subnet-0aaa", "subnet-0bbb", "sg-0cluster", "sg-0nodes", "vpc-0abc"} {
		if !strings.Contains(cloud.planned, want) {
			t.Errorf("the rendered files lack %s", want)
		}
	}
	if strings.Contains(cloud.planned, "subnet-0pub") {
		t.Error("a public subnet reached the database")
	}

	out, errOut, err := runCLI(t, "", "apply", "-f", file)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	if !cloud.bucket || !cloud.applied {
		t.Fatal("apply did not create the bucket and the database")
	}
	// The URL asks the driver to check the server's certificate and name.
	want := "mysql://notes:" + fakePassword + "@acme-notes-database.abc.eu-west-1.rds.amazonaws.com:3306/notes?sslaccept=strict"
	if got := f.secrets["notes/notes"]["DATABASE_URL"]; got != want {
		t.Errorf("DATABASE_URL does not point at the managed database with verified TLS")
	}
	for _, name := range []string{"notes/notes-database"} {
		if _, ok := f.secrets[name]; ok {
			t.Errorf("a container's Secret %s was written for a managed need", name)
		}
	}
	// The password is in the Secret and nowhere else.
	for _, text := range append([]string{out, errOut, fmt.Sprint(f.release)}, f.ran...) {
		if strings.Contains(text, fakePassword) {
			t.Fatalf("the password leaked: %s", text)
		}
	}

	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Errorf("diff after apply:\n%s", out)
	}
	applies := cloud.did("tofu apply")
	mustCLI(t, "apply", "-f", file)
	if cloud.did("tofu apply") != applies {
		t.Error("applying again ran the tool's apply")
	}

	// The cloud rotates the password: diff names the key, apply writes the
	// new connection and restarts the services, and neither shows it.
	cloud.mu.Lock()
	cloud.password = "rotated-by-rds"
	cloud.mu.Unlock()
	out = mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "secret keys: DATABASE_URL changed where they come from") {
		t.Errorf("diff after a rotation:\n%s", out)
	}
	out, errOut, err = runCLI(t, "", "apply", "-f", file)
	if err != nil {
		t.Fatalf("apply after a rotation: %v\n%s", err, errOut)
	}
	if got := f.secrets["notes/notes"]["DATABASE_URL"]; !strings.Contains(got, "rotated-by-rds") || f.restarts != 1 {
		t.Errorf("the rotated password did not reach the Secret, or nothing restarted (%d)", f.restarts)
	}
	for _, text := range append([]string{out, errOut}, f.ran...) {
		if strings.Contains(text, "rotated-by-rds") {
			t.Fatalf("the rotated password leaked: %s", text)
		}
	}
	if cloud.did("tofu apply") != applies {
		t.Error("a rotation ran the tool's apply")
	}
}

// The certificate authorities of a managed database reach the stack's
// Secret on a cluster, read from the bundle of the database's region, and
// the chart mounts that key as a file. Nothing else is fetched.
func TestTheDatabasesCertificateAuthoritiesReachTheSecret(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	newFakeCloud(t, f)
	var fetched []string
	fetchCertificate = func(_ context.Context, u string) (string, error) {
		fetched = append(fetched, u)
		return "-----BEGIN CERTIFICATE-----\nUkRTIGV1LXdlc3QtMQ==\n-----END CERTIFICATE-----\n", nil
	}
	dir := notesChart(t)
	description := filepath.Join(dir, "stack.yaml")
	b, err := os.ReadFile(description)
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), "    DATABASE_URL: {need: database}\n", "    DATABASE_URL: {need: database}\n    DATABASE_CA: {need: database, field: caCertificate}\n", 1))
	if err := os.WriteFile(description, b, 0o644); err != nil {
		t.Fatal(err)
	}
	// The chart mounts the key as a file, as the chart contract asks.
	web := filepath.Join(dir, "templates", "web.yaml")
	if b, err = os.ReadFile(web); err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), "            initialDelaySeconds: 20\n---", `            initialDelaySeconds: 20
          volumeMounts:
            - name: database-ca
              mountPath: /etc/notes/ca
              readOnly: true
      volumes:
        - name: database-ca
          secret:
            secretName: {{ include "notes.secret" . }}
            items:
              - key: DATABASE_CA
                path: ca.pem
---`, 1))
	if err := os.WriteFile(web, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, errOut, err := runCLI(t, "", "apply", "-f", setup(t, managedFile(dir, ""))); err != nil {
		t.Fatalf("apply: %v\n%s%s", err, out, errOut)
	}
	if !slices.Equal(fetched, []string{"https://truststore.pki.rds.amazonaws.com/eu-west-1/eu-west-1-bundle.pem"}) {
		t.Errorf("fetched %v", fetched)
	}
	if got := f.secrets["notes/notes"]["DATABASE_CA"]; !strings.Contains(got, "UkRTIGV1LXdlc3QtMQ==") {
		t.Errorf("DATABASE_CA is %q", got)
	}
}

// apply applies the plan diff showed and no other. If the tool plans
// something else by the time apply asks again, nothing is applied.
func TestOnlyThePlanThatWasShownIsApplied(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	cloud := newFakeCloud(t, f)
	cloud.drift = true
	_, _, err := runCLI(t, "", "apply", "-f", setup(t, managedFile(notesChart(t), "")))
	if err == nil || !strings.Contains(err.Error(), "the plan changed since it was shown, so nothing was applied") || !strings.Contains(err.Error(), "needs.database: + aws_db_parameter_group acme-notes-database") {
		t.Fatalf("apply: %v", err)
	}
	if cloud.did("tofu apply") != 0 || f.upgrades != 0 {
		t.Errorf("the changed plan was applied, or the chart installed without its database")
	}
}

// A managed database the file stops asking for (the need is now one the
// person runs) is still running. Nothing deletes it, and diff does not
// pass over it in silence.
func TestAManagedNeedThatLeavesTheFileIsNotForgotten(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	cloud := newFakeCloud(t, f)
	chartDir := notesChart(t)
	file := setup(t, managedFile(chartDir, ""))
	mustCLI(t, "apply", "-f", file)

	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	if err := os.WriteFile(file, []byte(managedFile(chartDir, "    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	applies := cloud.did("tofu apply")
	out, _, err := runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(out, "the file no longer asks for the managed mysql (database)") || !strings.Contains(out, "Differently never deletes a database") {
		t.Fatalf("apply after the need left the file: %v\n%s", err, out)
	}
	if cloud.did("tofu apply") != applies || strings.Contains(f.secrets["notes/notes"]["DATABASE_URL"], "db.acme.internal") {
		t.Error("something was applied")
	}

	// The tool's own plan for a need that left: its database is refused
	// like any other deletion, whatever surrounds it.
	n := &stackNeeds{plan: needs.Plan{Changes: []needs.Change{
		{Role: "olddb", Action: needs.ActionDestroy, Type: "aws_db_instance", Name: "acme-notes-olddb", Primary: true, Removed: true},
		{Action: needs.ActionDestroy, Type: "aws_security_group", Name: "acme-notes-olddb"},
	}}}
	if _, refused := n.details(); refused == nil || !strings.Contains(refused.Error(), "needs.olddb: the file no longer asks for it as a managed need, and applying would delete aws_db_instance acme-notes-olddb") {
		t.Errorf("a plan that deletes a removed need's database: %v", refused)
	}
}

// Two targets that would share a kubectl context: the name would not say
// which cluster a stack goes to, so the file is refused.
func TestTargetsThatShareAContextAreRefused(t *testing.T) {
	needHelm(t)
	realServer(t)
	newFakeCluster(t, "differently")
	// Two targets in one Google Cloud project and region would share GKE's
	// context, which is named after the project, the region and the
	// cluster. The file refuses them before a stack could go to either.
	body := "version: 2\ninstallation: acme\ntargets:\n  east: {cloud: gcp, account: acme-prod, location: us-central1}\n" +
		"  west: {cloud: gcp, account: acme-prod, location: us-central1}\n" +
		"stacks:\n  notes:\n    target: east\n    release: " + notesChart(t) + "\n" + evaluation
	out, _, _ := runCLI(t, "", "diff", "-f", setup(t, body))
	if !strings.Contains(out, "targets.east and targets.west name the same cluster") {
		t.Errorf("diff:\n%s", out)
	}

	// A target and a context together would send the chart one way and a
	// managed database the other.
	out, _, _ = runCLI(t, "", "diff", "-f", setup(t, managedFile(notesChart(t), "    context: differently\n")))
	if !strings.Contains(out, "context: give target or context, not both") {
		t.Errorf("diff with a target and a context:\n%s", out)
	}
}

// An update takes a snapshot of the managed database before Helm runs the
// migration, and a failed update names it.
func TestAnUpdateSnapshotsTheManagedDatabaseFirst(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	cloud := newFakeCloud(t, f)
	mustCLI(t, "apply", "-f", setup(t, managedFile(notesChart(t), "")))
	if len(cloud.snapshots) != 0 {
		t.Fatalf("a first install took a snapshot: %v", cloud.snapshots)
	}

	file := setup(t, managedFile(newerNotes(t, "1.5.0", ""), ""))
	f.helmFail = "pre-upgrade hooks failed"
	_, _, err := runCLI(t, "", "apply", "-f", file)
	if len(cloud.snapshots) != 1 || !strings.Contains(cloud.snapshots[0], "1-5-0") {
		t.Fatalf("snapshots = %v", cloud.snapshots)
	}
	if err == nil || !strings.Contains(err.Error(), "The database as it was before this update is in the snapshot "+cloud.snapshots[0]) {
		t.Errorf("the failure does not name the snapshot: %v", err)
	}
}

// A change to the database itself, with the version as it was, gets a
// snapshot first too: a new size restarts it, and a resize can go wrong.
func TestAChangeToTheManagedDatabaseSnapshotsItFirst(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	cloud := newFakeCloud(t, f)
	file := setup(t, managedFile(notesChart(t), ""))
	mustCLI(t, "apply", "-f", file)
	mustCLI(t, "apply", "-f", file)
	if len(cloud.snapshots) != 0 {
		t.Fatalf("applying with nothing to change took a snapshot: %v", cloud.snapshots)
	}

	cloud.resize = true
	applies := cloud.did("tofu apply")
	mustCLI(t, "apply", "-f", file)
	if len(cloud.snapshots) != 1 || cloud.did("tofu apply") != applies+1 {
		t.Fatalf("snapshots = %v, applies %d → %d", cloud.snapshots, applies, cloud.did("tofu apply"))
	}
	// The snapshot came before the tool changed anything.
	snapshot, apply := -1, -1
	for i, line := range cloud.ran {
		if strings.Contains(line, "rds create-db-snapshot") {
			snapshot = i
		}
		if strings.Contains(line, "tofu apply") {
			apply = i
		}
	}
	if snapshot > apply {
		t.Errorf("the snapshot (command %d) came after the change (command %d)", snapshot, apply)
	}
}

// A plan that would put a new, empty database in place of the one with the
// data is shown and never applied.
func TestReplacingAManagedDatabaseIsRefused(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	cloud := newFakeCloud(t, f)
	file := setup(t, managedFile(notesChart(t), ""))
	mustCLI(t, "apply", "-f", file)

	cloud.replace = true
	applies := cloud.did("tofu apply")
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "this would delete aws_db_instance acme-notes-database and its data") {
		t.Errorf("diff:\n%s", out)
	}
	// The small profile protects the database, and the refusal says how a
	// person lifts that before deleting it by hand.
	if !strings.Contains(out, "While its deletion protection is on, the cloud refuses to delete it too: set deletionProtection: false in the need's settings and apply first") {
		t.Errorf("the refusal does not say how to lift the protection:\n%s", out)
	}
	if _, _, err := runCLI(t, "", "apply", "-f", file); err == nil {
		t.Error("apply went ahead")
	}
	if cloud.did("tofu apply") != applies {
		t.Error("the replacement was applied")
	}
}

// A managed need is created in a cloud account, so a stack on a bare
// kubectl context cannot have one; and a missing tool is said with its fix.
func TestAManagedNeedWantsATargetAndTheTool(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab", "differently-prod")
	newFakeCloud(t, f)
	out := mustCLI(t, "diff", "-f", setup(t, stackFile(notesChart(t), "    profile: small\n    inputs: {address: notes.acme.com}\n")))
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "names only a kubectl context") {
		t.Errorf("a managed need on a context:\n%s", out)
	}

	toolRunner = noTool{}
	out = mustCLI(t, "diff", "-f", setup(t, managedFile(notesChart(t), "")))
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "Neither `tofu` nor `terraform` is installed") {
		t.Errorf("with no tool:\n%s", out)
	}
}

type noTool struct{}

func (noTool) LookPath(string) (string, error) { return "", errors.New("not found") }
func (noTool) Run(context.Context, needs.Command) ([]byte, []byte, error) {
	return nil, nil, errors.New("not run")
}

// The accept and adjust levels of the OpenWork example ask the cloud for
// their database and cache: each must come to a recipe, with the settings
// the file gives accepted by it.
func TestTheOpenWorkLevelsComeToRecipes(t *testing.T) {
	for level, want := range map[string][]string{
		"accept": {"database: Cloud SQL for MySQL 8.4"},
		"adjust": {"cache: Amazon ElastiCache", "database: Amazon RDS for MySQL 8.4"},
	} {
		t.Run(level, func(t *testing.T) {
			m, err := manifest.Load("../../examples/stacks/openwork/install/" + level + "/differently.yaml")
			if err != nil {
				t.Fatal(err)
			}
			s := m.Stacks["openwork"]
			b, err := os.ReadFile("../../examples/stacks/openwork/stack.yaml")
			if err != nil {
				t.Fatal(err)
			}
			d, err := chart.Parse(b)
			if err != nil {
				t.Fatal(err)
			}
			dep := d.Plan("openwork", s, platform.Cluster)
			if len(dep.Problems) != 0 {
				t.Fatalf("problems: %v", dep.Problems)
			}
			target := m.Targets[s.Target]
			req := needs.Request{Installation: m.Installation, Stack: "openwork", StackVersion: s.Version, Profile: dep.Profile,
				Target: needs.Target{Name: s.Target, Cloud: target.Cloud, Account: target.Account, Location: target.Location},
				Needs:  map[string]needs.Need{}}
			for _, n := range managedNeeds(dep) {
				req.Needs[n.Name] = needs.Need{Type: n.Type, Version: n.Version, Provider: needs.ProviderManaged, Overrides: overrides(n.Settings)}
			}
			res, err := (&needs.Engine{}).Resolve(req)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range res.Needs {
				got = append(got, r.Role+": "+r.Summary)
			}
			for i, w := range want {
				if i >= len(got) || !strings.HasPrefix(got[i], w) {
					t.Errorf("needs = %v, want %v", got, want)
					break
				}
			}
		})
	}
}

// A cluster differently cloud apply created says which network it runs in,
// and a managed need joins that one: the cloud's CLI is not asked.
func TestAManagedNeedJoinsTheNetworkTheClusterRecorded(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	cloud := newFakeCloud(t, f)
	cloud.bucket = true
	cloud.cluster = `{"cluster":{"value":{"name":"differently"}},"network":{"value":{"vpc_id":"vpc-0state",` +
		`"private_subnets":["subnet-0two","subnet-0one"],"node_security_groups":["sg-0node","sg-0primary"]}}}`
	mustCLI(t, "diff", "-f", setup(t, managedFile(notesChart(t), "")))
	for _, want := range []string{"vpc-0state", "subnet-0one", "subnet-0two", "sg-0node", "sg-0primary"} {
		if !strings.Contains(cloud.planned, want) {
			t.Errorf("the rendered files lack %s", want)
		}
	}
	if strings.Contains(cloud.planned, "vpc-0abc") || cloud.did("describe-cluster") != 0 {
		t.Errorf("the cloud's CLI was asked for the network the cluster recorded: %v", cloud.ran)
	}
}

func TestNetworkFromOutputs(t *testing.T) {
	aks := &infraAzureOutputs{}
	aks.Network.NetworkID, aks.Network.NodesSubnetID, aks.Network.PrivateEndpointSubnetID = "vnet", "nodes", "endpoints"
	aks.Network.PrivateDNSZones = map[string]string{infraAKSMySQLZone: "zone-id"}
	n, ok := networkFromOutputs(infraTargetOutputs{Azure: aks})
	// The endpoint subnet, never the nodes', and the zone the cluster linked.
	if !ok || n.ID != "vnet" || !slices.Equal(n.PrivateSubnets, []string{"endpoints"}) || n.PrivateDNSZones[infraAKSMySQLZone] != "zone-id" {
		t.Errorf("azure: %+v %v", n, ok)
	}
	gke := &infraGCPOutputs{}
	gke.Network.Network, gke.Network.Subnetwork = "net", "subnet"
	if n, ok := networkFromOutputs(infraTargetOutputs{GCP: gke}); !ok || n.ID != "net" || !slices.Equal(n.PrivateSubnets, []string{"subnet"}) {
		t.Errorf("gcp: %+v %v", n, ok)
	}
	eks := &infraAWSOutputs{}
	eks.Network.VPCID, eks.Network.PrivateSubnets, eks.Network.NodeSecurityGroups = "vpc", []string{"b", "a"}, []string{"sg-2", "sg-1", "sg-2"}
	if n, ok := networkFromOutputs(infraTargetOutputs{AWS: eks}); !ok || !slices.Equal(n.PrivateSubnets, []string{"a", "b"}) || !slices.Equal(n.ClientSecurityGroups, []string{"sg-1", "sg-2"}) {
		t.Errorf("aws: %+v %v", n, ok)
	}
	// Outputs without the network a need joins: the CLI is asked instead.
	if _, ok := networkFromOutputs(infraTargetOutputs{Azure: &infraAzureOutputs{}}); ok {
		t.Error("an empty network was taken")
	}
}
