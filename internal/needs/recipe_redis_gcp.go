package needs

import (
	"fmt"
	"strings"
)

// Redis on Google Cloud: Memorystore for Valkey 8, cluster mode disabled,
// written as the provider's own resources.
//
// Reviewed 2026-12-02 against the Memorystore documentation and the provider
// at 7.46. Valkey speaks the Redis 7.2 protocol; it is where Google adds
// features (token authentication, Private Service Connect, the 99.99% SLA),
// while Memorystore for Redis stops at 7.2, puts TLS on another port and
// returns its AUTH string as an attribute Terraform keeps in state. Google
// publishes no sentence that recommends one over the other. Not applied on a
// real account yet.
//
// No module: Google's memorystore module defaults to three shards, pulls a
// second module and cannot leave the token undeclared.
//
// The password is a token Google generates (TOKEN_AUTH, user `default`).
// The recipe never declares the resource that reads it, so it is in no plan
// and no state; it is read with `gcloud` when the stack's Secret is written.
// On provider 7.x that mode is in the google-beta provider only.
//
// Unverified, each needing a first real run: the name of the first token
// (`version-1`) and the field `gcloud` prints it in; that `gcloud` has the
// command outside its alpha track (567.0.0 does not, so the alpha form is
// tried second); and which clients accept the instance's own certificate
// authority, which is why the connection says `required` and not
// `verify-full`.

const (
	gcpValkeyVersion     = "VALKEY_8_0"
	gcpCacheServiceClass = "gcp-memorystore"
	gcpTokenPrefix       = "gcp-memorystore-token:"
	gcpCacheUser         = "default"
	// The first token of a user, as the documentation names it.
	gcpFirstToken = "version-1"
)

var redisGCPClasses = map[string]string{
	"small":  "CUSTOM_PICO",    // 1.08 GB writable
	"medium": "STANDARD_SMALL", // 5.2 GB writable
	"large":  "HIGHMEM_MEDIUM", // 10.4 GB writable
}

func init() {
	register(&recipe{
		need:     "redis",
		cloud:    "gcp",
		versions: []string{"7", "7.2"},
		product:  "Memorystore for Valkey",
		reason:   "Valkey speaks the Redis 7.2 protocol and is where Google adds features. Memorystore for Redis stops at 7.2 and hands its password to Terraform's state.",
		profiles: map[string]map[string]any{
			ProfileEvaluation: {"size": "small", "backupDays": 0, "highAvailability": false, "deletionProtection": false, "maintenanceWindow": "sun 03:00"},
			ProfileSmall:      {"size": "small", "backupDays": 1, "highAvailability": false, "deletionProtection": true, "maintenanceWindow": "sun 03:00"},
			ProfileProduction: {"size": "medium", "backupDays": 7, "highAvailability": true, "deletionProtection": true, "maintenanceWindow": "sun 03:00"},
		},
		overrides: []Override{
			{Name: "size", Kind: KindEnum, Values: []string{"small", "medium", "large"}, Classes: redisGCPClasses, Help: "Memory of the cache server.", Change: EffectRestart},
			{Name: "backupDays", Kind: KindInteger, Min: 0, Max: 35, Help: "How many days of daily backups to keep. 0 keeps none: right for a cache that can be refilled.", Change: EffectOnline},
			{Name: "highAvailability", Kind: KindBoolean, Help: "A replica in a second zone that takes over when the primary fails. Twice the server price.", Change: EffectOnline},
			{Name: "deletionProtection", Kind: KindBoolean, Help: "Refuse to delete the cache until this is turned off.", Change: EffectOnline},
			{Name: "maintenanceWindow", Kind: KindWindow, Help: "The weekly hour, in UTC, when patches may be applied.", Change: EffectOnline},
		},
		fixed: []Fixed{
			{"Network", "No public address; a Private Service Connect endpoint in the cluster's network, port 6379.", "Memorystore for Valkey has no public address, and the recipe keeps it that way."},
			{"Encryption", "At rest with Google's key. TLS required; the application checks the server's certificate against the instance's own certificate authority.", "TLS can only be chosen when the cache is created."},
			{"Access", "The user `default` with a token Google generates.", "The token is never in the setup file, in a plan or in Terraform's state."},
			{"Engine", "Valkey 8.0.", "It speaks the Redis 7.2 protocol."},
			{"Shape", "One primary and at most one replica; no cluster mode.", "Cluster mode needs an application written for it."},
		},
		primaryType: "google_memorystore_instance",
		// The endpoint is made through Private Service Connect, which needs
		// the last two.
		services: []string{"memorystore.googleapis.com", "networkconnectivity.googleapis.com", "serviceconsumermanagement.googleapis.com", "compute.googleapis.com"},
		// https://docs.cloud.google.com/memorystore/docs/valkey/: a new
		// node type moves the data to new nodes
		// (about-scaling-instance-capacity), and a new engine version
		// fails over for a few seconds (upgrade-valkey-version); the rest
		// change no running node.
		effects: map[string]Effect{
			"node_type":                   EffectRestart,
			"engine_version":              EffectRestart,
			"replica_count":               EffectOnline,
			"automated_backup_config":     EffectOnline,
			"maintenance_policy":          EffectOnline,
			"deletion_protection_enabled": EffectOnline,
		},
		irreversible: []string{
			"TLS, token authentication and the shape without cluster mode are set when the cache is created.",
			"Differently never deletes the cache. Deleting it by hand loses what is in it.",
		},
		summary: func(v values, version string) string {
			parts := []string{"Memorystore for Valkey 8.0", redisGCPClasses[v.str("size")]}
			if v.on("highAvailability") {
				parts = append(parts, "replica in a second zone")
			} else {
				parts = append(parts, "one zone")
			}
			if n := v.num("backupDays"); n > 0 {
				parts = append(parts, "backups kept "+days(n))
			} else {
				parts = append(parts, "no backups")
			}
			return strings.Join(parts, ", ")
		},
		// An instance ID: 4 to 63 characters.
		name: func(req Request, role string) string { return nameWithin(req, role, 63) },
		creates: func(name string) []Resource {
			return []Resource{
				{Type: "google_memorystore_instance", Name: name, Billed: true},
				{Type: "google_network_connectivity_service_connection_policy", Name: "the network's policy for Memorystore, unless the target has one"},
			}
		},
		providers: map[string]providerPin{
			"google":      {"hashicorp/google", googleProvider},
			"google-beta": {"hashicorp/google-beta", googleProvider},
		},
		render: renderRedisGCP,
		// The token is read with a call whose IAM permission no run has shown yet,
		// and the updater is given no role that cannot be named exactly.
		noUpdater: "Differently reads its token with a call whose IAM permission is not yet verified, so the updater in the cluster is given no role for it",
		connection: func(out map[string]any) (Connection, error) {
			host, _ := out["host"].(string)
			instance, _ := out["instance"].(string)
			if host == "" || instance == "" {
				return Connection{}, fmt.Errorf("the cache's address or its name is missing from the outputs")
			}
			return Connection{
				Host: host, Port: redisPort, Username: gcpCacheUser,
				// The token is read from the instance itself; no secret store holds it.
				Password: gcpTokenPrefix + instance,
				Scheme:   "rediss",
				// The instance's own authority signs its certificate, and the
				// application checks it and the address it connected to.
				TLS:              "verify-full",
				CACertificateRef: gcpCAPrefix + instance,
			}, nil
		},
		restore:    "A cache holds nothing that cannot be refilled. With backups kept, one restores into a new cache: `gcloud memorystore instances create NEW --import-managed-backup BACKUP …`.",
		protection: "Memorystore's deletion protection",
	})
}

// gcpWeekdays are Memorystore's names for the days of the week.
var gcpWeekdays = map[string]string{"mon": "MONDAY", "tue": "TUESDAY", "wed": "WEDNESDAY", "thu": "THURSDAY", "fri": "FRIDAY", "sat": "SATURDAY", "sun": "SUNDAY"}

func renderRedisGCP(w *hcl, c renderContext) {
	v := values(c.need.Values)
	region := gcpRegion(c.req.Target.Location)
	window := v.str("maintenanceWindow")
	hour := int(window[4]-'0')*10 + int(window[5]-'0')
	replicas := 0
	if v.on("highAvailability") {
		replicas = 1
	}

	// A network has one policy per region and service class, so it belongs
	// with the target. Without one, the recipe makes it, which only one stack
	// on a network can do.
	policy := false
	for _, class := range c.req.Network.ServiceConnectionPolicies {
		policy = policy || class == gcpCacheServiceClass
	}
	if !policy {
		w.comment("Lets Memorystore put its endpoint in the cluster's subnet.")
		w.open(fmt.Sprintf("resource \"google_network_connectivity_service_connection_policy\" %q", c.role))
		w.attr("name", c.name)
		w.attr("location", region)
		w.attr("service_class", gcpCacheServiceClass)
		w.attr("network", c.req.Network.ID)
		w.open("psc_config")
		w.attr("subnetworks", []string{c.req.Network.PrivateSubnets[0]})
		w.close()
		w.close()
		w.blank()
	}

	w.open(fmt.Sprintf("resource \"google_memorystore_instance\" %q", c.role))
	w.comment("Token authentication is in the beta provider only on provider 7.")
	w.attr("provider", expr("google-beta"))
	w.blank()
	w.attr("instance_id", c.name)
	w.attr("location", region)
	w.attr("engine_version", gcpValkeyVersion)
	w.attr("node_type", redisGCPClasses[v.str("size")])
	w.blank()
	w.attr("mode", "CLUSTER_DISABLED")
	w.attr("shard_count", 1)
	w.attr("replica_count", replicas)
	w.blank()
	w.comment("Google generates the token. It is read with gcloud, never through Terraform.")
	w.attr("authorization_mode", "TOKEN_AUTH")
	w.attr("transit_encryption_mode", "SERVER_AUTHENTICATION")
	w.attr("deletion_protection_enabled", v.on("deletionProtection"))
	w.attr("labels", labels(c.req))
	w.blank()
	w.open("desired_auto_created_endpoints")
	w.attr("network", c.req.Network.ID)
	w.attr("project_id", c.req.Target.Account)
	w.close()
	if v.on("highAvailability") {
		w.open("zone_distribution_config")
		w.attr("mode", "MULTI_ZONE")
		w.close()
	}
	if days := v.num("backupDays"); days > 0 {
		w.comment("Daily, in the hour before maintenance.")
		w.open("automated_backup_config")
		w.attr("retention", fmt.Sprintf("%ds", days*24*60*60))
		w.open("fixed_frequency_schedule")
		w.open("start_time")
		w.attr("hours", (hour+23)%24)
		w.close()
		w.close()
		w.close()
	}
	w.open("maintenance_policy")
	w.open("weekly_maintenance_window")
	w.attr("day", gcpWeekdays[window[:3]])
	w.open("start_time")
	w.attr("hours", hour)
	w.close()
	w.close()
	w.close()
	if !policy {
		w.blank()
		w.attr("depends_on", []expr{expr("google_network_connectivity_service_connection_policy." + c.role)})
	}
	w.close()
	w.blank()

	w.open(fmt.Sprintf("output %q", c.role))
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  # The primary's address: an instance also has an endpoint for reading.\n")
	w.raw(w.indent() + "  host = one(flatten([\n")
	w.raw(w.indent() + "    for e in google_memorystore_instance." + c.role + ".endpoints : [\n")
	w.raw(w.indent() + "      for c in e.connections : [\n")
	w.raw(w.indent() + "        for p in c.psc_auto_connection : p.ip_address if p.connection_type == \"CONNECTION_TYPE_PRIMARY\"\n")
	w.raw(w.indent() + "      ]\n")
	w.raw(w.indent() + "    ]\n")
	w.raw(w.indent() + "  ]))\n")
	w.raw(w.indent() + "  instance = google_memorystore_instance." + c.role + ".id\n")
	w.raw(w.indent() + "}\n")
	w.close()
}
