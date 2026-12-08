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

// ObjectStorage is the need type for a bucket reached over the S3 protocol:
// Amazon S3 itself, or anything that speaks it.
const ObjectStorage = "objectStorage"

// What an objectStorage need hands out. It has no single URL: an S3 client
// is configured with these, one by one. The two keys are the credential and
// go in the Secret only. api says which protocol the application is given;
// accountURL and container are Azure Blob Storage's, for an application
// that lists azure-blob in the need's api.
var objectStorageFields = map[string]bool{"endpoint": true, "bucket": true, "region": true, "pathStyle": true, "accessKey": true, "secretKey": true, "api": true, "accountURL": true, "container": true}

const objectStorageFieldNames = "endpoint, bucket, region, pathStyle, accessKey, secretKey, api, accountURL or container"

// The protocols a bucket can be reached with, as a need's api lists them.
// Every bucket speaks S3: an existing one, the container Differently runs,
// Amazon S3, Cloud Storage's XML API, and on Azure the gateway in front of
// the storage account. Azure Blob Storage's own protocol is the storage
// account reached directly, with the stack identity and no key.
const (
	APIS3        = "s3"
	APIAzureBlob = "azure-blob"
)

// azureBlobFields are the fields only Azure Blob Storage's protocol gives,
// and s3Fields those only S3 gives.
var (
	azureBlobFields = map[string]bool{"accountURL": true, "container": true}
	s3Fields        = map[string]bool{"endpoint": true, "bucket": true, "region": true, "accessKey": true, "secretKey": true}
)

// otherProtocol reports whether field is one the protocol a bucket is
// handed out over leaves empty: an S3 field when it is given as Azure Blob
// Storage, an Azure Blob field when it is given over S3. A chart that
// speaks both reads the fields of the protocol api names; the others are
// written empty, never refused.
func (c Connection) otherProtocol(field string) bool {
	if c.API == APIAzureBlob {
		return s3Fields[field]
	}
	return azureBlobFields[field]
}

// APIs are the protocols an application can reach its bucket with. A
// description writes one name or a list; none means s3.
type APIs []string

// UnmarshalJSON reads `api: s3` as well as `api: [s3, azure-blob]`.
func (a *APIs) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*a = APIs{one}
		return nil
	}
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return fmt.Errorf("api: write s3, or a list such as [s3, azure-blob]")
	}
	*a = list
	return nil
}

// Speaks says whether the list holds api; none speaks s3 alone.
func (a APIs) Speaks(api string) bool {
	if len(a) == 0 {
		return api == APIS3
	}
	for _, x := range a {
		if x == api {
			return true
		}
	}
	return false
}

// apiProblems says what is wrong with a need's api, each a whole sentence
// after the field's name.
func apiProblems(needType string, a APIs) []string {
	if len(a) == 0 {
		return nil
	}
	if needType != ObjectStorage {
		return []string{fmt.Sprintf("only an objectStorage need has an api; this one is %s", needType)}
	}
	var bad []string
	seen := map[string]bool{}
	for _, x := range a {
		switch {
		case x != APIS3 && x != APIAzureBlob:
			bad = append(bad, fmt.Sprintf("%q is not one of s3, azure-blob", x))
		case seen[x]:
			bad = append(bad, fmt.Sprintf("%s is listed twice", x))
		}
		seen[x] = true
	}
	if !seen[APIS3] {
		bad = append(bad, "list s3: every bucket Differently gives is reached over S3, and azure-blob is used only on Azure, where the application can take the stack identity")
	}
	return bad
}

// DefaultRegion is the region given when a bucket has none of its own: an
// S3 client signs with some region, and a server that has none accepts this.
const DefaultRegion = "us-east-1"

// objectStorageSource says what is wrong with a {need, field} source as far
// as object storage goes, "" when nothing is. known is whether the need is
// declared at all.
func objectStorageSource(n Need, known bool, field string) string {
	switch {
	case known && n.Type == ObjectStorage && field == "":
		return "object storage has no single connection URL; name a field: " + objectStorageFieldNames
	case known && n.Type == ObjectStorage && !objectStorageFields[field]:
		return fmt.Sprintf("object storage gives %s, not %s", objectStorageFieldNames, field)
	case known && n.Type == ObjectStorage && azureBlobFields[field] && !n.API.Speaks(APIAzureBlob):
		return fmt.Sprintf("%s is Azure Blob Storage's, and this need's api does not list azure-blob", field)
	case known && n.Type != ObjectStorage && objectStorageFields[field]:
		return fmt.Sprintf("only an objectStorage need gives %s; this one is %s", field, n.Type)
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
	c := Connection{Endpoint: strings.TrimRight(b.Endpoint, "/"), Bucket: b.Bucket, Region: b.Region, PathStyle: b.PathStyle}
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
	case "api":
		if c.API == "" {
			return APIS3, true
		}
		return c.API, true
	case "accountURL":
		return c.AccountURL, true
	case "container":
		return c.Container, true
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
