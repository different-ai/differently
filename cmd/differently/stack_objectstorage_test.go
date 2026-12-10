package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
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
		c.keys = slices.DeleteFunc(c.keys, func(id string) bool { return has("--access-key-id " + id + " ") })
		return nil, nil, nil
	case has("iam create-access-key"):
		note()
		c.made++
		id := fmt.Sprintf("AKIAMADE%d", c.made)
		c.keys = append(c.keys, id)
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

	// The Secret lost the key the user still has: apply makes the new key
	// before the old one goes, and deletes the old one only once the
	// services run with the new one. A rollout that fails leaves both.
	delete(f.secrets["notes/notes"], "S3_ACCESS_KEY_ID")
	f.helmFail = "pre-upgrade hooks failed"
	if _, _, err := runCLI(t, "", "apply", "-f", file); err == nil {
		t.Fatal("apply passed with Helm failing")
	}
	if cloud.made != 3 || strings.Join(cloud.keys, ",") != "AKIAMADE2,AKIAMADE3" || f.secrets["notes/notes"]["S3_ACCESS_KEY_ID"] != "AKIAMADE3" {
		t.Errorf("after a failed rollout: made %d, keys %v, Secret %q", cloud.made, cloud.keys, f.secrets["notes/notes"]["S3_ACCESS_KEY_ID"])
	}
	f.helmFail = ""
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "needs.files: its user has other active access keys than the one in the Secret; apply deletes them") {
		t.Errorf("diff with an old key left:\n%s", out)
	}
	var said strings.Builder
	stackProgress = &said
	mustCLI(t, "apply", "-f", file)
	if !strings.Contains(said.String(), "Deleted the old access keys of files: AKIAMADE2") {
		t.Errorf("apply with an old key left said:\n%s", said.String())
	}
	if cloud.made != 3 || strings.Join(cloud.keys, ",") != "AKIAMADE3" {
		t.Errorf("after the old key was deleted: made %d, keys %v", cloud.made, cloud.keys)
	}
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Errorf("diff after the old key was deleted:\n%s", out)
	}
	for _, text := range cloud.ran {
		if strings.Contains(text, "wJalrMade") {
			t.Fatalf("the secret key leaked: %s", text)
		}
	}
}

// A description that gives a managed bucket's key nowhere to be kept is
// said plainly before anything is changed.
func TestABucketThatCannotBeProvidedIsSaidPlainly(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod", "differently")
	newFakeCloud(t, f)
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	needsDB := "    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n"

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
	out := mustCLI(t, "diff", "-f", setup(t, managedFile(dir, needsDB)))
	if !strings.Contains(out, "needs.files: a managed bucket's access key is kept in the stack's Secret, and the chart's description gives no Secret key its accessKey and its secretKey") {
		t.Errorf("a description with nowhere to keep the key:\n%s", out)
	}
}

// editChart replaces the first old in one of a chart's files with new.
func editChart(t *testing.T, dir, name, old, new string) {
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

// notesSpeakingAzureBlob is the notes chart with a bucket it reads over
// Azure Blob as well as over S3, every pod of it running as the service
// account the stack names. labeled says every pod also carries the label
// AKS's Microsoft Entra Workload ID webhook reads; otherwise the migration
// Job lacks it.
func notesSpeakingAzureBlob(t *testing.T, labeled bool) string {
	t.Helper()
	dir := notesWithFilesAndServiceAccount(t)
	editChart(t, dir, "stack.yaml", "files: {type: objectStorage}", "files: {type: objectStorage, api: [s3, azure-blob]}")
	editChart(t, dir, "stack.yaml", "  storage.pathStyle: {need: files, field: pathStyle}\n",
		"  storage.pathStyle: {need: files, field: pathStyle}\n  storage.api: {need: files, field: api}\n  storage.accountUrl: {need: files, field: accountURL}\n  storage.container: {need: files, field: container}\n")
	editChart(t, dir, "values.yaml", "storage:\n", "storage:\n  api: \"\"\n  accountUrl: \"\"\n  container: \"\"\n")
	editChart(t, dir, "templates/web.yaml", "            - name: S3_ENDPOINT\n",
		"            - name: STORAGE_API\n              value: {{ .Values.storage.api | quote }}\n"+
			"            - name: AZURE_STORAGE_ACCOUNT_URL\n              value: {{ .Values.storage.accountUrl | quote }}\n"+
			"            - name: AZURE_STORAGE_CONTAINER\n              value: {{ .Values.storage.container | quote }}\n"+
			"            - name: S3_ENDPOINT\n")
	account := "{{ .Values.serviceAccount.name | default \"default\" }}"
	editChart(t, dir, "templates/migrate.yaml", "      restartPolicy: Never\n", "      restartPolicy: Never\n      serviceAccountName: "+account+"\n")
	editChart(t, dir, "templates/runner.yaml", "    spec:\n      {{- with .Values.imagePullSecrets }}", "    spec:\n      serviceAccountName: "+account+"\n      {{- with .Values.imagePullSecrets }}")
	label := "        azure.workload.identity/use: \"true\"\n"
	editChart(t, dir, "templates/web.yaml", "        {{- include \"notes.labels\" . | nindent 8 }}\n", "        {{- include \"notes.labels\" . | nindent 8 }}\n"+label)
	editChart(t, dir, "templates/runner.yaml", "        {{- include \"notes.labels\" . | nindent 8 }}\n", "        {{- include \"notes.labels\" . | nindent 8 }}\n"+label)
	if labeled {
		editChart(t, dir, "templates/migrate.yaml", "        app.kubernetes.io/component: migrate\n", "        app.kubernetes.io/component: migrate\n"+label)
	}
	return dir
}

// On an AKS cluster a bucket whose chart speaks Azure Blob is the
// application's own when every pod of the chart runs as the stack's service
// account with Entra Workload ID's label: the stack identity is federated
// to that account, which names the identity's client ID once apply made it,
// and the application is given the account's address with no gateway and
// no key. One pod without the label keeps the bucket behind the gateway,
// and diff names the pod.
func TestABucketOnAKSIsNativeWhenEveryPodTakesTheIdentity(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod", "differently")
	cloud := &azureBucketCloud{fakeCloud: newFakeCloud(t, f)}
	toolRunner = cloud
	cloud.cloud, cloud.bucket, cloud.cluster = "azure", true, azureBucketCluster
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	file := setup(t, azureBucketFile(notesSpeakingAzureBlob(t, true)))

	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"native Azure Blob, signed in as the stack identity with no key",
		"service account notes: made for the application, taking the stack identity",
		"through Microsoft Entra Workload ID",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Versity Gateway") {
		t.Errorf("diff runs a gateway for a bucket the application reaches itself:\n%s", out)
	}
	planned := strings.Join(strings.Fields(cloud.planned), " ")
	if !strings.Contains(planned, `subject = "system:serviceaccount:notes:notes"`) || !strings.Contains(planned, `role_definition_name = "Storage Blob Data Contributor"`) ||
		strings.Contains(planned, "gateway_files") || strings.Contains(planned, "notes-files\"") {
		t.Errorf("the identity is not federated to the application alone:\n%s", cloud.planned)
	}

	var said strings.Builder
	stackProgress = &said
	applied, errOut, err := runCLI(t, "", "apply", "-f", file)
	if err != nil {
		t.Fatalf("apply: %v\n%s%s", err, applied, errOut)
	}
	var account struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(f.objects["ServiceAccount notes/notes"]), &account); err != nil {
		t.Fatal(err)
	}
	if account.Metadata.Annotations["azure.workload.identity/client-id"] != azureBucketClientID {
		t.Errorf("the application's service account carries %v", account.Metadata.Annotations)
	}
	for _, object := range []string{"Deployment notes/notes-files", "ServiceAccount notes/notes-files", "Secret notes/notes-files"} {
		if slices.Contains(f.applied, object) {
			t.Errorf("%s was applied for a bucket the application reaches itself", object)
		}
	}
	storage, _ := f.release["storage"].(map[string]any)
	if storage["api"] != "azure-blob" || storage["accountUrl"] != "https://"+azureBucketAccount+".blob.core.windows.net/" || storage["container"] != "files" {
		t.Errorf("values.storage = %v", storage)
	}
	if !strings.Contains(said.String(), "Service account notes takes the stack identity") {
		t.Errorf("apply said:\n%s", said.String())
	}
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Errorf("diff after apply:\n%s", out)
	}

	// The migration Job without the label: the gateway, and why.
	g := newFakeCluster(t, "differently-prod", "differently")
	other := &azureBucketCloud{fakeCloud: newFakeCloud(t, g)}
	toolRunner = other
	other.cloud, other.bucket, other.cluster = "azure", true, azureBucketCluster
	file = setup(t, azureBucketFile(notesSpeakingAzureBlob(t, false)))
	out = mustCLI(t, "diff", "-f", file)
	why := `Job check-migrate does not carry the label azure.workload.identity/use: "true", so AKS gives it no token for the stack identity`
	for _, want := range []string{
		"gateway: " + why + ", so Versity Gateway notes-files serves it over S3",
		"service account notes: made for the application, not taking the stack identity: " + why,
	} {
		if !strings.Contains(strings.Join(strings.Fields(out), " "), want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	planned = strings.Join(strings.Fields(other.planned), " ")
	if !strings.Contains(planned, "gateway_files") || strings.Contains(planned, `subject = "system:serviceaccount:notes:notes"`) {
		t.Errorf("the identity is federated to the application whose pods do not take it:\n%s", other.planned)
	}
}

// When a bucket's pods come to take the stack identity on an installed
// stack, the gateway it used stays until Helm's rollout of the native
// values succeeds. diff names each object apply deletes, a rollout that
// fails deletes none, and only the objects Differently labelled as that
// gateway's go.
func TestAGatewayABucketNoLongerUsesGoesAfterTheRollout(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod", "differently")
	cloud := &azureBucketCloud{fakeCloud: newFakeCloud(t, f)}
	toolRunner = cloud
	cloud.cloud, cloud.bucket, cloud.cluster = "azure", true, azureBucketCluster
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	chartDir := notesSpeakingAzureBlob(t, false)
	file := setup(t, azureBucketFile(chartDir))

	// The migration Job lacks the label: the bucket is behind its gateway.
	if out, errOut, err := runCLI(t, "", "apply", "-f", file); err != nil {
		t.Fatalf("apply: %v\n%s%s", err, out, errOut)
	}
	gateway := []string{"Deployment notes/notes-files", "Service notes/notes-files", "NetworkPolicy notes/notes-files", "ServiceAccount notes/notes-files", "Secret notes/notes-files"}
	for _, object := range gateway {
		if f.labels[object]["app.kubernetes.io/instance"] != "notes-files" {
			t.Fatalf("%s was not applied as the gateway's: %v", object, f.labels[object])
		}
	}
	if storage, _ := f.release["storage"].(map[string]any); storage["api"] != "s3" {
		t.Fatalf("values.storage = %v", storage)
	}
	// A Service of the gateway's name that is no longer Differently's: a
	// person took it over.
	delete(f.labels["Service notes/notes-files"], "app.kubernetes.io/managed-by")

	// Every pod comes to carry the label.
	editChart(t, chartDir, "templates/migrate.yaml", "        app.kubernetes.io/component: migrate\n",
		"        app.kubernetes.io/component: migrate\n        azure.workload.identity/use: \"true\"\n")
	out := strings.Join(strings.Fields(mustCLI(t, "diff", "-f", file)), " ")
	for _, want := range []string{
		"service account notes: comes to take the stack identity",
		"gateway notes-files: no longer used, files is native Azure Blob; apply deletes deployment.apps/notes-files, networkpolicy.networking.k8s.io/notes-files, serviceaccount/notes-files and secret/notes-files once Helm's rollout succeeds",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "service/notes-files") {
		t.Errorf("diff deletes a Service Differently no longer labels as the gateway's:\n%s", out)
	}
	if slices.ContainsFunc(f.ran, func(c string) bool { return strings.Contains(c, " delete ") }) {
		t.Fatalf("diff deleted something: %v", f.ran)
	}

	// A rollout that fails leaves the gateway the running services use.
	f.helmFail = "Error: UPGRADE FAILED: context deadline exceeded"
	if out, errOut, err := runCLI(t, "", "apply", "-f", file); err == nil {
		t.Fatalf("apply did not stop at the failed rollout:\n%s%s", out, errOut)
	}
	for _, object := range gateway {
		if f.labels[object] == nil {
			t.Errorf("%s was deleted though the rollout failed", object)
		}
	}

	f.helmFail = ""
	var said strings.Builder
	stackProgress = &said
	if out, errOut, err := runCLI(t, "", "apply", "-f", file); err != nil {
		t.Fatalf("apply: %v\n%s%s", err, out, errOut)
	}
	upgraded, deleted := -1, -1
	for i, c := range f.ran {
		if strings.HasPrefix(c, "helm upgrade") {
			upgraded = i
		}
		if strings.Contains(c, " delete ") && strings.Contains(c, "notes-files") {
			deleted = i
		}
	}
	if upgraded < 0 || deleted < upgraded {
		t.Errorf("the gateway was not deleted after the rollout: %v", f.ran)
	}
	for _, object := range gateway {
		if object == "Service notes/notes-files" {
			if f.labels[object] == nil {
				t.Errorf("the Service a person took over was deleted")
			}
			continue
		}
		if f.labels[object] != nil {
			t.Errorf("%s stays", object)
		}
	}
	if _, kept := f.secrets["notes/notes-files"]; kept {
		t.Error("the gateway's Secret stays")
	}
	if storage, _ := f.release["storage"].(map[string]any); storage["api"] != "azure-blob" || storage["container"] != "files" {
		t.Errorf("values.storage = %v", storage)
	}
	if !strings.Contains(said.String(), "Deleting the S3 gateway notes-files, which files no longer uses: deployment.apps/notes-files,") {
		t.Errorf("apply said:\n%s", said.String())
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "gateway notes-files") || !strings.Contains(out, "matches") {
		t.Errorf("diff after apply:\n%s", out)
	}
}

// notesWithFilesAndServiceAccount is notesWithFiles whose description also
// names the chart value of the pods' service account, which Differently
// makes and the stack identity is federated to.
func notesWithFilesAndServiceAccount(t *testing.T) string {
	t.Helper()
	dir := notesWithFiles(t)
	editChart(t, dir, "stack.yaml", "needs:\n", "serviceAccount:\n  value: serviceAccount.name\n\nneeds:\n")
	editChart(t, dir, "templates/web.yaml", "    spec:\n      {{- with .Values.imagePullSecrets }}",
		"    spec:\n      serviceAccountName: {{ .Values.serviceAccount.name | default \"default\" }}\n      {{- with .Values.imagePullSecrets }}")
	editChart(t, dir, "values.yaml", "secret:\n", "serviceAccount:\n  name: \"\"\n\nsecret:\n")
	return dir
}

// gcsAccount is the stack identity's email the fake tool outputs.
const gcsAccount = "dfy-app-0a1b2c3d4e5f@acme-prod-1234.iam.gserviceaccount.com"

// gcsBucketCloud is the fake cloud on Google Cloud with a bucket: what the
// tool plans and outputs, and the gcloud calls that make the stack
// identity's HMAC key.
type gcsBucketCloud struct {
	*fakeCloud
	keys []string // the stack identity's active HMAC access IDs
	made int
}

func (c *gcsBucketCloud) Run(ctx context.Context, cmd needs.Command) ([]byte, []byte, error) {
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
	inUpdater := strings.Contains(cmd.Dir, string(filepath.Separator)+"updaters"+string(filepath.Separator))
	switch {
	case inUpdater:
	case has("tofu show -json") && !applied:
		note()
		return []byte(`{"resource_changes":[
			{"address":"google_storage_bucket.files","mode":"managed","type":"google_storage_bucket","name":"files","change":{"actions":["create"],"after":{"name":"acme-prod-notes-files-acme-prod-1234"}}},
			{"address":"google_service_account.differently_application","mode":"managed","type":"google_service_account","name":"differently_application","change":{"actions":["create"],"after":{"account_id":"dfy-app-0a1b2c3d4e5f"}}}]}`), nil, nil
	case has("tofu output -json") && applied && !strings.Contains(cmd.Dir, "differently-target-outputs-"):
		note()
		return []byte(`{"differently_tool":{"value":"tofu"},"files":{"value":{"bucket":"acme-prod-notes-files-acme-prod-1234","region":"europe-west1","endpoint":"https://storage.googleapis.com","user":"` + gcsAccount + `"}}}`), nil, nil
	case has("storage hmac list"):
		note()
		var listed []string
		for _, id := range c.keys {
			listed = append(listed, `{"accessId":"`+id+`","state":"ACTIVE"}`)
		}
		return []byte("[" + strings.Join(listed, ",") + "]"), nil, nil
	case has("storage hmac update"):
		note()
		return nil, nil, nil
	case has("storage hmac delete"):
		note()
		c.keys = slices.DeleteFunc(c.keys, func(id string) bool { return has("hmac delete " + id + " ") })
		return nil, nil, nil
	case has("storage hmac create"):
		note()
		c.made++
		id := fmt.Sprintf("GOOG1EMADE%08d", c.made)
		c.keys = append(c.keys, id)
		return []byte(`{"metadata":{"accessId":"` + id + `","state":"ACTIVE"},"secret":"bGoaMade` + fmt.Sprint(c.made) + `"}`), nil, nil
	}
	return c.fakeCloud.Run(ctx, cmd)
}

// A bucket on Google Cloud is granted to the stack identity, whose one HMAC
// key apply makes and keeps in the Secret only: the application is handed
// S3 credentials as on AWS. With a service account named in the
// description, that account takes the stack identity too, through Workload
// Identity Federation for GKE.
func TestABucketOnGoogleCloudIsTheStackIdentitysOverS3(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod", "gke_acme-prod-1234_europe-west1_differently")
	cloud := &gcsBucketCloud{fakeCloud: newFakeCloud(t, f)}
	cloud.cloud, cloud.bucket = "gcp", true
	cloud.cluster = identityCases()[1].cluster
	toolRunner = cloud
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	gcp := `prod: {cloud: gcp, account: acme-prod-1234, location: europe-west1}`
	file := setup(t, strings.Replace(managedFile(notesWithFilesAndServiceAccount(t), "    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n"),
		`prod: {cloud: aws, account: "123456789012", location: eu-west-1}`, gcp, 1))

	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"files: Cloud Storage bucket, private, encrypted, deleted objects kept 7 days, reached over S3 with the stack identity's HMAC key",
		"needs.files: + google_storage_bucket acme-prod-notes-files-acme-prod-1234",
		"needs.shared: + google_service_account dfy-app-0a1b2c3d4e5f",
		"service account notes: made for the application, taking the stack identity dfy-app-",
		"@acme-prod-1234.iam.gserviceaccount.com through Workload Identity Federation for GKE",
		"values.serviceAccount.name = notes",
		"values.storage.bucket = (from the need, read at apply)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if cloud.applied || len(f.applied) != 0 || cloud.did("hmac") != 0 {
		t.Fatalf("diff changed something: %v", cloud.ran)
	}
	planned := strings.Join(strings.Fields(cloud.planned), " ")
	for _, want := range []string{
		`member = "serviceAccount:acme-prod-1234.svc.id.goog[notes/notes]"`,
		`role = "roles/iam.workloadIdentityUser"`,
		`member = google_service_account.differently_application.member`,
		`user = google_service_account.differently_application.email`,
	} {
		if !strings.Contains(planned, want) {
			t.Errorf("the rendered files lack %s:\n%s", want, cloud.planned)
		}
	}
	if strings.Contains(cloud.planned, "google_storage_hmac_key") {
		t.Error("the HMAC key is a Terraform resource: its secret would be in state")
	}

	out, errOut, err := runCLI(t, "", "apply", "-f", file)
	if err != nil {
		t.Fatalf("apply: %v\n%s%s", err, out, errOut)
	}
	secret := f.secrets["notes/notes"]
	if secret["S3_ACCESS_KEY_ID"] != "GOOG1EMADE00000001" || secret["S3_SECRET_ACCESS_KEY"] != "bGoaMade1" || cloud.made != 1 {
		t.Errorf("the Secret's key = %q, made %d", secret["S3_ACCESS_KEY_ID"], cloud.made)
	}
	if !slices.Contains(cloud.ran, "gcloud storage hmac create "+gcsAccount+" --format json --project acme-prod-1234") {
		t.Errorf("the key was not made on the stack identity: %v", cloud.ran)
	}
	for _, line := range cloud.ran {
		if strings.Contains(line, "bGoaMade") {
			t.Errorf("the secret is in a command line: %s", line)
		}
	}
	storage, _ := f.release["storage"].(map[string]any)
	if storage["endpoint"] != "https://storage.googleapis.com" || storage["bucket"] != "acme-prod-notes-files-acme-prod-1234" || storage["region"] != "europe-west1" || storage["pathStyle"] != false {
		t.Errorf("values.storage = %v", storage)
	}
	sa := f.objects["ServiceAccount notes/notes"]
	if !strings.Contains(sa, `"iam.gke.io/gcp-service-account":"dfy-app-`) || !strings.Contains(sa, `@acme-prod-1234.iam.gserviceaccount.com"`) {
		t.Errorf("the service account does not take the stack identity: %s", sa)
	}
	if sa := f.release["serviceAccount"]; fmt.Sprint(sa) != "map[name:notes]" {
		t.Errorf("values.serviceAccount = %v", sa)
	}
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Errorf("diff after apply:\n%s", out)
	}

	// The annotation was removed by hand: diff says so, and apply puts it
	// back, with the same key.
	f.objects["ServiceAccount notes/notes"] = `{"kind":"ServiceAccount","metadata":{"name":"notes","namespace":"notes"}}`
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "service account notes: comes to take the stack identity, taking the stack identity dfy-app-") {
		t.Errorf("diff after the annotation was removed:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if !strings.Contains(f.objects["ServiceAccount notes/notes"], "iam.gke.io/gcp-service-account") || cloud.made != 1 {
		t.Errorf("apply did not put the annotation back, or made a key (%d)", cloud.made)
	}

	// The key was deleted in the cloud: diff says so, and apply makes a new
	// one into the Secret.
	cloud.keys = nil
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "needs.files: the access key in the Secret is no longer one its user has") {
		t.Errorf("diff after the key was deleted:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if secret := f.secrets["notes/notes"]; secret["S3_ACCESS_KEY_ID"] != "GOOG1EMADE00000002" || cloud.made != 2 {
		t.Errorf("after the key was deleted: %q, made %d", secret["S3_ACCESS_KEY_ID"], cloud.made)
	}

	// The Secret lost the key the stack identity still has: the new key is
	// made first, and the old one deactivated and deleted once the services
	// run with the new one.
	delete(f.secrets["notes/notes"], "S3_SECRET_ACCESS_KEY")
	var said strings.Builder
	stackProgress = &said
	mustCLI(t, "apply", "-f", file)
	if !strings.Contains(said.String(), "Deleted the old access keys of files: GOOG1EMADE00000002") || strings.Contains(said.String(), "bGoaMade") {
		t.Errorf("apply after the Secret lost its key said:\n%s", said.String())
	}
	if secret := f.secrets["notes/notes"]; secret["S3_ACCESS_KEY_ID"] != "GOOG1EMADE00000003" || secret["S3_SECRET_ACCESS_KEY"] != "bGoaMade3" || strings.Join(cloud.keys, ",") != "GOOG1EMADE00000003" {
		t.Errorf("after the Secret lost its key: %q, keys %v", secret["S3_ACCESS_KEY_ID"], cloud.keys)
	}
	created := slices.Index(cloud.ran, "gcloud storage hmac create "+gcsAccount+" --format json --project acme-prod-1234")
	deactivated := slices.Index(cloud.ran, "gcloud storage hmac update GOOG1EMADE00000002 --deactivate --project acme-prod-1234")
	if created < 0 || deactivated < created || slices.Index(cloud.ran, "gcloud storage hmac delete GOOG1EMADE00000002 --project acme-prod-1234") < deactivated {
		t.Errorf("the old key went before the new one was made, or undeactivated: %v", cloud.ran)
	}
}

// noTools is a runner for a test in which no program may run.
type noTools struct{ ran []string }

func (r *noTools) Run(_ context.Context, cmd needs.Command) ([]byte, []byte, error) {
	r.ran = append(r.ran, cmd.Name+" "+strings.Join(cmd.Args, " "))
	return nil, nil, errors.New("no program runs in this test")
}

func (r *noTools) LookPath(name string) (string, error) {
	return "", errors.New("no program runs in this test")
}

// The updater in the cluster on Google Cloud lists, makes and deletes no
// HMAC key: it signs a request to the bucket with the key in the Secret,
// shares it between the stack's buckets, and stops, for a person to run
// `differently apply`, when the key is missing or Cloud Storage refuses it.
// No program runs and nothing is widened.
func TestTheUpdaterUsesTheHMACKeyInTheSecretAndStopsWithoutIt(t *testing.T) {
	status := http.StatusOK
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		w.WriteHeader(status)
	}))
	defer srv.Close()
	tools := &noTools{}
	n := &stackNeeds{
		engine:   &needs.Engine{CacheDir: t.TempDir(), Run: tools, InCluster: true, HTTP: srv.Client()},
		req:      needs.Request{Installation: "acme", Stack: "notes", Target: needs.Target{Name: "prod", Cloud: "gcp", Account: "acme-prod-1234", Location: "europe-west1"}},
		keyUsers: map[string]string{"files": gcsAccount, "media": gcsAccount},
	}
	dep := &chart.Deployment{Secret: "notes", Keys: []chart.KeyUse{
		{Key: "FILES_KEY_ID", From: chart.FromNeed, Need: "files", Field: "accessKey"},
		{Key: "FILES_SECRET", From: chart.FromNeed, Need: "files", Field: "secretKey"},
		{Key: "MEDIA_KEY_ID", From: chart.FromNeed, Need: "media", Field: "accessKey"},
		{Key: "MEDIA_SECRET", From: chart.FromNeed, Need: "media", Field: "secretKey"},
	}}
	held := map[string]string{"FILES_KEY_ID": "GOOG1EHELD000000", "FILES_SECRET": "bGoaHeld"}
	read := func(s bucketKeySlot) []byte { return []byte(held[s.key]) }
	connections := func() map[string]chart.Connection {
		return map[string]chart.Connection{
			"files": {Endpoint: srv.URL, Bucket: "acme-prod-notes-files-acme-prod-1234", Region: "europe-west1"},
			"media": {Endpoint: srv.URL, Bucket: "acme-prod-notes-media-acme-prod-1234", Region: "europe-west1"},
		}
	}
	say := func(string, ...any) { t.Error("the updater said it makes a key") }

	// Accepted: both buckets get the one key, checked once.
	c := connections()
	if err := n.bucketKeys(t.Context(), dep, read, c, true, say); err != nil {
		t.Fatal(err)
	}
	if c["files"].AccessKey != "GOOG1EHELD000000" || c["media"].AccessKey != "GOOG1EHELD000000" || c["media"].SecretKey != "bGoaHeld" || asked != 1 {
		t.Errorf("connections %+v, asked %d", c, asked)
	}

	// Refused: the updater stops.
	status = http.StatusForbidden
	err := n.bucketKeys(t.Context(), dep, read, connections(), true, say)
	if err == nil || !strings.Contains(err.Error(), "Cloud Storage refuses the HMAC key in Secret notes") || !strings.Contains(err.Error(), "Run `differently apply`") || strings.Contains(err.Error(), "bGoaHeld") {
		t.Errorf("a refused key: %v", err)
	}
	// An answer that is neither yes nor no stops it too.
	status = http.StatusInternalServerError
	if err := n.bucketKeys(t.Context(), dep, read, connections(), true, say); err == nil || !strings.Contains(err.Error(), "checking the HMAC key in Secret notes") {
		t.Errorf("an endpoint that cannot tell: %v", err)
	}
	// Missing: the updater stops.
	held = map[string]string{}
	if err := n.bucketKeys(t.Context(), dep, read, connections(), true, say); err == nil || !strings.Contains(err.Error(), "the HMAC key of the stack identity is not in Secret notes") || !strings.Contains(err.Error(), "Run `differently apply`") {
		t.Errorf("a missing key: %v", err)
	}
	// It deletes no key either.
	if err := n.retireKeys(t.Context(), say); err != nil || n.retire != nil {
		t.Errorf("the updater would delete keys: %v, %v", n.retire, err)
	}
	if len(tools.ran) != 0 {
		t.Errorf("the updater ran %v", tools.ran)
	}
}

// azureBucketCloud is the fake cloud with a storage account in it: what the
// tool plans and outputs for the Azure recipe, with the stack identity its
// gateway signs in as.
type azureBucketCloud struct{ *fakeCloud }

const (
	azureBucketAccount  = "notesfiles9f86d081884c7d659a"
	azureBucketClientID = "0c1d2e3f-0000-4000-8000-00000000c11e"
)

func (c *azureBucketCloud) Run(ctx context.Context, cmd needs.Command) ([]byte, []byte, error) {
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
	target := strings.Contains(cmd.Dir, "differently-target-outputs-")
	switch {
	case has("tofu show -json") && !applied && !strings.Contains(cmd.Dir, string(filepath.Separator)+"updaters"+string(filepath.Separator)):
		note()
		return []byte(`{"resource_changes":[
			{"address":"azurerm_storage_account.files","mode":"managed","type":"azurerm_storage_account","name":"files","change":{"actions":["create"],"after":{"name":"` + azureBucketAccount + `"}}},
			{"address":"azurerm_user_assigned_identity.stack","mode":"managed","type":"azurerm_user_assigned_identity","name":"stack","change":{"actions":["create"],"after":{"name":"acme-prod-notes-app"}}}]}`), nil, nil
	case has("tofu output -json") && applied && !target:
		note()
		return []byte(`{"differently_tool":{"value":"tofu"},"files":{"value":{"account":"` + azureBucketAccount + `","container":"files","account_url":"https://` + azureBucketAccount + `.blob.core.windows.net/"}},` +
			`"stack_identity":{"value":{"id":"/subscriptions/3f2a0000-0000-4000-8000-000000000001/resourceGroups/acme-prod/providers/Microsoft.ManagedIdentity/userAssignedIdentities/acme-prod-notes-app","client_id":"` + azureBucketClientID + `","principal_id":"9a8b0000-0000-4000-8000-0000000000bb"}}}`), nil, nil
	}
	return c.fakeCloud.Run(ctx, cmd)
}

// azureBucketCluster is the recorded outputs of an AKS target with its OIDC
// issuer on and the blob zone in its network.
const azureBucketCluster = `{"cluster":{"value":{"name":"differently","resource_group":"acme-prod","oidc_issuer_url":"https://westeurope.oic.prod-aks.azure.com/7e2a/1b2c/"}},"network":{"value":{` +
	`"network_id":"/subscriptions/3f2a0000-0000-4000-8000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently",` +
	`"nodes_subnet_id":"/subscriptions/3f2a0000-0000-4000-8000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/nodes",` +
	`"private_endpoint_subnet_id":"/subscriptions/3f2a0000-0000-4000-8000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Network/virtualNetworks/differently/subnets/endpoints",` +
	`"private_dns_zones":{"privatelink.blob.core.windows.net":"/subscriptions/3f2a0000-0000-4000-8000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Network/privateDnsZones/privatelink.blob.core.windows.net"}}}}`

// azureBucketFile is the setup file of the notes stack from chartDir on
// that AKS target, with a database you have.
func azureBucketFile(chartDir string) string {
	azure := `prod: {cloud: azure, account: 3f2a0000-0000-4000-8000-000000000001, location: westeurope, resourceGroup: acme-prod, tenant: 7e2a0000-0000-4000-8000-0000000000aa}`
	return strings.Replace(managedFile(chartDir, "    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n"),
		`prod: {cloud: aws, account: "123456789012", location: eu-west-1}`, azure, 1)
}

// A managed bucket on Azure is a storage account that takes no key. The
// application, which speaks S3, is given Versity Gateway in front of it:
// diff says which path and why, apply runs the gateway as its own service
// account, federated to the stack identity, and gives the application the
// gateway's one access key, kept in a Secret and nowhere else.
func TestABucketOnAzureIsServedOverS3ByAGateway(t *testing.T) {
	needHelm(t)
	realServer(t)
	f := newFakeCluster(t, "differently-prod", "differently")
	cloud := &azureBucketCloud{fakeCloud: newFakeCloud(t, f)}
	toolRunner = cloud
	cloud.cloud, cloud.bucket = "azure", true
	cloud.cluster = azureBucketCluster
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	file := setup(t, azureBucketFile(notesWithFiles(t)))

	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"files: Azure Blob Storage",
		"gateway: the chart speaks S3 only, so Versity Gateway notes-files serves it over S3 to one access key, signed in to the account as the stack identity",
		"needs.files: + azurerm_storage_account " + azureBucketAccount,
		"values.storage.endpoint = (from the need, read at apply)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	planned := strings.Join(strings.Fields(cloud.planned), " ")
	for _, want := range []string{
		`subject = "system:serviceaccount:notes:notes-files"`,
		`issuer = "https://westeurope.oic.prod-aks.azure.com/7e2a/1b2c/"`,
		`role_definition_name = "Storage Blob Data Contributor"`,
		`shared_access_key_enabled = false`,
		`private_dns_zone_ids = ["/subscriptions/3f2a0000-0000-4000-8000-000000000001/resourceGroups/acme-prod/providers/Microsoft.Network/privateDnsZones/privatelink.blob.core.windows.net"]`,
	} {
		if !strings.Contains(planned, want) {
			t.Errorf("the rendered files lack %s:\n%s", want, cloud.planned)
		}
	}
	if strings.Contains(cloud.planned, `resource "azurerm_private_dns_zone"`) {
		t.Error("the stack makes the blob zone the target already has")
	}
	if cloud.did("tofu apply") != 0 || len(f.applied) != 0 {
		t.Fatalf("diff changed something: %v %v", cloud.ran, f.applied)
	}

	var said strings.Builder
	stackProgress = &said
	applied, errOut, err := runCLI(t, "", "apply", "-f", file)
	if err != nil {
		t.Fatalf("apply: %v\n%s%s", err, applied, errOut)
	}
	for _, object := range []string{"Secret notes/notes-files", "ServiceAccount notes/notes-files", "NetworkPolicy notes/notes-files", "Service notes/notes-files", "Deployment notes/notes-files"} {
		if !slices.Contains(f.applied, object) {
			t.Errorf("%s was not applied: %v", object, f.applied)
		}
	}
	var account, deployment struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			Template struct {
				Metadata struct {
					Labels map[string]string `json:"labels"`
				} `json:"metadata"`
				Spec struct {
					ServiceAccountName string `json:"serviceAccountName"`
					Containers         []struct {
						Image           string   `json:"image"`
						Args            []string `json:"args"`
						SecurityContext struct {
							RunAsNonRoot           bool `json:"runAsNonRoot"`
							ReadOnlyRootFilesystem bool `json:"readOnlyRootFilesystem"`
						} `json:"securityContext"`
						Env []struct {
							Name  string `json:"name"`
							Value string `json:"value"`
						} `json:"env"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal([]byte(f.objects["ServiceAccount notes/notes-files"]), &account); err != nil {
		t.Fatal(err)
	}
	if account.Metadata.Annotations["azure.workload.identity/client-id"] != azureBucketClientID {
		t.Errorf("the gateway's service account carries %v", account.Metadata.Annotations)
	}
	if err := json.Unmarshal([]byte(f.objects["Deployment notes/notes-files"]), &deployment); err != nil {
		t.Fatal(err)
	}
	pod := deployment.Spec.Template
	if pod.Metadata.Labels["azure.workload.identity/use"] != "true" || pod.Spec.ServiceAccountName != "notes-files" || len(pod.Spec.Containers) != 1 {
		t.Fatalf("the gateway's pod: %+v", pod)
	}
	env := map[string]string{}
	for _, e := range pod.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["AZ_ACCOUNT_NAME"] != azureBucketAccount || env["AZ_ENDPOINT"] != "https://"+azureBucketAccount+".blob.core.windows.net/" || env["ROOT_ACCESS_KEY"] != "notes-files" || env["ROOT_SECRET_KEY"] != "" ||
		strings.Join(pod.Spec.Containers[0].Args, " ") != "--health /health azure" || !strings.HasPrefix(pod.Spec.Containers[0].Image, "versity/versitygw:") ||
		!pod.Spec.Containers[0].SecurityContext.RunAsNonRoot || !pod.Spec.Containers[0].SecurityContext.ReadOnlyRootFilesystem {
		t.Errorf("the gateway's container: %+v", pod.Spec.Containers[0])
	}
	made := f.secrets["notes/notes-files"]["password"]
	secret := f.secrets["notes/notes"]
	if made == "" || secret["S3_ACCESS_KEY_ID"] != "notes-files" || secret["S3_SECRET_ACCESS_KEY"] != made {
		t.Errorf("the application's keys are not the gateway's: %q", secret["S3_ACCESS_KEY_ID"])
	}
	storage, _ := f.release["storage"].(map[string]any)
	if storage["endpoint"] != "http://notes-files.notes.svc.cluster.local:7070" || storage["bucket"] != "files" || storage["region"] != "us-east-1" || storage["pathStyle"] != true {
		t.Errorf("values.storage = %v", storage)
	}
	if !strings.Contains(said.String(), "Running the S3 gateway of files (deployment/notes-files), signed in as the stack identity") {
		t.Errorf("apply said:\n%s", said.String())
	}
	for _, text := range append([]string{out, applied, errOut, said.String(), fmt.Sprint(f.release), cloud.planned}, append(f.ran, cloud.ran...)...) {
		if strings.Contains(text, made) {
			t.Fatalf("the gateway's secret key leaked: %s", text)
		}
	}

	// Applying again keeps the key and restarts nothing.
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "matches") {
		t.Errorf("diff after apply:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	if f.secrets["notes/notes-files"]["password"] != made || f.restarts != 0 {
		t.Errorf("the key was made again, or the services restarted (%d)", f.restarts)
	}
}
