package needs

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var nameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,38}[a-z0-9]$|^[a-z]$`)

// Effect is what changing a setting later does to the running need.
type Effect string

const (
	EffectOnline  Effect = "online"  // no interruption
	EffectRestart Effect = "restart" // a restart or failover
	EffectReplace Effect = "replace" // a new, empty one
)

// Override kinds. No free text reaches a cloud API.
const (
	KindEnum    = "enum"
	KindInteger = "integer"
	KindBoolean = "boolean"
	KindWindow  = "window" // a day and an hour, UTC: "sun 03:00"
)

// Override is one setting a customer may change.
type Override struct {
	Name string
	Kind string
	Help string
	// Enum: the names offered, in order, and what each means on this cloud
	// (an instance class).
	Values  []string
	Classes map[string]string
	// Integer limits. GrowOnly refuses a smaller value than the current one;
	// the engine cannot see the current one, so the cloud's refusal stands.
	Min, Max int
	GrowOnly bool
	// Change is what changing it later does.
	Change Effect
}

// Fixed is a setting that is part of the recipe and is not offered.
type Fixed struct {
	Setting string
	Value   string
	Why     string
}

// Resource is something a recipe creates, named as Terraform names it.
type Resource struct {
	Type   string
	Name   string
	Billed bool // costs money while it exists
}

// recipe is one reviewed way to supply a need on a cloud.
type recipe struct {
	need     string
	cloud    string
	versions []string // majors it can supply
	// grantsStack says the need grants on its resource to the stack
	// identity (identity.go), which then exists.
	grantsStack bool
	product     string
	reason      string
	// profiles gives every override a value in every profile supported.
	profiles  map[string]map[string]any
	overrides []Override
	fixed     []Fixed
	// primaryType is the resource whose changes decide the effect of a plan.
	primaryType string
	// effects says what a change to an attribute of primaryType does.
	effects      map[string]Effect
	irreversible []string
	// check refuses values that are each valid and cannot go together.
	check   func(v values, at string) error
	summary func(v values, version string) string
	creates func(name string) []Resource
	// name is the name the role's resources share, for a recipe whose cloud
	// allows fewer or more characters than resourceName gives.
	name func(req Request, role string) string
	// render writes the role's part of main.tf.
	render func(w *hcl, c renderContext)
	// providers are the required_providers entries the recipe needs.
	providers map[string]providerPin
	// connection turns the role's Terraform output into connection values.
	connection func(out map[string]any) (Connection, error)
	// snapshot returns the commands that take a snapshot named name, the
	// last of which returns when it is complete.
	snapshot func(c renderContext, name string) [][]string
	restore  string
	// What becomes of a snapshot once the need itself is deleted, as
	// differently remove deletes it. snapshotOutlives says the cloud keeps
	// it as it is (RDS); keepSnapshots are the commands that make the
	// cloud keep it, run before the delete (Cloud SQL). With neither, the
	// cloud deletes a need's backups with it (Azure's flexible servers).
	// restoreRemoved says how to restore one once the need is gone.
	snapshotOutlives bool
	keepSnapshots    func(c renderContext) [][]string
	restoreRemoved   func(c renderContext) string
	// registrations are the Azure resource providers the recipe uses. A
	// subscription that never used one refuses the first create, and the
	// generated files register none, so an apply registers them first.
	registrations []string
	// services are the Google Cloud APIs the recipe uses. A project where
	// one is off refuses the first create, and the generated files turn none
	// on, so an apply turns them on first, as cluster creation does.
	services []string
	// updater is what the stack's updater in its cluster may do with the
	// need (updater.go). A recipe without one says why in noUpdater, and
	// the updater in the cluster is refused for the stack.
	updater   func(c renderContext) *grant
	noUpdater string
	// protection is what refuses to delete the need while its
	// deletionProtection override is on, such as "RDS deletion protection".
	// A recipe without the override says here why there is none.
	protection string
}

type providerPin struct{ source, version string }

// values are a recipe's overrides, resolved and checked.
type values map[string]any

func (v values) str(name string) string { s, _ := v[name].(string); return s }
func (v values) num(name string) int    { n, _ := v[name].(int); return n }
func (v values) on(name string) bool    { b, _ := v[name].(bool); return b }

// days is a number of days in words: "1 day", "7 days".
func days(n int) string {
	if n == 1 {
		return "1 day"
	}
	return fmt.Sprintf("%d days", n)
}

var recipes []*recipe

func register(r *recipe) { recipes = append(recipes, r) }

// AzureRegistrations are the Azure resource providers every Azure recipe
// uses, sorted: what an identity that applies any of them must be able to
// register, and whose resources it creates (a bootstrap's runner).
func AzureRegistrations() []string { return azureRegistrations(false) }

// AzureRunnerRegistrations are the resource providers of the Azure recipes
// a bootstrap's runner may apply, sorted: whose resources it creates. A
// recipe that grants the stack identity a role is not one, since the runner
// may assign none (checkBlobRole), so nothing of its own provider is given
// to the runner for it.
func AzureRunnerRegistrations() []string { return azureRegistrations(true) }

func azureRegistrations(runner bool) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range recipes {
		if r.cloud != "azure" || (runner && r.grantsStack) {
			continue
		}
		for _, namespace := range r.registrations {
			if !seen[namespace] {
				seen[namespace] = true
				out = append(out, namespace)
			}
		}
	}
	sort.Strings(out)
	return out
}

// decline is a need a cloud's own services cannot meet, or one Differently
// does not meet there yet, as against one whose recipe is simply missing:
// the refusal says why and what to do instead.
type decline struct{ need, cloud, why, fix string }

var declines []decline

func findDecline(need, cloud string) *decline {
	for i, d := range declines {
		if d.need == need && d.cloud == cloud {
			return &declines[i]
		}
	}
	return nil
}

func findRecipe(need, cloud string) *recipe {
	for _, r := range recipes {
		if r.need == need && r.cloud == cloud {
			return r
		}
	}
	return nil
}

// defaultProvider is the profile's choice when a need names none.
func defaultProvider(profile string) string {
	if profile == ProfileEvaluation {
		return ProviderContainer
	}
	return ProviderManaged
}

func resolveNeed(req Request, role string) (ResolvedNeed, error) {
	n := req.Needs[role]
	at := fmt.Sprintf("stacks.%s.needs.%s", req.Stack, role)
	if !nameRE.MatchString(role) || strings.Contains(role, "--") {
		return ResolvedNeed{}, refuse("", "%s: a need's name must be lower-case letters, digits and hyphens.", at)
	}
	out := ResolvedNeed{Role: role, Type: n.Type, Version: n.Version}
	if n.Database != "" && !databaseRE.MatchString(n.Database) {
		return out, refuse("Use letters, digits and underscores, starting with a letter.", "%s: %q is not a database name.", at, n.Database)
	}
	if n.Existing != "" {
		if n.Provider != "" || len(n.Overrides) > 0 {
			return out, refuse("Keep `existing` and remove the rest, or remove `existing`.", "%s: `existing` cannot be set with `provider` or overrides.", at)
		}
		if !credentialRefRE.MatchString(n.Existing) {
			return out, refuse("Use env:NAME, file:/path or secret:NAME.", "%s.existing must be a credential reference, never a value.", at)
		}
		out.Provider, out.Existing = ProviderExisting, n.Existing
		return out, nil
	}
	out.Provider = n.Provider
	if out.Provider == "" {
		out.Provider = defaultProvider(req.Profile)
	}
	switch out.Provider {
	case ProviderContainer:
		if len(n.Overrides) > 0 {
			return out, refuse("Remove them, or set `provider: managed`.", "%s: the bundled %s takes no overrides (%s).", at, n.Type, strings.Join(sortedKeys(n.Overrides), ", "))
		}
		if isDatabase(n.Type) && req.Profile != ProfileEvaluation {
			return out, refuse("Choose `provider: managed`, or `existing:` for one you already run.", "%s: the bundled database has no backups, so it is not offered for the %s profile.", at, req.Profile)
		}
		return out, nil
	case ProviderManaged:
	default:
		return out, refuse("Use managed, container or `existing:`.", "%s: there is no provider %q yet.", at, out.Provider)
	}

	if req.Target.Cloud == "" {
		return out, refuse("Use the one the chart bundles (`provider: container`), or `existing:`.", "%s: target %s has no cloud, so there is no managed %s.", at, req.Target.Name, n.Type)
	}
	if d := findDecline(n.Type, req.Target.Cloud); d != nil {
		return out, refuse(d.fix, "%s: %s", at, d.why)
	}
	r := findRecipe(n.Type, req.Target.Cloud)
	if r == nil {
		return out, refuse("Until there is one, use `existing:` or `provider: container`.", "%s: there is no recipe yet for %s on %s.", at, n.Type, req.Target.Cloud)
	}
	version := n.Version
	if version == "" {
		version = r.versions[0]
	}
	if !contains(r.versions, version) {
		return out, refuse("Ask for one of these, or use `existing:`.", "%s: the %s recipe on %s supplies %s, not %s.", at, n.Type, req.Target.Cloud, strings.Join(r.versions, " or "), version)
	}
	base, ok := r.profiles[req.Profile]
	if !ok {
		return out, refuse("", "%s: the %s recipe on %s has no %s profile.", at, n.Type, req.Target.Cloud, req.Profile)
	}
	vals := values{}
	for k, v := range base {
		vals[k] = v
	}
	for _, name := range sortedKeys(n.Overrides) {
		o := r.override(name)
		if o == nil {
			msg := fmt.Sprintf("%s.%s: not an override of %s on %s (overrides: %s).", at, name, n.Type, req.Target.Cloud, strings.Join(r.overrideNames(), ", "))
			return out, &Refusal{Message: msg, Fix: "A setting that is not an override is fixed by the recipe; for full control, run your own and use `existing:`."}
		}
		v, err := o.check(n.Overrides[name])
		if err != nil {
			return out, refuse(err.Error(), "%s.%s is not valid.", at, name)
		}
		vals[name] = v
		out.Overridden = append(out.Overridden, name)
	}
	if err := r.checkCombination(vals, at); err != nil {
		return out, err
	}
	if r.check != nil {
		if err := r.check(vals, at); err != nil {
			return out, err
		}
	}
	out.Version = version
	out.Product = r.product
	out.Reason = r.reason
	out.Values = vals
	out.Overrides = r.overrides
	out.Fixed = r.fixed
	out.Irreversible = r.irreversible
	out.Summary = r.summary(vals, version)
	out.Protection = r.protectionWords(vals)
	out.Creates = r.creates(r.nameOf(req, role))
	if n.Type == ObjectStorage {
		// A bucket's name is global, so the bucket's resources also carry the
		// account or project; the IAM user or service account keeps its own.
		for i := range out.Creates {
			switch t := out.Creates[i].Type; {
			case strings.HasPrefix(t, "aws_s3_"):
				out.Creates[i].Name = awsBucketName(req, role)
			case strings.HasPrefix(t, "google_storage_bucket"):
				out.Creates[i].Name = gcsBucketName(req, role)
			}
		}
		// Every bucket is granted to the stack's identity: on Google Cloud
		// it always exists, because it holds the bucket's HMAC key; on AWS
		// it exists when the application has a service account to take it.
		if id, ok := stackIdentity(req); ok {
			out.Creates = append(out.Creates, Resource{Type: id.kind, Name: id.name})
		}
	}
	return out, nil
}

// protectionWords say whether the need is protected against deletion, and
// by what.
func (r *recipe) protectionWords(vals values) string {
	on, offered := vals["deletionProtection"].(bool)
	switch {
	case !offered:
		return r.protection
	case on && r.protection != "":
		return "protected against deletion by " + r.protection
	case on:
		return "protected against deletion"
	default:
		return "not protected against deletion"
	}
}

// checkCombination refuses values that are each valid and cannot go together.
func (r *recipe) checkCombination(v values, at string) error {
	if _, has := v["backupDays"]; has && isDatabase(r.need) && v.num("backupDays") == 0 {
		return refuse("Use 1 or more.", "%s.backupDays: a managed database always keeps backups.", at)
	}
	return nil
}

func (r *recipe) override(name string) *Override {
	for i := range r.overrides {
		if r.overrides[i].Name == name {
			return &r.overrides[i]
		}
	}
	return nil
}

func (r *recipe) overrideNames() []string {
	names := make([]string, len(r.overrides))
	for i, o := range r.overrides {
		names[i] = o.Name
	}
	return names
}

var windowRE = regexp.MustCompile(`^(mon|tue|wed|thu|fri|sat|sun) ([01][0-9]|2[0-3]):00$`)

// check returns the value in the override's own type, or why it is refused.
func (o *Override) check(raw any) (any, error) {
	switch o.Kind {
	case KindEnum:
		s, ok := raw.(string)
		if !ok || !contains(o.Values, s) {
			return nil, fmt.Errorf("Use one of: %s.", strings.Join(o.Values, ", "))
		}
		return s, nil
	case KindInteger:
		n, ok := toInt(raw)
		if !ok || n < o.Min || n > o.Max {
			return nil, fmt.Errorf("Use a whole number from %d to %d.", o.Min, o.Max)
		}
		return n, nil
	case KindBoolean:
		b, ok := raw.(bool)
		if !ok {
			return nil, fmt.Errorf("Use true or false.")
		}
		return b, nil
	case KindWindow:
		s, ok := raw.(string)
		if !ok || !windowRE.MatchString(s) {
			return nil, fmt.Errorf(`Use a day and an hour in UTC, such as "sun 03:00".`)
		}
		return s, nil
	}
	return nil, fmt.Errorf("The recipe declares an unknown kind %q.", o.Kind)
}

func toInt(raw any) (int, bool) {
	switch n := raw.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case uint64:
		return int(n), true
	case float64:
		if n == float64(int(n)) {
			return int(n), true
		}
	}
	return 0, false
}

var databaseRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,62}$`)

var credentialRefRE = regexp.MustCompile(`^(env:[A-Za-z_][A-Za-z0-9_]*|file:/.+|secret:[A-Za-z0-9][A-Za-z0-9._-]*)$`)

// resourceName is the name a role's resources share: installation, target,
// stack and role. The target keeps two targets in one account apart, the
// stack two stacks on one target.
func resourceName(req Request, role string) string {
	return shorten(req.Installation+"-"+req.Target.Name+"-"+req.Stack+"-"+role, 60)
}

// nameOf is the name a role's resources share under this recipe.
func (r *recipe) nameOf(req Request, role string) string {
	if r.name != nil {
		return r.name(req, role)
	}
	return resourceName(req, role)
}

// nameWithin is resourceName for a cloud whose limit is not 60 characters.
func nameWithin(req Request, role string, limit int) string {
	return shorten(req.Installation+"-"+req.Target.Name+"-"+req.Stack+"-"+role, limit)
}

// isDatabase reports whether a need type holds data that must be backed up.
func isDatabase(needType string) bool {
	return needType == "mysql" || needType == "postgres"
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// cloudSQLRestoreRemoved says how to restore a backup of a Cloud SQL
// instance that is deleted, which the project keeps once the instance was
// set to keep its backups.
func cloudSQLRestoreRemoved(c renderContext) string {
	return fmt.Sprintf("Cloud SQL keeps it in project %[1]s after instance %[2]s is deleted, until you delete it: `gcloud sql backups list --project %[1]s --filter=instance:%[2]s` names it, and `gcloud sql backups restore BACKUP --restore-instance NEW --project %[1]s` restores it into a new instance. Check the data, then point the stack at it with `existing:`.",
		c.req.Target.Account, c.name)
}

// rdsRestoreRemoved says how to restore a snapshot of an RDS database that
// is deleted, with the network and parameters the stack's own had: they go
// with it. tls says the database required TLS through its parameter group.
func rdsRestoreRemoved(tls bool) func(c renderContext) string {
	return func(c renderContext) string {
		parameters := "a parameter group of your own"
		if tls {
			parameters = "a parameter group with require_secure_transport = 1"
		}
		return fmt.Sprintf("RDS keeps it after the database is deleted, until you delete it (`aws rds delete-db-snapshot --db-snapshot-identifier NAME --region %[1]s`). It restores into a new database: `aws rds restore-db-instance-from-db-snapshot --db-snapshot-identifier NAME --db-instance-identifier NEW --db-subnet-group-name GROUP --vpc-security-group-ids SG --db-parameter-group-name PARAMETERS --no-publicly-accessible --region %[1]s`, with a subnet group and security group of your network and %[2]s: the stack's went with the database. Check the data, then point the stack at it with `existing:`.",
			c.req.Target.Location, parameters)
	}
}
