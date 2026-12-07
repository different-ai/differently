package needs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// ObjectStorage is the need type for a bucket.
const ObjectStorage = "objectStorage"

// A managed bucket is also reached over S3, with a credential an identity
// holds: an IAM user's access key on AWS, the stack identity's HMAC key on
// Google Cloud. Neither is a Terraform resource, which would keep the secret in
// state; both are made here when the stack is applied and handed to the
// caller, who keeps them in the stack's Kubernetes Secret only.

// gcpServiceAccountRE is the form of a service account's email.
var gcpServiceAccountRE = regexp.MustCompile(`^[a-z][-a-z0-9]{4,28}[a-z0-9]@[a-z][-a-z0-9]{4,28}[a-z0-9]\.iam\.gserviceaccount\.com$`)

// AccessKeys lists the active access keys of a managed bucket's identity, by
// ID: user is what the recipe's output names. It changes nothing. The
// updater in the cluster lists no HMAC keys on Google Cloud: it has no right
// to, and checks the key in the Secret with CheckAccessKey instead.
func (e *Engine) AccessKeys(ctx context.Context, req Request, user string) ([]string, error) {
	switch req.Target.Cloud {
	case "aws":
		return e.awsAccessKeys(ctx, req, user)
	case "gcp":
		if e.InCluster {
			return nil, refuse("Run `differently apply`: it checks the key and replaces it.", "The updater in the cluster lists no HMAC keys of %s.", user)
		}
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

// ErrKeyRejected is a bucket's access key the cloud no longer accepts.
var ErrKeyRejected = errors.New("the cloud rejected the access key")

// CheckAccessKey asks the bucket's own endpoint whether it accepts the key:
// a HEAD on the bucket, signed with it over S3 (Signature Version 4, which
// Cloud Storage's XML API accepts for an HMAC key as Amazon S3 does for an
// access key; the AWS SDK's signer signs it). It is
// how the updater in the cluster sees a key that is gone without the right
// to list keys, which on Google Cloud is the whole project's. It returns
// ErrKeyRejected when the endpoint refuses the signature or the key, and
// another error when it cannot tell. The secret signs the request and is
// sent nowhere.
func (e *Engine) CheckAccessKey(ctx context.Context, c Connection, id, secret string) error {
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("the bucket's endpoint %q is not an address", c.Endpoint)
	}
	u.Path = "/" + c.Bucket
	r, err := http.NewRequestWithContext(ctx, http.MethodHead, u.String(), nil)
	if err != nil {
		return err
	}
	// S3 signs the path as it is, without escaping it a second time.
	r.Header.Set("X-Amz-Content-Sha256", unsignedPayload)
	signer := v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true })
	creds := aws.Credentials{AccessKeyID: id, SecretAccessKey: secret}
	if err := signer.SignHTTP(ctx, creds, r, unsignedPayload, "s3", c.Region, time.Now()); err != nil {
		return err
	}
	client := e.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(r)
	if err != nil {
		return fmt.Errorf("asking %s whether it accepts the key: %w", u.Host, err)
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusForbidden, resp.StatusCode == http.StatusUnauthorized:
		return ErrKeyRejected
	}
	return fmt.Errorf("%s answered %s when asked whether it accepts the key", u.Host, resp.Status)
}

// unsignedPayload is what S3 takes for a request whose body is not signed;
// a HEAD has none.
const unsignedPayload = "UNSIGNED-PAYLOAD"
