package cloudadmin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

const ownershipKey = "managed-by"
const installationKey = "differently-installation"
const nameEvidence = "Name match"

type ResourceSpec struct {
	Provider     string `json:"provider"`
	Scope        string `json:"scope"`
	ID           string `json:"id"`
	Kind         string `json:"kind,omitempty"`
	Region       string `json:"region,omitempty"`
	Installation string `json:"installation,omitempty"`
	State        string `json:"state,omitempty"`
}
type Resource struct {
	ResourceSpec
	Name     string `json:"name"`
	Evidence string `json:"evidence"`
}
type Coverage struct {
	Provider string `json:"provider"`
	Scope    string `json:"scope"`
	Problem  string `json:"problem,omitempty"`
}
type Inventory struct {
	CheckedAt time.Time  `json:"checkedAt"`
	Resources []Resource `json:"resources"`
	Coverage  []Coverage `json:"coverage"`
}

type rawResource struct {
	ID, Name, Type, Location, State string
	Tags                            map[string]string
}

func named(name string) bool {
	s := strings.ToLower(name)
	return s == "differently" || strings.HasPrefix(s, "differently-") || strings.HasPrefix(s, "dly-")
}

func ownership(r rawResource) (string, string) {
	if r.Tags[ownershipKey] == "differently" || r.Tags[installationKey] != "" {
		return "Ownership metadata", r.Tags[installationKey]
	}
	if named(r.Name) {
		return nameEvidence, ""
	}
	return "", ""
}

func (m *Manager) read(ctx context.Context, out any, cli string, args ...string) error {
	s, err := m.run(ctx, cli, args...)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(s), out)
}

func (m *Manager) scopes(ctx context.Context, provider string) ([]string, error) {
	var ids []string
	if provider == "Azure" {
		err := m.read(ctx, &ids, "az", "account", "list", "--query", "[?state=='Enabled'].id", "-o", "json", "--only-show-errors")
		return ids, err
	}
	var projects []struct{ ProjectID string }
	err := m.read(ctx, &projects, "gcloud", "projects", "list", "--filter=lifecycleState:ACTIVE", "--format=json(projectId)", "--quiet")
	for _, p := range projects {
		ids = append(ids, p.ProjectID)
	}
	return ids, err
}

// Scan starts from the signed-in accounts on every run. Per-scope coverage is
// kept even when one project, subscription, or page could not be read.
func (m *Manager) Scan(ctx context.Context) Inventory {
	out := Inventory{Resources: []Resource{}, Coverage: []Coverage{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for _, provider := range []string{"Azure", "GCP"} {
		ids, err := m.scopes(ctx, provider)
		if err != nil || len(ids) == 0 {
			problem := "No accessible scopes returned."
			if err != nil {
				problem = map[string]string{"Azure": "Could not list subscriptions. Check az login.", "GCP": "Could not list projects. Check gcloud auth login and project access."}[provider]
			}
			mu.Lock()
			out.Coverage = append(out.Coverage, Coverage{provider, "", problem})
			mu.Unlock()
			continue
		}
		for _, id := range ids {
			slots <- struct{}{}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				var items []Resource
				var err error
				if provider == "Azure" {
					items, err = m.azureResources(ctx, id)
				} else {
					items, err = m.googleResources(ctx, id)
				}
				c := Coverage{Provider: provider, Scope: id}
				if err != nil {
					c.Problem = err.Error()
				}
				mu.Lock()
				out.Resources = append(out.Resources, items...)
				out.Coverage = append(out.Coverage, c)
				mu.Unlock()
			}()
		}
	}
	wg.Wait()
	sort.Slice(out.Coverage, func(i, j int) bool {
		a, b := out.Coverage[i], out.Coverage[j]
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		return a.Scope < b.Scope
	})
	sort.Slice(out.Resources, func(i, j int) bool {
		return resourceKey(out.Resources[i].ResourceSpec) < resourceKey(out.Resources[j].ResourceSpec)
	})
	out.CheckedAt = time.Now().UTC()
	return out
}
func resourceKey(s ResourceSpec) string {
	id := s.ID
	if s.Provider == "Azure" {
		id = strings.ToLower(id)
	}
	return s.Provider + "\x00" + s.Scope + "\x00" + id
}

func (m *Manager) azureResources(ctx context.Context, sub string) ([]Resource, error) {
	if !subscriptionID.MatchString(sub) {
		return nil, fmt.Errorf("Invalid subscription ID.")
	}
	var out []Resource
	groups := map[string]rawResource{}
	add := func(r rawResource, evidence, installation string) {
		if r.ID != "" && evidence != "" {
			out = append(out, Resource{ResourceSpec: ResourceSpec{"Azure", sub, r.ID, r.Type, r.Location, installation, r.State}, Name: r.Name, Evidence: evidence})
		}
	}
	var gs []rawResource
	err := m.read(ctx, &gs, "az", "group", "list", "--subscription", sub, "--query", "[].{id:id,name:name,type:type,location:location,state:properties.provisioningState,tags:tags}", "-o", "json", "--only-show-errors")
	for _, r := range gs {
		groups[strings.ToLower(r.Name)] = r
		e, i := ownership(r)
		add(r, e, i)
	}
	base := "https://management.azure.com/subscriptions/" + sub + "/resources"
	next := base + "?api-version=2021-04-01&$expand=provisioningState"
	seen := map[string]bool{}
	for next != "" {
		u, e := url.Parse(next)
		if e != nil || u.Scheme != "https" || u.Host != "management.azure.com" || u.User != nil || !strings.EqualFold(u.Path, "/subscriptions/"+sub+"/resources") || seen[next] {
			return out, fmt.Errorf("Could not follow the Azure inventory continuation.")
		}
		seen[next] = true
		var page struct {
			NextLink string
			Value    []rawResource
		}
		e = m.read(ctx, &page, "az", "rest", "--method", "get", "--url", next, "--subscription", sub, "--query", "{nextLink:nextLink,value:value[].{id:id,name:name,type:type,location:location,state:provisioningState,tags:tags}}", "-o", "json", "--only-show-errors")
		if e != nil || page.Value == nil {
			return out, fmt.Errorf("Resource scan incomplete. Check Azure Resource Manager read access.")
		}
		for _, r := range page.Value {
			evidence, installation := ownership(r)
			parts := strings.Split(strings.Trim(r.ID, "/"), "/")
			if len(parts) >= 4 && strings.EqualFold(parts[2], "resourceGroups") {
				group := groups[strings.ToLower(parts[3])]
				ge, gi := ownership(group)
				if evidence != "Ownership metadata" && ge == "Ownership metadata" {
					evidence, installation = "Resource group metadata", gi
				}
				if evidence == "" && named(parts[3]) {
					evidence = nameEvidence
				}
			}
			add(r, evidence, installation)
		}
		next = page.NextLink
	}
	if err != nil {
		return out, fmt.Errorf("Resource groups could not be read. Group ownership is incomplete.")
	}
	return out, nil
}

func (m *Manager) googleResources(ctx context.Context, project string) ([]Resource, error) {
	if !projectID.MatchString(project) {
		return nil, fmt.Errorf("Invalid project ID.")
	}
	var assets []struct {
		Name, DisplayName, AssetType, Location, State string
		Labels                                        map[string]string
	}
	err := m.read(ctx, &assets, "gcloud", "asset", "search-all-resources", "--scope=projects/"+project,
		"--query=labels.managed-by:differently OR labels.differently-installation:* OR name:differently* OR name:dly* OR displayName:differently* OR displayName:dly*",
		"--read-mask=name,displayName,assetType,location,labels,state", "--format=json", "--quiet")
	if err != nil {
		return nil, fmt.Errorf("Could not read Cloud Asset Inventory. Check that the API is enabled and this account can search the project.")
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
