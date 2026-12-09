package main

import (
	"errors"
	"fmt"

	"github.com/different-ai/differently/internal/manifest"
)

// A sandbox template a project can start from: a cluster with the sandbox
// runtime, and the Differently template its sandboxes are started under. The
// sizes are the gallery's (examples/gallery/gallery.json). Missing says
// exactly what the plan does not set up, because no image for either is
// published yet (examples/gallery/VERIFICATION.md).
type sandboxTemplate struct {
	Title     string
	Runs      string // what a sandbox of it is, after "This project runs"
	CPU       int
	MemoryMiB int
	DiskGiB   int
	Missing   []string
}

var sandboxTemplates = map[string]sandboxTemplate{
	"gallery-android": {Title: "Android sandboxes", Runs: "Android emulators that open in the browser", CPU: 4, MemoryMiB: 8192, DiskGiB: 20,
		Missing: []string{"Which image an Android sandbox starts from. None is published yet. Map your own to the template gallery-android, as pool: image, before one can start.",
			"Whether these nodes give a container KVM, which the emulator needs. This plan does not set it, and it has not been checked on any cloud."}},
	"gallery-omarchy": {Title: "Omarchy sandboxes", Runs: "Arch Linux desktops with Hyprland, streamed to the browser", CPU: 4, MemoryMiB: 8192, DiskGiB: 32,
		Missing: []string{"Which image an Omarchy sandbox starts from. No prepared guest is published yet. Map your own to the template gallery-omarchy, as pool: image, before one can start.",
			"Whether the desktop's graphics and input work on these nodes. That has not been checked on any cloud."}},
}

func (t sandboxTemplate) size() string {
	return fmt.Sprintf("%d vCPU, %d GiB of memory and %d GiB of disk", t.CPU, t.MemoryMiB/1024, t.DiskGiB)
}

// planSandboxes finishes a plan started from a sandbox template: the new
// cluster and its runtime, and the template recorded by name with what it is
// for. It maps no image, so nothing can be started from the template by
// accident.
func planSandboxes(req environmentRequest, p environmentPlan, m *manifest.Manifest) (environmentPlan, error) {
	t, ok := sandboxTemplates[req.Template]
	if !ok {
		return p, errors.New("choose a sandbox template")
	}
	if req.Destination == "context" {
		return p, errors.New("a sandbox template plans a cluster of its own, so choose a cloud")
	}
	if req.ChartDir != "" || req.Computers || (req.Database != "" && req.Database != "off") || (req.Cache != "" && req.Cache != "off") {
		return p, errors.New("a sandbox template has no application or services to configure")
	}
	description := fmt.Sprintf("%s. Each sandbox asks for %s.", t.Runs, t.size())
	m.Templates = map[string]manifest.Template{req.Template: {Description: &description}}
	p.Template, p.Database, p.Cache = req.Template, "", ""
	return finishEnvironmentPlan(p, m)
}

// readSandboxPlan reads back a plan planSandboxes wrote: one cluster with the
// runtime, one known template and no application.
func readSandboxPlan(file string, m *manifest.Manifest) *environmentPlan {
	if len(m.Stacks) != 0 || m.Cluster == nil || m.Runtime == nil || !m.Runtime.OpenSandbox || len(m.Templates) != 1 {
		return nil
	}
	p := environmentPlan{Preset: "sandboxes", File: file, Namespace: m.Installation}
	for name := range m.Templates {
		if _, ok := sandboxTemplates[name]; !ok {
			return nil
		}
		p.Template = name
	}
	infra, err := infraFromManifest(m)
	if err != nil || len(infra.Targets) != 1 {
		return nil
	}
	t := infra.Targets[0]
	p.Target, p.Cloud, p.Account, p.Location, p.Cluster, p.Context = t.Name, t.Cloud, t.Account, t.Location, infra.Cluster.Name, infra.infraContext(t)
	return &p
}
