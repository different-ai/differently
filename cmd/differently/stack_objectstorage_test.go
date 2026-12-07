package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/needs"
)

// notesWithFiles is the example chart with attachments kept in a bucket:
// the description declares the need, the chart reads the two keys from its
// Secret and the rest from its values.
func notesWithFiles(t *testing.T) string {
	t.Helper()
	dir := notesChart(t)
	edit := func(name, old, new string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), old) {
			t.Fatalf("%s has no %q", name, old)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Replace(string(b), old, new, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	edit("stack.yaml", "    DATABASE_URL: {need: database}\n",
		"    DATABASE_URL: {need: database}\n    S3_ACCESS_KEY_ID: {need: files, field: accessKey}\n    S3_SECRET_ACCESS_KEY: {need: files, field: secretKey}\n")
	edit("stack.yaml", "needs:\n", "needs:\n  files: {type: objectStorage}\n")
	edit("stack.yaml", "  publicUrl: {address: web}\n",
		"  publicUrl: {address: web}\n  storage.endpoint: {need: files, field: endpoint}\n  storage.bucket: {need: files, field: bucket}\n  storage.region: {need: files, field: region}\n  storage.pathStyle: {need: files, field: pathStyle}\n")
	edit("templates/_helpers.tpl", `"DATABASE_URL" "SESSION_SECRET" "ENCRYPTION_KEY"`, `"DATABASE_URL" "SESSION_SECRET" "ENCRYPTION_KEY" "S3_ACCESS_KEY_ID" "S3_SECRET_ACCESS_KEY"`)
	edit("templates/web.yaml", "              value: {{ .Values.publicUrl | quote }}\n",
		"              value: {{ .Values.publicUrl | quote }}\n"+
			"            - name: S3_ENDPOINT\n              value: {{ .Values.storage.endpoint | quote }}\n"+
			"            - name: S3_BUCKET\n              value: {{ .Values.storage.bucket | quote }}\n"+
			"            - name: S3_REGION\n              value: {{ .Values.storage.region | quote }}\n"+
			"            - name: S3_FORCE_PATH_STYLE\n              value: {{ .Values.storage.pathStyle | quote }}\n")
	edit("values.yaml", "secret:\n", "storage:\n  endpoint: \"\"\n  bucket: \"\"\n  region: \"\"\n  pathStyle: false\n\nsecret:\n")
	return dir
}

func TestABucketYouAlreadyHaveIsReadFromItsReferences(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	t.Setenv("FILES_ACCESS_KEY", "AKIAEXAMPLEKEY")
	t.Setenv("FILES_SECRET_KEY", "wJalrExampleSecret")
	file := setup(t, stackFile(notesWithFiles(t), `    profile: production
    inputs: {address: notes.acme.com}
    needs:
      database: {existing: env:NOTES_DATABASE_URL}
      files:
        existing:
          endpoint: https://s3.eu-west-1.amazonaws.com
          bucket: acme-notes-files
          region: eu-west-1
          accessKey: env:FILES_ACCESS_KEY
          secretKey: env:FILES_SECRET_KEY
`))

	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "files: your own bucket acme-notes-files at https://s3.eu-west-1.amazonaws.com, its keys read from env:FILES_ACCESS_KEY and env:FILES_SECRET_KEY; nothing is created") {
		t.Errorf("diff:\n%s", out)
	}
	applied := mustCLI(t, "apply", "-f", file)
	secret := f.secrets["notes/notes"]
	if secret["S3_ACCESS_KEY_ID"] != "AKIAEXAMPLEKEY" || secret["S3_SECRET_ACCESS_KEY"] != "wJalrExampleSecret" {
		t.Errorf("the Secret's keys = %q, %q", secret["S3_ACCESS_KEY_ID"], secret["S3_SECRET_ACCESS_KEY"])
	}
	storage, _ := f.release["storage"].(map[string]any)
	if storage["endpoint"] != "https://s3.eu-west-1.amazonaws.com" || storage["bucket"] != "acme-notes-files" || storage["region"] != "eu-west-1" || storage["pathStyle"] != false {
		t.Errorf("values.storage = %v", storage)
	}
	if strings.Join(f.applied, "; ") != "Namespace /notes; Secret notes/notes" {
		t.Errorf("applied %v", f.applied)
	}
	everything := out + applied + strings.Join(f.ran, "\n")
	for _, s := range []string{"AKIAEXAMPLEKEY", "wJalrExampleSecret", "hunter2"} {
		if strings.Contains(everything, s) {
			t.Errorf("%s is in the output or a command line", s)
		}
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after apply:\n%s", out)
	}

	// The key was replaced where it is kept: diff names the Secret key,
	// never the value, and apply writes it and restarts the services.
	t.Setenv("FILES_SECRET_KEY", "wJalrRotatedSecret")
	out = mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "secret keys: S3_SECRET_ACCESS_KEY changed where they come from") || strings.Contains(out, "wJalrRotatedSecret") {
		t.Errorf("diff after the key was replaced:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if f.restarts != 1 || f.secrets["notes/notes"]["S3_SECRET_ACCESS_KEY"] != "wJalrRotatedSecret" {
		t.Errorf("restarts %d", f.restarts)
	}

	// A key that is not set stops apply before anything is written.
	os.Unsetenv("FILES_ACCESS_KEY")
	stdout, stderr, err := runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(stdout+stderr+err.Error(), "needs.files.existing.accessKey") {
		t.Errorf("apply with the key unset: %v\n%s%s", err, stdout, stderr)
	}
}

func TestABucketInAContainerForTryingTheApplicationOut(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "lab")
	file := setup(t, stackFile(notesWithFiles(t), evaluation))

	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "files: objectStorage in a container in the cluster, for trying the application out: one pod, no backups") {
		t.Errorf("diff:\n%s", out)
	}
	applied := mustCLI(t, "apply", "-f", file)
	for _, object := range []string{"Secret notes/notes-files", "StatefulSet notes/notes-files", "Service notes/notes-files", "NetworkPolicy notes/notes-files"} {
		if !slices.Contains(f.applied, object) {
			t.Errorf("%s was not applied: %v", object, f.applied)
		}
	}
	secret := f.secrets["notes/notes"]
	made := f.secrets["notes/notes-files"]["password"]
	if made == "" || secret["S3_SECRET_ACCESS_KEY"] != made || secret["S3_ACCESS_KEY_ID"] != "notes-files" {
		t.Errorf("the application's keys are not the container's: %q", secret["S3_ACCESS_KEY_ID"])
	}
	storage, _ := f.release["storage"].(map[string]any)
	if storage["endpoint"] != "http://notes-files.notes.svc.cluster.local:7070" || storage["bucket"] != "notes-files" || storage["pathStyle"] != true {
		t.Errorf("values.storage = %v", storage)
	}
	if strings.Contains(out+applied+strings.Join(f.ran, "\n"), made) {
		t.Error("the secret key is in the output or a command line")
	}
	// Applying again keeps the key and changes nothing.
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("diff after apply:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if f.secrets["notes/notes-files"]["password"] != made || f.restarts != 0 {
		t.Errorf("the key was made again, or the services restarted (%d)", f.restarts)
	}
}

// bucketCloud is the fake cloud with a bucket in it: what the tool plans and
// outputs for the S3 recipe, and the IAM calls that make its access key.
type bucketCloud struct {
	*fakeCloud
	keys []string // the user's access key IDs
	made int
}

func (c *bucketCloud) Run(ctx context.Context, cmd needs.Command) ([]byte, []byte, error) {
	line := cmd.Name + " " + strings.Join(cmd.Args, " ")
	has := func(words string) bool { return strings.Contains(line, words) }
	c.mu.Lock()
	applied := c.applied
	c.mu.Unlock()
	note := func() {
		c.mu.Lock()
		c.ran = append(c.ran, line)
		c.mu.Unlock()
	}
	switch {
	case has("tofu show -json") && !applied:
		note()
		return []byte(`{"resource_changes":[
			{"address":"aws_s3_bucket.files","mode":"managed","type":"aws_s3_bucket","name":"files","change":{"actions":["create"],"after":{"bucket":"acme-prod-notes-files-123456789012"}}},
			{"address":"aws_iam_user.files","mode":"managed","type":"aws_iam_user","name":"files","change":{"actions":["create"],"after":{"name":"acme-prod-notes-files"}}}]}`), nil, nil
	case has("tofu output -json") && applied:
		note()
		return []byte(`{"differently_tool":{"value":"tofu"},"files":{"value":{"bucket":"acme-prod-notes-files-123456789012","region":"eu-west-1",
			"endpoint":"https://s3.eu-west-1.amazonaws.com","user":"acme-prod-notes-files"}}}`), nil, nil
	case has("iam list-access-keys"):
		note()
		var meta []string
		for _, id := range c.keys {
			meta = append(meta, `{"AccessKeyId":"`+id+`","Status":"Active"}`)
		}
		return []byte(`{"AccessKeyMetadata":[` + strings.Join(meta, ",") + `]}`), nil, nil
	case has("iam delete-access-key"):
		note()
		c.keys = nil
		return nil, nil, nil
	case has("iam create-access-key"):
		note()
		c.made++
		id := fmt.Sprintf("AKIAMADE%d", c.made)
		c.keys = []string{id}
		return []byte(`{"AccessKey":{"AccessKeyId":"` + id + `","SecretAccessKey":"wJalrMade` + fmt.Sprint(c.made) + `"}}`), nil, nil
	}
	return c.fakeCloud.Run(ctx, cmd)
}

// A stack outside the evaluation profile gets its bucket from the cloud:
// diff shows what the tool would create, apply creates it and makes the
// access key, which is kept in the stack's Secret and nowhere else.
func TestAManagedBucketIsCreatedAndItsKeyKeptInTheSecret(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod")
	cloud := &bucketCloud{fakeCloud: newFakeCloud(t, f)}
	toolRunner = cloud
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	file := setup(t, managedFile(notesWithFiles(t), "    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n"))

	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"files: Amazon S3 bucket, private, encrypted, old versions kept 7 days, one access key for this bucket only",
		"needs.files: + aws_s3_bucket acme-prod-notes-files-123456789012",
		"needs.files: + aws_iam_user acme-prod-notes-files",
		"values.storage.bucket = (from the need, read at apply)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if cloud.made != 0 || cloud.did("tofu apply") != 0 || len(f.applied) != 0 {
		t.Fatalf("diff changed something: %v", cloud.ran)
	}
	for _, want := range []string{`bucket = "acme-prod-notes-files-123456789012"`, `name = "acme-prod-notes-files"`} {
		if !strings.Contains(strings.Join(strings.Fields(cloud.planned), " "), want) {
			t.Errorf("the rendered files lack %s", want)
		}
	}
	if strings.Contains(cloud.planned, "aws_iam_access_key") {
		t.Error("the access key is a Terraform resource: its secret would be in state")
	}

	out, errOut, err := runCLI(t, "", "apply", "-f", file)
	if err != nil {
		t.Fatalf("apply: %v\n%s%s", err, out, errOut)
	}
	secret := f.secrets["notes/notes"]
	if secret["S3_ACCESS_KEY_ID"] != "AKIAMADE1" || secret["S3_SECRET_ACCESS_KEY"] != "wJalrMade1" {
		t.Errorf("the Secret's keys = %q", secret["S3_ACCESS_KEY_ID"])
	}
	storage, _ := f.release["storage"].(map[string]any)
	if storage["endpoint"] != "https://s3.eu-west-1.amazonaws.com" || storage["bucket"] != "acme-prod-notes-files-123456789012" || storage["region"] != "eu-west-1" || storage["pathStyle"] != false {
		t.Errorf("values.storage = %v", storage)
	}
	for _, text := range append([]string{out, errOut, fmt.Sprint(f.release), cloud.planned}, append(f.ran, cloud.ran...)...) {
		if strings.Contains(text, "wJalrMade") {
			t.Fatalf("the secret key leaked: %s", text)
		}
	}

	// Applying again keeps the key: nothing is made, written or restarted.
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Errorf("diff after apply:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if cloud.made != 1 || f.restarts != 0 {
		t.Errorf("made %d keys, restarted %d times", cloud.made, f.restarts)
	}

	// The key was deleted in the cloud: apply makes a new one, writes it and
	// restarts the services.
	cloud.keys = nil
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "needs.files: the access key in the Secret is no longer one its user has; apply makes a new one") {
		t.Errorf("diff after the key was deleted:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if cloud.made != 2 || f.secrets["notes/notes"]["S3_SECRET_ACCESS_KEY"] != "wJalrMade2" || f.restarts != 1 {
		t.Errorf("after the key was deleted: made %d, restarts %d", cloud.made, f.restarts)
	}
}

// A description that gives a managed bucket's key nowhere to be kept, and a
// cloud whose own storage does not speak S3, are said plainly before
// anything is changed.
func TestABucketThatCannotBeProvidedIsSaidPlainly(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod", "differently")
	newFakeCloud(t, f)
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	needsDB := "    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n"

	azure := `prod: {cloud: azure, account: "00000000-0000-0000-0000-000000000000", location: westeurope}`
	file := setup(t, strings.Replace(managedFile(notesWithFiles(t), needsDB), `prod: {cloud: aws, account: "123456789012", location: eu-west-1}`, azure, 1))
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "! stack/notes") || !strings.Contains(out, "Azure Blob Storage does not speak the S3 protocol") || !strings.Contains(out, "Use `existing:` with an S3-compatible service") {
		t.Errorf("a managed bucket on Azure:\n%s", out)
	}

	dir := notesWithFiles(t)
	b, _ := os.ReadFile(filepath.Join(dir, "stack.yaml"))
	b = []byte(strings.Replace(string(b), "    S3_ACCESS_KEY_ID: {need: files, field: accessKey}\n", "", 1))
	if err := os.WriteFile(filepath.Join(dir, "stack.yaml"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	h, _ := os.ReadFile(filepath.Join(dir, "templates", "_helpers.tpl"))
	if err := os.WriteFile(filepath.Join(dir, "templates", "_helpers.tpl"), []byte(strings.Replace(string(h), ` "S3_ACCESS_KEY_ID"`, "", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	out = mustCLI(t, "diff", "-f", setup(t, managedFile(dir, needsDB)))
	if !strings.Contains(out, "needs.files: a managed bucket's access key is kept in the stack's Secret, and the chart's description gives no Secret key its accessKey and its secretKey") {
		t.Errorf("a description with nowhere to keep the key:\n%s", out)
	}
}
