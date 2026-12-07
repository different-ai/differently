package chart

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// ObjectStorage is the need type for a bucket. The application reaches it
// with the cloud's own API and identity, or over the S3 protocol with a key
// (Need.Access).
const ObjectStorage = "objectStorage"

// How the application reaches a bucket.
const (
	// AccessIdentity: with the cloud's own API, as the application's
	// Kubernetes service account, which the cloud grants the bucket to.
	// No key exists. The default.
	AccessIdentity = "identity"
	// AccessKeys: over S3, signing with an access key Differently makes or
	// the person installing gives.
	AccessKeys = "keys"
)

// AccessOf is how the application reaches the need: identity unless the
// description says keys, and "" for a need that is not a bucket.
func (n Need) AccessOf() string {
	switch {
	case n.Type != ObjectStorage:
		return ""
	case n.Access == "":
		return AccessIdentity
	}
	return n.Access
}

// The APIs a bucket is reached with, as its connection's api field gives
// them, so that an application that knows several picks the right client.
const (
	APIS3  = "s3"  // the S3 protocol: Amazon S3, or a service that speaks it
	APIGCS = "gcs" // Cloud Storage's own JSON API, with Google's client libraries
)

// What an objectStorage need hands out. It has no single URL: a client is
// configured with these, one by one. The two keys are the credential and go
// in the Secret only.
var objectStorageFields = map[string]bool{"api": true, "endpoint": true, "bucket": true, "region": true, "pathStyle": true, "accessKey": true, "secretKey": true}

// keyFields are what only a bucket reached with a key gives.
var keyFields = map[string]bool{"pathStyle": true, "accessKey": true, "secretKey": true}

const objectStorageFieldNames = "api, endpoint, bucket, region, pathStyle, accessKey or secretKey"

// DefaultRegion is the region given when a bucket has none of its own: an
// S3 client signs with some region, and a server that has none accepts this.
const DefaultRegion = "us-east-1"

// objectStorageSource says what is wrong with a {need, field} source as far
// as object storage goes, "" when nothing is. known is whether the need is
// declared at all.
func objectStorageSource(needType string, known bool, field string) string {
	switch {
	case known && needType == ObjectStorage && field == "":
		return "object storage has no single connection URL; name a field: " + objectStorageFieldNames
	case known && needType == ObjectStorage && !objectStorageFields[field]:
		return fmt.Sprintf("object storage gives %s, not %s", objectStorageFieldNames, field)
	case known && needType != ObjectStorage && objectStorageFields[field]:
		return fmt.Sprintf("only an objectStorage need gives %s; this one is %s", field, needType)
	}
	return ""
}

// Bucket is a bucket the customer already has, as the setup file gives it
// under a need's `existing`. AccessKey and SecretKey are credential
// references (env:NAME or file:/path), never the values.
type Bucket struct {
	// Endpoint is where the S3 API answers: https://s3.eu-west-1.amazonaws.com,
	// or the address of an S3-compatible service.
	Endpoint string `json:"endpoint"`
	Bucket   string `json:"bucket"`
	// Region defaults to us-east-1, which S3-compatible services accept.
	Region string `json:"region,omitempty"`
	// PathStyle is set for a service that is addressed as endpoint/bucket
	// and not as bucket.endpoint: most that are not Amazon S3.
	PathStyle bool   `json:"pathStyle,omitempty"`
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey"`
}

// The names S3 takes for a bucket, and what may be written as a region.
var (
	bucketForm = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionForm = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// Problems lists what is wrong with the bucket as written, each starting with
// the field.
func (b Bucket) Problems() []string {
	var bad []string
	u, err := url.Parse(b.Endpoint)
	switch {
	case b.Endpoint == "":
		bad = append(bad, "endpoint: say where the S3 API answers, such as https://s3.eu-west-1.amazonaws.com")
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "":
		// A URL may hold a password: say what is wanted, not what was given.
		bad = append(bad, "endpoint: write the address alone, such as https://s3.eu-west-1.amazonaws.com: no bucket, no path and no credentials in it")
	}
	switch {
	case b.Bucket == "":
		bad = append(bad, "bucket: name the bucket")
	case !bucketForm.MatchString(b.Bucket):
		bad = append(bad, fmt.Sprintf("bucket: %q is not a bucket name: 3 to 63 lower-case letters, digits, dots and hyphens", b.Bucket))
	}
	if b.Region != "" && !regionForm.MatchString(b.Region) {
		bad = append(bad, fmt.Sprintf("region: %q is not a region such as eu-west-1", b.Region))
	}
	for _, f := range []struct{ name, ref string }{{"accessKey", b.AccessKey}, {"secretKey", b.SecretKey}} {
		if !IsReference(f.ref) {
			bad = append(bad, f.name+": give a credential reference (env:NAME or file:/path), never the key itself")
		}
	}
	return bad
}

// References are the two credential references, for a caller that must
// refuse a kind it cannot read.
func (b Bucket) References() map[string]string {
	return map[string]string{"accessKey": b.AccessKey, "secretKey": b.SecretKey}
}

// Connection reads the two keys and returns what the application is handed.
// An error names the field and the reference, never a value.
func (b Bucket) Connection(read func(ref string) (string, error)) (Connection, error) {
	c := Connection{API: APIS3, Endpoint: strings.TrimRight(b.Endpoint, "/"), Bucket: b.Bucket, Region: b.Region, PathStyle: b.PathStyle}
	if c.Region == "" {
		c.Region = DefaultRegion
	}
	for _, f := range []struct {
		name, ref string
		into      *string
	}{{"accessKey", b.AccessKey, &c.AccessKey}, {"secretKey", b.SecretKey, &c.SecretKey}} {
		v, err := read(f.ref)
		if err != nil {
			return Connection{}, fmt.Errorf("existing.%s: %w", f.name, err)
		}
		if v = strings.TrimSpace(v); v == "" {
			return Connection{}, fmt.Errorf("existing.%s: %s is empty", f.name, f.ref)
		}
		*f.into = v
	}
	return c, nil
}

// objectStorageField returns one part of a bucket's connection.
func (c Connection) objectStorageField(name string) (string, bool) {
	switch name {
	case "api":
		return c.API, true
	case "endpoint":
		return c.Endpoint, true
	case "bucket":
		return c.Bucket, true
	case "region":
		return c.Region, true
	case "pathStyle":
		return strconv.FormatBool(c.PathStyle), true
	case "accessKey":
		return c.AccessKey, true
	case "secretKey":
		return c.SecretKey, true
	}
	return "", false
}

// UnmarshalJSON reads a stack's need. `existing` is a credential reference
// for a database or a cache, and a mapping for a bucket.
func (n *StackNeed) UnmarshalJSON(b []byte) error {
	type plain StackNeed
	var raw struct {
		plain
		Existing json.RawMessage `json:"existing,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	// The manifest can be printed or exported before a chart is fetched.
	// Reject literal provider tokens as soon as a stack is decoded.
	if raw.Cloudflare != nil && !edgeTokenRef(raw.Cloudflare.Token) {
		return fmt.Errorf("cloudflare.token must be a credential reference (env:NAME or file:/path)")
	}
	if raw.Vercel != nil && !edgeTokenRef(raw.Vercel.Token) {
		return fmt.Errorf("vercel.token must be a credential reference (env:NAME or file:/path)")
	}
	*n = StackNeed(raw.plain)
	n.Existing, n.Bucket = "", nil
	switch e := bytes.TrimSpace(raw.Existing); {
	case len(e) == 0 || bytes.Equal(e, []byte("null")):
	case e[0] == '{':
		dec := json.NewDecoder(bytes.NewReader(e))
		dec.DisallowUnknownFields()
		n.Bucket = &Bucket{}
		if err := dec.Decode(n.Bucket); err != nil {
			return fmt.Errorf("existing: %w", err)
		}
	default:
		if err := json.Unmarshal(e, &n.Existing); err != nil {
			return fmt.Errorf("existing: write a credential reference, or for object storage a mapping")
		}
	}
	return nil
}

// MarshalJSON writes `existing` back in the form it was read.
func (n StackNeed) MarshalJSON() ([]byte, error) {
	type plain StackNeed
	out := struct {
		plain
		Existing any `json:"existing,omitempty"`
	}{plain: plain(n)}
	out.plain.Existing = ""
	switch {
	case n.Bucket != nil:
		out.Existing = n.Bucket
	case n.Existing != "":
		out.Existing = n.Existing
	}
	return json.Marshal(out)
}
