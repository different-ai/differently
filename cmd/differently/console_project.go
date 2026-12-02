package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/different-ai/differently/internal/manifest"
)

// The project in the local admin. The page opens a differently.yaml by its
// typed path, or the folder holding it (a browser's file picker cannot give
// a path), lists recent projects, or starts one as `differently init` does;
// with a project open, Setup file reads that file. The server reads and
// writes only the project file itself (and, on a move, its new place).

// projectState is what GET /local/project returns.
type projectState struct {
	// Project is nil until one is open.
	Project *projectReport `json:"project"`
	Recent  []project      `json:"recent"`
	// Managed is where projects live when no folder is chosen.
	Managed string `json:"managed"`
	// Pinned says -f named the setup file, so the project does not change it.
	Pinned string `json:"pinned,omitempty"`
}

// currentProject is the open project, if any.
func (a *localAdmin) currentProject() *project {
	a.projectMu.Lock()
	defer a.projectMu.Unlock()
	if a.project == nil {
		return nil
	}
	p := *a.project
	return &p
}

func (a *localAdmin) setProject(p project) {
	a.projectMu.Lock()
	defer a.projectMu.Unlock()
	a.project = &p
}

// currentSetupFile is the file Setup file shows: -f's, else the project's,
// else none.
func (a *localAdmin) currentSetupFile() (string, error) {
	if a.setupFile != "" {
		return a.setupFile, nil
	}
	p := a.currentProject()
	if p == nil {
		return "", nil
	}
	return p.File, nil
}

func (a *localAdmin) projectState() projectState {
	st := projectState{Recent: recentProjects(), Managed: managedProjectsDir(), Pinned: a.setupFile}
	if p := a.currentProject(); p != nil {
		r := checkProject(*p)
		st.Project = &r
	}
	return st
}

func refuseJSON(w http.ResponseWriter, code int, problem string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"problem": problem})
}

// decodeProjectBody reads a small JSON body; anything else is refused, so a
// form on another site cannot post here.
func decodeProjectBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.Header.Get("Content-Type") != "application/json" {
		refuseJSON(w, http.StatusUnsupportedMediaType, "send JSON")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.Decode(new(any)) != io.EOF {
		refuseJSON(w, http.StatusBadRequest, "send one JSON object with the documented fields")
		return false
	}
	return true
}

// typedDir expands a leading ~ and requires an absolute path: the console's
// working directory is not something the page can see.
func typedDir(dir string) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, strings.TrimPrefix(dir, "~"))
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("type the folder's full path, such as ~/code/infra or /home/me/infra")
	}
	return filepath.Clean(dir), nil
}

func (a *localAdmin) projectRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /local/project", func(w http.ResponseWriter, _ *http.Request) {
		writeLocalJSON(w, a.projectState())
	})
	mux.HandleFunc("POST /local/project/open", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Dir string `json:"dir"`
		}
		if !decodeProjectBody(w, r, &req) {
			return
		}
		dir, err := typedDir(req.Dir)
		if err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		rep, err := openProject(dir)
		if err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		a.setProject(rep.Project)
		writeLocalJSON(w, a.projectState())
	})
	mux.HandleFunc("POST /local/project/init", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Dir      string   `json:"dir"`
			Managed  string   `json:"managed"`
			Name     string   `json:"name"`
			Targets  []string `json:"targets"`
			Discover bool     `json:"discover"`
		}
		if !decodeProjectBody(w, r, &req) {
			return
		}
		o := initOptions{Managed: req.Managed, Name: req.Name, Discover: req.Discover}
		if req.Managed == "" {
			dir, err := typedDir(req.Dir)
			if err != nil {
				refuseJSON(w, http.StatusBadRequest, err.Error())
				return
			}
			o.Path = dir
		}
		for _, s := range req.Targets {
			t, err := parseTarget(s)
			if err != nil {
				refuseJSON(w, http.StatusBadRequest, err.Error())
				return
			}
			o.Targets = append(o.Targets, t)
		}
		// The page never replaces files: Force is the terminal's alone.
		res, err := initProject(r.Context(), o)
		if err != nil {
			refuseJSON(w, http.StatusConflict, err.Error())
			return
		}
		a.setProject(res.Project)
		writeLocalJSON(w, map[string]any{"state": a.projectState(), "written": res.Project.File, "notes": res.Notes})
	})
	mux.HandleFunc("POST /local/project/move", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Dir string `json:"dir"`
		}
		if !decodeProjectBody(w, r, &req) {
			return
		}
		p := a.currentProject()
		if p == nil {
			refuseJSON(w, http.StatusConflict, "no project is open")
			return
		}
		dir, err := typedDir(req.Dir)
		if err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		moved, err := moveProject(*p, dir)
		if err != nil {
			refuseJSON(w, http.StatusConflict, err.Error())
			return
		}
		a.setProject(moved)
		writeLocalJSON(w, a.projectState())
	})
	mux.HandleFunc("POST /local/project/close", func(w http.ResponseWriter, r *http.Request) {
		if !decodeProjectBody(w, r, &struct{}{}) {
			return
		}
		a.projectMu.Lock()
		a.project = nil
		a.projectMu.Unlock()
		writeLocalJSON(w, a.projectState())
	})
	// The project's infrastructure section: its targets, or why it cannot be
	// used. It touches no cloud; differently cloud diff
	// does that.
	mux.HandleFunc("GET /local/project/infrastructure", func(w http.ResponseWriter, _ *http.Request) {
		p := a.currentProject()
		if p == nil {
			refuseJSON(w, http.StatusConflict, "no project is open")
			return
		}
		out := map[string]any{"file": p.File}
		if m, err := manifest.Load(p.File); err != nil {
			out["problem"] = err.Error()
		} else {
			out["installation"], out["cluster"], out["runtime"], out["targets"] = m.Installation, m.Cluster, m.Runtime, m.Targets
		}
		render, note := renderState(*p)
		out["render"], out["renderNote"] = render, note
		writeLocalJSON(w, out)
	})
}
