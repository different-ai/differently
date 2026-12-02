package main

import (
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"path"
	"sync"

	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

func localDemoRoutes(mux *http.ServeMux, connection settings, owner context.Context) {
	if owner == nil {
		owner = context.Background()
	}
	var mu sync.Mutex
	type forward struct {
		address string
		close   context.CancelFunc
	}
	forwards := make(map[string]forward)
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
	mux.HandleFunc("POST /local/demos/{id}/local", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		sb, demo, _, err := configuredDemoRun(r.Context(), c, id)
		if err == nil && (demo.Port == nil || sb.Status != api.StatusRunning) {
			err = fmt.Errorf("this demo has no running browser workload")
		}
		if err != nil {
			installReply(w, http.StatusConflict, err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		local, ok := forwards[id]
		if !ok {
			address, close, err := startLocalSandboxPort(r.Context(), owner, c, sb, demo.Port.Number)
			if err != nil {
				installReply(w, http.StatusConflict, err)
				return
			}
			local = forward{address + demo.Port.Path, close}
			forwards[id] = local
			go func() {
				if sb.ExpiresAt == nil {
					return
				}
				timer, stop := context.WithDeadline(owner, *sb.ExpiresAt)
				defer stop()
				<-timer.Done()
				mu.Lock()
				defer mu.Unlock()
				delete(forwards, id)
			}()
		}
		writeLocalJSON(w, map[string]string{"url": local.address})
	})
	mux.HandleFunc("POST /local/demos/{id}/publish", func(w http.ResponseWriter, r *http.Request) {
		result, err := publishDemo(r.Context(), c, r.PathValue("id"))
		if err != nil {
			installReply(w, http.StatusConflict, err)
			return
		}
		writeLocalJSON(w, result)
	})
	mux.HandleFunc("POST /local/demos/{id}/revoke", func(w http.ResponseWriter, r *http.Request) {
		if err := revokeDemo(r.Context(), c, r.PathValue("id")); err != nil {
			installReply(w, http.StatusConflict, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /local/demos/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		if err := stopDemo(r.Context(), c, r.PathValue("id")); err != nil {
			installReply(w, http.StatusConflict, err)
			return
		}
		mu.Lock()
		if active, ok := forwards[r.PathValue("id")]; ok {
			active.close()
			delete(forwards, r.PathValue("id"))
		}
		mu.Unlock()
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
