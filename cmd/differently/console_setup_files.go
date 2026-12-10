package main

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// A setup file this machine knows that the console did not write as a plan
// belongs to no project (the header of console_projects.go says why), and is
// listed apart. Its stacks are still read: for each, the release Helm or a
// container service reports and its ready replicas, the same read a
// project's plan gets (observePlanDetail). Nothing is changed and nothing is
// written, not even the record a plan keeps beside it. What could not be
// read is said with its reason.

// setupFile is one such file and the stacks it names, as the file says
// them. What runs of each is read on its own request (setupFileStatus), so
// the list never waits on a cluster.
type setupFile struct {
	File         string           `json:"file"`
	Installation string           `json:"installation,omitempty"`
	Stacks       []setupFileStack `json:"stacks"`
	// Problem says why the file could not be read.
	Problem string `json:"problem,omitempty"`
}

type setupFileStack struct {
	Name string `json:"name"`
	// Where is where the file runs it, in words, and Cloud whose mark goes
	// beside it ("" for a kubectl context).
	Where string `json:"where,omitempty"`
	Cloud string `json:"cloud,omitempty"`
}

// setupFileStatus is what a read-only look at each stack of a setup file
// found, at At.
type setupFileStatus struct {
	File    string            `json:"file"`
	At      time.Time         `json:"at"`
	Stacks  []setupStackState `json:"stacks"`
	Problem string            `json:"problem,omitempty"`
}

// setupStackState is one stack's three facts kept apart (planObservation),
// and State, the dot and the words the pages show for them.
type setupStackState struct {
	Stack string `json:"stack"`
	planObservation
	State pageState `json:"state"`
}

// How long one stack's read may take, and how many stacks of a file are
// read at once.
var setupStackRead = 20 * time.Second

const setupStackReads = 6

func describeSetupFile(file string) setupFile {
	out := setupFile{File: file, Stacks: []setupFileStack{}}
	m, err := manifest.Load(file)
	if err != nil {
		out.Problem = "This setup file could not be read: " + err.Error()
		return out
	}
	out.Installation = m.Installation
	for _, name := range sortedMapKeys(m.Stacks) {
		p := setupStackPlan(file, m, name)
		out.Stacks = append(out.Stacks, setupFileStack{Name: name, Where: setupStackWhere(p), Cloud: p.Cloud})
	}
	return out
}

// setupStackPlan is what observePlanDetail reads for one stack of a setup
// file: the release of the stack's own name, in its namespace, where the
// file runs it.
func setupStackPlan(file string, m *manifest.Manifest, name string) environmentPlan {
	s := m.Stacks[name]
	p := environmentPlan{File: file, stack: name, Namespace: s.Namespace, Context: s.Context, Target: s.Target, Version: s.Version,
		Outline: &planOutline{Platform: filePlatform(m, name)}}
	if p.Namespace == "" {
		p.Namespace = name
	}
	if s.Target != "" {
		if placed := planOnTarget(p, m, s); placed != nil {
			p = *placed
		}
	}
	return p
}

func setupStackWhere(p environmentPlan) string {
	on := outlinePlatform(p)
	var where []string
	switch {
	case on != platform.Cluster:
		where = append(where, on.Title())
	case p.Cloud != "":
		where = append(where, cloudTitles[p.Cloud])
	case p.Context != "":
		where = append(where, "Existing cluster", p.Context)
	}
	if p.Cloud != "" && p.Location != "" {
		where = append(where, p.Location)
	}
	if on == platform.Cluster {
		where = append(where, "namespace "+p.Namespace)
	}
	return strings.Join(where, " · ")
}

// observeSetupFile reads each stack of the file at once, each within
// setupStackRead.
func observeSetupFile(ctx context.Context, file string) setupFileStatus {
	out := setupFileStatus{File: file, At: time.Now().UTC(), Stacks: []setupStackState{}}
	m, err := manifest.Load(file)
	if err != nil {
		out.Problem = "This setup file could not be read: " + err.Error()
		return out
	}
	names := sortedMapKeys(m.Stacks)
	out.Stacks = make([]setupStackState, len(names))
	slots := make(chan struct{}, setupStackReads)
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			read, cancel := context.WithTimeout(ctx, setupStackRead)
			defer cancel()
			p := setupStackPlan(file, m, name)
			o, _ := observePlanDetail(read, p)
			out.Stacks[i] = setupStackState{Stack: name, planObservation: o, State: setupStackWords(p, o)}
		}()
	}
	wg.Wait()
	return out
}

// setupStackWords says a stack's state in the words a project's status uses
// for the same facts. No plan here was deployed from this machine, so a
// cluster this machine has no context for is one it cannot read, never one
// that holds nothing.
func setupStackWords(p environmentPlan, o planObservation) pageState {
	ready, _ := readyWords(o)
	switch o.Deployment {
	case "unknown":
		tone := "warn"
		if o.Reason == "platform" {
			tone = "idle"
		}
		switch {
		case o.Reason == "no-context" && p.Context == "":
			return pageState{tone, "Couldn't check, because the setup file names no cluster for it."}
		case o.Reason == "no-context" && p.Cloud != "":
			return pageState{tone, "Couldn't check, because this machine has no kubectl context for its cluster " + p.Cluster + "."}
		case o.SignIn != "" && o.Platform == "":
			// No sign-in button here: the command is the way to renew it.
			return pageState{tone, "Couldn't check. Sign in to " + cloudTitles[o.SignIn] + " to read this cluster: run " + targetLogin(manifest.Target{Cloud: o.SignIn}, "expired") + "."}
		}
		return pageState{tone, whyUnknown(p, o)}
	case "none":
		return pageState{"idle", "Not deployed."}
	case "failed":
		text := "Deployment failed. Helm reports a failed release."
		if o.read != nil && o.read.latest.Description != "" {
			text = "Deployment failed: " + o.read.latest.Description
		}
		if o.Workloads && o.Desired > 0 {
			text += " " + strings.ToUpper(ready[:1]) + ready[1:] + "."
		}
		return pageState{"bad", text}
	case "in-progress":
		if o.Workloads && o.Desired > 0 {
			return pageState{"wait", "A deployment is in progress: " + ready + "."}
		}
	}
	var running *pageRevision
	if o.read != nil {
		running = o.read.running
		if o.read.latest.Status == "deployed" {
			running = &o.read.latest
		}
	}
	return runningHeadline(o, running)
}

func (a *localConsole) setupFileRoutes(mux *http.ServeMux) {
	// Only a setup file this machine lists can be read. The page names a
	// file; what is read is the server's own entry for it, never the path
	// the page sent.
	mux.HandleFunc("GET /local/projects/setup-file-status", func(w http.ResponseWriter, r *http.Request) {
		files := a.knownSetupFiles()
		at := -1
		if named := r.URL.Query().Get("file"); named != "" {
			at = slices.Index(files, filepath.Clean(named))
		}
		if at < 0 {
			refuseJSON(w, http.StatusNotFound, "this setup file is no longer on this machine. Refresh the page")
			return
		}
		writeLocalJSON(w, observeSetupFile(r.Context(), files[at]))
	})
}
