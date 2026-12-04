package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"sigs.k8s.io/yaml"
)

// The custom preset exports the same single-node MySQL and Redis workloads
// that Stacks uses for evaluation. Helm creates passwords at install time and
// keeps the existing values on upgrades. The exported files contain no keys.
func writeEnvironmentServices(dir string, p environmentPlan) error {
	root := filepath.Join(dir, "services")
	if err := os.MkdirAll(filepath.Join(root, "templates"), 0700); err != nil {
		return err
	}
	var workloads strings.Builder
	for _, svc := range []struct{ role, kind, mode string }{{"database", "mysql", p.Database}, {"cache", "redis", p.Cache}} {
		if svc.mode != "container" {
			continue
		}
		objects, err := chart.RunInCluster(p.Namespace, svc.role, svc.kind, p.Namespace, "")
		if err != nil {
			return err
		}
		fmt.Fprintf(&workloads, `{{- if ne .Release.Namespace %q }}{{ fail "Use the namespace from the environment plan." }}{{ end }}
{{- $existing := lookup "v1" "Secret" .Release.Namespace %q }}
---
apiVersion: v1
kind: Secret
metadata:
  name: %s
type: Opaque
data:
  password: {{ if $existing }}{{ required "The existing service Secret has no password." $existing.data.password | quote }}{{ else }}{{ randAlphaNum 40 | b64enc | quote }}{{ end }}
`, p.Namespace, objects.Name, objects.Name)
		for _, obj := range objects.Objects {
			b, err := yaml.Marshal(obj)
			if err != nil {
				return err
			}
			workloads.WriteString("---\n")
			workloads.Write(b)
		}
	}
	meta := p
	meta.YAML, meta.File, meta.Outline = "", "", nil
	info, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	for path, data := range map[string][]byte{"Chart.yaml": []byte("apiVersion: v2\nname: environment-services\nversion: 0.1.0\ntype: application\n"), "environment.json": info, "templates/workloads.yaml": []byte(workloads.String())} {
		if err := os.WriteFile(filepath.Join(root, path), data, 0600); err != nil {
			return err
		}
	}
	return nil
}

func readEnvironmentServices(file string, m *manifest.Manifest) *environmentPlan {
	var p environmentPlan
	data, err := os.ReadFile(filepath.Join(filepath.Dir(file), "services", "environment.json"))
	if err != nil || json.Unmarshal(data, &p) != nil || p.Preset != "custom" || p.Namespace != m.Installation || !installClusterName.MatchString(p.Namespace) {
		return nil
	}
	if (p.Database != "container" && p.Database != "off") || (p.Cache != "container" && p.Cache != "off") || (p.Database == "off" && p.Cache == "off") {
		return nil
	}
	if p.Context == "" || strings.HasPrefix(p.Context, "-") || strings.ContainsAny(p.Context, "\x00\r\n") {
		return nil
	}
	if p.Target != "" {
		infra, err := infraFromManifest(m)
		if err != nil {
			return nil
		}
		var found bool
		for _, t := range infra.Targets {
			if t.Name == p.Target {
				p.Location = t.Location
				p.Context, p.Cloud, p.Account, p.Cluster = infra.infraContext(t), t.Cloud, t.Account, infra.Cluster.Name
				found = true
				break
			}
		}
		if !found {
			return nil
		}
	}
	p.File = file
	return &p
}

// Stage only the generated chart the operator reviewed. Edited charts are
// still usable from the terminal, including custom templates or values.
func stageEnvironmentServices(dir string, p environmentPlan) (string, error) {
	if err := writeEnvironmentServices(dir, p); err != nil {
		return "", err
	}
	h := sha256.New()
	disk := filepath.Join(filepath.Dir(p.File), "services")
	expect := map[string]bool{"Chart.yaml": true, "environment.json": true, "templates/workloads.yaml": true}
	err := filepath.WalkDir(disk, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		name, err := filepath.Rel(disk, path)
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() || !expect[filepath.ToSlash(name)] {
			return errors.New("the saved chart has custom files. Review and deploy it from your terminal")
		}
		original, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		staged, err := os.ReadFile(filepath.Join(dir, "services", name))
		if err != nil || !bytes.Equal(original, staged) {
			return errors.New("the saved chart has changed. Review and deploy it from your terminal")
		}
		h.Write(staged)
		delete(expect, filepath.ToSlash(name))
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(expect) != 0 {
		return "", errors.New("the saved service chart is incomplete")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (a *localConsole) reviewOrDeployServices(w http.ResponseWriter, r *http.Request) {
	var req struct{ File, Digest string }
	if !decodeLocalBody(w, r, &req) {
		return
	}
	if !a.applyMu.TryLock() {
		refuseJSON(w, 409, "another change is in progress. Check Summary before trying again")
		return
	}
	defer a.applyMu.Unlock()
	file, _ := a.currentSetupFile()
	if file == "" || file != req.File {
		refuseJSON(w, 409, "the open environment changed. Open the intended plan and review it again")
		return
	}
	p := savedEnvironment(file)
	if p == nil || p.Preset != "custom" {
		refuseJSON(w, 409, "open a saved custom services plan")
		return
	}
	dir, err := os.MkdirTemp("", "differently-service-review-*")
	if err != nil {
		refuseJSON(w, 500, "could not prepare the generated chart")
		return
	}
	defer os.RemoveAll(dir)
	digest, err := stageEnvironmentServices(dir, *p)
	if err != nil {
		refuseJSON(w, 409, err.Error())
		return
	}
	if r.URL.Path == "/local/environment/review-services" {
		var names []string
		if p.Database == "container" {
			names = append(names, "MySQL with a 10 GiB volume (your provider may charge for storage)")
		}
		if p.Cache == "container" {
			names = append(names, "an in-memory Redis cache")
		}
		description := fmt.Sprintf("Install %s in namespace %s on %s. Helm will create the namespace if needed and wait for the services to be ready.", strings.Join(names, " and "), p.Namespace, p.Context)
		writeLocalJSON(w, map[string]string{"description": description, "digest": digest})
		return
	}
	if req.Digest != digest {
		refuseJSON(w, 409, "the service plan changed. Review the services again")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Minute)
	defer cancel()
	// Install refuses to replace a release already using this name.
	_, err = installExec(ctx, "install services", nil, "helm", "install", "environment-services", filepath.Join(dir, "services"), "--kube-context", p.Context, "--namespace", p.Namespace, "--create-namespace", "--wait", "--timeout", "5m")
	if err != nil {
		refuseJSON(w, 409, err.Error()+". Check the release in Summary before retrying.")
		return
	}
	writeLocalJSON(w, map[string]string{"release": "environment-services"})
}
