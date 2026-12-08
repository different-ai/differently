package chart

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/platform"
)

// A description with a bucket: the keys in the Secret, the rest in values.
const withBucket = `
release: notes
secret:
  value: secret.existingSecret
  keys:
    DATABASE_URL: {need: database}
    S3_ACCESS_KEY_ID: {need: files, field: accessKey}
    S3_SECRET_ACCESS_KEY: {need: files, field: secretKey}
needs:
  database: {type: mysql, version: "8.4"}
  files: {type: objectStorage}
values:
  storage.endpoint: {need: files, field: endpoint}
  storage.bucket: {need: files, field: bucket}
  storage.region: {need: files, field: region}
  storage.forcePathStyle: {need: files, field: pathStyle}
profiles:
  evaluation: {}
  production: {}
update:
  from: ">=1.0.0"
  migration: {rolling: true, reversible: false}
`

func bucketDescription(t *testing.T, edit func(string) string) *Description {
	t.Helper()
	text := withBucket
	if edit != nil {
		text = edit(text)
	}
	d, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestValidateObjectStorage(t *testing.T) {
	if bad := bucketDescription(t, nil).Validate("1.4.2"); len(bad) != 0 {
		t.Fatalf("a description with a bucket should be valid: %v", bad)
	}
	// An application that also speaks Azure Blob Storage lists it, writes
	// api as one name or a list, and takes the fields that protocol gives.
	for _, api := range []string{"api: s3", "api: [s3]", "api: [s3, azure-blob]"} {
		d := bucketDescription(t, func(s string) string {
			s = strings.Replace(s, "type: objectStorage}", "type: objectStorage, "+api+"}", 1)
			return strings.Replace(s, "  storage.forcePathStyle: {need: files, field: pathStyle}\n",
				"  storage.forcePathStyle: {need: files, field: pathStyle}\n  storage.api: {need: files, field: api}\n  storage.accountUrl: {need: files, field: accountURL}\n  storage.container: {need: files, field: container}\n", 1)
		})
		if bad := d.Validate("1.4.2"); strings.Contains(api, "azure-blob") && len(bad) != 0 {
			t.Errorf("%s: %v", api, bad)
		} else if !strings.Contains(api, "azure-blob") && !slices.Contains(bad, "values.storage.accountUrl: accountURL is Azure Blob Storage's, and this need's api does not list azure-blob") {
			t.Errorf("%s took accountURL: %v", api, bad)
		}
		if n := d.Needs["files"]; !n.API.Speaks(APIS3) || n.API.Speaks(APIAzureBlob) != strings.Contains(api, "azure-blob") {
			t.Errorf("%s read as %v", api, n.API)
		}
	}
	if (APIs{}).Speaks(APIAzureBlob) || !(APIs{}).Speaks(APIS3) {
		t.Error("no api is not s3 alone")
	}
	if _, err := Parse([]byte("needs:\n  files: {type: objectStorage, api: {s3: true}}\n")); err == nil || !strings.Contains(err.Error(), "api: write s3, or a list such as [s3, azure-blob]") {
		t.Errorf("an api that is a mapping: %v", err)
	}
	swap := func(old, new string) func(string) string {
		return func(s string) string {
			if !strings.Contains(s, old) {
				t.Fatalf("no %q to replace", old)
			}
			return strings.Replace(s, old, new, 1)
		}
	}
	for _, c := range []struct {
		name string
		edit func(string) string
		want string
	}{
		{"no url form", swap("S3_ACCESS_KEY_ID: {need: files, field: accessKey}", "S3_URL: {need: files}"),
			"secret.keys.S3_URL: object storage has no single connection URL; name a field: endpoint, bucket, region, pathStyle, accessKey, secretKey, api, accountURL or container"},
		{"a database's field", swap("{need: files, field: region}", "{need: files, field: host}"),
			"values.storage.region: object storage gives endpoint, bucket, region, pathStyle, accessKey, secretKey, api, accountURL or container, not host"},
		{"a bucket's field of a database", swap("DATABASE_URL: {need: database}", "DATABASE_URL: {need: database, field: bucket}"),
			"secret.keys.DATABASE_URL: only an objectStorage need gives bucket; this one is mysql"},
		{"a key in a chart value", swap("{need: files, field: bucket}", "{need: files, field: secretKey}"),
			"values.storage.bucket: a need's secretKey carries a password, so it belongs in secret.keys, not in a chart value"},
		{"nothing takes it", func(s string) string {
			for _, line := range strings.Split(s, "\n") {
				if strings.Contains(line, "need: files") {
					s = strings.Replace(s, line+"\n", "", 1)
				}
			}
			return s
		}, "needs.files: nothing takes its bucket; add, for example, S3_BUCKET: {need: files, field: bucket} and a key for each of endpoint, accessKey and secretKey"},
		{"a type that is not one", swap("type: objectStorage", "type: s3"),
			`needs.files.type: "s3" is not one of mysql, postgres, redis, objectStorage, sandboxes, cloudflareWorker, vercelFunction`},
		{"an api without s3", swap("type: objectStorage}", "type: objectStorage, api: [azure-blob]}"),
			"needs.files.api: list s3: every bucket Differently gives is reached over S3, and azure-blob is used only on Azure, where the application can take the stack identity"},
		{"an api that is not one", swap("type: objectStorage}", "type: objectStorage, api: [s3, gcs]}"),
			`needs.files.api: "gcs" is not one of s3, azure-blob`},
		{"an api twice", swap("type: objectStorage}", "type: objectStorage, api: [s3, s3]}"),
			"needs.files.api: s3 is listed twice"},
		{"an api on a database", swap(`{type: mysql, version: "8.4"}`, `{type: mysql, version: "8.4", api: s3}`),
			"needs.database.api: only an objectStorage need has an api; this one is mysql"},
		{"azure-blob's fields without azure-blob", swap("{need: files, field: region}", "{need: files, field: accountURL}"),
			"values.storage.region: accountURL is Azure Blob Storage's, and this need's api does not list azure-blob"},
		{"azure-blob with nothing to take its fields", swap("type: objectStorage}", "type: objectStorage, api: [s3, azure-blob]}"),
			"needs.files: its api lists azure-blob, and nothing takes its api, accountURL, container; the application is given either S3 or Azure Blob Storage, and reads api to know which"},
	} {
		bad := bucketDescription(t, c.edit).Validate("1.4.2")
		if !slices.Contains(bad, c.want) {
			t.Errorf("%s: want %q in\n%s", c.name, c.want, strings.Join(bad, "\n"))
		}
	}
}

const bucketStack = `
release: ./notes
target: aws-prod
profile: production
needs:
  database: {existing: env:DB_URL}
  files:
    existing:
      endpoint: https://s3.eu-west-1.amazonaws.com
      bucket: acme-notes-files
      region: eu-west-1
      accessKey: env:FILES_ACCESS_KEY
      secretKey: file:/run/secrets/files
`

func TestPlanTakesABucketYouAlreadyHave(t *testing.T) {
	d := bucketDescription(t, nil)
	p := d.Plan("notes", stackFrom(t, bucketStack), platform.Cluster)
	if len(p.Problems) != 0 {
		t.Fatalf("problems: %v", p.Problems)
	}
	files := need(p, "files")
	if files.How != Existing || files.Bucket == nil || files.Bucket.Bucket != "acme-notes-files" || files.Existing != "" {
		t.Fatalf("files = %+v", files)
	}
	if got := value(p, "storage.endpoint"); got != "need:files.endpoint" {
		t.Errorf("storage.endpoint = %v", got)
	}
	if k := key(p, "S3_SECRET_ACCESS_KEY"); k.From != FromNeed || k.Field != "secretKey" {
		t.Errorf("S3_SECRET_ACCESS_KEY = %+v", k)
	}

	// The plan is shown and stored: it holds the references, never a key.
	read := func(ref string) (string, error) {
		return map[string]string{"env:FILES_ACCESS_KEY": "AKIAEXAMPLE", "file:/run/secrets/files": "wJalrSecret\n", "env:DB_URL": "mysql://u:p@h/d"}[ref], nil
	}
	c, err := files.Bucket.Connection(read)
	if err != nil {
		t.Fatal(err)
	}
	db, _ := ParseConnection("mysql://u:p@h/d")
	connections := map[string]Connection{"files": c, "database": db}
	values, err := p.HelmValues(connections)
	if err != nil {
		t.Fatal(err)
	}
	storage := values["storage"].(map[string]any)
	if storage["endpoint"] != "https://s3.eu-west-1.amazonaws.com" || storage["bucket"] != "acme-notes-files" || storage["region"] != "eu-west-1" || storage["forcePathStyle"] != false {
		t.Errorf("values.storage = %v", storage)
	}
	data, changed, err := p.SecretData(nil, connections, read)
	if err != nil {
		t.Fatal(err)
	}
	if string(data["S3_ACCESS_KEY_ID"]) != "AKIAEXAMPLE" || string(data["S3_SECRET_ACCESS_KEY"]) != "wJalrSecret" {
		t.Errorf("the Secret's keys = %q, %q", data["S3_ACCESS_KEY_ID"], data["S3_SECRET_ACCESS_KEY"])
	}
	if strings.Join(changed, ",") != "DATABASE_URL,S3_ACCESS_KEY_ID,S3_SECRET_ACCESS_KEY" {
		t.Errorf("changed = %v", changed)
	}
	shown, _ := json.Marshal([]any{p, values})
	for _, secret := range []string{"AKIAEXAMPLE", "wJalrSecret"} {
		if strings.Contains(string(shown), secret) {
			t.Errorf("%s is in the plan or the chart values", secret)
		}
	}

	// A key that cannot be read names its field and reference.
	_, err = files.Bucket.Connection(func(ref string) (string, error) { return "", errors.New(ref + " is not set") })
	if err == nil || err.Error() != "existing.accessKey: env:FILES_ACCESS_KEY is not set" {
		t.Errorf("err = %v", err)
	}
	if _, err = files.Bucket.Connection(func(string) (string, error) { return " ", nil }); err == nil || !strings.Contains(err.Error(), "existing.accessKey: env:FILES_ACCESS_KEY is empty") {
		t.Errorf("an empty key: %v", err)
	}
}

func TestPlanSaysWhatIsWrongWithABucket(t *testing.T) {
	d := bucketDescription(t, nil)
	for _, c := range []struct{ name, needs, want string }{
		{"one reference", "files: {existing: env:FILES_URL}",
			"needs.files.existing: a bucket is not one URL; write a mapping with endpoint, bucket, region, accessKey and secretKey, the two keys as credential references (env:NAME or file:/path)"},
		{"a mapping for a database", "database: {existing: {endpoint: https://h, bucket: abc, accessKey: env:A, secretKey: env:B}}",
			"needs.database.existing: a mysql is given as one credential reference to its connection URL (env:NAME or file:/path); the mapping form is for object storage"},
		{"keys in the endpoint", "files: {existing: {endpoint: https://AKIA:hunter2@s3.example.com, bucket: abc, accessKey: env:A, secretKey: env:B}}",
			"needs.files.existing.endpoint: write the address alone, such as https://s3.eu-west-1.amazonaws.com: no bucket, no path and no credentials in it"},
		{"a path in the endpoint", "files: {existing: {endpoint: https://s3.example.com/abc, bucket: abc, accessKey: env:A, secretKey: env:B}}",
			"needs.files.existing.endpoint: write the address alone, such as https://s3.eu-west-1.amazonaws.com: no bucket, no path and no credentials in it"},
		{"the key itself", "files: {existing: {endpoint: https://s3.example.com, bucket: abc, accessKey: AKIAEXAMPLE, secretKey: env:B}}",
			"needs.files.existing.accessKey: give a credential reference (env:NAME or file:/path), never the key itself"},
		{"no bucket", "files: {existing: {endpoint: https://s3.example.com, accessKey: env:A, secretKey: env:B}}",
			"needs.files.existing.bucket: name the bucket"},
		{"a bucket name S3 refuses", "files: {existing: {endpoint: https://s3.example.com, bucket: My_Bucket, accessKey: env:A, secretKey: env:B}}",
			`needs.files.existing.bucket: "My_Bucket" is not a bucket name: 3 to 63 lower-case letters, digits, dots and hyphens`},
		{"existing and provider", "files: {provider: managed, existing: {endpoint: https://s3.example.com, bucket: abc, accessKey: env:A, secretKey: env:B}}",
			"needs.files: give existing or provider, not both"},
		{"a container outside evaluation", "files: {provider: container}",
			"needs.files: a objectStorage container is for the evaluation profile only: it has no backups and its data lives on one node. Use provider: managed, or existing"},
	} {
		p := d.Plan("notes", stackFrom(t, "release: ./notes\ntarget: aws-prod\nprofile: production\nneeds:\n  "+c.needs+"\n"), platform.Cluster)
		if !slices.Contains(p.Problems, c.want) {
			t.Errorf("%s: want %q in\n%s", c.name, c.want, strings.Join(p.Problems, "\n"))
		}
		if strings.Contains(strings.Join(p.Problems, "\n"), "hunter2") {
			t.Errorf("%s: a problem repeats what was in the endpoint", c.name)
		}
	}

	// With nothing said: a container to try it out, the cloud's own otherwise.
	if how := need(d.Plan("notes", stackFrom(t, "release: ./notes\ntarget: t\nprofile: evaluation\n"), platform.Cluster), "files").How; how != Container {
		t.Errorf("evaluation: %s", how)
	}
	if how := need(d.Plan("notes", stackFrom(t, "release: ./notes\ntarget: t\nprofile: production\n"), platform.Cluster), "files").How; how != Managed {
		t.Errorf("production: %s", how)
	}
}

func TestAStackNeedReadsAndWritesBothFormsOfExisting(t *testing.T) {
	var s Stack
	if err := yaml.UnmarshalStrict([]byte(bucketStack), &s); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var again Stack
	if err := json.Unmarshal(b, &again); err != nil {
		t.Fatal(err)
	}
	if again.Needs["database"].Existing != "env:DB_URL" || again.Needs["database"].Bucket != nil {
		t.Errorf("database = %+v", again.Needs["database"])
	}
	if got := again.Needs["files"]; got.Existing != "" || got.Bucket == nil || *got.Bucket != *s.Needs["files"].Bucket {
		t.Errorf("files = %+v", got)
	}
	for _, text := range []string{
		"needs: {files: {existing: {endpoint: https://h, bucket: abc, acessKey: env:A}}}",
		"needs: {files: {sise: small}}",
		"needs: {files: {existing: [a]}}",
	} {
		if err := yaml.UnmarshalStrict([]byte(text), &s); err == nil {
			t.Errorf("%s should be refused", text)
		}
	}
}

func TestRunObjectStorageInCluster(t *testing.T) {
	s3, err := RunInCluster("open-work", "files", ObjectStorage, "work", "s3cr3t")
	if err != nil {
		t.Fatal(err)
	}
	want := Connection{Endpoint: "http://open-work-files.work.svc.cluster.local:7070", Bucket: "open-work-files", Region: "us-east-1", PathStyle: true,
		AccessKey: "open-work-files", SecretKey: "s3cr3t"}
	if s3.Connection != want || s3.Workload != "statefulset/open-work-files" {
		t.Errorf("connection = %+v, workload %s", s3.Connection, s3.Workload)
	}
	b, _ := yaml.Marshal(s3.Objects)
	objects := string(b)
	if strings.Contains(objects, "s3cr3t") || s3.Secret == nil || !strings.Contains(objects, "secretKeyRef") {
		t.Error("the secret key belongs in the Secret and nowhere else")
	}
	for _, part := range []string{
		"kind: NetworkPolicy", "podSelector: {}", // its own namespace only
		"image: versity/versitygw:v1.11.0@sha256:", // pinned
		"mkdir", "/data/open-work-files", // the bucket
		"kind: StatefulSet", "storage: 10Gi",
	} {
		if !strings.Contains(objects, part) {
			t.Errorf("the objects lack %q:\n%s", part, objects)
		}
	}
	if !CanRunInCluster(ObjectStorage) || !ContainerHoldsData(ObjectStorage) || ContainerHoldsData("redis") {
		t.Error("object storage runs in the cluster, on a disk, behind a key")
	}
}

// A description may name the chart values that take the name of the
// application's Kubernetes service account, which Differently makes and
// the stack identity is federated to on a cluster. It is optional, and
// changes nothing about the bucket: S3 credentials are handed out all the
// same, and the evaluation profile still runs the bucket in the cluster.
func TestTheApplicationsServiceAccountIsOptional(t *testing.T) {
	const sa = "serviceAccount:\n  value: serviceAccount.name\n  also: [worker.serviceAccountName]\nneeds:\n"
	d := bucketDescription(t, func(s string) string { return strings.Replace(s, "needs:\n", sa, 1) })
	if bad := d.Validate("1.4.2"); len(bad) != 0 {
		t.Fatalf("a description with a service account: %v", bad)
	}
	for profile, how := range map[string]string{"evaluation": Container, "production": Managed} {
		p := d.Plan("notes", stackFrom(t, "release: ./notes\ntarget: t\nprofile: "+profile+"\n"), platform.Cluster)
		if len(p.Problems) != 0 {
			t.Fatalf("%s: %v", profile, p.Problems)
		}
		if n := need(p, "files"); n.How != how {
			t.Errorf("%s: %+v", profile, n)
		}
		if p.ServiceAccount != "notes" {
			t.Errorf("%s: service account %q", profile, p.ServiceAccount)
		}
		set := map[string]any{}
		for _, v := range p.Values {
			if v.From == "Differently" {
				set[v.Path] = v.Value
			}
		}
		if set["serviceAccount.name"] != "notes" || set["worker.serviceAccountName"] != "notes" {
			t.Errorf("%s: values %v", profile, set)
		}
	}
	p := d.Plan("notes", stackFrom(t, "release: ./notes\ntarget: t\nprofile: production\nvalues:\n  serviceAccount.name: mine\n"), platform.Cluster)
	if got := strings.Join(p.Problems, "\n"); !strings.Contains(got, "values.serviceAccount.name: Differently sets this (the application's service account)") {
		t.Errorf("a stack that sets the service account's name:\n%s", got)
	}
	if p := bucketDescription(t, nil).Plan("notes", stackFrom(t, "release: ./notes\ntarget: t\nprofile: production\n"), platform.Cluster); p.ServiceAccount != "" {
		t.Errorf("a service account with none described: %q", p.ServiceAccount)
	}

	for name, edit := range map[string]string{
		"serviceAccount.value: name the chart value":                                              "serviceAccount:\n  also: [worker.serviceAccountName]\nneeds:\n",
		`serviceAccount: "service account" is not a chart value path such as serviceAccount.name`: "serviceAccount:\n  value: \"service account\"\nneeds:\n",
	} {
		d := bucketDescription(t, func(s string) string { return strings.Replace(s, "needs:\n", edit, 1) })
		if got := strings.Join(d.Validate("1.4.2"), "\n"); !strings.Contains(got, name) {
			t.Errorf("want %q in:\n%s", name, got)
		}
	}
}

// A bucket's connection says which protocol the application is given: s3
// unless the bucket is handed out as Azure Blob Storage, whose two fields
// are empty otherwise, as the S3 fields are then.
func TestABucketSaysWhichProtocolItIsGiven(t *testing.T) {
	s3 := Connection{Endpoint: "https://s3.eu-west-1.amazonaws.com", Bucket: "acme-files", Region: "eu-west-1", AccessKey: "AKIA", SecretKey: "wJalr"}
	blob := Connection{API: APIAzureBlob, AccountURL: "https://acmefiles.blob.core.windows.net/", Container: "files"}
	for _, c := range []struct {
		c     Connection
		field string
		want  string
	}{
		{s3, "api", "s3"}, {s3, "accountURL", ""}, {s3, "container", ""}, {s3, "endpoint", "https://s3.eu-west-1.amazonaws.com"},
		{blob, "api", "azure-blob"}, {blob, "accountURL", "https://acmefiles.blob.core.windows.net/"}, {blob, "container", "files"},
		{blob, "endpoint", ""}, {blob, "accessKey", ""}, {blob, "secretKey", ""},
	} {
		if got, err := c.c.Field(c.field); err != nil || got != c.want {
			t.Errorf("%s of %s = %q, %v; want %q", c.field, c.c.API, got, err, c.want)
		}
	}
	// A Secret key of the other protocol is written empty; one of the
	// protocol given that is empty is still refused.
	for _, c := range []struct {
		c     Connection
		field string
		ok    bool
	}{
		{blob, "accessKey", true}, {blob, "secretKey", true}, {blob, "endpoint", true},
		{s3, "accountURL", true}, {s3, "container", true},
		{Connection{API: APIAzureBlob}, "container", false}, {Connection{Endpoint: "https://s3.example"}, "accessKey", false},
	} {
		v, err := KeyUse{Key: "K", Need: "files", Field: c.field}.fromNeed(c.c)
		if (err == nil) != c.ok || v != "" && c.ok {
			t.Errorf("Secret key from %s of %q: %q, %v", c.field, c.c.API, v, err)
		}
	}
}
