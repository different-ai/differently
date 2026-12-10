package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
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
	// State is answers, untrusted (it answered with a certificate this
	// machine does not trust yet), no-answer or not-tried.
	State string `json:"state"`
	Text  string `json:"text,omitempty"`
	// First marks the first address, in order, that answers: the one to
	// open.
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
	addressAnswers   = "answers"
	addressUntrusted = "untrusted"
	addressNoAnswer  = "no-answer"
	addressNotTried  = "not-tried"
)

// probeAddress asks an address once over HTTPS: any HTTP answer, whatever
// its status, is an answer. Tests replace it: none reaches a real address.
var probeAddress = func(ctx context.Context, url string) (state, text string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return addressNoAnswer, err.Error()
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		var unknown x509.UnknownAuthorityError
		var host x509.HostnameError
		var invalid x509.CertificateInvalidError
		var verify *tls.CertificateVerificationError
		if errors.As(err, &unknown) || errors.As(err, &host) || errors.As(err, &invalid) || errors.As(err, &verify) {
			return addressUntrusted, "it answers with a certificate this machine does not trust yet: cert-manager may still be getting it. differently status tries again"
		}
		return addressNoAnswer, "no answer yet: " + firstLine(err.Error())
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
	return addressAnswers, "HTTP " + fmt.Sprint(resp.StatusCode)
}

// nextFor is what next for a deployed stack: its addresses, in order and
// tried, and its first-run steps, from the plan apply deployed.
func nextFor(ctx context.Context, m *manifest.Manifest, at stackPlace, d *chart.Description, dep *chart.Deployment, trial bool) *stackNext {
	n := &stackNext{Trial: trial}
	eff := d.With(dep.Parts)
	for _, a := range addressOrder(eff, dep.Addresses) {
		n.Addresses = append(n.Addresses, nextAddress{Name: a, URL: "https://" + dep.Addresses[a]})
	}
	tryAddresses(ctx, n.Addresses)
	for _, step := range dep.FirstRun {
		s := nextStep{Text: step.Text, URL: step.URL, Secret: step.Secret, Key: step.Key}
		if step.Key != "" {
			s.Command = secretReadCommand(m, at, step.Secret, step.Key)
		}
		n.Steps = append(n.Steps, s)
	}
	if len(n.Addresses) == 0 && len(n.Steps) == 0 {
		return nil
	}
	return n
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

// tryAddresses asks every address at once and marks the first, in order,
// that answers. Practice mode asks none.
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
	for i := range addresses {
		if addresses[i].State == addressAnswers {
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
	planned := s
	var trial bool
	if s.AsksTrial() && at.Platform == platform.Cluster && chart.TrialRefusal(at.Platform, s) == "" {
		t, err := readTrialAddress(ctx, name, at.Kube)
		if err != nil {
			return &stackNext{Problem: firstLine(err.Error()), Trial: true}
		}
		planned, trial = s.WithAddress(t.Base), true
	}
	return nextFor(ctx, m, at, d, d.Plan(name, planned, at.Platform), trial)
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
// everything else apply says.
func printAppliedNext(ctx context.Context, out io.Writer, items []planned) {
	for _, it := range items {
		w := it.work
		if it.Kind != "stack" || w == nil || w.desc == nil || w.dep == nil || (it.Action != actCreate && it.Action != actChange) {
			continue
		}
		printStackNext(out, it.Name, nextFor(ctx, w.m, w.at, w.desc, w.dep, w.trial != nil))
	}
}
