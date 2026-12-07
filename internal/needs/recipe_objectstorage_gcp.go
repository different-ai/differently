package needs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/different-ai/differently/internal/buckets"
)

// Object storage on Google Cloud: one Cloud Storage bucket, in one of two
// recipes by how the application reaches it.
//
// With identity (the default), the bucket is granted to the stack's one
// Google service account, and Workload Identity Federation for GKE lets the
// application's Kubernetes service account, and no other, act as it. The
// application reaches the bucket with Google's client libraries and
// Application Default Credentials, which the GKE metadata server answers
// with short-lived tokens: no key exists anywhere. The Kubernetes service
// account carries the iam.gke.io/gcp-service-account annotation, which the
// caller writes (ApplicationIdentity).
//
// With keys, the bucket has a service account of its own and S3 clients
// reach it through Cloud Storage's XML API, which answers the S3 protocol
// for that account's HMAC key at https://storage.googleapis.com. The HMAC
// key is not a Terraform resource: `google_storage_hmac_key` keeps the
// secret in state, and so in every later plan file. The key is made by
// `gcloud storage hmac create` when the stack is applied
// (Engine.NewAccessKey) and handed straight to the caller, who puts it in
// the stack's Kubernetes Secret: that is the only place it is kept.
//
// Reviewed 2026-12-07 against the Cloud Storage documentation (HMAC keys,
// simple migration from Amazon S3, request endpoints, soft delete, Object
// Versioning, bucket naming, IAM roles and the XML API's permissions), the
// GKE documentation on Workload Identity Federation (linking a Kubernetes
// service account to a Google service account) and hashicorp/google 7.x.
// Not applied on a real account.
//
// The AWS recipe's settings mean, here:
//   - backupDays is soft delete, which Google recommends over Object
//     Versioning for recovering what was deleted. With versioning off, an
//     overwritten object is soft-deleted too, so it covers what old versions
//     cover on S3. Cloud Storage takes 7 to 90 days or none; S3 clients do
//     not see soft-deleted objects, which `gcloud storage restore` brings
//     back. A deleted bucket is kept for the same time.
//   - deletionProtection is the same: Cloud Storage refuses to delete a
//     bucket that holds objects, and force_destroy empties it first.
//
// Cloud Storage has no setting on one bucket that refuses plain HTTP: only
// the organization policy constraints/storage.secureHttpTransport does, for
// every bucket of a project, folder or organization. Google's client
// libraries use HTTPS; the S3 endpoint handed out is HTTPS; the recipe sets
// no policy, which is not one stack's to change.
//
// Unverified, each needing a first real run: the JSON `gcloud storage hmac
// create --format=json` prints (read as the API's HmacKey resource, `secret`
// and `metadata.accessId`, or the two at the top); that `hmac list` without
// --all lists inactive keys; and the text gcloud prints when an organization
// policy forbids HMAC keys.

const (
	// gcsEndpoint is where Cloud Storage's XML and JSON APIs answer.
	gcsEndpoint = "https://storage.googleapis.com"

	gcsBucketNameLimit = 63
	// A service account's ID: 6 to 30 characters.
	gcpServiceAccountLimit = 30

	// gcsBucketReaderRole adds storage.buckets.get: S3 clients send HEAD
	// Bucket and GET Bucket ?location before they start, and a client
	// library's bucket.exists() reads it too, which GCSObjectRole does not
	// allow. It grants nothing else that writes.
	gcsBucketReaderRole = "roles/storage.legacyBucketReader"

	// gcpApplicationResource is the Terraform name of the stack's service
	// account, which every bucket reached with identity is granted to.
	gcpApplicationResource = "differently_application"
)

// gcsRecipe is what the two recipes share: the bucket and its settings.
func gcsRecipe() *recipe {
	return &recipe{
		need:     ObjectStorage,
		cloud:    "gcp",
		versions: []string{""},
		product:  "Cloud Storage",
		profiles: map[string]map[string]any{
			ProfileEvaluation: {"backupDays": 0, "deletionProtection": false},
			ProfileSmall:      {"backupDays": buckets.DefaultRecoveryDays, "deletionProtection": true},
			ProfileProduction: {"backupDays": 30, "deletionProtection": true},
		},
		overrides: []Override{
			{Name: "backupDays", Kind: KindInteger, Min: 0, Max: buckets.GCSSoftDeleteMax, Help: "How many days a deleted or overwritten object, and the bucket itself, can still be restored (Cloud Storage soft delete): 0, or 7 to 90. 0 keeps nothing.", Change: EffectOnline},
			{Name: "deletionProtection", Kind: KindBoolean, Help: "Refuse to delete the bucket while it holds objects. Off, removing the stack deletes every object.", Change: EffectOnline},
		},
		check: func(v values, at string) error {
			if !buckets.GCSSoftDeleteAllowed(v.num("backupDays")) {
				return refuse("Use 0, or 7 to 90.", "%s.backupDays: Cloud Storage keeps deleted objects for %d to %d days, or not at all.", at, buckets.GCSSoftDeleteMin, buckets.GCSSoftDeleteMax)
			}
			return nil
		},
		primaryType: "google_storage_bucket",
		effects:     map[string]Effect{"force_destroy": EffectOnline, "soft_delete_policy": EffectOnline},
		services:    []string{"storage.googleapis.com", "iam.googleapis.com"},
		irreversible: []string{
			"A bucket's name is taken worldwide and cannot be changed; a new name is a new, empty bucket. Its region is set when it is created.",
			"Removing the stack deletes the bucket and every object in it, once deletionProtection is off. With backupDays above 0, both can be restored for that many days.",
		},
		// The service account's ID. resolveNeed gives the bucket resources
		// the name with the project in it, because bucket names are global.
		name:      func(req Request, role string) string { return gcpServiceAccountID(req, role) },
		providers: map[string]providerPin{"google": {"hashicorp/google", googleProvider}},
		restore:   "With backupDays above 0, a deleted or overwritten object is restored from soft delete: `gcloud storage ls gs://BUCKET/** --soft-deleted` lists them, `gcloud storage restore gs://BUCKET/KEY#GENERATION` brings one back. A deleted bucket comes back with `gcloud storage restore gs://BUCKET#GENERATION`, and its objects separately.",
	}
}

// gcsSummary is the start the two recipes' summaries share.
func gcsSummary(v values) string {
	parts := []string{"Cloud Storage bucket, private, encrypted"}
	if days := v.num("backupDays"); days > 0 {
		parts = append(parts, fmt.Sprintf("deleted objects kept %d days", days))
	} else {
		parts = append(parts, "no soft delete")
	}
	return strings.Join(parts, ", ")
}

// The settings the two recipes share.
var (
	gcsPublicAccess = Fixed{"Public access", "Prevented (public access prevention enforced); uniform bucket-level access, so no object ACLs.", "An application's files are reached by its own identity, never by address alone."}
	gcsOldVersions  = Fixed{"Old versions", "Object Versioning off; soft delete (backupDays) keeps what is deleted or overwritten.", "Google recommends soft delete over versioning for recovery, and with versioning off an overwritten object is soft-deleted too."}
	gcsLocation     = Fixed{"Location", "One region, the target's; Standard storage class.", "Beside the cluster that reads it."}
)

func init() {
	keys := gcsRecipe()
	keys.access = AccessKeys
	keys.reason = "Cloud Storage answers the S3 protocol itself, through its XML API, for a service account's HMAC key: an application that speaks only S3 works with it once given the endpoint."
	keys.fixed = []Fixed{
		gcsPublicAccess,
		{"Encryption", "At rest with Google's key. The endpoint handed out is HTTPS; Cloud Storage also answers plain HTTP, which only the organization policy constraints/storage.secureHttpTransport refuses.", "No setting on one bucket refuses HTTP, and that policy covers every bucket of the project, so it is not one stack's to set."},
		{"Access", "One service account with two roles on this bucket only: Storage Object User (list, read, write and delete its objects and multipart uploads) and Storage Legacy Bucket Reader (read the bucket's own settings, which S3 clients ask for).", "A key that leaks reaches one bucket."},
		{"Access key", "An HMAC key, made when the stack is applied and kept in the stack's Kubernetes Secret only.", "Terraform would keep its secret in its state and in every plan file."},
		gcsOldVersions,
		{"Uploads", "Unfinished multipart uploads are removed after 7 days.", "They are billed and never listed."},
		gcsLocation,
	}
	keys.summary = func(v values, _ string) string { return gcsSummary(v) + ", one HMAC key for this bucket only" }
	keys.creates = func(name string) []Resource {
		return []Resource{
			{Type: "google_storage_bucket", Name: name, Billed: true},
			{Type: "google_storage_bucket_iam_member", Name: name},
			{Type: "google_service_account", Name: name},
		}
	}
	keys.render = renderObjectStorageGCPKeys
	// The updater would list the service account's HMAC keys, which takes
	// storage.hmacKeys.list on the whole project: no condition narrows it to
	// one account's keys, and the updater is given no role it cannot name.
	keys.noUpdater = "listing its service account's HMAC keys takes storage.hmacKeys.list on the whole project, which no IAM condition narrows to one service account, so the updater in the cluster is given no role for it"
	keys.connection = func(out map[string]any) (Connection, error) {
		bucket, _ := out["bucket"].(string)
		region, _ := out["region"].(string)
		endpoint, _ := out["endpoint"].(string)
		user, _ := out["user"].(string)
		if bucket == "" || region == "" || endpoint == "" || user == "" {
			return Connection{}, fmt.Errorf("the bucket's name, region, endpoint or service account is missing from the outputs")
		}
		return Connection{API: APIS3, Bucket: bucket, Region: region, Endpoint: endpoint, AccessKeyUser: user}, nil
	}
	register(keys)

	id := gcsRecipe()
	id.access = AccessIdentity
	id.reason = "Cloud Storage grants a bucket to a service account in IAM, and Workload Identity Federation for GKE lets the application's Kubernetes service account act as that account: the application reaches its bucket with Google's client libraries and holds no key."
	id.fixed = []Fixed{
		gcsPublicAccess,
		{"Encryption", "At rest with Google's key; Google's client libraries reach the bucket over HTTPS.", "No setting on one bucket refuses HTTP, and the organization policy that does covers every bucket of the project, so it is not one stack's to set."},
		{"Access", "The stack's one Google service account, which only the application's Kubernetes service account can act as (Workload Identity Federation for GKE), with two roles on this bucket only: Storage Object User (list, read, write and delete its objects) and Storage Legacy Bucket Reader (read the bucket's own settings).", "The bucket is reached by the pods that run as that Kubernetes service account, and by nothing else."},
		{"Key", "None. Google's client libraries take short-lived tokens from the GKE metadata server, and the service account may sign as itself, so the application can give out signed URLs without a key.", "No key exists to leak, rotate or keep; a signed URL reaches only what the service account can."},
		gcsOldVersions,
		{"Uploads", "Unfinished XML API multipart uploads are removed after 7 days; the JSON API's resumable uploads expire by themselves after a week.", "They are billed and never listed."},
		gcsLocation,
	}
	id.summary = func(v values, _ string) string {
		return gcsSummary(v) + ", reached as the stack's service account with no key"
	}
	id.creates = func(name string) []Resource {
		return []Resource{
			{Type: "google_storage_bucket", Name: name, Billed: true},
			{Type: "google_storage_bucket_iam_member", Name: name},
		}
	}
	id.render = renderObjectStorageGCPIdentity
	// No key, so nothing to check: the updater needs nothing of the bucket.
	id.updater = func(renderContext) *grant {
		return &grant{does: "nothing, the application reaches it as its own service account", gcp: &gcpGrant{}}
	}
	id.connection = func(out map[string]any) (Connection, error) {
		bucket, _ := out["bucket"].(string)
		region, _ := out["region"].(string)
		endpoint, _ := out["endpoint"].(string)
		if bucket == "" || region == "" || endpoint == "" {
			return Connection{}, fmt.Errorf("the bucket's name, region or endpoint is missing from the outputs")
		}
		return Connection{API: APIGCS, Bucket: bucket, Region: region, Endpoint: endpoint}, nil
	}
	register(id)
}

// gcsBucketName is the bucket of a role: the name every recipe gives a
// role's resources, and the project, because bucket names are global and a
// project ID is too. A project ID never contains "google", which a bucket
// name may not.
func gcsBucketName(req Request, role string) string {
	return shorten(resourceName(req, role)+"-"+req.Target.Account, gcsBucketNameLimit)
}

// gcpServiceAccountID is the service account of a role reached with keys.
// IDs are per project, and the shared name already carries the target.
func gcpServiceAccountID(req Request, role string) string {
	return shorten(resourceName(req, role), gcpServiceAccountLimit)
}

// gcpApplicationAccount is the stack's Google service account ID, which
// every bucket reached with identity is granted to: 6 to 30 characters, and
// no need's name can make another one's.
func gcpApplicationAccount(req Request) string {
	sum := sha256.Sum256([]byte(req.Installation + "/" + req.Target.Name + "/" + req.Stack))
	return "dfy-app-" + hex.EncodeToString(sum[:])[:12]
}

func gcpApplicationEmail(req Request) string {
	return gcpApplicationAccount(req) + "@" + req.Target.Account + ".iam.gserviceaccount.com"
}

// renderGCSBucket writes the bucket the two recipes share.
func renderGCSBucket(w *hcl, c renderContext) {
	v := values(c.need.Values)
	w.open(fmt.Sprintf("resource \"google_storage_bucket\" %q", c.role))
	w.attr("name", gcsBucketName(c.req, c.role))
	w.attr("location", strings.ToUpper(gcpRegion(c.req.Target.Location)))
	w.attr("storage_class", "STANDARD")
	w.comment("Off, Terraform refuses to delete a bucket that holds objects.")
	w.attr("force_destroy", !v.on("deletionProtection"))
	w.blank()
	w.attr("uniform_bucket_level_access", true)
	w.attr("public_access_prevention", "enforced")
	w.blank()
	w.comment("Deleted and overwritten objects, and the bucket itself, can be restored for this long. 0 is off.")
	w.open("soft_delete_policy")
	w.attr("retention_duration_seconds", v.num("backupDays")*24*60*60)
	w.close()
	w.blank()
	w.comment("Soft delete keeps what is overwritten; old versions would be a second copy.")
	w.open("versioning")
	w.attr("enabled", false)
	w.close()
	w.blank()
	w.open("lifecycle_rule")
	w.open("condition")
	w.attr("age", buckets.UnfinishedUploadDays)
	w.close()
	w.open("action")
	w.attr("type", "AbortIncompleteMultipartUpload")
	w.close()
	w.close()
	w.close()
	w.blank()
}

// renderGCSGrant gives a member the bucket's two roles.
func renderGCSGrant(w *hcl, c renderContext, member string) {
	w.open(fmt.Sprintf("resource \"google_storage_bucket_iam_member\" %q", c.role))
	w.attr("for_each", expr("toset("+w.value([]string{gcsBucketReaderRole, buckets.GCSObjectRole})+")"))
	w.blank()
	w.attr("bucket", expr("google_storage_bucket."+c.role+".name"))
	w.attr("role", expr("each.value"))
	w.attr("member", expr(member))
	w.close()
	w.blank()
}

func renderObjectStorageGCPKeys(w *hcl, c renderContext) {
	bucket := "google_storage_bucket." + c.role
	account := "google_service_account." + c.role
	renderGCSBucket(w, c)

	w.comment("The bucket's own identity. Its HMAC key is made at apply and is not in this file or in state.")
	w.open(fmt.Sprintf("resource \"google_service_account\" %q", c.role))
	w.attr("account_id", c.name)
	w.attr("display_name", "Bucket "+c.role+" of stack "+c.req.Stack)
	w.attr("description", "Reaches the bucket "+gcsBucketName(c.req, c.role)+" only. Managed by differently.")
	w.close()
	w.blank()
	w.comment("This bucket only: its objects, and the bucket's own settings that S3 clients read.")
	renderGCSGrant(w, c, account+".member")

	w.comment("S3 clients sign with a region; Google recommends the bucket's own.")
	w.open(fmt.Sprintf("output %q", c.role))
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  bucket   = " + bucket + ".name\n")
	w.raw(w.indent() + "  region   = lower(" + bucket + ".location)\n")
	w.raw(w.indent() + "  endpoint = " + quote(gcsEndpoint) + "\n")
	w.raw(w.indent() + "  user     = " + account + ".email\n")
	w.raw(w.indent() + "}\n")
	w.close()
}

func renderObjectStorageGCPIdentity(w *hcl, c renderContext) {
	bucket := "google_storage_bucket." + c.role
	renderGCSBucket(w, c)
	w.comment("This bucket only, to the stack's service account, which the application's pods act as.")
	renderGCSGrant(w, c, "google_service_account."+gcpApplicationResource+".member")
	w.open(fmt.Sprintf("output %q", c.role))
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  bucket   = " + bucket + ".name\n")
	w.raw(w.indent() + "  region   = lower(" + bucket + ".location)\n")
	w.raw(w.indent() + "  endpoint = " + quote(gcsEndpoint) + "\n")
	w.raw(w.indent() + "}\n")
	w.close()
}

// renderGCPApplication writes the stack's one Google service account, which
// every bucket reached with identity is granted to, and lets the
// application's Kubernetes service account, and no other, act as it.
func renderGCPApplication(w *hcl, req Request) {
	a := req.Application
	w.blank()
	w.raw("# The application's identity: the buckets above are granted to it, and only\n")
	w.raw("# the application's Kubernetes service account can act as it.\n")
	w.open(fmt.Sprintf("resource \"google_service_account\" %q", gcpApplicationResource))
	w.attr("account_id", gcpApplicationAccount(req))
	w.attr("display_name", shorten("Differently application of "+req.Stack, 100))
	w.attr("description", shorten("The application of stack "+req.Stack+" on "+req.Target.Name+", as the Kubernetes service account "+a.Namespace+"/"+a.ServiceAccount+". Managed by differently.", 256))
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"google_service_account_iam_member\" %q", gcpApplicationResource))
	w.attr("service_account_id", expr("google_service_account."+gcpApplicationResource+".name"))
	w.attr("role", "roles/iam.workloadIdentityUser")
	w.attr("member", "serviceAccount:"+a.Pool+"["+a.Namespace+"/"+a.ServiceAccount+"]")
	w.close()
	w.blank()
	w.comment("Signing as itself (the IAM Credentials API) gives out signed URLs with no key.")
	w.comment("A signed URL reaches only what the signer can.")
	w.open(fmt.Sprintf("resource \"google_service_account_iam_member\" %q", gcpApplicationResource+"_signs"))
	w.attr("service_account_id", expr("google_service_account."+gcpApplicationResource+".name"))
	w.attr("role", "roles/iam.serviceAccountTokenCreator")
	w.attr("member", expr("google_service_account."+gcpApplicationResource+".member"))
	w.close()
}

// gcsHMACKey is one key as `gcloud storage hmac` prints it: the API's
// metadata, alone or under `metadata` beside the secret.
type gcsHMACKey struct {
	AccessID string `json:"accessId"`
	State    string `json:"state"`
	Secret   string `json:"secret"`
	Metadata *struct {
		AccessID string `json:"accessId"`
		State    string `json:"state"`
	} `json:"metadata"`
}

func (k gcsHMACKey) id() string {
	if k.Metadata != nil && k.Metadata.AccessID != "" {
		return k.Metadata.AccessID
	}
	return k.AccessID
}

func (k gcsHMACKey) state() string {
	if k.Metadata != nil && k.Metadata.State != "" {
		return k.Metadata.State
	}
	return k.State
}

// gcsAccessIDRE is the form of an HMAC access ID: GOOG and capitals and
// digits. It is checked before an ID becomes an argument.
var gcsAccessIDRE = regexp.MustCompile(`^GOOG[0-9A-Z]{8,124}$`)

// gcsHMACKeys lists the service account's HMAC keys that are not deleted.
func (e *Engine) gcsHMACKeys(ctx context.Context, req Request, account string) ([]gcsHMACKey, error) {
	stdout, stderr, err := e.cli(ctx, req, "gcloud", "storage", "hmac", "list", "--service-account", account, "--format", "json")
	if err != nil {
		return nil, gcpProblem(req, string(stderr), err)
	}
	var listed []gcsHMACKey
	if err := json.Unmarshal(stdout, &listed); err != nil {
		return nil, fmt.Errorf("gcloud storage hmac list: %w", err)
	}
	keys := listed[:0]
	for _, k := range listed {
		if k.state() == "DELETED" {
			continue
		}
		if !gcsAccessIDRE.MatchString(k.id()) {
			return nil, fmt.Errorf("gcloud storage hmac list returned an access ID that is not one")
		}
		keys = append(keys, k)
	}
	return keys, nil
}

// gcsAccessKeys lists the active HMAC keys of a managed bucket's service
// account, by access ID. It changes nothing.
func (e *Engine) gcsAccessKeys(ctx context.Context, req Request, account string) ([]string, error) {
	keys, err := e.gcsHMACKeys(ctx, req, account)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, k := range keys {
		if k.state() == "ACTIVE" {
			ids = append(ids, k.id())
		}
	}
	return ids, nil
}

// newGCSAccessKey makes the HMAC key of a managed bucket's service account
// and returns it. Cloud Storage shows a secret once, and a service account
// holds ten keys at most, so the ones it had are deleted first: the account
// is this stack's alone. A key is deactivated before it is deleted, which
// Cloud Storage requires. The secret is returned and nothing else: it is in
// no argument, and not written to the cache, to Progress or into an error.
// A new key can take up to a minute to be accepted.
func (e *Engine) newGCSAccessKey(ctx context.Context, req Request, account string) (id, secret string, err error) {
	keys, err := e.gcsHMACKeys(ctx, req, account)
	if err != nil {
		return "", "", err
	}
	for _, k := range keys {
		if k.state() == "ACTIVE" {
			if _, stderr, err := e.cli(ctx, req, "gcloud", "storage", "hmac", "update", k.id(), "--deactivate"); err != nil {
				return "", "", gcpProblem(req, string(stderr), err)
			}
		}
		if _, stderr, err := e.cli(ctx, req, "gcloud", "storage", "hmac", "delete", k.id()); err != nil {
			return "", "", gcpProblem(req, string(stderr), err)
		}
	}
	stdout, stderr, err := e.cli(ctx, req, "gcloud", "storage", "hmac", "create", account, "--format", "json")
	if err != nil {
		if strings.Contains(string(stderr), "restrictAuthTypes") {
			return "", "", refuse("Ask the organization's administrator to allow SERVICE_ACCOUNT_HMAC_SIGNED_REQUESTS for this project, or use `existing:`.",
				"An organization policy (constraints/storage.restrictAuthTypes) forbids HMAC keys for service accounts in Google Cloud project %s.", req.Target.Account)
		}
		return "", "", gcpProblem(req, string(stderr), err)
	}
	var made gcsHMACKey
	// The output holds the secret: an error must not repeat it.
	if json.Unmarshal(stdout, &made) != nil || !gcsAccessIDRE.MatchString(made.id()) || made.Secret == "" {
		return "", "", fmt.Errorf("gcloud storage hmac create did not return a key for service account %s", account)
	}
	return made.id(), made.Secret, nil
}
