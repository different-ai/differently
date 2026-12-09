package chart

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	yaml3 "go.yaml.in/yaml/v3"
)

// object is one rendered Kubernetes object.
type object struct {
	Kind, Name string
	// APIVersion is as written: v1, apps/v1, cert-manager.io/v1.
	APIVersion  string
	Annotations map[string]string
	raw         map[string]any
}

// workload is an object that runs pods.
type workload struct {
	Kind, Name string
	// Hook is the helm.sh/hook annotation: "" for an ordinary resource.
	Hook, HookDelete string
	Containers, Init []container
	// Volumes are the Secrets mounted as files: name to the keys mounted,
	// nil meaning every key.
	Volumes map[string][]string
	// PullSecrets are the image pull Secrets the pod names.
	PullSecrets []string

	// What the portable form reads beyond the contract's items.
	//
	// Labels are the pod's labels, which a Service selects.
	Labels map[string]string
	// Replicas is spec.replicas, nil when the chart leaves it out.
	Replicas *int
	// Schedule is a CronJob's, and TimeZone the zone it is read in, ""
	// for the cluster's own (UTC on every managed one).
	Schedule, TimeZone string
	// Suspended says a CronJob is suspended: its schedule starts nothing.
	Suspended bool
	// Concurrency is a CronJob's concurrencyPolicy when it is Forbid or
	// Replace, "" for Allow, which Kubernetes takes when none is said.
	Concurrency string
	// Recreate says a Deployment's strategy is Recreate: its pods stop
	// before the new ones start.
	Recreate bool
	// Identity is the pod's serviceAccountName.
	Identity string
	// PodVolumes are every volume of the pod, in order.
	PodVolumes []podVolume
	// Host names the node's namespaces the pod shares: hostNetwork, hostPID,
	// hostIPC.
	Host []string
}

// podVolume is one volume of a pod.
type podVolume struct {
	Name string
	// Kind is the volume's source: secret, configMap,
	// persistentVolumeClaim, emptyDir, hostPath, projected, or another
	// source's own name.
	Kind string
	// Ref is the Secret, ConfigMap or claim it names, or the node's path.
	Ref string
	// Token says a projected volume carries a service account token.
	Token bool
	// Sources are a projected volume's Secrets and ConfigMaps, as
	// "secret NAME" and "configMap NAME".
	Sources []string
	// Items are the keys a Secret or ConfigMap volume picks and the file
	// each becomes; none means every key, each a file of its own name.
	Items []volumeItem
}

// volumeItem is one key of a Secret or ConfigMap volume and its file.
type volumeItem struct{ Key, Path string }

// service reports whether the workload is one people or other services
// reach and keep running, as against a Job that runs once.
func (w workload) service() bool {
	return w.Kind == "Deployment" || w.Kind == "StatefulSet" || w.Kind == "DaemonSet"
}

func (w workload) String() string { return w.Kind + " " + w.Name }

type container struct {
	Name, Image string
	Ready       bool
	// EnvFrom are the Secrets whose every key becomes a variable, and
	// Prefix what each envFrom entry puts before the names, by "Secret
	// NAME" or "ConfigMap NAME".
	EnvFrom []string
	Prefix  map[string]string
	// WorkingDir is the directory the container starts in, "" for the
	// image's own.
	WorkingDir string
	// Refs are the variables read from one key of a Secret.
	Refs []secretRef
	// Plain are the variables given as a value in the manifest.
	Plain map[string]string

	// What the portable form reads beyond the contract's items.
	//
	// Env is every variable in the order written.
	Env []envVar
	// ConfigFrom are the ConfigMaps whose every key becomes a variable.
	ConfigFrom []string
	Command    []string
	Args       []string
	Ports      []containerPort
	// Probes are "readiness http /ready on http" and the like.
	Probes []string
	// Checks are the same probes, read field by field.
	Checks []probe
	// CPU and Memory are the requests, which are the limits when the chart
	// gives a limit alone; CPULimit and MemoryLimit are the limits.
	CPU, Memory           string
	CPULimit, MemoryLimit string
	Mounts                []mount
	// Privileged says the container asks for the node's privileges.
	Privileged bool
	// Sidecar says an init container keeps running beside the others
	// (restartPolicy: Always) instead of running to its end before them.
	Sidecar bool
}

// envVar is one variable of a container. Exactly one of its sources is set,
// or none for a variable given an empty value.
type envVar struct {
	Name, Value       string
	Secret, ConfigMap string
	Key               string
	// Field is a fieldRef or resourceFieldRef: the pod's own fields.
	Field string
}

type containerPort struct {
	Name string
	Port int
}

// probe is one of a container's probes, with Kubernetes's defaults for
// what the chart leaves out.
type probe struct {
	Kind, How, Path, Port, Scheme string
	Command                       []string
	InitialDelay, Period          int
	Timeout, Failures             int
}

type mount struct {
	Volume, Path string
	// SubPath mounts one file or folder of the volume at Path.
	SubPath string
}

type secretRef struct {
	Env, Secret, Key string
	Optional         bool
}

// parseManifests reads what `helm template` prints.
func parseManifests(b []byte) ([]object, error) {
	var out []object
	dec := yaml3.NewDecoder(bytes.NewReader(b))
	for {
		var m map[string]any
		err := dec.Decode(&m)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("the rendered chart is not valid YAML: %w", err)
		}
		if len(m) == 0 {
			continue
		}
		meta := asMap(m["metadata"])
		o := object{Kind: asString(m["kind"]), Name: asString(meta["name"]), APIVersion: asString(m["apiVersion"]), Annotations: map[string]string{}, raw: m}
		for k, v := range asMap(meta["annotations"]) {
			o.Annotations[k] = asString(v)
		}
		out = append(out, o)
	}
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func asString(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

// podSpec finds the pod template in the kinds that have one.
func podSpec(o object) map[string]any {
	spec := asMap(o.raw["spec"])
	switch o.Kind {
	case "Pod":
		return spec
	case "CronJob":
		return asMap(asMap(asMap(asMap(spec["jobTemplate"])["spec"])["template"])["spec"])
	case "Deployment", "StatefulSet", "DaemonSet", "Job", "ReplicaSet":
		return asMap(asMap(spec["template"])["spec"])
	}
	return nil
}

func workloads(objects []object) []workload {
	var out []workload
	for _, o := range objects {
		spec := podSpec(o)
		if spec == nil {
			continue
		}
		w := workload{Kind: o.Kind, Name: o.Name, Hook: o.Annotations["helm.sh/hook"], HookDelete: o.Annotations["helm.sh/hook-delete-policy"], Volumes: map[string][]string{}}
		for _, c := range asList(spec["containers"]) {
			w.Containers = append(w.Containers, readContainer(asMap(c)))
		}
		for _, c := range asList(spec["initContainers"]) {
			w.Init = append(w.Init, readContainer(asMap(c)))
		}
		for _, v := range asList(spec["volumes"]) {
			vol := asMap(v)
			if s := asMap(vol["secret"]); s != nil {
				w.Volumes[asString(s["secretName"])] = itemKeys(s)
			}
			for _, src := range asList(asMap(vol["projected"])["sources"]) {
				if s := asMap(asMap(src)["secret"]); s != nil {
					w.Volumes[asString(s["name"])] = itemKeys(s)
				}
			}
		}
		for _, p := range asList(spec["imagePullSecrets"]) {
			if name := asString(asMap(p)["name"]); name != "" {
				w.PullSecrets = append(w.PullSecrets, name)
			}
		}
		w.readPod(o, spec)
		out = append(out, w)
	}
	return out
}

// readPod reads what the portable form needs of a pod and its owner.
func (w *workload) readPod(o object, spec map[string]any) {
	top := asMap(o.raw["spec"])
	switch o.Kind {
	case "Deployment", "StatefulSet", "ReplicaSet":
		if n, ok := asInt(top["replicas"]); ok {
			w.Replicas = &n
		}
		w.Recreate = o.Kind == "Deployment" && asString(asMap(top["strategy"])["type"]) == "Recreate"
	case "CronJob":
		w.Schedule = asString(top["schedule"])
		w.TimeZone = asString(top["timeZone"])
		w.Suspended, _ = top["suspend"].(bool)
		if policy := asString(top["concurrencyPolicy"]); policy == "Forbid" || policy == "Replace" {
			w.Concurrency = policy
		}
	}
	template := asMap(top["template"])
	if o.Kind == "CronJob" {
		template = asMap(asMap(asMap(top["jobTemplate"])["spec"])["template"])
	}
	w.Labels = map[string]string{}
	for k, v := range asMap(asMap(template["metadata"])["labels"]) {
		w.Labels[k] = asString(v)
	}
	if o.Kind == "Pod" {
		for k, v := range asMap(asMap(o.raw["metadata"])["labels"]) {
			w.Labels[k] = asString(v)
		}
	}
	w.Identity = asString(spec["serviceAccountName"])
	for _, h := range []string{"hostNetwork", "hostPID", "hostIPC"} {
		if on, _ := spec[h].(bool); on {
			w.Host = append(w.Host, h)
		}
	}
	for _, v := range asList(spec["volumes"]) {
		vol := asMap(v)
		pv := podVolume{Name: asString(vol["name"])}
		for k, src := range vol {
			if k == "name" {
				continue
			}
			pv.Kind = k
			m := asMap(src)
			switch k {
			case "secret":
				pv.Ref, pv.Items = asString(m["secretName"]), volumeItems(m)
			case "configMap":
				pv.Ref, pv.Items = asString(m["name"]), volumeItems(m)
			case "persistentVolumeClaim":
				pv.Ref = asString(m["claimName"])
			case "hostPath":
				pv.Ref = asString(m["path"])
			case "projected":
				for _, s := range asList(m["sources"]) {
					sm := asMap(s)
					switch {
					case sm["serviceAccountToken"] != nil:
						pv.Token = true
					case sm["secret"] != nil:
						pv.Sources = append(pv.Sources, "secret "+asString(asMap(sm["secret"])["name"]))
					case sm["configMap"] != nil:
						pv.Sources = append(pv.Sources, "configMap "+asString(asMap(sm["configMap"])["name"]))
					case sm["downwardAPI"] != nil:
						pv.Sources = append(pv.Sources, "downwardAPI")
					}
				}
			}
		}
		w.PodVolumes = append(w.PodVolumes, pv)
	}
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	}
	return 0, false
}

func asStrings(v any) []string {
	var out []string
	for _, x := range asList(v) {
		out = append(out, asString(x))
	}
	return out
}

func volumeItems(source map[string]any) []volumeItem {
	var items []volumeItem
	for _, it := range asList(source["items"]) {
		im := asMap(it)
		items = append(items, volumeItem{Key: asString(im["key"]), Path: asString(im["path"])})
	}
	return items
}

func itemKeys(secret map[string]any) []string {
	var keys []string
	for _, it := range asList(secret["items"]) {
		keys = append(keys, asString(asMap(it)["key"]))
	}
	return keys
}

func readContainer(c map[string]any) container {
	out := container{Name: asString(c["name"]), Image: asString(c["image"]), Ready: c["readinessProbe"] != nil, Plain: map[string]string{},
		Sidecar: asString(c["restartPolicy"]) == "Always"}
	out.WorkingDir = asString(c["workingDir"])
	for _, e := range asList(c["envFrom"]) {
		prefix := asString(asMap(e)["prefix"])
		from := func(kind, name string) {
			if prefix != "" {
				if out.Prefix == nil {
					out.Prefix = map[string]string{}
				}
				out.Prefix[kind+" "+name] = prefix
			}
		}
		if name := asString(asMap(asMap(e)["secretRef"])["name"]); name != "" {
			out.EnvFrom = append(out.EnvFrom, name)
			from("Secret", name)
		}
		if name := asString(asMap(asMap(e)["configMapRef"])["name"]); name != "" {
			out.ConfigFrom = append(out.ConfigFrom, name)
			from("ConfigMap", name)
		}
	}
	for _, e := range asList(c["env"]) {
		env := asMap(e)
		name := asString(env["name"])
		from := asMap(env["valueFrom"])
		if ref := asMap(from["secretKeyRef"]); ref != nil {
			optional, _ := ref["optional"].(bool)
			out.Refs = append(out.Refs, secretRef{Env: name, Secret: asString(ref["name"]), Key: asString(ref["key"]), Optional: optional})
			out.Env = append(out.Env, envVar{Name: name, Secret: asString(ref["name"]), Key: asString(ref["key"])})
			continue
		}
		switch {
		case from["configMapKeyRef"] != nil:
			ref := asMap(from["configMapKeyRef"])
			out.Env = append(out.Env, envVar{Name: name, ConfigMap: asString(ref["name"]), Key: asString(ref["key"])})
			continue
		case from["fieldRef"] != nil:
			out.Env = append(out.Env, envVar{Name: name, Field: asString(asMap(from["fieldRef"])["fieldPath"])})
			continue
		case from["resourceFieldRef"] != nil:
			out.Env = append(out.Env, envVar{Name: name, Field: asString(asMap(from["resourceFieldRef"])["resource"])})
			continue
		}
		if v, ok := env["value"]; ok && v != nil {
			out.Plain[name] = asString(v)
		}
		out.Env = append(out.Env, envVar{Name: name, Value: asString(env["value"])})
	}
	out.Command, out.Args = asStrings(c["command"]), asStrings(c["args"])
	for _, p := range asList(c["ports"]) {
		port := asMap(p)
		n, _ := asInt(port["containerPort"])
		out.Ports = append(out.Ports, containerPort{Name: asString(port["name"]), Port: n})
	}
	for _, kind := range []string{"readiness", "liveness", "startup"} {
		if p := asMap(c[kind+"Probe"]); p != nil {
			out.Probes = append(out.Probes, kind+" "+probeWords(p))
			out.Checks = append(out.Checks, readProbe(kind, p))
		}
	}
	requests := asMap(asMap(c["resources"])["requests"])
	limits := asMap(asMap(c["resources"])["limits"])
	out.CPULimit, out.MemoryLimit = asString(limits["cpu"]), asString(limits["memory"])
	// A container that gives a limit and no request asks for the limit:
	// Kubernetes takes it so, and a platform that sizes by the request
	// must not give such a container its smallest size.
	out.CPU, out.Memory = cmp.Or(asString(requests["cpu"]), out.CPULimit), cmp.Or(asString(requests["memory"]), out.MemoryLimit)
	for _, m := range asList(c["volumeMounts"]) {
		mm := asMap(m)
		out.Mounts = append(out.Mounts, mount{Volume: asString(mm["name"]), Path: asString(mm["mountPath"]), SubPath: asString(mm["subPath"])})
	}
	out.Privileged, _ = asMap(c["securityContext"])["privileged"].(bool)
	return out
}

// readProbe reads a probe field by field. How is http, tcp, grpc, exec or
// "" for a kind Differently does not know.
func readProbe(kind string, p map[string]any) probe {
	out := probe{Kind: kind, InitialDelay: 0, Period: 10, Timeout: 1, Failures: 3}
	for field, into := range map[string]*int{"initialDelaySeconds": &out.InitialDelay, "periodSeconds": &out.Period, "timeoutSeconds": &out.Timeout, "failureThreshold": &out.Failures} {
		if n, ok := asInt(p[field]); ok {
			*into = n
		}
	}
	switch {
	case p["httpGet"] != nil:
		h := asMap(p["httpGet"])
		out.How, out.Path, out.Port, out.Scheme = "http", asString(h["path"]), asString(h["port"]), strings.ToUpper(asString(h["scheme"]))
		if out.Path == "" {
			out.Path = "/"
		}
		if out.Scheme == "" {
			out.Scheme = "HTTP"
		}
	case p["tcpSocket"] != nil:
		out.How, out.Port = "tcp", asString(asMap(p["tcpSocket"])["port"])
	case p["grpc"] != nil:
		out.How, out.Port = "grpc", asString(asMap(p["grpc"])["port"])
	case p["exec"] != nil:
		out.How, out.Command = "exec", asStrings(asMap(p["exec"])["command"])
	}
	return out
}

// probeWords says how a probe asks: "http /ready on http", "tcp on 5432",
// "exec", "grpc on 9000".
func probeWords(p map[string]any) string {
	switch {
	case p["httpGet"] != nil:
		h := asMap(p["httpGet"])
		return fmt.Sprintf("http %s on %s", asString(h["path"]), asString(h["port"]))
	case p["tcpSocket"] != nil:
		return "tcp on " + asString(asMap(p["tcpSocket"])["port"])
	case p["grpc"] != nil:
		return "grpc on " + asString(asMap(p["grpc"])["port"])
	case p["exec"] != nil:
		return "exec"
	}
	return "of no kind Differently knows"
}

// all returns the containers and init containers together.
func (w workload) all() []container {
	return append(append([]container{}, w.Init...), w.Containers...)
}

// reads reports whether any container of the workload can read the key of
// the named Secret.
func (w workload) reads(secret, key string) bool {
	if keys, ok := w.Volumes[secret]; ok && (keys == nil || contains(keys, key)) {
		return true
	}
	for _, c := range w.all() {
		if contains(c.EnvFrom, secret) {
			return true
		}
		for _, r := range c.Refs {
			if r.Secret == secret && r.Key == key {
				return true
			}
		}
	}
	return false
}

// names reports whether the workload asks for that one key by name, in a
// variable or a mounted file, as against being handed the whole Secret.
func (w workload) names(secret, key string) bool {
	if keys, ok := w.Volumes[secret]; ok && contains(keys, key) {
		return true
	}
	for _, c := range w.all() {
		for _, r := range c.Refs {
			if r.Secret == secret && r.Key == key {
				return true
			}
		}
	}
	return false
}

// secrets returns every Secret name the workload reads, pull Secrets
// excepted.
func (w workload) secrets() []string {
	seen := map[string]bool{}
	for name := range w.Volumes {
		seen[name] = true
	}
	for _, c := range w.all() {
		for _, name := range c.EnvFrom {
			seen[name] = true
		}
		for _, r := range c.Refs {
			seen[r.Secret] = true
		}
	}
	return sortedKeys(seen)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// secretKeys returns the keys of a rendered Secret object.
func secretKeys(o object) []string {
	seen := map[string]bool{}
	for k := range asMap(o.raw["data"]) {
		seen[k] = true
	}
	for k := range asMap(o.raw["stringData"]) {
		seen[k] = true
	}
	return sortedKeys(seen)
}

// The tags that name whatever was built last, so the same chart version can
// start different code on different days.
var movingTags = map[string]bool{"latest": true, "main": true, "master": true, "edge": true, "nightly": true, "dev": true, "develop": true, "canary": true, "stable": true, "head": true}

// pin says how an image reference is fixed: "digest", "tag", or "" with the
// reason it is not.
func pin(image string) (how, problem string) {
	if image == "" {
		return "", "names no image"
	}
	if strings.Contains(image, "@sha256:") {
		return "digest", ""
	}
	name := image[strings.LastIndex(image, "/")+1:]
	_, tag, ok := strings.Cut(name, ":")
	switch {
	case !ok || tag == "":
		return "", "has no tag, which means latest"
	case movingTags[strings.ToLower(tag)]:
		return "", "uses the tag " + tag + ", which moves"
	}
	return "tag", ""
}

// The images of the databases and caches a chart most often bundles.
var bundledImages = []struct{ match, what string }{
	{"mysql", "MySQL"}, {"mariadb", "MariaDB"}, {"postgres", "PostgreSQL"}, {"redis", "Redis"}, {"valkey", "Valkey"}, {"mongo", "MongoDB"},
}

// bundledKind says which database or cache an image is, "" when it is none.
// Only the image's own name counts: an application called acme/mysql-proxy
// is not one, but nobody is hurt by being asked about it.
func bundledKind(image string) string {
	name := image[strings.LastIndex(image, "/")+1:]
	name, _, _ = strings.Cut(name, "@")
	name, _, _ = strings.Cut(name, ":")
	for _, b := range bundledImages {
		if name == b.match || strings.HasPrefix(name, b.match+"-") || strings.HasSuffix(name, "-"+b.match) {
			return b.what
		}
	}
	return ""
}

func names(ws []workload) []string {
	out := make([]string, 0, len(ws))
	for _, w := range ws {
		out = append(out, w.String())
	}
	sort.Strings(out)
	return out
}
