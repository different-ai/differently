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

// The installation in the local console. The page opens a differently.yaml by its
// typed path, or the folder holding it (a browser's file picker cannot give
// a path), lists recent installations, or starts one as `differently init` does;
// with an installation open, Setup file reads that file. The server reads and
// writes only the setup file itself (and, on a move, its new place).

// installationState is what GET /local/installation returns.
type installationState struct {
	// Installation is nil until one is open.
	Installation *installationReport `json:"installation"`
	Recent       []installation      `json:"recent"`
	// Managed is where installations live when no folder is chosen.
	Managed string `json:"managed"`
	// Pinned says -f named the setup file, so the installation does not change it.
	Pinned string `json:"pinned,omitempty"`
}

// currentInstallation is the open installation, if any.
func (a *localConsole) currentInstallation() *installation {
	a.installationMu.Lock()
	defer a.installationMu.Unlock()
	if a.installation == nil {
		return nil
	}
	p := *a.installation
	return &p
}

func (a *localConsole) setInstallation(p installation) {
	a.installationMu.Lock()
	defer a.installationMu.Unlock()
	a.installation = &p
}

// currentSetupFile is the file Setup file shows: -f's, else the installation's,
// else none.
func (a *localConsole) currentSetupFile() (string, error) {
	if a.setupFile != "" {
		return a.setupFile, nil
	}
	p := a.currentInstallation()
	if p == nil {
		return "", nil
	}
	return p.File, nil
}

func (a *localConsole) installationState() installationState {
	st := installationState{Recent: recentInstallations(), Managed: managedInstallationsDir(), Pinned: a.setupFile}
	if p := a.currentInstallation(); p != nil {
		r := checkInstallation(*p)
		st.Installation = &r
	}
	return st
}

func refuseJSON(w http.ResponseWriter, code int, problem string) {
	writeLocalStatus(w, code, map[string]string{"problem": problem})
}

// decodeLocalBody reads a small JSON body; anything else is refused, so a
// form on another site cannot post here.
func decodeLocalBody(w http.ResponseWriter, r *http.Request, v any) bool {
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

func (a *localConsole) installationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /local/installation", func(w http.ResponseWriter, _ *http.Request) {
		writeLocalJSON(w, a.installationState())
	})
	mux.HandleFunc("POST /local/installation/open", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Dir string `json:"dir"`
		}
		if !decodeLocalBody(w, r, &req) {
			return
		}
		dir, err := typedDir(req.Dir)
		if err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		rep, err := openInstallation(dir)
		if err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		a.setInstallation(rep.Installation)
		writeLocalJSON(w, a.installationState())
	})
	mux.HandleFunc("POST /local/installation/init", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Dir      string   `json:"dir"`
			Managed  string   `json:"managed"`
			Name     string   `json:"name"`
			Targets  []string `json:"targets"`
			Discover bool     `json:"discover"`
		}
		if !decodeLocalBody(w, r, &req) {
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
		res, err := initInstallation(r.Context(), o)
		if err != nil {
			refuseJSON(w, http.StatusConflict, err.Error())
			return
		}
		a.setInstallation(res.Installation)
		writeLocalJSON(w, map[string]any{"state": a.installationState(), "written": res.Installation.File, "notes": res.Notes})
	})
	mux.HandleFunc("POST /local/installation/move", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Dir string `json:"dir"`
		}
		if !decodeLocalBody(w, r, &req) {
			return
		}
		p := a.currentInstallation()
		if p == nil {
			refuseJSON(w, http.StatusConflict, "no installation is open")
			return
		}
		dir, err := typedDir(req.Dir)
		if err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		moved, err := moveInstallation(*p, dir)
		if err != nil {
			refuseJSON(w, http.StatusConflict, err.Error())
			return
		}
		a.setInstallation(moved)
		writeLocalJSON(w, a.installationState())
	})
	mux.HandleFunc("POST /local/installation/close", func(w http.ResponseWriter, r *http.Request) {
		if !decodeLocalBody(w, r, &struct{}{}) {
			return
		}
		a.installationMu.Lock()
		a.installation = nil
		a.installationMu.Unlock()
		writeLocalJSON(w, a.installationState())
	})
	// Preview the same text cloud render would write, entirely in memory.
	mux.HandleFunc("GET /local/installation/terraform", func(w http.ResponseWriter, r *http.Request) {
		p := a.currentInstallation()
		if p == nil {
			refuseJSON(w, http.StatusConflict, "open an installation to preview its Terraform files")
			return
		}
		f, source, err := loadInfra(p.File, io.Discard)
		if err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		f, _, err = renderPlacement(r.Context(), f, "")
		if err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		files, _, err := renderInfra(f, source, "")
		if err != nil {
			refuseJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		contents := make(map[string]string, len(files))
		for path, data := range files {
			contents[filepath.ToSlash(path)] = string(data)
		}
		writeLocalJSON(w, map[string]any{"file": p.File, "files": contents})
	})
	// The installation's infrastructure section: its targets, or why it cannot be
	// used. It touches no cloud; differently cloud diff
	// does that.
	mux.HandleFunc("GET /local/installation/infrastructure", func(w http.ResponseWriter, _ *http.Request) {
		p := a.currentInstallation()
		if p == nil {
			refuseJSON(w, http.StatusConflict, "no installation is open")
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
