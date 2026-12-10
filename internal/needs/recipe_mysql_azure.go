package needs

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// MySQL on Azure: Azure Database for MySQL Flexible Server 8.4 over the
// Azure Verified Module avm-res-dbformysql-flexibleserver.
//
// Reviewed 2026-12-02 against the Azure documentation and the module at
// 0.1.9 (docs/research/need-recipes.md). The module needs azurerm 4.55 or
// later and below 5, while the cluster's files use azurerm 5: the needs are
// always their own configuration, with their own state, so the two never
// meet. Public network access is off and the server is reached through a
// private endpoint in the cluster's virtual network; VNet integration would
// need a delegated subnet and cannot be changed afterwards.
//
// Azure manages no administrator secret. The password is an ephemeral random
// value written through write-only arguments to the server and to a Key
// Vault the recipe creates, so it is in no plan and no state.

const (
	azurermProvider    = "~> 4.55"
	azureMySQLModule   = "Azure/avm-res-dbformysql-flexibleserver/azurerm"
	azureMySQLModuleAt = "0.1.9"
	// azureMySQLDelegation is the service a subnet is delegated to for
	// flexible servers that join the virtual network.
	azureMySQLDelegation = "Microsoft.DBforMySQL/flexibleServers"
	azureMySQLZone       = "privatelink.mysql.database.azure.com"
	azureSecretPrefix    = "azure-keyvault:"
	timeProvider         = "~> 0.11"
)

var mysqlAzureClasses = map[string]string{
	"small":  "B_Standard_B2s",       // 2 vCPU, 4 GiB, burstable
	"medium": "GP_Standard_D2ads_v5", // 2 vCPU, 8 GiB
	"large":  "GP_Standard_D4ads_v5", // 4 vCPU, 16 GiB
}

func init() {
	register(&recipe{
		need:     "mysql",
		cloud:    "azure",
		versions: []string{"8.4"},
		product:  "Azure Database for MySQL Flexible Server",
		reason:   "Plain MySQL with the provider's backups, patching and failover, and the only MySQL service Azure offers for new servers.",
		profiles: map[string]map[string]any{
			ProfileEvaluation: {"size": "small", "storageGiB": 20, "backupDays": 1, "highAvailability": false, "deletionProtection": false, "maintenanceWindow": "sun 03:00"},
			ProfileSmall:      {"size": "small", "storageGiB": 20, "backupDays": 7, "highAvailability": false, "deletionProtection": true, "maintenanceWindow": "sun 03:00"},
			ProfileProduction: {"size": "medium", "storageGiB": 50, "backupDays": 14, "highAvailability": true, "deletionProtection": true, "maintenanceWindow": "sun 03:00"},
		},
		overrides: []Override{
			{Name: "size", Kind: KindEnum, Values: []string{"small", "medium", "large"}, Classes: mysqlAzureClasses, Help: "Memory and CPU of the database server.", Change: EffectRestart},
			{Name: "storageGiB", Kind: KindInteger, Min: 20, Max: 1000, GrowOnly: true, Help: "Disk for data. It grows by itself when it fills, and never shrinks.", Change: EffectOnline},
			{Name: "backupDays", Kind: KindInteger, Min: 1, Max: 35, Help: "How many days of backups to keep, for restoring to any moment in them.", Change: EffectOnline},
			{Name: "highAvailability", Kind: KindBoolean, Help: "A standby in a second zone that takes over in a minute or two. Twice the server price, and not offered on the small size.", Change: EffectRestart},
			{Name: "deletionProtection", Kind: KindBoolean, Help: "A lock that refuses to delete the database until this is turned off.", Change: EffectOnline},
			{Name: "maintenanceWindow", Kind: KindWindow, Help: "The weekly hour, in UTC, when patches may be applied.", Change: EffectOnline},
		},
		check: func(v values, at string) error {
			if v.on("highAvailability") && v.str("size") == "small" {
				return refuse("Choose `size: medium` or larger, or turn `highAvailability` off.", "%s: the small size is a burstable server, and Azure offers no standby for those.", at)
			}
			return nil
		},
		fixed: []Fixed{
			{"Network", "Public access off; a private endpoint in the cluster's virtual network.", "A database with a public address is the commonest way to lose one."},
			{"Encryption", "At rest with Microsoft's key. TLS required, as the server is by default.", "Unencrypted connections are refused by the server."},
			{"Administrator", "A generated password, kept in a Key Vault made for it.", "It is never in the setup file, in a plan or in Terraform's state."},
			{"Version", "MySQL 8.4.", "The version the release was tested on."},
			{"Storage", "Growing by itself.", "A full disk stops a database."},
		},
		primaryType: "azurerm_mysql_flexible_server",
		// https://learn.microsoft.com/azure/mysql/flexible-server/: a new
		// compute size restarts the server (concepts-service-tiers-storage),
		// as does a new major version (how-to-upgrade); storage grows
		// online. Zone-redundant high availability cannot be turned on
		// after the server is made, so the change counts as a restart.
		effects: map[string]Effect{
			"sku_name":              EffectRestart,
			"high_availability":     EffectRestart,
			"version":               EffectRestart,
			"storage":               EffectOnline,
			"backup_retention_days": EffectOnline,
			"maintenance_window":    EffectOnline,
		},
		irreversible: []string{
			"Storage only grows: it can be raised later, never lowered.",
			"Differently never deletes the database, and while deletionProtection is on its lock refuses to. Deleting it by hand deletes its backups too: Azure keeps no final backup, so take one first.",
		},
		summary: func(v values, version string) string {
			parts := []string{
				"Azure Database for MySQL " + version,
				mysqlAzureClasses[v.str("size")],
				fmt.Sprintf("%d GiB", v.num("storageGiB")),
			}
			if v.on("highAvailability") {
				parts = append(parts, "standby in a second zone")
			} else {
				parts = append(parts, "one zone")
			}
			parts = append(parts, "backups kept "+days(v.num("backupDays")))
			return strings.Join(parts, ", ")
		},
		creates: func(name string) []Resource {
			return []Resource{
				{Type: "azurerm_mysql_flexible_server", Name: name, Billed: true},
				{Type: "azurerm_mysql_flexible_database", Name: name},
				{Type: "azurerm_private_endpoint", Name: name, Billed: true},
				{Type: "azurerm_private_dns_zone", Name: azureMySQLZone, Billed: true},
				{Type: "azurerm_key_vault", Name: "a vault made for the password", Billed: true},
				{Type: "azurerm_key_vault_secret", Name: "the administrator's password"},
			}
		},
		providers: map[string]providerPin{
			"azurerm": {"hashicorp/azurerm", azurermProvider},
			"random":  {"hashicorp/random", randomProvider},
			"time":    {"hashicorp/time", timeProvider},
		},
		registrations: []string{"Microsoft.DBforMySQL", "Microsoft.KeyVault", "Microsoft.Network"},
		render:        renderMySQLAzure,
		updater:       func(c renderContext) *grant { return flexibleServerGrant(c, "Microsoft.DBforMySQL") },
		connection: func(out map[string]any) (Connection, error) {
			host, _ := out["host"].(string)
			vault, _ := out["vault"].(string)
			secret, _ := out["secret"].(string)
			database, _ := out["database"].(string)
			username, _ := out["username"].(string)
			if host == "" || vault == "" || secret == "" {
				return Connection{}, fmt.Errorf("the database's address or its secret is missing from the outputs")
			}
			return Connection{
				Host: host, Port: mysqlPort, Database: database, Username: username,
				Password: azureSecretPrefix + vault + "/" + secret,
				Scheme:   "mysql",
				// The server's certificate chains to DigiCert's public roots.
				TLS:               "verify-full",
				CACertificateURLs: azureRoots,
			}, nil
		},
		snapshot: func(c renderContext, name string) [][]string {
			return [][]string{
				{"az", "mysql", "flexible-server", "backup", "create", "--resource-group", c.req.Target.ResourceGroup, "--name", azureServerName(c.req, c.name), "--backup-name", name, "--subscription", c.req.Target.Account},
			}
		},
		restore:    "A backup restores into a new server, never this one: `az mysql flexible-server restore --source-server THIS --name NEW --restore-time TIME`. Check the data, then point the stack at it with `existing:`.",
		protection: "a CanNotDelete lock",
	})
}

// azureServerName is the server's name, which is also its DNS name across
// all of Azure: the shared name plus a few digits of the subscription's
// hash, so two customers with the same installation name do not collide.
func azureServerName(req Request, name string) string {
	sum := sha256.Sum256([]byte(req.Target.Account))
	return shorten(name, 56) + "-" + hex.EncodeToString(sum[:])[:6]
}

// azureVaultName is a Key Vault's name: unique across Azure and at most 24
// characters, so it is derived from the subscription and the role's shared
// name rather than being it.
func azureVaultName(req Request, name string) string {
	sum := sha256.Sum256([]byte(req.Target.Account + "/" + name))
	return "dfy-" + hex.EncodeToString(sum[:])[:20]
}

// azureDays is Azure's numbering of the days of the week.
var azureDays = map[string]string{"sun": "0", "mon": "1", "tue": "2", "wed": "3", "thu": "4", "fri": "5", "sat": "6"}

// renderAzureVaultSecret writes the password into the need's vault. Whoever
// applies is given Key Vault Secrets Officer on the vault first, and the
// secret waits for that to take effect, unless the request says the applier
// holds that role already: a bootstrap's runner, whose approval gives it the
// role on the target's resource group and no right to assign any role, so
// the files give it none.
func renderAzureVaultSecret(w *hcl, c renderContext) {
	if !c.req.SecretsRoleHeld {
		w.open(fmt.Sprintf("resource \"azurerm_role_assignment\" %q", c.role))
		w.attr("scope", expr("azurerm_key_vault."+c.role+".id"))
		w.attr("role_definition_name", "Key Vault Secrets Officer")
		w.attr("principal_id", expr("data.azurerm_client_config."+c.role+".object_id"))
		w.close()
		w.blank()
		w.open(fmt.Sprintf("resource \"azurerm_key_vault_secret\" %q", c.role))
		w.attr("name", "password")
		w.attr("key_vault_id", expr("azurerm_key_vault."+c.role+".id"))
		w.attr("value_wo", expr("ephemeral.random_password."+c.role+".result"))
		w.attr("value_wo_version", 1)
		w.attr("depends_on", []expr{expr("time_sleep." + c.role)})
		w.close()
		w.blank()
		w.comment("A new role assignment takes a while to take effect; writing the secret at once is refused.")
		w.open(fmt.Sprintf("resource \"time_sleep\" %q", c.role))
		w.attr("create_duration", "120s")
		w.attr("depends_on", []expr{expr("azurerm_role_assignment." + c.role)})
		w.close()
		w.blank()
		return
	}
	w.comment("Whoever applies holds Key Vault Secrets Officer on the resource group already (a bootstrap's runner, by its approval).")
	w.open(fmt.Sprintf("resource \"azurerm_key_vault_secret\" %q", c.role))
	w.attr("name", "password")
	w.attr("key_vault_id", expr("azurerm_key_vault."+c.role+".id"))
	w.attr("value_wo", expr("ephemeral.random_password."+c.role+".result"))
	w.attr("value_wo_version", 1)
	w.close()
	w.blank()
}

func renderMySQLAzure(w *hcl, c renderContext) {
	v := values(c.need.Values)
	database := c.req.Needs[c.role].Database
	if database == "" {
		database = strings.ReplaceAll(c.req.Stack, "-", "_")
	}
	window := v.str("maintenanceWindow")
	hour := int(window[4]-'0')*10 + int(window[5]-'0')
	group, location := c.req.Target.ResourceGroup, c.req.Target.Location

	w.raw(fmt.Sprintf("data \"azurerm_client_config\" %q {}\n", c.role))
	w.blank()
	w.comment("Generated on each run and kept nowhere by Terraform. It is written only when a version below changes.")
	w.open(fmt.Sprintf("ephemeral \"random_password\" %q", c.role))
	w.attr("length", 32)
	w.attr("min_lower", 1)
	w.attr("min_upper", 1)
	w.attr("min_numeric", 1)
	w.attr("special", false)
	w.close()
	w.blank()

	w.comment("Where the password is kept. Whoever applies may write it; reading is granted separately.")
	w.open(fmt.Sprintf("resource \"azurerm_key_vault\" %q", c.role))
	w.attr("name", azureVaultName(c.req, c.name))
	w.attr("location", location)
	w.attr("resource_group_name", group)
	w.attr("tenant_id", expr("data.azurerm_client_config."+c.role+".tenant_id"))
	w.attr("sku_name", "standard")
	w.attr("rbac_authorization_enabled", true)
	w.attr("purge_protection_enabled", false)
	w.attr("soft_delete_retention_days", 7)
	w.attr("tags", labels(c.req))
	w.close()
	w.blank()
	renderAzureVaultSecret(w, c)

	server := azureServerName(c.req, c.name)
	delegated := c.req.Network.DelegatedSubnets[azureMySQLDelegation]
	zone := quote(c.req.Network.PrivateDNSZones[azureMySQLZone])
	if delegated != "" {
		// In a delegated subnet the server takes a private DNS zone whose name
		// ends in mysql.database.azure.com. One of its own, named after it,
		// is what the portal makes, and two stacks never share it.
		zone = "azurerm_private_dns_zone." + c.role + ".id"
		w.comment("The name the server answers to inside the virtual network, in a zone of its own.")
		w.open(fmt.Sprintf("resource \"azurerm_private_dns_zone\" %q", c.role))
		w.attr("name", server+".private.mysql.database.azure.com")
		w.attr("resource_group_name", group)
		w.attr("tags", labels(c.req))
		w.close()
		w.blank()
		w.open(fmt.Sprintf("resource \"azurerm_private_dns_zone_virtual_network_link\" %q", c.role))
		w.attr("name", c.name)
		w.attr("resource_group_name", group)
		w.attr("private_dns_zone_name", expr("azurerm_private_dns_zone."+c.role+".name"))
		w.attr("virtual_network_id", c.req.Network.ID)
		w.close()
		w.blank()
	} else if c.req.Network.PrivateDNSZones[azureMySQLZone] == "" {
		// The zone belongs with the target. Without one, the recipe makes it,
		// which only one stack in a resource group can do.
		zone = "azurerm_private_dns_zone." + c.role + ".id"
		w.comment("The name the server answers to inside the cluster's network.")
		w.open(fmt.Sprintf("resource \"azurerm_private_dns_zone\" %q", c.role))
		w.attr("name", azureMySQLZone)
		w.attr("resource_group_name", group)
		w.attr("tags", labels(c.req))
		w.close()
		w.blank()
		w.open(fmt.Sprintf("resource \"azurerm_private_dns_zone_virtual_network_link\" %q", c.role))
		w.attr("name", c.name)
		w.attr("resource_group_name", group)
		w.attr("private_dns_zone_name", expr("azurerm_private_dns_zone."+c.role+".name"))
		w.attr("virtual_network_id", c.req.Network.ID)
		w.close()
		w.blank()
	}

	w.open(fmt.Sprintf("module %q", c.role))
	w.attr("source", azureMySQLModule)
	w.attr("version", azureMySQLModuleAt)
	w.blank()
	w.attr("name", server)
	w.attr("location", location)
	w.attr("resource_group_name", group)
	w.blank()
	w.attr("mysql_version", c.version)
	w.attr("sku_name", mysqlAzureClasses[v.str("size")])
	w.attr("administrator_login", mysqlAdminUser)
	w.attr("administrator_password_wo", expr("ephemeral.random_password."+c.role+".result"))
	w.attr("administrator_password_wo_version", 1)
	w.blank()
	w.attr("backup_retention_days", v.num("backupDays"))
	w.attr("geo_redundant_backup_enabled", false)
	if v.on("highAvailability") {
		w.attr("high_availability", expr(`{ mode = "ZoneRedundant" }`))
	} else {
		w.attr("high_availability", expr("null"))
	}
	if strings.HasPrefix(mysqlAzureClasses[v.str("size")], "B_") {
		// A burstable server takes no window of its own.
		w.attr("maintenance_window", expr("null"))
	} else {
		w.attr("maintenance_window", expr(fmt.Sprintf(`{ day_of_week = %q, start_hour = %d, start_minute = 0 }`, azureDays[window[:3]], hour)))
	}
	w.attr("storage", expr(fmt.Sprintf(`{ auto_grow_enabled = true, io_scaling_enabled = false, size_gb = %d }`, v.num("storageGiB"))))
	w.attr("public_network_access", "Disabled")
	w.blank()
	w.raw(w.indent() + "databases = {\n")
	w.raw(w.indent() + "  main = { name = " + quote(database) + ", charset = \"utf8mb4\", collation = \"utf8mb4_0900_ai_ci\" }\n")
	w.raw(w.indent() + "}\n")
	if v.on("deletionProtection") {
		w.attr("lock", expr(`{ kind = "CanNotDelete" }`))
	}
	w.blank()
	if delegated != "" {
		w.comment("In the delegated subnet, with no public address and no private endpoint.")
		w.attr("delegated_subnet_id", delegated)
		w.attr("private_dns_zone_id", expr(zone))
	} else {
		w.raw(w.indent() + "private_endpoints = {\n")
		w.raw(w.indent() + "  cluster = {\n")
		w.raw(w.indent() + "    subnet_resource_id            = " + quote(c.req.Network.PrivateSubnets[0]) + "\n")
		w.raw(w.indent() + "    private_dns_zone_resource_ids = [" + zone + "]\n")
		w.raw(w.indent() + "  }\n")
		w.raw(w.indent() + "}\n")
	}
	w.attr("enable_telemetry", false)
	w.attr("tags", labels(c.req))
	w.blank()
	w.comment("The password is in the vault before a server takes it: a refused write leaves no server with a password nobody holds.")
	if delegated != "" {
		w.comment("The zone is linked to the network before the server takes it, as Azure requires.")
		w.attr("depends_on", []expr{expr("azurerm_key_vault_secret." + c.role), expr("azurerm_private_dns_zone_virtual_network_link." + c.role)})
	} else {
		w.attr("depends_on", []expr{expr("azurerm_key_vault_secret." + c.role)})
	}
	w.close()
	w.blank()

	w.open(fmt.Sprintf("output %q", c.role))
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  host     = module." + c.role + ".resource_fqdn\n")
	w.raw(w.indent() + "  database = " + quote(database) + "\n")
	w.raw(w.indent() + "  username = " + quote(mysqlAdminUser) + "\n")
	w.raw(w.indent() + "  vault    = azurerm_key_vault." + c.role + ".name\n")
	w.raw(w.indent() + "  secret   = azurerm_key_vault_secret." + c.role + ".name\n")
	w.raw(w.indent() + "}\n")
	w.close()
}
