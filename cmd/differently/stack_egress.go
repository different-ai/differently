package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"

	"github.com/different-ai/differently/internal/chart"
)

const stackEgressPolicy = "differently-egress"

var namespaceLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

type stackEgressChange struct {
	kube, namespace string
	verb            string
	object          map[string]any
	details         []string
}

func egressLabels(labels map[string]string) string {
	parts := make([]string, 0, len(labels))
	for _, k := range sortedKeysOf(labels) {
		parts = append(parts, k+"="+labels[k])
	}
	return strings.Join(parts, ",")
}

func egressSpec(e *chart.StackEgress) (map[string]any, []string, error) {
	selector := map[string]any{}
	switch {
	case e.Scope == "namespace" && len(e.PodLabels) == 0:
	case e.Scope == "pods" && len(e.PodLabels) > 0:
		selector["matchLabels"] = e.PodLabels
	default:
		return nil, nil, errors.New("stack egress: set scope: namespace to select every pod in the namespace, or scope: pods and podLabels to select matching pods")
	}
	spec := map[string]any{"policyTypes": []string{"Egress"}, "podSelector": selector}
	var rules []map[string]any
	var lines []string
	for i, d := range e.Allow {
		protocol := strings.ToUpper(d.Protocol)
		if protocol == "" {
			protocol = "TCP"
		}
		if (protocol != "TCP" && protocol != "UDP" && protocol != "SCTP") || d.Port < 1 || d.Port > 65535 {
			return nil, nil, fmt.Errorf("stack egress allow[%d]: choose a port from 1 to 65535 and protocol TCP, UDP or SCTP", i)
		}
		var destination string
		peer := map[string]any{}
		switch {
		case d.CIDR != "" && d.Namespace == "" && len(d.PodLabels) == 0:
			prefix, err := netip.ParsePrefix(d.CIDR)
			if err != nil || prefix != prefix.Masked() {
				return nil, nil, fmt.Errorf("stack egress allow[%d]: %q must be a network prefix such as 192.0.2.0/24 or a single address with /32 or /128", i, d.CIDR)
			}
			destination = prefix.String()
			peer["ipBlock"] = map[string]string{"cidr": destination}
		case d.CIDR == "" && len(d.Namespace) <= 63 && namespaceLabel.MatchString(d.Namespace):
			peer["namespaceSelector"] = map[string]any{"matchLabels": map[string]string{"kubernetes.io/metadata.name": d.Namespace}}
			destination = "namespace " + d.Namespace
			if len(d.PodLabels) > 0 {
				peer["podSelector"] = map[string]any{"matchLabels": d.PodLabels}
				destination += " pods " + egressLabels(d.PodLabels)
			}
		default:
			return nil, nil, fmt.Errorf("stack egress allow[%d]: choose an external cidr or a Kubernetes namespace with optional podLabels", i)
		}
		rules = append(rules, map[string]any{"to": []map[string]any{peer}, "ports": []map[string]any{{"port": d.Port, "protocol": protocol}}})
		lines = append(lines, fmt.Sprintf("allow %s/%d to %s", protocol, d.Port, destination))
	}
	if len(rules) > 0 {
		spec["egress"] = rules
	} else {
		lines = append(lines, "no outbound destinations allowed by this policy")
	}
	return spec, lines, nil
}

// readStackEgress makes ownership and drift checks against the live object.
// The apply step uses the reviewed resourceVersion when replacing it.
func readStackEgress(ctx context.Context, w *stackWork) (*stackEgressChange, error) {
	e := w.stack.Egress
	if e == nil {
		return nil, nil
	}
	spec, lines, err := egressSpec(e)
	if err != nil {
		return nil, err
	}
	ns := w.dep.Namespace
	out, err := toolRun(ctx, "kubectl", "--context", w.kube, "-n", ns, "get", "networkpolicy", stackEgressPolicy, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("read egress policy in %s: %w", ns, err)
	}
	scope := "every pod"
	if e.Scope == "pods" {
		scope = "pods matching " + egressLabels(e.PodLabels)
	}
	change := &stackEgressChange{kube: w.kube, namespace: ns, verb: "create", details: []string{
		fmt.Sprintf("egress NetworkPolicy for %s in namespace %s (enforcement depends on the cluster network plugin and other policies)", scope, ns),
	}}
	object := map[string]any{"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": map[string]any{
		"name": stackEgressPolicy, "namespace": ns, "labels": map[string]string{"app.kubernetes.io/managed-by": "differently", "differently.dev/stack": w.name},
	}}
	if strings.TrimSpace(out) != "" {
		if err := json.Unmarshal([]byte(out), &object); err != nil {
			return nil, fmt.Errorf("read egress policy: %w", err)
		}
		meta, _ := object["metadata"].(map[string]any)
		labels, _ := meta["labels"].(map[string]any)
		version, _ := meta["resourceVersion"].(string)
		if labels["app.kubernetes.io/managed-by"] != "differently" || labels["differently.dev/stack"] != w.name || version == "" {
			return nil, fmt.Errorf("egress NetworkPolicy %s/%s is not owned by stack %s or lacks a resource version", ns, stackEgressPolicy, w.name)
		}
		current, _ := json.Marshal(object["spec"])
		desired, _ := json.Marshal(spec)
		if bytes.Equal(current, desired) {
			return nil, nil
		}
		change.details = append(change.details, "previous policy: "+string(current))
		change.verb = "replace"
	}
	object["spec"] = spec
	change.object = object
	change.details = append(change.details, lines...)
	return change, nil
}

func (e *stackEgressChange) apply(ctx context.Context) error {
	if e.verb == "create" {
		ns := map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": e.namespace}}
		if err := kubectlApply(ctx, "prepare namespace for stack egress", e.kube, ns); err != nil {
			return err
		}
	}
	b, err := json.Marshal(e.object)
	if err != nil {
		return err
	}
	_, err = installExec(ctx, "write reviewed egress policy", b, "kubectl", "--context", e.kube, e.verb, "-f", "-")
	return err
}
