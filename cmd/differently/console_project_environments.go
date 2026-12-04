package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/pkg/api"
)

// Project IDs are local to a server installation. Keep the association beside
// the saved plan so it survives a restart without changing exported manifests.
type environmentProject struct {
	Installation string `json:"installation"`
	ProjectID    string `json:"projectId"`
}

const environmentProjectFile = ".differently-project.json"

func (a *localConsole) environmentProject(ctx context.Context, id, installation string) (environmentProject, error) {
	var project api.Project
	var version api.VersionInfo
	if id == "" {
		return environmentProject{}, errors.New("choose a project")
	}
	c := a.client()
	if err := c.Do(ctx, "GET", "/version", nil, &version); err != nil || installation == "" || version.Installation != installation {
		return environmentProject{}, errors.New("the server connection changed. Open the project again")
	}
	if err := c.Do(ctx, "GET", "/v1/projects/"+url.PathEscape(id), nil, &project); err != nil || project.ID != id {
		return environmentProject{}, errors.New("this project is unavailable to the current key")
	}
	return environmentProject{Installation: installation, ProjectID: id}, nil
}

type linkedEnvironment struct {
	Name string `json:"name"`
	File string `json:"file"`
}

func projectEnvironments(project environmentProject) ([]linkedEnvironment, error) {
	items := []linkedEnvironment{}
	root := managedInstallationsDir()
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return items, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		data, err := os.ReadFile(filepath.Join(dir, environmentProjectFile))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var owner environmentProject
		if err := json.Unmarshal(data, &owner); err != nil {
			return nil, err
		}
		if owner == project {
			file := filepath.Join(dir, manifest.FileName)
			if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, err
			}
			items = append(items, linkedEnvironment{Name: entry.Name(), File: file})
		}
	}
	return items, nil
}
