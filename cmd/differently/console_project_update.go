package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"go.yaml.in/yaml/v3"
)

// A project has one environment: the place it runs. It is chosen here, and
// any other plan saved for the project before that rule is shown apart.

// projectEnvironment is the plan a project runs from: one that has been
// deployed, or else the first one saved for it. The rest are returned apart.
func (a *localConsole) projectEnvironment(ctx context.Context, project string) (*savedPlan, []savedPlan) {
	plans := a.projectPlans(ctx, project)
	if len(plans) == 0 {
		return nil, nil
	}
	type rank struct {
		deployed bool
		saved    time.Time
	}
	ranks := map[string]rank{}
	for _, p := range plans {
		r := rank{deployed: slices.ContainsFunc(readActivity(p.File), func(e activityEvent) bool { return e.Kind == "deployment" })}
		if fi, err := os.Stat(filepath.Join(filepath.Dir(p.File), environmentProjectFile)); err == nil {
			r.saved = fi.ModTime()
		}
		ranks[p.File] = r
	}
	sort.SliceStable(plans, func(i, j int) bool {
		a, b := ranks[plans[i].File], ranks[plans[j].File]
		if a.deployed != b.deployed {
			return a.deployed
		}
		return a.saved.Before(b.saved)
	})
	return &plans[0], plans[1:]
}

func environmentOf(plan savedPlan) pageEnvironment {
	env := pageEnvironment{Name: plan.Name, File: plan.File, Preset: plan.Preset, Cloud: plan.Cloud, Account: plan.Account, Location: plan.Location,
		Cluster: plan.Cluster, Context: plan.Context, Namespace: plan.Namespace}
	if o := plan.Outline; o != nil {
		env.Title, env.Where, env.Provider, env.Next = o.Title, o.Where, o.Provider, o.Next
	}
	return env
}

// environmentLocked says whether where the project runs can still change:
// not once its cluster exists from here or it has been deployed. On a
// container service nothing exists before the first deployment, but a
// record that could not be read may say there was one.
func environmentLocked(p environmentPlan, st pageStatus, events []activityEvent) (bool, string) {
	deployed := st.Running != nil || st.Deployment == "deployed" || st.Deployment == "failed" || st.Deployment == "in-progress" ||
		slices.ContainsFunc(events, func(e activityEvent) bool { return e.Kind == "deployment" })
	onCluster := outlinePlatform(p) == platform.Cluster
	switch {
	case deployed:
		return true, "It has been deployed there, so where it runs is fixed. To run it somewhere else, start a new project."
	case onCluster && p.Cloud != "" && (st.Deployment != "unknown" || st.Reason == "unreachable"):
		return true, "Its cluster exists now, so where it runs is fixed. To run it somewhere else, start a new project."
	case !onCluster && st.Reason == "unreachable":
		return true, "Whether it is deployed on " + st.Platform + " could not be read, so where it runs stays fixed until it can be."
	}
	return false, ""
}

// environmentLine says where the project is, with its cluster only when
// its stack runs on one: the line under it says where that is otherwise.
func environmentLine(env pageEnvironment, p environmentPlan, st pageStatus, onCluster bool) string {
	place := "the cluster behind the kubectl context " + p.Context
	switch {
	case p.Cloud != "" && onCluster:
		place = cloudTitles[p.Cloud] + " · " + p.Location + " · cluster " + p.Cluster
	case p.Cloud != "":
		place = cloudTitles[p.Cloud] + " · " + p.Location
	}
	switch {
	case st.Running != nil, p.Preset == "sandboxes" && st.runtime == "installed":
		return "Deployed to " + place
	case env.Locked && st.Latest != nil:
		return "Deploying to " + place + " · nothing is running there yet"
	case env.Locked && onCluster:
		return "Its cluster is ready in " + place + " · nothing is deployed on it yet"
	case env.Locked && st.Deployment == "unknown":
		return "Planned for " + place + " · what runs there could not be read"
	case env.Locked:
		return "Planned for " + place + " · nothing is deployed there now"
	}
	return "Planned for " + place
}

// --- What an update changes.

// planSettings are the plan's settings, one line each, so an update can say
// exactly what it changes. An input's value is not kept, only whether it
// changed: one may be a person's address. References stay references.
func planSettings(m *manifest.Manifest, p environmentPlan) map[string]string {
	out := map[string]string{}
	if p.Cloud != "" {
		out["where.account"], out["where.location"], out["where.cluster"] = p.Account, p.Location, p.Cluster
	} else if p.Context != "" {
		out["where.context"] = p.Context
	}
	if m.Cluster != nil && m.Cluster.Nodes != nil {
		out["nodes.size"], out["nodes.count"] = m.Cluster.Nodes.Size, fmt.Sprint(m.Cluster.Nodes.Count)
	}
	for name, s := range m.Stacks {
		var flat map[string]any
		if b, err := json.Marshal(s); err != nil || json.Unmarshal(b, &flat) != nil {
			continue
		}
		var walk func(prefix string, v any)
		walk = func(prefix string, v any) {
			switch v := v.(type) {
			case map[string]any:
				for k, child := range v {
					walk(prefix+"."+k, child)
				}
			default:
				b, _ := json.Marshal(v)
				out[prefix] = strings.Trim(string(b), `"`)
			}
		}
		for k, v := range flat {
			switch {
			// The parts of the plan say how each need is supplied.
			case k == "needs", k == "registry", k == "description", k == "context":
			case k == "inputs":
				if inputs, ok := v.(map[string]any); ok {
					for in, value := range inputs {
						b, _ := json.Marshal(value)
						out[name+".inputs."+in] = "#" + fileDigest(b)
					}
				}
			default:
				walk(name+"."+k, v)
			}
		}
	}
	return out
}

func settingLabel(key string) string {
	labels := map[string]string{"where.account": "Cloud account", "where.location": "Region", "where.cluster": "Cluster",
		"where.context": "Cluster (kubectl context)", "nodes.size": "Node size", "nodes.count": "Node count"}
	if l, ok := labels[key]; ok {
		return l
	}
	_, rest, _ := strings.Cut(key, ".")
	switch {
	case rest == "version":
		return "Chart version"
	case rest == "release":
		return "Chart"
	case rest == "profile":
		return "Profile"
	case rest == "target":
		return "Target"
	case rest == "namespace":
		return "Namespace"
	case strings.HasPrefix(rest, "inputs."):
		return "Setting " + strings.TrimPrefix(rest, "inputs.")
	case strings.HasPrefix(rest, "values."):
		return "Chart value " + strings.TrimPrefix(rest, "values.")
	case strings.HasPrefix(rest, "parts"):
		return "Chart parts"
	}
	return rest
}

func settingsChanges(before, after map[string]string) []activityChange {
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	var out []activityChange
	for _, k := range sortedMapKeys(keys) {
		was, had := before[k]
		now, has := after[k]
		if was == now && had == has {
			continue
		}
		c := activityChange{Title: settingLabel(k), From: was, To: now}
		if !had {
			c.From = "Not set"
		}
		if !has {
			c.To = "Not set"
		}
		if strings.HasPrefix(was, "#") || strings.HasPrefix(now, "#") {
			c.From, c.To = "", "Changed"
		}
		out = append(out, c)
	}
	return out
}

// updateChanges is what the plan now says that the recorded event did not:
// components first, then the other settings.
func updateChanges(was *activityEvent, parts []snapshotPart, settings map[string]string) []activityChange {
	changes := planChanges(was.Parts, parts)
	if was.Settings == nil {
		return changes
	}
	more := settingsChanges(was.Settings, settings)
	// A new chart version is said once, as the chart version.
	if slices.ContainsFunc(more, func(c activityChange) bool { return c.Title == "Chart version" }) {
		changes = slices.DeleteFunc(changes, func(c activityChange) bool {
			return strings.HasPrefix(c.From, "Release ") && strings.HasPrefix(c.To, "Release ") && c.Delta == signed(0)
		})
	}
	return append(changes, more...)
}

// pagePending says whether what is saved is what is running.
type pagePending struct {
	// State is none (nothing runs to compare with), matches, changed, or
	// unknown when no record says what the running revision was deployed from.
	State    string           `json:"state"`
	Revision int              `json:"revision,omitempty"`
	Text     string           `json:"text"`
	Changes  []activityChange `json:"changes"`
	// Difference is what deploying the changes adds to the month.
	Difference string `json:"difference,omitempty"`
	// Failed is a later revision that tried to deploy them and failed.
	Failed int `json:"failed,omitempty"`
}

func pendingChanges(st pageStatus, events []activityEvent, parts []snapshotPart, settings map[string]string, difference string) *pagePending {
	out := &pagePending{State: "none", Changes: []activityChange{}}
	if st.Running == nil {
		out.Text = "Nothing from this plan is running, so there is nothing to compare it with."
		if st.Latest != nil && st.Latest.Status == "failed" {
			out.Text = fmt.Sprintf("The first deployment, %s, failed. Nothing from this plan is running.", releaseName(*st.Latest))
		}
		return out
	}
	out.Revision = st.Running.Revision
	failed := ""
	if st.Latest != nil && st.Latest.Status == "failed" && (st.Latest.Revision > st.Running.Revision || st.Latest.Revision == 0) {
		out.Failed, failed = st.Latest.Revision, releaseName(*st.Latest)
	}
	var deployed *activityEvent
	for i := len(events) - 1; i >= 0; i-- {
		if e := events[i]; e.Kind == "deployment" && e.Outcome == "deployed" && sameRelease(e, *st.Running) {
			deployed = &events[i]
			break
		}
	}
	running := releaseName(*st.Running)
	if deployed == nil {
		out.State = "unknown"
		out.Text = releaseTitle(*st.Running) + " is running, but this machine has no record of the setup file it was deployed from, so whether the saved plan matches it is not known."
		return out
	}
	out.Changes = updateChanges(deployed, parts, settings)
	if out.Changes == nil {
		out.Changes = []activityChange{}
	}
	if len(out.Changes) == 0 {
		out.State = "matches"
		out.Text = fmt.Sprintf("The saved plan matches %s, which is running.", running)
		return out
	}
	out.State, out.Difference = "changed", difference
	n := "1 change"
	if len(out.Changes) > 1 {
		n = fmt.Sprintf("%d changes", len(out.Changes))
	}
	out.Text = fmt.Sprintf("%s saved but not deployed yet. %s is still what runs.", n, releaseTitle(*st.Running))
	if failed != "" {
		out.Text = fmt.Sprintf("%s saved but not deployed: %s tried and failed. %s is still what runs.", n, failed, releaseTitle(*st.Running))
	}
	return out
}

// --- Routes.

func (a *localConsole) projectUpdateRoutes(mux *http.ServeMux) {
	// Where the project runs, before anything exists there.
	mux.HandleFunc("POST /local/projects/where", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Project  string `json:"project"`
			Account  string `json:"account"`
			Location string `json:"location"`
			Cluster  string `json:"cluster"`
			Context  string `json:"context"`
		}
		if !decodeLocalBody(w, r, &req) {
			return
		}
		plan, _ := a.projectEnvironment(r.Context(), req.Project)
		if plan == nil {
			refuseJSON(w, http.StatusNotFound, "this project has no environment saved on this machine")
			return
		}
		p := plan.environmentPlan
		st, _ := a.observeProjectPlan(r.Context(), p)
		if locked, why := environmentLocked(p, st, readActivity(p.File)); locked {
			refuseJSON(w, http.StatusConflict, why)
			return
		}
		a.applyMu.Lock()
		defer a.applyMu.Unlock()
		if err := moveEnvironment(p, req.Account, req.Location, req.Cluster, req.Context); err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		writeLocalJSON(w, map[string]string{"file": p.File})
	})
	// A plan saved for a project that already had its environment becomes
	// the environment of another project, one with none.
	mux.HandleFunc("POST /local/projects/plan-move", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			File      string `json:"file"`
			ProjectID string `json:"projectId"`
		}
		if !decodeLocalBody(w, r, &req) {
			return
		}
		var plan *savedPlan
		for _, p := range a.planList(r.Context()).Plans {
			if p.File == filepath.Clean(req.File) && p.Owned && p.Project != nil {
				plan = &p
				break
			}
		}
		if plan == nil {
			refuseJSON(w, http.StatusNotFound, "this plan is not saved for a project on this machine")
			return
		}
		to, err := a.environmentProject(r.Context(), req.ProjectID, plan.Project.Installation)
		if err != nil {
			refuseJSON(w, http.StatusForbidden, err.Error())
			return
		}
		if have, err := projectEnvironments(to); err != nil || len(have) > 0 {
			refuseJSON(w, http.StatusConflict, "that project already has its environment. Choose a project with none")
			return
		}
		data, _ := json.Marshal(to)
		if err := os.WriteFile(filepath.Join(filepath.Dir(plan.File), environmentProjectFile), data, 0o600); err != nil {
			refuseJSON(w, http.StatusInternalServerError, "could not record the plan's new project")
			return
		}
		writeLocalJSON(w, map[string]string{"projectId": to.ProjectID})
	})
}

// moveEnvironment rewrites where a plan runs in its own files, keeping every
// other line of the setup file as the person left it. An empty cluster
// keeps the cluster name as it is: a stack on a container service has no
// cluster to name, so the page does not ask for one.
func moveEnvironment(p environmentPlan, account, location, cluster, kubeContext string) error {
	d, err := readStackDoc(p.File)
	if err != nil {
		return err
	}
	top := d.top()
	if top == nil {
		return errors.New("the setup file is not a mapping")
	}
	oneLine := func(v string) bool {
		return v != "" && len(strings.Fields(v)) == 1 && !strings.HasPrefix(v, "-") && !strings.ContainsRune(v, 0)
	}
	var services []byte
	switch {
	case p.Cloud != "":
		if !oneLine(account) || !oneLine(location) {
			return errors.New("give the cloud account and the region, each as one word")
		}
		set := map[string]string{"targets." + p.Target + ".account": account, "targets." + p.Target + ".location": location}
		if cluster != "" {
			if !installClusterName.MatchString(cluster) {
				return errors.New("use 2 to 40 lowercase letters, digits or hyphens for the cluster name, starting with a letter and ending with a letter or digit")
			}
			set["cluster.name"] = cluster
		}
		for path, v := range set {
			if err := yamlSet(top, strings.Split(path, "."), v); err != nil {
				return err
			}
		}
	case p.Preset == "custom":
		if !oneLine(kubeContext) {
			return errors.New("give the kubectl context of the cluster")
		}
		svc := filepath.Join(filepath.Dir(p.File), "services", "environment.json")
		var saved map[string]any
		b, err := os.ReadFile(svc)
		if err != nil || json.Unmarshal(b, &saved) != nil {
			return errors.New("could not read the saved services")
		}
		saved["context"] = kubeContext
		if services, err = json.Marshal(saved); err != nil {
			return err
		}
	default:
		if !oneLine(kubeContext) {
			return errors.New("give the kubectl context of the cluster")
		}
		stacks := yamlChild(top, "stacks")
		if stacks == nil || stacks.Kind != yaml.MappingNode {
			return errors.New("the setup file has no stacks to point at a cluster")
		}
		for i := 0; i+1 < len(stacks.Content); i += 2 {
			if err := yamlSet(stacks.Content[i+1], []string{"context"}, kubeContext); err != nil {
				return err
			}
		}
	}
	if services != nil {
		// A services plan keeps its cluster beside the setup file.
		return os.WriteFile(filepath.Join(filepath.Dir(p.File), "services", "environment.json"), services, 0o600)
	}
	before := d.raw
	if _, err := writeStackDoc(d, fileDigest(d.raw)); err != nil {
		return err
	}
	// What was written must still be a plan this console reads.
	if m, err := manifest.Load(p.File); err == nil {
		if _, err = infraFromManifest(m); err == nil {
			return nil
		}
	}
	_ = os.WriteFile(p.File, before, 0o600)
	return errors.New("that would leave a setup file this console cannot read, so nothing was changed")
}
