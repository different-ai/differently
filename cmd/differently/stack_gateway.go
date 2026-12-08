package main

import (
	"context"
	"fmt"
	"slices"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
)

// A managed bucket on Azure reached through an S3 gateway
// (needs.BucketPath): Versity Gateway in front of the storage account's
// container, signing in to it as the stack identity. The storage account
// takes no key, so the only key there is is the gateway's own access key,
// which the application signs its S3 requests with.
//
// On a cluster the gateway is a Deployment in the stack's namespace that
// runs as its own service account, federated to the stack identity by the
// needs' files, behind a Service that only the namespace reaches. Its
// access key's secret half is made once and kept in the gateway's own
// Secret, <stack>-<need>, as the evaluation profile's containers keep
// their passwords; apply writes the same key into the application's
// Secret. A container service runs the gateway as a service of its own
// from the same needs.Gateway.

// pathWords says how the application reaches a managed bucket on Azure,
// "" for any other need: native Azure Blob, or the gateway and why.
func (n *stackNeeds) pathWords(role string) string {
	if n == nil {
		return ""
	}
	path, ok := n.engine.BucketPath(n.req, role)
	if !ok {
		return ""
	}
	if path.Gateway == nil {
		return path.Why + ", signed in as the stack identity with no key"
	}
	why := path.Why
	if n.unfederated != "" && slices.Contains(n.req.Needs[role].APIs, needs.APIAzureBlob) {
		// The chart speaks Azure Blob, and this is why its pods do not
		// take the identity.
		why = "gateway: " + n.unfederated
	}
	return fmt.Sprintf("%s, so Versity Gateway %s serves it over S3 to one access key, signed in to the account as the stack identity", why, path.Gateway.Name)
}

// bucketPath is the connection of a managed bucket on Azure that the
// application reaches natively, and records one reached through a gateway
// in n.gateways for the platform to run: its connection is the gateway's.
func (n *stackNeeds) bucketPath(role string, c needs.Connection) (chart.Connection, bool) {
	if c.Path.Gateway != nil {
		if n.gateways == nil {
			n.gateways = map[string]needs.Gateway{}
		}
		n.gateways[role] = *c.Path.Gateway
		return chart.Connection{}, false
	}
	return chart.Connection{API: chart.APIAzureBlob, AccountURL: c.AccountURL, Container: c.Bucket}, true
}

// gatewayConnection is what the application is given for a bucket served
// by g at endpoint, with the access key's secret half.
func gatewayConnection(g needs.Gateway, endpoint, secret string) chart.Connection {
	return chart.Connection{API: chart.APIS3, Endpoint: endpoint, Bucket: g.Bucket, Region: g.Region, PathStyle: g.PathStyle,
		AccessKey: g.Name, SecretKey: secret}
}

// clusterGatewayEndpoint is the gateway's address inside the cluster.
func clusterGatewayEndpoint(g needs.Gateway, namespace string) string {
	return fmt.Sprintf("http://%s.%s.svc.cluster.local:%d", g.Name, namespace, g.Port)
}

// gatewayKept is where the application reaches g on the stack's platform,
// and the key of the Secret named after g that holds its access key; ""
// on a platform that runs no gateway.
func (w *stackWork) gatewayKept(g needs.Gateway) (endpoint, key string) {
	switch {
	case w.onCluster():
		return clusterGatewayEndpoint(g, w.dep.Namespace), "password"
	case w.platform.Name() == platform.ContainerApps:
		return caGatewayEndpoint(g), caGatewayKey
	}
	return "", ""
}

// knownGateways adds to known the connection of each gateway whose key is
// kept (on a cluster in its Secret, on Container Apps in the stack's
// vault), for diff. One whose key is not made yet stays unknown.
func (w *stackWork) knownGateways(ctx context.Context, r stackReader, known map[string]chart.Connection) error {
	if w.needs == nil {
		return nil
	}
	for _, role := range sortedKeysOf(w.needs.gateways) {
		g := w.needs.gateways[role]
		endpoint, key := w.gatewayKept(g)
		if endpoint == "" {
			continue
		}
		have, _, err := r.secret(ctx, g.Name)
		if err != nil {
			return err
		}
		if secret := string(have[key]); secret != "" {
			known[role] = gatewayConnection(g, endpoint, secret)
		}
	}
	return nil
}

// runGateways runs each managed bucket's gateway in the stack's namespace,
// waits for it, and adds its connection. It runs after the needs' files are
// applied: the gateway's service account carries the stack identity's
// client ID, which Azure gives the identity when it is made.
func (w *stackWork) runGateways(ctx context.Context, connections map[string]chart.Connection, say func(string, ...any)) error {
	if w.needs == nil || len(w.needs.gateways) == 0 {
		return nil
	}
	id, err := w.needs.attachedIdentity(ctx)
	if err != nil {
		return fmt.Errorf("needs: the S3 gateway signs in as the stack identity, whose client ID could not be read: %w", err)
	}
	for _, role := range sortedKeysOf(w.needs.gateways) {
		g := w.needs.gateways[role]
		ns := w.dep.Namespace
		have, err := readSecret(ctx, w.kube, ns, g.Name)
		if err != nil {
			return err
		}
		secret, made := string(have["password"]), false
		if secret == "" {
			if secret, err = chart.NewPassword(); err != nil {
				return err
			}
			made = true
		}
		objects, keep := gatewayObjects(g, w.name, ns, id.ClientID, secret)
		say("Running the S3 gateway of %s (deployment/%s), signed in as the stack identity", role, g.Name)
		// Written only when the key was made in this run, so the one in the
		// application's Secret is always the one the gateway has.
		if made {
			if err := kubectlApply(ctx, "write the Secret "+g.Name, w.kube, keep); err != nil {
				return err
			}
		}
		if err := kubectlApply(ctx, "run deployment/"+g.Name, w.kube, objects...); err != nil {
			return err
		}
		if _, err := installExec(ctx, "wait for deployment/"+g.Name, nil, "kubectl", "--context", w.kube, "--namespace", ns,
			"rollout", "status", "deployment/"+g.Name, "--timeout", "5m"); err != nil {
			return err
		}
		connections[role] = gatewayConnection(g, clusterGatewayEndpoint(g, ns), secret)
	}
	return nil
}

// gatewayUser is the user and group the gateway runs as: not root. It
// writes no file.
const gatewayUser = 65532

// gatewayObjects are a gateway's Kubernetes objects in namespace: its
// service account, which takes the stack identity through Microsoft Entra
// Workload ID, a NetworkPolicy that lets in the namespace alone, its
// Service and its Deployment; and apart, so it is applied without being
// shown, the Secret that keeps its access key's secret half.
func gatewayObjects(g needs.Gateway, stack, namespace, clientID, secret string) (objects []map[string]any, keep map[string]any) {
	labels := map[string]any{
		"app.kubernetes.io/name":       "s3-gateway",
		"app.kubernetes.io/instance":   g.Name,
		"app.kubernetes.io/managed-by": "differently",
		"differently.dev/stack":        stack,
	}
	meta := func() map[string]any {
		return map[string]any{"name": g.Name, "namespace": namespace, "labels": labels}
	}
	selector := map[string]any{"app.kubernetes.io/instance": g.Name}

	account := meta()
	account["annotations"] = map[string]any{"azure.workload.identity/client-id": clientID}

	env := []any{}
	for _, e := range g.Env {
		env = append(env, map[string]any{"name": e.Name, "value": e.Value})
	}
	env = append(env, map[string]any{"name": g.SecretKeyEnv, "valueFrom": map[string]any{
		"secretKeyRef": map[string]any{"name": g.Name, "key": "password"}}})
	args := []any{}
	for _, a := range g.Args {
		args = append(args, a)
	}
	podLabels := map[string]any{"azure.workload.identity/use": "true"}
	for k, v := range labels {
		podLabels[k] = v
	}
	container := map[string]any{
		"name": "s3-gateway", "image": g.Image, "args": args,
		"ports": []any{map[string]any{"name": "s3", "containerPort": g.Port}},
		"env":   env,
		"readinessProbe": map[string]any{
			"httpGet":       map[string]any{"path": g.HealthPath, "port": g.Port},
			"periodSeconds": 5, "failureThreshold": 30,
		},
		// As test/buckets/azure-gateway.sh runs it: no root, a read-only
		// file system, no capabilities.
		"securityContext": map[string]any{
			"runAsNonRoot": true, "runAsUser": gatewayUser, "runAsGroup": gatewayUser,
			"readOnlyRootFilesystem":   true,
			"allowPrivilegeEscalation": false,
			"capabilities":             map[string]any{"drop": []any{"ALL"}},
			"seccompProfile":           map[string]any{"type": "RuntimeDefault"},
		},
	}
	objects = []map[string]any{
		{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": account},
		// Only the stack's own namespace reaches it: not a sandbox, and not
		// another application in the cluster. A cluster whose network does
		// not enforce NetworkPolicy ignores this, and the key still stands.
		{"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": meta(), "spec": map[string]any{
			"podSelector": map[string]any{"matchLabels": selector},
			"policyTypes": []any{"Ingress"},
			"ingress": []any{map[string]any{
				"from":  []any{map[string]any{"podSelector": map[string]any{}}},
				"ports": []any{map[string]any{"protocol": "TCP", "port": g.Port}},
			}},
		}},
		{"apiVersion": "v1", "kind": "Service", "metadata": meta(), "spec": map[string]any{
			"selector": selector,
			"ports":    []any{map[string]any{"name": "s3", "port": g.Port, "targetPort": g.Port}},
		}},
		{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta(), "spec": map[string]any{
			"replicas": 1, "selector": map[string]any{"matchLabels": selector},
			"template": map[string]any{
				// Workload ID gives a pod the client ID when it starts: an
				// identity made anew rolls the gateway onto it.
				"metadata": map[string]any{"labels": podLabels, "annotations": map[string]any{"differently.dev/client-id": clientID}},
				"spec":     map[string]any{"serviceAccountName": g.Name, "containers": []any{container}},
			},
		}},
	}
	keep = map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": meta(), "type": "Opaque",
		"stringData": map[string]any{"password": secret}}
	return objects, keep
}
