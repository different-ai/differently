package needs

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"
)

// anyOutputs holds every output key some database or cache recipe reads, so
// each recipe's connection can be made from it.
var anyOutputs = map[string]any{
	"host": "db.example.internal", "database": "openwork", "username": "differently", "region": "eu-west-1",
	"password_secret_arn": "arn:aws:secretsmanager:eu-west-1:123456789012:secret:rds!db-1",
	"password_secret":     "projects/acme-prod-1234/secrets/acme-password",
	"vault":               "dfy-0123", "secret": "password",
	"instance":       "projects/acme-prod-1234/locations/europe-west1/instances/acme-cache",
	"resource_group": "differently", "name": "acme-cache",
}

// Every connection a database or cache recipe hands out checks the
// server's certificate and its name, and says where the authorities to
// check it with are: a place FetchPublished allows, or the instance's own.
func TestEveryManagedConnectionChecksTheServer(t *testing.T) {
	seen := 0
	for _, r := range recipes {
		if r.need == ObjectStorage || r.connection == nil {
			continue
		}
		seen++
		c, err := r.connection(anyOutputs)
		if err != nil {
			t.Errorf("%s on %s: %v", r.need, r.cloud, err)
			continue
		}
		if err := c.CheckVerified(); err != nil {
			t.Errorf("%s on %s: %v", r.need, r.cloud, err)
		}
		for _, u := range c.CACertificateURLs {
			if !pinnedCA(u) {
				t.Errorf("%s on %s reads its authorities from %s, which is not pinned", r.need, r.cloud, u)
			}
		}
	}
	if seen != 9 {
		t.Errorf("checked %d database and cache recipes, want 9", seen)
	}
}

func TestAConnectionThatDoesNotCheckTheServerIsRefused(t *testing.T) {
	for _, c := range []Connection{
		{Host: "db", TLS: "required", CACertificateURLs: azureRoots},
		{Host: "db", TLS: "off"},
		{Host: "db", TLS: "verify-full"},
	} {
		if err := c.CheckVerified(); err == nil {
			t.Errorf("%+v was accepted", c)
		}
	}
	if err := (Connection{Bucket: "files", AccessKeyUser: "acme"}).CheckVerified(); err != nil {
		t.Errorf("a bucket: %v", err)
	}
}

func TestCertificateAuthoritiesAreReadOnlyFromPinnedPlaces(t *testing.T) {
	for _, u := range append(append(append(awsRDSBundle("eu-west-1"), gcpCloudSQLBundle("us-central1")...), azureRoots...), amazonTrustRoots...) {
		if !pinnedCA(u) {
			t.Errorf("%s is not pinned", u)
		}
	}
	for _, u := range []string{
		"http://truststore.pki.rds.amazonaws.com/eu-west-1/eu-west-1-bundle.pem",
		"https://truststore.pki.rds.amazonaws.com.example/eu-west-1/eu-west-1-bundle.pem",
		"https://truststore.pki.rds.amazonaws.com/../eu-west-1-bundle.pem",
		"https://storage.googleapis.com/another-bucket/ca.pem",
		"https://cacerts.digicert.com/DigiCertGlobalRootG2.crt.pem?x=1",
		"https://user@cacerts.digicert.com/DigiCertGlobalRootG2.crt.pem",
		"https://example.com/ca.pem",
	} {
		if pinnedCA(u) {
			t.Errorf("%s is pinned", u)
		}
	}
	if _, err := FetchPublished(context.Background(), "https://example.com/ca.pem"); err == nil || !strings.Contains(err.Error(), "not a place") {
		t.Errorf("an unpinned place was fetched: %v", err)
	}
	// A region's name is the only free part, and only a name gets in.
	if awsRDSBundle("eu-west-1/../x") != nil || gcpCloudSQLBundle("") != nil {
		t.Error("something that is not a region's name made a bundle's address")
	}
}

func TestAPublishedBundleHoldsAuthoritiesOnly(t *testing.T) {
	now := time.Now()
	valid := testCertificate(t, "Valid Root", true, now.Add(-time.Hour), now.Add(time.Hour))
	expired := testCertificate(t, "Expired Root", true, now.Add(-2*time.Hour), now.Add(-time.Hour))
	leaf := testCertificate(t, "db.example.internal", false, now.Add(-time.Hour), now.Add(time.Hour))
	asPEM := func(ders ...[]byte) []byte {
		var b []byte
		for _, d := range ders {
			b = append(b, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: d})...)
		}
		return b
	}

	got, err := authorities(asPEM(valid, expired), now)
	if err != nil || got != string(asPEM(valid)) {
		t.Errorf("a bundle with an expired authority: %q, %v", got, err)
	}
	// Microsoft publishes its root in DER.
	if got, err := authorities(valid, now); err != nil || got != string(asPEM(valid)) {
		t.Errorf("DER: %q, %v", got, err)
	}
	for name, b := range map[string][]byte{
		"a server certificate":  asPEM(valid, leaf),
		"only expired":          asPEM(expired),
		"not a certificate":     []byte("<html>moved</html>"),
		"nothing":               nil,
		"PEM of something else": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("x")}),
	} {
		if _, err := authorities(b, now); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func testCertificate(t *testing.T, name string, ca bool, from, until time.Time) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: from, NotAfter: until,
		BasicConstraintsValid: true, IsCA: ca,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// Every managed database and cache is protected against deletion in the
// small and production profiles, where the cloud offers it, and diff says
// so; the evaluation profile says it is not.
func TestDatabasesAndCachesAreProtectedByDefault(t *testing.T) {
	bases := map[string]Request{"aws": request(), "gcp": gcpRequest(), "azure": azureRequest()}
	for cloud, base := range bases {
		for _, need := range []Need{{Type: "mysql", Version: "8.4"}, {Type: "postgres", Version: "17"}, {Type: "redis", Version: "7"}} {
			for _, profile := range []string{ProfileEvaluation, ProfileSmall, ProfileProduction} {
				req := base
				req.Profile = profile
				req.Needs = map[string]Need{"data": {Type: need.Type, Version: need.Version, Provider: ProviderManaged}}
				res, err := (&Engine{}).Resolve(req)
				if err != nil {
					t.Fatalf("%s %s %s: %v", cloud, need.Type, profile, err)
				}
				got := res.Needs[0].Protection
				switch {
				case cloud == "aws" && need.Type == "redis":
					if got != "not protected against deletion: ElastiCache offers no deletion protection" {
						t.Errorf("ElastiCache %s: %q", profile, got)
					}
				case profile == ProfileEvaluation:
					if got != "not protected against deletion" {
						t.Errorf("%s %s %s: %q", cloud, need.Type, profile, got)
					}
				default:
					if !strings.HasPrefix(got, "protected against deletion by ") {
						t.Errorf("%s %s %s: %q", cloud, need.Type, profile, got)
					}
				}
			}
		}
	}
}

// The caches render their protection: Memorystore's own flag, and a lock on
// Azure Managed Redis.
func TestCachesRenderTheirProtection(t *testing.T) {
	for cloud, base := range map[string]Request{"gcp": gcpRequest(), "azure": azureRequest()} {
		for _, profile := range []string{ProfileEvaluation, ProfileProduction} {
			req := cache(base)
			req.Profile = profile
			req.Needs["cache"] = Need{Type: "redis", Version: "7", Provider: ProviderManaged}
			_, files, err := (&Engine{CacheDir: t.TempDir()}).Render(req)
			if err != nil {
				t.Fatal(err)
			}
			main := string(files[mainFile])
			on := profile == ProfileProduction
			switch cloud {
			case "gcp":
				want := "deletion_protection_enabled = false"
				if on {
					want = "deletion_protection_enabled = true"
				}
				if !strings.Contains(main, want) {
					t.Errorf("Memorystore %s lacks %q", profile, want)
				}
			case "azure":
				if strings.Contains(main, `lock_level = "CanNotDelete"`) != on {
					t.Errorf("Azure Managed Redis %s: lock is %v, want %v", profile, !on, on)
				}
			}
		}
	}
}

// Turning deletionProtection off is applied, since a person asked for it,
// and the plan says what it lifts. Turning it on says nothing of the kind.
func TestLiftingTheProtectionIsSaid(t *testing.T) {
	for _, tc := range []struct {
		name, plan string
		base       Request
		on, says   bool
	}{
		{"RDS off", `{"resource_changes":[{"address":"module.database.module.db_instance.aws_db_instance.this[0]","mode":"managed","type":"aws_db_instance","name":"this",
			"change":{"actions":["update"],"before":{"identifier":"acme","deletion_protection":true},"after":{"identifier":"acme","deletion_protection":false}}}]}`, request(), false, true},
		{"RDS on", `{"resource_changes":[{"address":"module.database.module.db_instance.aws_db_instance.this[0]","mode":"managed","type":"aws_db_instance","name":"this",
			"change":{"actions":["update"],"before":{"identifier":"acme","deletion_protection":false},"after":{"identifier":"acme","deletion_protection":true}}}]}`, request(), true, false},
		{"Azure lock", `{"resource_changes":[{"address":"module.database.azurerm_management_lock.this[0]","mode":"managed","type":"azurerm_management_lock","name":"this",
			"change":{"actions":["delete"],"before":{"name":"lock"},"after":null}}]}`, azureRequest(), false, true},
	} {
		req := tc.base
		req.Needs = map[string]Need{"database": {Type: "mysql", Version: "8.4", Provider: ProviderManaged, Overrides: map[string]any{"deletionProtection": tc.on}}}
		res, err := (&Engine{}).Resolve(req)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := parsePlan([]byte(tc.plan), req, res)
		if err != nil {
			t.Fatal(err)
		}
		said := strings.Contains(strings.Join(plan.Irreversible, "\n"), "lifts the protection against deletion of the database")
		if said != tc.says {
			t.Errorf("%s: said %v, want %v: %q", tc.name, said, tc.says, plan.Irreversible)
		}
	}
}

// With a subnet delegated to MySQL, the Azure server joins the virtual
// network there, with a DNS zone of its own linked to the network, and has
// no private endpoint. A subnet delegated to anything else is refused.
func TestAzureMySQLJoinsADelegatedSubnet(t *testing.T) {
	req := azureDelegated()
	_, main := rendered(t, req, "mysql-azure-delegated")
	has(t, main,
		`delegated_subnet_id = "`+req.Network.DelegatedSubnets[azureMySQLDelegation]+`"`,
		`private_dns_zone_id = azurerm_private_dns_zone.database.id`,
		`.private.mysql.database.azure.com"`,
		`virtual_network_id = "`+req.Network.ID+`"`,
		`depends_on = [azurerm_key_vault_secret.database, azurerm_private_dns_zone_virtual_network_link.database]`,
	)
	if strings.Contains(main, "private_endpoints") || strings.Contains(main, azureMySQLZone) {
		t.Errorf("a server in a delegated subnet has a private endpoint:\n%s", main)
	}

	req.Network.DelegatedSubnets = map[string]string{"Microsoft.App/environments": req.Network.PrivateSubnets[0]}
	if _, err := (&Engine{}).Resolve(req); err == nil {
		t.Error("a subnet delegated to another service was accepted")
	}
}

func azureDelegated() Request {
	req := azureRequest()
	req.Network.DelegatedSubnets = map[string]string{azureMySQLDelegation: req.Network.ID + "/subnets/mysql"}
	return req
}
