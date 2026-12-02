package main

import (
	"crypto/rand"
	"encoding/json"
	"net/http"

	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

// connection gives the orchestrator and key for each request.
func localLaunchRoutes(mux *http.ServeMux, connection func() settings) {
	orchestrator := func() (*client.Client, settings) {
		orch := connection()
		return client.New(orch.URL, orch.APIKey), orch
	}
	session := rand.Text() // Public identifier for restoring a tab only within this run.
	reply := func(w http.ResponseWriter, v any, err error) {
		if err != nil {
			e := api.AsError(err)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(e.HTTPStatus())
			v = api.ErrorEnvelope{Error: e}
		}
		writeLocalJSON(w, v)
	}
	read := func(w http.ResponseWriter, r *http.Request, v any) bool {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(v); err != nil {
			reply(w, nil, api.Errorf(api.CodeInvalidRequest, "invalid launch settings"))
			return false
		}
		return true
	}
	mux.HandleFunc("GET /local/launch/catalog", func(w http.ResponseWriter, r *http.Request) {
		c, orch := orchestrator()
		cat, err := launchInventory(r.Context(), c, orch.Project)
		cat.Session = session
		reply(w, cat, err)
	})
	mux.HandleFunc("POST /local/launch/review", func(w http.ResponseWriter, r *http.Request) {
		var d launchDraft
		if !read(w, r, &d) {
			return
		}
		c, _ := orchestrator()
		review, err := reviewLaunch(r.Context(), c, d)
		reply(w, review, err)
	})
	mux.HandleFunc("POST /local/launch/connect/{id}", func(w http.ResponseWriter, r *http.Request) {
		var ports []launchPort
		if !read(w, r, &ports) {
			return
		}
		c, _ := orchestrator()
		sb, err := c.GetSandbox(r.Context(), r.PathValue("id"))
		if err != nil {
			reply(w, nil, err)
			return
		}
		result, err := connectLaunch(r.Context(), c, sb, ports)
		reply(w, result, err)
	})
}
