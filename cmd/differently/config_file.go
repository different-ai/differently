package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/pkg/api"
)

// The commands here read and write differently.yaml in its version 2 form
// (internal/manifest, docs/architecture/configuration.md): fmt, and config
// show, split, join, generate, diff and migrate.

func fmtCmd() *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "fmt [PATH]",
		Short: "Rewrite differently.yaml and its resource files in canonical form",
		Long: `Puts every key in its fixed order and every collection in name order,
with two-space indentation, keeping comments. Running it twice changes
nothing. With --check it writes nothing and fails when a file is not in
canonical form, for a pull-request check.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := argPath(args)
			changed, err := manifest.Format(path, check)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			for _, f := range changed {
				fmt.Fprintln(out, f)
			}
			if check && len(changed) > 0 {
				return fmt.Errorf("%d file(s) are not in canonical form; run differently fmt", len(changed))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "write nothing; fail when a file is not canonical")
	return cmd
}

func argPath(args []string) string {
	if len(args) == 1 {
		return args[0]
	}
	return manifest.FileName
}

func configCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Show differently.yaml, convert it, and write the files generated from it",
		Long: `differently.yaml (version 2) describes an installation as resources:
installation, server, defaults, classifications, profiles, cluster, runtime,
targets, pools, policy, templates, organizations, stacks and dns. It is one
file, or a folder that holds differently.yaml plus a file for each resource,
such as pools/<name>.yaml and policy.yaml. Both mean the same. See
docs/architecture/configuration.md.`,
	}
	show := &cobra.Command{
		Use: "show [PATH]", Short: "Print the effective configuration, with defaults filled in", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := manifest.Load(argPath(args))
			if err != nil {
				return err
			}
			e, err := m.Effective()
			if err != nil {
				return err
			}
			if flagOutput == "json" {
				return writeJSON(cmd.OutOrStdout(), e)
			}
			b, err := manifest.Marshal(e)
			if err != nil {
				return err
			}
			_, err = cmd.OutOrStdout().Write(b)
			return err
		},
	}
	split := &cobra.Command{
		Use: "split [PATH]", Short: "Move each resource into its own file (pools/<name>.yaml, policy.yaml, ...)", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			files, err := manifest.Split(argPath(args))
			return reportFiles(cmd.OutOrStdout(), "wrote", files, err)
		},
	}
	join := &cobra.Command{
		Use: "join [PATH]", Short: "Move every resource file back into differently.yaml", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			files, err := manifest.Join(argPath(args))
			return reportFiles(cmd.OutOrStdout(), "joined and removed", files, err)
		},
	}
	diff := &cobra.Command{
		Use: "diff OLD NEW", Short: "Compare two versions of differently.yaml, resource by resource, without a server", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := manifest.Load(args[0])
			if err != nil {
				return err
			}
			b, err := manifest.Load(args[1])
			if err != nil {
				return err
			}
			changes := manifest.Diff(a, b)
			if flagOutput == "json" {
				if changes == nil {
					changes = []manifest.Change{}
				}
				return writeJSON(cmd.OutOrStdout(), changes)
			}
			for _, c := range changes {
				fmt.Fprintln(cmd.OutOrStdout(), c)
			}
			return nil
		},
	}
	cmd.AddCommand(show, split, join, diff, configGenerateCmd(), configMigrateCmd())
	return cmd
}

func reportFiles(out io.Writer, verb string, files []string, err error) error {
	if err != nil {
		return err
	}
	if len(files) == 0 {
		fmt.Fprintln(out, "Nothing to do.")
		return nil
	}
	fmt.Fprintf(out, "%s %d file(s):\n", verb, len(files))
	for _, f := range files {
		fmt.Fprintln(out, "  "+f)
	}
	return nil
}

func configGenerateCmd() *cobra.Command {
	var file, out string
	cmd := &cobra.Command{
		Use:   "generate server|helm",
		Short: "Write the server config or the Helm values generated from differently.yaml",
		Long: `server writes the server's config file; helm writes a values file whose
config: block is that config, without the keys the chart sets itself.
Pools, templates and the policy are in neither: differently apply pushes
them. Output goes to ~/.differently/cache/<folder>/ unless --out
names a file, or - for standard output.`,
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"server", "helm"},
		RunE: func(cmd *cobra.Command, args []string) error {
			m, err := manifest.Load(file)
			if err != nil {
				return err
			}
			var b []byte
			name := ""
			switch args[0] {
			case "server":
				b, err = m.ServerConfigYAML()
				name = "server.yaml"
			case "helm":
				b, err = m.HelmValues()
				name = "values.yaml"
			default:
				return fmt.Errorf("generate server or helm, not %q", args[0])
			}
			if err != nil {
				return err
			}
			if out == "-" {
				_, err = cmd.OutOrStdout().Write(b)
				return err
			}
			if out == "" {
				dir, err := manifest.CacheDir(file)
				if err != nil {
					return err
				}
				out = filepath.Join(dir, name)
			}
			if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(out, b, 0o644); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), out)
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", manifest.FileName, "differently.yaml, or the folder holding it")
	cmd.Flags().StringVar(&out, "out", "", "where to write (default ~/.differently/cache/<folder>/; - for standard output)")
	return cmd
}

// desiredFromManifest is what diff and apply need from a version 2 file.
func desiredFromManifest(path string) (desired, error) {
	var d desired
	m, err := manifest.Load(path)
	if err != nil {
		return d, err
	}
	for _, name := range manifest.Names(m.Pools) {
		d.Pools = append(d.Pools, m.Pools[name])
		keys := map[string]json.RawMessage{}
		for k, v := range m.PoolKeys[name] {
			keys[k] = v
		}
		d.poolKeys = append(d.poolKeys, keys)
	}
	d.Policy = m.Policy
	for _, name := range manifest.Names(m.Templates) {
		t := m.Templates[name]
		d.Templates = append(d.Templates, fileTemplate{Name: name, Description: t.Description, Pools: t.Pools, Images: t.Images})
	}
	d.managesOrgs = m.Manages("organizations") || len(m.Organizations) > 0
	for _, name := range manifest.Names(m.Organizations) {
		o := m.Organizations[name]
		fo := fileOrg{Name: name, Quota: o.Quota, Policy: o.Policy}
		for _, pn := range manifest.Names(o.Projects) {
			p := o.Projects[pn]
			fo.Projects = append(fo.Projects, fileProject{Name: pn, Quota: p.Quota, Policy: p.Policy})
		}
		d.Organizations = append(d.Organizations, fo)
	}
	if d.managesOrgs && d.Organizations == nil {
		d.Organizations = []fileOrg{}
	}
	if err := checkOrgs(manifest.RootFile(path), d.Organizations); err != nil {
		return d, err
	}
	d.manifest = m
	return d, nil
}

// infraFromManifest is the infrastructure part of a version 2 file, in
// the shape differently cloud diff, apply and render take, checked and
// defaulted the same way as infrastructure.yaml.
func infraFromManifest(m *manifest.Manifest) (infraFile, error) {
	f := infraFile{Version: infraFileVersion, Installation: m.Installation}
	if c := m.Cluster; c != nil {
		f.Cluster.Name = c.Name
		if c.Nodes != nil {
			f.Cluster.Nodes = infraNodes{Size: c.Nodes.Size, Count: c.Nodes.Count}
		}
	}
	if m.Runtime != nil {
		f.Runtime.OpenSandbox = m.Runtime.OpenSandbox
		if in := m.Runtime.Ingress; in != nil {
			f.Runtime.Ingress = &infraIngress{Certificates: in.Certificates, Email: in.Email}
		}
	}
	environment, err := cloudSignInFromEnvironment()
	if err != nil {
		return f, err
	}
	for _, name := range manifest.Names(m.Targets) {
		t := m.Targets[name]
		if environment {
			// A workflow signed the cloud's CLI in as its own identity
			// (docs/stacks/ci.md): a person's AWS profile or gcloud account
			// means nothing there. The account, project or subscription
			// still decides where anything runs.
			t.Profile, t.Identity = "", ""
		}
		f.Targets = append(f.Targets, infraTarget{Name: name, Cloud: t.Cloud, Account: t.Account, Location: t.Location,
			Identity: t.Identity, ResourceGroup: t.ResourceGroup, MachineType: t.MachineType, Profile: t.Profile, Tenant: t.Tenant,
			Network: t.Network, Existing: t.Existing, placement: filePlacement(m, t.Cloud)})
	}
	if err := f.normalize(); err != nil {
		return f, fmt.Errorf("%s: %w", manifest.FileName, err)
	}
	return f, nil
}

func configMigrateCmd() *cobra.Command {
	var serverFile, helmFile, setupFile, infraPath, out string
	var force bool
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Write differently.yaml (version 2) from today's server config, Helm values, setup file and infrastructure.yaml",
		Long: `Reads whichever of the older files you name (by default the setup file
differently.yaml and infrastructure.yaml in this folder, when they exist)
and writes one version 2 differently.yaml. Lists become maps keyed by name.
A resource defined in more than one of them must be the same in each, or
nothing is written and the sources are named.

The older files keep working; delete them once the new file is in place.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if setupFile == "" && fileExists(defaultApplyFile) && !manifest.IsManifest(defaultApplyFile) {
				setupFile = defaultApplyFile
			}
			if infraPath == "" && fileExists("infrastructure.yaml") {
				infraPath = "infrastructure.yaml"
			}
			sources := map[string]string{"server config": serverFile, "Helm values": helmFile, "setup file": setupFile, "infrastructure file": infraPath}
			m, err := migrate(sources)
			if err != nil {
				return err
			}
			b, err := manifest.Marshal(m)
			if err != nil {
				return err
			}
			if out == "-" {
				_, err := cmd.OutOrStdout().Write(b)
				return err
			}
			if fileExists(out) && !force && out != setupFile {
				return fmt.Errorf("%s exists; pass --force to replace it, or --out", out)
			}
			if err := os.WriteFile(out, b, 0o644); err != nil {
				return err
			}
			if _, err := manifest.Load(out); err != nil {
				return fmt.Errorf("wrote %s, but it does not load: %w", out, err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Wrote %s (version %d). Check it with differently config show, then remove the older files.\n", out, manifest.Version)
			return nil
		},
	}
	cmd.Flags().StringVar(&serverFile, "server-config", "", "the server's config file")
	cmd.Flags().StringVar(&helmFile, "helm-values", "", "a Helm values file; its config: block is read")
	cmd.Flags().StringVar(&setupFile, "setup", "", "the older setup file (default ./differently.yaml when it has no version)")
	cmd.Flags().StringVar(&infraPath, "infra", "", "infrastructure.yaml (default ./infrastructure.yaml when present)")
	cmd.Flags().StringVar(&out, "out", manifest.FileName, "where to write; - for standard output")
	cmd.Flags().BoolVar(&force, "force", false, "replace --out when it exists")
	return cmd
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// migrate merges the older sources into one model.
func migrate(sources map[string]string) (*manifest.Manifest, error) {
	m := &manifest.Manifest{Version: manifest.Version}
	from := map[string]string{} // resource id → source label
	var names []string
	for label, path := range sources {
		if path != "" {
			names = append(names, label)
		}
	}
	if len(names) == 0 {
		return nil, errors.New("nothing to migrate: name a file with --server-config, --helm-values, --setup or --infra")
	}
	sort.Strings(names)
	for _, label := range names {
		path := sources[label]
		var part *manifest.Manifest
		var err error
		switch label {
		case "server config":
			part, err = fromServerConfigFile(path, false)
		case "Helm values":
			part, err = fromServerConfigFile(path, true)
		case "setup file":
			part, err = fromSetupFile(path)
		case "infrastructure file":
			part, err = fromInfraFile(path)
		}
		if err != nil {
			return nil, err
		}
		if err := mergeInto(m, part, label+" "+path, from); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func fromServerConfigFile(path string, helm bool) (*manifest.Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if helm {
		var values struct {
			Config json.RawMessage `json:"config"`
		}
		if err := yaml.Unmarshal(b, &values); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if values.Config == nil {
			return &manifest.Manifest{}, nil
		}
		b = values.Config
	}
	var c config.Config
	if err := yaml.UnmarshalStrict(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	m := &manifest.Manifest{Installation: ""}
	s := manifest.Server{Listen: c.Listen, PublicURL: c.PublicURL, Dev: c.Dev, DataDir: c.DataDir,
		Storage: c.Storage, Workspaces: c.Workspaces, DemoGallery: c.DemoGallery,
		Store: nonZero(c.Store), Auth: nonZero(c.Auth), Secrets: nonZero(c.Secrets), Scheduler: nonZero(c.Scheduler),
		RateLimit: nonZero(c.RateLimit), Audit: nonZero(c.Audit), Metrics: nonZero(c.Metrics), Dashboard: nonZero(c.Dashboard), CORS: nonZero(c.CORS)}
	if helm {
		// The chart sets these itself.
		s.Listen, s.DataDir = "", ""
	}
	if !sameJSON(s, manifest.Server{}) {
		m.Server = &s
	}
	m.Defaults = nonZero(c.Defaults)
	for _, cl := range c.Classifications {
		setEntry(&m.Classifications, cl.Name, cl)
	}
	for _, p := range c.Profiles {
		setEntry(&m.Profiles, p.Name, p)
	}
	for _, p := range c.Pools {
		setEntry(&m.Pools, p.Name, p)
	}
	for _, t := range c.Templates {
		mt := manifest.Template{Name: t.Name, Images: t.Images}
		if t.Description != "" {
			mt.Description = &t.Description
		}
		if len(t.Pools) > 0 {
			mt.Pools = &t.Pools
		}
		setEntry(&m.Templates, t.Name, mt)
	}
	if !sameJSON(c.Policy, api.PlacementPolicy{}) {
		p := c.Policy
		m.Policy = &p
	}
	return m, nil
}

func nonZero[T any](v T) *T {
	var zero T
	if sameJSON(v, zero) {
		return nil
	}
	return &v
}

func setEntry[V any](m *map[string]V, k string, v V) {
	if *m == nil {
		*m = map[string]V{}
	}
	(*m)[k] = v
}

func fromSetupFile(path string) (*manifest.Manifest, error) {
	d, err := readApplyFileV1(path)
	if err != nil {
		return nil, err
	}
	m := &manifest.Manifest{Policy: d.Policy}
	for _, p := range d.Pools {
		setEntry(&m.Pools, p.Name, p)
	}
	for _, t := range d.Templates {
		setEntry(&m.Templates, t.Name, manifest.Template{Name: t.Name, Description: t.Description, Pools: t.Pools, Images: t.Images})
	}
	for _, o := range d.Organizations {
		mo := manifest.Organization{Name: o.Name, Quota: o.Quota, Policy: o.Policy}
		for _, p := range o.Projects {
			setEntry(&mo.Projects, p.Name, manifest.Project{Name: p.Name, Quota: p.Quota, Policy: p.Policy})
		}
		setEntry(&m.Organizations, o.Name, mo)
	}
	if d.managesOrgs && m.Organizations == nil {
		m.Organizations = map[string]manifest.Organization{}
	}
	return m, nil
}

func fromInfraFile(path string) (*manifest.Manifest, error) {
	f, err := readInfraFile(path)
	if err != nil {
		return nil, err
	}
	m := &manifest.Manifest{Installation: f.Installation,
		Cluster: &manifest.Cluster{Name: f.Cluster.Name, Nodes: &manifest.Nodes{Size: f.Cluster.Nodes.Size, Count: f.Cluster.Nodes.Count}}}
	if f.Runtime.OpenSandbox || f.Runtime.Ingress != nil {
		m.Runtime = &manifest.Runtime{OpenSandbox: f.Runtime.OpenSandbox}
		if in := f.Runtime.Ingress; in != nil {
			m.Runtime.Ingress = &manifest.Ingress{Certificates: in.Certificates, Email: in.Email}
		}
	}
	for _, t := range f.Targets {
		setEntry(&m.Targets, t.Name, manifest.Target{Name: t.Name, Cloud: t.Cloud, Account: t.Account, Location: t.Location,
			Identity: t.Identity, ResourceGroup: t.ResourceGroup, MachineType: t.MachineType, Profile: t.Profile, Tenant: t.Tenant, Network: t.Network, Existing: t.Existing})
	}
	return m, nil
}

// mergeInto adds src's resources to dst. A resource both define must be
// the same in both.
func mergeInto(dst, src *manifest.Manifest, label string, from map[string]string) error {
	conflict := func(id string) error {
		return fmt.Errorf("%s is defined differently in the %s and the %s; make them the same (or remove one) and migrate again", id, from[id], label)
	}
	single := func(id string, d, s any, set func()) error {
		if b, _ := json.Marshal(s); string(b) == "null" || string(b) == `""` {
			return nil
		}
		if b, _ := json.Marshal(d); string(b) != "null" && string(b) != `""` {
			if !sameJSON(d, s) {
				return conflict(id)
			}
			return nil
		}
		set()
		from[id] = label
		return nil
	}
	if err := errors.Join(
		single("installation", dst.Installation, src.Installation, func() { dst.Installation = src.Installation }),
		mergeFields("server", &dst.Server, src.Server, label, from),
		mergeFields("defaults", &dst.Defaults, src.Defaults, label, from),
		single("cluster", dst.Cluster, src.Cluster, func() { dst.Cluster = src.Cluster }),
		single("runtime", dst.Runtime, src.Runtime, func() { dst.Runtime = src.Runtime }),
		single("policy", dst.Policy, src.Policy, func() { dst.Policy = src.Policy }),
	); err != nil {
		return err
	}
	return errors.Join(
		mergeMap(&dst.Classifications, src.Classifications, "classification", label, from, conflict),
		mergeMap(&dst.Profiles, src.Profiles, "profile", label, from, conflict),
		mergeMap(&dst.Targets, src.Targets, "target", label, from, conflict),
		mergeMap(&dst.Pools, src.Pools, "pool", label, from, conflict),
		mergeMap(&dst.Templates, src.Templates, "template", label, from, conflict),
		mergeMap(&dst.Organizations, src.Organizations, "organization", label, from, conflict),
	)
}

// mergeFields merges a singleton key by key: the server config and the
// Helm values may each set part of server.
func mergeFields[T any](id string, dst **T, src *T, label string, from map[string]string) error {
	if src == nil {
		return nil
	}
	if *dst == nil {
		*dst = src
		from[id] = label
		return nil
	}
	var a, b map[string]json.RawMessage
	x, _ := json.Marshal(*dst)
	y, _ := json.Marshal(src)
	_ = json.Unmarshal(x, &a)
	_ = json.Unmarshal(y, &b)
	for k, v := range b {
		if have, ok := a[k]; ok && string(have) != string(v) {
			return fmt.Errorf("%s.%s is set differently in the %s and the %s; make them the same (or remove one) and migrate again", id, k, from[id], label)
		}
		a[k] = v
	}
	merged, _ := json.Marshal(a)
	var out T
	if err := json.Unmarshal(merged, &out); err != nil {
		return err
	}
	*dst = &out
	return nil
}

func mergeMap[V any](dst *map[string]V, src map[string]V, kind, label string, from map[string]string, conflict func(string) error) error {
	if src != nil && *dst == nil {
		*dst = map[string]V{}
	}
	for _, name := range manifest.Names(src) {
		id := kind + "/" + name
		if have, ok := (*dst)[name]; ok {
			if !sameJSON(have, src[name]) {
				return conflict(id)
			}
			continue
		}
		(*dst)[name] = src[name]
		from[id] = label
	}
	return nil
}
