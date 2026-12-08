package needs

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/different-ai/differently/internal/buckets"
)

// Object storage on Google Cloud: one Cloud Storage bucket, granted to the
// stack identity, the stack's one Google service account (identity.go).
//
// The application reaches the bucket over S3: Cloud Storage's XML API
// answers the S3 protocol at https://storage.googleapis.com for a service
// account's HMAC key, and the key is the stack identity's. The HMAC key is
// not a Terraform resource: `google_storage_hmac_key` keeps the secret in
// state, and so in every later plan file. A person's `differently apply`
// makes it with `gcloud storage hmac create` (Engine.NewAccessKey) and
// hands it straight to the caller, who puts it in the stack's Kubernetes
// Secret: that is the only place it is kept. One key serves every bucket of
// the stack, since they are all granted to the same account.
//
// On a cluster the stack identity is also federated to the application's
// Kubernetes service account (Workload Identity Federation for GKE), so the
// application can reach its buckets with Google's client libraries too,
// with no key.
//
// The updater in the cluster never lists, makes or deletes HMAC keys: its
// identity has no storage.hmacKeys permission, which no IAM condition
// narrows to one service account. It uses the key in the Secret, and stops
// with "run differently apply" when the key is missing or Cloud Storage
// refuses it (Engine.CheckAccessKey).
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

	// gcsBucketReaderRole adds storage.buckets.get: S3 clients send HEAD
	// Bucket and GET Bucket ?location before they start, and a client
	// library's bucket.exists() reads it too, which GCSObjectRole does not
	// allow. It grants nothing else that writes.
	gcsBucketReaderRole = "roles/storage.legacyBucketReader"
)

func init() {
	register(&recipe{
		need:        ObjectStorage,
		cloud:       "gcp",
		versions:    []string{""},
		grantsStack: true,
		product:     "Cloud Storage",
		reason:      "Cloud Storage answers the S3 protocol itself, through its XML API, for a service account's HMAC key: an application that speaks only S3 works with it once given the endpoint. The bucket is granted to the stack's service account, which holds the key.",
		profiles: map[string]map[string]any{
			ProfileEvaluation: {"backupDays": 0, "deletionProtection": false},
			ProfileSmall:      {"backupDays": buckets.DefaultRecoveryDays, "deletionProtection": true},
			ProfileProduction: {"backupDays": 30, "deletionProtection": true},
		},
		overrides: []Override{
			{Name: "backupDays", Kind: KindInteger, Min: 0, Max: buckets.GCSSoftDeleteMax, Help: "How many days a deleted or overwritten object, and the bucket itself, can still be restored (Cloud Storage soft delete): 0, or 7 to 90. 0 keeps nothing.", Change: EffectOnline},
			{Name: "deletionProtection", Kind: KindBoolean, Help: "Refuse to delete the bucket while it holds objects. Off, removing the stack deletes every object.", Change: EffectOnline},
		},
		fixed: []Fixed{
			{"Public access", "Prevented (public access prevention enforced); uniform bucket-level access, so no object ACLs.", "An application's files are reached by its own identity, never by address alone."},
			{"Encryption", "At rest with Google's key. The endpoint handed out is HTTPS; Cloud Storage also answers plain HTTP, which only the organization policy constraints/storage.secureHttpTransport refuses.", "No setting on one bucket refuses HTTP, and that policy covers every bucket of the project, so it is not one stack's to set."},
			{"Access", "The stack identity, the stack's one Google service account, with two roles on this bucket only: Storage Object User (list, read, write and delete its objects and multipart uploads) and Storage Legacy Bucket Reader (read the bucket's own settings, which S3 clients ask for). On a cluster, only the application's Kubernetes service account can act as it (Workload Identity Federation for GKE).", "The stack's buckets are reached by the stack and by nothing else."},
			{"Access key", "One HMAC key of the stack identity, for all the stack's buckets, made when a person applies the stack and kept in the stack's Kubernetes Secret only. The updater in the cluster uses it and never makes, lists or deletes one.", "Terraform would keep its secret in its state and in every plan file, and listing or making HMAC keys takes a permission on the whole project."},
			{"Old versions", "Object Versioning off; soft delete (backupDays) keeps what is deleted or overwritten.", "Google recommends soft delete over versioning for recovery, and with versioning off an overwritten object is soft-deleted too."},
			{"Uploads", "Unfinished multipart uploads are removed after 7 days.", "They are billed and never listed."},
			{"Location", "One region, the target's; Standard storage class.", "Beside the cluster that reads it."},
		},
		check: func(v values, at string) error {
			if !buckets.GCSSoftDeleteAllowed(v.num("backupDays")) {
				return refuse("Use 0, or 7 to 90.", "%s.backupDays: Cloud Storage keeps deleted objects for %d to %d days, or not at all.", at, buckets.GCSSoftDeleteMin, buckets.GCSSoftDeleteMax)
			}
			return nil
		},
		summary: func(v values, _ string) string {
			parts := []string{"Cloud Storage bucket, private, encrypted"}
			if days := v.num("backupDays"); days > 0 {
				parts = append(parts, fmt.Sprintf("deleted objects kept %d days", days))
			} else {
				parts = append(parts, "no soft delete")
			}
			return strings.Join(parts, ", ") + ", reached over S3 with the stack identity's HMAC key"
		},
		// resolveNeed gives the bucket resources the name with the project
		// in it, because bucket names are global, and adds the stack
		// identity.
		creates: func(name string) []Resource {
			return []Resource{
				{Type: "google_storage_bucket", Name: name, Billed: true},
				{Type: "google_storage_bucket_iam_member", Name: name},
			}
		},
		primaryType: "google_storage_bucket",
		effects:     map[string]Effect{"force_destroy": EffectOnline, "soft_delete_policy": EffectOnline},
		services:    []string{"storage.googleapis.com", "iam.googleapis.com"},
		irreversible: []string{
			"A bucket's name is taken worldwide and cannot be changed; a new name is a new, empty bucket. Its region is set when it is created.",
			"Removing the stack deletes the bucket and every object in it, once deletionProtection is off. With backupDays above 0, both can be restored for that many days.",
		},
		render:    renderObjectStorageGCP,
		providers: map[string]providerPin{"google": {"hashicorp/google", googleProvider}},
		// The updater checks the key in the Secret by signing a request to
		// the bucket with it, which takes nothing of IAM: no role here.
		updater: func(renderContext) *grant {
			return &grant{does: "nothing in IAM: it signs with the HMAC key in the Secret, and stops when that key is missing or refused, for a person to replace with differently apply", gcp: &gcpGrant{}}
		},
		connection: func(out map[string]any) (Connection, error) {
			bucket, _ := out["bucket"].(string)
			region, _ := out["region"].(string)
			endpoint, _ := out["endpoint"].(string)
			user, _ := out["user"].(string)
			if bucket == "" || region == "" || endpoint == "" || user == "" {
				return Connection{}, fmt.Errorf("the bucket's name, region, endpoint or service account is missing from the outputs")
			}
			return Connection{Bucket: bucket, Region: region, Endpoint: endpoint, AccessKeyUser: user}, nil
		},
		restore: "With backupDays above 0, a deleted or overwritten object is restored from soft delete: `gcloud storage ls gs://BUCKET/** --soft-deleted` lists them, `gcloud storage restore gs://BUCKET/KEY#GENERATION` brings one back. A deleted bucket comes back with `gcloud storage restore gs://BUCKET#GENERATION`, and its objects separately.",
	})
}

// gcsBucketName is the bucket of a role: the name every recipe gives a
// role's resources, and the project, because bucket names are global and a
// project ID is too. A project ID never contains "google", which a bucket
// name may not.
func gcsBucketName(req Request, role string) string {
	return shorten(resourceName(req, role)+"-"+req.Target.Account, gcsBucketNameLimit)
}

// renderGCSBucket writes the bucket.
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

func renderObjectStorageGCP(w *hcl, c renderContext) {
	bucket := "google_storage_bucket." + c.role
	id, _ := stackIdentity(c.req)
	renderGCSBucket(w, c)
	w.comment("This bucket only, to the stack identity: its objects, and the bucket's own settings that S3 clients read.")
	renderGCSGrant(w, c, id.principal())

	w.comment("S3 clients sign with a region; Google recommends the bucket's own.")
	w.comment("The HMAC key of user is made at apply and is not in this file or in state.")
	w.open(fmt.Sprintf("output %q", c.role))
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  bucket   = " + bucket + ".name\n")
	w.raw(w.indent() + "  region   = lower(" + bucket + ".location)\n")
	w.raw(w.indent() + "  endpoint = " + quote(gcsEndpoint) + "\n")
	w.raw(w.indent() + "  user     = " + id.kind + "." + id.resource + ".email\n")
	w.raw(w.indent() + "}\n")
	w.close()
}

// gcsHMACKey is one key as `gcloud storage hmac` prints it: the API's
// metadata, alone or under `metadata` beside the secret.
type gcsHMACKey struct {
	AccessID    string `json:"accessId"`
	State       string `json:"state"`
	TimeCreated string `json:"timeCreated"`
	Secret      string `json:"secret"`
	Metadata    *struct {
		AccessID    string `json:"accessId"`
		State       string `json:"state"`
		TimeCreated string `json:"timeCreated"`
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

func (k gcsHMACKey) listed() listedKey {
	created := k.TimeCreated
	if k.Metadata != nil && k.Metadata.TimeCreated != "" {
		created = k.Metadata.TimeCreated
	}
	return listedKey{id: k.id(), active: k.state() == "ACTIVE", created: created}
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

// gcsAccessKeys lists the active HMAC keys of the stack identity, by access
// ID. It changes nothing. Only a person's apply calls it: the updater has
// no right to list HMAC keys.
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

// gcsHMACKeyLimit is how many HMAC keys a service account holds at most;
// a deleted key does not count, an inactive one does.
const gcsHMACKeyLimit = 10

// newGCSAccessKey makes an HMAC key of the stack identity and returns it,
// leaving the keys the account had (RetireAccessKeys deletes them once the
// new one is in use). A service account holds ten keys at most: at the
// limit one is deleted first, an inactive one or else the oldest, as the
// caller holds none of them when it asks for a new key. Cloud Storage shows
// a secret once, so the caller must keep it. The secret is returned and
// nothing else: it is in no argument, and not written to the cache, to
// Progress or into an error. A new key can take up to a minute to be
// accepted.
func (e *Engine) newGCSAccessKey(ctx context.Context, req Request, account string) (id, secret string, err error) {
	keys, err := e.gcsHMACKeys(ctx, req, account)
	if err != nil {
		return "", "", err
	}
	if len(keys) >= gcsHMACKeyLimit {
		listed := make([]listedKey, len(keys))
		for i, k := range keys {
			listed[i] = k.listed()
		}
		if err := e.deleteGCSAccessKey(ctx, req, roomFor(listed)); err != nil {
			return "", "", err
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

// deleteGCSAccessKey deletes one HMAC key, deactivating it first, which
// Cloud Storage requires.
func (e *Engine) deleteGCSAccessKey(ctx context.Context, req Request, k listedKey) error {
	if k.active {
		if _, stderr, err := e.cli(ctx, req, "gcloud", "storage", "hmac", "update", k.id, "--deactivate"); err != nil {
			return gcpProblem(req, string(stderr), err)
		}
	}
	if _, stderr, err := e.cli(ctx, req, "gcloud", "storage", "hmac", "delete", k.id); err != nil {
		return gcpProblem(req, string(stderr), err)
	}
	return nil
}

// retireGCSAccessKeys deletes every HMAC key of the stack identity but
// keep, and returns their access IDs.
func (e *Engine) retireGCSAccessKeys(ctx context.Context, req Request, account, keep string) ([]string, error) {
	keys, err := e.gcsHMACKeys(ctx, req, account)
	if err != nil {
		return nil, err
	}
	listed := make([]listedKey, len(keys))
	for i, k := range keys {
		listed[i] = k.listed()
	}
	if err := keepsOne(listed, keep, account); err != nil {
		return nil, err
	}
	var gone []string
	for _, k := range listed {
		if k.id == keep {
			continue
		}
		if err := e.deleteGCSAccessKey(ctx, req, k); err != nil {
			return gone, err
		}
		gone = append(gone, k.id)
	}
	return gone, nil
}
