package needs

import (
	"fmt"
	"strings"
)

// Redis on AWS: Amazon ElastiCache for Valkey 8 over
// terraform-aws-modules/elasticache.
//
// Reviewed 2026-12-02 against the ElastiCache user guide, the module at
// 1.11.2 and hashicorp/aws 6.74 (docs/research/need-recipes.md). Valkey
// speaks the Redis 7.2 protocol and is what AWS prices lowest and develops.
// One primary, with a replica in a second zone when highly available; no
// cluster mode, which an application must be written for.
//
// The user and its group are the recipe's own resources: the module's
// user-group submodule passes `passwords`, which Terraform keeps in state.
// Here the password is generated as an ephemeral value and written through
// write-only arguments to the user and to Secrets Manager, so it is in no
// plan and no state.

const (
	awsCacheModule   = "terraform-aws-modules/elasticache/aws"
	awsCacheModuleAt = "1.11.2"
	randomProvider   = "~> 3.7"
	valkeyVersion    = "8.2"
	valkeyFamily     = "valkey8"
	redisPort        = 6379
	redisUser        = "app"
	// ElastiCache IDs: at most 40 characters and no double hyphen.
	awsCacheNameLimit = 40
)

var redisAWSClasses = map[string]string{
	"small":  "cache.t4g.small", // 1.37 GiB, burstable
	"medium": "cache.m7g.large", // 6.38 GiB
	"large":  "cache.r7g.large", // 13.07 GiB
}

func init() {
	register(&recipe{
		need:     "redis",
		cloud:    "aws",
		versions: []string{"7", "7.2"},
		product:  "Amazon ElastiCache for Valkey",
		reason:   "Valkey speaks the Redis 7.2 protocol, and on ElastiCache it costs less than Redis OSS and is the engine AWS develops.",
		profiles: map[string]map[string]any{
			ProfileEvaluation: {"size": "small", "backupDays": 0, "highAvailability": false, "maintenanceWindow": "sun 03:00"},
			ProfileSmall:      {"size": "small", "backupDays": 1, "highAvailability": false, "maintenanceWindow": "sun 03:00"},
			ProfileProduction: {"size": "medium", "backupDays": 7, "highAvailability": true, "maintenanceWindow": "sun 03:00"},
		},
		overrides: []Override{
			{Name: "size", Kind: KindEnum, Values: []string{"small", "medium", "large"}, Classes: redisAWSClasses, Help: "Memory of the cache server.", Change: EffectRestart},
			{Name: "backupDays", Kind: KindInteger, Min: 0, Max: 35, Help: "How many days of daily snapshots to keep. 0 keeps none: right for a cache that can be refilled.", Change: EffectOnline},
			{Name: "highAvailability", Kind: KindBoolean, Help: "A replica in a second zone that takes over in under a minute. Twice the server price.", Change: EffectOnline},
			{Name: "maintenanceWindow", Kind: KindWindow, Help: "The weekly hour, in UTC, when patches may be applied.", Change: EffectOnline},
		},
		fixed: []Fixed{
			{"Network", "Private subnets only; port 6379 from what runs the stack (the cluster's nodes, or on ECS the stack's own security group) and nowhere else.", "ElastiCache has no public address, and the recipe keeps it that way."},
			{"Encryption", "At rest with the AWS managed key. TLS required.", "Both can only be chosen when the cache is created."},
			{"Access", "One user with a generated password, kept in Secrets Manager. No default user.", "The password is never in the setup file, in a plan or in Terraform's state."},
			{"Engine", "Valkey 8, with automatic minor upgrades in the maintenance window.", "It speaks the Redis 7.2 protocol; Redis OSS on ElastiCache costs more."},
			{"Shape", "One primary and at most one replica; no cluster mode.", "Cluster mode needs an application written for it."},
		},
		primaryType: "aws_elasticache_replication_group",
		// https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/:
		// scaling the node type is online but drops connections at the
		// switch (Scaling.RedisReplGrps.html), and an engine upgrade fails
		// over (VersionManagement-upgrade-considerations.html); replicas
		// (increase-decrease-replica-count.html), backups
		// (backups-automatic.html) and the window (Clusters.Modify.html)
		// change online.
		effects: map[string]Effect{
			"node_type":                EffectRestart,
			"engine_version":           EffectRestart,
			"num_cache_clusters":       EffectOnline,
			"multi_az_enabled":         EffectOnline,
			"snapshot_retention_limit": EffectOnline,
			"maintenance_window":       EffectOnline,
		},
		irreversible: []string{
			"Encryption at rest and in transit are set when the cache is created.",
			"Differently never deletes the cache. Deleting it by hand loses what is in it.",
		},
		summary: func(v values, version string) string {
			parts := []string{"Amazon ElastiCache for Valkey " + valkeyVersion, redisAWSClasses[v.str("size")]}
			if v.on("highAvailability") {
				parts = append(parts, "replica in a second zone")
			} else {
				parts = append(parts, "one zone")
			}
			if n := v.num("backupDays"); n > 0 {
				parts = append(parts, "snapshots kept "+days(n))
			} else {
				parts = append(parts, "no snapshots")
			}
			return strings.Join(parts, ", ")
		},
		creates: func(name string) []Resource {
			name = awsCacheName(name)
			return []Resource{
				{Type: "aws_elasticache_replication_group", Name: name, Billed: true},
				{Type: "aws_elasticache_subnet_group", Name: name},
				{Type: "aws_elasticache_parameter_group", Name: name},
				{Type: "aws_elasticache_user", Name: name},
				{Type: "aws_elasticache_user_group", Name: name},
				{Type: "aws_security_group", Name: name},
				{Type: "aws_vpc_security_group_ingress_rule", Name: name},
				{Type: "aws_secretsmanager_secret", Name: "the cache user's password", Billed: true},
			}
		},
		providers: map[string]providerPin{
			"aws":    {"hashicorp/aws", awsProvider},
			"random": {"hashicorp/random", randomProvider},
		},
		render:  renderRedisAWS,
		updater: elastiCacheGrant,
		connection: func(out map[string]any) (Connection, error) {
			host, _ := out["host"].(string)
			arn, _ := out["password_secret_arn"].(string)
			username, _ := out["username"].(string)
			if host == "" || arn == "" {
				return Connection{}, fmt.Errorf("the cache's address or its secret is missing from the outputs")
			}
			return Connection{
				Host: host, Port: redisPort, Username: username,
				// The secret holds the password and nothing else.
				Password: awsSecretPrefix + arn,
				Scheme:   "rediss",
				// ElastiCache's certificates come from AWS Certificate
				// Manager and chain to the Amazon Trust Services roots.
				TLS:               "verify-full",
				CACertificateURLs: amazonTrustRoots,
			}, nil
		},
		restore:    "A cache holds nothing that cannot be refilled. With snapshots kept, one restores into a new cache: `aws elasticache create-replication-group --snapshot-name NAME …`.",
		protection: "not protected against deletion: ElastiCache offers no deletion protection",
	})
}

// awsCacheName fits a role's shared name into ElastiCache's rules.
func awsCacheName(name string) string {
	for strings.Contains(name, "--") {
		name = strings.ReplaceAll(name, "--", "-")
	}
	return shorten(name, awsCacheNameLimit)
}

func renderRedisAWS(w *hcl, c renderContext) {
	v := values(c.need.Values)
	name := awsCacheName(c.name)
	ha := v.on("highAvailability")
	nodes := 1
	if ha {
		nodes = 2
	}

	w.open(fmt.Sprintf("resource \"aws_security_group\" %q", c.role))
	w.attr("name", c.name)
	w.attr("description", "Valkey for "+c.req.Stack+", "+clientsWords(c.req))
	w.attr("vpc_id", c.req.Network.ID)
	w.close()
	w.blank()
	renderClientRule(w, c, "aws_security_group."+c.role, redisPort)
	w.blank()

	w.comment("Generated on each run and kept nowhere by Terraform. It is written only when a version below changes.")
	w.open(fmt.Sprintf("ephemeral \"random_password\" %q", c.role))
	w.attr("length", 32)
	w.attr("special", false)
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"aws_secretsmanager_secret\" %q", c.role))
	w.attr("name_prefix", name+"-")
	w.attr("description", "Password of the cache user of stack "+c.req.Stack)
	w.attr("recovery_window_in_days", 7)
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"aws_secretsmanager_secret_version\" %q", c.role))
	w.attr("secret_id", expr("aws_secretsmanager_secret."+c.role+".id"))
	w.attr("secret_string_wo", expr("ephemeral.random_password."+c.role+".result"))
	w.attr("secret_string_wo_version", 1)
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"aws_elasticache_user\" %q", c.role))
	w.attr("user_id", name)
	w.attr("user_name", redisUser)
	w.attr("engine", "valkey")
	w.attr("access_string", "on ~* &* +@all")
	w.attr("passwords_wo", expr("ephemeral.random_password."+c.role+".result"))
	w.attr("passwords_wo_version", 1)
	w.close()
	w.blank()
	w.open(fmt.Sprintf("resource \"aws_elasticache_user_group\" %q", c.role))
	w.attr("engine", "valkey")
	w.attr("user_group_id", name)
	w.attr("user_ids", []expr{expr("aws_elasticache_user." + c.role + ".user_id")})
	w.close()
	w.blank()

	w.open(fmt.Sprintf("module %q", c.role))
	w.attr("source", awsCacheModule)
	w.attr("version", awsCacheModuleAt)
	w.blank()
	w.attr("replication_group_id", name)
	w.attr("description", "Valkey for "+c.req.Stack)
	w.attr("engine", "valkey")
	w.attr("engine_version", valkeyVersion)
	w.attr("node_type", redisAWSClasses[v.str("size")])
	w.attr("port", redisPort)
	w.blank()
	w.attr("cluster_mode_enabled", false)
	w.attr("num_cache_clusters", nodes)
	w.attr("multi_az_enabled", ha)
	w.attr("automatic_failover_enabled", ha)
	w.blank()
	w.attr("transit_encryption_enabled", true)
	w.attr("at_rest_encryption_enabled", true)
	w.attr("user_group_ids", []expr{expr("aws_elasticache_user_group." + c.role + ".user_group_id")})
	w.blank()
	w.attr("create_security_group", false)
	w.attr("security_group_ids", []expr{expr("aws_security_group." + c.role + ".id")})
	w.attr("subnet_group_name", name)
	w.attr("subnet_ids", c.req.Network.PrivateSubnets)
	w.blank()
	w.attr("create_parameter_group", true)
	w.attr("parameter_group_name", name)
	w.attr("parameter_group_family", valkeyFamily)
	w.blank()
	w.attr("snapshot_retention_limit", v.num("backupDays"))
	w.attr("maintenance_window", awsWindow(v.str("maintenanceWindow")))
	w.attr("auto_minor_version_upgrade", true)
	w.comment("A change is made when it is applied, not held for the maintenance window.")
	w.attr("apply_immediately", true)
	w.close()
	w.blank()

	w.open(fmt.Sprintf("output %q", c.role))
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  host                = module." + c.role + ".replication_group_primary_endpoint_address\n")
	w.raw(w.indent() + "  username            = " + quote(redisUser) + "\n")
	w.raw(w.indent() + "  password_secret_arn = aws_secretsmanager_secret." + c.role + ".arn\n")
	w.raw(w.indent() + "}\n")
	w.close()
}

// elastiCacheGrant is the cache's: read the password the recipe keeps in
// Secrets Manager. The name is a prefix with Terraform's suffix after it, so
// the secret must also carry the stack's own tags.
func elastiCacheGrant(c renderContext) *grant {
	return &grant{
		does: "read its password",
		aws: []AWSStatement{{
			Sid: sid(c.role, "Password"), Effect: "Allow", Action: []string{"secretsmanager:GetSecretValue"},
			Resource: []string{awsARN(c.req, "secretsmanager", "secret:"+c.name+"-*")},
			Condition: map[string]map[string]string{"StringEquals": {
				"secretsmanager:ResourceTag/differently-installation": c.req.Installation,
				"secretsmanager:ResourceTag/differently-stack":        c.req.Stack,
			}},
		}},
	}
}
