package config

import "testing"

func TestWorkspaceS3Credentials(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg WorkspaceConfig
		ok  bool
	}{
		"amazon s3 with the credential chain": {WorkspaceConfig{Driver: "s3", Bucket: "team-workspaces", Prefix: "p", Region: "eu-west-1", AWSIdentity: "default"}, true},
		"amazon s3 with stored keys":          {WorkspaceConfig{Driver: "s3", Bucket: "team-workspaces", Prefix: "p", Region: "us-east-1", CredentialRef: "env:KEYS"}, true},
		"compatible service with keys":        {WorkspaceConfig{Driver: "s3", Endpoint: "https://minio.internal", Bucket: "ws", Prefix: "p", CredentialRef: "env:KEYS"}, true},
		"compatible service with the chain":   {WorkspaceConfig{Driver: "s3", Endpoint: "https://s3.us-east-1.amazonaws.com", Bucket: "ws", Prefix: "p", AWSIdentity: "default"}, true},
		"no credential at all":                {WorkspaceConfig{Driver: "s3", Bucket: "team-workspaces", Prefix: "p", Region: "us-east-1"}, false},
		"both credentials":                    {WorkspaceConfig{Driver: "s3", Bucket: "team-workspaces", Prefix: "p", Region: "us-east-1", CredentialRef: "env:KEYS", AWSIdentity: "default"}, false},
		"invalid reference with the chain":    {WorkspaceConfig{Driver: "s3", Bucket: "team-workspaces", Prefix: "p", Region: "us-east-1", CredentialRef: "KEYS", AWSIdentity: "default"}, false},
		"unknown aws identity":                {WorkspaceConfig{Driver: "s3", Bucket: "team-workspaces", Prefix: "p", Region: "us-east-1", AWSIdentity: "irsa"}, false},
		"amazon s3 without a region":          {WorkspaceConfig{Driver: "s3", Bucket: "team-workspaces", Prefix: "p", AWSIdentity: "default"}, false},
		"amazon s3 bucket with dots":          {WorkspaceConfig{Driver: "s3", Bucket: "team.workspaces", Prefix: "p", Region: "us-east-1", AWSIdentity: "default"}, false},
		"aws identity on azure":               {WorkspaceConfig{Driver: "azure", Endpoint: "https://acct.blob.core.windows.net", Bucket: "ws", Prefix: "p", AWSIdentity: "default"}, false},
		"aws identity on gcs":                 {WorkspaceConfig{Driver: "gcs", Bucket: "ws-bucket", Prefix: "p", Signer: "s@p.iam.gserviceaccount.com", AWSIdentity: "default"}, false},
		"azure identity on s3":                {WorkspaceConfig{Driver: "s3", Bucket: "team-workspaces", Prefix: "p", Region: "us-east-1", AWSIdentity: "default", AzureIdentity: "default"}, false},
	} {
		if err := tc.cfg.Validate(); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
