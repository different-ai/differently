package cloudadmin

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"
)

// CloudAssetAPI is the Google API the Google Cloud inventory searches.
const CloudAssetAPI = "cloudasset.googleapis.com"

// The kinds of problem a scope's coverage names in Blocker.
const (
	// BlockerAPIDisabled: the cloud said the API the scan needs is turned
	// off in the scope. The local console offers to turn it on.
	BlockerAPIDisabled = "api-disabled"
	// BlockerAccessDenied: the signed-in account may not read the scope.
	BlockerAccessDenied = "access-denied"
)

var googleAccountName = regexp.MustCompile(`^[A-Za-z0-9._%+][A-Za-z0-9._%+-]*@[A-Za-z0-9.-]+$`)

// scopeProblem is a scope's coverage problem with its kind and whether some
// resources were still read.
type scopeProblem struct {
	message string
	blocker string
	partial bool
}

func (p *scopeProblem) Error() string { return p.message }

// gcloudArgs names the scan's account on a gcloud call, so the whole scan,
// and a step offered from it, belongs to one account.
func gcloudArgs(account string, args ...string) []string {
	if account != "" {
		args = append(args, "--account="+account)
	}
	return args
}

// googleAccount is the account gcloud uses now, or "" when there is none.
func (m *Manager) googleAccount(ctx context.Context) string {
	var accounts []struct{ Account, Status string }
	if m.read(ctx, &accounts, "gcloud", "auth", "list", "--format=json", "--quiet") != nil {
		return ""
	}
	for _, a := range accounts {
		if strings.EqualFold(a.Status, "ACTIVE") && len(a.Account) <= 320 && googleAccountName.MatchString(a.Account) {
			return a.Account
		}
	}
	return ""
}

// GoogleAccount is the account gcloud uses now, read the way a scan reads
// it, or "" when gcloud names none.
func (m *Manager) GoogleAccount(ctx context.Context) string { return m.googleAccount(ctx) }

func (m *Manager) googleResources(ctx context.Context, project, account string) ([]Resource, error) {
	if !projectID.MatchString(project) {
		return nil, fmt.Errorf("Invalid project ID.")
	}
	var assets []struct {
		Name, DisplayName, AssetType, Location, State string
		Labels                                        map[string]string
	}
	err := m.read(ctx, &assets, "gcloud", gcloudArgs(account, "asset", "search-all-resources", "--scope=projects/"+project, "--project="+project,
		"--query=labels.managed-by:differently OR labels.differently-installation:* OR labels.dly-installation:* OR name:differently* OR name:dly* OR displayName:differently* OR displayName:dly*",
		"--read-mask=name,displayName,assetType,location,labels,state", "--format=json", "--quiet")...)
	if err != nil {
		blocker, message := googleInventoryProblem(err)
		found, read, failed := m.googleDirect(ctx, project, account)
		switch {
		case len(read) == 0:
			message += " Could not read " + joinList(failed) + " directly either."
		case len(failed) == 0:
			message += " Only " + joinList(read) + " were read, each from its own API; other resources are not shown."
		default:
			message += " Only " + joinList(read) + " were read, each from its own API; other resources are not shown. Could not read " + joinList(failed) + " either."
		}
		return found, &scopeProblem{message: message, blocker: blocker, partial: len(read) > 0}
	}
	var out []Resource
	for _, a := range assets {
		name := path.Base(a.Name)
		e, i := ownership(rawResource{Name: name, Tags: a.Labels})
		if e == "" && named(a.DisplayName) {
			e = nameEvidence
		}
		if a.DisplayName != "" {
			name = a.DisplayName
		}
		if e != "" && a.Name != "" {
			out = append(out, Resource{ResourceSpec: ResourceSpec{"GCP", project, a.Name, a.AssetType, a.Location, i, a.State}, Name: name, Evidence: e})
		}
	}
	return out, nil
}

// googleInventoryProblem says why Cloud Asset Inventory could not be read,
// by what Google said.
func googleInventoryProblem(err error) (blocker, message string) {
	reason := cliReason(err)
	lower := strings.ToLower(reason)
	switch {
	// Google reports a turned-off API as PERMISSION_DENIED with the reason
	// SERVICE_DISABLED, so this comes before the access check.
	case googleAPIDisabled(reason):
		return BlockerAPIDisabled, "Cloud Asset Inventory is turned off in this Google Cloud project."
	case strings.Contains(lower, "permission_denied") || strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "does not have permission") || strings.Contains(lower, "forbidden"):
		return BlockerAccessDenied, "This account cannot search resources in this Google Cloud project. Ask for Cloud Asset Viewer access, or sign in with an account that has it."
	case reason != "":
		return "", "Could not read Cloud Asset Inventory. Google Cloud said: " + googleReason(reason)
	}
	return "", "Could not read Cloud Asset Inventory."
}

// googleAPIDisabled says whether Google answered that an API is turned off
// in the project.
func googleAPIDisabled(reason string) bool {
	lower := strings.ToLower(reason)
	return strings.Contains(lower, "service_disabled") || strings.Contains(lower, "accessnotconfigured") ||
		strings.Contains(lower, "has not been used in project") || strings.Contains(lower, "it is disabled")
}

var gcloudCommandPrefix = regexp.MustCompile(`^\(gcloud\.[A-Za-z0-9._-]+\)\s*`)

// googleReason is the line of gcloud's error that says why, without gcloud's
// own prefixes, short enough for one table cell.
func googleReason(reason string) string {
	line := ""
	for l := range strings.SplitSeq(reason, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			line = l
			break
		}
	}
	line = strings.TrimSpace(strings.TrimPrefix(line, "ERROR:"))
	line = gcloudCommandPrefix.ReplaceAllString(line, "")
	if r := []rune(line); len(r) > 200 {
		line = string(r[:200]) + "…"
	}
	return line
}

// googleList is one kind of resource Differently creates in a Google Cloud
// project, read through its own API.
type googleList struct {
	what string
	read func(context.Context, string, string) ([]rawResource, error)
}

// googleDirect reads what Differently creates in a Google Cloud project
// through the APIs that create it, for when Cloud Asset Inventory cannot be
// read. It keeps only what carries Differently's ownership labels or names,
// as the Cloud Asset query does, and uses the same resource names, types and
// states, so a definition compares the same either way. A list whose API is
// turned off holds nothing Differently made, since Differently turns that API
// on before creating anything with it.
func (m *Manager) googleDirect(ctx context.Context, project, account string) (found []Resource, read, failed []string) {
	lists := []googleList{
		{"GKE clusters", m.googleClusters},
		{"Cloud SQL instances", m.googleSQLInstances},
		{"VPC networks", m.googleNetworks},
	}
	results := make([][]rawResource, len(lists))
	errs := make([]error, len(lists))
	var wg sync.WaitGroup
	for i, list := range lists {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = list.read(ctx, project, account)
		}()
	}
	wg.Wait()
	for i, list := range lists {
		if errs[i] != nil && !googleAPIDisabled(cliReason(errs[i])) {
			failed = append(failed, list.what)
			continue
		}
		read = append(read, list.what)
		for _, r := range results[i] {
			if evidence, installation := ownership(r); evidence != "" {
				found = append(found, Resource{ResourceSpec: ResourceSpec{"GCP", project, r.ID, r.Type, r.Location, installation, r.State}, Name: r.Name, Evidence: evidence})
			}
		}
	}
	return found, read, failed
}

// readGoogleList reads one gcloud list as JSON. An empty answer is an empty
// list.
func (m *Manager) readGoogleList(ctx context.Context, out any, account string, args ...string) error {
	s, err := m.run(ctx, "gcloud", gcloudArgs(account, args...)...)
	if err != nil || s == "" {
		return err
	}
	return json.Unmarshal([]byte(s), out)
}

var googleResourceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,98}$`)

func (m *Manager) googleClusters(ctx context.Context, project, account string) ([]rawResource, error) {
	var clusters []struct {
		Name, Location, Status string
		ResourceLabels         map[string]string
	}
	if err := m.readGoogleList(ctx, &clusters, account, "container", "clusters", "list", "--project="+project, "--format=json", "--quiet"); err != nil {
		return nil, err
	}
	var out []rawResource
	for _, c := range clusters {
		if googleResourceName.MatchString(c.Name) && googleResourceName.MatchString(c.Location) {
			out = append(out, rawResource{ID: "//container.googleapis.com/projects/" + project + "/locations/" + c.Location + "/clusters/" + c.Name,
				Name: c.Name, Type: "container.googleapis.com/Cluster", Location: c.Location, State: c.Status, Tags: c.ResourceLabels})
		}
	}
	return out, nil
}

func (m *Manager) googleSQLInstances(ctx context.Context, project, account string) ([]rawResource, error) {
	var instances []struct {
		Name, Region, State string
		Settings            struct{ UserLabels map[string]string }
	}
	if err := m.readGoogleList(ctx, &instances, account, "sql", "instances", "list", "--project="+project, "--format=json", "--quiet"); err != nil {
		return nil, err
	}
	var out []rawResource
	for _, i := range instances {
		if googleResourceName.MatchString(i.Name) {
			out = append(out, rawResource{ID: "//cloudsql.googleapis.com/projects/" + project + "/instances/" + i.Name,
				Name: i.Name, Type: "sqladmin.googleapis.com/Instance", Location: i.Region, State: i.State, Tags: i.Settings.UserLabels})
		}
	}
	return out, nil
}

// googleNetworks carry no labels, so only a Differently name identifies one.
func (m *Manager) googleNetworks(ctx context.Context, project, account string) ([]rawResource, error) {
	var networks []struct{ Name string }
	if err := m.readGoogleList(ctx, &networks, account, "compute", "networks", "list", "--project="+project, "--format=json", "--quiet"); err != nil {
		return nil, err
	}
	var out []rawResource
	for _, n := range networks {
		if googleResourceName.MatchString(n.Name) {
			out = append(out, rawResource{ID: "//compute.googleapis.com/projects/" + project + "/global/networks/" + n.Name,
				Name: n.Name, Type: "compute.googleapis.com/Network", Location: "global"})
		}
	}
	return out, nil
}

// joinList writes "a", "a and b" or "a, b and c".
func joinList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}
