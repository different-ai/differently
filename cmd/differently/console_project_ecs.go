package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// A stack on Amazon ECS, as the project page reads it: the release record
// apply keeps beside the stack's state and each service's tasks, read the
// way diff and apply read them. Nothing here changes anything.

// observeECS reads what is deployed of the plan's stack on Amazon ECS. What
// could not be read is said, never guessed.
func observeECS(ctx context.Context, p environmentPlan) (planObservation, []planWorkload) {
	o := planObservation{Deployment: "unknown", Platform: platform.ECS.Title()}
	if _, err := toolLook("aws"); err != nil {
		o.Reason = "no-tools"
		return o, nil
	}
	m, err := manifest.Load(p.File)
	if err != nil {
		o.Reason = "unreachable"
		return o, nil
	}
	_, stack := planRelease(p)
	at, err := ecsPlatform{}.Locate(ctx, m, stack, m.Stacks[stack])
	if err != nil {
		o.Reason = "unreachable"
		return o, nil
	}
	o.ecsAt = at.ECS
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r, err := at.ECS.release(ctx, stack)
	if err != nil {
		o.Reason = "unreachable"
		if !cloudSignedIn(ctx, "aws") {
			o.SignIn = "aws"
		}
		return o, nil
	}
	if r == nil {
		o.Deployment = "none"
		return o, nil
	}
	o.ecs = r
	switch r.Status {
	case "deployed", "failed":
		o.Deployment = r.Status
	default:
		o.Deployment = "in-progress"
	}
	h, err := ecsPlatform{}.Health(ctx, at)
	if err != nil {
		return o, nil
	}
	var out []planWorkload
	for _, s := range h.Services {
		out = append(out, planWorkload{Kind: "ECS service", Name: strings.TrimPrefix(s.Name, "service/"), Ready: min(s.Ready, s.Desired), Desired: s.Desired})
		o.Ready += min(s.Ready, s.Desired)
		o.Desired += s.Desired
	}
	o.Workloads = true
	return o, out
}

// ecsRevisions are what the release record says: the version the last
// apply tried, and the one serving, which is the same unless that apply
// failed. The record keeps no numbered history: a release is named by its
// chart version, and the timeline keeps what this machine saw of it.
func ecsRevisions(r *ecsRelease) (latest pageRevision, running *pageRevision) {
	at, _ := time.Parse(time.RFC3339, r.At)
	latest = pageRevision{Version: r.Attempt, Status: r.Status, Updated: at,
		update: len(r.Previous) > 0 || r.Status == "failed" && r.Version != ""}
	if latest.Version == "" {
		latest.Version = r.Version
	}
	switch {
	case r.Status == "failed" && r.Version != "":
		latest.Description = fmt.Sprintf("Version %s did not take over: version %s kept serving.", latest.Version, r.Version)
		running = &pageRevision{Version: r.Version, Status: "deployed"}
	case r.Status == "failed":
		latest.Description = fmt.Sprintf("Version %s did not take over, and no earlier version was serving.", latest.Version)
	case r.Status == "deployed":
		running = &latest
	}
	return latest, running
}

// releaseName is a release in a sentence: "revision 3" from Helm, "version
// 0.18.75" from a record that numbers none.
func releaseName(r pageRevision) string {
	if r.Revision > 0 {
		return fmt.Sprintf("revision %d", r.Revision)
	}
	return "version " + r.Version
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
// values, so its time, which apply writes, tells those apart.
func deploymentKey(revision int, version, outcome string, at time.Time) string {
	if revision > 0 {
		return fmt.Sprintf("%d %s", revision, outcome)
	}
	return fmt.Sprintf("v%s %s %s", version, outcome, at.UTC().Format(time.RFC3339))
}

// ecsPartState is the state of the application on Amazon ECS: its
// services' tasks. Its other parts are not read one by one.
func ecsPartState(o planObservation, own []planWorkload) pageState {
	switch {
	case o.Deployment == "unknown":
		return pageState{"idle", "Not checked: Amazon ECS could not be read"}
	case o.Deployment == "none":
		return pageState{"idle", "Not deployed"}
	case len(own) == 0 && !o.Workloads:
		return pageState{"warn", "Deployed, tasks not read"}
	case len(own) == 0:
		return pageState{"warn", "No service found on Amazon ECS"}
	}
	ready, desired := 0, 0
	for _, w := range own {
		ready, desired = ready+w.Ready, desired+w.Desired
	}
	text := fmt.Sprintf("%d of %d tasks running", ready, desired)
	switch {
	case desired == 0:
		return pageState{"idle", "Scaled to zero"}
	case ready == desired:
		return pageState{"good", "Running · " + text}
	}
	return pageState{"warn", "Not ready · " + text}
}

// healthService is one ECS service of a component, with its tasks.
type healthService struct {
	Name    string    `json:"name"`
	State   pageState `json:"state"`
	Ready   int       `json:"ready"`
	Desired int       `json:"desired"`
}

func ecsHealthRules() []string {
	return []string{
		"Failing: a service has none of its tasks running.",
		"Under strain: a service has fewer tasks running than it asks for.",
		"Healthy: every service runs all the tasks it asks for. Amazon ECS counts a task as running once its containers start, before the load balancer’s health check passes.",
	}
}

// ecsHealthCommands are the reads, as this machine runs them.
func ecsHealthCommands(o planObservation, stack string, workloads []planWorkload) []string {
	pl := o.ecsAt
	if pl == nil {
		return []string{"aws s3 cp s3://<the target’s state bucket>/stacks/" + stack + "/" + ecsReleaseKey + " -",
			"aws ecs describe-services --cluster <cluster> --services <the stack’s services>"}
	}
	services := []string{"<the stack’s services>"}
	if len(workloads) > 0 {
		services = services[:0]
		for _, w := range workloads {
			services = append(services, w.Name)
		}
	}
	return []string{
		"aws " + strings.Join(awsArgs(pl.target, "s3", "cp", "s3://"+pl.bucket()+"/stacks/"+stack+"/"+ecsReleaseKey, "-"), " "),
		"aws " + strings.Join(awsArgs(pl.target, append([]string{"ecs", "describe-services", "--cluster", pl.cluster, "--services"}, services...)...), " "),
	}
}

// ecsHealthGaps names what the Health tab does not read on Amazon ECS.
func ecsHealthGaps(parts []planPart) []healthGap {
	gaps := []healthGap{
		{Title: "CPU and memory in use", Detail: "Amazon ECS reports them to Amazon CloudWatch, which this view does not read. Read them there, per service."},
		{Title: "Stopped tasks", Detail: "This view counts running tasks. Why a task stopped is in the service’s events and its stopped tasks, in the Amazon ECS console."},
		{Title: "Request latency and errors", Detail: "This view does not time requests or count failed ones. The load balancer’s metrics are in Amazon CloudWatch."},
	}
	for _, part := range parts {
		switch {
		case part.Off:
		case part.Kind != "" && part.Supply == "create":
			gaps = append(gaps, healthGap{Title: part.Title, Detail: "A managed service. Its load is not read here: read it in Amazon CloudWatch."})
		case part.Kind != "" && part.Supply == "existing":
			gaps = append(gaps, healthGap{Title: part.Title, Detail: "One you already run, outside this plan. Its load is not read here: read it in the monitoring of wherever it runs."})
		}
	}
	return gaps
}

// ecsHealth is the Health tab of a deployed stack on Amazon ECS: each
// service's running tasks against the tasks it asks for.
func ecsHealth(h projectHealth, parts []planPart, o planObservation, workloads []planWorkload) projectHealth {
	c := healthComponent{ID: "app", Title: "Application", Pending: []healthPending{}, Containers: []healthContainer{}, Services: []healthService{}}
	for _, part := range parts {
		if part.ID == "app" {
			c.Title = part.Title
		}
	}
	for _, w := range workloads {
		s := healthService{Name: w.Name, Ready: w.Ready, Desired: w.Desired}
		switch {
		case w.Desired == 0:
			s.State = pageState{"idle", "Scaled to zero"}
		case w.Ready == 0:
			s.State = pageState{"bad", "No task running"}
			h.Findings = append(h.Findings, healthFinding{Level: "failing", Subject: c.Title,
				Text: fmt.Sprintf("has none of the %s of its service %s running", plural(w.Desired, "task", "tasks"), w.Name),
				Next: "Open the service in the Amazon ECS console: its events and stopped tasks say why a task does not stay running."})
		case w.Ready < w.Desired:
			s.State = pageState{"warn", fmt.Sprintf("%d of %d tasks running", w.Ready, w.Desired)}
			h.Findings = append(h.Findings, healthFinding{Level: "strain", Subject: c.Title,
				Text: fmt.Sprintf("has %d of the %d tasks of its service %s running", w.Ready, w.Desired, w.Name),
				Next: "Open the service in the Amazon ECS console: its events say why a task is not running."})
		default:
			s.State = pageState{"good", fmt.Sprintf("%d of %d tasks running", w.Ready, w.Desired)}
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
		h.Missing = append(h.Missing, "the services’ tasks: Amazon ECS did not describe them")
	case c.Level == "healthy" && c.Desired == 0:
		c.Level = "idle"
	}
	c.State = healthLevels[c.Level]
	switch c.Level {
	case "idle":
		c.State.Text = "Scaled to zero: nothing to measure"
	case "unmeasured":
		c.State.Text = "Its tasks could not be read"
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
		h.Verdict = pageState{"good", "Healthy: every service runs all the tasks it asks for."}
	}
	return h
}
