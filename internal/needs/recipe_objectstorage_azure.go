package needs

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/different-ai/differently/internal/buckets"
)

// Object storage on Azure: a storage account with one container, reached
// as the stack identity and never with an account key.
//
// Azure Blob Storage does not speak the S3 protocol (Microsoft Learn, read
// 2026-12-07: the Blob Storage introduction, the storage account
// feature-support tables, the SFTP and NFS 3.0 pages, "Compare storage
// services on Azure and AWS" and the guide to migrating storage from AWS
// document Blob Storage's own REST API, SFTP and NFS 3.0, and no S3
// endpoint or gateway). Decided on 2026-12-02: an S3 gateway, Versity
// Gateway (the server the evaluation container already is), that
// Differently runs beside the stack: S3 towards the application, Azure Blob
// towards the account as the stack identity, reachable from inside only,
// keeping no data of its own (Gateway). An application whose need lists
// azure-blob in its api, and that takes the stack identity itself, is
// given the account and container instead, and no gateway runs.
//
// The account takes no shared key (shared_access_key_enabled off) and has
// no public address: it is reached through a private endpoint in the
// target's network. So Terraform reaches only Azure Resource Manager for it
// (the provider's storage data_plane_available off), which also makes the
// container through Resource Manager.
//
// The AWS recipe's settings mean, here:
//   - backupDays is blob soft delete, container soft delete and blob
//     versioning: a deleted or overwritten blob, and a deleted container,
//     can be restored for that many days (1 to 365; 0 keeps nothing).
//   - deletionProtection is a CanNotDelete lock on the account.
//
// The stack identity gets Storage Blob Data Contributor on this container
// only, as the server's workspace storage does. Versity Gateway started
// without a metadata container touches only the bucket it is asked for,
// which is this container (read in its v1.11.0 source); a copy it cannot
// sign falls back to reading and writing the object.
//
// Reviewed 2026-12-07 against Microsoft Learn (storage account overview and
// naming, Prevent Shared Key authorization, private endpoints for Azure
// Storage, soft delete for blobs and containers, blob versioning, built-in
// roles for Storage) and hashicorp/azurerm 4.x. Not applied on a real
// account.

const (
	// azureBlobZone is the private DNS zone of a storage account's blob
	// endpoint reached through a private endpoint.
	azureBlobZone = "privatelink.blob.core.windows.net"

	// azureBlobRole lets an identity read, write and delete the blobs of
	// the containers it is given on, and the containers' own settings.
	azureBlobRole = "Storage Blob Data Contributor"

	// azureSoftDeleteMax is the most days blob and container soft delete
	// keep what was deleted.
	azureSoftDeleteMax = 365

	// azureStorageAccountLimit is how long a storage account's name may be:
	// 3 to 24 lower-case letters and digits, unique across Azure.
	azureStorageAccountLimit = 24
)

func init() {
	register(&recipe{
		need:        ObjectStorage,
		cloud:       "azure",
		versions:    []string{""},
		grantsStack: true,
		product:     "Azure Blob Storage",
		reason:      "Azure's own object storage. It does not speak S3, so Differently runs an S3 gateway beside the stack that reaches the storage account as the stack identity; an application that speaks Azure Blob Storage itself is given the account instead.",
		profiles: map[string]map[string]any{
			ProfileEvaluation: {"backupDays": 0, "deletionProtection": false, "zoneRedundant": false},
			ProfileSmall:      {"backupDays": buckets.DefaultRecoveryDays, "deletionProtection": true, "zoneRedundant": false},
			ProfileProduction: {"backupDays": 30, "deletionProtection": true, "zoneRedundant": true},
		},
		overrides: []Override{
			{Name: "backupDays", Kind: KindInteger, Min: 0, Max: azureSoftDeleteMax, Help: "How many days a deleted or overwritten blob, and a deleted container, can still be restored (soft delete and versioning): 0 to 365. 0 keeps nothing.", Change: EffectOnline},
			{Name: "deletionProtection", Kind: KindBoolean, Help: "A lock that refuses to delete the storage account until this is turned off.", Change: EffectOnline},
			{Name: "zoneRedundant", Kind: KindBoolean, Help: "Keep the three copies in three of the region's zones (ZRS) and not in one datacenter (LRS). About a quarter more.", Change: EffectReplace},
		},
		fixed: []Fixed{
			{"Network", "Public access off; a private endpoint in the target's network.", "The files are reached from inside the stack's network only."},
			{"Encryption", "At rest with Microsoft's key. HTTPS only, TLS 1.2 or later.", "Unencrypted connections are refused."},
			{"Access", "The stack identity, with Storage Blob Data Contributor on this container only. Shared Key authorization is off: the account has no key that works.", "No key to leak, rotate or keep; nothing else reaches the files."},
			{"S3", "Versity Gateway beside the stack, signing in to the account as the stack identity, reachable from the stack only, with an access key generated once and kept in the stack's Secret. Not run when the application takes Azure Blob Storage itself.", "An application that speaks only S3 works unchanged."},
			{"Old versions", "Blob versioning, and soft delete of blobs and containers, for backupDays.", "An overwritten or deleted file, or the container, can be restored."},
			{"Uploads", "Blocks uploaded and never committed are discarded by Azure after 7 days.", "The same as removing unfinished multipart uploads on S3."},
			{"Location", "One region, the target's; StorageV2, Standard, Hot.", "Beside the stack that reads it."},
		},
		check: func(v values, at string) error {
			if days := v.num("backupDays"); days < 0 || days > azureSoftDeleteMax {
				return refuse("Use 0 to 365.", "%s.backupDays: Azure keeps deleted blobs for 1 to %d days, or not at all.", at, azureSoftDeleteMax)
			}
			return nil
		},
		summary: func(v values, _ string) string {
			parts := []string{"Azure Blob Storage container, private, encrypted"}
			if days := v.num("backupDays"); days > 0 {
				parts = append(parts, fmt.Sprintf("deleted and old versions kept %d days", days))
			} else {
				parts = append(parts, "no soft delete")
			}
			if v.on("zoneRedundant") {
				parts = append(parts, "zone-redundant")
			}
			return strings.Join(parts, ", ") + ", reached as the stack identity"
		},
		name: azureStorageAccountName,
		creates: func(name string) []Resource {
			return []Resource{
				{Type: "azurerm_storage_account", Name: name, Billed: true},
				{Type: "azurerm_storage_container", Name: name},
				{Type: "azurerm_private_endpoint", Name: name, Billed: true},
				{Type: "azurerm_private_dns_zone", Name: azureBlobZone, Billed: true},
				{Type: "azurerm_role_assignment", Name: azureBlobRole + " for the stack identity"},
				{Type: "azurerm_management_lock", Name: "a lock against deletion, with deletionProtection"},
			}
		},
		primaryType: "azurerm_storage_account",
		effects: map[string]Effect{
			"blob_properties":          EffectOnline,
			"account_replication_type": EffectReplace,
		},
		irreversible: []string{
			"A storage account's name is taken worldwide and cannot be changed; its region is set when it is created.",
			"Changing zoneRedundant may replace the storage account with a new, empty one: Differently does not move the files.",
			"Removing the stack deletes the storage account and every file in it, once deletionProtection is off. Soft delete does not outlive the account.",
		},
		providers:     map[string]providerPin{"azurerm": {"hashicorp/azurerm", azurermProvider}},
		registrations: []string{"Microsoft.Storage", "Microsoft.Network"},
		render:        renderObjectStorageAzure,
		// No key: the gateway and the application reach the account as the
		// stack identity, so the updater has nothing to read or check.
		updater: func(renderContext) *grant {
			return &grant{does: "nothing: the files are reached as the stack identity, with no key to read or check", azure: []azureGrant{}}
		},
		connection: func(out map[string]any) (Connection, error) {
			account, _ := out["account"].(string)
			container, _ := out["container"].(string)
			accountURL, _ := out["account_url"].(string)
			if account == "" || container == "" || accountURL == "" {
				return Connection{}, fmt.Errorf("the storage account, its container or its address is missing from the outputs")
			}
			return Connection{Bucket: container, Account: account, AccountURL: accountURL}, nil
		},
		restore:    "With backupDays above 0, a deleted blob is restored with `az storage blob undelete`, an overwritten one from its previous version, and a deleted container with `az storage container restore`, for that many days. A deleted storage account can sometimes be recovered within 14 days from the Azure portal.",
		protection: "a CanNotDelete lock",
	})
}

// azureStorageAccountName is the storage account of a role: up to twelve
// letters and digits of the stack and the need, so a person can tell it,
// and the rest of the 24 characters from a hash of where it belongs, since
// the name is unique across Azure.
func azureStorageAccountName(req Request, role string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(req.Stack + role) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	base := b.String()
	if len(base) > 12 {
		base = base[:12]
	}
	sum := sha256.Sum256([]byte(req.Installation + "/" + req.Target.Name + "/" + req.Target.Account + "/" + req.Stack + "/" + role))
	return base + hex.EncodeToString(sum[:])[:azureStorageAccountLimit-len(base)]
}

// azureContainerName is the container of a role: 3 to 63 lower-case
// letters, digits and single hyphens, the names S3 also takes for a
// bucket, so the gateway serves it under the same name.
func azureContainerName(role string) string {
	var b strings.Builder
	hyphen := true
	for _, r := range strings.ToLower(role) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			hyphen = false
		case !hyphen:
			b.WriteRune('-')
			hyphen = true
		}
	}
	name := strings.Trim(b.String(), "-")
	if len(name) < 3 {
		name += "-files"
		name = strings.TrimLeft(name, "-")
	}
	return shorten(name, 63)
}

func renderObjectStorageAzure(w *hcl, c renderContext) {
	v := values(c.need.Values)
	group, location := c.req.Target.ResourceGroup, c.req.Target.Location
	account := "azurerm_storage_account." + c.role
	container := "azurerm_storage_container." + c.role
	id, _ := stackIdentity(c.req)
	// A resource group holds one zone of a name: the stack's buckets share
	// the target's, or else the one the first of them makes.
	zone := quote(c.req.Network.PrivateDNSZones[azureBlobZone])
	switch {
	case c.req.Network.PrivateDNSZones[azureBlobZone] != "":
	case len(c.kin) > 0 && c.kin[0] != c.role:
		zone = "azurerm_private_dns_zone." + c.kin[0] + ".id"
	default:
		zone = renderAzureZone(w, c, azureBlobZone)
	}
	replication := "LRS"
	if v.on("zoneRedundant") {
		replication = "ZRS"
	}

	w.open(fmt.Sprintf("resource \"azurerm_storage_account\" %q", c.role))
	w.attr("name", c.name)
	w.attr("resource_group_name", group)
	w.attr("location", location)
	w.attr("account_kind", "StorageV2")
	w.attr("account_tier", "Standard")
	w.attr("account_replication_type", replication)
	w.attr("access_tier", "Hot")
	w.attr("tags", labels(c.req))
	w.blank()
	w.attr("min_tls_version", "TLS1_2")
	w.attr("https_traffic_only_enabled", true)
	w.comment("No key works: everything signs in through Entra ID, as the stack identity.")
	w.attr("shared_access_key_enabled", false)
	w.attr("default_to_oauth_authentication", true)
	w.attr("allow_nested_items_to_be_public", false)
	w.comment("Reached through the private endpoint below, from the target's network only.")
	w.attr("public_network_access_enabled", false)
	w.blank()
	w.open("blob_properties")
	days := v.num("backupDays")
	w.comment("Overwritten blobs keep their previous versions while soft delete keeps deleted ones.")
	w.attr("versioning_enabled", days > 0)
	if days > 0 {
		w.open("delete_retention_policy")
		w.attr("days", days)
		w.close()
		w.open("container_delete_retention_policy")
		w.attr("days", days)
		w.close()
	}
	w.close()
	w.close()
	w.blank()

	w.open(fmt.Sprintf("resource \"azurerm_storage_container\" %q", c.role))
	w.attr("name", azureContainerName(c.role))
	w.comment("Made through Azure Resource Manager: the account has no public address and takes no key.")
	w.attr("storage_account_id", expr(account+".id"))
	w.attr("container_access_type", "private")
	w.close()
	w.blank()

	w.comment("This container only, to the stack identity.")
	w.open(fmt.Sprintf("resource \"azurerm_role_assignment\" %q", c.role))
	w.attr("scope", expr(container+".id"))
	w.attr("role_definition_name", azureBlobRole)
	w.attr("principal_id", expr(id.principal()))
	w.attr("principal_type", "ServicePrincipal")
	w.close()
	w.blank()

	w.comment("The endpoint in the target's network through which the account is reached.")
	w.open(fmt.Sprintf("resource \"azurerm_private_endpoint\" %q", c.role))
	w.attr("name", c.name)
	w.attr("location", location)
	w.attr("resource_group_name", group)
	w.attr("subnet_id", c.req.Network.PrivateSubnets[0])
	w.attr("tags", labels(c.req))
	w.blank()
	w.open("private_service_connection")
	w.attr("name", c.name)
	w.attr("private_connection_resource_id", expr(account+".id"))
	w.attr("subresource_names", []string{"blob"})
	w.attr("is_manual_connection", false)
	w.close()
	w.open("private_dns_zone_group")
	w.attr("name", "default")
	w.attr("private_dns_zone_ids", []expr{expr(zone)})
	w.close()
	w.close()
	w.blank()

	if v.on("deletionProtection") {
		w.comment("Azure refuses to delete the storage account, or its resource group, while the lock is there.")
		w.open(fmt.Sprintf("resource \"azurerm_management_lock\" %q", c.role))
		w.attr("name", c.name+"-protection")
		w.attr("scope", expr(account+".id"))
		w.attr("lock_level", "CanNotDelete")
		w.attr("notes", "Turn off deletionProtection in the stack's needs to lift it.")
		w.close()
		w.blank()
	}

	w.open(fmt.Sprintf("output %q", c.role))
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  account     = " + account + ".name\n")
	w.raw(w.indent() + "  container   = " + container + ".name\n")
	w.raw(w.indent() + "  account_url = " + account + ".primary_blob_endpoint\n")
	w.raw(w.indent() + "}\n")
	w.close()
}
