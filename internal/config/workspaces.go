package config

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// WorkspaceConfig selects where workspace state and content are stored.
// RelayPools transfer files through the control plane's existing backend adapters.
type WorkspaceConfig struct {
	Driver            string   `json:"driver,omitempty"`
	Endpoint          string   `json:"endpoint,omitempty"`
	Bucket            string   `json:"bucket"`
	Prefix            string   `json:"prefix"`
	Region            string   `json:"region,omitempty"`
	CredentialRef     string   `json:"credentialRef,omitempty"`
	AzureIdentity     string   `json:"azureIdentity,omitempty"`
	AWSIdentity       string   `json:"awsIdentity,omitempty"`
	Signer            string   `json:"signer,omitempty"`
	RelayPools        []string `json:"relayPools,omitempty"`
	AllowInsecureHTTP bool     `json:"allowInsecureHTTP,omitempty"`
}

var (
	azureBlobHost  = regexp.MustCompile(`^[a-z0-9]{3,24}\.(blob\.core\.(windows\.net|usgovcloudapi\.net|chinacloudapi\.cn)|z[0-9]+\.blob\.storage\.azure\.net)$`)
	azureContainer = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
	gcsBucket      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,220}[a-z0-9]$`)
	gcsSigner      = regexp.MustCompile(`^[a-z0-9-]+@([a-z0-9-]+\.iam|developer)\.gserviceaccount\.com$`)
	awsBucket      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
	awsRegion      = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$`)
)

func (w WorkspaceConfig) Validate() error {
	validSegment := func(s string) bool {
		return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\ \t\r\n")
	}
	if !validSegment(w.Bucket) || !validSegment(w.Prefix) {
		return errors.New("workspaces needs a bucket or container and a single nonempty prefix")
	}
	if w.Driver == "gcs" {
		if !gcsBucket.MatchString(w.Bucket) || !gcsSigner.MatchString(w.Signer) {
			return errors.New("workspaces on GCS need a bucket name and a signing service account email")
		}
		if w.Endpoint != "" || w.CredentialRef != "" || w.AzureIdentity != "" || w.AWSIdentity != "" || w.AllowInsecureHTTP {
			return errors.New("workspaces on GCS use Application Default Credentials and the Google Cloud endpoints")
		}
		return nil
	}
	if w.AWSIdentity != "" && (w.AWSIdentity != "default" || (w.Driver != "" && w.Driver != "s3")) {
		return errors.New("workspaces.awsIdentity is default, for S3 with the AWS credential chain")
	}
	if (w.Driver == "" || w.Driver == "s3") && w.Endpoint == "" {
		// Amazon S3 itself: the region selects the endpoint.
		if !awsRegion.MatchString(w.Region) || !awsBucket.MatchString(w.Bucket) {
			return errors.New("workspaces on Amazon S3 need a region and a bucket name of lowercase letters, digits and hyphens; set endpoint for other S3-compatible services")
		}
		return w.validateS3Credentials()
	}
	u, err := url.Parse(w.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("workspaces.endpoint must be a storage service origin")
	}
	switch w.Driver {
	case "", "s3":
		if u.Scheme != "https" && !(u.Scheme == "http" && (w.AllowInsecureHTTP || u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost")) {
			return errors.New("workspaces.endpoint must use HTTPS or explicitly enabled HTTP on a private network")
		}
		if err := w.validateS3Credentials(); err != nil {
			return err
		}
	case "azure":
		if u.Scheme != "https" || u.Port() != "" || !azureBlobHost.MatchString(u.Hostname()) {
			return errors.New("workspaces.endpoint must be an Azure Blob Storage HTTPS origin")
		}
		if !azureContainer.MatchString(w.Bucket) || strings.Contains(w.Bucket, "--") {
			return errors.New("workspaces on Azure need a valid blob container name")
		}
		if w.CredentialRef != "" || w.Signer != "" || w.AWSIdentity != "" || w.AllowInsecureHTTP || (w.AzureIdentity != "" && w.AzureIdentity != "workload" && w.AzureIdentity != "default") {
			return errors.New("workspaces on Azure use azureIdentity workload or default for Entra authentication")
		}
	default:
		return errors.New("workspaces.driver must be azure, gcs or s3")
	}
	return nil
}

// validateS3Credentials needs exactly one of a stored key pair and the AWS
// credential chain, so a missing reference never falls back to ambient access.
func (w WorkspaceConfig) validateS3Credentials() error {
	if w.AzureIdentity != "" || w.Signer != "" {
		return errors.New("workspaces on S3 take credentialRef or awsIdentity, not Azure or Google identities")
	}
	hasRef := ParseCredentialRef(w.CredentialRef).String() != ""
	if hasRef == (w.AWSIdentity == "default") || (w.CredentialRef != "" && !hasRef) {
		return errors.New("workspaces on S3 need an env:, file: or secret: credentialRef, or awsIdentity default")
	}
	return nil
}
