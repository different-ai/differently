package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/different-ai/differently/internal/dnsrecord"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform/ecs"
	"github.com/different-ai/differently/internal/tfrun"
)

// A DNS entry that names a stack writes the records the stack's platform
// says its public addresses need, read from what differently apply made:
// the Ingress's address on a cluster, ACM's validation records and the load
// balancer on ECS, the load balancer's address on Cloud Run, and each host's
// address and asuid TXT record on Container Apps. Reading them changes
// nothing.

// stackRecorder is a platform that says a stack's DNS records.
type stackRecorder interface {
	Records(ctx context.Context, at stackPlace) (stackRecords, error)
}

// stackRecords are the records a stack's addresses need now.
type stackRecords struct {
	Wants []dnsrecord.Want
	// Waits are the addresses whose records are not known yet.
	Waits []dnsrecord.Wait
	// Next says what happens once the records resolve.
	Next string
}

// stackGone is a platform that holds nothing of a stack to point at: no
// Ingress of its release, no state, no record of its hosts. That is a
// stack not applied yet, or one taken down or moved, whose records an
// earlier cloud dns apply may have written: they still point at the
// address it had, which its platform may give to someone else.
type stackGone struct{ error }

func (g stackGone) Unwrap() error { return g.error }

// danglingWords say what a DNS entry naming a stack that is gone leaves
// behind, and what removes it: Differently never deletes a record.
func danglingWords(entry string, s dnsrecord.Spec) string {
	tools := map[string]string{
		"cloudflare": "the Cloudflare dashboard or its DNS API",
		"vercel":     "the Vercel dashboard or vercel dns rm",
		"route53":    "the Route 53 console or a DELETE change with aws route53 change-resource-record-sets",
		"google":     "the Cloud DNS console or gcloud dns record-sets delete",
		"azure":      "the Azure portal or az network dns record-set (a, aaaa, cname or txt) delete",
	}[s.Provider]
	return fmt.Sprintf("If cloud dns apply wrote records for DNS entry %s before, they still point at the address stack %s had, which its platform may give to someone else. Differently never deletes a record: remove them in zone %s with %s.", entry, s.Stack, s.Zone, tools)
}

// stackDNSRecords locates a stack, as update does, and asks its platform
// for its records.
func stackDNSRecords(ctx context.Context, m *manifest.Manifest, file, stack string) (stackRecords, error) {
	if _, ok := m.Stacks[stack]; !ok {
		return stackRecords{}, fmt.Errorf("the setup file has no stack %s", stack)
	}
	p, at, err := locateStack(ctx, m, file, stack)
	if err != nil {
		return stackRecords{}, err
	}
	return stackRecordsAt(ctx, p, at)
}

// stackRecordsAt asks a located stack's platform for its records.
func stackRecordsAt(ctx context.Context, p stackPlatform, at stackPlace) (stackRecords, error) {
	r, ok := p.(stackRecorder)
	if !ok {
		return stackRecords{}, fmt.Errorf("stack %s runs on %s, whose records cloud dns does not read; give each record as an address entry", at.Stack, at.Platform.Title())
	}
	return r.Records(ctx, at)
}

// stateOutputs reads a configuration's outputs from its state alone. The
// configuration it initialises names only the backend, in a directory of
// its own: nothing is planned, no provider is downloaded, and the cached
// configuration apply plans with is left as it is.
func stateOutputs(ctx context.Context, cfg tfrun.Config, read func(context.Context, tfrun.Config, map[string][]byte) (map[string]json.RawMessage, error)) (map[string]json.RawMessage, error) {
	dir, err := os.MkdirTemp("", "differently-dns-outputs-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	cfg.Dir = filepath.Join(dir, "state")
	backend, err := tfrun.Backend(cfg)
	if err != nil {
		return nil, err
	}
	main := fmt.Sprintf("terraform {\n  backend %q {}\n}\n", tfrun.BackendType(cfg.Target.Cloud))
	return read(ctx, cfg, map[string][]byte{tfrun.MainFile: []byte(main), tfrun.BackendFile: backend})
}

// releaseIngress is one Ingress of a stack's release, as kubectl reads it.
type releaseIngress struct {
	Metadata struct {
		Name        string
		Annotations map[string]string
	}
	Spec struct {
		Rules []struct{ Host string }
	}
	Status struct {
		LoadBalancer struct {
			Ingress []struct{ IP, Hostname string }
		}
	}
}

// releaseIngresses reads the Ingresses Helm made for a stack's release:
// what is deployed, whatever the setup file says now.
func releaseIngresses(ctx context.Context, at stackPlace) ([]releaseIngress, error) {
	out, err := toolRun(ctx, "kubectl", "--context", at.Kube, "--namespace", at.Namespace, "get", "ingress", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("kubectl could not read the Ingresses of stack %s: %w", at.Stack, err)
	}
	var list struct{ Items []releaseIngress }
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("kubectl gave Ingresses that do not read: %w", err)
	}
	var mine []releaseIngress
	for _, it := range list.Items {
		if it.Metadata.Annotations["meta.helm.sh/release-name"] == at.Stack {
			mine = append(mine, it)
		}
	}
	return mine, nil
}

// Records on a cluster: each host of the release's Ingresses, pointed at
// the address its ingress controller gave it.
func (clusterPlatform) Records(ctx context.Context, at stackPlace) (stackRecords, error) {
	ingresses, err := releaseIngresses(ctx, at)
	if err != nil {
		return stackRecords{}, err
	}
	r := stackRecords{Next: "cert-manager asks for each host's certificate once its name resolves there."}
	for _, it := range ingresses {
		var v4, v6, names []string
		for _, in := range it.Status.LoadBalancer.Ingress {
			switch a, err := netip.ParseAddr(in.IP); {
			case err == nil && a.Is4():
				v4 = append(v4, a.String())
			case err == nil:
				v6 = append(v6, a.String())
			case in.Hostname != "":
				names = append(names, in.Hostname)
			}
		}
		for _, rule := range it.Spec.Rules {
			h := rule.Host
			if h == "" {
				continue
			}
			why := "the address the ingress controller gave Ingress " + it.Metadata.Name
			switch {
			case len(v4)+len(v6)+len(names) == 0 && ingressOnNodePorts(ctx, at.Kube):
				r.Waits = append(r.Waits, dnsrecord.Wait{For: h, Text: "the cluster's ingress controller listens on its nodes' ports, with no address of its own; point the host at a front end that reaches them with an address entry"})
			case len(v4)+len(v6)+len(names) == 0:
				r.Waits = append(r.Waits, dnsrecord.Wait{For: h, Text: fmt.Sprintf("the ingress controller has given Ingress %s no address yet: kubectl --context %s -n %s get ingress shows it once it has", it.Metadata.Name, at.Kube, at.Namespace)})
			case len(v4) > 1 || len(v6) > 1 || len(names) > 1 || (len(names) > 0 && len(v4)+len(v6) > 0):
				r.Waits = append(r.Waits, dnsrecord.Wait{For: h, Text: fmt.Sprintf("Ingress %s has several addresses; point the host at the one it should use with an address entry", it.Metadata.Name)})
			default:
				for _, a := range v4 {
					r.Wants = append(r.Wants, dnsrecord.Want{Host: h, Type: "A", Value: a, For: h, Why: why})
				}
				for _, a := range v6 {
					r.Wants = append(r.Wants, dnsrecord.Want{Host: h, Type: "AAAA", Value: a, For: h, Why: why})
				}
				for _, n := range names {
					r.Wants = append(r.Wants, dnsrecord.Want{Host: h, Type: "CNAME", Value: n, For: h, Why: why})
				}
			}
		}
	}
	if len(ingresses) == 0 {
		return r, stackGone{fmt.Errorf("stack %s has no Ingress on %s: nothing reaches it from outside the cluster", at.Stack, at.Where)}
	}
	return r, nil
}

// Records on ECS: ACM's validation record for each host's certificate,
// from the base configuration's state, and each host pointed at the load
// balancer: the stack's own, from its configuration's state, which apply
// makes before it waits for the certificates, or the one whose listener
// the target names. Both are known while apply waits, so one review
// writes them.
func (ecsPlatform) Records(ctx context.Context, at stackPlace) (stackRecords, error) {
	pl := at.ECS
	r := stackRecords{Next: "ACM issues each certificate once its validation record resolves, and differently apply waits for it; then it adds the HTTPS listener, and each host answers at the load balancer."}
	out, err := stateOutputs(ctx, pl.config(at.Stack, ecs.BaseKey(at.Stack), "the security group and certificates"), ecsTerraform.Outputs)
	if err != nil {
		return r, err
	}
	base, err := readBase(out)
	if err != nil {
		return r, err
	}
	if len(base.Certificates) == 0 {
		return r, stackGone{fmt.Errorf("stack %s has no certificate on ECS yet: differently apply requests one for each host, then cloud dns diff shows its validation record", at.Stack)}
	}
	var lb ecs.LoadBalancer
	what := "the stack's load balancer"
	if pl.pieces.Listener != "" {
		what = "the load balancer of the listener the target names"
		if lb.DNSName, lb.Zone, err = pl.listenerBalancer(ctx); err != nil {
			return r, err
		}
	} else {
		out, err := stateOutputs(ctx, pl.loadBalancerConfig(at.Stack), ecsTerraform.Outputs)
		if err != nil {
			return r, err
		}
		if lb, err = readLoadBalancer(out); err != nil {
			return r, err
		}
	}
	hosts := make([]string, 0, len(base.Certificates))
	for h := range base.Certificates {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		c := base.Certificates[h]
		if len(c.Validation) == 0 {
			r.Waits = append(r.Waits, dnsrecord.Wait{For: h, Text: "ACM has not given its certificate's validation record yet"})
		}
		for _, v := range c.Validation {
			r.Wants = append(r.Wants, dnsrecord.Want{Host: v.Name, Type: v.Type, Value: v.Value, For: h, Why: "validates " + h + "'s ACM certificate"})
		}
		if lb.DNSName == "" {
			r.Waits = append(r.Waits, dnsrecord.Wait{For: h, Text: "differently apply has not made the stack's load balancer yet; it does right after the certificates are requested, so run cloud dns diff again once it waits for them"})
			continue
		}
		r.Wants = append(r.Wants, dnsrecord.Want{Host: h, Type: "CNAME", Value: lb.DNSName, AliasZone: lb.Zone, For: h, Why: what})
	}
	return r, nil
}

// listenerBalancer is the DNS name and hosted zone of the load balancer
// whose HTTPS listener the target names.
func (pl *ecsPlace) listenerBalancer(ctx context.Context) (string, string, error) {
	arn, err := pl.aws(ctx, "elbv2", "describe-listeners", "--listener-arns", pl.pieces.Listener, "--query", "Listeners[0].LoadBalancerArn", "--output", "text")
	if err != nil {
		return "", "", fmt.Errorf("could not read the listener the target names: %s", infraAWSProblem(err))
	}
	out, err := pl.aws(ctx, "elbv2", "describe-load-balancers", "--load-balancer-arns", strings.TrimSpace(arn), "--query", "LoadBalancers[0].[DNSName,CanonicalHostedZoneId]", "--output", "json")
	if err != nil {
		return "", "", fmt.Errorf("could not read the load balancer of the listener the target names: %s", infraAWSProblem(err))
	}
	var pair []string
	if err := json.Unmarshal([]byte(out), &pair); err != nil || len(pair) != 2 || pair[0] == "" {
		return "", "", fmt.Errorf("aws gave no DNS name for the load balancer of the listener the target names")
	}
	return pair[0], pair[1], nil
}

// Records on Cloud Run: each host pointed at the load balancer's address,
// as the last apply recorded them.
func (cloudRunPlatform) Records(ctx context.Context, at stackPlace) (stackRecords, error) {
	r := stackRecords{Next: "Google issues the load balancer's managed certificate once every host points at its address."}
	rec, err := readCloudRunRecord(ctx, at)
	if err != nil {
		return r, err
	}
	if len(rec.Hosts) == 0 {
		return r, stackGone{fmt.Errorf("stack %s has no address recorded on Cloud Run: the next differently apply that changes it records them, with the load balancer's address", at.Stack)}
	}
	for _, h := range rec.Hosts {
		if rec.Address == "" {
			r.Waits = append(r.Waits, dnsrecord.Wait{For: h, Text: "the load balancer has no address yet: run cloud dns diff again after differently apply"})
			continue
		}
		r.Wants = append(r.Wants, dnsrecord.Want{Host: h, Type: "A", Value: rec.Address, For: h, Why: "the load balancer's address"})
	}
	return r, nil
}

// Records on Container Apps: each host's CNAME to its app, or A record to
// the environment for an apex or a route configuration, and the asuid TXT
// record with the verification ID Azure checks before it adds the host.
func (containerAppsPlatform) Records(ctx context.Context, at stackPlace) (stackRecords, error) {
	r := stackRecords{Next: "Once they resolve, differently apply adds each host to its app with a managed certificate."}
	f, err := caFoundOf(at)
	if err != nil {
		return r, err
	}
	rec, err := f.record(ctx)
	if err != nil {
		return r, err
	}
	if rec == nil || len(rec.Hosts) == 0 {
		return r, stackGone{fmt.Errorf("stack %s has no address recorded on Container Apps: the next differently apply that changes it records them once its apps exist", at.Stack)}
	}
	outputs, err := f.engine.PartOutputs(ctx, f.req, f.part(nil))
	if err != nil {
		return r, err
	}
	var apps map[string]struct {
		FQDN         string `json:"fqdn"`
		Verification string `json:"verification"`
	}
	var env caEnvOutputs
	_ = json.Unmarshal(outputs["apps"], &apps)
	_ = json.Unmarshal(outputs["environment"], &env)
	for _, h := range rec.Hosts {
		a := apps[h.App]
		kind, to, verification, what := "CNAME", a.FQDN, a.Verification, "app "+h.App
		if h.Apex || h.Config != "" {
			kind, to = "A", env.StaticIP
		}
		if h.Config != "" {
			verification, what = env.Verification, "route configuration "+h.Config
		}
		if to == "" || verification == "" {
			r.Waits = append(r.Waits, dnsrecord.Wait{For: h.Host, Text: fmt.Sprintf("its records are known once %s exists: run cloud dns diff again after differently apply", what)})
			continue
		}
		why := "the address of " + what
		if kind == "A" {
			why = "the environment's address, for " + what
		}
		r.Wants = append(r.Wants,
			dnsrecord.Want{Host: "asuid." + h.Host, Type: "TXT", Value: verification, For: h.Host, Why: "the verification ID Azure checks before it adds the host"},
			dnsrecord.Want{Host: h.Host, Type: kind, Value: to, For: h.Host, Why: why})
	}
	return r, nil
}
