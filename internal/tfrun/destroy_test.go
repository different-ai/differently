package tfrun

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stateCloud answers the cloud CLIs from a bucket held in memory: object
// name → content. versions is how many versions each object has on S3.
type stateCloud struct {
	cloud    string
	objects  map[string]string
	versions int
	ran      []string
	gone     bool
	// lost makes apply fail as the tool does when it cannot save the
	// state: errored.tfstate beside the configuration.
	lost bool
}

func (s *stateCloud) LookPath(name string) (string, error) { return "/bin/" + name, nil }

func (s *stateCloud) Run(_ context.Context, c Command) ([]byte, []byte, error) {
	line := c.Name + " " + strings.Join(c.Args, " ")
	s.ran = append(s.ran, line)
	has := func(w string) bool { return strings.Contains(line, w) }
	switch {
	case s.gone && (has("head-bucket") || has("buckets describe") || has("account show")):
		return nil, []byte("404 Not Found"), errors.New("exit status 1")
	case has("head-bucket"), has("buckets describe"), has("account show"):
		return nil, nil, nil
	case has("list-objects-v2"):
		var keys []string
		for k := range s.objects {
			keys = append(keys, k)
		}
		b, _ := json.Marshal(keys)
		return b, nil, nil
	case has("gcloud storage ls"):
		var out []string
		for k := range s.objects {
			out = append(out, "gs://differently-acme-prod-acme-prod-state/"+k)
		}
		return []byte(strings.Join(out, "\n") + "\n"), nil, nil
	case has("aws s3 cp s3://"):
		for k, v := range s.objects {
			if has("/" + k + " ") {
				return []byte(v), nil, nil
			}
		}
	case has("gcloud storage cat"):
		for k, v := range s.objects {
			if strings.HasSuffix(line, "/"+k+" --project=acme-prod --quiet") {
				return []byte(v), nil, nil
			}
		}
	case has("list-object-versions"):
		if s.versions == 0 {
			return []byte(`{}`), nil, nil
		}
		s.versions--
		return []byte(`{"Versions":[{"Key":"cluster/cluster.tfstate","VersionId":"v1"}],"DeleteMarkers":[{"Key":"old.tfstate","VersionId":"m1"}]}`), nil, nil
	case has("delete-objects"), has("delete-bucket"), has("storage rm"), has("account delete"):
		return nil, nil, nil
	case c.Name == "tofu" && c.Args[0] == "version":
		return []byte(`{"terraform_version":"1.11.2"}`), nil, nil
	case c.Name == "tofu" && c.Args[0] == "apply" && s.lost:
		if err := os.WriteFile(filepath.Join(c.Dir, ErroredState), []byte("{}"), 0o600); err != nil {
			return nil, nil, err
		}
		return nil, []byte("Error: Failed to save state\n\nError saving state: failed to upload state: 401 Unauthorized\n\nError releasing the state lock\n\nLock Info:\n  ID:        1733841234567890\n  Path:      gs://b/cluster/cluster/default.tflock\n"), errors.New("exit status 1")
	case c.Name == "tofu" && (c.Args[0] == "init" || c.Args[0] == "apply"):
		return nil, nil, nil
	case c.Name == "tofu" && c.Args[0] == "output":
		return []byte(`{}`), nil, nil
	case c.Name == "tofu" && c.Args[0] == "plan":
		for _, a := range c.Args {
			if path, ok := strings.CutPrefix(a, "-out="); ok {
				return nil, nil, os.WriteFile(path, []byte("plan"), 0o600)
			}
		}
	case c.Name == "tofu" && c.Args[0] == "show":
		return []byte(`{"resource_changes":[{"address":"aws_eks_cluster.this","mode":"managed","type":"aws_eks_cluster","name":"this","change":{"actions":["delete"],"before":{"name":"differently"}}}]}`), nil, nil
	}
	return nil, []byte("unexpected " + line), errors.New("exit status 2")
}

const stateWithTwo = `{"version":4,"resources":[
 {"mode":"data","type":"aws_caller_identity","name":"me","instances":[{}]},
 {"mode":"managed","type":"aws_eks_cluster","name":"this","instances":[{"attributes":{"secret":"never-printed"}}]},
 {"module":"module.vpc","mode":"managed","type":"aws_vpc","name":"this","instances":[{}]},
 {"mode":"managed","type":"aws_iam_role","name":"gone","instances":[]}
]}`

func TestStatesListWhatEachStateHolds(t *testing.T) {
	cloud := &stateCloud{objects: map[string]string{
		"cluster/cluster.tfstate":    stateWithTwo,
		"stacks/notes/needs.tfstate": `{"version":4,"resources":[]}`,
		"stacks/notes/needs.tflock":  `{}`,
		"shared/health-job.tfstate":  `{"version":4,"resources":[{"mode":"managed","type":"aws_scheduler_schedule","name":"health","instances":[{}]}]}`,
	}}
	e := &Engine{Run: cloud}
	cfg := Config{Installation: "acme", Target: Target{Name: "prod", Cloud: "aws", Account: "123456789012", Location: "eu-west-1"}, Key: "cluster/cluster.tfstate", Dir: t.TempDir(), What: "the cluster"}
	states, err := e.States(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(states)
	want := `[{"key":"cluster/cluster.tfstate","resources":["aws_eks_cluster.this","module.vpc.aws_vpc.this"]},{"key":"shared/health-job.tfstate","resources":["aws_scheduler_schedule.health"]},{"key":"stacks/notes/needs.tfstate"}]`
	if string(b) != want {
		t.Errorf("states\n%s\nwant\n%s", b, want)
	}
	if strings.Contains(string(b), "never-printed") {
		t.Error("a state's value left States")
	}

	// Cloud Storage keeps <prefix>/default.tfstate for each key.
	gcs := &stateCloud{objects: map[string]string{"cluster/cluster/default.tfstate": stateWithTwo, "cluster/cluster/default.tflock": ""}}
	g := Config{Installation: "acme", Target: Target{Name: "prod", Cloud: "gcp", Account: "acme-prod", Location: "europe-west1"}, Key: "cluster/cluster.tfstate", Dir: t.TempDir(), What: "the cluster"}
	states, err = (&Engine{Run: gcs}).States(context.Background(), g)
	if err != nil || len(states) != 1 || states[0].Key != "cluster/cluster.tfstate" || len(states[0].Resources) != 2 {
		t.Fatalf("Cloud Storage states %+v, %v", states, err)
	}
}

func TestEmptyMainDeclaresTheProvidersAlone(t *testing.T) {
	for cloud, want := range map[string]string{
		"aws":   `allowed_account_ids = ["123456789012"]`,
		"gcp":   `project = "123456789012"`,
		"azure": `subscription_id = "123456789012"`,
	} {
		c := Config{Installation: "acme", Target: Target{Name: "prod", Cloud: cloud, Account: "123456789012", Location: "europe-west1", ResourceGroup: "apps"}, Key: "shared/health-job.tfstate", Dir: t.TempDir(), What: "x"}
		b, err := EmptyMain(c)
		if err != nil {
			t.Fatal(err)
		}
		main := string(b)
		if !strings.Contains(main, want) || !strings.Contains(main, `backend "`+BackendType(cloud)+`" {}`) || strings.Contains(main, "resource ") ||
			!strings.Contains(main, `variable "`+ToolVariable+`"`) {
			t.Errorf("%s:\n%s", cloud, main)
		}
	}
}

func TestDeleteStateBucketTakesEveryVersionFirst(t *testing.T) {
	cloud := &stateCloud{versions: 2}
	cfg := Config{Installation: "acme", Target: Target{Name: "prod", Cloud: "aws", Account: "123456789012", Location: "eu-west-1"}, Key: "cluster/cluster.tfstate", Dir: os.TempDir(), What: "x"}
	if err := (&Engine{Run: cloud}).DeleteStateBucket(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	log := strings.Join(cloud.ran, "\n")
	if strings.Count(log, "delete-objects") != 2 || !strings.HasSuffix(log, "aws s3api delete-bucket --bucket differently-acme-prod-123456789012-state --expected-bucket-owner 123456789012 --region eu-west-1") {
		t.Errorf("calls:\n%s", log)
	}
	if !strings.Contains(log, `"VersionId":"m1"`) {
		t.Error("the delete markers were not deleted")
	}
	// Gone already: nothing to do.
	cloud = &stateCloud{gone: true}
	if err := (&Engine{Run: cloud}).DeleteStateBucket(context.Background(), cfg); err != nil || len(cloud.ran) != 1 {
		t.Errorf("a missing bucket: %v, %q", err, cloud.ran)
	}
}

func TestADestroyPlanNeedsAState(t *testing.T) {
	cfg := Config{Installation: "acme", Target: Target{Name: "prod", Cloud: "aws", Account: "123456789012", Location: "eu-west-1"}, Key: "cluster/cluster.tfstate", Dir: t.TempDir(), What: "the cluster"}
	ctx := context.Background()
	cloud := &stateCloud{gone: true}
	plan, err := (&Engine{Run: cloud}).Plan(ctx, cfg, PlanOptions{Destroy: true})
	if err != nil || !plan.Empty() {
		t.Fatalf("no bucket: %+v, %v", plan, err)
	}
	if log := strings.Join(cloud.ran, "\n"); strings.Contains(log, "create-bucket") || strings.Contains(log, "tofu plan") {
		t.Errorf("a destroy plan with no state ran:\n%s", log)
	}
	if _, err := (&Engine{Run: cloud}).Plan(ctx, cfg, PlanOptions{Destroy: true, CreateState: true}); err == nil {
		t.Error("a destroy plan was let create the state bucket")
	}

	cloud = &stateCloud{}
	if err := os.WriteFile(cfg.Dir+"/main.tf", []byte(`terraform { backend "s3" {} }`), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Run: cloud}
	plan, err = e.Plan(ctx, cfg, PlanOptions{Destroy: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Action != ActionDestroy {
		t.Fatalf("changes %+v", plan.Changes)
	}
	if !strings.Contains(strings.Join(cloud.ran, "\n"), "-var differently_tool=tofu -destroy") {
		t.Errorf("calls:\n%s", strings.Join(cloud.ran, "\n"))
	}
	if err := e.Apply(ctx, cfg, plan); err != nil {
		t.Fatal(err)
	}

	// The state could not be saved, half way: the error says how to push
	// back what the tool kept.
	cloud.lost = true
	err = e.Apply(ctx, cfg, plan)
	if err == nil || !strings.Contains(err.Error(), "release the lock with `tofu -chdir="+cfg.Dir+" force-unlock 1733841234567890`, then push the state back with `tofu -chdir="+cfg.Dir+" state push errored.tfstate`, before anything else runs") {
		t.Errorf("an apply that could not save the state: %v", err)
	}
}

// A state's resources are read by address; of their values, only an AWS
// Backup vault's name, which its recovery points are deleted by.
func TestStateResourcesReadAVaultsNameAlone(t *testing.T) {
	addresses, vaults, err := stateResources([]byte(`{"version":4,"resources":[
 {"mode":"managed","type":"aws_backup_vault","name":"data","instances":[{"attributes":{"name":"acme-notes-data"}}]},
 {"mode":"managed","type":"aws_secretsmanager_secret_version","name":"s","instances":[{"attributes":{"name":"x","secret_string":"never-printed"}}]}
]}`))
	if err != nil || strings.Join(addresses, ",") != "aws_backup_vault.data,aws_secretsmanager_secret_version.s" || strings.Join(vaults, ",") != "acme-notes-data" {
		t.Fatalf("addresses %v, vaults %v, %v", addresses, vaults, err)
	}
	commands := BackupVaultEmptyCommands(Config{Target: Target{Cloud: "aws", Location: "eu-west-1"}}, "acme-notes-data")
	if len(commands) != 2 || !strings.Contains(strings.Join(commands[1], " "), "delete-recovery-point --backup-vault-name acme-notes-data") {
		t.Errorf("commands %v", commands)
	}
}
