package needs

import (
	"context"
	"fmt"
	"regexp"
)

// ObjectStorage is the need type for a bucket reached over S3.
const ObjectStorage = "objectStorage"

// A managed bucket's credential is a key its own identity holds: an IAM
// user's access key on AWS, a service account's HMAC key on Google Cloud.
// Neither is a Terraform resource, which would keep the secret in state;
// both are made here when the stack is applied and handed to the caller,
// who keeps them in the stack's Kubernetes Secret only.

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
