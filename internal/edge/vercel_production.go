package edge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

type vercelProject struct {
	ID, AccountID, Name                                                     string
	Framework, RootDirectory, BuildCommand, InstallCommand, OutputDirectory string
	Link                                                                    json.RawMessage
	Targets                                                                 map[string]*deployment
}

type vercelHTTPError struct {
	Method, Path string
	Status       int
}

func (e *vercelHTTPError) Error() string {
	return fmt.Sprintf("Vercel %s %s: HTTP %d", e.Method, e.Path, e.Status)
}

func vercelNotFound(err error) bool {
	var e *vercelHTTPError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// Production is project-wide. Both the project ID and the stack-specific
// project name must match. A linked repository or a different publisher's
// production release makes this project ineligible.
func (r *Resource) checkProductionProject(ctx context.Context, p vercelProject, owner string) ([]string, error) {
	v := r.settings.Vercel
	name := r.resourceName(v.TeamID)
	if p.Name != name {
		return nil, fmt.Errorf("production requires a dedicated Vercel project named %s in %s; create it without a Git repository and set its projectId", name, v.TeamID)
	}
	if len(p.Link) > 0 && string(p.Link) != "null" {
		return nil, errors.New("this production project has a linked Git repository; use a dedicated project without another publisher")
	}
	if active := p.Targets["production"]; active != nil && active.Meta["differentlyOwner"] != owner {
		return nil, errors.New("the project's current production deployment belongs to another publisher")
	}
	type domain struct {
		Name, ProjectID, Redirect, GitBranch, CustomEnvironmentID string
		Verified                                                  bool
	}
	var domains []string
	found := false
	q := url.Values{"limit": {"100"}, "target": {"production"}, "redirects": {"false"}}
	for {
		var page struct {
			Domains    []domain
			Pagination struct{ Next *int64 }
		}
		if err := r.vercel(ctx, "GET", "/v9/projects/"+v.ProjectID+"/domains", q, nil, &page); err != nil {
			return nil, err
		}
		for _, d := range page.Domains {
			if d.ProjectID != p.ID {
				return nil, errors.New("Vercel returned a domain outside the dedicated project")
			}
			if d.GitBranch != "" || d.CustomEnvironmentID != "" || d.Redirect != "" {
				continue
			}
			if d.Name == v.ProductionDomain && d.Verified {
				found = true
			}
			if d.Name != v.ProductionDomain && !strings.HasSuffix(d.Name, ".vercel.app") {
				return nil, fmt.Errorf("the project also serves production domain %s; use a dedicated project with only the reviewed custom domain", d.Name)
			}
			domains = append(domains, d.Name)
		}
		if page.Pagination.Next == nil {
			break
		}
		next := strconv.FormatInt(*page.Pagination.Next, 10)
		if next == q.Get("until") {
			return nil, errors.New("Vercel returned a repeated domain page")
		}
		q.Set("until", next)
	}
	if !found {
		return nil, fmt.Errorf("attach %s to Production in the dedicated Vercel project's Domains settings and complete domain verification", v.ProductionDomain)
	}
	// An alias can be moved separately from the project's production target.
	// Verify its current publisher too before replacing what serves here.
	for _, domain := range domains {
		if _, err := r.productionServing(ctx, domain, "", owner); err != nil {
			return nil, err
		}
	}
	sort.Strings(domains)
	return domains, nil
}

// productionServing looks up the actual alias routing record. READY alone
// means the build finished, and may precede assignment of a production domain.
func (r *Resource) productionServing(ctx context.Context, domain, want, owner string) (bool, error) {
	v := r.settings.Vercel
	var alias struct{ Alias, ProjectID, DeploymentID, Redirect string }
	err := r.vercel(ctx, "GET", "/v4/aliases/"+domain, url.Values{}, nil, &alias)
	if vercelNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if alias.ProjectID != v.ProjectID || alias.Alias != domain || alias.Redirect != "" {
		return false, errors.New("production alias belongs to a different project or redirects elsewhere")
	}
	if alias.DeploymentID == "" {
		return false, nil
	}
	if !deploymentID.MatchString(alias.DeploymentID) {
		return false, errors.New("invalid deployment ID on production alias")
	}
	if want != "" && alias.DeploymentID == want {
		return true, nil
	}
	var current deployment
	if err := r.vercel(ctx, "GET", "/v13/deployments/"+alias.DeploymentID, url.Values{}, nil, &current); err != nil {
		return false, err
	}
	if current.ID != alias.DeploymentID || current.Target != "production" || current.Meta["differentlyOwner"] != owner {
		return false, errors.New("the configured production alias currently serves another publisher's deployment")
	}
	return false, nil
}
