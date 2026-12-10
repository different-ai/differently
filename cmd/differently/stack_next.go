package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/cloudrun"
	"github.com/different-ai/differently/internal/platform/containerapps"
)

// What next: once a stack is deployed, apply says where to open it and the
// chart's first-run steps, and differently status says the same in its
// "open" field. The addresses are tried in order and the first that answers
// is marked. A step that reads a Secret key says the person's own command
// that reads it; Differently never reads the value, let alone prints it.

// stackNext is what a person does once a stack is deployed.
type stackNext struct {
	// Addresses are the stack's addresses, the one without a subdomain
	// first.
	Addresses []nextAddress `json:"addresses,omitempty"`
	// Steps are the chart's first-run steps for the parts turned on.
	Steps []nextStep `json:"steps,omitempty"`
	// Trial says the addresses are trial addresses under sslip.io.
	Trial bool `json:"trial,omitempty"`
	// Problem is why what next could not be read. It never makes status
	// fail.
	Problem string `json:"problem,omitempty"`
}

// nextAddress is one of the stack's addresses and whether it answered.
type nextAddress struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	// State is answers, self-signed (it answered with a certificate from
	// a self-signed issuer, which a browser warns about), untrusted (with a
	// certificate this machine does not trust yet), not-ready (it answered
	// 5xx), no-answer or not-tried.
	State string `json:"state"`
	Text  string `json:"text,omitempty"`
	// First marks the first address, in order, that answers or answers
	// with a self-signed certificate: the one to open.
	First bool `json:"first,omitempty"`
}

// nextStep is one first-run step.
type nextStep struct {
	Text string `json:"text"`
	URL  string `json:"url,omitempty"`
	// Secret and Key are the Secret key the step reads; Command is the
	// person's own command that reads it, with their access. The value is
	// never in the output.
	Secret  string `json:"secret,omitempty"`
	Key     string `json:"key,omitempty"`
	Command string `json:"command,omitempty"`
}

const (
	addressAnswers    = "answers"
	addressSelfSigned = "self-signed"
	addressUntrusted  = "untrusted"
	addressNotReady   = "not-ready"
	addressNoAnswer   = "no-answer"
	addressNotTried   = "not-tried"
)

// probeAddress asks an address once over HTTPS: any HTTP answer, whatever
// its status, is an answer. Tests replace it: none reaches a real address.
var probeAddress = func(ctx context.Context, url string) (state, text string) {
	return probeWith(ctx, &http.Client{}, url)
}

// probeWith asks url once with client's transport, following no redirect.
func probeWith(ctx context.Context, client *http.Client, url string) (state, text string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return addressNoAnswer, err.Error()
	}
	once := *client
	once.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := once.Do(req)
	if err != nil {
		var unknown x509.UnknownAuthorityError
		var host x509.HostnameError
		var invalid x509.CertificateInvalidError
		var verify *tls.CertificateVerificationError
		if errors.As(err, &unknown) || errors.As(err, &host) || errors.As(err, &invalid) || errors.As(err, &verify) {
			return addressUntrusted, "it answers with a certificate this machine does not trust"
		}
		return addressNoAnswer, "no answer yet: " + firstLine(err.Error())
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	if resp.StatusCode >= 500 {
		// The ingress controller answers 502 or 503 while the application
		// behind it is not ready.
		return addressNotReady, fmt.Sprintf("HTTP %d: what answers behind it is not ready yet. differently status tries again", resp.StatusCode)
	}
	return addressAnswers, "HTTP " + fmt.Sprint(resp.StatusCode)
}

// selfSignedIssuer reports whether a ClusterIssuer signs its own
// certificates. One that cannot be read is not taken to.
func selfSignedIssuer(ctx context.Context, kube, issuer string) bool {
	var obj clusterIssuerObject
	found, err := ingressObject(ctx, kube, "ClusterIssuer "+issuer, "/apis/cert-manager.io/v1/clusterissuers/"+issuer, &obj)
	return err == nil && found && obj.Spec.SelfSigned != nil
}

// explainUntrusted says, for each address that answered with a certificate
// this machine does not trust, why: on a cluster whose issuer signs its own
// certificates (runtime.ingress.certificates: self-signed) that is how it
// stays, and the address is one to open with the browser's warning;
// otherwise the certificate may still be on its way, and the person's own
// command shows why it is not there yet.
func explainUntrusted(ctx context.Context, m *manifest.Manifest, at stackPlace, addresses []nextAddress) {
	if !slices.ContainsFunc(addresses, func(a nextAddress) bool { return a.State == addressUntrusted }) {
		return
	}
	why := "the platform may still be issuing it. differently status tries again"
	selfSigned := false
	if at.Platform == platform.Cluster {
		issuer := chart.DefaultIssuer
		if s, ok := m.Stacks[at.Stack]; ok && s.Ingress != nil && s.Ingress.Issuer != nil {
			issuer = *s.Ingress.Issuer
		}
		check := shellLine([]string{"kubectl", "--context", at.Kube, "--namespace", at.Namespace, "get", "certificate", "-o", "wide"})
		switch {
		case issuer == "":
			why = "the stack asks for no certificate (ingress.issuer is empty), so what answers is whatever the ingress controller has"
		case selfSignedIssuer(ctx, at.Kube, issuer):
			selfSigned = true
			why = "ClusterIssuer " + issuer + " signs its own certificates, so a browser warns before it opens the address"
			if issuer == clusterIssuer {
				why = "ClusterIssuer " + issuer + " signs its own certificates (runtime.ingress.certificates: self-signed), so a browser warns before it opens the address. For one a browser trusts, give runtime.ingress.certificates: letsencrypt"
			}
		default:
			why = "cert-manager may still be getting it from ClusterIssuer " + issuer + ". See why with: " + check
		}
	}
	for i := range addresses {
		if addresses[i].State != addressUntrusted {
			continue
		}
		if selfSigned {
			addresses[i].State = addressSelfSigned
		}
		addresses[i].Text = "it answers with a certificate this machine does not trust: " + why
	}
}

// nextFor is what next for a stack apply just deployed: its addresses, in
// order and tried, and its first-run steps, from the plan it deployed.
func nextFor(ctx context.Context, m *manifest.Manifest, at stackPlace, d *chart.Description, dep *chart.Deployment, trial bool) *stackNext {
	eff := d.With(dep.Parts)
	var addresses []nextAddress
	for _, a := range addressOrder(eff, dep.Addresses) {
		addresses = append(addresses, nextAddress{Name: a, URL: "https://" + dep.Addresses[a]})
	}
	return nextWith(ctx, m, at, dep, &stackNext{Trial: trial, Addresses: addresses}, nil)
}

// nextWith tries a stack's addresses and adds its first-run steps. moved
// maps a planned host to the one deployed for it, for the steps' links.
func nextWith(ctx context.Context, m *manifest.Manifest, at stackPlace, dep *chart.Deployment, n *stackNext, moved map[string]string) *stackNext {
	tryAddresses(ctx, n.Addresses)
	explainUntrusted(ctx, m, at, n.Addresses)
	markFirst(n.Addresses)
	for _, step := range dep.FirstRun {
		s := nextStep{Text: step.Text, URL: step.URL, Secret: step.Secret, Key: step.Key}
		for planned, deployed := range moved {
			if rest, ok := strings.CutPrefix(s.URL, "https://"+planned); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
				s.URL = "https://" + deployed + rest
			}
		}
		if strings.Contains(s.URL, chart.TrialPending) {
			s.URL = "" // its address is not deployed
		}
		if step.Key != "" {
			s.Command = secretReadCommand(m, at, step.Secret, step.Key)
		}
		n.Steps = append(n.Steps, s)
	}
	if len(n.Addresses) == 0 && len(n.Steps) == 0 && n.Problem == "" {
		return nil
	}
	return n
}

// deployedAddresses names the hosts of a stack's Ingresses on a cluster by
// the plan's addresses: the same host or, for a trial address planned
// before the controller's address is read, the same name with any address
// in its place. It says what differs from the plan: an address not
// deployed, or a host the setup file no longer gives the stack.
func deployedAddresses(eff *chart.Description, dep *chart.Deployment, ingresses []releaseIngress) (addresses []nextAddress, moved map[string]string, problems []string) {
	left := map[string]bool{}
	for _, it := range ingresses {
		for _, r := range it.Spec.Rules {
			if r.Host != "" {
				left[r.Host] = true
			}
		}
	}
	moved = map[string]string{}
	var missing []string
	for _, name := range addressOrder(eff, dep.Addresses) {
		planned, found := dep.Addresses[name], ""
		if left[planned] {
			found = planned
		} else if before, after, ok := strings.Cut(planned, chart.TrialPending); ok {
			for h := range left {
				if len(h) > len(before)+len(after) && strings.HasPrefix(h, before) && strings.HasSuffix(h, after) {
					found = h
				}
			}
		}
		if found == "" {
			what := "address " + name
			if !strings.Contains(planned, chart.TrialPending) {
				what += ", " + planned + ","
			}
			missing = append(missing, what)
			continue
		}
		delete(left, found)
		moved[planned] = found
		addresses = append(addresses, nextAddress{Name: name, URL: "https://" + found})
	}
	extra := slices.Sorted(maps.Keys(left))
	for _, h := range extra {
		addresses = append(addresses, nextAddress{URL: "https://" + h})
	}
	switch {
	case len(ingresses) == 0 && len(missing) > 0:
		problems = append(problems, "the stack has no Ingress on the cluster: nothing reaches it from outside. differently apply deploys it")
	case len(missing) > 0:
		problems = append(problems, strings.Join(missing, " and ")+" not deployed: differently diff shows the change and differently apply makes it")
	}
	if len(extra) > 0 {
		problems = append(problems, "the stack answers on "+strings.Join(extra, ", ")+", which the setup file does not give it now: differently diff shows the change and differently apply makes it")
	}
	return addresses, moved, problems
}

// addressOrder is the stack's addresses with a host: the ones without a
// subdomain first, then the rest, each by name.
func addressOrder(eff *chart.Description, addresses map[string]string) []string {
	var names []string
	for a, host := range addresses {
		if host != "" {
			names = append(names, a)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		si, sj := eff.Addresses[names[i]].Subdomain != "", eff.Addresses[names[j]].Subdomain != ""
		if si != sj {
			return !si
		}
		return names[i] < names[j]
	})
	return names
}

// tryAddresses asks every address at once. Practice mode asks none.
func tryAddresses(ctx context.Context, addresses []nextAddress) {
	if practiceRun != nil {
		for i := range addresses {
			addresses[i].State, addresses[i].Text = addressNotTried, "practice mode reaches no address"
		}
		return
	}
	var wg sync.WaitGroup
	for i := range addresses {
		wg.Add(1)
		go func(a *nextAddress) {
			defer wg.Done()
			a.State, a.Text = probeAddress(ctx, a.URL)
		}(&addresses[i])
	}
	wg.Wait()
}

// markFirst marks the first address, in order, that answers, with a
// certificate this machine trusts or a self-signed one.
func markFirst(addresses []nextAddress) {
	for i := range addresses {
		if s := addresses[i].State; s == addressAnswers || s == addressSelfSigned {
			addresses[i].First = true
			return
		}
	}
}

// secretReadCommand is the command that reads one key of one of the
// stack's Secrets where it runs, with the access of whoever runs it: never
// run by Differently, which never prints the value.
func secretReadCommand(m *manifest.Manifest, at stackPlace, secret, key string) string {
	switch at.Platform {
	case platform.ECS:
		if pl := at.ECS; pl != nil {
			// One secret holds every Secret's keys, each as SECRET/KEY.
			args := awsArgs(pl.target, "aws", "secretsmanager", "get-secret-value", "--secret-id", pl.secretName(at.Stack), "--query", "SecretString", "--output", "text")
			return shellLine(args) + " | jq -r " + shellLine([]string{fmt.Sprintf(".[%q]", secret+"/"+key)})
		}
	case platform.CloudRun:
		if c := at.Cloud; c != nil {
			args := []string{"gcloud", "secrets", "versions", "access", "latest", "--secret", cloudrun.SecretID(at.Stack, secret, key), "--project", c.Target.Account}
			return shellLine(args)
		}
	case platform.ContainerApps:
		if f := at.ContainerApps; f != nil {
			args := []string{"az", "keyvault", "secret", "show", "--vault-name", containerapps.VaultName(m.Installation, f.target.Name, f.target.Account, at.Stack),
				"--name", containerapps.SecretName(secret, key), "--query", "value", "--output", "tsv"}
			return shellLine(args)
		}
	default:
		// A key's dots are escaped in kubectl's JSONPath.
		path := "{.data." + strings.ReplaceAll(key, ".", `\.`) + "}"
		args := []string{"kubectl", "--context", at.Kube, "--namespace", at.Namespace, "get", "secret", secret, "-o", "jsonpath=" + path}
		return shellLine(args) + " | base64 -d"
	}
	return ""
}

// readStackNext is what next for a stack as it is installed, for status:
// the description of the chart version running now, planned as apply
// plans it. Nothing deployed is nil.
func readStackNext(ctx context.Context, m *manifest.Manifest, file, name string, p stackPlatform, at stackPlace) *stackNext {
	s := m.Stacks[name]
	rel, err := p.Installed(ctx, at, "")
	switch {
	case err != nil:
		return &stackNext{Problem: "what is installed could not be read: " + firstLine(err.Error())}
	case rel == nil || rel.version == "":
		return nil
	}
	root := filepath.Dir(manifest.RootFile(file))
	if strings.HasPrefix(s.Release, "oci://") {
		s.Version = rel.version
	}
	dir, err := stackChart(ctx, file, root, name, s)
	if err != nil {
		return &stackNext{Problem: "the chart could not be read: " + firstLine(err.Error())}
	}
	path := filepath.Join(dir, chart.DescriptionFile)
	if s.Description != "" {
		path = beside(root, s.Description)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return &stackNext{Problem: "the chart's description could not be read: " + firstLine(err.Error())}
	}
	d, err := chart.Parse(b)
	if err != nil {
		return &stackNext{Problem: "the chart's description does not read: " + firstLine(err.Error())}
	}
	// The plan names what is deployed. A trial address is planned before
	// the controller's address is read, so it names the hosts deployed
	// whatever address they carry; the address now only says whether it
	// has moved since.
	dep := d.Plan(name, s, at.Platform)
	problems := slices.Clone(dep.Problems)
	trial := dep.Trial && at.Platform == platform.Cluster && chart.TrialRefusal(at.Platform, s) == ""
	var now *chart.Deployment
	if trial {
		if t, err := readTrialAddress(ctx, name, at.Kube); err != nil {
			problems = append(problems, firstLine(err.Error()))
		} else {
			now = d.Plan(name, s.WithAddress(t.Base), at.Platform)
		}
	}
	n := &stackNext{Trial: trial}
	var moved map[string]string
	eff := d.With(dep.Parts)
	read := false
	if at.Platform == platform.Cluster && len(dep.Addresses) > 0 {
		ingresses, err := releaseIngresses(ctx, at)
		if err != nil {
			problems = append(problems, firstLine(err.Error()))
		} else {
			var more []string
			n.Addresses, moved, more = deployedAddresses(eff, dep, ingresses)
			problems, read = append(problems, more...), true
		}
	}
	if now != nil && read {
		for _, a := range n.Addresses {
			if a.Name != "" && a.URL != "https://"+now.Addresses[a.Name] {
				problems = append(problems, "the cluster's ingress controller has a new address since the stack was deployed, and its trial addresses name the old one: differently apply names them after the new one")
				break
			}
		}
	}
	if !read {
		// Not on a cluster, or its Ingresses could not be read: the
		// addresses are the setup file's.
		if now != nil {
			dep = now
		}
		for _, a := range addressOrder(eff, dep.Addresses) {
			if !strings.Contains(dep.Addresses[a], chart.TrialPending) {
				n.Addresses = append(n.Addresses, nextAddress{Name: a, URL: "https://" + dep.Addresses[a]})
			}
		}
	}
	n.Problem = strings.Join(problems, "; ")
	return nextWith(ctx, m, at, dep, n, moved)
}

// printStackNext writes what next for one stack.
func printStackNext(out io.Writer, stack string, n *stackNext) {
	if n == nil {
		return
	}
	fmt.Fprintf(out, "Next for stack %s:\n", stack)
	if n.Problem != "" {
		fmt.Fprintf(out, "  %s\n", n.Problem)
	}
	for _, a := range n.Addresses {
		mark := ""
		if a.First {
			mark = "  ← open this"
		}
		fmt.Fprintf(out, "  %s: %s%s\n", a.URL, a.Text, mark)
	}
	if n.Trial {
		fmt.Fprintf(out, "  These are trial addresses under %s, a public DNS service run by a third party: for a trial only.\n", chart.TrialDomain)
	}
	for i, s := range n.Steps {
		switch {
		case s.URL != "":
			fmt.Fprintf(out, "  %d. %s\n     %s\n", i+1, s.Text, s.URL)
		case s.Command != "":
			fmt.Fprintf(out, "  %d. %s Read it with:\n     %s\n", i+1, s.Text, s.Command)
		case s.Key != "":
			fmt.Fprintf(out, "  %d. %s It is key %s of the stack's Secret %s.\n", i+1, s.Text, s.Key, s.Secret)
		default:
			fmt.Fprintf(out, "  %d. %s\n", i+1, s.Text)
		}
	}
}

// printAppliedNext says what next for each stack apply deployed, after
// everything else apply says, and returns it by stack for apply -o json.
func printAppliedNext(ctx context.Context, out io.Writer, items []planned) map[string]*stackNext {
	open := map[string]*stackNext{}
	for _, it := range items {
		w := it.work
		if it.Kind != "stack" || w == nil || w.desc == nil || w.dep == nil || (it.Action != actCreate && it.Action != actChange) {
			continue
		}
		n := nextFor(ctx, w.m, w.at, w.desc, w.dep, w.trial != nil)
		printStackNext(out, it.Name, n)
		if n != nil {
			open[it.Name] = n
		}
	}
	return open
}
