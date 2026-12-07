package needs

import (
	"fmt"
	"strings"
)

// PostgreSQL on Azure: Azure Database for PostgreSQL Flexible Server over the
// Azure Verified Module avm-res-dbforpostgresql-flexibleserver, in the shape
// of the MySQL recipe on Azure: public access off, a private endpoint in the
// cluster's virtual network, and a generated password written through
// write-only arguments to the server and to a Key Vault.
//
// Reviewed 2026-12-02 against Microsoft Learn and the module at 0.3.0, which
// asks for azurerm 4.12 or later and below 5, so it shares a configuration
// with the MySQL module. Not applied on a real account yet, and not yet run
// through `validate` with either tool.
//
// What differs from MySQL on Azure, each from Microsoft's pages:
//   - Storage comes in fixed sizes that double (32, 64, 128 GiB and so on).
//   - Auto-grow is off. It grows to the next size, and the provider replaces
//     a server whose configured size is smaller than its real one; whether it
//     ignores a size auto-grow raised is unverified, so the recipe does not
//     risk it. Raise `storageGiB` before the disk fills.
//   - Backups are kept 7 to 35 days.
//   - A burstable server (the small size) takes no on-demand backup, so it
//     has no snapshot before an update; restoring to a moment still works.

const (
	azurePostgresModule   = "Azure/avm-res-dbforpostgresql-flexibleserver/azurerm"
	azurePostgresModuleAt = "0.3.0"
	azurePostgresZone     = "privatelink.postgres.database.azure.com"
)

var postgresAzureClasses = map[string]string{
	"small":  "B_Standard_B2s",      // 2 vCPU, 4 GiB, burstable
	"medium": "GP_Standard_D2ds_v5", // 2 vCPU, 8 GiB
	"large":  "GP_Standard_D4ds_v5", // 4 vCPU, 16 GiB
}

// azurePostgresSizes are the disk sizes the service offers up to 1 TiB.
var azurePostgresSizes = []int{32, 64, 128, 256, 512, 1024}

func init() {
	register(&recipe{
		need:     "postgres",
		cloud:    "azure",
		versions: postgresVersions,
		product:  "Azure Database for PostgreSQL Flexible Server",
		reason:   "Plain PostgreSQL with the provider's backups, patching and failover, and the PostgreSQL service Azure offers for new servers.",
		profiles: map[string]map[string]any{
			ProfileEvaluation: {"size": "small", "storageGiB": 32, "backupDays": 7, "highAvailability": false, "deletionProtection": false, "maintenanceWindow": "sun 03:00"},
			ProfileSmall:      {"size": "small", "storageGiB": 32, "backupDays": 7, "highAvailability": false, "deletionProtection": true, "maintenanceWindow": "sun 03:00"},
			ProfileProduction: {"size": "medium", "storageGiB": 64, "backupDays": 14, "highAvailability": true, "deletionProtection": true, "maintenanceWindow": "sun 03:00"},
		},
		overrides: []Override{
			{Name: "size", Kind: KindEnum, Values: []string{"small", "medium", "large"}, Classes: postgresAzureClasses, Help: "Memory and CPU of the database server.", Change: EffectRestart},
			{Name: "storageGiB", Kind: KindInteger, Min: 32, Max: 1024, GrowOnly: true, Help: "Disk for data: 32, 64, 128, 256, 512 or 1024. It does not grow by itself and never shrinks.", Change: EffectOnline},
			{Name: "backupDays", Kind: KindInteger, Min: 7, Max: 35, Help: "How many days of backups to keep, for restoring to any moment in them.", Change: EffectOnline},
			{Name: "highAvailability", Kind: KindBoolean, Help: "A standby in a second zone that takes over in a minute or two. Twice the server price, and not offered on the small size.", Change: EffectRestart},
			{Name: "deletionProtection", Kind: KindBoolean, Help: "A lock that refuses to delete the database until this is turned off.", Change: EffectOnline},
			{Name: "maintenanceWindow", Kind: KindWindow, Help: "The weekly hour, in UTC, when patches may be applied.", Change: EffectOnline},
		},
		check: func(v values, at string) error {
			if v.on("highAvailability") && v.str("size") == "small" {
				return refuse("Choose `size: medium` or larger, or turn `highAvailability` off.", "%s: the small size is a burstable server, and Azure offers no standby for those.", at)
			}
			for _, size := range azurePostgresSizes {
				if v.num("storageGiB") == size {
					return nil
				}
			}
			return refuse("Use 32, 64, 128, 256, 512 or 1024.", "%s.storageGiB: Azure offers PostgreSQL disks in fixed sizes, and %d is not one.", at, v.num("storageGiB"))
		},
		fixed: []Fixed{
			{"Network", "Public access off; a private endpoint in the cluster's virtual network.", "A database with a public address is the commonest way to lose one."},
			{"Encryption", "At rest with Microsoft's key. TLS required, as the server is by default.", "Unencrypted connections are refused by the server."},
			{"Administrator", "A generated password, kept in a Key Vault made for it.", "It is never in the setup file, in a plan or in Terraform's state."},
			{"Version", "The PostgreSQL major the release asks for.", "A major upgrade is a decision."},
			{"Storage", "The size chosen. It does not grow by itself.", "Auto-grow doubles the disk, and whether Terraform then leaves the larger disk alone is not verified."},
		},
		primaryType: "azurerm_postgresql_flexible_server",
		effects: map[string]Effect{
			"sku_name":              EffectRestart,
			"high_availability":     EffectRestart,
			"version":               EffectRestart,
			"storage_mb":            EffectOnline,
			"backup_retention_days": EffectOnline,
			"maintenance_window":    EffectOnline,
		},
		irreversible: []string{
			"Storage only grows: it can be raised later, never lowered.",
			"The small size takes no on-demand backup, so an update of the stack is not preceded by a snapshot; restoring to a moment within the backup days still works.",
			"Differently never deletes the database, and while deletionProtection is on its lock refuses to. Deleting it by hand deletes its backups too: Azure keeps no final backup, so take one first.",
		},
		summary: func(v values, version string) string {
			return databaseSummary("Azure Database for PostgreSQL "+version, postgresAzureClasses[v.str("size")], v)
		},
		// The server's name ends with six digits of the subscription's hash.
		name: func(req Request, role string) string { return nameWithin(req, role, 56) },
		creates: func(name string) []Resource {
			return []Resource{
				{Type: "azurerm_postgresql_flexible_server", Name: name, Billed: true},
				{Type: "azurerm_postgresql_flexible_server_database", Name: name},
				{Type: "azurerm_private_endpoint", Name: name, Billed: true},
				{Type: "azurerm_private_dns_zone", Name: azurePostgresZone, Billed: true},
				{Type: "azurerm_key_vault", Name: "the vault that keeps the password", Billed: true},
				{Type: "azurerm_key_vault_secret", Name: "the administrator's password"},
			}
		},
		providers: map[string]providerPin{
			"azurerm": {"hashicorp/azurerm", azurermProvider},
			"random":  {"hashicorp/random", randomProvider},
			"time":    {"hashicorp/time", timeProvider},
		},
		registrations: []string{"Microsoft.DBforPostgreSQL", "Microsoft.KeyVault", "Microsoft.Network"},
		render:        renderPostgresAzure,
		updater:       func(c renderContext) *grant { return flexibleServerGrant(c, "Microsoft.DBforPostgreSQL") },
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
				Host: host, Port: postgresPort, Database: database, Username: username,
				Password: azureSecretPrefix + vault + "/" + secret,
				Scheme:   "postgres",
				// The server's certificate chains to DigiCert Global Root G2 and
				// Microsoft RSA Root CA 2017, both public roots.
				TLS:               "verify-full",
				CACertificateURLs: azureRoots,
			}, nil
		},
		snapshot: func(c renderContext, name string) [][]string {
			if strings.HasPrefix(postgresAzureClasses[values(c.need.Values).str("size")], "B_") {
				return nil // Azure takes no on-demand backup of a burstable server.
			}
			return [][]string{
				{"az", "postgres", "flexible-server", "backup", "create", "--resource-group", c.req.Target.ResourceGroup, "--server-name", azureServerName(c.req, c.name), "--name", name, "--subscription", c.req.Target.Account},
			}
		},
		restore:    "A restore makes a new server, never this one: `az postgres flexible-server restore --resource-group GROUP --source-server THIS --name NEW --restore-time TIME`. Check the data, then point the stack at it with `existing:`.",
		protection: "a CanNotDelete lock",
	})
}

// renderAzureVault writes the generated password and the Key Vault that
// keeps it, and returns the password's expression.
func renderAzureVault(w *hcl, c renderContext) expr {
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
	return expr("ephemeral.random_password." + c.role + ".result")
}

// renderAzureZone returns the private DNS zone of a service as an HCL value:
// the target's own when it is given, or one the recipe creates, which only
// one stack in a resource group can do.
func renderAzureZone(w *hcl, c renderContext, zoneName string) string {
	if id := c.req.Network.PrivateDNSZones[zoneName]; id != "" {
		return quote(id)
	}
	w.comment("The name the server answers to inside the cluster's network.")
	w.open(fmt.Sprintf("resource \"azurerm_private_dns_zone\" %q", c.role))
	w.attr("name", zoneName)
	w.attr("resource_group_name", c.req.Target.ResourceGroup)
	w.attr("tags", labels(c.req))
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"azurerm_private_dns_zone_virtual_network_link\" %q", c.role))
	w.attr("name", c.name)
	w.attr("resource_group_name", c.req.Target.ResourceGroup)
	w.attr("private_dns_zone_name", expr("azurerm_private_dns_zone."+c.role+".name"))
	w.attr("virtual_network_id", c.req.Network.ID)
	w.close()
	w.blank()
	return "azurerm_private_dns_zone." + c.role + ".id"
}

func renderPostgresAzure(w *hcl, c renderContext) {
	v := values(c.need.Values)
	database := databaseName(c)
	window := v.str("maintenanceWindow")
	hour := int(window[4]-'0')*10 + int(window[5]-'0')

	password := renderAzureVault(w, c)
	zone := renderAzureZone(w, c, azurePostgresZone)

	w.open(fmt.Sprintf("module %q", c.role))
	w.attr("source", azurePostgresModule)
	w.attr("version", azurePostgresModuleAt)
	w.blank()
	w.attr("name", azureServerName(c.req, c.name))
	w.attr("location", c.req.Target.Location)
	w.attr("resource_group_name", c.req.Target.ResourceGroup)
	w.blank()
	w.attr("server_version", c.version)
	w.attr("sku_name", postgresAzureClasses[v.str("size")])
	w.attr("administrator_login", mysqlAdminUser)
	w.attr("administrator_password_wo", password)
	w.attr("administrator_password_wo_version", 1)
	w.blank()
	w.attr("backup_retention_days", v.num("backupDays"))
	w.attr("geo_redundant_backup_enabled", false)
	w.comment("The module's own default is a standby in a second zone.")
	if v.on("highAvailability") {
		w.attr("high_availability", expr(`{ mode = "ZoneRedundant" }`))
	} else {
		w.attr("high_availability", expr("null"))
	}
	w.attr("maintenance_window", expr(fmt.Sprintf(`{ day_of_week = %q, start_hour = %d, start_minute = 0 }`, azureDays[window[:3]], hour)))
	w.attr("storage_mb", v.num("storageGiB")*1024)
	w.comment("Off: see the recipe's notes on a disk that grew by itself.")
	w.attr("auto_grow_enabled", false)
	w.attr("public_network_access_enabled", false)
	w.blank()
	w.raw(w.indent() + "databases = {\n")
	w.raw(w.indent() + "  main = { name = " + quote(database) + ", charset = \"UTF8\", collation = \"en_US.utf8\" }\n")
	w.raw(w.indent() + "}\n")
	if v.on("deletionProtection") {
		w.attr("lock", expr(`{ kind = "CanNotDelete" }`))
	}
	w.blank()
	w.raw(w.indent() + "private_endpoints = {\n")
	w.raw(w.indent() + "  cluster = {\n")
	w.raw(w.indent() + "    subnet_resource_id            = " + quote(c.req.Network.PrivateSubnets[0]) + "\n")
	w.raw(w.indent() + "    private_dns_zone_resource_ids = [" + zone + "]\n")
	w.raw(w.indent() + "  }\n")
	w.raw(w.indent() + "}\n")
	w.attr("enable_telemetry", false)
	w.attr("tags", labels(c.req))
	w.blank()
	w.comment("The password is in the vault before a server takes it: a refused write leaves no server with a password nobody holds.")
	w.attr("depends_on", []expr{expr("azurerm_key_vault_secret." + c.role)})
	w.close()
	w.blank()

	w.open(fmt.Sprintf("output %q", c.role))
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  host     = module." + c.role + ".fqdn\n")
	w.raw(w.indent() + "  database = " + quote(database) + "\n")
	w.raw(w.indent() + "  username = " + quote(mysqlAdminUser) + "\n")
	w.raw(w.indent() + "  vault    = azurerm_key_vault." + c.role + ".name\n")
	w.raw(w.indent() + "  secret   = azurerm_key_vault_secret." + c.role + ".name\n")
	w.raw(w.indent() + "}\n")
	w.close()
}
