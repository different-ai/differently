package main

import (
	"encoding/json"
	"mime"
	"net/http"
	"path"

	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

func localDemoRoutes(mux *http.ServeMux, connection settings) {
	c := client.New(connection.URL, connection.APIKey)
	mux.HandleFunc("GET /local/demos", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if project == "" {
			project = connection.Project
		}
		projects, project, err := demoProjects(r.Context(), c, project)
		if err != nil {
			installReply(w, http.StatusBadGateway, err)
			return
		}
		out, err := listDemos(r.Context(), c, project)
		if err != nil {
			installReply(w, http.StatusBadGateway, err)
			return
		}
		writeLocalJSON(w, struct {
			Projects []api.Project `json:"projects"`
			Project  string        `json:"project"`
			Demos    []demoStatus  `json:"demos"`
		}{Projects: projects, Project: project, Demos: out})
	})
	mux.HandleFunc("POST /local/demos/start", func(w http.ResponseWriter, r *http.Request) {
		var input struct{ ID, Pool, Key, Project string }
		parser := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		parser.DisallowUnknownFields()
		if err := parser.Decode(&input); err != nil {
			installReply(w, http.StatusBadRequest, err)
			return
		}
		project := input.Project
		if project == "" {
			project = connection.Project
		}
		out, err := startDemo(r.Context(), c, project, input.ID, input.Pool, input.Key)
		if err != nil {
			installReply(w, http.StatusConflict, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeLocalJSON(w, out)
	})
	mux.HandleFunc("POST /local/demos/{id}/result", func(w http.ResponseWriter, r *http.Request) {
		out, err := demoOutput(r.Context(), c, r.PathValue("id"))
		if err != nil {
			installReply(w, http.StatusConflict, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeLocalJSON(w, out)
	})
	mux.HandleFunc("POST /local/demos/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		if err := stopDemo(r.Context(), c, r.PathValue("id")); err != nil {
			installReply(w, http.StatusConflict, err)
			return
		}
		writeLocalJSON(w, map[string]bool{"stopped": true})
	})
	mux.HandleFunc("GET /local/demos/{id}/artifact", func(w http.ResponseWriter, r *http.Request) {
		body, name, err := demoArtifact(r.Context(), c, r.PathValue("id"))
		if err != nil {
			installReply(w, http.StatusConflict, err)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(name)}))
		_, _ = w.Write(body)
	})
}
