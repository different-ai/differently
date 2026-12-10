package containerapps

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

// Azure's rules for the names this recipe gives.
const (
	// appNameLimit is a container app's or a job's: lower-case letters,
	// digits and hyphens, starting with a letter, ending with a letter or
	// digit, no "--", at most 32.
	appNameLimit = 32
	// vaultNameLimit is a key vault's, which is global: 3 to 24 letters,
	// digits and hyphens.
	vaultNameLimit = 24
	// kvSecretLimit is a Key Vault secret's: letters, digits and hyphens,
	// at most 127.
	kvSecretLimit = 127
	// routesNameLimit is a route configuration's: lower-case letters and
	// digits, starting with a letter, 3 to 63.
	routesNameLimit = 63
)

var (
	appNameRE = regexp.MustCompile(`^[a-z]([a-z0-9-]*[a-z0-9])?$`)
	notName   = regexp.MustCompile(`[^a-z0-9]+`)
	routesRE  = regexp.MustCompile(`^[a-z][a-z0-9]{2,62}$`)
)

// appNameProblem says why name cannot be a container app's, "" when it can.
func appNameProblem(name string) string {
	switch {
	case len(name) > appNameLimit:
		return "it is longer than 32 characters"
	case !appNameRE.MatchString(name):
		return "a container app's name is lower-case letters, digits and hyphens, starting with a letter"
	case strings.Contains(name, "--"):
		return "a container app's name has no \"--\""
	}
	return ""
}

// sum is the start of a name's sha256 in hex.
func sum(s string, n int) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])[:n]
}

// fit makes a name fit Azure's rules for apps and jobs, ending it with a
// few digits of its hash when it had to be changed, so two long names stay
// apart. Only names nothing calls are made this way: an app's name is the
// address others reach it by, and is refused instead.
func fit(name string, limit int) string {
	clean := strings.Trim(notName.ReplaceAllString(strings.ToLower(name), "-"), "-")
	for strings.Contains(clean, "--") {
		clean = strings.ReplaceAll(clean, "--", "-")
	}
	if clean != "" && (clean[0] < 'a' || clean[0] > 'z') {
		clean = "x-" + clean
	}
	if clean == name && len(clean) <= limit {
		return clean
	}
	tail := "-" + sum(name, 6)
	if len(clean)+len(tail) > limit {
		clean = strings.TrimRight(clean[:limit-len(tail)], "-")
	}
	return clean + tail
}

// AppName is name as a container app's: lower-case, cut, and ended with a
// few digits of its hash when Azure's rules change it.
func AppName(name string) string { return fit(name, appNameLimit) }

// VaultName is the stack's key vault: global, so made of the installation,
// the target, its subscription and the stack.
func VaultName(installation, target, subscription, stack string) string {
	return "dfy-" + sum(installation+"/"+target+"/"+subscription+"/"+stack, vaultNameLimit-4)
}

// FilesAccount is the storage account of the stack's volume: global, 3 to
// 24 lower-case letters and digits.
func FilesAccount(installation, target, subscription, stack string) string {
	return "dfyfiles" + sum("files/"+installation+"/"+target+"/"+subscription+"/"+stack, 16)
}

// RouteConfigName is the route configuration of one host of a stack: in
// the environment every stack of the target shares, so made of both, as
// letters and digits, and kept apart by a hash.
func RouteConfigName(stack, host string) string {
	tail := sum(stack+"\x00"+host, 8)
	clean := notName.ReplaceAllString(strings.ToLower(stack+host), "")
	if limit := routesNameLimit - len("routes") - len(tail); len(clean) > limit {
		clean = clean[:limit]
	}
	return "routes" + clean + tail
}

// EnvironmentName is the target's own Container Apps environment.
func EnvironmentName(target string) string { return fit("differently-"+target, appNameLimit) }

// SecretName is the Key Vault secret, and the app's secret that refers to
// it, for one key of one of the stack's Secrets. Key Vault names allow no
// underscore and are case-insensitive, and an app's secret names are
// lower-case, so the name is made readable and kept apart by a hash.
func SecretName(secret, key string) string {
	clean := strings.Trim(notName.ReplaceAllString(strings.ToLower(secret+"-"+key), "-"), "-")
	tail := "-" + sum(secret+"\x00"+key, 6)
	if len(clean)+len(tail) > kvSecretLimit {
		clean = strings.TrimRight(clean[:kvSecretLimit-len(tail)], "-")
	}
	return clean + tail
}

// RegistrySecret is the Key Vault secret that holds the registry's password.
const RegistrySecret = "registry-password"
