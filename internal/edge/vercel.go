package edge

import (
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
)

const vercelAPI = "https://api.vercel.com"

type deployment struct {
	ID         string
	UID        string // v7 list responses
	ReadyState string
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
		return fmt.Errorf("Vercel %s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out); err != nil {
		return fmt.Errorf("Vercel %s %s returned an invalid response", method, path)
	}
	return nil
}

func (r *Resource) function(ctx context.Context, apply bool) (Status, error) {
	v := r.settings.Vercel
	var project struct {
		ID, AccountID, Name                                                     string
		Framework, RootDirectory, BuildCommand, InstallCommand, OutputDirectory string
	}
	if err := r.vercel(ctx, "GET", "/v9/projects/"+v.ProjectID, url.Values{}, nil, &project); err != nil {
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
	q := url.Values{"projectId": {v.ProjectID}, "meta-differentlyRevision": {rev}, "limit": {"1"}}
	var list struct{ Deployments []deployment }
	if err := r.vercel(ctx, "GET", "/v7/deployments", q, nil, &list); err != nil {
		return Status{}, fmt.Errorf("list matching previews: %w", err)
	}
	st := Status{Target: "Vercel preview function in " + project.Name + " (" + v.TeamID + "/" + v.ProjectID + ")"}
	var dep deployment
	if len(list.Deployments) != 0 {
		dep = list.Deployments[0]
		if dep.Meta["differentlyRevision"] != rev {
			return st, errors.New("Vercel returned a deployment outside this need's revision")
		}
		if dep.ID == "" {
			dep.ID = dep.UID
		}
	}
	create := len(list.Deployments) == 0
	switch {
	case create:
		st.Change = "deploy preview from " + v.Source + " (" + digest(r.source)[:12] + ")"
	case dep.ReadyState == "READY":
		var err error
		st.URL, err = functionURL(dep.URL)
		return st, err
	case dep.ReadyState == "ERROR" || dep.ReadyState == "CANCELED":
		create = true
		st.Change = fmt.Sprintf("retry %s preview %s", dep.ReadyState, dep.ID)
	case building(dep.ReadyState):
		st.Change = "wait for " + dep.ReadyState + " preview " + dep.ID
	default:
		return st, fmt.Errorf("unexpected Vercel deployment state %q", dep.ReadyState)
	}
	if !apply {
		return st, nil
	}
	if create {
		query := url.Values{"skipAutoDetectionConfirmation": {"1"}}
		if dep.ID != "" {
			query.Set("forceNew", "1")
		}
		// An explicit project ID and team scope prevent project discovery or
		// creation by name. Omitting target requests a preview deployment.
		payload := map[string]any{
			"project": v.ProjectID, "name": project.Name,
			"projectSettings": map[string]any{"framework": nil},
			"meta":            map[string]string{"differentlyRevision": rev},
			"files": []map[string]string{
				{"file": "api/function.js", "encoding": "base64", "data": base64.StdEncoding.EncodeToString(r.source)},
				{"file": "package.json", "data": fmt.Sprintf(`{"name":%q,"private":true,"type":"module"}`, owner)},
			},
		}
		dep = deployment{}
		if err := r.vercel(ctx, "POST", "/v13/deployments", query, jsonBody(payload), &dep); err != nil {
			return st, fmt.Errorf("create function preview: %w", err)
		}
	}
	endpoint, err := r.waitFunction(ctx, dep)
	st.URL = endpoint
	return st, err
}

func building(state string) bool {
	switch state {
	case "QUEUED", "INITIALIZING", "BUILDING":
		return true
	}
	return false
}

var deploymentID = regexp.MustCompile(`^dpl_[A-Za-z0-9]+$`)
var deploymentHost = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

func functionURL(host string) (string, error) {
	// Vercel also supports team-specific deployment URL suffixes.
	if !deploymentHost.MatchString(host) {
		return "", errors.New("Vercel returned no valid deployment hostname")
	}
	return "https://" + host + "/api/function", nil
}

func (r *Resource) waitFunction(ctx context.Context, dep deployment) (string, error) {
	id := dep.ID
	if !deploymentID.MatchString(id) {
		return "", errors.New("Vercel returned an invalid deployment ID")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	for {
		switch {
		case dep.ReadyState == "READY":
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
