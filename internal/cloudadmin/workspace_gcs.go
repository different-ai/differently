package cloudadmin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/different-ai/differently/internal/buckets"
)

func (m *WorkspaceStorage) gcsWorkspace(ctx context.Context, r WorkspaceStorageRequest, p *WorkspaceStoragePlan) error {
	if err := p.Storage.Validate(); err != nil {
		return err
	}
	if r.Identity != "adc" && r.Identity != "gke" {
		return errors.New("Google Cloud identity must be adc or gke")
	}
	softDelete := r.softDeleteDays()
	if !buckets.GCSSoftDeleteAllowed(softDelete) {
		return errors.New("GCS soft delete must be 0 (off) or 7 to 90 days")
	}
	var project struct{ ProjectID, ProjectNumber string }
	args := []string{"projects", "describe"}
	if r.Scope == "" {
		var cfg struct {
			Core struct{ Project string }
		}
		if err := m.read(ctx, &cfg, "gcloud", "config", "list"); err != nil {
			return err
		}
		r.Scope = cfg.Core.Project
	}
	if !projectID.MatchString(r.Scope) {
		return errors.New("set --project or select an active project with gcloud")
	}
	if err := m.read(ctx, &project, "gcloud", append(args, r.Scope)...); err != nil {
		return err
	}
	if !projectID.MatchString(project.ProjectID) {
		return errors.New("Google Cloud CLI did not return the selected project ID")
	}
	p.Scope = fmt.Sprintf("%s (%s)", project.ProjectID, project.ProjectNumber)
	p.Target = "gs://" + p.Storage.Bucket
	bucketProject := "--project=" + project.ProjectID

	var listed []struct {
		Name, Location        string
		DefaultEventBasedHold bool
		IAMConfiguration      struct {
			PublicAccessPrevention   string
			UniformBucketLevelAccess struct{ Enabled bool }
		}
		RetentionPolicy, SoftDeletePolicy, Lifecycle, Versioning json.RawMessage
	}
	if err := m.read(ctx, &listed, "gcloud", "storage", "buckets", "list", "--raw", bucketProject); err != nil {
		return fmt.Errorf("list buckets in the selected Google Cloud project: %w", err)
	}
	exists := false
	for _, b := range listed {
		if b.Name != p.Storage.Bucket {
			continue
		}
		if r.Storage.Region != "" && !strings.EqualFold(b.Location, r.Storage.Region) {
			return fmt.Errorf("GCS bucket is in %s, expected %s", b.Location, r.Storage.Region)
		}
		if b.IAMConfiguration.PublicAccessPrevention != "enforced" || !b.IAMConfiguration.UniformBucketLevelAccess.Enabled {
			return errors.New("the existing bucket needs enforced public access prevention and uniform bucket-level access")
		}
		if b.DefaultEventBasedHold || jsonSetting(b.RetentionPolicy) != "unset" {
			return errors.New("use a bucket without a default event-based hold or minimum retention policy so workspace state can be replaced and staging cleaned")
		}
		exists, p.Location = true, strings.ToLower(b.Location)
		p.Retention = append(p.Retention, "GCS minimum retention "+jsonSetting(b.RetentionPolicy)+
			"; soft delete "+jsonSetting(b.SoftDeletePolicy)+"; lifecycle "+jsonSetting(b.Lifecycle)+
			"; versioning "+jsonSetting(b.Versioning)+".")
	}
	if !exists {
		if !r.Create || r.Storage.Region == "" {
			return errors.New("GCS bucket was not found in the selected project; creation needs --create and --region")
		}
		p.action("Create private GCS bucket (Standard)", "gcloud", "storage", "buckets", "create", p.Target,
			bucketProject, "--location="+p.Location, "--default-storage-class=STANDARD",
			"--uniform-bucket-level-access", "--public-access-prevention", fmt.Sprintf("--soft-delete-duration=%dd", softDelete))
		p.Retention = append(p.Retention, "New bucket has "+softDeleteNote(softDelete)+", with no minimum retention or lifecycle expiry.")
	}
	p.Storage.Region = p.Location
	p.Identity = []string{
		"Run the server with Application Default Credentials for " + p.Storage.Signer + ".",
		p.Storage.Signer + " needs Storage Object User on " + p.Target + " and iam.serviceAccounts.signBlob on itself.",
		"Enable the IAM Service Account Credentials API in the signing service account's project.",
	}
	if r.Identity == "gke" {
		p.KubernetesIdentity = map[string]string{"iam.gke.io/gcp-service-account": p.Storage.Signer}
		namespace, name := r.workloadSubject()
		p.Identity = append(p.Identity, fmt.Sprintf("Grant roles/iam.workloadIdentityUser on the signer to serviceAccount:<cluster-project>.svc.id.goog[%s/%s].", namespace, name))
	}
	if !r.GrantRuntimeAccess {
		return nil
	}
	signerProject := project.ProjectID
	if _, domain, ok := strings.Cut(p.Storage.Signer, "@"); ok {
		if name, isUserManaged := strings.CutSuffix(domain, ".iam.gserviceaccount.com"); isUserManaged {
			signerProject = name
		}
	}
	signingProject := "--project=" + signerProject
	member := "serviceAccount:" + p.Storage.Signer
	var signer struct{ Email string }
	if err := m.read(ctx, &signer, "gcloud", "iam", "service-accounts", "describe", p.Storage.Signer, signingProject); err != nil {
		return fmt.Errorf("verify the GCS signing service account: %w", err)
	}
	if signer.Email != p.Storage.Signer {
		return errors.New("Google Cloud CLI returned an unexpected signing service account")
	}
	var services []struct{ Name string }
	if err := m.read(ctx, &services, "gcloud", "services", "list", "--enabled", "--filter=config.name=iamcredentials.googleapis.com", signingProject); err != nil {
		return err
	}
	if len(services) == 0 {
		p.action("Enable the IAM Service Account Credentials API", "gcloud", "services", "enable", "iamcredentials.googleapis.com", signingProject)
	}
	signPolicy := []string{"iam", "service-accounts", "get-iam-policy", p.Storage.Signer, signingProject}
	role := "roles/iam.serviceAccountTokenCreator"
	hasRole, err := m.gcsHasRole(ctx, member, role, signPolicy)
	if err != nil {
		return err
	}
	if !hasRole {
		p.action("Grant signing access on the service account", "gcloud", "iam", "service-accounts", "add-iam-policy-binding",
			p.Storage.Signer, signingProject, "--member="+member, "--role="+role, "--condition=None")
	}

	role = buckets.GCSObjectRole
	if exists {
		hasRole, err = m.gcsHasRole(ctx, member, role, []string{"storage", "buckets", "get-iam-policy", p.Target, bucketProject})
		if err != nil {
			return err
		}
	} else {
		hasRole = false
	}
	if !hasRole {
		p.action("Grant object access on the bucket", "gcloud", "storage", "buckets", "add-iam-policy-binding",
			p.Target, bucketProject, "--member="+member, "--role="+role, "--condition=None")
	}
	return nil
}

func (m *WorkspaceStorage) gcsHasRole(ctx context.Context, member, role string, args []string) (bool, error) {
	var policy struct {
		Bindings []struct {
			Role      string
			Members   []string
			Condition *json.RawMessage
		}
	}
	if err := m.read(ctx, &policy, "gcloud", args...); err != nil {
		return false, err
	}
	for _, b := range policy.Bindings {
		if b.Role == role && b.Condition == nil {
			for _, m := range b.Members {
				if m == member {
					return true, nil
				}
			}
		}
	}
	return false, nil
}
func jsonSetting(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "unset"
	}
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil {
		return string(raw)
	}
	return compact.String()
}
