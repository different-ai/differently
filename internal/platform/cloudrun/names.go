package cloudrun

import (
	"encoding/hex"
	"hash/fnv"
	"regexp"
	"strings"
)

// Limits of Google Cloud's names, as the APIs give them.
const (
	// A Cloud Run service or job: lower-case letters, digits and hyphens,
	// starting with a letter, at most 49 characters so a revision's suffix
	// still fits.
	runNameLimit = 49
	// A Filestore instance, an Artifact Registry repository, a backup vault
	// or plan, a load balancer's pieces.
	resourceNameLimit = 63
	// A Secret Manager secret: letters, digits, hyphens and underscores.
	secretIDLimit = 255
	// A Cloud Storage bucket, which is global.
	bucketNameLimit = 63
)

var (
	notName     = regexp.MustCompile(`[^a-z0-9-]+`)
	notSecretID = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
	notTFName   = regexp.MustCompile(`[^A-Za-z0-9_]+`)
)

// shorten keeps a name within a limit, ending it with a few digits of its
// hash when it had to be cut, so two long names stay apart.
func shorten(name string, limit int) string {
	if len(name) <= limit {
		return name
	}
	return strings.TrimRight(name[:limit-7], "-_") + "-" + hash(name)[:6]
}

// hash is 16 hex digits that tell names apart. It only names things, so it
// is FNV-1a: nothing secret is ever hashed here, and nothing relies on it
// being hard to reverse.
func hash(s string) string {
	h := fnv.New64a()
	h.Write([]byte(s))
	return hex.EncodeToString(h.Sum(nil))
}

// cloudName makes a Kubernetes object's name a Google Cloud resource name:
// lower-case letters, digits and hyphens, starting with a letter and not
// ending with a hyphen. A name that had to change keeps a hash of the
// original, so two that become the same stay apart.
func cloudName(name string, limit int) string {
	out := strings.Trim(notName.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if out == "" || out[0] < 'a' || out[0] > 'z' {
		out = "s-" + out
	}
	if out != name {
		out = strings.TrimRight(out, "-") + "-" + hash(name)[:4]
	}
	return strings.TrimRight(shorten(out, limit), "-")
}

// stackName names one of the stack's objects in the project, which other
// stacks share: the object's name when it already starts with the stack's,
// as a chart's names do when they carry the release, and the stack's name
// before it otherwise.
func stackName(stack, object string, limit int) string {
	if object != stack && !strings.HasPrefix(object, stack+"-") {
		object = stack + "-" + object
	}
	return cloudName(object, limit)
}

// SecretID is the Secret Manager secret of one key of one Secret:
// STACK-SECRET-KEY, with any character a secret's ID cannot hold replaced
// and the original's hash added so two keys never share one.
func SecretID(stack, secret, key string) string {
	id := stack + "-" + secret + "-" + key
	clean := notSecretID.ReplaceAllString(id, "_")
	if clean != id {
		clean += "-" + hash(id)[:4]
	}
	return shorten(clean, secretIDLimit)
}

// RegistrySecret is the Secret Manager secret of the password of the
// stack's registry sign-in, of which a stack has one. A key's secret never
// takes this ID: a key's name is never empty.
func RegistrySecret(stack string) string {
	return shorten(stack+"-registry", secretIDLimit)
}

// tfName is a name Terraform takes for a resource block.
func tfName(name string) string {
	out := notTFName.ReplaceAllString(name, "_")
	if out == "" || (out[0] >= '0' && out[0] <= '9') {
		out = "r_" + out
	}
	return out
}
