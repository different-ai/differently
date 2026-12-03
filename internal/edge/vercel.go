package edge

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/chart"
)

const vercelAPI = "https://api.vercel.com"

type deployment struct {
	ID         string
	UID        string // v7 list responses
	ReadyState string
	Target     string
	URL        string
	Meta       map[string]string
}

func (r *Resource) vercel(ctx context.Context, method, path string, q url.Values, body io.Reader, out any) error {
	q.Set("teamId", r.settings.Vercel.TeamID)
	resp, err := r.request(ctx, method, vercelAPI+path+"?"+q.Encode(), "application/json", body, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return &vercelHTTPError{Method: method, Path: path, Status: resp.StatusCode}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out); err != nil {
		return fmt.Errorf("Vercel %s %s returned an invalid response", method, path)
	}
	return nil
}

func (r *Resource) function(ctx context.Context, apply bool) (Status, error) {
	v := r.settings.Vercel
	var project vercelProject
	if err := r.vercel(ctx, "GET", "/v9/projects/"+v.ProjectID, url.Values{}, nil, &project); err != nil {
		if v.ProductionDomain != "" {
			return Status{}, fmt.Errorf("read dedicated production project %s (set its ID in projectId): %w", r.resourceName(v.TeamID), err)
		}
		return Status{}, fmt.Errorf("read function project: %w", err)
	}
	if project.ID != v.ProjectID || project.AccountID != v.TeamID || project.Name == "" {
		return Status{}, errors.New("Vercel returned a different project or team")
	}
	if project.Framework != "" || project.RootDirectory != "" || project.BuildCommand != "" || project.InstallCommand != "" || project.OutputDirectory != "" {
		return Status{}, errors.New("use a Vercel project with the Other framework preset, repository root and default build settings for a standalone function")
	}
	owner := r.resourceName(v.TeamID + "/" + v.ProjectID)
	rev := owner + "-" + digest(r.source)
	mode := "preview"
	q := url.Values{"projectId": {v.ProjectID}, "meta-differentlyRevision": {rev}, "limit": {"1"}, "target": {"preview"}}
	st := Status{Target: "Vercel preview function in " + project.Name + " (" + v.TeamID + "/" + v.ProjectID + ")"}
	if v.ProductionDomain != "" {
		mode = "production"
		domains, err := r.checkProductionProject(ctx, project, owner)
		if err != nil {
			return st, err
		}
		st.Target = "Vercel production function at " + v.ProductionDomain + " in dedicated project " + project.Name + " (" + v.TeamID + "/" + v.ProjectID + "), production domains " + strings.Join(domains, ", ")
		// Include the newest attempt even if someone else made it or it
		// predates a source change. Reverting source still needs a rollout.
		q.Del("meta-differentlyRevision")
		q.Set("target", mode)
	}
	var list struct{ Deployments []deployment }
	if err := r.vercel(ctx, "GET", "/v7/deployments", q, nil, &list); err != nil {
		return st, fmt.Errorf("list %s deployments: %w", mode, err)
	}
	var dep deployment
	if len(list.Deployments) != 0 {
		dep = list.Deployments[0]
		if dep.ID == "" {
			dep.ID = dep.UID
		}
		if !deploymentID.MatchString(dep.ID) {
			return st, errors.New("Vercel returned an invalid deployment ID")
		}
		if mode == "production" {
			if dep.Target != "production" || dep.Meta["differentlyOwner"] != owner {
				return st, errors.New("latest production deployment belongs to another publisher; use an empty dedicated project")
			}
			if dep.Meta["differentlyRevision"] != rev && building(dep.ReadyState) {
				return st, fmt.Errorf("production deployment %s is still %s; let it finish before deploying different source", dep.ID, dep.ReadyState)
			}
		} else if dep.Meta["differentlyRevision"] != rev || dep.Target == "production" {
			return st, errors.New("Vercel returned a deployment outside this preview revision")
		}
	}
	create := dep.ID == "" || dep.Meta["differentlyRevision"] != rev
	switch {
	case create:
		st.Change = "deploy " + mode + " from " + v.Source + " (" + digest(r.source)[:12] + ")"
	case dep.ReadyState == "READY":
		if mode == "preview" {
			var err error
			st.URL, err = functionURL(dep.URL)
			return st, err
		}
		live, err := r.productionServing(ctx, v.ProductionDomain, dep.ID, owner)
		if err != nil {
			return st, err
		}
		if live {
			st.URL, err = functionURL(v.ProductionDomain)
			return st, err
		}
		st.Change = "wait for " + v.ProductionDomain + " to serve " + dep.ID
	case dep.ReadyState == "ERROR" || dep.ReadyState == "CANCELED":
		create = true
		st.Change = fmt.Sprintf("retry %s %s %s", dep.ReadyState, mode, dep.ID)
	case building(dep.ReadyState):
		st.Change = "wait for " + dep.ReadyState + " " + mode + " " + dep.ID
	default:
		return st, fmt.Errorf("unexpected Vercel deployment state %q", dep.ReadyState)
	}
	if !apply {
		return st, nil
	}
	if create {
		var err error
		dep, err = r.createFunction(ctx, project.Name, mode, owner, rev, dep.ID != "" || mode == "production")
		if err != nil {
			return st, err
		}
	}
	endpoint, err := r.waitFunction(ctx, dep, owner)
	st.URL = endpoint
	return st, err
}

func (r *Resource) createFunction(ctx context.Context, projectName, mode, owner, rev string, force bool) (deployment, error) {
	v := r.settings.Vercel
	query := url.Values{"skipAutoDetectionConfirmation": {"1"}}
	if force {
		query.Set("forceNew", "1")
	}
	// An explicit project ID and team scope prevent project discovery or
	// creation by name. Omitting target requests a preview deployment.
	payload := map[string]any{
		"project": v.ProjectID, "name": projectName,
		"projectSettings": map[string]any{"framework": nil},
		"meta":            map[string]string{"differentlyRevision": rev},
		"files": []map[string]string{
			{"file": "api/function.js", "encoding": "base64", "data": base64.StdEncoding.EncodeToString(r.source)},
			{"file": "package.json", "data": fmt.Sprintf(`{"name":%q,"private":true,"type":"module"}`, owner)},
		},
	}
	if mode == "production" {
		payload["target"] = "production"
		payload["meta"] = map[string]string{"differentlyRevision": rev, "differentlyOwner": owner}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return deployment{}, err
	}
	var dep deployment
	if err := r.vercel(ctx, "POST", "/v13/deployments", query, bytes.NewReader(body), &dep); err != nil {
		return deployment{}, fmt.Errorf("create %s deployment: %w", mode, err)
	}
	return dep, nil
}

func building(state string) bool {
	switch state {
	case "QUEUED", "INITIALIZING", "BUILDING":
		return true
	}
	return false
}

var deploymentID = regexp.MustCompile(`^dpl_[A-Za-z0-9]+$`)

func functionURL(host string) (string, error) {
	// Vercel also supports team-specific deployment URL suffixes.
	if !chart.IsEndpointHost(host) {
		return "", errors.New("Vercel returned no valid deployment hostname")
	}
	return "https://" + host + "/api/function", nil
}

func (r *Resource) waitFunction(ctx context.Context, dep deployment, owner string) (string, error) {
	id := dep.ID
	if !deploymentID.MatchString(id) {
		return "", errors.New("Vercel returned an invalid deployment ID")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	for {
		switch {
		case dep.ReadyState == "READY":
			if domain := r.settings.Vercel.ProductionDomain; domain != "" {
				live, err := r.productionServing(ctx, domain, id, owner)
				if err != nil {
					return "", err
				}
				if live {
					return functionURL(domain)
				}
				select {
				case <-ctx.Done():
					return "", fmt.Errorf("deployment %s is ready but %s has not switched to it: %w", id, domain, ctx.Err())
				case <-time.After(2 * time.Second):
					continue
				}
			}
			return functionURL(dep.URL)
		case !building(dep.ReadyState):
			return "", fmt.Errorf("Vercel deployment %s is %s; inspect its build log before retrying", id, strings.ToLower(dep.ReadyState))
		}
		var fresh deployment
		if err := r.vercel(ctx, "GET", "/v13/deployments/"+id, url.Values{}, nil, &fresh); err != nil {
			return "", err
		}
		if fresh.ID != id {
			return "", errors.New("Vercel returned a different deployment")
		}
		dep = fresh
		if building(dep.ReadyState) {
			select {
			case <-ctx.Done():
				return "", fmt.Errorf("waiting for Vercel deployment %s: %w", id, ctx.Err())
			case <-time.After(2 * time.Second):
			}
		}
	}
}
