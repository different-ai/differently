package needs

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// Redis on Azure: Azure Managed Redis, Balanced tier, written as resources
// of the azapi provider.
//
// Reviewed 2026-12-02 against Microsoft Learn. Azure Managed Redis is the
// service Microsoft recommends: every tier of Azure Cache for Redis has a
// retirement date (Enterprise on 31 March 2027, the others on 30 September
// 2028) and new caches of it are already refused. Not applied on a real
// account yet.
//
// Why azapi and not `azurerm_managed_redis`: an application connects with an
// access key, and that resource exports both keys as attributes, which
// Terraform keeps in state. The azapi resource exports only what it is asked
// for, so the keys are in no plan and no state; they are read with `az`
// when the stack's Secret is written. The Azure Verified Module cannot turn
// access keys on.
//
// The database has no clustering (`NoCluster`): one endpoint, and commands
// over several keys work as on a single server. `EnterpriseCluster` also
// gives one endpoint and refuses such commands across its shards. NoCluster
// stops at 25 GB, above every size offered here, and cannot be changed
// without a new, empty database.
//
// Unverified, each needing a first real run: that the certificate chains to
// a public root (Microsoft's examples connect with no CA file); that
// `az redisenterprise database list-keys`, a preview command, prints
// `primaryKey`; and the memory of Balanced_B10, which was not read on the
// pricing page.

const (
	azapiProvider       = "~> 2.12"
	azureRedisAPI       = "2025-07-01"
	azureRedisZone      = "privatelink.redis.azure.net"
	azureRedisPort      = 10000
	azureRedisKeyPrefix = "azure-managed-redis:"
)

var redisAzureClasses = map[string]string{
	"small":  "Balanced_B1",  // 1 GB
	"medium": "Balanced_B5",  // 6 GB
	"large":  "Balanced_B10", // about 12 GB
}

func init() {
	register(&recipe{
		need:     "redis",
		cloud:    "azure",
		versions: []string{"7", "7.2"},
		product:  "Azure Managed Redis",
		reason:   "The Redis service Microsoft recommends: Azure Cache for Redis is being retired and accepts no new caches.",
		profiles: map[string]map[string]any{
			ProfileEvaluation: {"size": "small", "highAvailability": false, "deletionProtection": false},
			ProfileSmall:      {"size": "small", "highAvailability": false, "deletionProtection": true},
			ProfileProduction: {"size": "medium", "highAvailability": true, "deletionProtection": true},
		},
		overrides: []Override{
			{Name: "size", Kind: KindEnum, Values: []string{"small", "medium", "large"}, Classes: redisAzureClasses, Help: "Memory of the cache server.", Change: EffectRestart},
			{Name: "highAvailability", Kind: KindBoolean, Help: "A second node, in another zone where the region has them, that takes over when the first fails. Twice the price. It can be turned on later and never off.", Change: EffectOnline},
			{Name: "deletionProtection", Kind: KindBoolean, Help: "A lock that refuses to delete the cache until this is turned off.", Change: EffectOnline},
		},
		fixed: []Fixed{
			{"Network", "Public access off; a private endpoint in the cluster's virtual network, port 10000.", "A cache with a public address can be reached by anyone who learns its key."},
			{"Encryption", "At rest with Microsoft's key. TLS 1.2 or later required.", "Unencrypted connections are refused."},
			{"Access", "An access key Azure generates.", "The key is never in the setup file, in a plan or in Terraform's state. Signing in through Entra needs a client written for it."},
			{"Shape", "One database with no clustering.", "Clustering needs an application written for it, and it cannot be changed later."},
			{"Eviction", "The least recently used keys that have an expiry are dropped when memory is full.", "The same as the Redis recipe on AWS."},
			{"Backups", "None.", "Azure Managed Redis has no scheduled backup; a cache holds what can be refilled."},
			{"Maintenance", "When Azure chooses.", "A window of one's own is a preview feature."},
		},
		primaryType: "azapi_resource",
		effects: map[string]Effect{
			// The size and availability are inside; the plan cannot tell
			// them apart. Scaling is online with brief interruptions
			// (https://learn.microsoft.com/azure/redis/how-to-scale), so
			// it counts as a restart.
			"body": EffectRestart,
		},
		irreversible: []string{
			"The shape without clustering is set when the cache is created.",
			"High availability can be turned on later and not off: turning it off replaces the cache with a new, empty one.",
			"Differently never deletes the cache. Deleting it by hand loses what is in it.",
		},
		summary: func(v values, version string) string {
			parts := []string{"Azure Managed Redis", redisAzureClasses[v.str("size")]}
			if v.on("highAvailability") {
				parts = append(parts, "two nodes")
			} else {
				parts = append(parts, "one node")
			}
			return strings.Join(parts, ", ") + ", no backups"
		},
		// A cache's name is part of its address and is unique in a region:
		// the shared name plus six digits of the subscription's hash, within
		// the 44 characters that fit every region.
		name: func(req Request, role string) string {
			sum := sha256.Sum256([]byte(req.Target.Account))
			return nameWithin(req, role, 37) + "-" + hex.EncodeToString(sum[:])[:6]
		},
		creates: func(name string) []Resource {
			return []Resource{
				{Type: "azapi_resource", Name: name, Billed: true},
				{Type: "azapi_resource", Name: name + "/default"},
				{Type: "azurerm_private_endpoint", Name: name, Billed: true},
				{Type: "azurerm_private_dns_zone", Name: azureRedisZone, Billed: true},
				{Type: "azurerm_management_lock", Name: "a lock against deletion, with deletionProtection"},
			}
		},
		providers: map[string]providerPin{
			"azapi":   {"Azure/azapi", azapiProvider},
			"azurerm": {"hashicorp/azurerm", azurermProvider},
		},
		registrations: []string{"Microsoft.Cache", "Microsoft.Network"},
		render:        renderRedisAzure,
		updater:       managedRedisGrant,
		connection: func(out map[string]any) (Connection, error) {
			host, _ := out["host"].(string)
			group, _ := out["resource_group"].(string)
			name, _ := out["name"].(string)
			if host == "" || group == "" || name == "" {
				return Connection{}, fmt.Errorf("the cache's address or its name is missing from the outputs")
			}
			return Connection{
				// No user name: an access key is the password of the default user.
				Host: host, Port: azureRedisPort,
				Password: azureRedisKeyPrefix + group + "/" + name,
				Scheme:   "rediss",
				// Azure's documentation for the cache names no root; these are
				// the roots of Azure's own list of authorities.
				TLS:               "verify-full",
				CACertificateURLs: azureRoots,
			}, nil
		},
		restore:    "A cache holds nothing that cannot be refilled. Azure Managed Redis has no scheduled backup; `az redisenterprise database export` writes one to blob storage by hand.",
		protection: "a CanNotDelete lock",
	})
}

func renderRedisAzure(w *hcl, c renderContext) {
	v := values(c.need.Values)
	group, location := c.req.Target.ResourceGroup, c.req.Target.Location
	availability := "Disabled"
	if v.on("highAvailability") {
		availability = "Enabled"
	}
	zone := renderAzureZone(w, c, azureRedisZone)
	database := c.role + "_database"

	w.open(fmt.Sprintf("resource \"azapi_resource\" %q", c.role))
	w.attr("type", "Microsoft.Cache/redisEnterprise@"+azureRedisAPI)
	w.attr("name", c.name)
	w.attr("parent_id", "/subscriptions/"+c.req.Target.Account+"/resourceGroups/"+group)
	w.attr("location", location)
	w.attr("tags", labels(c.req))
	w.blank()
	w.raw(w.indent() + "body = {\n")
	w.raw(w.indent() + "  sku = { name = " + quote(redisAzureClasses[v.str("size")]) + " }\n")
	w.raw(w.indent() + "  properties = {\n")
	w.raw(w.indent() + "    highAvailability    = " + quote(availability) + "\n")
	w.raw(w.indent() + "    minimumTlsVersion   = \"1.2\"\n")
	w.raw(w.indent() + "    publicNetworkAccess = \"Disabled\"\n")
	w.raw(w.indent() + "  }\n")
	w.raw(w.indent() + "}\n")
	w.comment("Only the address is read back; the access keys never are.")
	w.attr("response_export_values", []string{"properties.hostName"})
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"azapi_resource\" %q", database))
	w.attr("type", "Microsoft.Cache/redisEnterprise/databases@"+azureRedisAPI)
	w.attr("name", "default")
	w.attr("parent_id", expr("azapi_resource."+c.role+".id"))
	w.blank()
	w.raw(w.indent() + "body = {\n")
	w.raw(w.indent() + "  properties = {\n")
	w.raw(w.indent() + "    accessKeysAuthentication = \"Enabled\"\n")
	w.raw(w.indent() + "    clientProtocol           = \"Encrypted\"\n")
	w.raw(w.indent() + "    clusteringPolicy         = \"NoCluster\"\n")
	w.raw(w.indent() + "    evictionPolicy           = \"VolatileLRU\"\n")
	w.raw(w.indent() + fmt.Sprintf("    port                     = %d\n", azureRedisPort))
	w.raw(w.indent() + "  }\n")
	w.raw(w.indent() + "}\n")
	w.attr("response_export_values", expr("[]"))
	w.close()
	w.blank()

	w.comment("The endpoint in the cluster's network through which the cache is reached.")
	w.open(fmt.Sprintf("resource \"azurerm_private_endpoint\" %q", c.role))
	w.attr("name", c.name)
	w.attr("location", location)
	w.attr("resource_group_name", group)
	w.attr("subnet_id", c.req.Network.PrivateSubnets[0])
	w.attr("tags", labels(c.req))
	w.blank()
	w.open("private_service_connection")
	w.attr("name", c.name)
	w.attr("private_connection_resource_id", expr("azapi_resource."+c.role+".id"))
	w.attr("subresource_names", []string{"redisEnterprise"})
	w.attr("is_manual_connection", false)
	w.close()
	w.open("private_dns_zone_group")
	w.attr("name", "default")
	w.attr("private_dns_zone_ids", []expr{expr(zone)})
	w.close()
	w.blank()
	w.attr("depends_on", []expr{expr("azapi_resource." + database)})
	w.close()
	w.blank()

	if v.on("deletionProtection") {
		w.comment("Azure refuses to delete the cache, or its resource group, while the lock is there.")
		w.open(fmt.Sprintf("resource \"azurerm_management_lock\" %q", c.role))
		w.attr("name", c.name+"-protection")
		w.attr("scope", expr("azapi_resource."+c.role+".id"))
		w.attr("lock_level", "CanNotDelete")
		w.attr("notes", "Turn off deletionProtection in the stack's needs to lift it.")
		w.close()
		w.blank()
	}

	w.open(fmt.Sprintf("output %q", c.role))
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  host           = azapi_resource." + c.role + ".output.properties.hostName\n")
	w.raw(w.indent() + "  resource_group = " + quote(group) + "\n")
	w.raw(w.indent() + "  name           = azapi_resource." + c.role + ".name\n")
	w.raw(w.indent() + "}\n")
	w.close()
}

// managedRedisGrant is the cache's: read the access key of its database.
func managedRedisGrant(c renderContext) *grant {
	return &grant{
		does: "read its access key",
		azure: []azureGrant{{
			scope: azureID(c.req, "Microsoft.Cache/redisEnterprise/"+c.name), what: "the " + c.role,
			actions: []string{"Microsoft.Cache/redisEnterprise/read", "Microsoft.Cache/redisEnterprise/databases/read", "Microsoft.Cache/redisEnterprise/databases/listKeys/action"},
		}},
	}
}
