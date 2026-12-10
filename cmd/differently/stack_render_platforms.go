package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform/cloudrun"
	"github.com/different-ai/differently/internal/platform/containerapps"
	"github.com/different-ai/differently/internal/platform/ecs"
	"github.com/different-ai/differently/internal/tfrun"
)

// Each platform's Render writes what its Apply does, with the same
// renderers and inputs, read without changing anything. What only an
// earlier step makes (a security group, a certificate, a need that does
// not exist yet) takes a stand-in, and the configuration is marked so.
// The steps follow Apply's order; a test per platform checks the last
// configuration Apply plans against the render.

// helmValuesFile is the values Differently gives Helm on a cluster, in the
// render and as apply --from reads it.
const (
	helmDir         = "helm"
	helmValuesFile  = "values.yaml"
	helmRenderedOut = "manifests.yaml"
)

// Render writes, on a cluster, the needs' configuration, the values
// Differently gives Helm and the manifests Helm renders from them.
func (clusterPlatform) Render(ctx context.Context, w *stackWork, r *stackRendering) error {
	p := w.dep
	connections, standIn, err := renderConnections(ctx, w)
	if err != nil {
		return err
	}
	values, err := p.HelmValues(connections)
	if err != nil {
		return err
	}
	vb, err := yaml.Marshal(values)
	if err != nil {
		return err
	}
	manifests, err := helmTemplate(ctx, w, vb)
	if err != nil {
		return err
	}
	r.files[helmDir+"/"+helmValuesFile] = vb
	r.files[helmDir+"/"+helmRenderedOut] = manifests
	if standIn {
		r.standIns[helmDir] = true
	}

	r.step(renderStep{Do: "Create the namespace " + p.Namespace})
	if p.PullSecret != "" {
		r.step(renderStep{Do: fmt.Sprintf("Write the image pull Secret %s for %s, from registry.username and registry.password", p.PullSecret, w.stack.RegistryHost())})
	}
	if p.ServiceAccount != "" {
		r.step(renderStep{Do: "Write the service account " + p.ServiceAccount + ", which the chart's pods run as and the stack identity is federated to"})
	}
	r.snapshotStep()
	if err := r.needs(); err != nil {
		return err
	}
	if w.needs != nil && w.needs.target.Cloud == "azure" && p.ServiceAccount != "" {
		r.step(renderStep{Do: "Write the service account " + p.ServiceAccount + " again with the stack identity's client ID", When: "the needs made the stack identity in this apply"})
	}
	if w.needs != nil && w.needs.anyGateway() {
		r.step(renderStep{Do: "Run the S3 gateway of each managed bucket on Azure in namespace " + p.Namespace + ", signed in as the stack identity"})
	}
	for _, n := range p.Needs {
		if n.How == chart.Container {
			r.step(renderStep{Do: fmt.Sprintf("Run need %s as a container (%s) in namespace %s, its password generated once and kept in Secret %s-%s", n.Name, n.Type, p.Namespace, w.name, n.Name)})
		}
	}
	r.connectionSteps()
	r.step(renderStep{Do: "Write the stack's Secrets", Secrets: r.secrets(func(s string) string {
		return "Secret " + s + " in namespace " + p.Namespace
	}, nil)})
	args := "helm upgrade --install " + w.name + " " + w.stack.Release + " --namespace " + p.Namespace + " --values helm/values.yaml"
	for _, f := range w.stack.Files {
		args += " --values " + f
	}
	r.step(renderStep{Do: "Install or update the release with Helm: " + args + " --wait --timeout 15m. Helm runs the chart's migration hook and waits for it before the services change", Config: helmDir})
	r.step(renderStep{Do: "Restart the services that read a Secret, and wait for them", When: "a Secret's value changed under a running release"})
	r.retireStep()
	if wantsRecord(w.stack, w) {
		r.step(renderStep{Do: "Record in the cluster the version applied, the update feed it trusts and the rights it asks"})
	}
	if w.stack.Updates != nil {
		r.step(renderStep{Do: "Keep the stack's updater in the cluster, as the file's updates say"})
	}
	return nil
}

// helmTemplate renders the chart as helm upgrade would install it: the
// stack's name and namespace, Differently's values, then the stack's own
// values files.
func helmTemplate(ctx context.Context, w *stackWork, values []byte) ([]byte, error) {
	f, err := os.CreateTemp("", "differently-stack-values-*.yaml")
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(values); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	args := []string{"template", w.name, w.chartDir, "--namespace", w.dep.Namespace, "--values", f.Name()}
	for _, file := range w.files {
		args = append(args, "--values", file)
	}
	out, err := ecsHelmTemplate(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("helm template %s: %w", w.name, err)
	}
	return out, nil
}

// standInGroup and standInCertificate take the place of what the ECS base
// configuration makes, until it is applied.
const (
	standInGroup   = "sg-0differentlystandin"
	standInClients = "sg-0differentlyclients"
	// standInBalancerGroup is the stack's load balancer's group until its
	// configuration is applied; standInBalancer is its ARN.
	standInBalancerGroup = "sg-0differentlybalancer"
)

func standInBalancer(pl *ecsPlace, stack string) string {
	return "arn:aws:elasticloadbalancing:" + pl.target.Location + ":" + pl.target.Account + ":loadbalancer/app/differently-stand-in-" + stack + "/0"
}

func standInCertificate(pl *ecsPlace, host string) string {
	return "arn:aws:acm:" + pl.target.Location + ":" + pl.target.Account + ":certificate/differently-stand-in-" + strings.NewReplacer(".", "-", "*", "star").Replace(host)
}

// Render writes, on ECS, the base configuration, the load balancer's, the
// needs' and the services', with apply's first serving file: every service
// on what it runs now.
func (ecsPlatform) Render(ctx context.Context, w *stackWork, r *stackRendering) error {
	pl, p := w.at.ECS, w.dep
	n, err := ecsNetwork(ctx, pl)
	if err != nil {
		return err
	}
	if pl.own {
		r.step(renderStep{Do: fmt.Sprintf("Create the ECS cluster %s for the target's stacks, with Container Insights", pl.cluster), When: "the cluster is not ACTIVE"})
	}
	baseCfg := pl.config(w.name, ecs.BaseKey(w.name), "the security group and certificates")
	baseFiles, err := ecs.RenderBase(w.ecsInput(nil, n, ecsBase{}, nil), p.Hosts)
	if err != nil {
		return err
	}
	baseDir := r.config(baseCfg.Key, baseFiles, false)
	r.step(renderStep{Do: "Apply the stack's security group, which its needs let in, and a certificate per host", Config: baseDir})
	lbCfg := pl.loadBalancerConfig(w.name)
	lbIn := w.ecsInput(nil, n, ecsBase{}, nil)
	ownBalancer := ecs.HasLoadBalancer(lbIn, p.Hosts)
	var lbFiles map[string][]byte
	if ownBalancer {
		if lbFiles, err = ecs.RenderLoadBalancer(lbIn, p.Hosts); err != nil {
			return err
		}
		lbDir := r.config(lbCfg.Key, lbFiles, false)
		r.step(renderStep{Do: "Apply the stack's load balancer, with no listener: it answers nothing until the services' configuration adds its listeners. Its load_balancer output is the address each host's DNS record points at", Config: lbDir})
	}
	if len(p.Hosts) > 0 {
		r.step(renderStep{Do: "Wait until each host's certificate is issued: its DNS validation record, in the base configuration's certificates output, must be in place"})
	}
	out, err := ecsTerraform.Outputs(ctx, baseCfg, baseFiles)
	if err != nil {
		return err
	}
	base, err := readBase(out)
	if err != nil {
		return err
	}
	standIn := false
	if base.SecurityGroup == "" {
		base.SecurityGroup, standIn = standInGroup, true
	}
	if base.Certificates == nil {
		base.Certificates = map[string]struct {
			ARN        string                               `json:"arn"`
			Validation []struct{ Name, Type, Value string } `json:"validation"`
		}{}
	}
	for _, h := range p.Hosts {
		if c := base.Certificates[h]; c.ARN == "" {
			c.ARN, standIn = standInCertificate(pl, h), true
			base.Certificates[h] = c
		}
	}
	var lb ecs.LoadBalancer
	if ownBalancer {
		out, err := ecsTerraform.Outputs(ctx, lbCfg, lbFiles)
		if err != nil {
			return err
		}
		if lb, err = readLoadBalancer(out); err != nil {
			return err
		}
		if lb.ARN == "" || lb.SecurityGroup == "" {
			lb.ARN, lb.SecurityGroup, standIn = standInBalancer(pl, w.name), standInBalancerGroup, true
		}
	}
	r.snapshotStep()
	if err := r.needs(); err != nil {
		return err
	}
	r.connectionSteps()

	connections, standInValues, err := renderConnections(ctx, w)
	if err != nil {
		return err
	}
	form, _, err := w.ecsRender(ctx, connections)
	if err != nil {
		return err
	}
	taken, err := pl.takenPriorities(ctx, w.name)
	if err != nil {
		return err
	}
	in := w.ecsInput(form, n, base, taken)
	in.LoadBalancer = lb
	if in.Images, err = w.ecsImages(form); err != nil {
		return err
	}
	// The group the needs make for the stack, which its databases let in:
	// read from the needs' state, or a stand-in until apply makes it.
	if group, ok, err := w.needs.stackClients(ctx); err != nil {
		in.Network.ClientsSecurityGroup, standIn = standInClients, true
	} else if ok {
		in.Network.ClientsSecurityGroup = group
	}
	if id, ok, err := w.needs.stackIdentity(); err != nil {
		return err
	} else if ok {
		in.TaskRole = id.Name
	}
	files, t, err := ecs.Render(in)
	if err != nil {
		return err
	}
	last, err := pl.release(ctx, w.name)
	if err != nil {
		return err
	}
	current := map[string]string{}
	if last != nil {
		current = last.Serving
	}
	files[ecsServingFile] = servingFile(keep(current, t))
	cfg := pl.config(w.name, ecs.StateKey(w.name), "the services")
	dir := r.config(cfg.Key, files, standIn || standInValues)

	r.step(renderStep{Do: "Apply the services' configuration with every service and schedule on the task definition it runs now: the new task definitions are registered beside them", Config: dir})
	store := pl.secretName(w.name)
	r.step(renderStep{Do: "Write the stack's Secrets as one Secrets Manager secret, each key named SECRET/KEY", Secrets: r.secrets(func(string) string {
		return "Secrets Manager secret " + store
	}, nil), When: "a value or the record of generated keys changed"})
	if p.PullSecret != "" {
		r.step(renderStep{Do: "Write the registry sign-in to Secrets Manager secret " + store + "/registry, from registry.username and registry.password"})
	}
	if t.Migration != nil {
		r.step(renderStep{Do: fmt.Sprintf("Run the migration once as a task of task definition %s and wait for it to stop; a failure leaves the version before serving", t.Migration.Key),
			Vars: map[string]string{"task definition": "the services configuration's task_definitions output, key " + t.Migration.Key}})
	}
	serving := map[string]string{}
	for _, s := range t.Services {
		serving[s.Key] = "task_definitions." + s.Task.Key
	}
	for _, s := range t.Schedules {
		serving[s.Key] = "task_definitions." + s.Task.Key
	}
	r.step(renderStep{Do: "Apply the services' configuration again with every service and schedule on its new task definition", Config: dir,
		Vars: map[string]string{ecsServingFile: "serving, from the task_definitions output: " + servingWordsOf(serving)}})
	r.step(renderStep{Do: "Restart each service whose task definition stayed the same, so it reads the secret's new values", When: "the secret's values changed"})
	r.step(renderStep{Do: "Wait until every service's deployment completes"})
	r.step(renderStep{Do: fmt.Sprintf("Record version %s, the values and the task definitions serving in s3://%s/stacks/%s/%s", w.chartVersion, pl.bucket(), w.name, ecsReleaseKey)})
	if !ownBalancer {
		// A load balancer of the stack's own that nothing is on any more.
		out, err := stateOutputs(ctx, lbCfg, ecsTerraform.Outputs)
		if err != nil {
			return err
		}
		if out["load_balancer"] != nil {
			if lbFiles, err = ecs.RenderLoadBalancer(lbIn, nil); err != nil {
				return err
			}
			r.step(renderStep{Do: "Apply the load balancer's configuration, which holds nothing now: the stack's load balancer goes, since no listener of the stack is on it any more", Config: r.config(lbCfg.Key, lbFiles, false)})
		}
	}
	r.retireStep()
	return nil
}

func servingWordsOf(serving map[string]string) string {
	var out []string
	for _, k := range sortedKeysOf(serving) {
		out = append(out, k+" = "+serving[k])
	}
	return strings.Join(out, ", ")
}

// Render writes, on Cloud Run, the needs' configuration and the stack's,
// with each secret at the version recorded: apply writes new versions of
// the secrets whose values changed, and the configuration names those.
func (cloudRunPlatform) Render(ctx context.Context, w *stackWork, r *stackRendering) error {
	c := w.at.Cloud
	record, err := readCloudRunRecord(ctx, w.at)
	if err != nil {
		return err
	}
	r.snapshotStep()
	if err := r.needs(); err != nil {
		return err
	}
	r.connectionSteps()
	connections, standIn, err := renderConnections(ctx, w)
	if err != nil {
		return err
	}
	// Every key the record names that the description no longer reads
	// keeps its secret: the steps take no key away.
	recipe, _, _, err := cloudRunRecipe(ctx, w, connections, record, cloudRunKeep(w, record, nil, nil))
	if err != nil {
		return err
	}
	cfg, err := cloudRunConfig(w)
	if err != nil {
		return err
	}
	backend, err := tfrun.Backend(cfg)
	if err != nil {
		return err
	}
	dir := r.config(cfg.Key, map[string][]byte{tfrun.MainFile: recipe.Main, tfrun.BackendFile: backend}, standIn)
	r.step(renderStep{Do: "Turn on the Google Cloud APIs the stack uses in project " + c.Target.Account + ": " + strings.Join(recipe.APIs, ", ")})
	r.step(renderStep{Do: "Apply the stack's secrets and who may read them", Config: dir, Targets: recipe.SecretTargets})
	r.step(renderStep{Do: "Write each key of the stack's Secrets as a new version of its Secret Manager secret, when it differs from the latest", Secrets: r.secrets(func(string) string {
		return "Secret Manager, project " + c.Target.Account + ", one secret per key"
	}, func(s, k string) string { return cloudrun.SecretID(w.name, s, k) })})
	if w.stack.Registry != nil {
		r.step(renderStep{Do: "Write the registry password from registry.password as a new version of Secret Manager secret " + cloudrun.RegistrySecret(w.name), When: "it changed"})
	}
	r.step(renderStep{Do: "Record the version of each secret the services read in " + c.record(w.name)})
	r.step(renderStep{Do: "Apply everything but the services, with each secret at the version just written: the jobs, schedules, storage and load balancer", Config: dir, Targets: recipe.ResourceTargets,
		Vars: map[string]string{"secret versions": "the versions written in the step before"}})
	for _, j := range recipe.Jobs {
		if j.Migration {
			r.step(renderStep{Do: fmt.Sprintf("Run the migration, Cloud Run job %s, and wait for it; a failure leaves the services on the version before", j.Name)})
		}
	}
	r.step(renderStep{Do: "Apply the services, and wait until each is ready", Config: dir})
	r.step(renderStep{Do: "Record the values the release was given in " + c.record(w.name)})
	r.retireStep()
	return nil
}

// Render writes, on Container Apps, the target's environment when apply
// makes it, the needs' configuration and the stack's: as the rollout first
// applies it, with traffic held on the revisions serving now and each Key
// Vault reference at the version the vault holds now.
func (containerAppsPlatform) Render(ctx context.Context, w *stackWork, r *stackRendering) error {
	f, err := caFoundOf(w.at)
	if err != nil {
		return err
	}
	dep := w.dep
	rec, err := f.record(ctx)
	if err != nil {
		return err
	}
	r.snapshotStep()
	if err := r.needs(); err != nil {
		return err
	}
	r.connectionSteps()
	r.step(renderStep{Do: "Register the resource providers Container Apps uses on subscription " + f.target.Account})

	// The environment, when apply makes it.
	if !f.env.Existing {
		envPart := needs.Part{Name: containerapps.EnvironmentPart, Shared: true}
		outputs, err := f.engine.PartOutputs(ctx, f.req, envPart)
		if err != nil {
			return err
		}
		var env struct {
			ID string `json:"id"`
		}
		if raw, ok := outputs["environment"]; !ok || json.Unmarshal(raw, &env) != nil || env.ID == "" {
			subnet, err := caSubnetOf(ctx, f.target, f.file)
			if err != nil {
				return err
			}
			if envPart.Main, err = containerapps.RenderEnvironment(containerapps.EnvironmentSpec{Installation: f.req.Installation, Target: f.spec(), Subnet: subnet}); err != nil {
				return err
			}
			files, err := f.engine.PartFiles(f.req, envPart)
			if err != nil {
				return err
			}
			dir := r.config("shared/"+containerapps.EnvironmentPart+".tfstate", files, false)
			r.step(renderStep{Do: fmt.Sprintf("Apply the Container Apps environment %s, which the target's stacks share", f.env.Name), Config: dir, When: "the target has none yet"})
		} else {
			f.envID = env.ID
		}
	}

	connections, standIn, err := renderConnections(ctx, w)
	if err != nil {
		return err
	}
	gateways := w.needs.plannedGateways()
	for role, g := range gateways {
		connections[role] = gatewayConnection(g, caGatewayEndpoint(g), "")
	}
	identity, made, err := identityFor(ctx, w)
	if err != nil {
		return err
	}
	if !made {
		standIn = true
	}
	values, err := dep.HelmValues(connections)
	if err != nil {
		return err
	}
	form, err := caRender(ctx, w, values)
	if err != nil {
		return err
	}
	outputs, err := f.engine.PartOutputs(ctx, f.req, f.part(nil))
	if err != nil {
		return err
	}
	probe, err := containerapps.Translate(f.caSpec(w, form, identity, nil, nil))
	if err != nil {
		return err
	}
	hosts := f.caHosts(ctx, probe.Routes, outputs)
	hold := map[string]string{}
	if rec != nil {
		for name, a := range rec.Apps {
			if a.Ingress && a.Revision != "" {
				hold[name] = a.Revision
			}
		}
	}
	versions := map[string]string{}
	for _, v := range probe.VaultSecrets {
		if rec == nil {
			standIn = true
			break
		}
		version, err := f.secretVersion(ctx, probe.Vault, v.Name)
		if err != nil {
			if caNotFound(err) {
				standIn = true
				continue
			}
			return err
		}
		versions[v.Name] = version
	}
	s := f.caSpec(w, form, identity, hosts, hold)
	s.SecretVersions = versions
	recipe, err := containerapps.Translate(s)
	if err != nil {
		return err
	}
	files, err := f.engine.PartFiles(f.req, f.part(recipe.Main))
	if err != nil {
		return err
	}
	dir := r.config("stacks/"+w.name+"/"+containerAppsPart+".tfstate", files, standIn)

	r.step(renderStep{Do: "Apply key vault " + recipe.Vault + " and who may use it, before any value is written", Config: dir, Targets: recipe.VaultTargets})
	r.step(renderStep{Do: "Write each key of the stack's Secrets to key vault " + recipe.Vault + ", when it differs", Secrets: r.secrets(func(string) string {
		return "key vault " + recipe.Vault + ", one secret per key"
	}, func(s, k string) string { return containerapps.SecretName(s, k) })})
	if len(gateways) > 0 {
		r.step(renderStep{Do: "Make each S3 gateway's key, generated once and kept in key vault " + recipe.Vault})
	}
	if dep.PullSecret != "" && w.stack.Registry != nil {
		r.step(renderStep{Do: "Write the registry password from registry.password to key vault secret " + containerapps.RegistrySecret, When: "it changed"})
	}
	r.step(renderStep{Do: "Pin every Key Vault reference to the version the vault holds now", Vars: map[string]string{"secret versions": "read from key vault " + recipe.Vault}})
	if v := recipe.Volume; v != nil {
		r.step(renderStep{Do: "Apply file share " + v.Share + " and its backups, then mount it on the environment as " + v.Storage, Config: dir,
			Targets: recipe.ResourceTargets[:len(recipe.VaultTargets)+volumeTargets(recipe)]})
	}
	r.step(renderStep{Do: "Apply everything but the apps: the migration's job with the new image, the schedules", Config: dir, Targets: recipe.ResourceTargets})
	if m := recipe.Migration; m != nil {
		r.step(renderStep{Do: "Run the migration, job " + m.Name + ", and wait for it; a failure leaves the apps on the revisions serving"})
	}
	r.step(renderStep{Do: "Apply the apps and jobs, with traffic held on the revisions serving now", Config: dir})
	r.step(renderStep{Do: "Restart each app whose revision stayed the same, so it reads the new secrets", When: "a Secret's value changed"})
	r.step(renderStep{Do: "Wait until each app's new revision is healthy"})
	r.step(renderStep{Do: "Apply again with the traffic moved to the new revisions", Config: dir, Vars: map[string]string{"hold": "none: traffic goes to the latest revisions"}})
	r.step(renderStep{Do: "Bind each managed certificate made to its host", Config: dir, When: "a host's DNS records are in place and its certificate was made"})
	r.step(renderStep{Do: "Deactivate the revisions that served before; they are kept for a rollback"})
	r.step(renderStep{Do: "Record the version, the revisions and the route configurations beside the stack's state"})
	r.retireStep()
	return nil
}
