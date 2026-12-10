package tfrun

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

// What differently cloud destroy reads and deletes of a target's state:
// every state in the target's bucket and what each holds, a configuration
// with the providers alone that plans deleting what a state holds, and
// the bucket itself.

// StateObject is one state in the target's bucket.
type StateObject struct {
	// Key is the state as a Config names it: cluster/cluster.tfstate,
	// stacks/notes/needs.tfstate, shared/health-job.tfstate.
	Key string `json:"key"`
	// Resources are the managed resources the state holds, by address,
	// sorted. A state an apply emptied holds none.
	Resources []string `json:"resources,omitempty"`
	// Vaults are the names of the AWS Backup vaults the state holds: AWS
	// refuses to delete one while it keeps a recovery point.
	Vaults []string `json:"vaults,omitempty"`
}

// States lists every state in the target's bucket and the resources each
// holds, sorted by key. It reads each state's resource addresses and
// nothing else: no attribute leaves this function, and a state's values
// (which can hold a generated password) are never printed. A missing
// bucket has none.
func (e *Engine) States(ctx context.Context, c Config) ([]StateObject, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	exists, err := e.stateBucketExists(ctx, c)
	if err != nil || !exists {
		return nil, err
	}
	objects, err := e.stateObjects(ctx, c)
	if err != nil {
		return nil, err
	}
	var out []StateObject
	for _, o := range objects {
		raw, err := e.readObject(ctx, c, o)
		if err != nil {
			return nil, err
		}
		resources, vaults, err := stateResources(raw)
		if err != nil {
			return nil, fmt.Errorf("the state %s in %s: %w", stateKeyOf(c, o), StateBucket(c), err)
		}
		out = append(out, StateObject{Key: stateKeyOf(c, o), Resources: resources, Vaults: vaults})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// stateObjects are the objects in the bucket that hold a state, as the
// cloud names them: a key on S3 and Azure, an object under a prefix on
// Cloud Storage. Lock files are not states.
func (e *Engine) stateObjects(ctx context.Context, c Config) ([]string, error) {
	bucket := StateBucket(c)
	var names []string
	switch c.Target.Cloud {
	case "gcp":
		stdout, stderr, err := e.cli(ctx, c, "gcloud", "storage", "ls", "--recursive", "gs://"+bucket+"/**")
		if err != nil {
			if strings.Contains(string(stderr), "One or more URLs matched no objects") {
				return nil, nil
			}
			return nil, cliProblem(c, string(stderr), err)
		}
		prefix := "gs://" + bucket + "/"
		for _, line := range strings.Split(string(stdout), "\n") {
			if name, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok && strings.HasSuffix(name, "/default.tfstate") {
				names = append(names, name)
			}
		}
	case "azure":
		stdout, stderr, err := e.cli(ctx, c, "az", "storage", "blob", "list", "--account-name", bucket, "--container-name", AzureStateContainer,
			"--auth-mode", "login", "--query", "[].name", "--output", "json")
		if err != nil {
			return nil, cliProblem(c, string(stderr), err)
		}
		if err := json.Unmarshal(stdout, &names); err != nil {
			return nil, fmt.Errorf("az storage blob list: %w", err)
		}
	default:
		stdout, stderr, err := e.cli(ctx, c, "aws", "s3api", "list-objects-v2", "--bucket", bucket, "--expected-bucket-owner", c.Target.Account,
			"--query", "Contents[].Key", "--output", "json")
		if err != nil {
			return nil, cliProblem(c, string(stderr), err)
		}
		// An empty bucket lists null.
		if s := strings.TrimSpace(string(stdout)); s != "" && s != "null" {
			if err := json.Unmarshal(stdout, &names); err != nil {
				return nil, fmt.Errorf("aws s3api list-objects-v2: %w", err)
			}
		}
	}
	var out []string
	for _, n := range names {
		if strings.HasSuffix(n, ".tfstate") {
			out = append(out, n)
		}
	}
	return out, nil
}

// stateKeyOf is the Config key of a state object: a Cloud Storage backend
// keeps <prefix>/default.tfstate for the key <prefix>.tfstate.
func stateKeyOf(c Config, object string) string {
	if c.Target.Cloud == "gcp" {
		return strings.TrimSuffix(object, "/default.tfstate") + ".tfstate"
	}
	return object
}

// readObject reads one state object with the cloud's CLI.
func (e *Engine) readObject(ctx context.Context, c Config, object string) ([]byte, error) {
	bucket := StateBucket(c)
	switch c.Target.Cloud {
	case "gcp":
		stdout, stderr, err := e.cli(ctx, c, "gcloud", "storage", "cat", "gs://"+bucket+"/"+object)
		if err != nil {
			return nil, cliProblem(c, string(stderr), err)
		}
		return stdout, nil
	case "azure":
		f, err := os.CreateTemp("", "differently-state-")
		if err != nil {
			return nil, err
		}
		path := f.Name()
		f.Close()
		defer os.Remove(path)
		if _, stderr, err := e.cli(ctx, c, "az", "storage", "blob", "download", "--account-name", bucket, "--container-name", AzureStateContainer,
			"--name", object, "--auth-mode", "login", "--file", path, "--overwrite", "--output", "none"); err != nil {
			return nil, cliProblem(c, string(stderr), err)
		}
		return os.ReadFile(path)
	}
	stdout, stderr, err := e.cli(ctx, c, "aws", "s3", "cp", "s3://"+bucket+"/"+object, "-")
	if err != nil {
		return nil, cliProblem(c, string(stderr), err)
	}
	return stdout, nil
}

// StateAddresses are the addresses of the managed resources a state holds
// that have an instance, read from the state's raw bytes: nothing else of
// it is kept, so no value it holds leaves this function.
func StateAddresses(raw []byte) ([]string, error) {
	addresses, _, err := stateResources(raw)
	return addresses, err
}

// stateResources are the addresses of the managed resources a state holds
// that have an instance. Nothing else of the state is kept.
func stateResources(raw []byte) (addresses, vaults []string, err error) {
	var s struct {
		Resources []struct {
			Module    string `json:"module"`
			Mode      string `json:"mode"`
			Type      string `json:"type"`
			Name      string `json:"name"`
			Instances []struct {
				// Only a vault's name is read: an instance's attributes
				// may hold a secret.
				Attributes struct {
					Name string `json:"name"`
				} `json:"attributes"`
			} `json:"instances"`
		} `json:"resources"`
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, nil, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, nil, fmt.Errorf("it is not a state: %w", err)
	}
	for _, r := range s.Resources {
		if r.Mode != "managed" || len(r.Instances) == 0 {
			continue
		}
		address := r.Type + "." + r.Name
		if r.Module != "" {
			address = r.Module + "." + address
		}
		addresses = append(addresses, address)
		if r.Type == "aws_backup_vault" {
			for _, i := range r.Instances {
				if i.Attributes.Name != "" {
					vaults = append(vaults, i.Attributes.Name)
				}
			}
		}
	}
	sort.Strings(addresses)
	sort.Strings(vaults)
	return addresses, vaults, nil
}

// BackupVaultEmptyCommands are the commands that delete every recovery
// point in an AWS Backup vault, as a plan shows them.
func BackupVaultEmptyCommands(c Config, vault string) [][]string {
	return [][]string{
		cliArgs(c, "aws", "backup", "list-recovery-points-by-backup-vault", "--backup-vault-name", vault, "--query", "RecoveryPoints[].RecoveryPointArn", "--output", "json"),
		cliArgs(c, "aws", "backup", "delete-recovery-point", "--backup-vault-name", vault, "--recovery-point-arn", "ARN"),
	}
}

// EmptyBackupVault deletes every recovery point in an AWS Backup vault, so
// the vault itself can be destroyed. A vault that is gone is empty.
func (e *Engine) EmptyBackupVault(ctx context.Context, c Config, vault string) error {
	stdout, stderr, err := e.cli(ctx, c, "aws", "backup", "list-recovery-points-by-backup-vault", "--backup-vault-name", vault,
		"--query", "RecoveryPoints[].RecoveryPointArn", "--output", "json")
	if err != nil {
		if strings.Contains(string(stderr), "ResourceNotFoundException") {
			return nil
		}
		return cliProblem(c, string(stderr), err)
	}
	var points []string
	if s := strings.TrimSpace(string(stdout)); s != "" && s != "null" {
		if err := json.Unmarshal(stdout, &points); err != nil {
			return fmt.Errorf("aws backup list-recovery-points-by-backup-vault: %w", err)
		}
	}
	for _, arn := range points {
		if _, stderr, err := e.cli(ctx, c, "aws", "backup", "delete-recovery-point", "--backup-vault-name", vault, "--recovery-point-arn", arn); err != nil {
			return cliProblem(c, string(stderr), err)
		}
	}
	return nil
}

// EmptyMain is a configuration with the target's providers and backend and
// no resource: planned against a state, it deletes everything the state
// holds. differently cloud destroy plans what the stacks of a target
// shared with it once no stack is left, whose own configuration needs the
// stacks to render. The providers name the account, as every generated
// file does, so a sign-in to another account fails instead of deleting
// anything there. Providers only the state names are installed from it,
// with their defaults.
func EmptyMain(c Config) ([]byte, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString(generatedHeader)
	b.WriteString("# Nothing is declared: a plan of this configuration deletes what " + c.Key + " holds.\n\n")
	fmt.Fprintf(&b, "terraform {\n  backend %q {}\n}\n\n", BackendType(c.Target.Cloud))
	fmt.Fprintf(&b, "variable %q {\n  type    = string\n  default = \"\"\n}\n\n", ToolVariable)
	switch c.Target.Cloud {
	case "gcp":
		fmt.Fprintf(&b, "provider \"google\" {\n  project = %q\n  region  = %q\n}\n", c.Target.Account, zoneRE.ReplaceAllString(c.Target.Location, ""))
	case "azure":
		tenant := ""
		if c.Target.Tenant != "" {
			tenant = fmt.Sprintf("  tenant_id       = %q\n", c.Target.Tenant)
		}
		fmt.Fprintf(&b, "provider \"azurerm\" {\n  features {}\n  subscription_id = %q\n%s}\n", c.Target.Account, tenant)
	default:
		fmt.Fprintf(&b, "provider \"aws\" {\n  region              = %q\n  allowed_account_ids = [%q]\n}\n", c.Target.Location, c.Target.Account)
	}
	return []byte(b.String()), nil
}

// StateBucketDeleteCommands are the commands DeleteStateBucket runs, for a
// plan to show before anything is deleted. On AWS every version of every
// object goes first, which takes a list and a delete per thousand.
func StateBucketDeleteCommands(c Config) [][]string {
	bucket := StateBucket(c)
	var steps [][]string
	switch c.Target.Cloud {
	case "gcp":
		steps = [][]string{{"gcloud", "storage", "rm", "--recursive", "--all-versions", "gs://" + bucket}}
	case "azure":
		// The storage account alone: the resource group may hold more, and
		// is left as it is.
		steps = [][]string{{"az", "storage", "account", "delete", "--name", bucket, "--resource-group", c.Target.ResourceGroup, "--yes"}}
	default:
		steps = [][]string{
			{"aws", "s3api", "list-object-versions", "--bucket", bucket, "--expected-bucket-owner", c.Target.Account, "--output", "json"},
			{"aws", "s3api", "delete-objects", "--bucket", bucket, "--expected-bucket-owner", c.Target.Account, "--delete", "VERSIONS"},
			{"aws", "s3api", "delete-bucket", "--bucket", bucket, "--expected-bucket-owner", c.Target.Account},
		}
	}
	for i, step := range steps {
		steps[i] = cliArgs(c, step[0], step[1:]...)
	}
	return steps
}

// DeleteStateBucket deletes the target's bucket with every state and
// every earlier version of each. A missing bucket is already gone.
func (e *Engine) DeleteStateBucket(ctx context.Context, c Config) error {
	if err := c.validate(); err != nil {
		return err
	}
	exists, err := e.stateBucketExists(ctx, c)
	if err != nil || !exists {
		return err
	}
	bucket := StateBucket(c)
	if c.Target.Cloud != "aws" {
		step := StateBucketDeleteCommands(c)[0]
		if _, stderr, err := e.runner().Run(ctx, Command{Name: step[0], Args: step[1:]}); err != nil {
			return cliProblem(c, string(stderr), err)
		}
		return nil
	}
	// A versioned bucket is deleted once it holds no version and no
	// delete marker.
	for {
		stdout, stderr, err := e.cli(ctx, c, "aws", "s3api", "list-object-versions", "--bucket", bucket, "--expected-bucket-owner", c.Target.Account,
			"--max-items", "500", "--output", "json")
		if err != nil {
			return cliProblem(c, string(stderr), err)
		}
		var page struct {
			Versions      []objectVersion `json:"Versions"`
			DeleteMarkers []objectVersion `json:"DeleteMarkers"`
		}
		if s := strings.TrimSpace(string(stdout)); s != "" && s != "null" {
			if err := json.Unmarshal(stdout, &page); err != nil {
				return fmt.Errorf("aws s3api list-object-versions: %w", err)
			}
		}
		objects := append(page.Versions, page.DeleteMarkers...)
		if len(objects) == 0 {
			break
		}
		batch, _ := json.Marshal(map[string]any{"Objects": objects, "Quiet": true})
		if _, stderr, err := e.cli(ctx, c, "aws", "s3api", "delete-objects", "--bucket", bucket, "--expected-bucket-owner", c.Target.Account,
			"--delete", string(batch)); err != nil {
			return cliProblem(c, string(stderr), err)
		}
	}
	if _, stderr, err := e.cli(ctx, c, "aws", "s3api", "delete-bucket", "--bucket", bucket, "--expected-bucket-owner", c.Target.Account); err != nil {
		return cliProblem(c, string(stderr), err)
	}
	return nil
}

type objectVersion struct {
	Key       string `json:"Key"`
	VersionID string `json:"VersionId"`
}
