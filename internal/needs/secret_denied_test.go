package needs

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// What each cloud's CLI prints when the identity is signed in and not
// allowed, and what it prints for the answers that are something else. The
// first line alone must tell: the CLI's stack readers keep only that.
func TestAccessDeniedIsTheCloudsRefusalAndNothingElse(t *testing.T) {
	for _, c := range []struct {
		cloud, output string
		want          bool
	}{
		{"aws", "An error occurred (AccessDeniedException) when calling the GetSecretValue operation: User: arn:aws:sts::123456789012:assumed-role/differently-ci-diff/GitHubActions is not authorized to perform: secretsmanager:GetSecretValue on resource: acme-prod-notes because no identity-based policy allows the secretsmanager:GetSecretValue action", true},
		{"aws", "An error occurred (AccessDeniedException) when calling the GetSecretValue operation: Access to KMS is not allowed", true},
		{"aws", "An error occurred (ResourceNotFoundException) when calling the GetSecretValue operation: Secrets Manager can't find the specified secret.", false},
		{"aws", "An error occurred (ExpiredTokenException) when calling the GetSecretValue operation: The security token included in the request is expired", false},
		{"aws", "Unable to locate credentials. You can configure credentials by running \"aws configure\".", false},
		{"aws", "An error occurred (ThrottlingException) when calling the GetSecretValue operation: Rate exceeded", false},
		{"gcp", "ERROR: (gcloud.secrets.versions.access) PERMISSION_DENIED: Permission 'secretmanager.versions.access' denied for resource 'projects/acme-prod/secrets/notes-notes-env-DATABASE_URL/versions/latest' (or it may not exist). This command is authenticated as dfy-ci-diff@acme-prod.iam.gserviceaccount.com", true},
		{"gcp", "ERROR: (gcloud.memorystore.instances.token-auth-users.auth-tokens.describe) PERMISSION_DENIED: Permission 'memorystore.tokenAuthTokens.get' denied on resource", true},
		{"gcp", "ERROR: (gcloud.secrets.versions.access) NOT_FOUND: Secret [projects/123456789012/secrets/notes] not found or has no versions.", false},
		{"gcp", "ERROR: (gcloud.secrets.versions.access) PERMISSION_DENIED: Secret Manager API has not been used in project 123456789012 before or it is disabled. [SERVICE_DISABLED]", false},
		{"gcp", "ERROR: (gcloud.secrets.versions.access) You do not currently have an active account selected.", false},
		{"azure", "(Forbidden) Caller is not authorized to perform action on resource.", true},
		{"azure", "(Forbidden) The user, group or application 'appid=1111;oid=2222;iss=https://sts.windows.net/3333/' does not have secrets get permission on key vault 'dfy-1a2b3c;location=westeurope'.", true},
		{"azure", "(AuthorizationFailed) The client '1111' with object id '2222' does not have authorization to perform action 'Microsoft.Cache/redisEnterprise/databases/listKeys/action' over scope '/subscriptions/sub-1'", true},
		{"azure", "(Forbidden) Client address is not authorized and caller is not a trusted service.", false},
		{"azure", "(Forbidden) Public network access is disabled and request is not from a trusted service nor via an approved private link.", false},
		{"azure", "(SecretNotFound) A secret with (name/id) notes-DATABASE-URL was not found in this key vault.", false},
		{"azure", "AADSTS70043: The refresh token has expired or is invalid due to sign-in frequency checks by conditional access.", false},
		{"other", "AccessDenied PERMISSION_DENIED Forbidden", false},
	} {
		if got := AccessDenied(c.cloud, c.output); got != c.want {
			t.Errorf("%s: denied = %v, want %v, for %q", c.cloud, got, c.want, c.output)
		}
	}
}

// A password the cloud refuses this identity is ErrSecretDenied, with the
// cloud's words kept; any other failure is not.
func TestASecretTheCloudRefusesIsErrSecretDenied(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, tool, fail, refusal, other string
		req                              Request
		ref                              string
	}{
		{"aws", "aws", "fail-secretsmanager-get-secret-value",
			"An error occurred (AccessDeniedException) when calling the GetSecretValue operation: User: arn:aws:sts::123456789012:assumed-role/ci/GitHubActions is not authorized to perform: secretsmanager:GetSecretValue",
			"An error occurred (ResourceNotFoundException) when calling the GetSecretValue operation: Secrets Manager can't find the specified secret.",
			request(), "aws-secretsmanager:arn:aws:secretsmanager:eu-west-1:123456789012:secret:rds!db-1#password"},
		{"gcp", "gcloud", "fail-secrets-versions-access",
			"ERROR: (gcloud.secrets.versions.access) PERMISSION_DENIED: Permission 'secretmanager.versions.access' denied for resource 'projects/p/secrets/s/versions/latest' (or it may not exist).",
			"ERROR: (gcloud.secrets.versions.access) NOT_FOUND: Secret [projects/1/secrets/s] not found or has no versions.",
			gcpRequest(), "gcp-secretmanager:projects/acme-prod-1234/secrets/acme-gcp-prod-openwork-database-password"},
		{"azure", "az", "fail-keyvault-secret-show",
			"(Forbidden) Caller is not authorized to perform action on resource.\nCaller: appid=1111\nAction: 'Microsoft.KeyVault/vaults/secrets/getSecret/action'\nAssignment: (not found)\nCode: Forbidden",
			"(SecretNotFound) A secret with (name/id) password was not found in this key vault.",
			azureRequest(), "azure-keyvault:dfy-abc/password"},
	} {
		dir := fake(t, c.tool)
		e := &Engine{CacheDir: t.TempDir()}
		put(t, dir, c.fail, c.refusal)
		_, err := e.Secret(ctx, c.req, c.ref)
		if !errors.Is(err, ErrSecretDenied) {
			t.Errorf("%s: a refused read gave %v, want ErrSecretDenied", c.name, err)
		} else if !strings.Contains(err.Error(), firstWords(c.refusal)) {
			t.Errorf("%s: the refusal lost the cloud's words: %v", c.name, err)
		}
		put(t, dir, c.fail, c.other)
		if _, err := e.Secret(ctx, c.req, c.ref); err == nil || errors.Is(err, ErrSecretDenied) {
			t.Errorf("%s: a secret that is not there gave %v", c.name, err)
		}
	}
}

func firstWords(s string) string {
	if len(s) > 40 {
		return s[:40]
	}
	return s
}
