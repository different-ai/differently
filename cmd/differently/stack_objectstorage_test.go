package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
