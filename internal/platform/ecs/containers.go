package ecs

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/chart"
)

// containerDef is one container of a task definition.
type containerDef struct {
	name    string
	init    bool
	image   string
	command []string // ECS entryPoint: the container's command
	args    []string // ECS command: the container's args
	dir     string   // ECS workingDirectory, "" for the image's own
	ports   []int
	named   map[string]int
	env     map[string]string
	secrets map[string]string // variable → "SECRET/KEY"
	checks  []chart.PortableProbe
	mounts  []mountPoint
	// connect are the Service Connect names on its ports.
	connect []connectName
	// public says a load balancer sends to it.
	public bool
	// after are the init containers that must end well before it starts.
	after []string
}

// mountPoint is one of the task's volumes in a container.
type mountPoint struct {
	volume, path string
	readOnly     bool
}

// filesContainer is the container that puts the Secrets a task mounts as
// files in place: it starts first, writes each key it is given from the
// stack's secret into the task volume of its mount, and ends. Fargate
// mounts no secret as a file, so this is how ECS takes one. Its image is
// busybox from Amazon ECR Public, by digest, for amd64 and arm64.
const (
	filesContainer = "differently-files"
	filesImage     = "public.ecr.aws/docker/library/busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec"
	// filesRoot is where it mounts each volume it writes.
	filesRoot = "/differently/files/"
)

type connectName struct {
	name                string
	port, containerPort int
}

// secretKey is a variable's place in the stack's secret: the Secret's
// name, then the key. Neither can hold a slash, so the pair is one JSON key
// that cannot be mistaken for another.
func secretKey(secret, key string) string { return secret + "/" + key }

// NotesKey is the stack's secret's key that holds, by Secret, what
// Differently records beside the values: which keys it generated. It has
// no slash, so it is no Secret's key.
const NotesKey = "differently.notes"

// task is a workload's task definition: its containers, its size and its
// volumes. what says what it is to the stack, for its family's name.
func (r *renderer) task(key string, o chart.PortableObject, what string) (Task, error) {
	w := o.Workload
	t := &taskDef{Task: Task{Key: key, Family: r.named(o.Name, 255)}, Workload: o.String()}
	for _, ps := range w.PullSecrets {
		if ps == r.in.PullSecret && ps != "" {
			t.pull = true
		}
	}
	var problems []string
	cpu, memory := 0, 0
	initCPU, initMemory := 0, 0
	var inits []string
	add := func(pc chart.PortableContainer, init bool) {
		c := containerDef{name: pc.Name, init: init, image: pc.Image, command: pc.Command, args: pc.Args, dir: pc.WorkingDir, ports: pc.Ports,
			named: pc.NamedPorts, env: map[string]string{}, secrets: map[string]string{}, checks: pc.Checks}
		if digest, ok := r.in.Images[pc.Image]; ok {
			c.image = digest
		}
		// Variables in the order written: a whole ConfigMap or Secret, then
		// each variable, a later one taking a name from an earlier one, as
		// Kubernetes does.
		defined := map[string]string{}
		for _, from := range pc.EnvFrom {
			kind, name, _ := strings.Cut(from, " ")
			switch kind {
			case "ConfigMap":
				cm, ok := r.objects["ConfigMap "+name]
				if !ok || cm.Data == nil {
					problems = append(problems, fmt.Sprintf("container %s reads ConfigMap %s, which the chart does not render", pc.Name, name))
					continue
				}
				for k, v := range cm.Data.Values {
					k = pc.EnvPrefix[from] + k
					c.env[k], defined[k] = v, v
					delete(c.secrets, k)
				}
			case "Secret":
				keys, ok := r.in.Secrets[name]
				if !ok {
					problems = append(problems, fmt.Sprintf("container %s reads Secret %s, which is not one of the stack's", pc.Name, name))
					continue
				}
				for _, k := range keys {
					as := pc.EnvPrefix[from] + k
					c.secrets[as] = secretKey(name, k)
					delete(c.env, as)
					delete(defined, as)
				}
			}
		}
		for _, e := range pc.Env {
			switch {
			case e.Secret != "":
				if _, ok := r.in.Secrets[e.Secret]; !ok {
					problems = append(problems, fmt.Sprintf("container %s takes %s from Secret %s, which is not one of the stack's", pc.Name, e.Name, e.Secret))
					continue
				}
				c.secrets[e.Name] = secretKey(e.Secret, e.Key)
				delete(c.env, e.Name)
				delete(defined, e.Name)
			case e.ConfigMap != "":
				cm, ok := r.objects["ConfigMap "+e.ConfigMap]
				v, has := "", false
				if ok && cm.Data != nil {
					v, has = cm.Data.Values[e.Key]
				}
				if !has {
					problems = append(problems, fmt.Sprintf("container %s takes %s from key %s of ConfigMap %s, which the chart does not render", pc.Name, e.Name, e.Key, e.ConfigMap))
					continue
				}
				c.env[e.Name], defined[e.Name] = v, v
				delete(c.secrets, e.Name)
			default:
				v, err := expand(e.Value, defined, c.secrets)
				if err != nil {
					problems = append(problems, fmt.Sprintf("container %s, variable %s: %v", pc.Name, e.Name, err))
					continue
				}
				c.env[e.Name], defined[e.Name] = v, v
				delete(c.secrets, e.Name)
			}
		}
		// A Service's longer names, which a cluster's DNS answers, are its
		// one Service Connect name on ECS.
		for k, v := range c.env {
			c.env[k] = r.shortNames(v)
		}
		for i, a := range c.command {
			v, err := expand(a, defined, c.secrets)
			if err != nil {
				problems = append(problems, fmt.Sprintf("container %s, command[%d]: %v", pc.Name, i, err))
			}
			c.command[i] = r.shortNames(v)
		}
		for i, a := range c.args {
			v, err := expand(a, defined, c.secrets)
			if err != nil {
				problems = append(problems, fmt.Sprintf("container %s, args[%d]: %v", pc.Name, i, err))
			}
			c.args[i] = r.shortNames(v)
		}
		for _, m := range pc.Mounts {
			volume, readOnly := "", false
			switch {
			case strings.HasPrefix(m.Source, "PersistentVolumeClaim "):
				if claim := strings.TrimPrefix(m.Source, "PersistentVolumeClaim "); r.volume == nil || r.volume.Name != claim {
					problems = append(problems, fmt.Sprintf("container %s mounts PersistentVolumeClaim %s at %s, which the chart does not render", pc.Name, claim, m.Path))
					continue
				}
				volume = "data"
			case m.Source == "emptyDir":
				volume = "scratch-" + m.Volume
			case strings.HasPrefix(m.Source, "Secret "):
				// Kubernetes mounts a Secret read-only.
				volume, readOnly = "secret-"+m.Volume, true
				files, err := r.secretFiles(strings.TrimPrefix(m.Source, "Secret "), m)
				if err != nil {
					problems = append(problems, fmt.Sprintf("container %s %v", pc.Name, err))
					continue
				}
				if t.files == nil {
					t.files = map[string]map[string]string{}
				}
				if t.files[volume] == nil {
					t.files[volume] = map[string]string{}
				}
				for file, key := range files {
					t.files[volume][file] = key
				}
			default:
				problems = append(problems, fmt.Sprintf("container %s mounts %s at %s, which ECS does not take", pc.Name, m.Source, m.Path))
				continue
			}
			if !contains(t.volumes, volume) {
				t.volumes = append(t.volumes, volume)
			}
			c.mounts = append(c.mounts, mountPoint{volume: volume, path: m.Path, readOnly: readOnly})
		}
		mc, err := milliCPU(pc.CPU)
		if err != nil {
			problems = append(problems, fmt.Sprintf("container %s: %v", pc.Name, err))
		}
		mm, err := memoryMiB(pc.Memory)
		if err != nil {
			problems = append(problems, fmt.Sprintf("container %s: %v", pc.Name, err))
		}
		if init {
			// Init containers run one at a time, before the others: the
			// task needs the most any one of them asks for.
			initCPU, initMemory = max(initCPU, mc), max(initMemory, mm)
			if len(inits) > 0 {
				c.after = []string{inits[len(inits)-1]}
			}
			inits = append(inits, pc.Name)
		} else {
			cpu, memory = cpu+mc, memory+mm
			if len(inits) > 0 {
				c.after = []string{inits[len(inits)-1]}
			}
			if t.Container == "" {
				t.Container = pc.Name
			}
		}
		t.containers = append(t.containers, c)
	}
	for _, c := range w.Init {
		add(c, true)
	}
	for _, c := range w.Containers {
		add(c, false)
	}
	if len(t.files) > 0 {
		for _, c := range t.containers {
			if c.name == filesContainer {
				problems = append(problems, fmt.Sprintf("container %s has the name of the container that puts its Secret's files in place on ECS", c.name))
			}
		}
		// Every container that waits for nothing else waits for the files;
		// the others wait for an init container that does.
		for i := range t.containers {
			if len(t.containers[i].after) == 0 {
				t.containers[i].after = []string{filesContainer}
			}
		}
		t.containers = append([]containerDef{t.filesContainer()}, t.containers...)
	}
	if len(problems) > 0 {
		return Task{}, fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	// Fargate's smallest task when the chart asks for nothing.
	s, err := fargateSize(max(cpu, initCPU, 1), max(memory, initMemory, 1))
	if err != nil {
		return Task{}, err
	}
	t.CPU, t.Memory = s.CPU, s.Memory
	r.tasks[key] = t
	r.order = append(r.order, key)
	return t.Task, nil
}

// secretFiles are the files a Secret mounted at m puts in place: each
// file's path under m.Path, and its key's place in the stack's secret.
// The Secret must be one of the stack's, which Differently writes, and
// every key it mounts one Differently writes.
func (r *renderer) secretFiles(name string, m chart.PortableMount) (map[string]string, error) {
	keys, ok := r.in.Secrets[name]
	if !ok {
		return nil, fmt.Errorf("mounts Secret %s at %s, which is not one of the stack's", name, m.Path)
	}
	if m.SubPath != "" {
		return nil, fmt.Errorf("mounts %s of Secret %s alone at %s (subPath), and a task volume on ECS is a folder: mount the Secret's folder and read the file in it", m.SubPath, name, m.Path)
	}
	dir := strings.TrimSuffix(m.Path, "/")
	files := m.Files
	if len(files) == 0 {
		for _, k := range keys {
			files = append(files, chart.PortableFile{Key: k, Path: dir + "/" + k})
		}
	}
	out := map[string]string{}
	for _, f := range files {
		if !contains(keys, f.Key) {
			return nil, fmt.Errorf("mounts key %s of Secret %s, which the stack's Secret does not have", f.Key, name)
		}
		file, ok := strings.CutPrefix(f.Path, dir+"/")
		if !ok || file == "" || path.Clean(file) != file || file == ".." || strings.HasPrefix(file, "../") || strings.HasPrefix(file, "/") {
			return nil, fmt.Errorf("puts key %s of Secret %s at %s, outside %s", f.Key, name, f.Path, m.Path)
		}
		out[file] = secretKey(name, f.Key)
	}
	return out, nil
}

// filesContainer is the init container that writes the task's mounted
// Secrets into their volumes. Each key reaches it as a variable from the
// stack's secret, read when the task starts, so no value is in the task
// definition, its image or Terraform's state; its script holds only
// variable names and paths, and prints nothing.
func (t *taskDef) filesContainer() containerDef {
	c := containerDef{name: filesContainer, init: true, image: filesImage, env: map[string]string{}, secrets: map[string]string{}}
	script := []string{"set -eu", "umask 022"}
	n := 0
	for _, volume := range sortedKeys(t.files) {
		root := filesRoot + volume
		c.mounts = append(c.mounts, mountPoint{volume: volume, path: root})
		for _, file := range sortedKeys(t.files[volume]) {
			name := fmt.Sprintf("DIFFERENTLY_FILE_%d", n)
			n++
			c.secrets[name] = t.files[volume][file]
			to := root + "/" + file
			if path.Dir(file) != "." {
				script = append(script, "mkdir -p "+shellQuote(path.Dir(to)))
			}
			script = append(script, fmt.Sprintf(`printf '%%s' "$%s" > %s`, name, shellQuote(to)))
		}
	}
	c.command = []string{"sh", "-c"}
	c.args = []string{strings.Join(script, "\n")}
	return c
}

// shellQuote is s as one word of sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// expansion is Kubernetes's $(NAME) in a variable, a command or its
// arguments; $$ is a $.
var expansion = regexp.MustCompile(`\$\$|\$\(([A-Za-z_][A-Za-z0-9_.-]*)\)`)

// expand does what Kubernetes does to $(NAME) before the container starts,
// which ECS does not: the value of a variable defined before it, or the
// text unchanged when there is none. A secret's variable cannot be put in
// a task definition, which is not secret.
func expand(s string, defined map[string]string, secrets map[string]string) (string, error) {
	var err error
	out := expansion.ReplaceAllStringFunc(s, func(m string) string {
		if m == "$$" {
			return "$"
		}
		name := m[2 : len(m)-1]
		if v, ok := defined[name]; ok {
			return v
		}
		if _, ok := secrets[name]; ok {
			err = fmt.Errorf("names $(%s), a secret's variable, which ECS cannot put in a task definition; read it in the program instead", name)
		}
		return m
	})
	return out, err
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// check is the probe a load balancer asks a container port: the readiness
// probe over HTTP on that port, else the liveness probe; nil when neither
// is one.
func (c *containerDef) check(port int) *chart.PortableProbe {
	for _, kind := range []string{"readiness", "liveness"} {
		for i := range c.checks {
			p := c.checks[i]
			if p.Kind == kind && p.How == "http" && (p.Port == port || p.Port == 0) {
				return &p
			}
		}
	}
	return nil
}

// health is the container's own health check: an exec readiness or
// liveness probe, run as ECS runs a health check, with its timings within
// what ECS takes. nil when the probes are not commands: the load balancer
// checks a public container, and a private one is up while it runs.
func (c *containerDef) health() object {
	var p *chart.PortableProbe
	for _, kind := range []string{"readiness", "liveness"} {
		for i := range c.checks {
			if c.checks[i].Kind == kind && c.checks[i].How == "exec" && p == nil {
				p = &c.checks[i]
			}
		}
	}
	if p == nil || len(p.Command) == 0 {
		return nil
	}
	cmd := list{"CMD"}
	for _, a := range p.Command {
		cmd = append(cmd, a)
	}
	return object{
		"command":     cmd,
		"interval":    clamp(p.PeriodSeconds, 5, 300),
		"timeout":     clamp(p.TimeoutSeconds, 2, 60),
		"retries":     clamp(p.FailureThreshold, 1, 10),
		"startPeriod": clamp(c.startPeriod(), 0, 300),
	}
}

// startPeriod is how long the container may take to start before a failed
// check counts: its startup probe's whole allowance, or the initial delay.
func (c *containerDef) startPeriod() int {
	for _, p := range c.checks {
		if p.Kind == "startup" {
			return p.InitialDelaySeconds + p.PeriodSeconds*p.FailureThreshold
		}
	}
	for _, p := range c.checks {
		if p.Kind == "readiness" {
			return p.InitialDelaySeconds
		}
	}
	return 0
}

func clamp(n, lo, hi int) int {
	return min(max(n, lo), hi)
}

// portName is the name a container's port has in its task definition,
// which Service Connect names it by.
func (c *containerDef) portName(port int) string {
	for name, p := range c.named {
		if p == port && regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`).MatchString(name) {
			return name
		}
	}
	return "port-" + strconv.Itoa(port)
}

// definition is the container as the task definition's JSON writes it.
func (r *renderer) definition(t *taskDef, c containerDef) object {
	d := object{
		"name":      c.name,
		"image":     c.image,
		"essential": !c.init,
		"logConfiguration": object{
			"logDriver": "awslogs",
			"options": object{
				"awslogs-group":         expr("aws_cloudwatch_log_group.stack.name"),
				"awslogs-region":        r.in.Target.Region,
				"awslogs-stream-prefix": label(strings.TrimPrefix(t.Workload, strings.SplitN(t.Workload, " ", 2)[0]+" ")),
			},
		},
	}
	if len(c.command) > 0 {
		d["entryPoint"] = strs(c.command)
	}
	if len(c.args) > 0 {
		d["command"] = strs(c.args)
	}
	if c.dir != "" {
		d["workingDirectory"] = c.dir
	}
	ports := append([]int{}, c.ports...)
	sort.Ints(ports)
	var mappings list
	for _, p := range ports {
		mappings = append(mappings, object{"containerPort": p, "protocol": "tcp", "name": c.portName(p)})
	}
	if len(mappings) > 0 {
		d["portMappings"] = mappings
	}
	var env list
	for _, k := range sortedKeys(c.env) {
		env = append(env, object{"name": k, "value": c.env[k]})
	}
	if len(env) > 0 {
		d["environment"] = env
	}
	var secrets list
	for _, k := range sortedKeys(c.secrets) {
		secrets = append(secrets, object{"name": k, "valueFrom": expr(`"${aws_secretsmanager_secret.stack.arn}:` + c.secrets[k] + `::"`)})
	}
	if len(secrets) > 0 {
		d["secrets"] = secrets
	}
	if h := c.health(); h != nil && !c.init {
		d["healthCheck"] = h
	}
	var mounts list
	for _, m := range c.mounts {
		mounts = append(mounts, object{"sourceVolume": m.volume, "containerPath": m.path, "readOnly": m.readOnly})
	}
	if len(mounts) > 0 {
		d["mountPoints"] = mounts
	}
	if len(c.after) > 0 {
		var deps list
		for _, a := range c.after {
			deps = append(deps, object{"containerName": a, "condition": "SUCCESS"})
		}
		d["dependsOn"] = deps
	}
	if t.pull && (r.in.RegistryHost == "" || imageHost(c.image) == r.in.RegistryHost) {
		d["repositoryCredentials"] = object{"credentialsParameter": expr("aws_secretsmanager_secret.registry.arn")}
	}
	return d
}

// imageHost is the registry an image reference names: its first part when
// that is a host (it has a dot or a port, or is localhost), else Docker
// Hub, as every container runtime reads a reference.
func imageHost(ref string) string {
	first, _, more := strings.Cut(ref, "/")
	if more && (strings.ContainsAny(first, ".:") || first == "localhost") {
		return first
	}
	return "docker.io"
}

func strs(s []string) list {
	out := list{}
	for _, x := range s {
		out = append(out, x)
	}
	return out
}
