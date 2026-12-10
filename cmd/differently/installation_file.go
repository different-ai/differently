package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/manifest"
)

// An installation is described by its setup file: differently.yaml in its
// version 2 form (internal/manifest), one file or a setup folder whose root
// holds differently.yaml next to pools/, templates/ and the other resource
// folders. The setup file is the source: what a person writes, reviews and
// commits. Everything generated from it (each cloud's rendered deployment
// files, Helm values) goes to manifest.CacheDir, never into the setup
// folder, and can always be made again.
//
// Every command that reads the setup file finds it the same way
// (resolveInstallation): --setup-file or DIFFERENTLY_SETUP_FILE (a file, or
// the folder holding it), then the nearest differently.yaml above the
// current directory, as git finds a repository, then the last one used,
// then ./differently.yaml. -f names a file for one command and wins over
// all of it.
//
// `differently installation` shows which setup file is in use; a project is
// only ever an organization's project on the server (--project,
// `differently project`).

const (
	setupFileEnv           = "DIFFERENTLY_SETUP_FILE"
	homeEnv                = "DIFFERENTLY_HOME"
	recentInstallationsMax = 8
	managedNote            = "# Differently keeps this copy because no folder was chosen; it is not under\n# version control. \"differently installation move DIR\" puts it in a folder of your own.\n"
)

var installationName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,61}[a-z0-9]$`)

// installation is one installation as the CLI sees it: its setup file and
// how that file was found.
type installation struct {
	File string `json:"file"`
	// How says which rule found it: flag, env, walk, last, cwd, init, open.
	How     string `json:"how"`
	Managed bool   `json:"managed"`
	// Cache is where generated output for this installation goes, once its
	// name is known.
	Cache string `json:"cache,omitempty"`
}

func (p installation) dir() string { return filepath.Dir(p.File) }

var installationHows = map[string]string{
	"flag": "named with --setup-file",
	"env":  "named by " + setupFileEnv,
	"walk": "the nearest " + defaultApplyFile + " above the current directory",
	"last": "the last installation used",
	"cwd":  "the current directory",
	"init": "just created",
	"open": "just opened",
}

var flagSetupFile string

// differentlyHome is DIFFERENTLY_HOME, else ~/.differently: the folder the
// local dev server already uses for its token.
func differentlyHome() string {
	if h := os.Getenv(homeEnv); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = os.TempDir()
	}
	return filepath.Join(home, ".differently")
}

// managedInstallationsDir holds installations nobody chose a folder for. Nothing
// there is under version control.
func managedInstallationsDir() string { return filepath.Join(differentlyHome(), "installations") }

func isManaged(file string) bool {
	rel, err := filepath.Rel(managedInstallationsDir(), filepath.Dir(file))
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !strings.ContainsRune(rel, filepath.Separator)
}

func slug(s string) string {
	return strings.Trim(regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(strings.ToLower(s), "-"), "-")
}

func newInstallation(file, how string) (installation, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return installation{}, err
	}
	p := installation{File: abs, How: how, Managed: isManaged(abs)}
	// One cache per setup folder, whichever way it was named.
	p.Cache, _ = manifest.CacheDir(abs)
	return p, nil
}

// namedInstallation reads a typed path: the file, or the folder holding
// differently.yaml.
func namedInstallation(path, how string) (installation, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return installation{}, fmt.Errorf("setup file %s: %w", path, err)
	}
	if fi.IsDir() {
		path = manifest.RootFile(path)
		if fi, err = os.Stat(path); err != nil {
			return installation{}, fmt.Errorf("%s has no %s; run differently init %s to start one", filepath.Dir(path), defaultApplyFile, filepath.Dir(path))
		}
	}
	if !fi.Mode().IsRegular() {
		return installation{}, fmt.Errorf("%s is not a file", path)
	}
	// A symlink that leads out of its folder would let the console read and
	// write somewhere the person did not choose.
	if real, err := filepath.EvalSymlinks(path); err != nil {
		return installation{}, err
	} else if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err != nil || filepath.Dir(real) != dir {
		return installation{}, fmt.Errorf("%s is a link to a file in another folder; open that file instead", path)
	}
	return newInstallation(path, how)
}

// resolveInstallation finds the setup file for this command (see the top of
// this file). A file that was named and cannot be read is an error; when
// nothing is found the answer is ./differently.yaml, which need not exist.
func resolveInstallation() (installation, error) {
	if flagSetupFile != "" {
		return namedInstallation(flagSetupFile, "flag")
	}
	if f := os.Getenv(setupFileEnv); f != "" {
		return namedInstallation(f, "env")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return installation{}, err
	}
	for dir := cwd; ; {
		f := filepath.Join(dir, defaultApplyFile)
		if fi, err := os.Stat(f); err == nil && fi.Mode().IsRegular() {
			how := "walk"
			if dir == cwd {
				how = "cwd"
			}
			return newInstallation(f, how)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if m, err := readInstallationMemory(); err == nil && m.Last != "" {
		if fi, err := os.Stat(m.Last); err == nil && fi.Mode().IsRegular() {
			return newInstallation(m.Last, "last")
		}
	}
	return newInstallation(filepath.Join(cwd, defaultApplyFile), "cwd")
}

// resolveSetupFile is resolveInstallation for callers that need only the path
// and how it was found.
func resolveSetupFile() (string, string, error) {
	p, err := resolveInstallation()
	return p.File, p.How, err
}

// setupFilePath is the file a command reads: -f when it was given, else the
// installation's. In the current directory it is "differently.yaml", the
// relative name.
func setupFilePath(cmd *cobra.Command, flag string) (string, error) {
	if f := cmd.Flags().Lookup(flag); f != nil && f.Changed {
		return f.Value.String(), nil
	}
	p, err := resolveInstallation()
	if err != nil {
		return "", err
	}
	if p.How == "cwd" {
		return defaultApplyFile, nil
	}
	return p.File, nil
}

// --- the remembered installations ---

// installationMemory is installations.json in the CLI's config folder: the last
// setup file used and the ones before it. It holds no secret.
type installationMemory struct {
	Last   string   `json:"last,omitempty"`
	Recent []string `json:"recent,omitempty"`
}

func installationMemoryPath() string {
	return filepath.Join(filepath.Dir(configPath()), "installations.json")
}

func readInstallationMemory() (installationMemory, error) {
	var m installationMemory
	b, err := os.ReadFile(installationMemoryPath())
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("%s is not valid JSON: %w", installationMemoryPath(), err)
	}
	return m, nil
}

func saveInstallationMemory(m installationMemory) error {
	if err := os.MkdirAll(filepath.Dir(installationMemoryPath()), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return os.WriteFile(installationMemoryPath(), b, 0o600)
}

// rememberSetupFile makes file the last installation used, first in the
// recent list; old, when given, is dropped (a move).
func rememberSetupFile(file, old string) error {
	m, err := readInstallationMemory()
	if err != nil {
		return err
	}
	m.Last = file
	m.Recent = slices.DeleteFunc(m.Recent, func(f string) bool { return f == file || (old != "" && f == old) })
	m.Recent = append([]string{file}, m.Recent...)
	if len(m.Recent) > recentInstallationsMax {
		m.Recent = m.Recent[:recentInstallationsMax]
	}
	return saveInstallationMemory(m)
}

// recentInstallations lists the remembered files that still exist.
func recentInstallations() []installation {
	m, _ := readInstallationMemory()
	out := []installation{}
	for _, f := range m.Recent {
		if fi, err := os.Stat(f); err == nil && fi.Mode().IsRegular() {
			if p, err := newInstallation(f, "last"); err == nil {
				out = append(out, p)
			}
		}
	}
	return out
}

// asSetupFile turns a typed path into the file: a folder, or a path that
// does not exist and does not end in .yaml, means differently.yaml in it.
func asSetupFile(path string) string {
	fi, err := os.Stat(path)
	if (err == nil && fi.IsDir()) || (errors.Is(err, fs.ErrNotExist) && !strings.HasSuffix(path, ".yaml") && !strings.HasSuffix(path, ".yml")) {
		return filepath.Join(path, defaultApplyFile)
	}
	return path
}

// --- init ---

// initOptions are the answers init needs; the console asks the same.
type initOptions struct {
	// Path is the file or the folder to write differently.yaml in.
	Path     string
	Managed  string
	Name     string
	Targets  []infraTarget
	Force    bool
	Discover bool
}

type initResult struct {
	Installation installation `json:"installation"`
	Notes        []string     `json:"notes,omitempty"`
}

// discoverTargets turns a discovery into targets: the Google Cloud project
// gcloud points at.
// Azure's discovery reads a subscription's name, not its ID, so Azure and
// AWS are only notes.
func discoverTargets(d discovery) ([]infraTarget, []string) {
	var targets []infraTarget
	var notes []string
	for _, t := range d.Tools {
		if !t.Installed || t.PointedAt == "" {
			continue
		}
		switch t.Name {
		case "gcloud":
			if _, project, ok := strings.Cut(t.PointedAt, ", project "); ok {
				targets = append(targets, infraTarget{Name: "gcp", Cloud: "gcp", Account: project, Location: "us-central1"})
			}
		case "az":
			notes = append(notes, "az is signed in ("+t.PointedAt+"); add an Azure target with its subscription ID: --target azure=azure:SUBSCRIPTION_ID:eastus")
		case "aws":
			notes = append(notes, "aws is signed in ("+t.PointedAt+"); add an AWS target by hand where this build supports one")
		}
	}
	return targets, notes
}

// parseTarget reads NAME=CLOUD:ACCOUNT:LOCATION.
func parseTarget(s string) (infraTarget, error) {
	name, rest, ok := strings.Cut(s, "=")
	parts := strings.Split(rest, ":")
	if !ok || len(parts) != 3 {
		return infraTarget{}, fmt.Errorf("target %q: use NAME=CLOUD:ACCOUNT:LOCATION, such as gcp=gcp:my-project:us-central1", s)
	}
	return infraTarget{Name: name, Cloud: parts[0], Account: parts[1], Location: parts[2]}, nil
}

func initInstallation(ctx context.Context, o initOptions) (initResult, error) {
	var res initResult
	file := o.Path
	switch {
	case o.Managed != "" && o.Path != "":
		return res, errors.New("give a path or a managed installation's name, not both")
	case o.Managed != "":
		if !installationName.MatchString(o.Managed) {
			return res, errors.New("a managed installation's name must be 2–63 lowercase letters, digits or hyphens, starting with a letter")
		}
		file = filepath.Join(managedInstallationsDir(), o.Managed, defaultApplyFile)
		if o.Name == "" {
			o.Name = o.Managed
		}
	case file == "":
		file = defaultApplyFile
	default:
		file = asSetupFile(file)
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		return res, err
	}
	if o.Name == "" {
		o.Name = slug(filepath.Base(filepath.Dir(abs)))
	}
	if !installationName.MatchString(o.Name) {
		o.Name = "differently"
	}
	targets := slices.Clone(o.Targets)
	if o.Discover {
		found, notes := discoverTargets(discover(ctx))
		res.Notes = append(res.Notes, notes...)
		for _, t := range found {
			if !slices.ContainsFunc(targets, func(have infraTarget) bool { return have.Name == t.Name }) {
				targets = append(targets, t)
			}
		}
	}
	m := &manifest.Manifest{
		Version:      manifest.Version,
		Installation: o.Name,
		Server:       &manifest.Server{Store: &config.StoreConfig{Driver: "file"}},
		Cluster:      &manifest.Cluster{Name: "differently", Nodes: &manifest.Nodes{Size: "standard", Count: 2}},
		Runtime:      &manifest.Runtime{OpenSandbox: true},
		Targets:      map[string]manifest.Target{},
		Pools:        map[string]config.PoolConfig{},
		Templates:    map[string]manifest.Template{},
	}
	for _, t := range targets {
		// The same checks cloud diff and apply make.
		f := infraFile{Version: infraFileVersion, Installation: o.Name, Targets: []infraTarget{t}}
		if err := f.normalize(); err != nil {
			if slices.Contains(o.Targets, t) {
				return res, fmt.Errorf("target %s: %w", t.Name, err)
			}
			res.Notes = append(res.Notes, fmt.Sprintf("skipped the discovered target %s: %v", t.Name, err))
			continue
		}
		m.Targets[t.Name] = manifest.Target{Cloud: t.Cloud, Account: t.Account, Location: t.Location}
	}
	if _, err := os.Lstat(abs); err == nil && !o.Force {
		return res, fmt.Errorf("%s already exists; nothing was written. Run differently open %s to use it, or init --force to replace it", abs, abs)
	}
	body, err := manifest.Marshal(m)
	if err != nil {
		return res, err
	}
	if isManaged(abs) {
		body = append([]byte(managedNote), body...)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return res, err
	}
	if err := os.WriteFile(abs, body, 0o644); err != nil {
		return res, err
	}
	if res.Installation, err = newInstallation(abs, "init"); err != nil {
		return res, err
	}
	return res, rememberSetupFile(abs, "")
}

// --- validation (open, installation) ---

type renderStatus struct {
	Target string    `json:"target"`
	Stale  bool      `json:"stale"`
	At     time.Time `json:"at"`
}

type installationReport struct {
	Installation installation `json:"installation"`
	Exists       bool         `json:"exists"`
	// Problems are what a command could not read; Warnings, what it could
	// but should not hold.
	Problems []string       `json:"problems,omitempty"`
	Warnings []string       `json:"warnings,omitempty"`
	Targets  []string       `json:"targets,omitempty"`
	Render   []renderStatus `json:"render,omitempty"`
	// RenderNote says why there is no render status.
	RenderNote string `json:"renderNote,omitempty"`
}

// credentialKey matches keys that usually hold a credential.
var credentialKey = regexp.MustCompile(`(?i)(api[-_]?key|token|password|passwd|secret[-_]?(key|value)?|private[-_]?key|credentials?)$`)

// literalCredentials lists the keys in a YAML document that hold a value
// where a reference (env:, file:, secret:) belongs.
func literalCredentials(b []byte) []string {
	var doc any
	if yaml.Unmarshal(b, &doc) != nil {
		return nil
	}
	var out []string
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch v := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				child := k
				if path != "" {
					child = path + "." + k
				}
				if s, ok := v[k].(string); ok && credentialKey.MatchString(k) && s != "" &&
					!strings.HasPrefix(s, "env:") && !strings.HasPrefix(s, "file:") && !strings.HasPrefix(s, "secret:") {
					out = append(out, child)
					continue
				}
				walk(child, v[k])
			}
		case []any:
			for i, e := range v {
				walk(fmt.Sprintf("%s[%d]", path, i), e)
			}
		}
	}
	walk("", doc)
	return out
}

func checkInstallation(p installation) installationReport {
	r := installationReport{Installation: p}
	b, err := os.ReadFile(p.File)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		r.Problems = append(r.Problems, p.File+" does not exist")
		return r
	case err != nil:
		r.Problems = append(r.Problems, err.Error())
		return r
	}
	r.Exists = true
	if manifest.IsManifest(p.File) {
		m, err := manifest.Load(p.File)
		if err != nil {
			r.Problems = append(r.Problems, err.Error())
		} else {
			for _, name := range manifest.Names(m.Targets) {
				t := m.Targets[name]
				r.Targets = append(r.Targets, name+" ("+t.Cloud+" "+t.Account+", "+t.Location+")")
			}
		}
		if _, err := readApplyFile(p.File); err != nil && m != nil {
			r.Problems = append(r.Problems, err.Error())
		}
	} else {
		r.Warnings = append(r.Warnings, "this is the older setup file form; differently config migrate writes it as version 2")
		if _, err := readApplyFile(p.File); err != nil {
			r.Problems = append(r.Problems, strings.TrimPrefix(err.Error(), p.File+": "))
		}
	}
	// A folder layout keeps resources beside the root file; check them too.
	files := [][]byte{b}
	_ = filepath.WalkDir(p.dir(), func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == p.File {
			return nil
		}
		if d.IsDir() && path != p.dir() && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if !d.IsDir() && filepath.Dir(path) != p.dir() && (strings.HasSuffix(path, ".yaml") || strings.HasSuffix(path, ".yml")) {
			if fb, err := os.ReadFile(path); err == nil {
				files = append(files, fb)
			}
		}
		return nil
	})
	for _, fb := range files {
		for _, k := range literalCredentials(fb) {
			r.Warnings = append(r.Warnings, k+" looks like a credential value; use env:, file: or secret: so the setup file stays safe to commit")
		}
	}
	r.Render, r.RenderNote = renderState(p)
	return r
}

// renderState compares each target folder in the installation's cache with the
// file: output older than the file is stale. It reads only file times, so
// it works whichever renderer wrote them.
func renderState(p installation) ([]renderStatus, string) {
	rendered := filepath.Join(p.Cache, "rendered")
	entries, err := os.ReadDir(rendered)
	if err != nil {
		return nil, "nothing rendered yet; differently cloud render writes to " + rendered
	}
	src, err := os.Stat(p.File)
	if err != nil {
		return nil, "no setup file to compare the rendered output with"
	}
	var out []renderStatus
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		var newest time.Time
		_ = filepath.WalkDir(filepath.Join(rendered, e.Name()), func(_ string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if fi, err := d.Info(); err == nil && fi.ModTime().After(newest) {
					newest = fi.ModTime()
				}
			}
			return nil
		})
		if !newest.IsZero() {
			out = append(out, renderStatus{Target: e.Name(), At: newest, Stale: newest.Before(src.ModTime())})
		}
	}
	if len(out) == 0 {
		return nil, "nothing rendered yet"
	}
	return out, ""
}

// openInstallation validates a file (or its folder) and makes it the last
// installation used, even with problems: fixing them is the next step.
func openInstallation(path string) (installationReport, error) {
	p, err := namedInstallation(path, "open")
	if err != nil {
		return installationReport{}, err
	}
	return checkInstallation(p), rememberSetupFile(p.File, "")
}

func moveInstallation(p installation, dest string) (installation, error) {
	if !p.Managed {
		return p, fmt.Errorf("%s is already in a folder of your own; move it with your file manager or git", p.File)
	}
	abs, err := filepath.Abs(dest)
	if err != nil {
		return p, err
	}
	if entries, err := os.ReadDir(abs); err == nil && len(entries) > 0 {
		return p, fmt.Errorf("%s is not empty; choose a new or empty folder", abs)
	} else if err == nil {
		if err := os.Remove(abs); err != nil {
			return p, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return p, err
	}
	// The whole folder moves: an installation split by resource keeps its files.
	if err := os.Rename(p.dir(), abs); err != nil {
		if err := os.CopyFS(abs, os.DirFS(p.dir())); err != nil {
			return p, fmt.Errorf("could not move %s to %s: %w", p.dir(), abs, err)
		}
		if err := os.RemoveAll(p.dir()); err != nil {
			return p, err
		}
	}
	_ = os.RemoveAll(p.Cache) // generated for the old folder; made again on demand
	file := filepath.Join(abs, filepath.Base(p.File))
	if b, err := os.ReadFile(file); err == nil {
		// The note that this copy is managed does not move with it.
		_ = os.WriteFile(file, []byte(strings.Replace(string(b), managedNote, "", 1)), 0o644)
	}
	if err := rememberSetupFile(file, p.File); err != nil {
		return p, err
	}
	return newInstallation(file, "open")
}

// --- commands ---

func writeInstallationReport(w io.Writer, r installationReport) {
	p := r.Installation
	fmt.Fprintf(w, "Setup file: %s\n", p.File)
	fmt.Fprintf(w, "Found:      %s\n", installationHows[p.How])
	if p.Managed {
		fmt.Fprintln(w, "Kind:       managed by Differently, not under version control (differently installation move DIR)")
	}
	if p.Cache != "" {
		fmt.Fprintf(w, "Output:     %s (generated, never in the setup folder)\n", p.Cache)
	}
	for _, t := range r.Targets {
		fmt.Fprintf(w, "Target:     %s\n", t)
	}
	if len(r.Render) > 0 {
		for _, s := range r.Render {
			state := "current"
			if s.Stale {
				state = "stale: older than the setup file; render again"
			}
			fmt.Fprintf(w, "Render:     %s %s (%s)\n", s.Target, state, s.At.Local().Format(time.DateTime))
		}
	} else if r.RenderNote != "" {
		fmt.Fprintf(w, "Render:     %s\n", r.RenderNote)
	}
	for _, s := range r.Problems {
		fmt.Fprintf(w, "Problem:    %s\n", s)
	}
	for _, s := range r.Warnings {
		fmt.Fprintf(w, "Note:       %s\n", s)
	}
}

func initCmd() *cobra.Command {
	var o initOptions
	var targets []string
	var noDiscover bool
	cmd := &cobra.Command{
		Use:   "init [PATH]",
		Short: "Start an installation by writing a differently.yaml to keep in version control",
		Long: `Writes differently.yaml version 2 with the installation, its cluster,
runtime and targets, and empty pools and templates. It is the file you write
and commit. Split it into a folder later with differently config split.
Generated output lives in ~/.differently/cache. PATH is the file or its
folder, and the default is the current folder.

With --managed NAME the file is kept in ~/.differently/installations/NAME
instead. That copy is not under version control, and "differently
installation move DIR" puts it in a folder of your own.

init reads which clouds your CLIs are signed in to, as "differently discover"
does, and writes a target for each it can. --no-discover skips that. Add
targets with --target NAME=CLOUD:ACCOUNT:LOCATION. init never touches a
cloud and never replaces a file without --force.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				o.Path = args[0]
			}
			for _, s := range targets {
				t, err := parseTarget(s)
				if err != nil {
					return err
				}
				o.Targets = append(o.Targets, t)
			}
			o.Discover = !noDiscover
			res, err := initInstallation(cmd.Context(), o)
			if err != nil {
				return err
			}
			if flagOutput == "json" {
				return printJSON(res)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Wrote %s\n", res.Installation.File)
			for _, n := range res.Notes {
				fmt.Fprintf(out, "Note: %s\n", n)
			}
			if res.Installation.Managed {
				fmt.Fprintln(out, "This managed copy is not under version control; differently installation move DIR puts it in a folder of your own.")
			}
			fmt.Fprintln(out, "From the setup folder, add or review your targets, then run differently cloud render to inspect the Terraform files. Rendering does not deploy them.")
			return nil
		},
	}
	cmd.Flags().StringVar(&o.Managed, "managed", "", "keep the installation in ~/.differently/installations/NAME instead of a folder")
	cmd.Flags().StringVar(&o.Name, "name", "", "installation name (default: the folder's name)")
	cmd.Flags().StringArrayVar(&targets, "target", nil, "a target as NAME=CLOUD:ACCOUNT:LOCATION (repeatable)")
	cmd.Flags().BoolVar(&noDiscover, "no-discover", false, "do not read the signed-in cloud CLIs for targets")
	cmd.Flags().BoolVar(&o.Force, "force", false, "replace the file if it exists")
	return cmd
}

func openCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "open PATH",
		Short: "Check a differently.yaml, or the folder holding it, and make it the current installation",
		Long: `Parses the setup file, reports any problem, shows whether rendered output
is older than the file, and makes it the installation commands act on when
they are not run below another differently.yaml. It changes no file and touches no
cloud.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := openInstallation(args[0])
			if err != nil {
				return err
			}
			if flagOutput == "json" {
				return printJSON(r)
			}
			writeInstallationReport(cmd.OutOrStdout(), r)
			if n := len(r.Problems); n > 0 {
				return fmt.Errorf("opened %s; it has %d problem(s)", r.Installation.File, n)
			}
			return nil
		},
	}
}

// installationCmd is `differently installation`: which setup file commands
// act on. The server's projects are `differently project`.
func installationCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "installation",
		Short: "Show the current installation: its setup file, how it was found and what was generated from it",
		Long: `Shows the setup file (differently.yaml) commands act on, how it was found,
its targets, any problem in it, and whether the output generated from it is
older than the file. The setup file is the source. Edit it, review the change
with differently diff and differently cloud diff, and commit it. Generated
output lives in ~/.differently/cache and can always be made again.

The setup file is --setup-file or DIFFERENTLY_SETUP_FILE, else the nearest
differently.yaml above the current directory, else the last one used.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p, err := resolveInstallation()
			if err != nil {
				return err
			}
			r := checkInstallation(p)
			if flagOutput == "json" {
				return printJSON(r)
			}
			writeInstallationReport(cmd.OutOrStdout(), r)
			return nil
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "move DIR",
		Short: "Move a managed installation's setup file into a folder of your own",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := resolveInstallation()
			if err != nil {
				return err
			}
			moved, err := moveInstallation(p, args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Moved the setup file to %s. Commit it to keep it under version control.\n", moved.File)
			return nil
		},
	})
	return cmd
}
