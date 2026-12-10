package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// cloud destroy shows what it destroys with a review value and changes
// nothing; it refuses while a stack's state still holds resources; with
// the right value it destroys the shared parts, the cluster and network,
// then the state bucket.
func TestCloudDestroyTearsDownATargetInOneReviewedStep(t *testing.T) {
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	path := writeInfra(t, awsClouds)
	if _, stderr, err := runCLI(t, "", "cloud", "apply", "--yes", "-f", path, "--target", "aws"); err != nil {
		t.Fatal(err, stderr)
	}
	const bucket = "differently-sandbox-eu-aws-123456789012-state"
	if !tf.buckets[bucket] || tf.applied() != 1 {
		t.Fatalf("cloud apply made the cluster: %v", tf.ran)
	}
	destroy := func(args ...string) (string, error) {
		out, stderr, err := runCLI(t, "", append([]string{"cloud", "destroy", "aws", "-f", path}, args...)...)
		return out + stderr, err
	}

	// A stack's state that still holds resources refuses the teardown.
	tf.others[bucket+"/stacks/notes/needs.tfstate"] = []string{"aws_db_instance.this"}
	out, err := destroy()
	if err == nil || !strings.Contains(out+err.Error(), "differently remove notes") || strings.Contains(out, "--review") {
		t.Fatalf("a stack still deployed refuses: %v\n%s", err, out)
	}
	if strings.Contains(out, "never-read") {
		t.Fatalf("a state's values are never printed:\n%s", out)
	}
	// So does a stack whose services still run, which the file does not have.
	tf.others[bucket+"/stacks/notes/needs.tfstate"] = nil
	tf.others[bucket+"/stacks/wiki/ecs.tfstate"] = []string{"aws_ecs_service.web", "aws_efs_file_system.data"}
	out, err = destroy()
	if err == nil || !strings.Contains(out, "stack wiki: s3://"+bucket+"/stacks/wiki/ecs.tfstate still runs aws_ecs_service.web; stack wiki is not on this target") {
		t.Fatalf("a stack still running refuses: %v\n%s", err, out)
	}
	// Once removed, its emptied needs state goes with the bucket, and
	// what remove kept of it (its volume, its logs) is destroyed first.
	tf.others[bucket+"/stacks/wiki/ecs.tfstate"] = []string{"aws_efs_file_system.data", "aws_cloudwatch_log_group.wiki", "aws_backup_vault.data"}
	tf.recoveryPoints["acme-data"] = []string{"arn:aws:backup:us-east-1:123456789012:recovery-point:1"}
	tf.others[bucket+"/shared/health-job.tfstate"] = []string{"aws_ecs_task_definition.health"}

	out, err = destroy()
	if err != nil {
		t.Fatal(err, out)
	}
	for _, want := range []string{
		"delete EKS cluster differently",
		"delete node group differently-2026",
		"aws_ecs_task_definition",
		"  - what differently remove kept of stack wiki (stacks/wiki/ecs.tfstate), destroyed with OpenTofu 1.13.11; first every recovery point in backup vault acme-data\n" +
			"      aws backup list-recovery-points-by-backup-vault --backup-vault-name acme-data --query RecoveryPoints[].RecoveryPointArn --output json --region us-east-1\n" +
			"      aws backup delete-recovery-point --backup-vault-name acme-data --recovery-point-arn ARN --region us-east-1\n" +
			"      - module.x.aws_backup_vault.data\n      - module.x.aws_cloudwatch_log_group.wiki\n      - module.x.aws_efs_file_system.data\n  - what the stacks of target aws shared",
		"data lost: stack wiki: what differently remove kept of it in stacks/wiki/ecs.tfstate (aws_backup_vault.data, aws_cloudwatch_log_group.wiki, aws_efs_file_system.data), its volumes, shares and logs among them, with no snapshot",
		"data lost: stack wiki: every recovery point in AWS Backup vault acme-data, the backups of its volume",
		"the state bucket " + bucket + ", with every version of the 4 states in it",
		"differently cloud destroy aws --review ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan lacks %q:\n%s", want, out)
		}
	}
	if !tf.buckets[bucket] || tf.applied() != 1 || len(tf.states) != 1 {
		t.Fatalf("a plan changes nothing: %v", tf.ran)
	}
	value := reviewValue.FindStringSubmatch(out)
	if value == nil {
		t.Fatalf("no review value:\n%s", out)
	}

	js, stderr, err := runCLI(t, "", "cloud", "destroy", "aws", "-f", path, "-o", "json")
	if err != nil {
		t.Fatal(err, stderr)
	}
	var plan struct {
		Target, Cloud, Bucket, Review string
		Deletes                       []removeStep
	}
	if err := json.Unmarshal([]byte(js), &plan); err != nil {
		t.Fatal(err, js)
	}
	if plan.Target != "aws" || plan.Cloud != "aws" || plan.Bucket != bucket || plan.Review != value[1] || len(plan.Deletes) < 3 {
		t.Fatalf("the JSON plan: %+v", plan)
	}

	if out, err = destroy("--review", "0123456789abcdef"); err == nil || tf.applied() != 1 || !tf.buckets[bucket] {
		t.Fatalf("a wrong review destroys nothing: %v\n%s", err, out)
	}
	out, err = destroy("--review", value[1], "--verbose")
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "tofu said: apply") {
		t.Errorf("--verbose shows what the tool says:\n%s", out)
	}
	if tf.buckets[bucket] || len(tf.states) != 0 || len(tf.others[bucket+"/shared/health-job.tfstate"]) != 0 || len(tf.others[bucket+"/stacks/wiki/ecs.tfstate"]) != 0 {
		t.Fatalf("the shared parts, the cluster and the bucket are gone: %v %v %v\n%s", tf.buckets, tf.states, tf.others, out)
	}
	if len(tf.recoveryPoints["acme-data"]) != 0 {
		t.Errorf("the vault's recovery points are left: %v", tf.recoveryPoints)
	}
	for key := range clouds.clusters {
		if strings.HasPrefix(key, "aws/") {
			t.Fatalf("the EKS cluster is left: %v", clouds.clusters)
		}
	}
	if !strings.Contains(out, "is destroyed") {
		t.Errorf("says what it did:\n%s", out)
	}

	// Nothing left: no review, nothing to run.
	if out, err = destroy(); err != nil || strings.Contains(out, "--review") {
		t.Fatalf("a destroyed target: %v\n%s", err, out)
	}
}

// A target of no setup file is refused before anything is read.
func TestCloudDestroyWantsATargetOfTheFile(t *testing.T) {
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	path := writeInfra(t, awsClouds)
	_, _, err := runCLI(t, "", "cloud", "destroy", "nowhere", "-f", path)
	if err == nil || !strings.Contains(err.Error(), "nowhere") || len(tf.ran) != 0 {
		t.Fatalf("an unknown target: %v %v", err, tf.ran)
	}
}

// A GKE cluster is rendered with Terraform's deletion protection, which
// the provider reads from the state before it deletes: destroy turns it
// off there first, then destroys what was reviewed.
func TestCloudDestroyTurnsOffGKEDeletionProtectionFirst(t *testing.T) {
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	path := writeInfra(t, twoClouds)
	if _, stderr, err := runCLI(t, "", "cloud", "apply", "--yes", "-f", path, "--target", "gcp"); err != nil {
		t.Fatal(err, stderr)
	}
	const bucket = "differently-sandbox-eu-gcp-demo-project-state"
	if !tf.buckets[bucket] || tf.applied() != 1 {
		t.Fatalf("cloud apply made the cluster: %v", tf.ran)
	}
	// What a trial left on the cluster, as on the GCP run of 2026-12-10:
	// the ingress controller's load balancer, a stack's namespace with a
	// volume, and a volume Retain would keep.
	const kube = "gke_demo-project_us-central1-a_differently"
	clouds.services[kube] = []fakeService{{"differently-ingress", "traefik"}, {"notes", "notes-public"}}
	clouds.volumes[kube] = []fakeVolume{{Name: "pvc-1", Policy: "Delete", ClaimNamespace: "notes", Claim: "data-notes-0"}, {Name: "pvc-2", Policy: "Retain", ClaimNamespace: "default", Claim: "scratch"},
		{Name: "pv-static", Policy: "Retain"}}
	// The context is the current one, and its user entry is shared with
	// another context, which keeps it.
	clouds.current = kube
	clouds.contexts["staging"] = "staging.gke.test"
	clouds.users = map[string]string{kube: "operator", "staging": "operator"}
	out, stderr, err := runCLI(t, "", "cloud", "destroy", "gcp", "-f", path, "--keep-state-bucket")
	if err != nil {
		t.Fatal(err, stderr)
	}
	for _, want := range []string{
		"- the disks of the cluster's 2 volumes, which a cluster deleted under them leaves behind: each set to reclaim policy Delete, so the cloud deletes its disk once it is released\n      kubectl --context " + kube + " patch persistentvolume pvc-2 --type merge -p {\"spec\":{\"persistentVolumeReclaimPolicy\":\"Delete\"}}\n",
		"kubectl --context " + kube + " delete namespace differently-ingress notes --ignore-not-found --wait --timeout 15m",
		"kubectl --context " + kube + " --namespace default delete persistentvolumeclaim scratch --ignore-not-found --wait --timeout 10m",
		"kubectl --context " + kube + " wait --for=delete persistentvolume/pvc-1 --timeout 10m",
		"- the load balancers the cloud made for the cluster's 2 LoadBalancer Services, which no state holds, and the claims that hold the volumes, by deleting namespaces differently-ingress, notes with everything in them, then a wait until each volume and its disk is gone\n",
		"      service notes/notes-public\n",
		"data lost: everything on the cluster's volumes (persistentvolume pvc-1 (10Gi, claim notes/data-notes-0), persistentvolume pvc-2 (10Gi, claim default/scratch))",
		"kept: the state bucket " + bucket + " with its 1 states, emptied of what they held, as --keep-state-bucket asks",
		"kept: persistentvolume pv-static (10Gi): bound to no claim, so its disk outlives the cluster; delete it in the cloud's console",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "gcloud storage rm") {
		t.Errorf("--keep-state-bucket still deletes the bucket:\n%s", out)
	}
	// Without --keep-state-bucket the bucket goes last.
	out, stderr, err = runCLI(t, "", "cloud", "destroy", "gcp", "-f", path)
	if err != nil {
		t.Fatal(err, stderr)
	}
	for _, want := range []string{
		"Terraform's deletion protection on GKE cluster differently, which Differently renders on: turned off in the state first, before anything is destroyed (deletion_protection = false), which changes nothing in Google Cloud",
		"delete GKE cluster differently",
		"the state bucket " + bucket + ", with every version of the 1 states in it",
		"gcloud storage rm --recursive --all-versions gs://" + bucket,
		"- kubectl context " + kube + " on this machine, with its cluster entry " + kube + ": taken out of the kubeconfig once the cluster is destroyed, since it points at nothing then; it is the current context, which is unset. No other context is changed\n" +
			"      kubectl config delete-context " + kube + "\n      kubectl config delete-cluster " + kube + "\n      kubectl config unset current-context\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the plan lacks %q:\n%s", want, out)
		}
	}
	value := reviewValue.FindStringSubmatch(out)
	if value == nil || tf.applied() != 1 {
		t.Fatalf("no review value, or a plan changed something: %v\n%s", tf.ran, out)
	}
	if strings.Contains(out, "kept: the kubectl context") || strings.Contains(out, "delete-user") {
		t.Errorf("the context is taken out, and a user entry another context uses is kept:\n%s", out)
	}
	if out, stderr, err = runCLI(t, "", "cloud", "destroy", "gcp", "-f", path, "--review", value[1]); err != nil {
		t.Fatal(err, out, stderr)
	}
	// A reviewed run says its steps and what each took away; what the
	// tool said is not repeated.
	for _, want := range []string{
		"gcp: the plan is the one reviewed (" + value[1] + ")\n",
		"gcp: turning off Terraform's deletion protection on the cluster\n",
		"gcp: persistentvolume pvc-2 set to reclaim policy Delete\n",
		"gcp: namespace differently-ingress deleted; its load balancer is gone (service differently-ingress/traefik)\n",
		"gcp: namespace notes deleted, with its claims (notes/data-notes-0); its load balancer is gone (service notes/notes-public)\n",
		"gcp: claim default/scratch deleted, which releases its volume\n",
		"gcp: persistentvolume pvc-1 is gone, and the cloud deleted its disk\n",
		"gcp: kubectl context " + kube + " taken out of the kubeconfig\n",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the reviewed run does not say %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stderr, "tofu said:") {
		t.Errorf("a reviewed run that succeeds prints what the tool said:\n%s", stderr)
	}
	if _, ok := clouds.contexts[kube]; ok || clouds.current != "" || clouds.contexts["staging"] == "" {
		t.Errorf("the context of the destroyed cluster is in the kubeconfig (current %q), or another went: %v", clouds.current, clouds.contexts)
	}
	// One apply turned the protection off, the next destroyed the cluster.
	if tf.applied() != 3 || tf.buckets[bucket] || len(tf.states) != 0 || clouds.clusters["gcp/demo-project/differently"] != nil {
		t.Fatalf("the cluster and the bucket are gone: %v %v %v", tf.ran, tf.buckets, tf.states)
	}
	// The load balancers and disks went before the cluster, not with it,
	// but for the volume bound to no claim, which the plan said is left.
	if want := []string{kube + ": the disk of pv-static"}; !slices.Equal(clouds.orphaned, want) {
		t.Fatalf("the cluster was deleted under what it made: %v", clouds.orphaned)
	}
	patch, clusterGone := -1, -1
	for i, line := range clouds.ran {
		if strings.Contains(line, "patch persistentvolume pvc-2") {
			patch = i
		}
	}
	for i, line := range tf.ran {
		if strings.Contains(line, "apply") {
			clusterGone = i
		}
	}
	if patch < 0 || clusterGone < 0 {
		t.Fatalf("the volume was patched (%d) and the cluster destroyed (%d)", patch, clusterGone)
	}
}

// A cluster cloud destroy cannot read is refused: its load balancers and
// disks are in no state, and a cluster deleted under them leaves them.
func TestCloudDestroyRefusesAClusterItCannotRead(t *testing.T) {
	clouds := newFakeClouds(t)
	newFakeTerraform(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	path := writeInfra(t, twoClouds)
	if _, stderr, err := runCLI(t, "", "cloud", "apply", "--yes", "-f", path, "--target", "gcp"); err != nil {
		t.Fatal(err, stderr)
	}
	old := toolRun
	t.Cleanup(func() { toolRun = old })
	// kubectl's errors carry the time, as klog's lines do.
	calls := 0
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "kubectl" && slices.Contains(args, "persistentvolumes") {
			calls++
			return "", fmt.Errorf("E1209 15:04:%02d.123456   %d memcache.go:265] Unable to connect to the server: dial tcp: lookup differently.gke.test: no such host", calls, 4000+calls)
		}
		return old(ctx, name, args...)
	}
	out, _, err := runCLI(t, "", "cloud", "destroy", "gcp", "-f", path)
	if err == nil || !strings.Contains(out, `could not read the cluster through kubectl context "gke_demo-project_us-central1-a_differently" (E1209 15:04:01.123456   4001 memcache.go:265] Unable to connect to the server`) ||
		!strings.Contains(out, "Connect kubectl with differently cloud connect --target gcp, then run this again") || reviewValue.MatchString(out) {
		t.Fatalf("a cluster it cannot read is refused, with no review value: %v\n%s", err, out)
	}
	// A cluster that cannot be reached at all can still be destroyed.
	out = mustCLI(t, "cloud", "destroy", "gcp", "-f", path, "--skip-cluster-cleanup")
	if !strings.Contains(out, "kept: whatever the cluster made on the cloud that no state holds, as --skip-cluster-cleanup asks") || !reviewValue.MatchString(out) {
		t.Fatalf("--skip-cluster-cleanup plans the destroy and says what outlives it:\n%s", out)
	}
	// What kubectl said is a note, which the review does not cover: the
	// value is the same though the words changed, and it runs.
	if !strings.Contains(out, "note: could not read the cluster through kubectl context") {
		t.Errorf("the plan does not say what kubectl said:\n%s", out)
	}
	first := reviewValue.FindStringSubmatch(out)[1]
	out = mustCLI(t, "cloud", "destroy", "gcp", "-f", path, "--skip-cluster-cleanup")
	if again := reviewValue.FindStringSubmatch(out); again == nil || again[1] != first {
		t.Fatalf("the review changed with kubectl's words: %s, then %v", first, again)
	}
	if out = mustCLI(t, "cloud", "destroy", "gcp", "-f", path, "--skip-cluster-cleanup", "--review", first); !strings.Contains(out, "Target gcp is destroyed.") {
		t.Fatalf("the reviewed plan did not run:\n%s", out)
	}
}

// gkeTarget is a target whose GKE cluster cloud apply made, with the
// fakes it runs against.
func gkeTarget(t *testing.T) (*fakeClouds, *fakeTerraform, string) {
	t.Helper()
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	path := writeInfra(t, twoClouds)
	if _, stderr, err := runCLI(t, "", "cloud", "apply", "--yes", "-f", path, "--target", "gcp"); err != nil {
		t.Fatal(err, stderr)
	}
	return clouds, tf, path
}

const gkeContext = "gke_demo-project_us-central1-a_differently"

// A kubectl context that points at another cluster than the target's is
// refused: nothing on that cluster is read or deleted.
func TestCloudDestroyRefusesAContextOfAnotherCluster(t *testing.T) {
	clouds, tf, path := gkeTarget(t)
	clouds.volumes[gkeContext] = []fakeVolume{{Name: "pvc-1", Policy: "Retain", ClaimNamespace: "notes", Claim: "data"}}
	clouds.contexts[gkeContext] = "prod.gke.test"
	before := len(clouds.ran)
	out, _, err := runCLI(t, "", "cloud", "destroy", "gcp", "-f", path)
	if err == nil || !strings.Contains(out, `kubectl context "`+gkeContext+`" does not point at cluster differently of the target in demo-project, as the cloud describes it`) || reviewValue.MatchString(out) {
		t.Fatalf("a context of another cluster is refused, with no review value: %v\n%s", err, out)
	}
	for _, line := range clouds.ran[before:] {
		if strings.HasPrefix(line, "kubectl --context") {
			t.Errorf("destroy touched the other cluster: %s", line)
		}
	}
	if tf.applied() != 1 || clouds.volumes[gkeContext][0].Policy != "Retain" {
		t.Fatalf("a refused plan changed something: %v", tf.ran)
	}
}

// A file that differs from the state makes turning off deletion protection
// change more than the protection: that is refused when the plan is
// printed, before anything is deleted, not half way through the run.
func TestCloudDestroyRefusesADriftedFileBeforeAnythingRuns(t *testing.T) {
	clouds, tf, path := gkeTarget(t)
	clouds.volumes[gkeContext] = []fakeVolume{{Name: "pvc-1", Policy: "Retain", ClaimNamespace: "notes", Claim: "data"}}
	tf.drift = true
	out, _, err := runCLI(t, "", "cloud", "destroy", "gcp", "-f", path)
	if err == nil || !strings.Contains(out, "turning off Terraform's deletion protection on GKE cluster differently applies the target's configuration, which would also change module.x.google_container_node_pool.nodes before anything is destroyed") ||
		!strings.Contains(out, "Put the target back in "+path+" as it was applied, or run differently cloud apply, then run this again") || reviewValue.MatchString(out) {
		t.Fatalf("a drifted file is refused, with no review value: %v\n%s", err, out)
	}
	if tf.applied() != 1 || clouds.volumes[gkeContext][0].Policy != "Retain" {
		t.Fatalf("the refused plan changed something: %v %v", tf.ran, clouds.volumes)
	}
	// Without the drift, the plan says the protection goes first.
	tf.drift = false
	out = mustCLI(t, "cloud", "destroy", "gcp", "-f", path)
	if first, cleanup := strings.Index(out, "Terraform's deletion protection"), strings.Index(out, "the disks of the cluster's"); first < 0 || cleanup < first {
		t.Errorf("the protection is not turned off first:\n%s", out)
	}
}

// The review binds each resource the state's plan destroys, by address,
// though the plan counts some of them: a state that changed since it was
// printed is refused.
func TestCloudDestroyRefusesAPlanThatChangedSinceTheReview(t *testing.T) {
	_, tf, path := gkeTarget(t)
	value := reviewValue.FindStringSubmatch(mustCLI(t, "cloud", "destroy", "gcp", "-f", path, "--skip-cluster-cleanup"))
	if value == nil {
		t.Fatal("no review value")
	}
	// Another network, of the same kind and so the same count.
	tf.network = "network_2"
	_, _, err := runCLI(t, "", "cloud", "destroy", "gcp", "-f", path, "--skip-cluster-cleanup", "--review", value[1])
	if err == nil || !strings.Contains(err.Error(), "differs or is out of date") || tf.applied() != 1 {
		t.Fatalf("a plan that changed since the review ran: %v %v", err, tf.ran)
	}
}

// A state in the bucket that no part of Differently wrote is refused:
// what made it destroys it.
func TestCloudDestroyRefusesAStateItDoesNotKnow(t *testing.T) {
	clouds := newFakeClouds(t)
	tf := newFakeTerraform(t, clouds)
	t.Setenv("DIFFERENTLY_HOME", t.TempDir())
	path := writeInfra(t, awsClouds)
	if _, stderr, err := runCLI(t, "", "cloud", "apply", "--yes", "-f", path, "--target", "aws"); err != nil {
		t.Fatal(err, stderr)
	}
	const bucket = "differently-sandbox-eu-aws-123456789012-state"
	tf.others[bucket+"/manual/logs.tfstate"] = []string{"aws_s3_bucket.logs"}
	out, _, err := runCLI(t, "", "cloud", "destroy", "aws", "-f", path)
	if err == nil || !strings.Contains(out, "s3://"+bucket+"/manual/logs.tfstate holds 1 resources (aws_s3_bucket.logs), and Differently does not know what made it: destroy it with the tool that wrote it, or delete the object, then run this again") ||
		reviewValue.MatchString(out) || tf.applied() != 1 {
		t.Fatalf("a state of something else is refused: %v\n%s", err, out)
	}
}

// A step that fails part way stops the run before the cluster is
// destroyed; once the cause is gone, the next plan is what is left, and it
// finishes.
func TestCloudDestroyGoesOnAfterAFailedStep(t *testing.T) {
	clouds, tf, path := gkeTarget(t)
	// The cloud is slow to delete this volume's disk.
	clouds.volumes[gkeContext] = []fakeVolume{{Name: "pvc-1", Policy: "Retain", ClaimNamespace: "notes", Claim: "data", Stuck: true}}
	value := reviewValue.FindStringSubmatch(mustCLI(t, "cloud", "destroy", "gcp", "-f", path))
	if value == nil {
		t.Fatal("no review value")
	}
	_, _, err := runCLI(t, "", "cloud", "destroy", "gcp", "-f", path, "--review", value[1])
	if err == nil || !strings.Contains(err.Error(), "timed out waiting for the condition on persistentvolumes/pvc-1; the cluster was not destroyed. Run differently cloud destroy gcp again") {
		t.Fatalf("a wait that timed out: %v", err)
	}
	if clouds.clusters["gcp/demo-project/differently"] == nil || len(clouds.orphaned) != 0 {
		t.Fatalf("the cluster went under its volume: %v", clouds.orphaned)
	}

	clouds.volumes[gkeContext][0].Stuck = false
	out := mustCLI(t, "cloud", "destroy", "gcp", "-f", path)
	if strings.Contains(out, "Terraform's deletion protection") {
		t.Errorf("the protection, off since the first run, is turned off again:\n%s", out)
	}
	again := reviewValue.FindStringSubmatch(out)
	if again == nil || again[1] == value[1] {
		t.Fatalf("what is left needs its own review value: %v\n%s", again, out)
	}
	mustCLI(t, "cloud", "destroy", "gcp", "-f", path, "--review", again[1])
	if clouds.clusters["gcp/demo-project/differently"] != nil || len(clouds.orphaned) != 0 || len(tf.states) != 0 {
		t.Fatalf("the cluster is gone, and nothing outlives it: %v %v", clouds.orphaned, tf.states)
	}
}

// A reviewed run keeps what the tool says to itself, but for the step
// that fails: that step's output is printed with the error, and nothing of
// the steps before it.
func TestCloudDestroyShowsWhatTheToolSaidInTheStepThatFailed(t *testing.T) {
	_, tf, path := gkeTarget(t)
	const bucket = "differently-sandbox-eu-gcp-demo-project-state"
	tf.others[bucket+"/shared/health-job.tfstate"] = []string{"google_cloud_scheduler_job.health"}
	value := reviewValue.FindStringSubmatch(mustCLI(t, "cloud", "destroy", "gcp", "-f", path))
	if value == nil {
		t.Fatal("no review value")
	}
	tf.applyFails = "Error: deleting the job: googleapi: Error 500"
	_, stderr, err := runCLI(t, "", "cloud", "destroy", "gcp", "-f", path, "--review", value[1])
	if err == nil || !strings.Contains(err.Error(), "Error 500") {
		t.Fatalf("a failed destroy: %v", err)
	}
	dump := stderr[strings.Index(stderr, "What the tool said in the step that failed:\n")+1:]
	if !strings.Contains(stderr, "What the tool said in the step that failed:\n") || !strings.Contains(dump, "tofu said: apply") || strings.Contains(dump, "tofu said: plan") {
		t.Errorf("the failed step's output, and only its:\n%s", stderr)
	}
}

// Deleting what the whole cluster made is a cluster admin's step: a
// context that may not list the cluster's volumes is refused with that,
// not with kubectl's words alone.
func TestCloudDestroySaysTheCleanupIsAClusterAdminsStep(t *testing.T) {
	_, _, path := gkeTarget(t)
	old := toolRun
	t.Cleanup(func() { toolRun = old })
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name == "kubectl" && slices.Contains(args, "persistentvolumes") {
			return "", errors.New(`Error from server (Forbidden): persistentvolumes is forbidden: User "bob" cannot list resource "persistentvolumes" in API group "" at the cluster scope`)
		}
		return old(ctx, name, args...)
	}
	out, _, err := runCLI(t, "", "cloud", "destroy", "gcp", "-f", path)
	if err == nil || !strings.Contains(out, "Kubernetes user bob may not list persistentvolumes, which belong to no namespace") ||
		!strings.Contains(out, "A cluster admin does this step") || reviewValue.MatchString(out) {
		t.Fatalf("a cleanup the context may not do: %v\n%s", err, out)
	}
}
