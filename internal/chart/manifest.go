package chart

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	yaml3 "go.yaml.in/yaml/v3"
)

// object is one rendered Kubernetes object.
type object struct {
	Kind, Name  string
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
	// ServiceAccount is the Kubernetes service account the pod runs as.
	ServiceAccount string
}

// service reports whether the workload is one people or other services
// reach and keep running, as against a Job that runs once.
func (w workload) service() bool {
	return w.Kind == "Deployment" || w.Kind == "StatefulSet" || w.Kind == "DaemonSet"
}

func (w workload) String() string { return w.Kind + " " + w.Name }

type container struct {
	Name, Image string
	Ready       bool
	// EnvFrom are the Secrets whose every key becomes a variable.
	EnvFrom []string
	// Refs are the variables read from one key of a Secret.
	Refs []secretRef
	// Plain are the variables given as a value in the manifest.
	Plain map[string]string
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
		o := object{Kind: asString(m["kind"]), Name: asString(meta["name"]), Annotations: map[string]string{}, raw: m}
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
		w.ServiceAccount = asString(spec["serviceAccountName"])
		out = append(out, w)
	}
	return out
}

func itemKeys(secret map[string]any) []string {
	var keys []string
	for _, it := range asList(secret["items"]) {
		keys = append(keys, asString(asMap(it)["key"]))
	}
	return keys
}

func readContainer(c map[string]any) container {
	out := container{Name: asString(c["name"]), Image: asString(c["image"]), Ready: c["readinessProbe"] != nil, Plain: map[string]string{}}
	for _, e := range asList(c["envFrom"]) {
		if name := asString(asMap(asMap(e)["secretRef"])["name"]); name != "" {
			out.EnvFrom = append(out.EnvFrom, name)
		}
	}
	for _, e := range asList(c["env"]) {
		env := asMap(e)
		name := asString(env["name"])
		if ref := asMap(asMap(env["valueFrom"])["secretKeyRef"]); ref != nil {
			optional, _ := ref["optional"].(bool)
			out.Refs = append(out.Refs, secretRef{Env: name, Secret: asString(ref["name"]), Key: asString(ref["key"]), Optional: optional})
			continue
		}
		if v, ok := env["value"]; ok && v != nil {
			out.Plain[name] = asString(v)
		}
	}
	return out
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
