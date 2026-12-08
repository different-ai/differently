package needs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/different-ai/differently/internal/tfrun"
)

// A part is Terraform of a stack's own beside its needs, which a platform
// writes: the Container Apps platform's apps, jobs and vault for one stack,
// or the Container Apps environment every stack of the target shares. It
// is planned and applied with the same tool, against a state in the same
// bucket, as the needs, and a record of what the platform deployed lives
// beside it. The engine runs it; what it holds is the platform's.

// Part is one such configuration.
type Part struct {
	// Name is the state's name: stacks/<stack>/<name>.tfstate, or
	// shared/<name>.tfstate for a part of the target's.
	Name string
	// Shared says the part is the target's, not one stack's.
	Shared bool
	// Main is main.tf, with an empty backend block of the cloud's kind.
	Main []byte
}

// PartOptions say what a part's plan covers.
type PartOptions struct {
	PlanOptions
	// Targets limits the plan to these resource addresses and what they
	// depend on; nil for all of it.
	Targets []string
	// Destroy plans removing everything the state holds.
	Destroy bool
}

var partNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

func (p Part) check() error {
	if !partNameRE.MatchString(p.Name) || p.Name == "needs" || p.Name == updaterKey {
		return fmt.Errorf("%q is not a name a part's state may have", p.Name)
	}
	return nil
}

func (p Part) key(req Request) string {
	if p.Shared {
		return "shared/" + p.Name + ".tfstate"
	}
	return stateKeyFor(req, p.Name)
}

func (p Part) gcsPrefix(req Request) string {
	if p.Shared {
		return "shared/" + p.Name
	}
	return gcsPrefixFor(req, p.Name)
}

// PartDir is the folder a part is written to and run in.
func (e *Engine) PartDir(req Request, p Part) string {
	if p.Shared {
		return filepath.Join(e.CacheDir, "rendered", req.Target.Name, "shared", p.Name)
	}
	return filepath.Join(e.CacheDir, "rendered", req.Target.Name, "parts", req.Stack, p.Name)
}

// PartFiles are a part's files as they are written: main.tf, and
// backend.hcl with where its state is kept.
func (e *Engine) PartFiles(req Request, p Part) (map[string][]byte, error) {
	if err := p.check(); err != nil {
		return nil, err
	}
	backend, err := renderBackendAt(req, p.key(req), p.gcsPrefix(req))
	if err != nil {
		return nil, err
	}
	return map[string][]byte{mainFile: p.Main, backendFile: backend}, nil
}

func (e *Engine) writePart(req Request, p Part) (string, error) {
	files, err := e.PartFiles(req, p)
	if err != nil {
		return "", err
	}
	dir := e.PartDir(req, p)
	if err := writeFiles(dir, files); err != nil {
		return "", err
	}
	return dir, e.edit(dir, p.key(req), files)
}

// edit gives Edit, when set, the files of a configuration written in dir,
// and writes what it returns in their place: every file it returns, and
// no configuration file it leaves out.
func (e *Engine) edit(dir, key string, files map[string][]byte) error {
	if e.Edit == nil {
		return nil
	}
	edited, err := e.Edit(key, files)
	if err != nil {
		return err
	}
	return replaceConfigFiles(dir, edited)
}

// replaceConfigFiles writes files into dir, and removes the configuration
// files (*.tf, *.tf.json, *.tfvars, *.tfvars.json) at its top that files
// does not hold, so a run plans exactly these files.
func replaceConfigFiles(dir string, files map[string][]byte) error {
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, en := range entries {
		name := en.Name()
		if _, keep := files[name]; keep || en.IsDir() || !IsConfigFile(name) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return writeFiles(dir, files)
}

// IsConfigFile says whether OpenTofu and Terraform read a file of a
// configuration's folder by its name.
func IsConfigFile(name string) bool {
	for _, ext := range []string{".tf", ".tf.json", ".tfvars", ".tfvars.json"} {
		if strings.HasSuffix(name, ext) {
			return true
		}
	}
	return false
}

// PlanPart writes a part and asks the tool what applying it would change,
// as Plan does for the needs: with no state bucket and no CreateState, the
// plan is a preview against no state, which cannot be applied.
func (e *Engine) PlanPart(ctx context.Context, req Request, p Part, opts PartOptions) (Plan, error) {
	if e.InCluster {
		return Plan{}, refuse("", "The updater in the cluster plans nothing.")
	}
	if err := p.check(); err != nil {
		return Plan{}, err
	}
	tool, err := CheckTool(ctx, e.runner(), e.Tool)
	if err != nil {
		return Plan{}, err
	}
	unlock, err := tfrun.LockDir(ctx, e.PartDir(req, p))
	if err != nil {
		return Plan{}, err
	}
	defer unlock()
	dir, err := e.writePart(req, p)
	if err != nil {
		return Plan{}, err
	}
	var extra []string
	for _, t := range opts.Targets {
		extra = append(extra, "-target="+t)
	}
	if opts.Destroy {
		extra = append(extra, "-destroy")
	}
	return e.planDir(ctx, req, tool, dir, opts.PlanOptions, Resolution{}, extra...)
}

// ApplyPart applies exactly the part's plan that was shown.
func (e *Engine) ApplyPart(ctx context.Context, req Request, plan Plan) error {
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

// PartExists reports whether a part's state is in the target's bucket.
func (e *Engine) PartExists(ctx context.Context, req Request, p Part) (bool, error) {
	if err := p.check(); err != nil {
		return false, err
	}
	return e.objectAt(ctx, req, p.key(req), p.gcsPrefix(req)+"/default.tfstate")
}

// PartOutputs reads the outputs of a part's state. A part with no state
// yet has none.
func (e *Engine) PartOutputs(ctx context.Context, req Request, p Part) (map[string]json.RawMessage, error) {
	exists, err := e.PartExists(ctx, req, p)
	if err != nil || !exists {
		return map[string]json.RawMessage{}, err
	}
	return e.outputsOf(ctx, req, e.PartDir(req, p), func() (map[string][]byte, error) {
		backend, err := renderBackendAt(req, p.key(req), p.gcsPrefix(req))
		return map[string][]byte{mainFile: p.Main, backendFile: backend}, err
	})
}

// RegisterProviders registers resource providers on the target's Azure
// subscription and waits, as an apply of the needs does for theirs.
// Registering one that is registered changes nothing.
func (e *Engine) RegisterProviders(ctx context.Context, req Request, namespaces ...string) error {
	if req.Target.Cloud != "azure" {
		return nil
	}
	for _, namespace := range namespaces {
		if _, stderr, err := e.cli(ctx, req, "az", "provider", "register", "--namespace", namespace, "--wait"); err != nil {
			return azureProblem(req, string(stderr), err)
		}
	}
	return nil
}

// A record is a small JSON object a platform keeps beside its part's state:
// what it deployed, as a cluster keeps a Helm release. It holds no secret
// value.

// recordKey is the record's object in the target's bucket.
func (p Part) recordKey(req Request) string {
	if p.Shared {
		return "shared/" + p.Name + ".json"
	}
	return "stacks/" + req.Stack + "/" + p.Name + ".json"
}

// ReadRecord reads a part's record; ok is false when there is none.
func (e *Engine) ReadRecord(ctx context.Context, req Request, p Part) (data []byte, ok bool, err error) {
	if err := p.check(); err != nil {
		return nil, false, err
	}
	key := p.recordKey(req)
	if exists, err := e.objectAt(ctx, req, key, key); err != nil || !exists {
		return nil, false, err
	}
	f, err := os.CreateTemp("", "differently-record-")
	if err != nil {
		return nil, false, err
	}
	f.Close()
	defer os.Remove(f.Name())
	bucket := StateBucket(req)
	var stderr []byte
	switch req.Target.Cloud {
	case "aws":
		_, stderr, err = e.cli(ctx, req, "aws", "s3", "cp", "s3://"+bucket+"/"+key, f.Name(), "--only-show-errors")
		if err != nil {
			return nil, false, awsProblem(req, string(stderr), err)
		}
	case "gcp":
		_, stderr, err = e.cli(ctx, req, "gcloud", "storage", "cp", "gs://"+bucket+"/"+key, f.Name())
		if err != nil {
			return nil, false, gcpProblem(req, string(stderr), err)
		}
	case "azure":
		_, stderr, err = e.cli(ctx, req, "az", "storage", "blob", "download", "--account-name", bucket, "--container-name", azureStateContainer,
			"--name", key, "--auth-mode", "login", "--file", f.Name(), "--no-progress", "--overwrite", "--output", "none")
		if err != nil {
			return nil, false, azureProblem(req, string(stderr), err)
		}
	default:
		return nil, false, refuse("", "There is no state backend yet for cloud %q.", req.Target.Cloud)
	}
	data, err = os.ReadFile(f.Name())
	return data, err == nil, err
}

// WriteRecord writes a part's record from a file only this user can read.
func (e *Engine) WriteRecord(ctx context.Context, req Request, p Part, data []byte) error {
	if err := p.check(); err != nil {
		return err
	}
	f, err := os.CreateTemp("", "differently-record-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	key, bucket := p.recordKey(req), StateBucket(req)
	var stderr []byte
	switch req.Target.Cloud {
	case "aws":
		if _, stderr, err = e.cli(ctx, req, "aws", "s3", "cp", f.Name(), "s3://"+bucket+"/"+key, "--only-show-errors"); err != nil {
			return awsProblem(req, string(stderr), err)
		}
	case "gcp":
		if _, stderr, err = e.cli(ctx, req, "gcloud", "storage", "cp", f.Name(), "gs://"+bucket+"/"+key); err != nil {
			return gcpProblem(req, string(stderr), err)
		}
	case "azure":
		if _, stderr, err = e.cli(ctx, req, "az", "storage", "blob", "upload", "--account-name", bucket, "--container-name", azureStateContainer,
			"--name", key, "--auth-mode", "login", "--file", f.Name(), "--overwrite", "--no-progress", "--output", "none"); err != nil {
			return azureProblem(req, string(stderr), err)
		}
	default:
		return refuse("", "There is no state backend yet for cloud %q.", req.Target.Cloud)
	}
	return nil
}

// DeleteRecord removes a part's record; one that is not there is fine.
func (e *Engine) DeleteRecord(ctx context.Context, req Request, p Part) error {
	if err := p.check(); err != nil {
		return err
	}
	key, bucket := p.recordKey(req), StateBucket(req)
	if exists, err := e.objectAt(ctx, req, key, key); err != nil || !exists {
		return err
	}
	var stderr []byte
	var err error
	switch req.Target.Cloud {
	case "aws":
		if _, stderr, err = e.cli(ctx, req, "aws", "s3", "rm", "s3://"+bucket+"/"+key, "--only-show-errors"); err != nil {
			return awsProblem(req, string(stderr), err)
		}
	case "gcp":
		if _, stderr, err = e.cli(ctx, req, "gcloud", "storage", "rm", "gs://"+bucket+"/"+key); err != nil {
			return gcpProblem(req, string(stderr), err)
		}
	case "azure":
		if _, stderr, err = e.cli(ctx, req, "az", "storage", "blob", "delete", "--account-name", bucket, "--container-name", azureStateContainer,
			"--name", key, "--auth-mode", "login", "--output", "none"); err != nil {
			return azureProblem(req, string(stderr), err)
		}
	}
	return nil
}
