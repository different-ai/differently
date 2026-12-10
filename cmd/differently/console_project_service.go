package main

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/cloudrun"
)

// A stack on a container service, as the project page reads it: the
// release the platform records and each service's Health, read through the
// platform's own Locate, Installed and Health, as diff and update read
// them, with the cloud's CLI. Nothing here changes anything.

// containerRead is how the page reads and speaks of one container
// service.
type containerRead struct {
	impl stackPlatform
	// cloud is whose sign-in reads it; tool the CLI that does, and
	// toolTitle that CLI in a sentence.
	cloud, tool, toolTitle string
	// source names the platform in the timeline and its sentences.
	source string
	// kind is one of its services in words, and prefix how Health names
	// one ("service/web").
	kind, prefix string
	// unit is what Ready and Desired count, summed over the services;
	// count heads a service's own count on the Health tab, "" when a
	// service is only ready or not.
	unit, count string
	// running, short and down are a service's state: all of it, some, none.
	running, short, down string
	// monitoring is where its CPU, memory and logs are; console where its
	// events are.
	monitoring, console string
	// rules and healthy are the Health tab's verdict in words; failing and
	// strain a finding about one service.
	rules   []string
	healthy string
	failing func(name string, desired int) string
	strain  func(name string, ready, desired int) string
	// stopped is what the Health tab says it does not see of a service that
	// does not stay up.
	stopped healthGap
	// release reads what is deployed: nil when nothing is.
	release func(ctx context.Context, at stackPlace) (*pageRevision, *pageRevision, error)
	// commands are its reads as this machine runs them; at is nil when the
	// stack could not be located.
	commands func(at *stackPlace, stack string, services []string) []string
}

var containerReads = map[platform.Name]containerRead{
	platform.ECS: {impl: ecsPlatform{}, cloud: "aws", tool: "aws", toolTitle: "the aws CLI", source: "Amazon ECS",
		kind: "ECS service", prefix: "service/", unit: "tasks running", count: "Tasks running",
		running: "Running", short: "Not all running", down: "No task running",
		monitoring: "Amazon CloudWatch", console: "the Amazon ECS console",
		rules: []string{
			"Failing: a service has none of its tasks running.",
			"Under strain: a service has fewer tasks running than it asks for.",
			"Healthy: every service runs all the tasks it asks for. Amazon ECS counts a task as running once its containers start, before the load balancer's health check passes.",
		},
		healthy: "Healthy: every service runs all the tasks it asks for.",
		failing: func(name string, desired int) string {
			return fmt.Sprintf("has none of the %s of its service %s running", plural(desired, "task", "tasks"), name)
		},
		strain: func(name string, ready, desired int) string {
			return fmt.Sprintf("has %d of the %d tasks of its service %s running", ready, desired, name)
		},
		stopped: healthGap{Title: "Stopped tasks", Detail: "This view counts running tasks. Why a task stopped is in the service's events and its stopped tasks, in the Amazon ECS console."},
		release: func(ctx context.Context, at stackPlace) (*pageRevision, *pageRevision, error) {
			r, err := at.ECS.release(ctx, at.Stack)
			if err != nil || r == nil {
				return nil, nil, err
			}
			latest, running := ecsRevisions(r)
			return latest, running, nil
		},
		commands: ecsCommands,
	},
	platform.ContainerApps: {impl: containerAppsPlatform{}, cloud: "azure", tool: "az", toolTitle: "the Azure CLI", source: "Azure Container Apps",
		kind: "container app", prefix: "app/", unit: "replicas ready", count: "Replicas ready",
		running: "Ready", short: "Not all ready", down: "No replica ready",
		monitoring: "Azure Monitor", console: "the Azure portal",
		rules: []string{
			"Failing: a container app has no replica ready.",
			"Under strain: a container app has fewer replicas ready than the least it keeps.",
			"Healthy: every container app's serving revision is healthy and has at least the replicas it keeps ready. An app that keeps none counts as one.",
		},
		healthy: "Healthy: every container app has the replicas it keeps ready.",
		failing: func(name string, _ int) string {
			return "has no replica ready in its container app " + name
		},
		strain: func(name string, ready, desired int) string {
			return fmt.Sprintf("has %d of the %d replicas its container app %s keeps ready", ready, desired, name)
		},
		stopped: healthGap{Title: "Revisions and replicas that did not start", Detail: "This view reads each app's serving revision. Why a revision or a replica failed is in the app's revisions and log stream, in the Azure portal."},
		release: installedRevisions(containerAppsPlatform{}),
		commands: func(at *stackPlace, stack string, apps []string) []string {
			if len(apps) == 0 {
				apps = []string{"<app>"}
			}
			if at == nil || at.ContainerApps == nil {
				out := []string{"az storage blob download --account-name <the target's state storage account> --container-name tfstate --name stacks/" + stack + "/" + containerAppsPart + ".json --auth-mode login --file <a temporary file>"}
				for _, app := range apps {
					out = append(out, "az containerapp revision show --name "+app+" --resource-group <resource group> --revision <its serving revision> --output json")
				}
				return out
			}
			f := at.ContainerApps
			sub := " --subscription " + f.target.Account
			out := []string{"az storage blob download --account-name " + needs.StateBucket(f.req) + " --container-name tfstate --name stacks/" + stack + "/" + containerAppsPart + ".json --auth-mode login --file <a temporary file>" + sub}
			for _, app := range apps {
				out = append(out, "az containerapp revision show --name "+app+" --resource-group "+f.target.ResourceGroup+" --revision <its serving revision> --output json"+sub+" --only-show-errors")
			}
			return out
		},
	},
	platform.CloudRun: {impl: cloudRunPlatform{}, cloud: "gcp", tool: "gcloud", toolTitle: "the gcloud CLI", source: "Google Cloud Run",
		kind: "Cloud Run service", prefix: "service/", unit: "services ready",
		running: "Ready", short: "Not all ready", down: "Not ready",
		monitoring: "Cloud Monitoring and Cloud Logging", console: "the Google Cloud console",
		rules: []string{
			"Failing: a Cloud Run service is not ready.",
			"Healthy: every Cloud Run service is ready. Cloud Run counts a service ready when the revision it serves is.",
		},
		healthy: "Healthy: every Cloud Run service is ready.",
		failing: func(name string, _ int) string {
			return "has its Cloud Run service " + name + " not ready"
		},
		strain: func(name string, ready, desired int) string {
			return "has its Cloud Run service " + name + " not fully ready"
		},
		stopped: healthGap{Title: "Instances", Detail: "Cloud Run starts and stops instances as requests come. This view reads whether each service is ready, not how many instances run or why one stopped. That is in the service's logs and metrics, in the Google Cloud console."},
		release: installedRevisions(cloudRunPlatform{}),
		commands: func(at *stackPlace, stack string, _ []string) []string {
			filter := "--filter=metadata.labels." + cloudrun.StackLabel + "=" + stack
			if at == nil || at.Cloud == nil {
				return []string{"gcloud run services list " + filter + " --format=json --region=<region> --project=<project>",
					"gcloud run revisions list " + filter + " --format=json --region=<region> --project=<project>"}
			}
			return []string{
				"gcloud " + strings.Join(at.Cloud.gcloud("projects", "describe", at.Cloud.Target.Account, "--format=value(projectNumber)"), " "),
				"gcloud " + strings.Join(at.Cloud.run("services", "list", filter, "--format=json"), " "),
				"gcloud " + strings.Join(at.Cloud.run("revisions", "list", filter, "--format=json"), " "),
			}
		},
	},
}

// serviceRead is what a container service said is deployed.
type serviceRead struct {
	latest  pageRevision
	running *pageRevision
}

func ecsCommands(at *stackPlace, stack string, services []string) []string {
	if len(services) == 0 {
		services = []string{"<the stack's services>"}
	}
	if at == nil || at.ECS == nil {
		return []string{"aws s3 cp s3://<the target's state bucket>/stacks/" + stack + "/" + ecsReleaseKey + " -",
			"aws ecs describe-services --cluster <cluster> --services " + strings.Join(services, " ")}
	}
	pl := at.ECS
	return []string{
		"aws " + strings.Join(awsArgs(pl.target, "s3", "cp", "s3://"+pl.bucket()+"/stacks/"+stack+"/"+ecsReleaseKey, "-"), " "),
		"aws " + strings.Join(awsArgs(pl.target, append([]string{"ecs", "describe-services", "--cluster", pl.cluster, "--services"}, services...)...), " "),
	}
}

// observeService reads what is deployed of the plan's stack on its
// container service. What could not be read is said, never guessed.
func observeService(ctx context.Context, p environmentPlan, on platform.Name) (planObservation, []planWorkload) {
	cs := containerReads[on]
	impl, release := cs.impl, cs.release
	// A practice run holds its container services in memory: the page
	// reads the one the practice deployment wrote to.
	if held := practicePlatformFor(on); held != nil {
		impl, release = held, installedRevisions(held)
	}
	o := planObservation{Deployment: "unknown", Platform: on.Title(), Unit: cs.unit, Logs: cs.monitoring}
	o.Connected = p.Context != "" && slices.Contains(environmentContexts(ctx), p.Context)
	if _, err := toolLook(cs.tool); err != nil {
		o.Reason = "no-tools"
		return o, nil
	}
	m, err := manifest.Load(p.File)
	if err != nil {
		o.Reason = "unreachable"
		return o, nil
	}
	_, stack := planRelease(p)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	unreachable := func() (planObservation, []planWorkload) {
		o.Reason = "unreachable"
		if !cloudSignedIn(ctx, cs.cloud) {
			o.SignIn = cs.cloud
		}
		return o, nil
	}
	at, err := impl.Locate(ctx, m, stack, m.Stacks[stack])
	if err != nil {
		return unreachable()
	}
	o.at = &at
	latest, running, err := release(ctx, at)
	if err != nil {
		return unreachable()
	}
	if latest == nil {
		o.Deployment = "none"
		return o, nil
	}
	o.read = &serviceRead{latest: *latest, running: running}
	switch {
	case latest.Status == "deployed":
		o.Version = latest.Version
	case running != nil:
		o.Version = running.Version
	}
	switch latest.Status {
	case "deployed", "failed":
		o.Deployment = latest.Status
	default:
		o.Deployment = "in-progress"
	}
	h, err := impl.Health(ctx, at)
	if err != nil {
		return o, nil
	}
	var out []planWorkload
	for _, s := range h.Services {
		ready := min(s.Ready, s.Desired)
		out = append(out, planWorkload{Kind: cs.kind, Name: strings.TrimPrefix(s.Name, cs.prefix), Ready: ready, Desired: s.Desired})
		o.Ready += ready
		o.Desired += s.Desired
	}
	o.Workloads = true
	return o, out
}

// installedRevisions reads a platform's release through Installed, which
// keeps no time: the timeline dates what it shows by when this machine
// first saw it.
func installedRevisions(impl stackPlatform) func(context.Context, stackPlace) (*pageRevision, *pageRevision, error) {
	return func(ctx context.Context, at stackPlace) (*pageRevision, *pageRevision, error) {
		rel, err := impl.Installed(ctx, at, "")
		if err != nil || rel == nil {
			return nil, nil, err
		}
		latest, running := releaseRevisions(rel.version, rel.attempt, rel.status)
		return &latest, running, nil
	}
}

// releaseRevisions are a release record's versions as the page shows
// them: the one the last apply tried, and the one serving, which is the
// same unless that apply failed. A record keeps no numbered history: a
// release is named by its chart version.
func releaseRevisions(version, attempt, status string) (latest pageRevision, running *pageRevision) {
	latest = pageRevision{Version: attempt, Status: status}
	if latest.Version == "" {
		latest.Version = version
	}
	switch {
	case status == "failed" && version == latest.Version:
		latest.Description = fmt.Sprintf("The last update of version %s did not take over, and what ran before it kept serving.", version)
		running = &pageRevision{Version: version, Status: "deployed"}
	case status == "failed" && version != "":
		latest.Description = fmt.Sprintf("Version %s did not take over, and version %s kept serving.", latest.Version, version)
		running = &pageRevision{Version: version, Status: "deployed"}
	case status == "failed":
		latest.Description = fmt.Sprintf("Version %s did not take over, and no earlier version was serving.", latest.Version)
	case status == "deployed":
		running = &latest
	}
	return latest, running
}

// ecsRevisions are the ECS release record's versions, with the time apply
// wrote it and whether it was an update.
func ecsRevisions(r *ecsRelease) (*pageRevision, *pageRevision) {
	latest, running := releaseRevisions(r.Version, r.Attempt, r.Status)
	latest.Updated, _ = time.Parse(time.RFC3339, r.At)
	latest.update = len(r.Previous) > 0 || r.Status == "failed" && r.Version != ""
	if r.Status == "deployed" {
		running = &latest
	}
	return &latest, running
}

// releaseName is a release in a sentence: "revision 3" from Helm, "version
// 0.18.75" from a record that numbers none.
func releaseName(r pageRevision) string {
	switch {
	case r.Revision > 0:
		return fmt.Sprintf("revision %d", r.Revision)
	case r.Version != "":
		return "version " + r.Version
	case r.Chart != "":
		return r.Chart
	}
	return "the release"
}

// releaseTitle is releaseName at the start of a sentence.
func releaseTitle(r pageRevision) string {
	name := releaseName(r)
	return strings.ToUpper(name[:1]) + name[1:]
}

// sameRelease says whether a deployment the timeline recorded is the
// release r: by revision from Helm, by version from a release record.
func sameRelease(e activityEvent, r pageRevision) bool {
	if r.Revision > 0 {
		return e.Revision == r.Revision
	}
	return e.Revision == 0 && e.Version != "" && e.Version == r.Version
}

// deploymentKey tells deployments in the timeline apart. Helm numbers each
// revision; a release record's version can be applied again with other
// values, so the time apply wrote tells those apart.
func deploymentKey(revision int, version, outcome string, at time.Time) string {
	if revision > 0 {
		return fmt.Sprintf("%d %s", revision, outcome)
	}
	return fmt.Sprintf("v%s %s %s", version, outcome, at.UTC().Format(time.RFC3339))
}

// servicePartState is the state of the application on a container
// service: its services. Its other parts are not read one by one.
func servicePartState(cs containerRead, o planObservation, own []planWorkload) pageState {
	switch {
	case o.Deployment == "unknown":
		return pageState{"idle", "Not checked, because " + o.Platform + " could not be read."}
	case o.Deployment == "none":
		return pageState{"idle", "Not deployed"}
	case len(own) == 0 && !o.Workloads:
		return pageState{"warn", "Deployed, its services not read"}
	case len(own) == 0:
		return pageState{"warn", "No service found on " + o.Platform}
	}
	ready, desired := 0, 0
	for _, w := range own {
		ready, desired = ready+w.Ready, desired+w.Desired
	}
	text := fmt.Sprintf("%d of %d %s", ready, desired, o.Unit)
	switch {
	case desired == 0:
		return pageState{"idle", "Scaled to zero"}
	case ready == desired:
		return pageState{"good", "Running · " + text}
	}
	return pageState{"warn", cs.short + " · " + text}
}

// healthService is one service of a component on a container service.
type healthService struct {
	Name    string    `json:"name"`
	State   pageState `json:"state"`
	Ready   int       `json:"ready"`
	Desired int       `json:"desired"`
}

// containerHealthGaps names what the Health tab does not read on a
// container service.
func containerHealthGaps(cs containerRead, title string, parts []planPart) []healthGap {
	gaps := []healthGap{
		{Title: "CPU and memory in use", Detail: title + " reports them to " + cs.monitoring + ", which this view does not read. Read them there, per " + cs.kind + "."},
		cs.stopped,
		{Title: "Request latency and errors", Detail: "This view does not time requests or count failed ones. They are in " + cs.monitoring + "."},
	}
	for _, part := range parts {
		switch {
		case part.Off:
		case part.Kind != "" && part.Supply == "create":
			gaps = append(gaps, healthGap{Title: part.Title, Detail: "A managed service. Its load is not read here. Read it in " + cs.monitoring + "."})
		case part.Kind != "" && part.Supply == "existing":
			gaps = append(gaps, healthGap{Title: part.Title, Detail: "One you already run, outside this plan. Its load is not read here. Read it in the monitoring of wherever it runs."})
		}
	}
	return gaps
}

// containerHealth is the Health tab of a deployed stack on a container
// service: each service's Health against what it asks for.
func containerHealth(cs containerRead, h projectHealth, parts []planPart, o planObservation, workloads []planWorkload) projectHealth {
	c := healthComponent{ID: "app", Title: "Application", Pending: []healthPending{}, Containers: []healthContainer{}, Services: []healthService{}}
	for _, part := range parts {
		if part.ID == "app" {
			c.Title = part.Title
		}
	}
	next := "Open the " + cs.kind + " in " + cs.console + ": it says why."
	for _, w := range workloads {
		s := healthService{Name: w.Name, Ready: w.Ready, Desired: w.Desired}
		switch {
		case w.Desired == 0:
			s.State = pageState{"idle", "Scaled to zero"}
		case w.Ready == 0:
			s.State = pageState{"bad", cs.down}
			h.Findings = append(h.Findings, healthFinding{Level: "failing", Subject: c.Title, Text: cs.failing(w.Name, w.Desired), Next: next})
		case w.Ready < w.Desired:
			s.State = pageState{"warn", cs.short}
			h.Findings = append(h.Findings, healthFinding{Level: "strain", Subject: c.Title, Text: cs.strain(w.Name, w.Ready, w.Desired), Next: next})
		default:
			s.State = pageState{"good", cs.running}
		}
		c.Services = append(c.Services, s)
		c.Ready, c.Desired = c.Ready+w.Ready, c.Desired+w.Desired
	}
	c.Level = "healthy"
	for _, f := range h.Findings {
		if healthRank[f.Level] > healthRank[c.Level] {
			c.Level = f.Level
		}
	}
	switch {
	case !o.Workloads:
		c.Level = "unmeasured"
		h.Missing = append(h.Missing, "its services: "+o.Platform+" did not describe them")
	case c.Level == "healthy" && c.Desired == 0:
		c.Level = "idle"
	}
	c.State = healthLevels[c.Level]
	switch c.Level {
	case "idle":
		c.State.Text = "Scaled to zero, so there is nothing to measure."
	case "unmeasured":
		c.State.Text = "Its services could not be read"
	}
	h.Components = append(h.Components, c)

	sort.SliceStable(h.Findings, func(i, j int) bool { return healthRank[h.Findings[i].Level] > healthRank[h.Findings[j].Level] })
	switch {
	case len(h.Findings) > 0:
		f := h.Findings[0]
		h.Level = f.Level
		h.Verdict = pageState{healthLevels[f.Level].Tone, healthLevels[f.Level].Text + ": " + f.Subject + " " + f.Text + "."}
		if more := len(h.Findings) - 1; more > 0 {
			h.Verdict.Text += " " + plural(more, "more finding is", "more findings are") + " listed below."
		}
		h.Next = f.Next
	case len(h.Missing) > 0:
		h.Level = "unmeasured"
		h.Verdict = pageState{"idle", "Not measured: " + strings.Join(h.Missing, "; ") + "."}
		h.Next = "Check again in a minute."
	case c.Desired == 0:
		h.Level = "none"
		h.Verdict = pageState{"idle", "Nothing from this plan is running on " + o.Platform + " right now, so there is nothing to measure."}
	default:
		h.Level = "healthy"
		h.Verdict = pageState{"good", cs.healthy}
	}
	return h
}
