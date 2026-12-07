package needs

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Every connection a managed database or cache hands the application checks
// the server's certificate and its name (Connection.TLS is verify-full), so
// the application needs the authorities that sign those certificates. Each
// recipe says where its authorities are: a bundle the cloud publishes
// (Connection.CACertificateURLs), fetched from a host pinned below, or one
// the cloud keeps for the one instance (Connection.CACertificateRef), read
// with the cloud's CLI. Certificate authorities are public, not secrets.
//
// Where each cloud documents its authorities, reviewed 2026-12-07:
//
//   - Amazon RDS: the bundle of the database's region.
//     https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/UsingWithRDS.SSL.html
//   - Amazon ElastiCache: certificates from AWS Certificate Manager, which
//     chain to the Amazon Trust Services roots.
//     https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/in-transit-encryption.html
//     https://www.amazontrust.com/repository/
//   - Cloud SQL with the shared certificate authority (GOOGLE_MANAGED_CAS_CA):
//     the bundle of the instance's region.
//     https://cloud.google.com/sql/docs/postgres/authorize-ssl
//     https://cloud.google.com/sql/docs/mysql/authorize-ssl
//   - Memorystore for Valkey: the authority of the one instance, read with
//     `gcloud memorystore instances get-certificate-authority`.
//     https://cloud.google.com/memorystore/docs/valkey/manage-in-transit-encryption
//   - Azure Database for MySQL and for PostgreSQL: DigiCert Global Root G2,
//     Microsoft RSA Root Certificate Authority 2017 and DigiCert Global Root CA.
//     https://learn.microsoft.com/en-us/azure/mysql/flexible-server/how-to-connect-tls-ssl
//     https://learn.microsoft.com/en-us/azure/postgresql/flexible-server/concepts-networking-ssl-tls
//   - Azure Managed Redis: its documentation names no root; the same three,
//     which Azure's own list of authorities holds.
//     https://learn.microsoft.com/en-us/security/fundamentals/azure-certificate-authority-details

// publishedCAHosts are the only places a certificate authority bundle is
// fetched from: the cloud's own, or the authority's own.
var publishedCAHosts = []string{
	"https://truststore.pki.rds.amazonaws.com/",
	"https://www.amazontrust.com/repository/",
	"https://storage.googleapis.com/cloudsql-ca-bundles/",
	"https://cacerts.digicert.com/",
	"https://www.microsoft.com/pkiops/certs/",
}

// awsRDSBundle is the bundle of an RDS region's authorities, or none for
// something that is not a region's name.
func awsRDSBundle(region string) []string {
	if !regionName.MatchString(region) {
		return nil
	}
	return []string{"https://truststore.pki.rds.amazonaws.com/" + region + "/" + region + "-bundle.pem"}
}

// regionName is the shape of a region's name on every cloud.
var regionName = regexp.MustCompile(`^[a-z]+[a-z0-9-]*[a-z0-9]$`)

// amazonTrustRoots are the roots AWS Certificate Manager's certificates
// chain to.
var amazonTrustRoots = []string{
	"https://www.amazontrust.com/repository/AmazonRootCA1.pem",
	"https://www.amazontrust.com/repository/AmazonRootCA2.pem",
	"https://www.amazontrust.com/repository/AmazonRootCA3.pem",
	"https://www.amazontrust.com/repository/AmazonRootCA4.pem",
	"https://www.amazontrust.com/repository/SFSRootCAG2.pem",
}

// gcpCloudSQLBundle is the bundle of the shared authority of a Cloud SQL
// region.
func gcpCloudSQLBundle(region string) []string {
	if !regionName.MatchString(region) {
		return nil
	}
	return []string{"https://storage.googleapis.com/cloudsql-ca-bundles/" + region + ".pem"}
}

// azureRoots are the roots Azure Database and Azure Managed Redis
// certificates chain to.
var azureRoots = []string{
	"https://cacerts.digicert.com/DigiCertGlobalRootG2.crt.pem",
	"https://www.microsoft.com/pkiops/certs/Microsoft%20RSA%20Root%20Certificate%20Authority%202017.crt",
	"https://cacerts.digicert.com/DigiCertGlobalRootCA.crt.pem",
}

// FetchPublished reads a certificate authority bundle a cloud publishes and
// returns it as PEM. It refuses a place not pinned above, an answer that is
// not certificates, and a certificate that is not an authority. An
// authority that has expired is left out; one that is still valid must be
// left.
func FetchPublished(ctx context.Context, address string) (string, error) {
	if !pinnedCA(address) {
		return "", fmt.Errorf("%s is not a place certificate authorities are read from", address)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %s", address, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	bundle, err := authorities(b, time.Now())
	if err != nil {
		return "", fmt.Errorf("%s: %w", address, err)
	}
	return bundle, nil
}

// pinnedCA reports whether an address is under one of publishedCAHosts.
func pinnedCA(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || strings.Contains(u.Path, "..") {
		return false
	}
	for _, p := range publishedCAHosts {
		if strings.HasPrefix(address, p) {
			return true
		}
	}
	return false
}

// authorities reads certificates in PEM, or one in DER, and returns the
// authorities still valid at now as PEM.
func authorities(b []byte, now time.Time) (string, error) {
	var ders [][]byte
	if bytes.Contains(b, []byte("-----BEGIN")) {
		rest := b
		for {
			var block *pem.Block
			block, rest = pem.Decode(rest)
			if block == nil {
				break
			}
			if block.Type == "CERTIFICATE" {
				ders = append(ders, block.Bytes)
			}
		}
	} else if len(b) > 0 {
		ders = append(ders, b)
	}
	if len(ders) == 0 {
		return "", fmt.Errorf("the answer holds no certificate")
	}
	var out bytes.Buffer
	for _, der := range ders {
		c, err := x509.ParseCertificate(der)
		if err != nil {
			return "", fmt.Errorf("the answer holds something that is not a certificate: %w", err)
		}
		if !c.IsCA {
			return "", fmt.Errorf("%q is not a certificate authority", c.Subject.CommonName)
		}
		if now.After(c.NotAfter) || now.Before(c.NotBefore) {
			continue
		}
		_ = pem.Encode(&out, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	}
	if out.Len() == 0 {
		return "", fmt.Errorf("every certificate authority in the answer has expired")
	}
	return out.String(), nil
}

// HasCA reports whether a connection says where the authorities that sign
// its server's certificate are.
func (c Connection) HasCA() bool {
	return len(c.CACertificateURLs) > 0 || c.CACertificateRef != ""
}

// CheckVerified refuses a database or cache connection that would not check
// the server's certificate and its name, or that says nothing of the
// authorities to check it with. A recipe that hands one out is a bug; the
// stack is not deployed with it.
func (c Connection) CheckVerified() error {
	if c.AccessKeyUser != "" || c.Bucket != "" {
		return nil // an object storage need: the S3 API's own HTTPS
	}
	if c.TLS != "verify-full" {
		return fmt.Errorf("its connection does not check the server's certificate (TLS %q, not verify-full)", c.TLS)
	}
	if !c.HasCA() {
		return fmt.Errorf("its connection names no certificate authority to check the server with")
	}
	return nil
}
