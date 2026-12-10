package needs

import (
	"fmt"
	"strings"
)

// PostgreSQL on AWS: Amazon RDS for PostgreSQL over terraform-aws-modules/rds,
// the module and the shape of the MySQL recipe on AWS.
//
// Reviewed 2026-12-02 against the RDS user guide and the module at 7.2.2.
// Production is a Multi-AZ DB instance, for the reasons the MySQL recipe
// gives. Not applied on a real account yet.

const (
	postgresPort = 5432
	// An RDS identifier: at most 63 characters.
	awsDatabaseNameLimit = 63
)

var postgresAWSClasses = map[string]string{
	"small":  "db.t4g.medium", // 2 vCPU, 4 GiB, burstable
	"medium": "db.m7g.large",  // 2 vCPU, 8 GiB
	"large":  "db.m7g.xlarge", // 4 vCPU, 16 GiB
}

func init() {
	register(&recipe{
		need:     "postgres",
		cloud:    "aws",
		versions: postgresVersions,
		product:  "Amazon RDS for PostgreSQL",
		reason:   "Plain PostgreSQL with the provider's backups, patching and failover. Aurora is a different engine and costs more at this size.",
		profiles: map[string]map[string]any{
			ProfileEvaluation: {"size": "small", "storageGiB": 20, "backupDays": 1, "highAvailability": false, "deletionProtection": false, "maintenanceWindow": "sun 03:00"},
			ProfileSmall:      {"size": "small", "storageGiB": 20, "backupDays": 7, "highAvailability": false, "deletionProtection": true, "maintenanceWindow": "sun 03:00"},
			ProfileProduction: {"size": "medium", "storageGiB": 50, "backupDays": 14, "highAvailability": true, "deletionProtection": true, "maintenanceWindow": "sun 03:00"},
		},
		overrides: []Override{
			{Name: "size", Kind: KindEnum, Values: []string{"small", "medium", "large"}, Classes: postgresAWSClasses, Help: "Memory and CPU of the database server.", Change: EffectRestart},
			{Name: "storageGiB", Kind: KindInteger, Min: 20, Max: 1000, GrowOnly: true, Help: "Disk for data. It grows by itself up to twice this, and never shrinks.", Change: EffectOnline},
			{Name: "backupDays", Kind: KindInteger, Min: 1, Max: 35, Help: "How many days of backups to keep, for restoring to any moment in them.", Change: EffectOnline},
			{Name: "highAvailability", Kind: KindBoolean, Help: "A standby in a second zone that takes over in a minute or two. About twice the server price.", Change: EffectOnline},
			{Name: "deletionProtection", Kind: KindBoolean, Help: "Refuse to delete the database until this is turned off.", Change: EffectOnline},
			{Name: "maintenanceWindow", Kind: KindWindow, Help: "The weekly hour, in UTC, when patches may be applied.", Change: EffectOnline},
		},
		fixed: []Fixed{
			{"Network", "Private subnets only; port 5432 from what runs the stack (the cluster's nodes, or on ECS the stack's own security group) and nowhere else.", "A database with a public address is the commonest way to lose one."},
			{"Encryption", "At rest with the AWS managed key. TLS required by the server.", "Encryption at rest can only be set when the server is created."},
			{"Administrator", "RDS generates the administrator's password, keeps it in Secrets Manager and rotates it once a year.", "It is never in the setup file, in a plan or in Terraform's state."},
			{"Version", "The PostgreSQL major the release asks for, with automatic minor upgrades in the maintenance window.", "A major upgrade is a decision; a minor one is a patch."},
			{"Storage", "gp3, growing by itself.", "A full disk stops a database."},
			{"On delete", "A final snapshot is kept, except in the evaluation profile.", "Removing a stack should not remove its data without a copy."},
		},
		primaryType: "aws_db_instance",
		// https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/USER_ModifyInstance.Settings.html:
		// a new instance class or engine version takes an outage; a new
		// parameter group needs none, but its static parameters take
		// effect only after a reboot. Storage, Multi-AZ, the backup days
		// (the recipe never sets 0) and the window change with no outage.
		effects: map[string]Effect{
			"instance_class":          EffectRestart,
			"engine_version":          EffectRestart,
			"parameter_group_name":    EffectRestart,
			"allocated_storage":       EffectOnline,
			"max_allocated_storage":   EffectOnline,
			"backup_retention_period": EffectOnline,
			"multi_az":                EffectOnline,
			"deletion_protection":     EffectOnline,
			"maintenance_window":      EffectOnline,
		},
		irreversible: []string{
			"Storage only grows: it can be raised later, never lowered.",
			"Encryption at rest is set when the database is created.",
			"RDS rotates the administrator's password once a year; run `differently apply` afterwards so the stack reads the new one.",
			"Differently never deletes the database, and while deletionProtection is on RDS refuses to. Deleting it by hand keeps a final snapshot, except in the evaluation profile.",
		},
		summary: func(v values, version string) string {
			return databaseSummary("Amazon RDS for PostgreSQL "+version, postgresAWSClasses[v.str("size")], v)
		},
		name: func(req Request, role string) string { return nameWithin(req, role, awsDatabaseNameLimit) },
		creates: func(name string) []Resource {
			return []Resource{
				{Type: "aws_db_instance", Name: name, Billed: true},
				{Type: "aws_db_subnet_group", Name: name},
				{Type: "aws_db_parameter_group", Name: name},
				{Type: "aws_security_group", Name: name},
				{Type: "aws_vpc_security_group_ingress_rule", Name: name},
				{Type: "aws_secretsmanager_secret", Name: "the administrator's password, created and kept by RDS", Billed: true},
			}
		},
		providers: map[string]providerPin{"aws": {"hashicorp/aws", awsProvider}},
		render:    renderPostgresAWS,
		updater:   rdsGrant,
		connection: func(out map[string]any) (Connection, error) {
			host, _ := out["host"].(string)
			arn, _ := out["password_secret_arn"].(string)
			region, _ := out["region"].(string)
			database, _ := out["database"].(string)
			username, _ := out["username"].(string)
			if host == "" || arn == "" || region == "" {
				return Connection{}, fmt.Errorf("the database's address, region or secret is missing from the outputs")
			}
			return Connection{
				Host: host, Port: postgresPort, Database: database, Username: username,
				// The secret RDS keeps is JSON with a `password` key.
				Password:          awsSecretPrefix + arn + "#password",
				Scheme:            "postgres",
				TLS:               "verify-full",
				CACertificateURLs: awsRDSBundle(region),
			}, nil
		},
		snapshot: func(c renderContext, name string) [][]string {
			return [][]string{
				// A snapshot needs the instance available; right after a change it may still be modifying.
				{"aws", "rds", "wait", "db-instance-available", "--db-instance-identifier", c.name, "--region", c.req.Target.Location},
				{"aws", "rds", "create-db-snapshot", "--db-instance-identifier", c.name, "--db-snapshot-identifier", name, "--region", c.req.Target.Location, "--output", "json"},
				{"aws", "rds", "wait", "db-snapshot-available", "--db-snapshot-identifier", name, "--region", c.req.Target.Location},
			}
		},
		restore: "A snapshot restores into a new database, never this one: `aws rds restore-db-instance-from-db-snapshot --db-snapshot-identifier NAME --db-instance-identifier NEW --db-subnet-group-name GROUP --vpc-security-group-ids SG --db-parameter-group-name PARAMETERS --no-publicly-accessible`, with the subnet group, security group and parameter group of this database: without them the copy lands in the default network. Check the data, then point the stack at it with `existing:`.",
		// RDS keeps a manual snapshot after the database is deleted.
		snapshotOutlives: true,
		restoreRemoved:   rdsRestoreRemoved(false),
		protection:       "RDS deletion protection",
	})
}

// databaseSummary is the one line of a database recipe.
func databaseSummary(product, class string, v values) string {
	parts := []string{product, class, fmt.Sprintf("%d GiB", v.num("storageGiB"))}
	if v.on("highAvailability") {
		parts = append(parts, "standby in a second zone")
	} else {
		parts = append(parts, "one zone")
	}
	parts = append(parts, "backups kept "+days(v.num("backupDays")))
	return strings.Join(parts, ", ")
}

// databaseName is the database a recipe creates: the one asked for, or the
// stack's name.
func databaseName(c renderContext) string {
	if database := c.req.Needs[c.role].Database; database != "" {
		return database
	}
	return strings.ReplaceAll(c.req.Stack, "-", "_")
}

func renderPostgresAWS(w *hcl, c renderContext) {
	v := values(c.need.Values)
	database := databaseName(c)

	// Reachable from what runs the stack and nowhere else.
	w.open(fmt.Sprintf("resource \"aws_security_group\" %q", c.role))
	w.attr("name", c.name)
	w.attr("description", "PostgreSQL for "+c.req.Stack+", "+clientsWords(c.req))
	w.attr("vpc_id", c.req.Network.ID)
	w.close()
	w.blank()
	// On a cluster, one rule per group the nodes carry: which one that is
	// depends on how the cluster was made.
	renderClientRule(w, c, "aws_security_group."+c.role, postgresPort)
	w.blank()

	w.open(fmt.Sprintf("module %q", c.role))
	w.attr("source", awsRDSModule)
	w.attr("version", awsRDSModuleAt)
	w.blank()
	w.attr("identifier", c.name)
	w.attr("engine", "postgres")
	w.comment("The major alone: RDS chooses the minor and keeps it patched.")
	w.attr("engine_version", c.version)
	w.attr("family", "postgres"+c.version)
	w.attr("major_engine_version", c.version)
	w.attr("auto_minor_version_upgrade", true)
	w.attr("instance_class", postgresAWSClasses[v.str("size")])
	w.blank()
	w.attr("storage_type", "gp3")
	w.attr("allocated_storage", v.num("storageGiB"))
	w.attr("max_allocated_storage", v.num("storageGiB")*awsStorageCeiling)
	w.attr("storage_encrypted", true)
	w.blank()
	w.attr("db_name", database)
	w.attr("username", mysqlAdminUser)
	w.attr("port", postgresPort)
	w.comment("RDS generates the password and keeps it in Secrets Manager; state holds only the secret's ARN.")
	w.attr("manage_master_user_password", true)
	w.comment("RDS rotates it weekly unless told otherwise, which would leave the application's copy stale.")
	w.attr("manage_master_user_password_rotation", true)
	w.attr("master_user_password_rotation_automatically_after_days", awsPasswordRotationDays)
	w.blank()
	w.attr("multi_az", v.on("highAvailability"))
	w.attr("publicly_accessible", false)
	w.attr("create_db_subnet_group", true)
	w.attr("subnet_ids", c.req.Network.PrivateSubnets)
	w.attr("vpc_security_group_ids", []expr{expr("aws_security_group." + c.role + ".id")})
	w.attr("ca_cert_identifier", awsRDSCA)
	w.blank()
	w.attr("backup_retention_period", v.num("backupDays"))
	w.attr("copy_tags_to_snapshot", true)
	w.comment("The hour before maintenance: RDS refuses a backup window that overlaps it.")
	w.attr("backup_window", awsBackupWindow(v.str("maintenanceWindow")))
	w.attr("maintenance_window", awsWindow(v.str("maintenanceWindow")))
	w.comment("A change is made when it is applied, not held for the maintenance window.")
	w.attr("apply_immediately", true)
	w.attr("deletion_protection", v.on("deletionProtection"))
	w.attr("skip_final_snapshot", c.req.Profile == ProfileEvaluation)
	w.attr("final_snapshot_identifier_prefix", "final")
	w.blank()
	w.comment("A connection without TLS is refused. The default since PostgreSQL 15; the recipe does not rely on it.")
	w.raw(w.indent() + "parameters = [\n")
	w.raw(w.indent() + "  { name = \"rds.force_ssl\", value = \"1\" },\n")
	w.raw(w.indent() + "]\n")
	w.attr("create_db_option_group", false)
	w.close()
	w.blank()

	w.open(fmt.Sprintf("output %q", c.role))
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  host                = module." + c.role + ".db_instance_address\n")
	w.raw(w.indent() + "  database            = " + quote(database) + "\n")
	w.raw(w.indent() + "  username            = " + quote(mysqlAdminUser) + "\n")
	w.raw(w.indent() + "  password_secret_arn = module." + c.role + ".db_instance_master_user_secret_arn\n")
	w.raw(w.indent() + "  region              = " + quote(c.req.Target.Location) + "\n")
	w.raw(w.indent() + "}\n")
	w.close()
}
