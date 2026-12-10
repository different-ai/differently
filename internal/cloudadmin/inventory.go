package cloudadmin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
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
	// Partial says some resources were read another way while the scope's
	// inventory could not be read; Problem says why and what was read.
	Partial bool `json:"partial,omitempty"`
	// Blocker names the kind of problem, by what the cloud said, when the
	// local console explains it or can remove it with a step:
	// BlockerAPIDisabled or BlockerAccessDenied.
	Blocker string `json:"blocker,omitempty"`
}
type Inventory struct {
	CheckedAt time.Time  `json:"checkedAt"`
	Resources []Resource `json:"resources"`
	Coverage  []Coverage `json:"coverage"`
	// GoogleAccount is the gcloud account the scan read Google Cloud
	// projects as. Every gcloud call of the scan names it.
	GoogleAccount string `json:"googleAccount,omitempty"`
}

type rawResource struct {
	ID, Name, Type, Location, State string
	Tags                            map[string]string
}

func named(name string) bool {
	s := strings.ToLower(name)
	if strings.HasPrefix(s, "dly:") {
		installation, sandbox, ok := strings.Cut(s[len("dly:"):], ":")
		return ok && installation != "" && sandbox != ""
	}
	return s == "differently" || strings.HasPrefix(s, "differently-") || strings.HasPrefix(s, "dly-")
}

func ownership(r rawResource) (string, string) {
	installation := r.Tags[installationKey]
	if installation == "" {
		installation = r.Tags["dly-installation"]
	}
	if r.Tags[ownershipKey] == "differently" || installation != "" {
		return "Ownership metadata", installation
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

func (m *Manager) scopes(ctx context.Context, provider, googleAccount string) ([]string, error) {
	var ids []string
	if provider == "Azure" {
		err := m.read(ctx, &ids, "az", "account", "list", "--query", "[?state=='Enabled'].id", "-o", "json", "--only-show-errors")
		return ids, err
	}
	if provider == "AWS" {
		return m.awsAccountScope(ctx)
	}
	var projects []struct{ ProjectID string }
	err := m.read(ctx, &projects, "gcloud", gcloudArgs(googleAccount, "projects", "list", "--filter=lifecycleState:ACTIVE", "--format=json(projectId)", "--quiet")...)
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
	// The Google Cloud account is read once, before any project, and named
	// on every gcloud call after it.
	googleAccount := m.googleAccount(ctx)
	out.GoogleAccount = googleAccount
	for _, provider := range []string{"Azure", "AWS", "GCP"} {
		ids, err := m.scopes(ctx, provider, googleAccount)
		if err != nil || len(ids) == 0 {
			problem := noScopes(provider, googleAccount)
			if err != nil {
				problem = map[string]string{"Azure": "Could not list subscriptions. Check az login.", "AWS": "Could not read the AWS account. Check aws configure or aws sso login.", "GCP": "Could not list projects. Check gcloud auth login and project access."}[provider]
			}
			mu.Lock()
			out.Coverage = append(out.Coverage, Coverage{Provider: provider, Problem: problem})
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
				switch provider {
				case "Azure":
					items, err = m.azureResources(ctx, id)
				case "AWS":
					items, err = m.awsResources(ctx, id)
				default:
					items, err = m.googleResources(ctx, id, googleAccount)
				}
				c := Coverage{Provider: provider, Scope: id}
				if err != nil {
					c.Problem = err.Error()
					var problem *scopeProblem
					if errors.As(err, &problem) {
						c.Partial, c.Blocker = problem.partial, problem.blocker
					}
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

// Azure treats tag names as case-insensitive.
func azureTags(tags map[string]string) map[string]string {
	normalized := make(map[string]string, len(tags))
	for key, value := range tags {
		normalized[strings.ToLower(key)] = value
	}
	return normalized
}

func (m *Manager) azureResources(ctx context.Context, sub string) ([]Resource, error) {
	if !subscriptionID.MatchString(sub) {
		return nil, fmt.Errorf("Invalid subscription ID.")
	}
	var out []Resource
	incompleteVaults := 0
	seenResources := map[string]bool{}
	groups := map[string]rawResource{}
	add := func(r rawResource, evidence, installation string) {
		if r.ID != "" && evidence != "" && !seenResources[strings.ToLower(r.ID)] {
			seenResources[strings.ToLower(r.ID)] = true
			out = append(out, Resource{ResourceSpec: ResourceSpec{"Azure", sub, r.ID, r.Type, r.Location, installation, r.State}, Name: r.Name, Evidence: evidence})
		}
	}
	var gs []rawResource
	err := m.read(ctx, &gs, "az", "group", "list", "--subscription", sub, "--query", "[].{id:id,name:name,type:type,location:location,state:properties.provisioningState,tags:tags}", "-o", "json", "--only-show-errors")
	for _, r := range gs {
		r.Tags = azureTags(r.Tags)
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
			r.Tags = azureTags(r.Tags)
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
			if strings.EqualFold(r.Type, "Microsoft.KeyVault/vaults") && vaultName.MatchString(r.Name) {
				// Data-plane secret metadata can be listed without reading secret values.
				var entries []struct {
					Name    string
					Tags    map[string]string
					Enabled *bool
				}
				if e := m.read(ctx, &entries, "az", "keyvault", "secret", "list", "--subscription", sub, "--vault-name", r.Name, "--query", "[].{name:name,tags:tags,enabled:attributes.enabled}", "-o", "json", "--only-show-errors"); e != nil {
					incompleteVaults++
					continue
				}
				for _, entry := range entries {
					if !azureName.MatchString(entry.Name) {
						continue
					}
					secret := rawResource{ID: r.ID + "/secrets/" + entry.Name, Name: entry.Name, Type: "Microsoft.KeyVault/vaults/secrets", Location: r.Location, Tags: azureTags(entry.Tags)}
					if entry.Enabled != nil {
						if *entry.Enabled {
							secret.State = "Enabled"
						} else {
							secret.State = "Disabled"
						}
					}
					evidence, install := ownership(secret)
					add(secret, evidence, install)
				}
			}
		}
		next = page.NextLink
	}
	var problems []string
	if err != nil {
		problems = append(problems, "Resource groups could not be read. Group ownership is incomplete.")
	}
	if incompleteVaults > 0 {
		problems = append(problems, fmt.Sprintf("Secret metadata could not be read in %d vault(s).", incompleteVaults))
	}
	if len(problems) > 0 {
		return out, errors.New(strings.Join(problems, " "))
	}
	return out, nil
}

// noScopes says why a signed-in cloud returned nothing to scan, and the
// role that lets the account see a project or subscription.
func noScopes(provider, googleAccount string) string {
	switch provider {
	case "GCP":
		who, member := "This account", "user:ACCOUNT"
		if googleAccount != "" {
			who, member = googleAccount, "user:"+googleAccount
			if strings.HasSuffix(googleAccount, ".gserviceaccount.com") {
				member = "serviceAccount:" + googleAccount
			}
		}
		return fmt.Sprintf("%s can see no project: listing one needs resourcemanager.projects.get on it, which roles/browser gives. A project's owner runs gcloud projects add-iam-policy-binding PROJECT --member=%s --role=roles/browser. Searching its resources then needs roles/cloudasset.viewer there too.", who, member)
	case "Azure":
		return "This account can see no enabled subscription. A subscription's owner gives it the Reader role there (az role assignment create --role Reader --scope /subscriptions/ID --assignee ACCOUNT), or sign in with az login to an account that has one."
	}
	return "No account was returned to scan."
}
