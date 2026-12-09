package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/cloudrun"
	"github.com/different-ai/differently/internal/platform/containerapps"
)

// How a stack runs, in the local console, for a person who need not know
// Kubernetes. The page leads with four choices made for them: where the
// stack runs, the services it uses, its network and its cloud identity,
// each worked out by the code `differently diff` runs, each with a one-line
// reason. Behind one Customize click are the same fields as the stack's
// entry in differently.yaml, and only those this build can honor: a
// platform that is not built is named as coming, never offered.

// consoleStackSetup is how one stack runs, and what Customize offers.
type consoleStackSetup struct {
	// Lines are the choices made for the person, in order: where it runs,
	// the services, the network, the identity.
	Lines []consoleSetupLine `json:"lines"`
	// Cluster says the stack runs on a Kubernetes cluster, so the page may
	// name Kubernetes things for it.
	Cluster bool `json:"cluster"`
	// RunsOn is the entry's runsOn, "" when the rules choose.
	RunsOn string `json:"runsOn"`
	// Places are what runsOn can be, the first leaving it to the rules.
	Places []consoleSetupPlace `json:"places"`
	// Network is the target's network in words, with where it is set.
	Network *consoleSetupLine `json:"network,omitempty"`
	// Scaling says how the chart scales each service, and ScalingNote what
	// sets it.
	Scaling     []string `json:"scaling"`
	ScalingNote string   `json:"scalingNote"`
	// Files is how the files of the chart's claims are backed up on a
	// container service. Nil on a cluster and for a chart that claims none.
	Files *consoleSetupFiles `json:"files,omitempty"`
	// Coming are the settings this build does not have yet.
	Coming []string `json:"coming"`
}

// consoleSetupFiles is the setup file's storage.backupDays: how many days
// each daily backup of the files is kept. Set says the file names it;
// otherwise Days is the service's own default.
type consoleSetupFiles struct {
	Days int  `json:"days"`
	Set  bool `json:"set"`
	Max  int  `json:"max"`
}

// consoleSetupLine is one choice: the answer, and why in one line.
type consoleSetupLine struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Text  string `json:"text"`
	Why   string `json:"why"`
	// Detail is the mechanism, kept under details: what `differently diff`
	// prints, or the setup file's key.
	Detail string `json:"detail,omitempty"`
	// Unknown says the answer is not known; Text says which detail.
	Unknown bool `json:"unknown,omitempty"`
	// Problem says the stack cannot be deployed as this line stands.
	Problem bool `json:"problem,omitempty"`
}

// consoleSetupPlace is one value runsOn can take.
type consoleSetupPlace struct {
	Value string `json:"value"`
	Title string `json:"title"`
	Note  string `json:"note,omitempty"`
	// Coming says this build has not got it yet.
	Coming bool `json:"coming,omitempty"`
	consoleRefusal
}

// consoleRefusal is why a choice is not offered, in the one shape every
// such choice of the console has: the reason as the code that refuses it
// says it, the one setting to change, and what leaving it costs.
type consoleRefusal struct {
	// Off says why it cannot be chosen.
	Off string `json:"off,omitempty"`
	// Change is the one change after which it can be: "" when the page
	// knows none.
	Change string `json:"change,omitempty"`
	// Cost is what the stack needs for as long as nothing changes, when
	// that is billed and nothing else asks for it.
	Cost string `json:"cost,omitempty"`
}

// stackSetupFacts is what the setup lines read of the chart, from the
// engine that read it. The page is not sent it as it is.
type stackSetupFacts struct {
	// read says the chart's description was read and planned.
	read bool
	// profile is the profile the planner used.
	profile string
	// serviceAccount is the Kubernetes service account the chart's pods
	// run as, "" when the description names none.
	serviceAccount string
	// grants says a managed need grants to the stack identity; identity
	// that one is made on a cluster. identityProblem is why the managed
	// needs could not be resolved together.
	grants, identity bool
	identityProblem  string
	// report is the chart's check, made for the stack's own profile and
	// parts; nil when it was not checked.
	report *chart.Report
	parts  []string
	// partsOff are the parts the stack turns on that keep it off its
	// cloud's container service, when a part is what does.
	partsOff []string
}

var needWords = map[string]string{"mysql": "MySQL", "postgres": "PostgreSQL", "redis": "Redis", "objectStorage": "object storage", "sandboxes": "sandboxes"}

// identityWords is the stack identity on each cloud, in words.
var identityWords = map[string]string{"aws": "IAM role", "gcp": "Google service account", "azure": "managed identity"}

// serviceWords are the console's words for one container service.
type serviceWords struct {
	// takes says what takes the stack identity there: the service attaches
	// it to everything it runs for the stack, whatever the needs grant
	// (needs.Request.Platform).
	takes string
	// joins and behind say which of the target's existing pieces the
	// stacks join there (manifest.Existing): "" for none.
	joins, behind func(e manifest.Existing) string
	// reuse is reusing those pieces, listed as coming while the service is
	// not built.
	reuse string
}

// containerServices are the words for each container service. The page
// shows one only once platformBuilt says this build can deploy there, so a
// platform's arrival needs nothing here.
var containerServices = map[platform.Name]serviceWords{
	platform.ECS: {
		takes: "every task runs as",
		joins: func(e manifest.Existing) string {
			if e.ECSCluster == "" {
				return ""
			}
			return "in your ECS cluster " + e.ECSCluster
		},
		behind: func(e manifest.Existing) string {
			_, balancer, ok := strings.Cut(manifest.ListenerLoadBalancer(e.Listener), ":loadbalancer/app/")
			if !ok {
				return ""
			}
			name, _, _ := strings.Cut(balancer, "/")
			return "behind your load balancer " + name
		},
		reuse: "Reusing an ECS cluster or an Application Load Balancer you already run.",
	},
	platform.CloudRun: {takes: "every service and job runs as"},
	platform.ContainerApps: {
		takes: "every app and job carries",
		joins: func(e manifest.Existing) string {
			if e.ContainerAppsEnvironment == "" {
				return ""
			}
			return "in your Container Apps environment " + path.Base(e.ContainerAppsEnvironment)
		},
		reuse: "Reusing a Container Apps environment you already run.",
	},
}

// existingOn says what one of the target's existing pieces is on platform
// n, through part (joins or behind): "" when the target names none there.
func existingOn(t manifest.Target, n platform.Name, part func(serviceWords) func(manifest.Existing) string) string {
	w, ok := containerServices[n]
	if !ok || t.Existing == nil || part(w) == nil {
		return ""
	}
	return part(w)(*t.Existing)
}

// stackChoice is where the rules run the stack, as diff chooses it, and
// the entry with the platform its needs are planned for: the chosen one
// when this build can deploy it there, otherwise a cluster's planning, as
// before there was a choice. The choice is nil when m, the setup file as
// its loader reads it, is nil or has no such stack.
func stackChoice(ctx context.Context, m *manifest.Manifest, file string, e consoleStackEntry) (consoleStackEntry, *platform.Choice) {
	s, ok := consoleStack(m, e)
	if !ok {
		return e, nil
	}
	c := chooseStackPlatform(ctx, m, e.Name, func(stack string) (*stackWork, error) {
		return readStackChart(ctx, m, file, stack, nil, nil, nil)
	})
	if platform.Problem(manifest.PlatformStack(m, s)) == "" && platform.Refusal(c, platformBuilt) == "" {
		e.On = c.Platform
	}
	return e, &c
}

// consoleStack is the entry as the setup file's loader read it.
func consoleStack(m *manifest.Manifest, e consoleStackEntry) (chart.Stack, bool) {
	if m == nil || e.Problem != "" {
		return chart.Stack{}, false
	}
	s, ok := m.Stacks[e.Name]
	return s, ok
}

// stackSetupOf works out how a stack runs. m is the setup file as its
// loader reads it; when it does not load, loadErr says why and where the
// stack runs is not known. c is stackChoice's.
func stackSetupOf(m *manifest.Manifest, loadErr error, e consoleStackEntry, d consoleStackDescription, c *platform.Choice) *consoleStackSetup {
	s := e.Stack
	out := &consoleStackSetup{RunsOn: string(s.RunsOn), Scaling: []string{}, Coming: []string{}}
	cloud := ""
	if m != nil {
		cloud = m.Targets[s.Target].Cloud
	}
	// on is where it runs, "" when that is not known or it cannot run
	// where the file says.
	var on platform.Name
	runs := consoleSetupLine{ID: "runs", Title: "Where it runs"}
	switch {
	case m == nil && loadErr != nil:
		runs.Unknown, runs.Problem = true, true
		runs.Text = "Not known, because the setup file does not load"
		runs.Why = firstLine(loadErr.Error())
	case c == nil:
		runs.Unknown, runs.Problem = true, true
		runs.Text = "Not known, because the setup file's loader does not read this stack"
		runs.Why = "Where it runs is chosen from the setup file as differently diff reads it."
	default:
		runs = runsLine(m, e.Name, *c)
		if !runs.Problem {
			on = c.Platform
		}
	}
	out.Cluster = on == platform.Cluster
	out.Lines = append(out.Lines, runs)
	if line := servicesLine(d); line != nil {
		out.Lines = append(out.Lines, *line)
	}
	if m != nil {
		if line := networkLine(m, s, on); line != nil {
			out.Network = line
			out.Lines = append(out.Lines, *line)
		}
	}
	if line := identityLine(d.setup, s, cloud, on); line != nil {
		out.Lines = append(out.Lines, *line)
	}
	out.Places = setupPlaces(m, e.Name, s, cloud, d.setup)
	var scales bool
	out.Scaling, scales = scalingWords(d.setup)
	out.ScalingNote = "Set by the chart's own values."
	if scales && out.Cluster {
		out.ScalingNote = "Set by the chart's own values, through its HorizontalPodAutoscaler."
	}
	out.Files = filesSetting(s, on, d.setup.report)
	out.Coming = comingSettings(s, cloud, d)
	return out
}

// backupDefault is how long each container service keeps a claim's daily
// backups when the setup file does not say (docs/stacks/platforms.md).
var backupDefault = map[platform.Name]int{platform.ECS: 7, platform.CloudRun: cloudrun.DefaultBackupDays, platform.ContainerApps: containerapps.DefaultBackupDays}

// filesSetting is storage.backupDays as the page shows it, for a stack on a
// container service whose chart claims a volume. On a cluster the claims
// are the cluster's own volumes and Differently backs up none of them.
func filesSetting(s chart.Stack, on platform.Name, r *chart.Report) *consoleSetupFiles {
	if on == "" || on == platform.Cluster || r == nil {
		return nil
	}
	claims := false
	for _, render := range r.Portable {
		claims = claims || render != nil && slices.ContainsFunc(render.Objects, func(o chart.PortableObject) bool { return o.Volume != nil })
	}
	if !claims {
		return nil
	}
	f := &consoleSetupFiles{Days: backupDefault[on], Max: maxBackupDays}
	if s.Storage != nil && s.Storage.BackupDays != nil {
		f.Days, f.Set = *s.Storage.BackupDays, true
	}
	return f
}

// checkBackupDaysChange says what writing storage.backupDays does: a whole
// number of days up to the longest every service keeps, 0 for no backups,
// or nothing to leave it to the service's default.
func checkBackupDaysChange(c stackChange) ([]stackChange, error) {
	if c.Value == nil || c.Value == "" {
		return []stackChange{{c.Path, nil}}, nil
	}
	days, ok := c.Value.(float64)
	if !ok || days != float64(int(days)) || days < 0 || days > maxBackupDays {
		return nil, fmt.Errorf("storage.backupDays is a whole number of days: 0 to keep no backups, or up to %d", maxBackupDays)
	}
	return []stackChange{{c.Path, int(days)}}, nil
}

// checkRunsOnChange says what writing runsOn does. No value leaves the
// platform to the rules. A platform is written only when this build can run
// the stack there, so the console never sends a stack somewhere apply would
// refuse: a platform not built, a container service of another cloud, or
// one for a stack that asks what only a cluster keeps or whose chart cannot
// run there is refused, and nothing is written.
func checkRunsOnChange(f *consoleStackFile, e consoleStackEntry, d consoleStackDescription, v any) ([]stackChange, error) {
	path := []string{"runsOn"}
	if v == nil || v == "" {
		return []stackChange{{path, nil}}, nil
	}
	str, ok := oneLine(v)
	if !ok {
		return nil, errors.New("runsOn is the name of a platform, such as cluster")
	}
	n, err := platform.Parse(str)
	if err != nil {
		return nil, fmt.Errorf("runsOn: %w", err)
	}
	s := platform.Stack{Target: e.Stack.Target, Cloud: f.Targets[e.Stack.Target].Cloud, Context: e.Stack.Context, RunsOn: n}
	if why := platform.Problem(s); why != "" {
		return nil, errors.New(why)
	}
	if why := platform.Refusal(platform.Choice{Platform: n}, platformBuilt); why != "" {
		return nil, errors.New(why)
	}
	if n != platform.Cluster {
		if why := onlyOnACluster(e.Stack); why != "" {
			return nil, fmt.Errorf("runsOn: %s cannot run this stack: %s", n, why)
		}
		if why := updaterNeedsACluster(e.Stack, n); why != "" {
			return nil, fmt.Errorf("runsOn: %s cannot run this stack: %s", n, why)
		}
		if why := containerNeeds(e.Stack); why != "" {
			return nil, fmt.Errorf("runsOn: %s cannot run this stack: %s", n, why)
		}
		// The stack's own profile and parts decide, as diff decides.
		if r := d.setup.report; r != nil && !r.StackFit(n).Runs {
			why := strings.Join(r.StackFit(n).Reasons, "; ")
			if len(d.setup.partsOff) > 0 {
				return nil, fmt.Errorf("runsOn: %s, because %s", partsKeepOnACluster(d.setup.partsOff), why)
			}
			return nil, fmt.Errorf("runsOn: the chart cannot run on %s, because %s", n.Title(), why)
		}
	}
	return []stackChange{{path, string(n)}}, nil
}

// runsLine says where the stack runs and why, in words; the rule as
// `differently diff` prints it goes under details.
func runsLine(m *manifest.Manifest, name string, c platform.Choice) consoleSetupLine {
	s := m.Stacks[name]
	t := m.Targets[s.Target]
	line := consoleSetupLine{ID: "runs", Title: "Where it runs"}
	ps := manifest.PlatformStack(m, s)
	if why := platform.Problem(ps); why != "" {
		line.Problem, line.Text, line.Why = true, "Cannot run as written", why
		return line
	}
	// The reason is the project page's (runsOnOf), so the two never word
	// one rule differently, and a refusal is apply's.
	r := runsOnOf(c, ps, platformBuilt)
	line.Why, line.Detail = r.Why, r.Line
	if r.Refused {
		line.Problem, line.Text, line.Detail = true, r.Title, r.Refusal
		return line
	}
	if c.Platform == platform.Cluster {
		switch {
		case s.Context != "":
			line.Text = "On the cluster of kubectl context " + s.Context
		default:
			infra, _ := infraFromManifest(m)
			kind := infraKinds[t.Cloud].Kind
			line.Text = strings.TrimSpace(fmt.Sprintf("On the Kubernetes cluster %s (%s) in %s, in target %s", infra.Cluster.Name, kind, t.Location, s.Target))
			line.Text = strings.ReplaceAll(line.Text, " () ", " ")
		}
	} else {
		line.Text = fmt.Sprintf("On %s in %s, in target %s", c.Platform.Title(), t.Location, s.Target)
		if joins := joinsWords(m, s, c.Platform); joins != "" {
			line.Text = fmt.Sprintf("On %s in %s, %s", c.Platform.Title(), t.Location, joins)
			line.Detail += fmt.Sprintf("; targets.%s.existing in the setup file", s.Target)
		}
	}
	return line
}

// containerNeeds says why the stack's own entry holds it on a cluster: a
// need written as provider: container, which runs beside the application
// on its cluster and nowhere else. "" when none is.
func containerNeeds(s chart.Stack) string {
	var names []string
	for _, name := range sortedMapKeys(s.Needs) {
		if s.Needs[name].Provider == chart.Container {
			names = append(names, name)
		}
	}
	switch len(names) {
	case 0:
		return ""
	case 1:
		return "its " + names[0] + " runs in a container, which needs a cluster"
	}
	return "its " + andList(names) + " run in containers, which need a cluster"
}

// servicesLine says how the stack's needs are met, in one line, and why:
// its profile, and anything changed under Customize.
func servicesLine(d consoleStackDescription) *consoleSetupLine {
	line := &consoleSetupLine{ID: "services", Title: "Services it uses"}
	if len(d.Needs) == 0 {
		if !d.setup.read {
			line.Unknown = true
			line.Text = "Not known, because the chart's description has not been read"
			line.Why = "Its needs are read from the stack.yaml the chart carries."
			return line
		}
		line.Text = "None outside its own containers"
		line.Why = "Its chart declares nothing it needs from outside."
		return line
	}
	by := map[string][]string{}
	var blocked, changed []string
	for _, n := range d.Needs {
		what := needWords[n.Type]
		if what == "" {
			what = n.Type
		}
		if n.Version != "" && n.Type != "sandboxes" {
			what += " " + n.Version
		}
		switch {
		case n.State == needBlocked || n.State == needMissing:
			blocked = append(blocked, fmt.Sprintf("%s (%s): %s", n.Role, what, n.Problem))
			continue
		case n.How == chart.Unused:
			continue
		}
		by[n.How] = append(by[n.How], what)
		if n.Type != "sandboxes" && (n.Existing != "" || n.Bucket != nil || (n.ProviderDefault != "" && n.How != n.ProviderDefault) || slices.ContainsFunc(n.Overrides, func(o consoleStackOverride) bool { return o.Set })) {
			changed = append(changed, n.Role)
		}
	}
	var parts []string
	if list := by[chart.Managed]; len(list) > 0 {
		parts = append(parts, "the cloud's own "+andList(list)+", made for this stack")
	}
	if list := by[chart.Container]; len(list) > 0 {
		// The needs are planned for where it runs, and only a cluster runs
		// a container beside it.
		parts = append(parts, andList(list)+" in containers in its cluster, for trying it out, with no backups")
	}
	if list := by[chart.Existing]; len(list) > 0 {
		parts = append(parts, "your own "+andList(list))
	}
	if list := by[chart.Provided]; len(list) > 0 {
		parts = append(parts, "sandboxes from this installation")
	}
	if len(parts) == 0 && len(blocked) == 0 {
		line.Text = "None, because every service it can use is optional and left out"
	} else if len(parts) > 0 {
		line.Text = strings.ToUpper(parts[0][:1]) + parts[0][1:]
		if len(parts) > 1 {
			line.Text += "; " + strings.Join(parts[1:], "; ")
		}
	}
	if len(blocked) > 0 {
		line.Problem = true
		if line.Text == "" {
			line.Text = "Not ready"
		}
		line.Why = "Not ready: " + strings.Join(blocked, " ")
		return line
	}
	profile := d.setup.profile
	switch {
	case profile == "":
		line.Why = "What the chart asks for."
	case profile == "evaluation":
		line.Why = "The evaluation profile's choice, for trying the application out cheaply."
	default:
		line.Why = "The " + profile + " profile's choice."
	}
	if len(changed) > 0 {
		line.Why = strings.TrimSuffix(line.Why, ".") + ", with your changes to " + andList(changed) + "."
	}
	return line
}

// networkLine is the network the target's resources join, and on a
// container service the load balancer of the target's it is behind.
func networkLine(m *manifest.Manifest, s chart.Stack, on platform.Name) *consoleSetupLine {
	line := &consoleSetupLine{ID: "network", Title: "Network"}
	if s.Context != "" {
		line.Text = "The network of that cluster"
		line.Why = "Differently did not make that cluster, so it leaves its network alone."
		return line
	}
	t, ok := m.Targets[s.Target]
	if !ok {
		return nil
	}
	line.Detail = fmt.Sprintf("targets.%s.network in the setup file", s.Target)
	n := t.Network
	if n == nil {
		line.Text = "A network of its own, made by Differently for target " + s.Target
		line.Why = "The target names no network of yours, so Differently makes one with the target's infrastructure."
		return line
	}
	switch t.Cloud {
	case "aws":
		line.Text = "Your VPC " + n.VPC
		if len(n.PrivateSubnets) > 0 {
			line.Text += fmt.Sprintf(", %d private subnets", len(n.PrivateSubnets))
		}
	case "gcp":
		line.Text = "Your VPC network " + n.Network
		if n.Subnetwork != "" {
			line.Text += ", subnetwork " + n.Subnetwork
		}
		if n.HostProject != "" {
			line.Text += " in project " + n.HostProject
		}
	case "azure":
		line.Text = "Your virtual network " + n.VirtualNetwork
		if n.ResourceGroup != "" {
			line.Text += " in resource group " + n.ResourceGroup
		}
	default:
		line.Text = "A network of yours"
	}
	line.Why = "The target names it, so Differently adds to it and never changes it."
	if behind := existingOn(t, on, func(w serviceWords) func(manifest.Existing) string { return w.behind }); behind != "" {
		line.Text += ", " + behind
		line.Why = "The target names them, so Differently adds to them and never changes them."
		line.Detail = fmt.Sprintf("targets.%s.network and targets.%s.existing in the setup file", s.Target, s.Target)
	}
	return line
}

// identityLine is the stack's cloud identity: one per stack, which each
// managed need grants on its own resource to. on is where it runs, "" when
// that is not known.
func identityLine(f stackSetupFacts, s chart.Stack, cloud string, on platform.Name) *consoleSetupLine {
	line := &consoleSetupLine{ID: "identity", Title: "Cloud identity", Detail: "Each stack has one identity, and each managed service grants on its own resource to it."}
	switch {
	case s.Target == "" || cloud == "" || on == "":
		return nil
	case on != platform.Cluster:
		// A container service attaches it to everything it runs for the
		// stack, whatever the needs grant.
		takes := containerServices[on].takes
		if takes == "" {
			takes = "everything it runs carries"
		}
		line.Text = "Its own " + identityWords[cloud] + ", which " + takes
		line.Why = on.Title() + " gives every stack one, whatever its services grant."
		if f.read && f.identityProblem == "" && f.grants {
			line.Why = on.Title() + " gives every stack one, and what it uses grants access to it."
		}
		line.Detail = "One identity per stack: " + on.Title() + " attaches it to everything it runs for the stack, and each managed service grants on its own resource to it."
		return line
	case !f.read:
		line.Unknown = true
		line.Text = "Not known, because the chart's description has not been read"
		line.Why = "Whether it gets one depends on the services it uses."
		return line
	case f.identityProblem != "":
		line.Unknown = true
		line.Text = "Not known, because its managed services are not ready"
		line.Why = "Whether it gets one depends on the services it uses."
		line.Detail = f.identityProblem
		return line
	case !f.grants:
		line.Text = "None needed"
		line.Why = "Nothing it uses is reached through a cloud identity."
		return line
	case !f.identity:
		line.Text = "None, because it reaches its bucket with S3 keys"
		line.Why = "The chart names no service account for an identity to be linked to."
		return line
	}
	line.Text = "Its own " + identityWords[cloud]
	switch {
	case f.serviceAccount != "":
		line.Why = fmt.Sprintf("What it uses grants access to it, and its pods take it through the chart's service account %s.", f.serviceAccount)
		line.Detail += " Whether the cluster lets the service account take it is read when you review."
	default:
		line.Why = "It holds the key its bucket hands out as S3 credentials. The chart names no service account to link it to."
	}
	return line
}

// setupPlaces are what runsOn can say for this stack: the rules, the
// cluster, and its target's cloud's container service, which is offered
// only once this build can run it.
func setupPlaces(m *manifest.Manifest, name string, s chart.Stack, cloud string, facts stackSetupFacts) []consoleSetupPlace {
	places := []consoleSetupPlace{{Value: "", Title: "Let Differently choose", Note: "Recommended. A cluster when the target needs one, otherwise the cloud's container service, once it is built."}}
	if service := platform.Service(cloud); service != "" && platformBuilt(service) && s.Context == "" {
		places[0].Note = "Recommended. " + service.Title() + ", or a cluster when the stack or its target needs one."
	}
	cluster := consoleSetupPlace{Value: string(platform.Cluster), Title: "The target's Kubernetes cluster", Note: "The cluster Differently creates and keeps for the target."}
	if s.Context != "" {
		cluster.Title, cluster.Note = "Its kubectl context's cluster", "The cluster of kubectl context "+s.Context+"."
	}
	service := platform.Service(cloud)
	if service != "" && platformBuilt(service) && m != nil {
		for other, o := range m.Stacks {
			if other != name && o.Target == s.Target && s.Target != "" {
				cluster.Note += " Every other stack on target " + s.Target + " then runs on it too."
				break
			}
		}
	}
	places = append(places, cluster)
	if service == "" || s.Context != "" {
		return places
	}
	p := consoleSetupPlace{Value: string(service), Title: service.Title(), Note: "No cluster to create, run or pay for."}
	if why := targetKeepsACluster(m, name); why != "" && platformBuilt(service) {
		// The stack leaves the cluster; the target does not lose it.
		p.Note = "No cluster for this stack. Target " + s.Target + " keeps its cluster, because " + why + "."
	}
	switch {
	case !platformBuilt(service):
		p.Off, p.Coming = "Coming in a later version of Differently.", true
	case onlyOnACluster(s) != "":
		p.consoleRefusal = keptOnACluster(m, name, onlyOnACluster(s), clusterOnlyChange(s))
	case updaterNeedsACluster(s, service) != "":
		// Not held on a cluster: refused, with the way to run it here.
		p.consoleRefusal = consoleRefusal{Off: "Not for this stack, because " + updaterNeedsACluster(s, service) + ".",
			Change: "To run it here, set updates.runner: external."}
	case containerNeeds(s) != "":
		p.consoleRefusal = keptOnACluster(m, name, containerNeeds(s), containerNeedsChange(s))
	default:
		p.consoleRefusal = chartKeepsOff(facts, service)
		// Practice renders no chart, so it checked none but the notes
		// example's, whose check is on record (practice_notes.go).
		if report := facts.report; practiceRun != nil && report != nil && !slices.ContainsFunc(report.Platforms, func(f chart.PlatformFit) bool { return f.Platform == service }) {
			p.consoleRefusal = consoleRefusal{Off: "Not in practice mode, which has no copy of this chart to check.",
				Change: "The notes example shows it here, and a normal run checks the chart."}
		}
	}
	return append(places, p)
}

// keptOnACluster refuses the container service for a stack whose own entry
// holds it on a cluster: why, as the rule that holds it says; change, the
// one setting that lifts it; and that the cluster is billed, when the
// setup file gives the target one for this stack alone.
func keptOnACluster(m *manifest.Manifest, name, why, change string) consoleRefusal {
	r := consoleRefusal{Off: "Not for this stack, because " + why + "."}
	if change != "" {
		r.Change = "To run it here, " + change + "."
	}
	if clusterForThisStackAlone(m, name) {
		r.Cost = "A cluster on this target is billed."
	}
	return r
}

// clusterOnlyChange is the one change to the stack's entry after which
// nothing it asks holds it on a cluster, in the page's words: "" when it
// asks nothing of the kind, or when no change the page knows lifts it. It
// asks onlyOnACluster about each change instead of restating its rule, so
// it follows when that rule moves.
func clusterOnlyChange(s chart.Stack) string {
	if onlyOnACluster(s) == "" {
		return ""
	}
	type change struct {
		words string
		// apply makes the change, and says whether there was one to make.
		apply func(*chart.Stack) bool
	}
	updates := "remove updates from the setup file"
	if s.Updates != nil && reflect.DeepEqual(*s.Updates, chart.StackUpdates{Auto: true}) {
		updates = "turn off Keep it up to date"
	}
	changes := []change{
		{"set an exact version", func(s *chart.Stack) bool {
			ranged := chart.IsRange(s.Version)
			s.Version = "1.0.0"
			return ranged
		}},
		{updates, func(s *chart.Stack) bool {
			had := s.Updates != nil
			s.Updates = nil
			return had
		}},
		{"remove egress from the setup file", func(s *chart.Stack) bool {
			had := s.Egress != nil
			s.Egress = nil
			return had
		}},
	}
	for _, c := range changes {
		if t := s; c.apply(&t) && onlyOnACluster(t) == "" {
			return c.words
		}
	}
	// No one change lifts it: every change there is to make, less each the
	// rule turns out not to ask for.
	made := func(keep []bool) chart.Stack {
		t := s
		for i, c := range changes {
			if keep[i] {
				c.apply(&t)
			}
		}
		return t
	}
	keep := make([]bool, len(changes))
	for i, c := range changes {
		t := s
		keep[i] = c.apply(&t)
	}
	if onlyOnACluster(made(keep)) != "" {
		return ""
	}
	words := []string{}
	for i, c := range changes {
		if !keep[i] {
			continue
		}
		keep[i] = false
		if onlyOnACluster(made(keep)) != "" {
			keep[i] = true
			words = append(words, c.words)
		}
	}
	return andList(words)
}

// containerNeedsChange is the change that lifts containerNeeds: each need
// that runs in a container, met another way.
func containerNeedsChange(s chart.Stack) string {
	var names []string
	for _, name := range sortedMapKeys(s.Needs) {
		if s.Needs[name].Provider == chart.Container {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "change its " + andList(names) + " under Services"
}

// clusterForThisStackAlone says whether, by the setup file, the stack's
// target gets a cluster for this stack and nothing else: no sandboxes, and
// no other stack there that runs on one. No cloud is asked, so a cluster
// the target already has is not counted.
func clusterForThisStackAlone(m *manifest.Manifest, name string) bool {
	if m == nil {
		return false
	}
	s, ok := m.Stacks[name]
	if !ok || s.Target == "" || s.Context != "" {
		return false
	}
	need, _ := targetNeedWithout(m, name)
	return !need
}

// targetNeedWithout is whether the target of stack name needs a cluster
// when that stack asks for none, and the rule's reason: the installation's
// sandboxes, or another stack there that runs on one.
func targetNeedWithout(m *manifest.Manifest, name string) (bool, string) {
	s := m.Stacks[name]
	facts := platform.Facts{Stacks: map[string]platform.Stack{}, Built: platformBuilt,
		OpenSandbox: m.Runtime != nil && m.Runtime.OpenSandbox,
		ClusterOnly: func(stack string) string {
			if stack == name {
				return ""
			}
			if why := onlyOnACluster(m.Stacks[stack]); why != "" {
				return why
			}
			return containerNeeds(m.Stacks[stack])
		}}
	for n, other := range m.Stacks {
		ps := manifest.PlatformStack(m, other)
		if n == name {
			ps.RunsOn = ""
		}
		facts.Stacks[n] = ps
	}
	return platform.TargetNeed(s.Target, m.Targets[s.Target].Cloud, facts)
}

// chartKeepsOff says why the chart's check keeps the stack off platform n:
// it was not checked for it, which keeps it off too, or the stack cannot
// run there with its own profile and parts, as diff judges it (StackFit).
// When a part the stack turns on is what keeps it off, the part is named
// and turning it off is the way there. Nothing when it runs there, or no
// check was read at all.
func chartKeepsOff(f stackSetupFacts, n platform.Name) consoleRefusal {
	r := f.report
	switch {
	case r == nil:
		return consoleRefusal{}
	case !slices.ContainsFunc(r.Platforms, func(f chart.PlatformFit) bool { return f.Platform == n }):
		return consoleRefusal{Off: "Offered once its chart is checked for " + n.Title() + "."}
	case r.StackFit(n).Runs:
		return consoleRefusal{}
	}
	why := strings.Join(r.StackFit(n).Reasons, "; ")
	if len(f.partsOff) > 0 {
		change := "To run it here, turn off the " + f.partsOff[0] + " part."
		if len(f.partsOff) > 1 {
			change = "To run it here, turn off the " + andList(f.partsOff) + " parts."
		}
		return consoleRefusal{Off: "Not for this stack. " + sentence(partsKeepOnACluster(f.partsOff)+", because "+why), Change: change}
	}
	return consoleRefusal{Off: "Its chart cannot run there, because " + why + "."}
}

// targetKeepsACluster is why the stack's target has a cluster whether or
// not this stack runs on one: "" when the target has one only for this
// stack, or none. The sandboxes are said as the page says them elsewhere
// (runsOnWhy); any other reason is the rule's own.
func targetKeepsACluster(m *manifest.Manifest, name string) string {
	if m == nil {
		return ""
	}
	s, ok := m.Stacks[name]
	if !ok || s.Target == "" || s.Context != "" {
		return ""
	}
	need, why := targetNeedWithout(m, name)
	if !need {
		return ""
	}
	if m.Runtime != nil && m.Runtime.OpenSandbox {
		return "this installation runs sandboxes on a cluster in every target"
	}
	return why
}

// scalingWords say how the chart scales its services, as its check read
// them, and whether any is added to and removed by an autoscaler. Each is
// named without the release the check renders as, which is not the one
// apply installs.
func scalingWords(f stackSetupFacts) ([]string, bool) {
	out, scales := []string{}, false
	if f.report == nil {
		return out, false
	}
	labels := []string{"profile " + f.profile, "default values"}
	if len(f.parts) > 0 {
		labels = append([]string{"profile " + f.profile + " and parts " + strings.Join(f.parts, ", ")}, labels...)
	}
	for _, label := range labels {
		form := f.report.Portable[label]
		if form == nil {
			continue
		}
		for _, o := range form.Objects {
			if o.Workload == nil || o.Workload.Hook != "" || o.Workload.Schedule != "" {
				continue
			}
			name := strings.TrimPrefix(o.Name, form.Namespace+"-")
			switch a := o.Workload.Autoscale; {
			case a != nil:
				scales = true
				out = append(out, fmt.Sprintf("%s: %d to %d copies, added and removed to keep CPU near %d%%", name, a.Min, a.Max, a.CPU))
			case o.Workload.Replicas != nil:
				out = append(out, fmt.Sprintf("%s: %s, fixed", name, plural(*o.Workload.Replicas, "copy", "copies")))
			}
		}
		return out, scales
	}
	return out, scales
}

// comingSettings are the settings of this stack this build has not got
// yet. Each goes once its pull request lands, and becomes a control.
func comingSettings(s chart.Stack, cloud string, d consoleStackDescription) []string {
	out := []string{}
	service := platform.Service(cloud)
	if service == "" || s.Context != "" {
		return out
	}
	if !platformBuilt(service) {
		out = append(out, "Running it on "+service.Title()+", with no cluster.")
		if reuse := containerServices[service].reuse; reuse != "" {
			out = append(out, reuse)
		}
	}
	if !platformBuilt(service) {
		out = append(out, "Daily backups of files the app keeps on disk, on "+service.Title()+".")
	}
	return out
}

func andList(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// stackIdentityFacts resolves the stack's managed needs together, as diff
// does, and says whether one grants to the stack identity and whether it is
// made on a cluster. It runs no tool and reads no cloud. problem is why the
// needs could not be resolved.
func stackIdentityFacts(f *consoleStackFile, e consoleStackEntry, dep *chart.Deployment) (grants, made bool, problem string) {
	t, ok := f.Targets[e.Stack.Target]
	if !ok || t.Cloud == "" {
		return false, false, ""
	}
	installation := f.Installation
	if installation == "" {
		installation = "installation"
	}
	req := needs.Request{Installation: installation, Stack: e.Name, StackVersion: e.Stack.Version, Profile: dep.Profile,
		Target: needs.Target{Name: t.Name, Cloud: t.Cloud, Account: t.Account, Location: t.Location}, Needs: map[string]needs.Need{}}
	for _, n := range dep.Needs {
		if n.How == chart.Managed {
			req.Needs[n.Name] = needs.Need{Type: n.Type, Version: n.Version, Provider: needs.ProviderManaged, Overrides: overrides(n.Settings)}
		}
	}
	if len(req.Needs) == 0 {
		return false, false, ""
	}
	res, err := (&needs.Engine{}).Resolve(req)
	if err != nil {
		return false, false, needsProblem(err)
	}
	return res.GrantsToStack(t.Cloud), res.StackIdentityOnCluster(t.Cloud, dep.ServiceAccount != ""), ""
}
