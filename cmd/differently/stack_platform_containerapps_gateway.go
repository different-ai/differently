package main

import (
	"context"
	"fmt"
	"strconv"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/containerapps"
)

// On Container Apps a managed bucket's S3 gateway (needs.Gateway) is one
// more app of the stack. Differently adds it to the chart's portable form
// as a Deployment and a Service, so the translation gives it what every
// app gets: internal ingress that takes plain HTTP inside the environment,
// the stack identity with AZURE_CLIENT_ID, which the gateway signs in to
// the storage account as, a health probe, and a Key Vault reference for
// its key. The access key's secret half is made once and kept in the
// stack's vault as the Secret named after the gateway, under secret-key;
// the application is given the same key as its bucket's secretKey. A chart that lists azure-blob gets the account itself and no
// gateway, since Container Apps attaches the stack identity to its apps.

// caGatewayKey is the key of a gateway's Secret that holds its access
// key's secret half.
const caGatewayKey = "secret-key"

// plannedGateways are the S3 gateways the stack's managed buckets on Azure
// are served through, by need, as the needs plan them: known before
// anything is made, so diff shows them on a first install.
func (n *stackNeeds) plannedGateways() map[string]needs.Gateway {
	if n == nil {
		return nil
	}
	out := map[string]needs.Gateway{}
	for role := range n.req.Needs {
		if path, ok := n.engine.BucketPath(n.req, role); ok && path.Gateway != nil {
			out[role] = *path.Gateway
		}
	}
	return out
}

// caGatewayApp is the container app a gateway runs as, named after it.
func caGatewayApp(g needs.Gateway) string { return containerapps.AppName(g.Name) }

// caGatewayEndpoint is the gateway's address inside the environment: its
// app's name, on port 80, which Container Apps sends to the gateway's port.
func caGatewayEndpoint(g needs.Gateway) string { return "http://" + caGatewayApp(g) }

// withGateways adds each gateway to the form as a Deployment and a Service
// of its own. A chart object or Secret that already has a gateway's name is
// refused: the two would be one app or one Key Vault secret.
func withGateways(form *chart.Portable, secrets []chart.SecretUse, gateways map[string]needs.Gateway) error {
	for _, role := range sortedKeysOf(gateways) {
		g := gateways[role]
		app := caGatewayApp(g)
		for _, o := range form.Objects {
			if (o.Kind == "Deployment" || o.Kind == "Service") && containerapps.AppName(o.Name) == app {
				return fmt.Errorf("needs.%s: the chart's %s takes the name %s, which the S3 gateway of the bucket runs as on Container Apps", role, o, app)
			}
		}
		for _, s := range secrets {
			if s.Name == g.Name {
				return fmt.Errorf("needs.%s: the chart's Secret %s has the name the S3 gateway's key is kept under on Container Apps", role, s.Name)
			}
		}
		form.Objects = append(form.Objects, caGatewayObjects(g)...)
	}
	return nil
}

// caGatewayObjects are a gateway's Deployment and Service in the portable
// form, as Container Apps runs them: one replica, its variables, its key
// from its own Secret, ready once its health path answers.
func caGatewayObjects(g needs.Gateway) []chart.PortableObject {
	app := caGatewayApp(g)
	one := 1
	var env []chart.PortableEnv
	for _, e := range g.Env {
		env = append(env, chart.PortableEnv{Name: e.Name, Value: e.Value})
	}
	env = append(env, chart.PortableEnv{Name: g.SecretKeyEnv, Secret: g.Name, Key: caGatewayKey})
	on := map[platform.Name]chart.Fit{platform.ContainerApps: {Runs: true}}
	return []chart.PortableObject{
		{Kind: "Deployment", Name: app, Role: chart.RoleService, On: on, Workload: &chart.PortableWorkload{Replicas: &one, Containers: []chart.PortableContainer{{
			Name: "s3-gateway", Image: g.Image, Args: g.Args, Ports: []int{g.Port}, Env: env, CPU: "250m", Memory: "512Mi",
			Checks: []chart.PortableProbe{{Kind: "readiness", How: "http", Path: g.HealthPath, Scheme: "HTTP", Port: g.Port,
				PeriodSeconds: 15, TimeoutSeconds: 1, FailureThreshold: 10}},
		}}}},
		{Kind: "Service", Name: app, Role: chart.RoleAddress, On: on, Address: &chart.PortableAddress{Type: "ClusterIP",
			Ports: []chart.PortablePort{{Name: "s3", Port: 80, Target: strconv.Itoa(g.Port)}}, Workloads: []string{"Deployment " + app}}},
	}
}

// caGatewayKeys makes each gateway's access key once, keeps it in the
// stack's vault, and sets the bucket's connection to the gateway. It runs
// once the vault exists and before the apps change, so a Key Vault
// reference never names a secret that is not there.
func (f *caFound) caGatewayKeys(ctx context.Context, reader *caStack, vault string, gateways map[string]needs.Gateway, connections map[string]chart.Connection, say func(string, ...any)) error {
	for _, role := range sortedKeysOf(gateways) {
		g := gateways[role]
		have, _, err := reader.secret(ctx, g.Name)
		if err != nil {
			return err
		}
		secret := string(have[caGatewayKey])
		if secret == "" {
			if secret, err = chart.NewPassword(); err != nil {
				return err
			}
			say("Making the access key of the S3 gateway of %s (app %s) in key vault %s", role, caGatewayApp(g), vault)
			if err := f.setSecret(ctx, vault, containerapps.SecretName(g.Name, caGatewayKey), []byte(secret)); err != nil {
				return err
			}
		}
		connections[role] = gatewayConnection(g, caGatewayEndpoint(g), secret)
	}
	return nil
}
