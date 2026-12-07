package needs

import (
	"context"
	"fmt"
	"regexp"
)

// ObjectStorage is the need type for a bucket.
const ObjectStorage = "objectStorage"

// How the application reaches a bucket.
const (
	// AccessIdentity: with the cloud's own API, as the application's
	// Kubernetes service account, which the cloud grants the bucket to
	// through its workload identity. No key exists. The default.
	AccessIdentity = "identity"
	// AccessKeys: over S3, with a key its own identity holds.
	AccessKeys = "keys"
)

// The APIs a bucket is reached with, as a connection gives them.
const (
	APIS3  = "s3"
	APIGCS = "gcs"
)

// A bucket reached with keys has a credential its own identity holds: an
// IAM user's access key on AWS, a service account's HMAC key on Google
// Cloud. Neither is a Terraform resource, which would keep the secret in
// state; both are made here when the stack is applied and handed to the
// caller, who keeps them in the stack's Kubernetes Secret only.

// gcpServiceAccountRE is the form of a service account's email.
var gcpServiceAccountRE = regexp.MustCompile(`^[a-z][-a-z0-9]{4,28}[a-z0-9]@[a-z][-a-z0-9]{4,28}[a-z0-9]\.iam\.gserviceaccount\.com$`)

// AccessKeys lists the active access keys of a managed bucket's identity, by
// ID: user is what the recipe's output names. It changes nothing.
func (e *Engine) AccessKeys(ctx context.Context, req Request, user string) ([]string, error) {
	switch req.Target.Cloud {
	case "aws":
		return e.awsAccessKeys(ctx, req, user)
	case "gcp":
		if !gcpServiceAccountRE.MatchString(user) {
			return nil, fmt.Errorf("%q is not a service account", user)
		}
		return e.gcsAccessKeys(ctx, req, user)
	}
	return nil, refuse("", "There is no managed bucket on cloud %q.", req.Target.Cloud)
}

// NewAccessKey replaces the access keys of a managed bucket's identity with
// a new one and returns it. The cloud shows a secret once, so the caller
// must keep it. The secret is in no argument, and not written to the cache,
// to Progress or into an error.
func (e *Engine) NewAccessKey(ctx context.Context, req Request, user string) (id, secret string, err error) {
	if e.InCluster {
		return "", "", refuse("Run `differently apply`: it makes a new one.", "The access key of %s is not in the stack's Secret, and the updater in the cluster makes none.", user)
	}
	switch req.Target.Cloud {
	case "aws":
		return e.newAWSAccessKey(ctx, req, user)
	case "gcp":
		if !gcpServiceAccountRE.MatchString(user) {
			return "", "", fmt.Errorf("%q is not a service account", user)
		}
		return e.newGCSAccessKey(ctx, req, user)
	}
	return "", "", refuse("", "There is no managed bucket on cloud %q.", req.Target.Cloud)
}

// ByIdentity reports whether the application reaches any of the stack's
// managed buckets with identity, so that its Kubernetes service account
// must be named in Request.Application.
func (r Resolution) ByIdentity() bool {
	for _, n := range r.Needs {
		if n.Provider == ProviderManaged && n.Access == AccessIdentity {
			return true
		}
	}
	return false
}

// ApplicationIdentity is the identity the application's Kubernetes service
// account takes on the cloud, and what it must carry to take it. ok is false
// when no managed bucket is reached with identity. It runs nothing.
func (e *Engine) ApplicationIdentity(req Request) (id Identity, ok bool, err error) {
	res, err := e.Resolve(req)
	if err != nil || !res.ByIdentity() {
		return Identity{}, false, err
	}
	switch req.Target.Cloud {
	case "gcp":
		email := gcpApplicationEmail(req)
		return Identity{
			Product:     identityProduct["gcp"],
			Name:        email,
			Annotations: map[string]string{"iam.gke.io/gcp-service-account": email},
			Made:        true,
		}, true, nil
	}
	return Identity{}, false, refuse("", "There is no application identity for cloud %q.", req.Target.Cloud)
}

// checkApplication refuses an application service account the files could
// not name exactly.
func checkApplication(req Request) error {
	a := req.Application
	if a == nil {
		return refuse("", "Stack %s reaches a bucket with identity, and the request names no service account for the application.", req.Stack)
	}
	if !kubeNameRE.MatchString(a.Namespace) || !kubeNameRE.MatchString(a.ServiceAccount) {
		return refuse("", "The application's namespace %q and service account %q must be Kubernetes names.", a.Namespace, a.ServiceAccount)
	}
	if req.Target.Cloud == "gcp" && !poolRE.MatchString(a.Pool) {
		return refuse("", "Target %s names no workload identity pool for the application.", req.Target.Name)
	}
	return nil
}
