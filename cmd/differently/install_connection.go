package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/different-ai/differently/internal/auth"
	"github.com/different-ai/differently/pkg/adapter"
	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

type installConnection struct {
	URL           string `json:"url"`
	Local         bool   `json:"local"`
	ProjectID     string `json:"projectId,omitempty"`
	Key           string `json:"key,omitempty"`
	Notice        string `json:"notice,omitempty"`
	BrowserNotice string `json:"browserNotice,omitempty"`
}

func connectionHandoff(ctx context.Context, plan installPlan, connection settings) (installConnection, error) {
	handoff := installConnection{URL: connection.URL}
	operator := client.New(connection.URL, connection.APIKey)
	var version api.VersionInfo
	if err := operator.Do(ctx, "GET", "/version", nil, &version); err != nil || version.Installation == "" {
		return handoff, fmt.Errorf("could not verify the installed Differently API")
	}
	if plan.APIURL != "" && plan.APIURL != connection.URL {
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if external, err := publicInstallVersion(probe, plan.APIURL); err == nil && external.Installation == version.Installation {
			handoff.URL = plan.APIURL
		} else {
			handoff.Notice = "The planned API hostname could not yet be verified. Use the local API address for now."
		}
	}
	if parsed, err := url.Parse(handoff.URL); err == nil {
		host := parsed.Hostname()
		ip := net.ParseIP(host)
		handoff.Local = host == "localhost" || (ip != nil && ip.IsLoopback())
	}
	if plan.Request.Cloud == "existing" {
		handoff.ProjectID = connection.Project
		handoff.BrowserNotice = installBrowserNotice(ctx, operator, handoff.ProjectID)
		return handoff, nil
	}
	project, err := installApplicationProject(ctx, operator)
	if err != nil {
		return handoff, err
	}
	key, err := operator.CreateAPIKey(ctx, api.CreateAPIKeyRequest{
		Name: "wizard-application", OrgID: project.OrgID, ProjectID: project.ID,
		Scopes: []string{auth.ScopeSandboxesRead, auth.ScopeSandboxesWrite, auth.ScopeSandboxesExec},
	})
	if err != nil {
		return handoff, fmt.Errorf("could not create a project API key")
	}
	handoff.ProjectID, handoff.Key = project.ID, key.Token
	handoff.BrowserNotice = installBrowserNotice(ctx, operator, handoff.ProjectID)
	return handoff, nil
}

func installBrowserNotice(ctx context.Context, operator *client.Client, project string) string {
	const template = "agent-browser"
	if project == "" {
		return "Select a project in deployment management to check browser availability."
	}
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	templates, err := operator.ListTemplates(check)
	if err != nil {
		return "Could not check the browser template. Check templates in deployment management."
	}
	if !slices.ContainsFunc(templates, func(entry api.Template) bool { return entry.Name == template }) {
		return "Register the agent-browser template to use this option."
	}
	request := api.CreateSandboxRequest{
		ProjectID: project, Template: template,
		Capabilities: []string{adapter.FeatureExec, adapter.FeatureFiles},
	}
	var preview api.SandboxPreview
	if err := operator.Do(check, http.MethodPost, "/v1/sandboxes/preview", request, &preview); err != nil {
		return "Could not check whether the browser template can run for this project."
	}
	if preview.Accepted == 0 {
		return "The browser template cannot run for this project under its current placement policy or limits."
	}
	return ""
}

func installApplicationProject(ctx context.Context, operator *client.Client) (api.Project, error) {
	const orgName = "applications"
	const projectName = "default"
	var result struct {
		Organization api.Organization `json:"organization"`
		Project      api.Project      `json:"project"`
	}
	var orgs api.List[api.Organization]
	if err := operator.Do(ctx, "GET", "/v1/admin/organizations", nil, &orgs); err != nil {
		return api.Project{}, fmt.Errorf("could not inspect application projects")
	}
	for _, org := range orgs.Items {
		if org.Name == orgName {
			result.Organization = org
			break
		}
	}
	if result.Organization.ID == "" {
		req := map[string]string{"name": orgName, "defaultProject": projectName}
		if err := operator.Do(ctx, "POST", "/v1/admin/organizations", req, &result); err != nil {
			return api.Project{}, fmt.Errorf("could not create the application project")
		}
		if result.Project.ID != "" {
			return result.Project, nil
		}
	}
	var projects api.List[api.Project]
	if err := operator.Do(ctx, "GET", "/v1/projects?orgId="+url.QueryEscape(result.Organization.ID), nil, &projects); err != nil {
		return api.Project{}, fmt.Errorf("could not list application projects")
	}
	for _, project := range projects.Items {
		if project.Name == projectName {
			return project, nil
		}
	}
	project := api.Project{}
	if err := operator.Do(ctx, "POST", "/v1/projects", map[string]string{"name": projectName, "orgId": result.Organization.ID}, &project); err != nil {
		return project, fmt.Errorf("could not create the application project")
	}
	return project, nil
}
