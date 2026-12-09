package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/examples/stacks"
	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
)

// The notes example in practice mode. Practice renders no chart, so a
// chart's check there says "not checked", and a container service, which
// runs only a chart checked for it, is not offered. The notes example is
// the one chart practice can say more of: it is in this repository
// (examples/stacks/notes), and what the real check says of it, with the
// real Helm, is recorded beside this file and kept by a test. A practice
// project started from the example gets a copy of the chart and that
// recorded check, and nothing hand-written.

// practiceNotesRecord is the notes chart's check as chart.Check wrote it:
// the six items, where the chart can run, and every render in portable
// form. TestPracticeNotesCheckIsTheRealOne runs the check again and fails
// when the chart or the check changed;
//
//	DIFFERENTLY_UPDATE_GOLDEN=1 go test ./cmd/differently -run TestPracticeNotesCheckIsTheRealOne
//
// writes it again.
//
//go:embed practicedata/notes-check.json
var practiceNotesRecord []byte

// practiceNotesCheckFile is the record's file, for the test that keeps it.
const practiceNotesCheckFile = "practicedata/notes-check.json"

// practiceNotesDir is the chart's folder, in this build and beside a
// practice plan.
const practiceNotesDir = "notes"

// recordedCheck is a check's report with its renders, which the report
// leaves out of its own JSON.
type recordedCheck struct {
	Report   chart.Report               `json:"report"`
	Portable map[string]*chart.Portable `json:"portable"`
}

// recordCheck is a report as the record keeps it: without the path of the
// description read, which is the machine's.
func recordCheck(r *chart.Report) ([]byte, error) {
	rec := recordedCheck{Report: *r, Portable: r.Portable}
	rec.Report.Description = ""
	b, err := json.MarshalIndent(rec, "", "  ")
	return append(b, '\n'), err
}

// writePracticeNotes writes the example chart into dir, as dir/notes.
func writePracticeNotes(dir string) error {
	return fs.WalkDir(stacks.Notes, practiceNotesDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		to := filepath.Join(dir, filepath.FromSlash(path))
		if d.IsDir() {
			return os.MkdirAll(to, 0o700)
		}
		b, err := stacks.Notes.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(to, b, 0o600)
	})
}

// isPracticeNotes reports whether dir holds the example chart exactly as
// this build carries it. An edited copy is another chart, which nothing
// checked.
func isPracticeNotes(dir string) bool {
	same := true
	err := fs.WalkDir(stacks.Notes, practiceNotesDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		want, err := stacks.Notes.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(practiceNotesDir, filepath.FromSlash(path))
		got, err := os.ReadFile(filepath.Join(dir, rel))
		same = same && err == nil && bytes.Equal(got, want)
		return nil
	})
	return err == nil && same
}

// practiceNotesCheck is the recorded check of the example chart, reading
// the description at the path given, made for a stack's profile and parts
// when one is given: the record holds the render of every profile, alone
// and with the chart's one part, so the stack's own is among them.
func practiceNotesCheck(description string, stack *chart.Selection) (*chart.Report, error) {
	var rec recordedCheck
	if err := json.Unmarshal(practiceNotesRecord, &rec); err != nil {
		return nil, err
	}
	r := rec.Report
	r.Description, r.Portable = description, rec.Portable
	if stack != nil {
		// The label chart.Check gives the stack's render.
		label := "profile " + stack.Profile
		if len(stack.Parts) > 0 {
			parts := slices.Clone(stack.Parts)
			slices.Sort(parts)
			label += " and parts " + strings.Join(parts, ", ")
		}
		if r.Portable[label] != nil {
			r.StackRender = label
		}
	}
	return &r, nil
}

// The practice-only template: a project started from the notes example.

const (
	// practiceNotesPreset names the template in a plan, and its stack in
	// the setup file.
	practiceNotesPreset = "notes"
	// practiceNotesAddress is the address the plan gives the example: the
	// description asks for one, and example.com is nobody's.
	practiceNotesAddress = "notes.example.com"
	// practiceNotesDatabase is the reference a plan names for a database
	// of the person's own.
	practiceNotesDatabase = "NOTES_DATABASE_URL"
)

// planPracticeNotes plans the notes example: the chart in a folder beside
// the setup file, its evaluation profile and a MySQL database. The part
// that runs code cells in sandboxes stays off: it needs a project and a
// key on a Differently server, which the example does without.
func planPracticeNotes(req environmentRequest, p environmentPlan, m *manifest.Manifest) (environmentPlan, error) {
	if req.ChartDir != "" || req.Computers {
		return p, errors.New("OpenWork chart options require the OpenWork preset")
	}
	s := chart.Stack{Release: "./" + practiceNotesDir, Profile: "evaluation", Namespace: req.Name, Target: p.Target,
		Inputs: map[string]string{chart.AddressInput: practiceNotesAddress}}
	if p.Target == "" {
		s.Context = p.Context
	}
	switch req.Database {
	case "existing":
		s.Needs = map[string]chart.StackNeed{"database": {Existing: "env:" + practiceNotesDatabase}}
	case chart.Managed:
		if s.Target == "" {
			return p, errors.New("a managed service needs a cloud target; choose a cloud, an existing connection or an evaluation container")
		}
		s.Needs = map[string]chart.StackNeed{"database": {Provider: chart.Managed}}
	case chart.Container:
		s.Needs = map[string]chart.StackNeed{"database": {Provider: chart.Container}}
	default:
		return p, errors.New("choose how to supply the database")
	}
	m.Stacks = map[string]chart.Stack{practiceNotesPreset: s}
	p.Version = practiceNotesVersion()
	return finishEnvironmentPlan(p, m)
}

// practiceNotesVersion is the example chart's version, from its Chart.yaml.
func practiceNotesVersion() string {
	raw, err := stacks.Notes.ReadFile(practiceNotesDir + "/Chart.yaml")
	if err != nil {
		return ""
	}
	var meta struct{ Version string }
	if yaml.Unmarshal(raw, &meta) != nil {
		return ""
	}
	return meta.Version
}

// readPracticeNotes reads a saved plan of the notes example back: nil
// outside practice, for another stack, or when the chart beside the file
// is not the example as this build carries it.
func readPracticeNotes(file string, m *manifest.Manifest) *environmentPlan {
	s, ok := m.Stacks[practiceNotesPreset]
	if practiceRun == nil || !ok || len(m.Stacks) != 1 || s.Release != "./"+practiceNotesDir ||
		!isPracticeNotes(filepath.Join(filepath.Dir(manifest.RootFile(file)), practiceNotesDir)) {
		return nil
	}
	p := environmentPlan{Preset: practiceNotesPreset, Database: "off", Cache: "off", File: file, Context: s.Context,
		Namespace: s.Namespace, Version: practiceNotesVersion(), Target: s.Target}
	if need, ok := s.Needs["database"]; ok {
		p.Database = need.Provider
		if need.Existing != "" {
			p.Database = "existing"
		}
	}
	if p.Namespace == "" {
		p.Namespace = practiceNotesPreset
	}
	return planOnTarget(p, m, s)
}
