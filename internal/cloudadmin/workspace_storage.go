package cloudadmin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/buckets"
	"github.com/different-ai/differently/internal/config"
)

type WorkspaceStorageRequest struct {
	Storage            config.WorkspaceConfig
	Scope              string
	Group              string
	Account            string
	Identity           string
	Principal          string
	PrincipalType      string
	ClientID           string
	ServiceAccount     string
	Namespace          string
	RoleARN            string
	Cluster            string
	ClusterRegion      string
	Create             bool
	GrantRuntimeAccess bool
	// SoftDeleteDays is how long a bucket or account that setup creates keeps
	// deleted and overwritten objects recoverable. Nil means seven days and
	// zero turns soft delete off. Existing resources keep their own setting.
	SoftDeleteDays *int
}

const defaultSoftDeleteDays = buckets.DefaultRecoveryDays

func (r WorkspaceStorageRequest) softDeleteDays() int {
	if r.SoftDeleteDays == nil {
		return defaultSoftDeleteDays
	}
	return *r.SoftDeleteDays
}

func softDeleteNote(days int) string {
	if days == 0 {
		return "no soft delete"
	}
	if days == 1 {
		return "one day of soft delete"
	}
	return fmt.Sprintf("%d days of soft delete", days)
}

type WorkspaceStorageAction struct {
	Description string   `json:"description"`
	CLI         string   `json:"cli"`
	Args        []string `json:"args"`
}

type WorkspaceStoragePlan struct {
	Storage            config.WorkspaceConfig   `json:"storage"`
	Scope              string                   `json:"scope"`
	Target             string                   `json:"target"`
	Location           string                   `json:"location"`
	Identity           []string                 `json:"identity"`
	Retention          []string                 `json:"retention"`
	Actions            []WorkspaceStorageAction `json:"actions"`
	KubernetesIdentity map[string]string        `json:"-"`
}

type WorkspaceStorage struct {
	run func(context.Context, string, ...string) (string, error)
}

func NewWorkspaceStorage() *WorkspaceStorage {
	return &WorkspaceStorage{run: func(ctx context.Context, program string, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, program, args...).Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				if code := cloudFailureCode.FindSubmatch(exit.Stderr); len(code) == 3 {
					return "", fmt.Errorf("%s %s (%s%s): %w", program, strings.Join(args[:2], " "), code[1], code[2], err)
				}
			}
			return "", fmt.Errorf("%s %s: %w", program, strings.Join(args[:2], " "), err)
		}
		return string(out), nil
	}}
}

var (
	cloudFailureCode   = regexp.MustCompile(`(?m)^(?:ERROR: \(([A-Za-z][A-Za-z0-9]+)\)|\s*An error occurred \(([A-Za-z][A-Za-z0-9.]+)\))`)
	storageAccountName = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	storageGroupName   = regexp.MustCompile(`^[a-zA-Z0-9_.()-]{1,90}$`)
	storageLocation    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]*$`)
	k8sNamespace       = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	k8sServiceAccount  = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
)

func (m *WorkspaceStorage) Plan(ctx context.Context, r WorkspaceStorageRequest) (WorkspaceStoragePlan, error) {
	p := WorkspaceStoragePlan{
		Storage: r.Storage, Location: r.Storage.Region, Actions: []WorkspaceStorageAction{},
		Retention: []string{"Storage and published checkpoints persist across Helm upgrades, release removal and sandbox teardown. Differently installs no automatic data expiry."},
	}
	if p.Location != "" && !storageLocation.MatchString(p.Location) {
		return p, errors.New("enter a cloud region or location identifier")
	}
	if r.ServiceAccount != "" && !k8sServiceAccount.MatchString(r.ServiceAccount) {
		return p, errors.New("enter a valid Kubernetes service account name")
	}
	if r.Namespace != "" && !k8sNamespace.MatchString(r.Namespace) {
		return p, errors.New("enter a valid Kubernetes namespace")
	}
	var err error
	switch r.Storage.Driver {
	case "azure":
		err = m.azureWorkspace(ctx, r, &p)
	case "gcs":
		err = m.gcsWorkspace(ctx, r, &p)
	case "s3":
		if r.Storage.AWSIdentity != "" {
			err = m.awsWorkspace(ctx, r, &p)
			break
		}
		p.Scope, p.Target = "Operator-managed S3-compatible service", r.Storage.Endpoint+"/"+r.Storage.Bucket
		if p.Location == "" {
			p.Location = "us-east-1"
		}
		p.Storage.Region = p.Location
		p.Identity = []string{"Server credential reference " + r.Storage.CredentialRef + " with list, read, write and delete access limited to the workspace prefix."}
		p.Retention = append(p.Retention, "Review the endpoint's existing lifecycle, versioning and retention policy with its owner.")
	default:
		err = errors.New("choose azure, gcs, s3 or aws")
	}
	if err != nil {
		return p, err
	}
	return p, p.Storage.Validate()
}

// Apply executes the actions from the plan in order. A fresh plan after any
// interruption discovers the resources and IAM grants that already exist.
func (m *WorkspaceStorage) Apply(ctx context.Context, p WorkspaceStoragePlan) error {
	for _, action := range p.Actions {
		if _, err := m.run(ctx, action.CLI, action.Args...); err != nil {
			return fmt.Errorf("%s: %w. Run the setup command again to inspect what completed", action.Description, err)
		}
	}
	return nil
}

func (m *WorkspaceStorage) read(ctx context.Context, out any, program string, args ...string) error {
	switch program {
	case "az":
		args = append(args, "--only-show-errors", "--output", "json")
	case "aws":
		args = append(args, "--output", "json", "--no-cli-pager")
	default:
		args = append(args, "--quiet", "--format=json")
	}
	raw, err := m.run(ctx, program, args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		return fmt.Errorf("%s returned an unexpected response for %s", program, strings.Join(args[:2], " "))
	}
	return nil
}

func (p *WorkspaceStoragePlan) action(description, program string, args ...string) {
	switch program {
	case "az":
		args = append(args, "--only-show-errors", "--output", "none")
	case "aws":
		args = append(args, "--output", "json", "--no-cli-pager")
	default:
		args = append(args, "--quiet")
	}
	p.Actions = append(p.Actions, WorkspaceStorageAction{description, program, args})
}

func (r WorkspaceStorageRequest) workloadSubject() (string, string) {
	namespace, name := r.Namespace, r.ServiceAccount
	if namespace == "" {
		namespace = "<release-namespace>"
	}
	if name == "" {
		name = "<release-service-account>"
	}
	return namespace, name
}
