package ecs

import (
	"fmt"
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
	ports   []int
	named   map[string]int
	env     map[string]string
	secrets map[string]string // variable → "SECRET/KEY"
	checks  []chart.PortableProbe
	mounts  []chart.PortableMount
	// connect are the Service Connect names on its ports.
	connect []connectName
	// public says a load balancer sends to it.
	public bool
	// after are the init containers that must end well before it starts.
	after []string
}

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
		c := containerDef{name: pc.Name, init: init, image: pc.Image, command: pc.Command, args: pc.Args, ports: pc.Ports,
			named: pc.NamedPorts, env: map[string]string{}, secrets: map[string]string{}, checks: pc.Checks, mounts: pc.Mounts}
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
					c.secrets[k] = secretKey(name, k)
					delete(c.env, k)
					delete(defined, k)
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
			switch {
			case strings.HasPrefix(m.Source, "PersistentVolumeClaim "):
				if !contains(t.volumes, "data") {
					t.volumes = append(t.volumes, "data")
				}
			case m.Source == "emptyDir":
				if !contains(t.volumes, "scratch-"+m.Volume) {
					t.volumes = append(t.volumes, "scratch-"+m.Volume)
				}
			default:
				problems = append(problems, fmt.Sprintf("container %s mounts %s at %s, which ECS does not take", pc.Name, m.Source, m.Path))
			}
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
		volume := "data"
		if m.Source == "emptyDir" {
			volume = "scratch-" + m.Volume
		}
		mounts = append(mounts, object{"sourceVolume": volume, "containerPath": m.Path, "readOnly": false})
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
	if t.pull {
		d["repositoryCredentials"] = object{"credentialsParameter": expr("aws_secretsmanager_secret.registry.arn")}
	}
	return d
}

func strs(s []string) list {
	out := list{}
	for _, x := range s {
		out = append(out, x)
	}
	return out
}
