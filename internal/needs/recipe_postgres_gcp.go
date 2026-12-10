package needs

import (
	"fmt"
)

// PostgreSQL on Google Cloud: Cloud SQL for PostgreSQL, Enterprise edition,
// over terraform-google-modules/sql-db, in the shape of the MySQL recipe on
// Google Cloud: no public address, a Private Service Connect endpoint in the
// cluster's network, and a generated password written through write-only
// arguments to the user and to Secret Manager.
//
// Reviewed 2026-12-02 against the Cloud SQL documentation and the module's
// postgresql submodule at 28.4.0, which asks for the google provider 7.26 or
// later. From PostgreSQL 16 on, Cloud SQL chooses Enterprise Plus unless
// told otherwise, and Enterprise Plus has no small servers, so the edition
// is always set. Not applied on a real account yet.
//
// Unverified: that the recipe's user, a member of cloudsqlsuperuser, may
// create tables in the `public` schema of the database the API creates. The
// documentation says so only for databases made in the console.

const gcpPostgresModule = "terraform-google-modules/sql-db/google//modules/postgresql"

// postgresVersions are the majors every PostgreSQL recipe supplies. 17 comes
// first, and is the one a release gets when it asks for none: every size is
// documented for it on all three clouds.
var postgresVersions = []string{"17", "18", "16"}

var postgresGCPClasses = map[string]string{
	"small":  "db-custom-1-3840",  // 1 vCPU, 3.75 GB
	"medium": "db-custom-2-7680",  // 2 vCPU, 7.5 GB
	"large":  "db-custom-4-15360", // 4 vCPU, 15 GB
}

func init() {
	register(&recipe{
		need:     "postgres",
		cloud:    "gcp",
		versions: postgresVersions,
		product:  "Cloud SQL for PostgreSQL",
		reason:   "Plain PostgreSQL with the provider's backups, patching and failover. The Enterprise edition allows small servers; Enterprise Plus starts at 2 vCPU and 16 GB.",
		profiles: map[string]map[string]any{
			ProfileEvaluation: {"size": "small", "storageGiB": 20, "backupDays": 1, "highAvailability": false, "deletionProtection": false, "maintenanceWindow": "sun 03:00"},
			ProfileSmall:      {"size": "small", "storageGiB": 20, "backupDays": 7, "highAvailability": false, "deletionProtection": true, "maintenanceWindow": "sun 03:00"},
			ProfileProduction: {"size": "medium", "storageGiB": 50, "backupDays": 14, "highAvailability": true, "deletionProtection": true, "maintenanceWindow": "sun 03:00"},
		},
		overrides: []Override{
			{Name: "size", Kind: KindEnum, Values: []string{"small", "medium", "large"}, Classes: postgresGCPClasses, Help: "Memory and CPU of the database server.", Change: EffectRestart},
			{Name: "storageGiB", Kind: KindInteger, Min: 20, Max: 1000, GrowOnly: true, Help: "Disk for data. It grows by itself when it fills, and never shrinks.", Change: EffectOnline},
			{Name: "backupDays", Kind: KindInteger, Min: 1, Max: 35, Help: "How many days of daily backups to keep. Restoring to a moment reaches back up to seven of them.", Change: EffectOnline},
			{Name: "highAvailability", Kind: KindBoolean, Help: "A standby in a second zone that takes over in about a minute. About twice the server price.", Change: EffectRestart},
			{Name: "deletionProtection", Kind: KindBoolean, Help: "Refuse to delete the database until this is turned off.", Change: EffectOnline},
			{Name: "maintenanceWindow", Kind: KindWindow, Help: "The weekly hour, in UTC, when patches may be applied.", Change: EffectOnline},
		},
		fixed: []Fixed{
			{"Network", "No public address; a Private Service Connect endpoint in the cluster's network, reached by the instance's DNS name in a private zone of that network.", "A database with a public address is the commonest way to lose one."},
			{"Encryption", "At rest with Google's key. Connections must be encrypted, and the application checks the server's certificate and name against the region's shared certificate authority.", "Unencrypted connections are refused by the server; an unchecked one could be answered by anything at the address."},
			{"Access", "One user with a generated password, kept in Secret Manager.", "It is never in the setup file, in a plan or in Terraform's state."},
			{"Version", "The PostgreSQL major the release asks for, Enterprise edition, on the stable maintenance track.", "The stable track receives an update a week after the canary track."},
			{"Storage", "SSD, growing by itself.", "A full disk stops a database."},
			{"On delete", "A final backup is kept for 30 days, except in the evaluation profile.", "Removing a stack should not remove its data without a copy."},
		},
		primaryType: "google_sql_database_instance",
		services:    []string{"sqladmin.googleapis.com", "secretmanager.googleapis.com", "compute.googleapis.com", "dns.googleapis.com"},
		effects: cloudSQLEffects(map[string]Effect{
			// Turning point-in-time recovery on or off restarts the
			// instance:
			// https://docs.cloud.google.com/sql/docs/postgres/instance-settings
			"settings.backup_configuration.point_in_time_recovery_enabled": EffectRestart,
		}),
		irreversible: []string{
			"Storage only grows: it can be raised later, never lowered.",
			"The name of a deleted Cloud SQL instance cannot be used again for a week.",
			"Differently never deletes the database, and while deletionProtection is on Cloud SQL refuses to. Deleting it by hand keeps a final backup for 30 days, except in the evaluation profile.",
		},
		summary: func(v values, version string) string {
			return databaseSummary("Cloud SQL for PostgreSQL "+version, postgresGCPClasses[v.str("size")], v)
		},
		creates: func(name string) []Resource {
			return []Resource{
				{Type: "google_sql_database_instance", Name: name, Billed: true},
				{Type: "google_sql_database", Name: name},
				{Type: "google_sql_user", Name: mysqlAdminUser},
				{Type: "google_compute_address", Name: name},
				{Type: "google_compute_forwarding_rule", Name: name, Billed: true},
				{Type: "google_dns_managed_zone", Name: name, Billed: true},
				{Type: "google_dns_record_set", Name: "the instance's name, at the endpoint"},
				{Type: "google_secret_manager_secret", Name: name + "-password", Billed: true},
			}
		},
		providers: map[string]providerPin{
			"google":      {"hashicorp/google", googleProvider},
			"google-beta": {"hashicorp/google-beta", googleProvider},
			"random":      {"hashicorp/random", randomProvider},
		},
		render:  renderPostgresGCP,
		updater: cloudSQLGrant,
		connection: func(out map[string]any) (Connection, error) {
			host, _ := out["host"].(string)
			secret, _ := out["password_secret"].(string)
			region, _ := out["region"].(string)
			database, _ := out["database"].(string)
			username, _ := out["username"].(string)
			if host == "" || secret == "" || region == "" {
				return Connection{}, fmt.Errorf("the database's address, region or secret is missing from the outputs")
			}
			return Connection{
				Host: host, Port: postgresPort, Database: database, Username: username,
				Password: gcpSecretPrefix + secret,
				Scheme:   "postgres",
				// The instance's name is in its certificate, which the shared
				// authority of its region signs.
				TLS:               "verify-full",
				CACertificateURLs: gcpCloudSQLBundle(region),
			}, nil
		},
		snapshot: func(c renderContext, name string) [][]string {
			return [][]string{
				{"gcloud", "sql", "backups", "create", "--instance", c.name, "--description", name, "--project", c.req.Target.Account, "--quiet"},
			}
		},
		restore: "A backup restores over this instance or into another: `gcloud sql backups restore BACKUP_ID --restore-instance NEW --backup-instance THIS`. Restore into a new instance, check the data, then point the stack at it with `existing:`.",
		// Cloud SQL deletes an instance's backups with it unless it is set
		// to keep them, which keeps its automated backups for their days too.
		keepSnapshots: func(c renderContext) [][]string {
			return [][]string{{"gcloud", "sql", "instances", "patch", c.name, "--retain-backups-on-delete", "--project", c.req.Target.Account, "--quiet"}}
		},
		restoreRemoved: cloudSQLRestoreRemoved,
		protection:     "Cloud SQL's deletion protection, in its API and in Terraform",
	})
}

// renderGCPSecret writes a generated password and the Secret Manager secret
// that keeps it, and returns the password's expression.
func renderGCPSecret(w *hcl, c renderContext) expr {
	w.comment("Generated on each run and kept nowhere by Terraform. It is written only when a version below changes.")
	w.open(fmt.Sprintf("ephemeral \"random_password\" %q", c.role))
	w.attr("length", 32)
	w.attr("special", false)
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"google_secret_manager_secret\" %q", c.role))
	w.attr("secret_id", c.name+"-password")
	w.open("replication")
	w.open("auto")
	w.close()
	w.close()
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"google_secret_manager_secret_version\" %q", c.role))
	w.attr("secret", expr("google_secret_manager_secret."+c.role+".id"))
	w.attr("secret_data_wo", expr("ephemeral.random_password."+c.role+".result"))
	w.attr("secret_data_wo_version", 1)
	w.close()
	w.blank()
	return expr("ephemeral.random_password." + c.role + ".result")
}

func renderPostgresGCP(w *hcl, c renderContext) {
	v := values(c.need.Values)
	database := databaseName(c)
	region := gcpRegion(c.req.Target.Location)
	window := v.str("maintenanceWindow")
	hour := int(window[4]-'0')*10 + int(window[5]-'0')
	availability := "ZONAL"
	if v.on("highAvailability") {
		availability = "REGIONAL"
	}
	days := v.num("backupDays")
	logDays := days
	if logDays > 7 {
		logDays = 7 // the Enterprise edition's limit
	}

	w.open(fmt.Sprintf("module %q", c.role))
	w.attr("source", gcpPostgresModule)
	w.attr("version", gcpSQLModuleAt)
	w.blank()
	w.attr("project_id", c.req.Target.Account)
	w.attr("region", region)
	w.attr("name", c.name)
	w.attr("random_instance_name", false)
	w.attr("database_version", "POSTGRES_"+c.version)
	w.comment("Cloud SQL chooses Enterprise Plus from PostgreSQL 16 on unless told otherwise.")
	w.attr("edition", "ENTERPRISE")
	w.attr("tier", postgresGCPClasses[v.str("size")])
	w.attr("availability_type", availability)
	w.blank()
	w.attr("disk_type", "PD_SSD")
	w.attr("disk_size", v.num("storageGiB"))
	w.attr("disk_autoresize", true)
	w.blank()
	w.attr("enable_default_db", true)
	w.attr("db_name", database)
	w.comment("The module's own user keeps its password in state; the recipe's user below does not.")
	w.attr("enable_default_user", false)
	w.blank()
	w.raw(w.indent() + "ip_configuration = {\n")
	w.raw(w.indent() + "  ipv4_enabled                  = false\n")
	w.raw(w.indent() + "  psc_enabled                   = true\n")
	w.raw(w.indent() + "  psc_allowed_consumer_projects = [" + quote(c.req.Target.Account) + "]\n")
	w.raw(w.indent() + "  ssl_mode                      = \"ENCRYPTED_ONLY\"\n")
	w.raw(w.indent() + "  server_ca_mode                = \"GOOGLE_MANAGED_CAS_CA\"\n")
	w.raw(w.indent() + "}\n")
	w.blank()
	w.comment("The hour before maintenance. Write-ahead logs are kept for restoring to a moment.")
	w.raw(w.indent() + "backup_configuration = {\n")
	w.raw(w.indent() + "  enabled                        = true\n")
	w.raw(w.indent() + "  point_in_time_recovery_enabled = true\n")
	w.raw(w.indent() + fmt.Sprintf("  start_time                     = \"%02d:00\"\n", (hour+23)%24))
	w.raw(w.indent() + fmt.Sprintf("  transaction_log_retention_days = \"%d\"\n", logDays))
	w.raw(w.indent() + fmt.Sprintf("  retained_backups               = %d\n", days+1))
	w.raw(w.indent() + "  retention_unit                 = \"COUNT\"\n")
	w.raw(w.indent() + "}\n")
	w.attr("maintenance_window_day", gcpDays[window[:3]])
	w.attr("maintenance_window_hour", hour)
	w.attr("maintenance_window_update_track", "stable")
	w.blank()
	w.comment("Both the API's protection and Terraform's own.")
	w.attr("deletion_protection_enabled", v.on("deletionProtection"))
	w.attr("deletion_protection", v.on("deletionProtection"))
	if c.req.Profile != ProfileEvaluation {
		w.raw(w.indent() + "final_backup_config = {\n")
		w.raw(w.indent() + "  enabled        = true\n")
		w.raw(w.indent() + "  retention_days = 30\n")
		w.raw(w.indent() + "}\n")
	}
	w.attr("user_labels", labels(c.req))
	w.close()
	w.blank()

	w.comment("The endpoint in the cluster's network through which the database is reached.")
	w.open(fmt.Sprintf("resource \"google_compute_address\" %q", c.role))
	w.attr("name", c.name)
	w.attr("region", region)
	w.attr("subnetwork", c.req.Network.PrivateSubnets[0])
	w.attr("address_type", "INTERNAL")
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"google_compute_forwarding_rule\" %q", c.role))
	w.attr("name", c.name)
	w.attr("region", region)
	w.attr("network", c.req.Network.ID)
	w.attr("ip_address", expr("google_compute_address."+c.role+".id"))
	w.attr("target", expr("module."+c.role+".instance_psc_attachment"))
	w.attr("load_balancing_scheme", "")
	w.close()
	w.blank()
	renderCloudSQLName(w, c, "module."+c.role+".dns_name")

	password := renderGCPSecret(w, c)
	w.open(fmt.Sprintf("resource \"google_sql_user\" %q", c.role))
	w.attr("instance", expr("module."+c.role+".instance_name"))
	w.attr("name", mysqlAdminUser)
	w.attr("password_wo", password)
	w.attr("password_wo_version", 1)
	w.comment("A PostgreSQL user that owns anything cannot be deleted through the API; it goes with the instance.")
	w.attr("deletion_policy", "ABANDON")
	w.close()
	w.blank()

	w.open(fmt.Sprintf("output %q", c.role))
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  host            = trimsuffix(google_dns_record_set." + c.role + ".name, \".\")\n")
	w.raw(w.indent() + "  region          = " + quote(region) + "\n")
	w.raw(w.indent() + "  database        = " + quote(database) + "\n")
	w.raw(w.indent() + "  username        = " + quote(mysqlAdminUser) + "\n")
	w.raw(w.indent() + "  password_secret = google_secret_manager_secret." + c.role + ".id\n")
	w.raw(w.indent() + "}\n")
	w.close()
}
